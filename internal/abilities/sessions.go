package abilities

import (
	"blockclaw/internal/secrets"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/textutil"
)

const (
	// connectTimeout bounds starting a server and its handshake.
	connectTimeout = 45 * time.Second
	// listTimeout bounds listing a server's tools and resources.
	listTimeout = 30 * time.Second
	// helpTimeout bounds asking a command-line program for its usage text.
	helpTimeout = 15 * time.Second
	// maxHelpChars is how much of a program's usage text is indexed.
	maxHelpChars = 1500
)

// session is a live connection to one MCP server.
type session struct {
	name string
	// fingerprint is the manifest content the session was started from.
	fingerprint string
	client      *mcp.ClientSession
	// hasResources records whether the server offers resources.
	hasResources bool
	// cancel ends the context the connection was made with.
	cancel    context.CancelFunc
	closeOnce sync.Once
}

func (open *session) close() {
	open.closeOnce.Do(func() {
		// Closing ends the connection; for a stdio server the SDK then
		// stops the process, first politely and then by force.
		_ = open.client.Close()
		open.cancel()
	})
}

// connected returns the session of an ability, starting the server if it
// is not running. Sessions are started lazily and kept warm.
func (s *Service) connected(ctx context.Context, manifest *Manifest) (*session, error) {
	s.mu.RLock()
	open, ok := s.sessions[manifest.Name]
	s.mu.RUnlock()
	if ok {
		return open, nil
	}

	open, err := s.connect(ctx, manifest)
	if err != nil {
		if said := s.lastOutput(manifest.Name); said != "" {
			return nil, fmt.Errorf("could not start %s: %w; its last output: %s", manifest.Name, err, said)
		}
		return nil, fmt.Errorf("could not start %s: %w", manifest.Name, err)
	}

	s.mu.Lock()
	if existing, raced := s.sessions[manifest.Name]; raced {
		s.mu.Unlock()
		open.close()
		return existing, nil
	}
	s.sessions[manifest.Name] = open
	s.mu.Unlock()
	go s.watch(open)
	return open, nil
}

// watch forgets a session as soon as its connection ends, which is what
// happens when a server process exits or crashes: the next call starts a
// fresh process instead of failing on a dead connection.
func (s *Service) watch(open *session) {
	_ = open.client.Wait()
	s.forget(open)
}

// forget drops a session from the cache, unless a newer one has already
// taken its place, and closes it.
func (s *Service) forget(open *session) {
	s.mu.Lock()
	if s.sessions[open.name] == open {
		delete(s.sessions, open.name)
	}
	s.mu.Unlock()
	open.close()
}

// dropIfClosed forgets a session whose connection turned out to be closed,
// so that the next call or probe starts the server again. Other errors
// leave it alone: a tool that fails says nothing about the connection.
func (s *Service) dropIfClosed(open *session, err error) {
	if errors.Is(err, mcp.ErrConnectionClosed) {
		s.logger.Warn("the connection to a server was closed; it starts afresh on the next call", "ability", open.name)
		s.forget(open)
	}
}

// disconnect closes an ability's session, if any. The next call starts a
// new one, which for a stdio server means a new process.
func (s *Service) disconnect(name string) {
	s.mu.Lock()
	open, ok := s.sessions[name]
	delete(s.sessions, name)
	s.mu.Unlock()
	if ok {
		open.close()
	}
}

