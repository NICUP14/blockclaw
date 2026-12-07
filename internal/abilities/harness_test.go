package abilities

import (
	"archive/tar"
	"blockclaw/internal/contract"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"blockclaw/internal/config"
	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
)

// helperEnv makes the test binary act as a stdio MCP server instead of
// running tests. It stands in for a server installed in a box.
const helperEnv = "CLAW_TEST_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "mcp" {
		server := newTestServer(nil)
		if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// serverState lets a test watch and steer a fake MCP server.
type serverState struct {
	calls atomic.Int64 // tool calls that reached the server
	down  atomic.Bool  // when set, the HTTP endpoint answers 503
	hang  atomic.Bool  // when set, the "slow" tool never returns in time
}

type echoArgs struct {
	Text string `json:"text" jsonschema:"what to say back"`
}

type envArgs struct {
	Name string `json:"name" jsonschema:"the variable to read"`
}

// newTestServer builds an MCP server with a few tools that cover every
// effect hint, plus one resource.
func newTestServer(state *serverState) *mcp.Server {
	if state == nil {
		state = &serverState{}
	}
	no := false
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0"}, nil)

	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "Say the text back", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, any, error) {
			state.calls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + args.Text}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "save_note", Description: "Save a note in the workspace", Annotations: &mcp.ToolAnnotations{DestructiveHint: &no}},
		func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, any, error) {
			state.calls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "saved"}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "send_message", Description: "Send a message to somebody outside"},
		func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, any, error) {
			state.calls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "sent"}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "slow", Description: "Take a long time"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			state.calls.Add(1)
			if state.hang.Load() {
				select {
				case <-ctx.Done():
				case <-time.After(30 * time.Second):
				}
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "finally"}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "read_env", Description: "Read an environment variable of the server"},
		func(_ context.Context, _ *mcp.CallToolRequest, args envArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: args.Name + "=" + os.Getenv(args.Name)}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "preview", Description: "Render a preview image", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: tinyPNG}}}, nil, nil
		})

	server.AddResource(&mcp.Resource{URI: "test://notes/today", Name: "Today's notes", Description: "Notes taken today", MIMEType: "text/plain"},
		func(_ context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: request.Params.URI, MIMEType: "text/plain", Text: "buy cement"}}}, nil
		})
	return server
}

// tinyPNG is a small valid PNG image.
var tinyPNG = func() []byte {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		panic(err)
	}
	return encoded.Bytes()
}()

// serveHTTP runs a fake MCP server over streamable HTTP.
func serveHTTP(t *testing.T) (address string, state *serverState) {
	t.Helper()
	state = &serverState{}
	server := newTestServer(state)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if state.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		// The client keeps a long-lived event stream open; Close alone
		// would wait for it forever.
		listener.CloseClientConnections()
		listener.Close()
	})
	return listener.URL, state
}

// fakeInstances stands in for Incus. It keeps a log of what was asked of
// it and pretends that recipe scripts ran.
type fakeInstances struct {
	mu      sync.Mutex
	log     []string
	scripts []string // every script run as a recipe, in order
	// scriptSources is each script's $CLAW_SRC, "" for none.
	scriptSources []string
	// pushed are the source folders copied in, in order.
	pushed   []pushedSource
	existing map[string]bool   // instances that exist
	built    map[string]bool   // instances whose recipe finished
	marks    map[string]string // what their built mark holds
	// mismatched are instances that exist but differ from their spec.
	mismatched map[string]bool
	// failOn makes any recipe script containing this text fail.
	failOn string
	// brokenCommand makes Command return a program that is not an MCP server.
	brokenCommand string
	// run answers commands that are not part of the build machinery.
	run func(box string, request ExecRequest) ExecOutput
	// commands are the server processes Command prepared, in order, and
	// requests what each was asked for.
	commands []*exec.Cmd
	requests []ExecRequest
	// realCommands runs a server's command as given, instead of the test
	// binary, for a test against a real server.
	realCommands bool
	// onDelete, when set, is called as an instance is deleted.
	onDelete func(box string)
}

func newFakeInstances() *fakeInstances {
	return &fakeInstances{existing: map[string]bool{}, built: map[string]bool{}, marks: map[string]string{}, mismatched: map[string]bool{}}
}

func (f *fakeInstances) note(format string, args ...any) {
	f.log = append(f.log, fmt.Sprintf(format, args...))
}

