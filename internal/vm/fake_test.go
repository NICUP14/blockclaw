package vm

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIncus stands in for the incus client. It records every invocation and
// keeps just enough state (which instances exist and whether they run) to
// answer the way the real client was seen to answer on a restricted project.
type fakeIncus struct {
	mu sync.Mutex
	// calls holds every invocation, its arguments joined by spaces.
	calls []string
	// instances is what "incus list" reports, by name.
	instances map[string]*fakeInstance
	// listing, when set, is returned by "incus list" instead.
	listing []byte
	// fail maps the first words of a command, such as "start" or
	// "config device add", to the message incus fails it with.
	fail map[string]string
	// onExec answers "incus exec" for commands other than the readiness
	// probe. Nil lets every command succeed silently.
	onExec func(call execCall) (stdout, stderr string, code int)
	// agentDownFor is the number of readiness probes still to be refused
	// the way a booting virtual machine refuses them.
	agentDownFor int
	// noAddressFor is the number of listings in which running instances
	// have no IPv4 address yet.
	noAddressFor int
	// withoutImagesRemote makes "incus remote list" omit the image server.
	withoutImagesRemote bool
	// noKVM makes Incus say it cannot run virtual machines, and refuse
	// to create one, as it does on a host without KVM.
	noKVM bool
}

type fakeInstance struct {
	vm      bool
	running bool
	network string
	// workspace is a workspace mount the way an older version made it
	// (writable); one added through the fake goes into disks instead.
	workspace string
	// isolated is the network interface's port isolation.
	isolated bool
	// disks holds the disk and proxy devices besides the root.
	disks map[string]map[string]string
	// config holds the settings "incus init --config" gave it.
	config map[string]string
}

// execCall is one "incus exec" as the fake saw it.
type execCall struct {
	instance string
	// flags are the arguments between the instance name and "--".
	flags   []string
	command []string
	stdin   string
}

func newFake() *fakeIncus {
	return &fakeIncus{instances: map[string]*fakeInstance{}, fail: map[string]string{}}
}

// incusError is how the client reports its own failures: a message on the
// error stream and exit status 1.
func incusError(message string) ([]byte, []byte, error) {
	return nil, []byte("Error: " + message + "\n"), &ExitError{Code: 1}
}