func (s *Service) connect(ctx context.Context, manifest *Manifest) (*session, error) {
	transport, err := s.transport(ctx, manifest)
	if err != nil {
		return nil, err
	}
	name := manifest.Name
	client := mcp.NewClient(&mcp.Implementation{Name: "claw", Version: s.version}, &mcp.ClientOptions{
		// Sampling, elicitation and prompts are deliberately not offered:
		// no handler is set, so servers are never told they exist.
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { s.markStale(name) },
		ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) {
			s.markStale(name)
		},
	})

	// The connection must outlive the call that triggered it, so it is
	// tied to the service's lifetime, not to the call. Its context is
	// cancelled when the handshake takes too long or the caller gives up:
	// the SDK then closes the half-open connection, which stops a server
	// process that never answered.
	connection, cancel := context.WithCancel(s.lifetime)
	type outcome struct {
		client *mcp.ClientSession
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		client, err := client.Connect(connection, transport, nil)
		done <- outcome{client, err}
	}()
	abandon := func() {
		cancel()
		go func() { // a connection that arrives all the same is closed
			if late := <-done; late.client != nil {
				late.client.Close()
			}
		}()
	}

	timer := time.NewTimer(connectTimeout)
	defer timer.Stop()
	select {
	case result := <-done:
		if result.err != nil {
			cancel()
			return nil, result.err
		}
		open := &session{name: name, fingerprint: fingerprint(manifest), client: result.client, cancel: cancel}
		if initialised := result.client.InitializeResult(); initialised != nil && initialised.Capabilities != nil {
			open.hasResources = initialised.Capabilities.Resources != nil
		}
		return open, nil
	case <-timer.C:
		abandon()
		return nil, fmt.Errorf("no answer to the MCP handshake within %s", connectTimeout)
	case <-ctx.Done():
		abandon()
		return nil, ctx.Err()
	}
}

// transport builds the MCP transport a manifest describes.
func (s *Service) transport(ctx context.Context, manifest *Manifest) (mcp.Transport, error) {
	switch manifest.Transport.Kind {
	case TransportHTTP:
		endpoint, err := s.endpoint(ctx, manifest)
		if err != nil {
			return nil, err
		}
		headers, err := s.expandAll(manifest, manifest.Transport.Headers)
		if err != nil {
			return nil, err
		}
		return &mcp.StreamableClientTransport{
			Endpoint:   endpoint,
			HTTPClient: &http.Client{Transport: &headerTransport{headers: headers, next: http.DefaultTransport}},
		}, nil

	case TransportStdio:
		if err := s.lockProtected(ctx, manifest.Box); err != nil {
			return nil, err
		}
		command, preamble, err := s.command(manifest)
		if err != nil {
			return nil, err
		}
		return &processTransport{command: command, preamble: preamble}, nil
	}
	return nil, fmt.Errorf("transport %q is not an MCP server", manifest.Transport.Kind)
}

// endpoint resolves the URL of an http transport. The host of a server in
// a box may be the box's name: the instance's address replaces it.
func (s *Service) endpoint(ctx context.Context, manifest *Manifest) (string, error) {
	parsed, err := url.Parse(manifest.Transport.URL)
	if err != nil {
		return "", err
	}
	if manifest.Box == "" || parsed.Hostname() != manifest.Box {
		return manifest.Transport.URL, nil
	}
	address, err := s.instances.Address(ctx, manifest.Box)
	if err != nil {
		return "", fmt.Errorf("the %s instance has no address yet: %w", manifest.Box, err)
	}
	if port := parsed.Port(); port != "" {
		parsed.Host = address + ":" + port
	} else {
		parsed.Host = address
	}
	return parsed.String(), nil
}

// startScript starts a server whose environment carries secrets. It reads
// them as NAME=value lines from its standard input, up to an empty line,
// and replaces itself with the server, which reads the rest of the input
// as its own. sh's read takes a pipe one byte at a time, so nothing of the
// server's input is consumed. The values pass from the kernel's memory
// through Incus to the process's memory: never a file, never a command
// line on the host or in the instance.
const startScript = `while IFS= read -r line && [ -n "$line" ]; do export "$line" || exit 1; done; exec "$@"`