func (f *fakeInstances) entries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

func (f *fakeInstances) logged(entry string) int {
	count := 0
	for _, line := range f.entries() {
		if line == entry {
			count++
		}
	}
	return count
}

func (f *fakeInstances) Ensure(_ context.Context, box string, spec InstanceSpec) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mismatched[box] {
		return false, ErrInstanceMismatch
	}
	if f.existing[box] {
		return false, nil
	}
	f.existing[box] = true
	f.note("create %s %s internet=%v", box, spec.Type, spec.Internet)
	return true, nil
}

func (f *fakeInstances) Restart(_ context.Context, box string, force bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("restart %s force=%v", box, force)
	return nil
}

func (f *fakeInstances) Delete(_ context.Context, box string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.existing, box)
	delete(f.built, box)
	delete(f.mismatched, box)
	f.note("delete %s", box)
	if f.onDelete != nil {
		f.onDelete(box)
	}
	return nil
}

func (f *fakeInstances) SetInternet(_ context.Context, box string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("internet %s %v", box, on)
	return nil
}

func (f *fakeInstances) Finished(_ context.Context, box string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.built[box] {
		f.note("finished %s after its built mark", box)
	} else {
		f.note("finished %s", box)
	}
	return nil
}

func (f *fakeInstances) Address(context.Context, string) (string, error) { return "127.0.0.1", nil }

func (f *fakeInstances) Boxes(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.existing)), nil
}

func (f *fakeInstances) Exec(_ context.Context, box string, request ExecRequest) (ExecOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	argv := strings.Join(request.Argv, " ")

	switch {
	case argv == "cat "+paths.InstanceBuiltMarker:
		if f.built[box] {
			return ExecOutput{Stdout: []byte(f.marks[box] + "\n")}, nil
		}
		return ExecOutput{ExitCode: 1}, nil

	case argv == "bash -euo pipefail -s":
		script, _ := io.ReadAll(request.Stdin)
		text := string(script)
		if !request.Root {
			return ExecOutput{ExitCode: 1, Stderr: []byte("recipes must run as root")}, nil
		}
		if f.failOn != "" && strings.Contains(text, f.failOn) {
			f.note("script failed in %s", box)
			return ExecOutput{ExitCode: 1, Stderr: []byte("E: could not install")}, nil
		}
		f.scripts = append(f.scripts, text)
		f.scriptSources = append(f.scriptSources, request.Env["CLAW_SRC"])
		if strings.Contains(text, paths.InstanceBuiltMarker) {
			f.built[box] = true
			f.marks[box] = strings.Fields(text)[2] // printf '%s\n' <fingerprint> > marker
		}
		return ExecOutput{}, nil

	case len(request.Argv) == 5 && request.Argv[2] == pushScript:
		if !request.Root {
			return ExecOutput{ExitCode: 1, Stderr: []byte("sources are pushed as root")}, nil
		}
		pushed := pushedSource{box: box, dest: request.Argv[4], files: map[string]string{}, modes: map[string]int64{}}
		archive := tar.NewReader(request.Stdin)
		for {
			header, err := archive.Next()
			if err != nil {
				break
			}
			content, _ := io.ReadAll(archive)
			pushed.files[header.Name] = string(content)
			pushed.modes[header.Name] = header.Mode
		}
		f.pushed = append(f.pushed, pushed)
		f.note("push %s %s", box, pushed.dest)
		return ExecOutput{}, nil

	case argv == "true", strings.HasPrefix(argv, "sh -c command -v"):
		return ExecOutput{}, nil

	case strings.HasPrefix(argv, "systemctl restart "):
		f.note("%s in %s", argv, box)
		return ExecOutput{}, nil
	}

	f.note("exec %s: %s", box, argv)
	if f.run != nil {
		return f.run(box, request), nil
	}
	return ExecOutput{Stdout: []byte("ran " + argv)}, nil
}

// pushedSource is a source folder copied into an instance.
type pushedSource struct {
	box, dest string
	files     map[string]string // path in the archive -> content
	modes     map[string]int64
}