// run is the Runner handed to the Manager.
func (f *fakeIncus) run(_ context.Context, stdin io.Reader, args ...string) ([]byte, []byte, error) {
	input := ""
	if stdin != nil {
		data, _ := io.ReadAll(stdin)
		input = string(data)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(args, " ")
	f.calls = append(f.calls, line)
	for command, message := range f.fail {
		if line == command || strings.HasPrefix(line, command+" ") {
			return incusError(message)
		}
	}

	switch args[0] {
	case "query":
		// What "incus query /1.0" says of the drivers that work.
		if f.noKVM {
			return []byte(`{"environment":{"driver":"lxc","driver_version":"7.0.0"}}`), nil, nil
		}
		return []byte(`{"environment":{"driver":"lxc | qemu","driver_version":"7.0.0 | 11.1.3"}}`), nil, nil
	case "list":
		return f.list(args[1])
	case "remote":
		return f.remote(args[1])
	case "init":
		return f.init(args)
	case "config":
		if args[1] == "unset" {
			target := f.instances[args[2]]
			if target == nil {
				return incusError("Instance not found")
			}
			delete(target.config, args[3])
			return nil, nil, nil
		}
		return f.device(args[2], f.instances[args[3]], args[4], args[5:])
	case "start", "restart":
		return f.start(args[1])
	case "stop":
		if target := f.instances[args[1]]; target != nil {
			target.running = false
		}
		return nil, nil, nil
	case "delete":
		name := args[len(args)-1]
		if f.instances[name] == nil {
			return incusError("Instance not found")
		}
		delete(f.instances, name)
		return nil, nil, nil
	case "exec":
		return f.exec(args, input)
	}
	return incusError("unknown command " + args[0])
}

// device carries out "config device add|remove|set <name> <device> …".
func (f *fakeIncus) device(action string, target *fakeInstance, name string, rest []string) ([]byte, []byte, error) {
	if target == nil {
		return incusError("Instance not found")
	}
	settings := map[string]string{}
	for _, pair := range rest {
		key, value, _ := strings.Cut(pair, "=")
		settings[key] = value
	}
	switch {
	case action == "set" && settings["network"] != "":
		target.network = settings["network"]
	case action == "set":
		target.isolated = settings[portIsolation] == "true"
	case action == "add":
		if name == workspaceDevice {
			target.workspace = ""
		}
		if _, taken := target.disks[name]; taken {
			return incusError("The device already exists")
		}
		if target.disks == nil {
			target.disks = map[string]map[string]string{}
		}
		delete(settings, rest[0])
		settings["type"] = rest[0]
		target.disks[name] = settings
	case action == "remove":
		delete(target.disks, name)
		if name == workspaceDevice {
			target.workspace = ""
		}
	}
	return nil, nil, nil
}

func (f *fakeIncus) list(filter string) ([]byte, []byte, error) {
	if f.listing != nil {
		return f.listing, nil, nil
	}
	withAddress := f.noAddressFor == 0
	if !withAddress {
		f.noAddressFor--
	}
	matches := regexp.MustCompile(filter)
	listed := []instance{}
	for name, state := range f.instances {
		if matches.MatchString(name) {
			listed = append(listed, state.listed(name, withAddress))
		}
	}
	out, err := json.Marshal(listed)
	return out, nil, err
}

// listed renders an instance the way "incus list --format json" does.
func (i *fakeInstance) listed(name string, withAddress bool) instance {
	const mac = "10:66:6a:00:00:01"
	out := instance{
		Name:           name,
		Status:         "Stopped",
		Type:           incusContainer,
		ExpandedConfig: map[string]string{"volatile.eth0.hwaddr": mac},
		ExpandedDevices: map[string]map[string]string{
			"eth0": {"name": "eth0", "network": i.network, "type": "nic"},
			"root": {"path": "/", "pool": "default", "type": "disk"},
		},
	}
	if i.isolated {
		out.ExpandedDevices["eth0"][portIsolation] = "true"
	}
	for key, value := range i.config {
		out.ExpandedConfig[key] = value
	}
	for name, settings := range i.disks {
		out.ExpandedDevices[name] = settings
	}
	if i.vm {
		out.Type = incusVM
	}
	if _, added := i.disks[workspaceDevice]; i.workspace != "" && !added {
		out.ExpandedDevices["workspace"] = map[string]string{"type": "disk", "source": i.workspace, "path": i.workspace}
	}
	if i.running {
		out.Status = incusRunning
		state := `{"network": {"eth0": {"hwaddr": "` + mac + `", "addresses": []}}}`
		if withAddress {
			state = `{"network": {"eth0": {"hwaddr": "` + mac + `", "addresses": [{"family": "inet", "address": "10.0.0.5", "scope": "global"}]}}}`
		}
		if err := json.Unmarshal([]byte(state), &out.State); err != nil {
			panic(err)
		}
	}
	return out
}

func (f *fakeIncus) remote(action string) ([]byte, []byte, error) {
	if action != "list" {
		return nil, nil, nil
	}
	if f.withoutImagesRemote {
		return []byte(`{"local":{"Addrs":["unix://"],"Protocol":"incus"}}`), nil, nil
	}
	return []byte(`{"images":{"Addrs":["https://images.linuxcontainers.org"],"Protocol":"simplestreams"},"local":{"Addrs":["unix://"],"Protocol":"incus"}}`), nil, nil
}

func (f *fakeIncus) init(args []string) ([]byte, []byte, error) {
	name := args[2]
	if f.instances[name] != nil {
		return incusError(`Instance "` + name + `" already exists`)
	}
	created := &fakeInstance{vm: slices.Contains(args, "--vm"), config: map[string]string{}}
	if created.vm && f.noKVM {
		return incusError("Requested instance type isn't supported: virtual-machine")
	}
	if at := slices.Index(args, "--network"); at >= 0 {
		created.network = args[at+1]
	}
	for at, arg := range args {
		if arg == "--config" && at+1 < len(args) {
			key, value, _ := strings.Cut(args[at+1], "=")
			created.config[key] = value
		}
	}
	f.instances[name] = created
	return nil, nil, nil
}

func (f *fakeIncus) start(name string) ([]byte, []byte, error) {
	target := f.instances[name]
	if target == nil {
		return incusError("Instance not found")
	}
	target.running = true
	return nil, nil, nil
}

func (f *fakeIncus) exec(args []string, stdin string) ([]byte, []byte, error) {
	separator := slices.Index(args, "--")
	call := execCall{instance: args[1], flags: args[2:separator], command: args[separator+1:], stdin: stdin}

	target := f.instances[call.instance]
	switch {
	case target == nil:
		return incusError("Instance not found")
	case !target.running:
		return incusError("Instance is not running")
	}
	if slices.Equal(call.command, []string{"true"}) {
		if f.agentDownFor > 0 {
			f.agentDownFor--
			return nil, []byte("Error: VM agent isn't currently running\n"), &ExitError{Code: 255}
		}
		return nil, nil, nil
	}
	if f.onExec == nil {
		return nil, nil, nil
	}
	stdout, stderr, code := f.onExec(call)
	if code != 0 {
		return []byte(stdout), []byte(stderr), &ExitError{Code: code}
	}
	return []byte(stdout), []byte(stderr), nil
}

// add puts an instance into the fake as if it had been created earlier.
func (f *fakeIncus) add(name string, state fakeInstance) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.instances[name] = &state
}