// command prepares the process of a stdio server, which always runs
// inside its box's instance. preamble is what the process is fed
// before the protocol starts: the secrets of a protected server, filled in
// from its manifest, or nothing.
func (s *Service) command(manifest *Manifest) (command *exec.Cmd, preamble []byte, err error) {
	t := manifest.Transport
	if manifest.Box == "" {
		return nil, nil, fmt.Errorf("%s has no box to run in", manifest.Name)
	}
	env := s.instanceEnv(manifest.Box)
	var secret strings.Builder
	for _, key := range slices.Sorted(maps.Keys(t.Env)) {
		value := t.Env[key]
		if !secrets.HasPlaceholder(value) {
			env[key] = value
			continue
		}
		// validateSecrets allows this only in a protected ability, whose
		// box the scan checked allows secrets.
		filled, err := s.expand(manifest, key, value)
		if err != nil {
			return nil, nil, err
		}
		if !validEnvName.MatchString(key) || strings.ContainsAny(filled, "\x00\r\n") {
			return nil, nil, fmt.Errorf("%s: a secret is passed to a server as one line, and this one has a line break; set it again as one line", key)
		}
		secret.WriteString(key + "=" + filled + "\n")
	}
	if err := s.ensureStateDir(manifest.Box); err != nil {
		return nil, nil, err
	}
	argv := append([]string{t.Command}, t.Args...)
	if secret.Len() > 0 {
		argv = append([]string{"sh", "-c", startScript, "claw-start"}, argv...)
		secret.WriteString("\n")
		preamble = []byte(secret.String())
	}
	command = s.instances.Command(s.lifetime, manifest.Box, ExecRequest{
		Argv: argv,
		Env:  env,
		Dir:  s.layout.BoxState(manifest.Box),
	})
	command.Stderr = s.newLogWriter(manifest.Name)
	return command, preamble, nil
}

// validEnvName is a variable name that cannot run into its value.
var validEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// expandAll replaces secret placeholders in a manifest's values, as the
// server starts.
func (s *Service) expandAll(manifest *Manifest, values map[string]string) (map[string]string, error) {
	expanded := make(map[string]string, len(values))
	for key, value := range values {
		resolved, err := s.expand(manifest, key, value)
		if err != nil {
			return nil, err
		}
		expanded[key] = resolved
	}
	return expanded, nil
}

// expand fills in the placeholders of one value. Each secret must have the
// ability's start among its targets; no classifier is asked, since no
// agent is involved.
func (s *Service) expand(manifest *Manifest, key, value string) (string, error) {
	if !secrets.HasPlaceholder(value) {
		return value, nil
	}
	start := secrets.Destination{Kind: secrets.TargetStart, Name: manifest.Name}
	resolved, err := s.secrets.Expand(s.lifetime, value, start)
	if err != nil {
		return "", fmt.Errorf("%s: %w", key, err)
	}
	return resolved, nil
}

// processTransport runs a stdio server and speaks to it over its standard
// streams, like the SDK's CommandTransport, after feeding it its preamble.
type processTransport struct {
	command  *exec.Cmd
	preamble []byte
}

// stopWait is how long a server is given to exit after its input closes,
// and again after it is asked to terminate.
const stopWait = 5 * time.Second

func (t *processTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	stdout, err := t.command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := t.command.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := t.command.Start(); err != nil {
		return nil, err
	}
	process := &process{command: t.command, stdin: stdin}
	if len(t.preamble) > 0 {
		if _, err := stdin.Write(t.preamble); err != nil {
			process.Close()
			return nil, fmt.Errorf("starting the server: %w", err)
		}
	}
	// Closing the connection closes the server's input, not its output.
	return (&mcp.IOTransport{Reader: io.NopCloser(stdout), Writer: process}).Connect(ctx)
}

// process is a server's input; closing it stops the server: its input
// closed first, then asked to terminate, then killed. It is waited for
// only then, as the SDK does, so that nothing of its output is cut off.
type process struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	once    sync.Once
	exited  chan struct{}
}

func (p *process) Write(data []byte) (int, error) { return p.stdin.Write(data) }