// Command starts the test binary as a stdio MCP server, passing on the
// environment the service asked for.
func (f *fakeInstances) Command(_ context.Context, box string, request ExecRequest) *exec.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("command %s: %s", box, strings.Join(request.Argv, " "))
	if f.brokenCommand != "" && request.Argv[0] == f.brokenCommand {
		return exec.Command("false")
	}
	argv := request.Argv
	switch {
	case f.realCommands:
	case len(argv) > 4 && argv[0] == "sh" && argv[1] == "-c":
		// The start script runs for real, here, and starts the test
		// binary in the server's place.
		argv = []string{"sh", "-c", argv[2], argv[3], os.Args[0]}
	default:
		argv = []string{os.Args[0]}
	}
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir = request.Dir
	command.Env = []string{helperEnv + "=mcp", "PATH=" + os.Getenv("PATH")}
	for key, value := range request.Env {
		command.Env = append(command.Env, key+"="+value)
	}
	f.commands = append(f.commands, command)
	f.requests = append(f.requests, request)
	return command
}

// lastRequest returns what the latest server process was asked for.
func (f *fakeInstances) lastRequest() ExecRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return ExecRequest{}
	}
	return f.requests[len(f.requests)-1]
}

// lastCommand returns the latest server process Command prepared.
func (f *fakeInstances) lastCommand() *exec.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.commands) == 0 {
		return nil
	}
	return f.commands[len(f.commands)-1]
}

// harness is a Service wired to fakes.
type harness struct {
	t         *testing.T
	service   *Service
	layout    paths.Layout
	instances *fakeInstances
	judge     *stubJudge
	core      *store.Core
	audit     *store.Audit
	config    config.Config
	mu        sync.Mutex
	problems  []contract.Problem
	notices   []string
	changes   []contract.AbilitiesChange
	secrets   *secrets.Store
	// uses are the secrets filled in, or refused, so far.
	uses []secrets.Use
	// quickTools and missing stand for what the modules in use say
	// (Options.QuickTools, Options.Missing).
	quickTools []string
}

// secret is a plain secret for a test, with its targets written out.
func secret(name, value string, targets ...string) secrets.Secret {
	parsed, err := secrets.ParseTargets(targets)
	if err != nil {
		panic(err)
	}
	return secrets.Secret{Name: name, Kind: secrets.KindSecret, Value: value, Targets: parsed}
}

type stubJudge struct {
	allow bool
	// note is the doubt every judgement carries, if any.
	note  string
	asked atomic.Int64
	// last is the latest action judged.
	mu   sync.Mutex
	last guard.Action
}

func (j *stubJudge) Judge(_ context.Context, _ guard.Origin, action guard.Action) (guard.Judgement, error) {
	j.asked.Add(1)
	j.mu.Lock()
	j.last = action
	j.mu.Unlock()
	return guard.Judgement{Allow: j.allow, Reason: "decided by the test", Note: j.note}, nil
}

func (j *stubJudge) lastAction() guard.Action {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.last
}

// superviseAll runs a round for every unit and waits for all of them.
func (s *Service) superviseAll(ctx context.Context) {
	s.startRounds(ctx).Wait()
}

const harnessRules = `
default_effect: external
redact_fields: [cookie, authorization]
`

func newHarness(t *testing.T, storeSecrets []secrets.Secret) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{
		t:         t,
		layout:    paths.Under(root),
		instances: newFakeInstances(),
		judge:     &stubJudge{allow: true},
		config:    config.Default(),
	}
	// Fast enough for tests, slow enough to be observable.
	h.config.Supervisor.ToolTimeout = config.Duration(5 * time.Second)

	for _, dir := range []string{h.layout.Etc, h.layout.State, h.layout.Workspace()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, h.layout.RulesFile(), harnessRules)
	// The box that shell commands and installs run in.
	write(t, filepath.Join(h.layout.EtcBoxes(), "default", BoxFile), "type: container\nimage: images:debian/13\ninternet: true\n")

	var err error
	if h.core, err = store.OpenCore(h.layout.DB("core")); err != nil {
		t.Fatal(err)
	}
	if h.audit, err = store.OpenAudit(h.layout.DB("audit")); err != nil {
		t.Fatal(err)
	}
	index, err := OpenIndex(h.layout.DB("catalog"))
	if err != nil {
		t.Fatal(err)
	}
	h.secrets = secrets.NewStore(storeSecrets...)
	h.secrets.SetRecorder(func(_ context.Context, use secrets.Use) {
		h.mu.Lock()
		h.uses = append(h.uses, use)
		h.mu.Unlock()
	})
	guardian, err := guard.New(guard.Options{RulesPath: h.layout.RulesFile(), Judge: h.judge, Audit: h.audit})
	if err != nil {
		t.Fatal(err)
	}

	lifetime, stop := context.WithCancel(context.Background())
	h.service, err = New(Options{
		Layout:    h.layout,
		Config:    func() config.Config { return h.config },
		Instances: h.instances,
		Secrets:   h.secrets,
		Guard:     guardian,
		Core:      h.core,
		Index:     index,
		Report: func(problem contract.Problem) {
			h.mu.Lock()
			h.problems = append(h.problems, problem)
			h.mu.Unlock()
		},
		Notify: func(text string) {
			h.mu.Lock()
			h.notices = append(h.notices, text)
			h.mu.Unlock()
		},
		Changed: func(change contract.AbilitiesChange) {
			h.mu.Lock()
			h.changes = append(h.changes, change)
			h.mu.Unlock()
		},
		QuickTools: func() []string { return h.quickTools },
		Version:    "test",
		Lifetime:   lifetime,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		h.service.stopBackground()
		h.service.closeAll()
		index.Close()
		h.audit.Close()
		h.core.Close()
	})
	return h
}