// recorded returns the invocations so far and forgets them.
func (f *fakeIncus) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

// changes returns the recorded invocations that alter something, leaving
// out the queries and readiness probes whose number depends on timing.
func (f *fakeIncus) changes() []string {
	var changes []string
	for _, call := range f.recorded() {
		if !strings.HasPrefix(call, "list ") && !strings.HasPrefix(call, "remote list") && !strings.HasPrefix(call, "query ") && !strings.HasSuffix(call, " -- true") {
			changes = append(changes, call)
		}
	}
	return changes
}

// The settings every fake-backed test manager starts from.
const (
	testOnline  = "br-online"
	testOffline = "br-offline"
)

// testWorkspace is a real folder, made by TestMain, because Ensure creates
// the folders an instance mounts.
var testWorkspace string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "claw-vm-workspace-")
	if err != nil {
		panic(err)
	}
	testWorkspace = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// newTestManager returns a Manager that talks to the fake. adjust may
// change the options before they are checked.
func newTestManager(t *testing.T, fake *fakeIncus, adjust func(*Options)) *Manager {
	t.Helper()
	opts := Options{
		ConfDir:        t.TempDir(),
		Workspace:      testWorkspace,
		UID:            1000,
		GID:            1000,
		OnlineNetwork:  testOnline,
		OfflineNetwork: testOffline,
		Run:            fake.run,
	}
	if adjust != nil {
		adjust(&opts)
	}
	m, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Nothing real is starting up, so there is no reason to pause long
	// between two looks.
	m.pollStart, m.pollMax = time.Millisecond, time.Millisecond
	return m
}

// running is a running instance on the offline network that mounts the
// workspace.
func running(vm bool) fakeInstance {
	return fakeInstance{vm: vm, running: true, network: testOffline, workspace: testWorkspace}
}

func specTypeOf(state fakeInstance) string {
	if state.vm {
		return TypeVM
	}
	return TypeContainer
}

// upToDate gives an instance everything Ensure gives a box's instance,
// so that Ensure has nothing to change.
func upToDate(m *Manager, box string, state fakeInstance) fakeInstance {
	state.isolated = true
	state.disks = map[string]map[string]string{}
	state.workspace = ""
	for _, d := range m.devices(Spec{Box: box, Type: specTypeOf(state)}) {
		settings := map[string]string{"type": d.kind}
		for key, value := range d.settings {
			settings[key] = value
		}
		state.disks[d.name] = settings
	}
	return state
}