func (p *process) Close() error {
	p.once.Do(func() {
		p.stdin.Close()
		p.exited = make(chan struct{})
		go func() { _ = p.command.Wait(); close(p.exited) }()
	})
	for _, stop := range []func() error{nil, func() error { return p.command.Process.Signal(syscall.SIGTERM) }, p.command.Process.Kill} {
		if stop != nil {
			_ = stop() // fails only for a process that is gone, which the wait sees
		}
		select {
		case <-p.exited:
			return nil
		case <-time.After(stopWait):
		}
	}
	return errors.New("the server process does not exit")
}

// headerTransport adds fixed headers to every request.
type headerTransport struct {
	headers map[string]string
	next    http.RoundTripper
}

func (t *headerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 {
		request = request.Clone(request.Context())
		for key, value := range t.headers {
			request.Header.Set(key, value)
		}
	}
	return t.next.RoundTrip(request)
}

// logWriter sends a server's error output to the kernel's log, redacted.
type logWriter struct {
	service *Service
	ability string
	tail    *outputTail
}

// newLogWriter returns the stderr of a server process that is about to
// start. Its last lines replace those of the ability's previous process.
func (s *Service) newLogWriter(ability string) *logWriter {
	tail := &outputTail{}
	s.mu.Lock()
	s.output[ability] = tail
	s.mu.Unlock()
	return &logWriter{service: s, ability: ability, tail: tail}
}

func (w *logWriter) Write(data []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			line = w.service.redact(line)
			w.service.logger.Debug("ability output", "ability", w.ability, "line", line)
			w.tail.add(line)
		}
	}
	return len(data), nil
}

// outputTail keeps the last lines a server wrote to stderr, so that one
// that will not start can say why: a start script that refuses a setting,
// a server that finds no configuration.
type outputTail struct {
	mu    sync.Mutex
	lines []string
}

// tailLines is how many lines of a server's output are kept.
const tailLines = 5

func (t *outputTail) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, textutil.OneLine(line, 300))
	if len(t.lines) > tailLines {
		t.lines = t.lines[len(t.lines)-tailLines:]
	}
}

func (t *outputTail) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, " | ")
}

// outputGrace is how long a server that failed to start is given for its
// last words: its stderr is copied by another goroutine, and may still be
// on its way when the handshake has already failed.
const outputGrace = 500 * time.Millisecond

// lastOutput returns what the ability's latest server process wrote to
// stderr, waiting briefly for output that is still on its way.
func (s *Service) lastOutput(ability string) string {
	s.mu.RLock()
	tail := s.output[ability]
	s.mu.RUnlock()
	if tail == nil {
		return ""
	}
	deadline := time.Now().Add(outputGrace)
	for tail.text() == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	return tail.text()
}

// invoke performs one call on an MCP ability or a command-line one.
func (s *Service) invoke(ctx context.Context, manifest *Manifest, tool string, args json.RawMessage) (contract.Result, error) {
	if manifest.Transport.Kind == TransportCLI {
		return s.runCLI(ctx, manifest, tool, args)
	}
	open, err := s.connected(ctx, manifest)
	if err != nil {
		return contract.Result{}, err
	}
	if tool == readResourceTool && open.hasResources {
		if _, real, _ := s.index.Tool(manifest.Name, tool); !real {
			return s.readResource(ctx, open, args)
		}
	}

	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	response, err := open.client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		s.dropIfClosed(open, err)
		return contract.Result{}, err
	}
	return convertResult(response), nil
}

func (s *Service) readResource(ctx context.Context, open *session, args json.RawMessage) (contract.Result, error) {
	var request struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(args, &request); err != nil || request.URI == "" {
		return contract.ErrorResult("read_resource needs a uri"), nil
	}
	response, err := open.client.ReadResource(ctx, &mcp.ReadResourceParams{URI: request.URI})
	if err != nil {
		s.dropIfClosed(open, err)
		return contract.Result{}, err
	}
	var result contract.Result
	for _, content := range response.Contents {
		result.Blocks = append(result.Blocks, resourceBlock(content))
	}
	if len(result.Blocks) == 0 {
		return contract.TextResult("(the resource is empty)"), nil
	}
	return result, nil
}