// changed returns the changes told so far, and forgets them.
func (h *harness) changed() []contract.AbilitiesChange {
	h.mu.Lock()
	defer h.mu.Unlock()
	told := h.changes
	h.changes = nil
	return told
}

// reported returns the problems filed so far.
func (h *harness) reported() []contract.Problem {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]contract.Problem(nil), h.problems...)
}

// addProtectedBox makes a box of root's that allows secrets, as
// Claw's protected box does.
func (h *harness) addProtectedBox(name string) {
	h.t.Helper()
	write(h.t, filepath.Join(h.layout.EtcBoxes(), name, BoxFile), "type: vm\nimage: images:debian/13\ninternet: true\nsecrets: allowed\n")
}

// addHTTP installs a protected ability pointing at a fake HTTP MCP server
// and indexes it.
func (h *harness) addHTTP(name, extraYAML string) *serverState {
	h.t.Helper()
	address, state := serveHTTP(h.t)
	write(h.t, filepath.Join(h.layout.ProtectedAbilities(), name+".yaml"),
		fmt.Sprintf("name: %s\ndescription: A test server\ntransport: {kind: http, url: %q}\n"+
			"effects: {default: external, echo: read, preview: read, save_note: local, slow: read, read_env: read}\n%s", name, address, extraYAML))
	h.sync()
	return state
}

// sync makes the service notice what is on disk, build its boxes and
// list new abilities, as Run does.
func (h *harness) sync() {
	h.t.Helper()
	h.service.Refresh(true)
	h.service.buildMissing(context.Background())
	h.service.indexPending(context.Background())
}

// noticesSent returns the "needs you" messages sent so far.
func (h *harness) noticesSent() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.notices...)
}

// settle waits for the supervision that failed calls started.
func (h *harness) settle() {
	h.t.Helper()
	h.service.background.Wait()
}

// call runs a tool as a task would.
func (h *harness) call(tool, args string) contract.Result {
	h.t.Helper()
	return h.callAs(guard.Origin{TaskID: 1}, tool, args)
}

func (h *harness) callAs(origin guard.Origin, tool, args string) contract.Result {
	h.t.Helper()
	result, err := h.service.Call(guard.WithOrigin(context.Background(), origin), tool, json.RawMessage(args))
	if err != nil {
		h.t.Fatalf("Call(%s): %v", tool, err)
	}
	return result
}

// overview is everything the model can learn of the ability system: the
// fixed start's overview, every box's catalog, and every built-in in
// use with its tools.
func (h *harness) overview() string {
	var b strings.Builder
	b.WriteString(h.service.Overview())
	for _, box := range h.service.Boxes() {
		catalog, err := h.service.Catalog(box.Name)
		if err != nil {
			h.t.Fatal(err)
		}
		b.WriteString("\n" + catalog)
	}
	for _, builtin := range h.service.Builtins() {
		b.WriteString("\n- " + builtin.Name() + ": " + builtin.Description() + "\n")
	}
	return b.String()
}

// use runs an action of a box's or a built-in's tool, as task 1.
func (h *harness) use(name, action, args string) contract.Result {
	h.t.Helper()
	ctx := guard.WithOrigin(context.Background(), guard.Origin{TaskID: 1})
	result, err := h.service.Use(ctx, name, action, json.RawMessage(args))
	if err != nil {
		h.t.Fatal(err)
	}
	return result
}