// convertResult turns an MCP tool result into the kernel's neutral form.
func convertResult(response *mcp.CallToolResult) contract.Result {
	result := contract.Result{IsError: response.IsError}
	for _, content := range response.Content {
		switch typed := content.(type) {
		case *mcp.TextContent:
			result.Blocks = append(result.Blocks, provider.Text(typed.Text))
		case *mcp.ImageContent:
			result.Blocks = append(result.Blocks, provider.Block{
				Type:      provider.BlockImage,
				MediaType: typed.MIMEType,
				Data:      base64.StdEncoding.EncodeToString(typed.Data),
			})
		case *mcp.EmbeddedResource:
			if typed.Resource != nil {
				result.Blocks = append(result.Blocks, resourceBlock(typed.Resource))
			}
		case *mcp.ResourceLink:
			result.Blocks = append(result.Blocks, provider.Text(fmt.Sprintf("[resource %s: %s]", typed.URI, typed.Name)))
		default:
			result.Blocks = append(result.Blocks, provider.Text("[content of a kind the kernel does not show]"))
		}
	}
	// Some servers answer only with structured data.
	if len(result.Blocks) == 0 && response.StructuredContent != nil {
		if encoded, err := json.Marshal(response.StructuredContent); err == nil {
			result.Blocks = append(result.Blocks, provider.Text(string(encoded)))
		}
	}
	if len(result.Blocks) == 0 {
		result.Blocks = append(result.Blocks, provider.Text("(done; the tool returned no content)"))
	}
	return result
}

func resourceBlock(content *mcp.ResourceContents) provider.Block {
	switch {
	case content.Text != "":
		return provider.Text(content.Text)
	case strings.HasPrefix(content.MIMEType, "image/") && len(content.Blob) > 0:
		return provider.Block{Type: provider.BlockImage, MediaType: content.MIMEType, Data: base64.StdEncoding.EncodeToString(content.Blob)}
	case len(content.Blob) > 0:
		return provider.Text(fmt.Sprintf("[binary resource %s, %s, %d bytes]", content.URI, content.MIMEType, len(content.Blob)))
	}
	return provider.Text("(empty)")
}

// instanceEnv is the environment every command in a box runs with.
// Everything a program keeps goes under the box's state, its whole
// work folder: its home, settings, data, caches and temporary files, so
// programs never overwrite another box's files and everything
// survives a rebuild. CLAW_STATE and CLAW_SHARE name the two
// folders the instance may write; the rest of the workspace, which
// CLAW_WORKSPACE names (mounted at its path on the host), is read-only.
func (s *Service) instanceEnv(box string) map[string]string {
	state := s.layout.BoxState(box)
	return map[string]string{
		"HOME":            state,
		"XDG_CONFIG_HOME": filepath.Join(state, ".config"),
		"XDG_DATA_HOME":   filepath.Join(state, ".local", "share"),
		"XDG_STATE_HOME":  filepath.Join(state, ".local", "state"),
		"XDG_CACHE_HOME":  filepath.Join(state, ".cache"),
		"TMPDIR":          filepath.Join(state, "tmp"),
		"CLAW_BOX":        box,
		"CLAW_STATE":      state,
		"CLAW_SHARE":      s.layout.Share(box),
		"CLAW_WORKSPACE":  s.layout.Workspace(),
		"LANG":            "C.UTF-8",
	}
}

// probe checks that an ability answers: a real but harmless call when
// the manifest names one, a protocol ping otherwise (alive).
func (s *Service) probe(ctx context.Context, manifest *Manifest) error {
	if manifest.Transport.Kind == TransportCLI {
		output, err := s.instances.Exec(ctx, manifest.Box, ExecRequest{Argv: []string{"true"}})
		if err != nil {
			return err
		}
		if output.ExitCode != 0 {
			return fmt.Errorf("the instance cannot run commands (exit status %d)", output.ExitCode)
		}
		return nil
	}
	open, err := s.connected(ctx, manifest)
	if err != nil {
		return err
	}
	if manifest.Probe == nil {
		err := alive(ctx, open.client)
		s.dropIfClosed(open, err)
		return err
	}
	args := manifest.Probe.Args
	if args == nil {
		args = map[string]any{}
	}
	response, err := open.client.CallTool(ctx, &mcp.CallToolParams{Name: manifest.Probe.Tool, Arguments: args})
	if err != nil {
		s.dropIfClosed(open, err)
		return err
	}
	if response.IsError {
		return errors.New("the probe call reported an error: " + textutil.OneLine(convertResult(response).Text(), 200))
	}
	return nil
}

// newProtocol is the first MCP version without a ping: its requests each
// carry the protocol version in _meta, and ping is gone from it.
const newProtocol = "2026-07-28"

// alive checks that a connected server answers a request. A server of the
// newer protocol, which has no ping (the Python SDK's refuse one), is asked
// for its tools instead: a real round trip, unless the server itself said
// for how long its list may be reused.
func alive(ctx context.Context, client *mcp.ClientSession) error {
	if result := client.InitializeResult(); result != nil && result.ProtocolVersion >= newProtocol {
		_, err := client.ListTools(ctx, nil)
		return err
	}
	return client.Ping(ctx, nil)
}

// ensureStateDir creates a box's state, with the folders its
// environment names, and its share folder. It is called before anything
// runs in the box, so a state emptied by hand comes back by itself.
func (s *Service) ensureStateDir(box string) error {
	env := s.instanceEnv(box)
	for _, dir := range []string{env["HOME"], env["TMPDIR"], env["XDG_CACHE_HOME"], env["CLAW_SHARE"]} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("preparing the folders of box %s: %w", box, err)
		}
	}
	return nil
}

// workFolder makes the folder a task's commands run in, in a box
// (paths.Layout.BoxWork), and returns it; outside a task, the
// box's state. It is made through a root on the state, so a link
// planted there cannot send it elsewhere. Work folders of other tasks left
// untouched for tasks.work_folder_days (the kernel's settings) are removed on the way.
func (s *Service) workFolder(box string, taskID int64) (string, error) {
	if err := s.ensureStateDir(box); err != nil {
		return "", err
	}
	state := s.layout.BoxState(box)
	if taskID == 0 {
		return state, nil
	}
	root, err := os.OpenRoot(state)
	if err != nil {
		return "", err
	}
	defer root.Close()
	work := s.layout.BoxWork(box, taskID)
	relative, err := filepath.Rel(state, work)
	if err != nil {
		return "", err
	}
	if err := root.MkdirAll(relative, 0o755); err != nil {
		return "", fmt.Errorf("making the work folder of task %d in %s: %w", taskID, box, err)
	}
	s.pruneWorkFolders(root, filepath.Dir(relative), filepath.Base(relative))
	return work, nil
}

// pruneWorkFolders removes the work folders in tasks, other than keep,
// where nothing changed for tasks.work_folder_days of the kernel's
// settings. A link is removed as a link.
func (s *Service) pruneWorkFolders(root *os.Root, tasks, keep string) {
	entries, err := fs.ReadDir(root.FS(), tasks)
	if err != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -config.KernelSettingsOf(s.settings).Tasks.WorkFolderDays)
	for _, entry := range entries {
		if entry.Name() == keep {
			continue
		}
		folder := filepath.Join(tasks, entry.Name())
		if changedSince(root.FS(), folder, cutoff) {
			continue
		}
		if err := root.RemoveAll(folder); err != nil {
			s.logger.Warn("could not remove an old work folder", "folder", folder, "error", err)
		}
	}
}

// changedSince reports whether anything in a folder changed after the
// time given. It stops at the first change it finds.
func changedSince(fsys fs.FS, folder string, since time.Time) bool {
	changed := false
	_ = fs.WalkDir(fsys, folder, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := entry.Info(); err == nil && info.ModTime().After(since) {
			changed = true
			return fs.SkipAll
		}
		return nil
	})
	return changed
}
