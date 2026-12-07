package vm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewChecksOptions(t *testing.T) {
	valid := func() Options {
		return Options{
			ConfDir:        filepath.Join(t.TempDir(), "incus"),
			Workspace:      testWorkspace,
			UID:            1000,
			GID:            1000,
			OnlineNetwork:  testOnline,
			OfflineNetwork: testOffline,
		}
	}

	opts := valid()
	m, err := New(opts)
	if err != nil {
		t.Fatalf("New with valid options: %v", err)
	}
	if m.prefix != "claw-" {
		t.Errorf("default prefix = %q, want claw-", m.prefix)
	}
	if info, err := os.Stat(opts.ConfDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("ConfDir must be created with mode 0700: %v, %v", info, err)
	}

	tests := []struct {
		name    string
		break_  func(*Options)
		wantErr string
	}{
		{"relative ConfDir", func(o *Options) { o.ConfDir = "incus" }, "ConfDir"},
		{"ConfDir is the workspace", func(o *Options) { o.ConfDir = testWorkspace }, "inside the workspace"},
		{"ConfDir below the workspace", func(o *Options) { o.ConfDir = testWorkspace + "/.config/incus" }, "inside the workspace"},
		{"relative Workspace", func(o *Options) { o.Workspace = "home/claw" }, "Workspace"},
		{"unclean Workspace", func(o *Options) { o.Workspace = "/home/claw/../root" }, "Workspace"},
		{"root as the agent user", func(o *Options) { o.UID = 0 }, "unprivileged"},
		{"forgotten GID", func(o *Options) { o.GID = 0 }, "unprivileged"},
		{"no online network", func(o *Options) { o.OnlineNetwork = "" }, "OnlineNetwork"},
		{"network that looks like an option", func(o *Options) { o.OnlineNetwork = "--target=x" }, "OnlineNetwork"},
		{"one bridge for both", func(o *Options) { o.OfflineNetwork = o.OnlineNetwork }, "bridge of their own"},
		{"upper-case prefix", func(o *Options) { o.Prefix = "Claw-" }, "Prefix"},
		{"prefix too long for an instance name", func(o *Options) { o.Prefix = strings.Repeat("p", 23) }, "Prefix"},
		{"read-only folder outside the workspace", func(o *Options) { o.ReadOnly = []string{"/etc/claw"} }, "inside the workspace"},
		{"the whole workspace read-only", func(o *Options) { o.ReadOnly = []string{testWorkspace} }, "inside the workspace"},
		{"read-only folder among the states", func(o *Options) { o.ReadOnly = []string{testWorkspace + "/state/web"} }, "box states"},
		{"read-only folder over the share folder", func(o *Options) { o.ReadOnly = []string{testWorkspace + "/share"} }, "share folder"},
		{"mount from inside the workspace", func(o *Options) { o.Mounts = []Mount{{testWorkspace + "/memory", "/opt/memory"}} }, "overlaps the workspace"},
		{"mount of a folder holding the client configuration", func(o *Options) { o.Mounts = []Mount{{filepath.Dir(o.ConfDir), "/opt/x"}} }, "client configuration"},
		{"mount over the workspace", func(o *Options) { o.Mounts = []Mount{{"/etc/claw/skills", testWorkspace + "/skills"}} }, "cover part of the workspace"},
		{"mount at the root", func(o *Options) { o.Mounts = []Mount{{"/etc/claw/skills", "/"}} }, "below the root"},
		{"two mounts at one path", func(o *Options) { o.Mounts = []Mount{{"/etc/a", "/opt/a"}, {"/etc/b", "/opt/a"}} }, "two mounts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := valid()
			tt.break_(&opts)
			if _, err := New(opts); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("New: err = %v, want one mentioning %q", err, tt.wantErr)
			}
		})
	}
}

func TestNewRefusesAConfDirTheAgentCouldChange(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	if err := os.MkdirAll(filepath.Join(workspace, "sneaky"), 0o700); err != nil {
		t.Fatal(err)
	}
	opts := Options{Workspace: workspace, UID: 1000, GID: 1000, OnlineNetwork: testOnline}

	// A link that lives outside the workspace but leads into it.
	opts.ConfDir = filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(workspace, "sneaky"), opts.ConfDir); err != nil {
		t.Fatal(err)
	}
	if _, err := New(opts); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Errorf("ConfDir linked into the workspace: err = %v", err)
	}

	opts.ConfDir = filepath.Join(base, "shared")
	if err := os.Mkdir(opts.ConfDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(opts.ConfDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := New(opts); err == nil || !strings.Contains(err.Error(), "writable by others") {
		t.Errorf("group-writable ConfDir: err = %v", err)
	}
}

// The kernel's home is the agent's workspace, so incus must be pointed at the
// kernel's private configuration and given no way back to the one in HOME.
func TestIncusRunsWithAPrivateConfiguration(t *testing.T) {
	t.Setenv("HOME", "/home/claw")
	t.Setenv("XDG_CONFIG_HOME", "/home/claw/.config")
	t.Setenv("INCUS_PROJECT", "default")
	m := newTestManager(t, newFake(), nil)

	want := []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "INCUS_CONF=" + m.confDir}
	if got := m.incusCommand(context.Background(), "list").Env; !slices.Equal(got, want) {
		t.Errorf("environment of an incus call = %q\nwant %q", got, want)
	}

	cmd := m.Command(context.Background(), "web", ExecOptions{}, "mcp-server", "--stdio")
	if !slices.Equal(cmd.Env, want) {
		t.Errorf("environment of Command = %q\nwant %q", cmd.Env, want)
	}
	wantArgs := "incus exec claw-web --force-noninteractive --user 1000 --group 1000 --cwd " + testWorkspace + "/state/web -- mcp-server --stdio"
	if got := strings.Join(cmd.Args, " "); got != wantArgs {
		t.Errorf("Command runs  %s\nwant          %s", got, wantArgs)
	}
	if cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
		t.Error("Command must leave the standard streams for the caller")
	}

	if cmd := m.Command(context.Background(), "Web; rm -rf /", ExecOptions{}, "true"); cmd.Err == nil || cmd.Start() == nil {
		t.Error("Command with an invalid box must fail to start")
	}
}

// loadListing makes the fake answer with a listing captured from a real
// Incus 7.7: a booting VM (cad), a running container (default), a stopped
// one (doc), a running VM (web) and somebody else's instance (scratch-box).
func loadListing(t *testing.T, fake *fakeIncus) {
	t.Helper()
	listing, err := os.ReadFile(filepath.Join("testdata", "list.json"))
	if err != nil {
		t.Fatal(err)
	}
	fake.listing = listing
}

func TestStatusReadsIncusListing(t *testing.T) {
	fake := newFake()
	loadListing(t, fake)
	m := newTestManager(t, fake, nil)
	ctx := context.Background()

	tests := []struct {
		box  string
		want Status
	}{
		{"default", Status{Box: "default", Name: "claw-default", Exists: true, Running: true, Type: TypeContainer, IPv4: "10.0.0.102", Network: "incusbr-961"}},
		{"doc", Status{Box: "doc", Name: "claw-doc", Exists: true, Type: TypeContainer, Network: "incusbr-961"}},
		// Inside a VM the interface is called enp5s0, not eth0.
		{"web", Status{Box: "web", Name: "claw-web", Exists: true, Running: true, Type: TypeVM, IPv4: "10.0.0.19", Network: "incusbr-961"}},
		// Before its agent is up a VM only shows an IPv6 address.
		{"cad", Status{Box: "cad", Name: "claw-cad", Exists: true, Running: true, Type: TypeVM, Network: "incusbr-961"}},
		{"missing", Status{Box: "missing", Name: "claw-missing"}},
	}
	for _, tt := range tests {
		got, err := m.Status(ctx, tt.box)
		if err != nil || got != tt.want {
			t.Errorf("Status(%s) = %+v, %v\nwant %+v", tt.box, got, err, tt.want)
		}
	}

	// The name is matched exactly: a bare word would also match every
	// instance whose name merely starts with it.
	if calls := fake.recorded(); calls[0] != "list ^claw-default$ --format json" {
		t.Errorf("Status ran %q", calls[0])
	}
}

func TestListKeepsOnlyOurInstances(t *testing.T) {
	fake := newFake()
	loadListing(t, fake)
	// The listed instances mount this manager's workspace, except one of
	// the same prefix that another kernel in the project made: it mounts
	// its own workspace, and List must never offer it for deletion.
	var listed []map[string]any
	if err := json.Unmarshal(bytes.ReplaceAll(fake.listing, []byte(`"/home/claw"`), []byte(strconv.Quote(testWorkspace))), &listed); err != nil {
		t.Fatal(err)
	}
	stranger, _ := json.Marshal(listed[0])
	var other map[string]any
	json.Unmarshal(bytes.ReplaceAll(stranger, []byte(strconv.Quote(testWorkspace)), []byte(`"/home/someone/.cache/claw-it-1"`)), &other)
	other["name"] = "claw-stranger"
	halfMade := map[string]any{"name": "claw-half", "status": "Stopped", "type": "container", "expanded_devices": map[string]any{}}
	fake.listing, _ = json.Marshal(append(listed, other, halfMade))
	m := newTestManager(t, fake, nil)

	statuses, err := m.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, status := range statuses {
		names = append(names, status.Name)
	}
	if got := strings.Join(names, ","); got != "claw-cad,claw-default,claw-doc,claw-web" {
		t.Errorf("List = %s; scratch-box, claw-stranger and claw-half are not ours and must be left out", got)
	}
	if calls := fake.recorded(); calls[0] != "list ^claw- --format json" {
		t.Errorf("List ran %q", calls[0])
	}
}

func TestAddress(t *testing.T) {
	fake := newFake()
	loadListing(t, fake)
	m := newTestManager(t, fake, nil)
	ctx := context.Background()

	if got, err := m.Address(ctx, "web"); err != nil || got != "10.0.0.19" {
		t.Errorf("Address(web) = %q, %v", got, err)
	}
	if _, err := m.Address(ctx, "doc"); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Address of a stopped instance: err = %v, want ErrNotRunning", err)
	}
	if _, err := m.Address(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Address of a missing instance: err = %v, want ErrNotFound", err)
	}
	if _, err := m.Address(ctx, "cad"); err == nil || !strings.Contains(err.Error(), "no IPv4 address yet") {
		t.Errorf("Address of a booting VM: err = %v", err)
	}
}

// An instance running Docker has a second global address on docker0, which
// sorts before eth0. The address to use is the one on the interface Incus
// attached, recognised by its hardware address.
func TestAddressIgnoresBridgesInsideTheInstance(t *testing.T) {
	fake := newFake()
	fake.listing = []byte(`[{
		"name": "claw-web", "status": "Running", "type": "container",
		"expanded_config": {"volatile.eth0.hwaddr": "10:66:6a:80:df:2e"},
		"state": {"network": {
			"docker0": {"hwaddr": "02:42:5c:11:22:33", "addresses": [{"family": "inet", "address": "172.17.0.1", "scope": "global"}]},
			"eth0": {"hwaddr": "10:66:6a:80:df:2e", "addresses": [
				{"family": "inet6", "address": "fd42::1", "scope": "global"},
				{"family": "inet", "address": "10.0.0.102", "scope": "global"}]},
			"lo": {"hwaddr": "", "addresses": [{"family": "inet", "address": "127.0.0.1", "scope": "local"}]}
		}}
	}]`)
	m := newTestManager(t, fake, nil)

	if got, err := m.Address(context.Background(), "web"); err != nil || got != "10.0.0.102" {
		t.Errorf("Address = %q, %v; want the address on eth0", got, err)
	}
}

func TestQueryFailuresAreNotMistakenForAMissingInstance(t *testing.T) {
	fake := newFake()
	fake.fail["list"] = `Get "http://unix.socket/1.0": dial unix /var/lib/incus/unix.socket.user: connect: connection refused`
	m := newTestManager(t, fake, nil)

	_, err := m.Status(context.Background(), "web")
	if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("Status with Incus down: err = %v, want incus's own message", err)
	}

	fake.fail = map[string]string{}
	fake.listing = []byte("To start your first container, try: incus launch")
	if _, err := m.Status(context.Background(), "web"); err == nil {
		t.Error("Status accepted output that is not JSON")
	}
}

// mountsOf lists the device commands Ensure runs for a new instance of a
// box with the test manager's options.
func mountsOf(name, box string) []string {
	w := testWorkspace
	return []string{
		"config device add " + name + " workspace disk source=" + w + " path=" + w + " readonly=true",
		"config device add " + name + " state disk source=" + w + "/state/.views/" + box + " path=" + w + "/state readonly=true",
		"config device add " + name + " home disk source=" + w + "/state/" + box + " path=" + w + "/state/" + box,
		"config device add " + name + " share disk source=" + w + "/share/" + box + " path=" + w + "/share/" + box,
		"config device add " + name + " " + deviceName(readOnlyPrefix, w+"/memory") + " disk source=" + w + "/memory path=" + w + "/memory readonly=true",
		"config device add " + name + " " + deviceName(mountPrefix, "/opt/skills") + " disk source=/usr/share path=/opt/skills readonly=true",
		"config device set " + name + " eth0 security.port_isolation=true",
	}
}

// withMounts gives a test manager a read-only folder and a mount.
func withMounts(o *Options) {
	o.ReadOnly = []string{testWorkspace + "/memory"}
	o.Mounts = []Mount{{Source: "/usr/share", Path: "/opt/skills"}}
}

func TestEnsureCreates(t *testing.T) {
	tests := []struct {
		name string
		spec Spec
		want []string
	}{
		{
			"an offline container without limits",
			Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"},
			slices.Concat(
				[]string{"init images:debian/13 claw-doc --network br-offline --config user.claw.building=true"},
				mountsOf("claw-doc", "doc"),
				[]string{"start claw-doc"},
			),
		},
		{
			"an online virtual machine with limits",
			Spec{Box: "web", Type: TypeVM, Image: "images:debian/13", Internet: true, CPU: 4, Memory: "4GiB", Disk: "20GiB"},
			slices.Concat(
				[]string{"init images:debian/13 claw-web --network br-online --vm --config user.claw.building=true --config limits.cpu=4 --config limits.memory=4GiB --device root,size=20GiB"},
				mountsOf("claw-web", "web"),
				[]string{"start claw-web"},
			),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFake()
			m := newTestManager(t, fake, withMounts)

			created, err := m.Ensure(context.Background(), tt.spec)
			if err != nil || !created {
				t.Fatalf("Ensure = %v, %v; want a new instance", created, err)
			}
			// The workspace has to be attached before the first start.
			if got := fake.changes(); !slices.Equal(got, tt.want) {
				t.Errorf("Ensure ran\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}

			created, err = m.Ensure(context.Background(), tt.spec)
			if err != nil || created {
				t.Errorf("second Ensure = %v, %v; want nothing new", created, err)
			}
			if got := fake.changes(); len(got) != 0 {
				t.Errorf("second Ensure changed something: %v", got)
			}
			// The folders the instance mounts are there, the box's
			// own home showing through its view.
			for _, folder := range []string{"state/" + tt.spec.Box, "state/.views/" + tt.spec.Box + "/" + tt.spec.Box, "share/" + tt.spec.Box, "memory"} {
				if info, err := os.Stat(filepath.Join(testWorkspace, folder)); err != nil || !info.IsDir() {
					t.Errorf("%s was not created: %v", folder, err)
				}
			}
		})
	}
}

// An instance made by an earlier version lacks the newer mounts and the
// network isolation. Ensure adds them, with the instance stopped, so that a
// virtual machine mounts them in the right order, and starts it again.
func TestEnsureBringsAnOlderInstanceUpToDate(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, withMounts)
	older := running(true)
	older.disks = map[string]map[string]string{
		// A folder the kernel no longer names, and one that was writable.
		deviceName(readOnlyPrefix, testWorkspace+"/old"):    {"type": "disk", "source": testWorkspace + "/old", "path": testWorkspace + "/old", "readonly": "true"},
		deviceName(readOnlyPrefix, testWorkspace+"/memory"): {"type": "disk", "source": testWorkspace + "/memory", "path": testWorkspace + "/memory"},
		// Somebody else's device is left alone.
		"gpu": {"type": "gpu"},
	}
	fake.add("claw-doc", older)

	created, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeVM, Image: "images:debian/13"})
	if err != nil || created {
		t.Fatalf("Ensure = %v, %v; want the existing instance", created, err)
	}
	memory := deviceName(readOnlyPrefix, testWorkspace+"/memory")
	want := slices.Concat(
		[]string{"stop claw-doc --timeout 60",
			"config device remove claw-doc " + deviceName(readOnlyPrefix, testWorkspace+"/old"),
			"config device remove claw-doc " + memory,
			"config device remove claw-doc workspace"},
		mountsOf("claw-doc", "doc"),
		[]string{"start claw-doc"},
	)
	slices.SortFunc(want[1:4], strings.Compare)
	if got := fake.changes(); !slices.Equal(got, want) {
		t.Errorf("Ensure ran\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if !fake.instances["claw-doc"].running {
		t.Error("the instance was left stopped")
	}
	if _, kept := fake.instances["claw-doc"].disks["gpu"]; !kept {
		t.Error("a device Claw did not add was removed")
	}
	if created, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeVM, Image: "images:debian/13"}); err != nil || created {
		t.Fatalf("second Ensure = %v, %v", created, err)
	}
	if got := fake.changes(); len(got) != 0 {
		t.Errorf("an instance brought up to date was changed again: %v", got)
	}
}

// A folder inside the workspace that is a link could mount anything the
// link points at, such as another box's home, in place of the folder.
func TestEnsureRefusesToMountThroughALink(t *testing.T) {
	if err := os.MkdirAll(filepath.Join(testWorkspace, "state", "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"state/web", filepath.Join(testWorkspace, "state", "web")} {
		t.Run("to "+target, func(t *testing.T) {
			fake := newFake()
			m := newTestManager(t, fake, func(o *Options) { o.ReadOnly = []string{testWorkspace + "/linked"} })
			link := filepath.Join(testWorkspace, "linked")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(link)

			_, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"})
			if err == nil || !strings.Contains(err.Error(), link) {
				t.Errorf("Ensure: err = %v, want a refusal to mount through the link", err)
			}
			if got := fake.changes(); len(got) != 0 {
				t.Errorf("Ensure ran %v", got)
			}
		})
	}
}

func TestEnsureNeedsTheMountedHostFolders(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, func(o *Options) { o.Mounts = []Mount{{Source: "/nonexistent/skills", Path: "/opt/skills"}} })
	_, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"})
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/skills") || !strings.Contains(err.Error(), "bootstrap") {
		t.Errorf("Ensure: err = %v, want the missing folder named and how to fix it", err)
	}
}

func TestEnsureStartsAStoppedInstance(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, nil)
	stopped := upToDate(m, "doc", running(false))
	stopped.running = false
	fake.add("claw-doc", stopped)

	created, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"})
	if err != nil || created {
		t.Fatalf("Ensure = %v, %v", created, err)
	}
	if got := fake.changes(); !slices.Equal(got, []string{"start claw-doc"}) {
		t.Errorf("Ensure ran %v, want only a start", got)
	}
}

func TestEnsureRefusesAnInstanceThatDiffersFromItsSpec(t *testing.T) {
	spec := Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"}
	tests := []struct {
		name     string
		existing fakeInstance
		wantErr  string
	}{
		{"another type", fakeInstance{vm: true, running: true, network: testOffline, workspace: testWorkspace}, "it is a vm, the spec asks for a container"},
		{"online instead of offline", fakeInstance{running: true, network: testOnline, workspace: testWorkspace}, `it is on network "br-online", the spec asks for "br-offline"`},
		{"left without the workspace by an interrupted creation", fakeInstance{network: testOffline}, "does not mount the workspace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFake()
			fake.add("claw-doc", tt.existing)
			m := newTestManager(t, fake, nil)

			created, err := m.Ensure(context.Background(), spec)
			if created || !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), "rebuild") {
				t.Errorf("Ensure = %v, %v; want ErrMismatch saying %q and to rebuild", created, err, tt.wantErr)
			}
			if got := fake.changes(); len(got) != 0 {
				t.Errorf("a mismatching instance must be left alone, but Ensure ran %v", got)
			}
		})
	}
}

// If Claw stops while "incus init" runs, Incus may finish the instance
// on its own: stopped, without its mounts, but carrying the building mark
// the init gave it. Ensure deletes it and makes it afresh, so the box is
// built with no one's help.
func TestEnsureRecreatesAnInstanceWhoseCreationWasInterrupted(t *testing.T) {
	fake := newFake()
	fake.add("claw-doc", fakeInstance{network: testOffline, config: map[string]string{buildingKey: "true"}})
	m := newTestManager(t, fake, withMounts)

	created, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"})
	if err != nil || !created {
		t.Fatalf("Ensure = %v, %v; want the instance made afresh", created, err)
	}
	want := slices.Concat(
		[]string{"delete --force claw-doc", "init images:debian/13 claw-doc --network br-offline --config user.claw.building=true"},
		mountsOf("claw-doc", "doc"),
		[]string{"start claw-doc"},
	)
	if got := fake.changes(); !slices.Equal(got, want) {
		t.Errorf("Ensure ran\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// The mark stays until the build is over, then Finished removes it; an
// instance without it, made by an earlier version, is left alone.
func TestFinishedRemovesTheBuildingMark(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, nil)
	spec := Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"}
	if _, err := m.Ensure(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	fake.changes()

	if err := m.Finished(context.Background(), "doc"); err != nil {
		t.Fatalf("Finished: %v", err)
	}
	if got := fake.changes(); !slices.Equal(got, []string{"config unset claw-doc " + buildingKey}) {
		t.Errorf("Finished ran %v, want the mark unset", got)
	}
	if err := m.Finished(context.Background(), "doc"); err != nil {
		t.Fatalf("Finished again: %v", err)
	}
	if got := fake.changes(); len(got) != 0 {
		t.Errorf("Finished on an instance without the mark ran %v, want nothing", got)
	}
	if err := m.Finished(context.Background(), "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Finished on a box without an instance = %v, want ErrNotFound", err)
	}
}

func TestEnsureNeverPutsAnOfflineBoxOnline(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, func(o *Options) { o.OfflineNetwork = "" })

	_, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"})
	if err == nil || !strings.Contains(err.Error(), "no offline network is configured") {
		t.Errorf("offline spec without an offline network: err = %v", err)
	}
	if calls := fake.recorded(); len(calls) != 0 {
		t.Errorf("incus was run although the spec cannot be met: %v", calls)
	}

	// The same manager still serves boxes that are online.
	if created, err := m.Ensure(context.Background(), Spec{Box: "web", Type: TypeContainer, Image: "images:debian/13", Internet: true}); err != nil || !created {
		t.Errorf("online spec = %v, %v", created, err)
	}
}

func TestEnsureChecksTheSpec(t *testing.T) {
	good := Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13", Internet: true}
	tests := []struct {
		name    string
		break_  func(*Spec)
		wantErr string
	}{
		{"unknown type", func(s *Spec) { s.Type = "spaceship" }, "type"},
		{"Incus's own word for a VM", func(s *Spec) { s.Type = "virtual-machine" }, "type"},
		{"no image", func(s *Spec) { s.Image = "" }, "image"},
		{"image that is an option", func(s *Spec) { s.Image = "--config=security.privileged=true" }, "image"},
		{"image with a space", func(s *Spec) { s.Image = "images:debian/13 extra" }, "image"},
		{"negative cpu", func(s *Spec) { s.CPU = -1 }, "cpu"},
		{"memory in words", func(s *Spec) { s.Memory = "lots" }, "memory"},
		// A comma would add further settings to the root disk device.
		{"disk smuggling a device setting", func(s *Spec) { s.Disk = "20GiB,source=/etc" }, "disk"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFake()
			m := newTestManager(t, fake, nil)
			spec := good
			tt.break_(&spec)

			if _, err := m.Ensure(context.Background(), spec); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Ensure: err = %v, want one about the %s", err, tt.wantErr)
			}
			if calls := fake.recorded(); len(calls) != 0 {
				t.Errorf("incus was run for a bad spec: %v", calls)
			}
		})
	}
}

// A new VM runs before it has an address and before its agent answers.
// Ensure must not return until both are there.
func TestEnsureWaitsUntilTheInstanceIsUsable(t *testing.T) {
	fake := newFake()
	fake.noAddressFor = 3 // one listing finds the instance missing, two find it without address
	fake.agentDownFor = 2
	m := newTestManager(t, fake, nil)

	created, err := m.Ensure(context.Background(), Spec{Box: "web", Type: TypeVM, Image: "images:debian/13", Internet: true})
	if err != nil || !created {
		t.Fatalf("Ensure = %v, %v", created, err)
	}
	probes := 0
	for _, call := range fake.recorded() {
		if call == "exec claw-web --force-noninteractive -- true" {
			probes++
		}
	}
	if probes != 3 || fake.noAddressFor != 0 {
		t.Errorf("Ensure returned after %d probes (want 3: two refused, one answered) with %d address-less listings left", probes, fake.noAddressFor)
	}
}

func TestEnsureGivesUpWhenTheInstanceNeverAnswers(t *testing.T) {
	fake := newFake()
	fake.agentDownFor = 1 << 30
	m := newTestManager(t, fake, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	created, err := m.Ensure(ctx, Spec{Box: "web", Type: TypeVM, Image: "images:debian/13", Internet: true})
	if created || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "does not run commands") {
		t.Errorf("Ensure = %v, %v; want a timeout that says what was missing", created, err)
	}
	// The instance never got its recipe, so it must not survive to be
	// taken for a finished one. The deletion runs after ctx has ended.
	if calls := fake.changes(); calls[len(calls)-1] != "delete --force claw-web" {
		t.Errorf("the unusable instance was not deleted: %v", calls)
	}
	if status, _ := m.Status(context.Background(), "web"); status.Exists {
		t.Error("the unusable instance still exists")
	}
}

func TestEnsureDeletesAHalfMadeInstance(t *testing.T) {
	spec := Spec{Box: "cad", Type: TypeVM, Image: "images:debian/13", Internet: true}
	tests := []struct {
		failing string
		message string
	}{
		{"config device add", "Failed to add device: source path is not allowed"},
		{"start", "Failed to start instance: KVM is not available"},
	}
	for _, tt := range tests {
		t.Run(tt.failing+" fails", func(t *testing.T) {
			fake := newFake()
			fake.fail[tt.failing] = tt.message
			m := newTestManager(t, fake, nil)

			created, err := m.Ensure(context.Background(), spec)
			if created || err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("Ensure = %v, %v; want incus's message", created, err)
			}
			calls := fake.changes()
			if calls[len(calls)-1] != "delete --force claw-cad" {
				t.Errorf("the half-made instance was not deleted: %v", calls)
			}
			if len(fake.instances) != 0 {
				t.Errorf("instances left behind: %v", fake.instances)
			}

			// With the cause gone, the next Ensure starts from scratch.
			fake.fail = map[string]string{}
			if created, err := m.Ensure(context.Background(), spec); err != nil || !created {
				t.Errorf("Ensure after the failure = %v, %v; want a new instance", created, err)
			}
		})
	}

	t.Run("init fails", func(t *testing.T) {
		fake := newFake()
		fake.fail["init"] = "Image not found"
		m := newTestManager(t, fake, nil)

		if _, err := m.Ensure(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "Image not found") {
			t.Fatalf("Ensure: err = %v", err)
		}
		// Nothing was made, and what incus refused to create may be
		// somebody else's instance: there is nothing to delete.
		if calls := fake.changes(); len(calls) != 1 {
			t.Errorf("Ensure ran %v, want only the failed init", calls)
		}
	})
}

func TestEnsureRestoresAMissingImagesRemote(t *testing.T) {
	fake := newFake()
	fake.withoutImagesRemote = true
	m := newTestManager(t, fake, nil)

	if _, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13", Internet: true}); err != nil {
		t.Fatal(err)
	}
	want := "remote add images https://images.linuxcontainers.org --protocol simplestreams --public"
	if calls := fake.changes(); calls[0] != want || !strings.HasPrefix(calls[1], "init ") {
		t.Errorf("Ensure ran %v\nwant %q before the init", calls, want)
	}

	// An image from elsewhere does not need the public image server.
	if _, err := m.Ensure(context.Background(), Spec{Box: "cad", Type: TypeContainer, Image: "local:base", Internet: true}); err != nil {
		t.Fatal(err)
	}
	if calls := fake.changes(); !strings.HasPrefix(calls[0], "init local:base ") {
		t.Errorf("Ensure with a local image ran %v", calls)
	}
}

func TestConcurrentEnsureCreatesOnce(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, nil)
	spec := Spec{Box: "web", Type: TypeContainer, Image: "images:debian/13", Internet: true}

	const callers = 8
	results := make(chan bool, callers)
	var group sync.WaitGroup
	for range callers {
		group.Go(func() {
			created, err := m.Ensure(context.Background(), spec)
			if err != nil {
				t.Errorf("Ensure: %v", err)
			}
			results <- created
		})
	}
	group.Wait()
	close(results)

	creations := 0
	for created := range results {
		if created {
			creations++
		}
	}
	if creations != 1 {
		t.Errorf("%d of %d callers were told they created the instance, want exactly 1", creations, callers)
	}
}

func TestWaitingForAnotherOperationRespectsTheContext(t *testing.T) {
	m := newTestManager(t, newFake(), nil)
	release, err := m.locks.acquire(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if err := m.Delete(ctx, "web"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Delete while the box is busy: err = %v, want a timeout", err)
	}
	// Another box is not held up.
	if err := m.Delete(context.Background(), "doc"); err != nil {
		t.Errorf("Delete of another box: %v", err)
	}
	release()
	if err := m.Delete(context.Background(), "web"); err != nil {
		t.Errorf("Delete after the release: %v", err)
	}
}

func TestInvalidBoxNamesAreRejected(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, nil)
	ctx := context.Background()

	for _, bad := range []string{"", "Web", "9lives", "-web", "web_1", "web/../doc", "web doc", "--force", "web;id", strings.Repeat("a", 42)} {
		attempts := map[string]error{
			"Status":         second(m.Status(ctx, bad)),
			"Address":        second(m.Address(ctx, bad)),
			"Exec":           second(m.Exec(ctx, bad, ExecOptions{}, "true")),
			"Ensure":         second(m.Ensure(ctx, Spec{Box: bad, Type: TypeContainer, Image: "images:debian/13", Internet: true})),
			"Start":          m.Start(ctx, bad),
			"Restart":        m.Restart(ctx, bad, true),
			"Delete":         m.Delete(ctx, bad),
			"CheckWorkspace": m.CheckWorkspace(ctx, bad),
			"Command":        m.Command(ctx, bad, ExecOptions{}, "true").Err,
		}
		for method, err := range attempts {
			if err == nil || !strings.Contains(err.Error(), "invalid box name") {
				t.Errorf("%s(%q): err = %v, want the name refused", method, bad, err)
			}
		}
	}
	if calls := fake.recorded(); len(calls) != 0 {
		t.Errorf("incus was run with an invalid name: %v", calls)
	}

	for _, good := range []string{"web", "cad", "doc", "default", "gis-2", "a"} {
		if _, err := m.Status(ctx, good); err != nil {
			t.Errorf("Status(%q): %v", good, err)
		}
	}
}

// second drops the first of two results, to collect errors in one place.
func second[T any](_ T, err error) error { return err }

func TestExecBuildsTheCommand(t *testing.T) {
	tests := []struct {
		name    string
		opts    ExecOptions
		command []string
		want    string
	}{
		{
			"the agent user, starting in its box's state",
			ExecOptions{},
			[]string{"id", "-u"},
			"exec claw-default --force-noninteractive --user 1000 --group 1000 --cwd " + testWorkspace + "/state/default -- id -u",
		},
		{
			"root, starting in its home",
			ExecOptions{Root: true},
			[]string{"apt-get", "install", "--yes", "chromium"},
			"exec claw-default --force-noninteractive --user 0 --group 0 -- apt-get install --yes chromium",
		},
		{
			"environment in a fixed order, and a working directory",
			ExecOptions{Dir: "/home/claw/.claw/state/default/tasks/7", Env: map[string]string{"ZED": "last", "HOME": "/home/claw/.claw/state/default", "EMPTY": ""}},
			[]string{"sh", "-c", "echo $HOME"},
			"exec claw-default --force-noninteractive --user 1000 --group 1000 --cwd /home/claw/.claw/state/default/tasks/7 " +
				"--env EMPTY= --env HOME=/home/claw/.claw/state/default --env ZED=last -- sh -c echo $HOME",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFake()
			fake.add("claw-default", running(false))
			m := newTestManager(t, fake, nil)

			if _, err := m.Exec(context.Background(), "default", tt.opts, tt.command...); err != nil {
				t.Fatal(err)
			}
			if calls := fake.recorded(); len(calls) != 1 || calls[0] != tt.want {
				t.Errorf("Exec ran  %v\nwant      %s", calls, tt.want)
			}
		})
	}
}

func TestExecRefusesWhatItCannotPassOn(t *testing.T) {
	fake := newFake()
	fake.add("claw-default", running(false))
	m := newTestManager(t, fake, nil)
	ctx := context.Background()

	if _, err := m.Exec(ctx, "default", ExecOptions{}); err == nil {
		t.Error("Exec accepted an empty command")
	}
	for _, name := range []string{"", "A=B", "has space", "1ST"} {
		if _, err := m.Exec(ctx, "default", ExecOptions{Env: map[string]string{name: "x"}}, "true"); err == nil {
			t.Errorf("Exec accepted the environment variable name %q", name)
		}
	}
	if calls := fake.recorded(); len(calls) != 0 {
		t.Errorf("incus was run anyway: %v", calls)
	}
}

func TestExecPassesInputAndReturnsOutput(t *testing.T) {
	fake := newFake()
	fake.add("claw-default", running(false))
	fake.onExec = func(call execCall) (string, string, int) {
		return strings.ToUpper(call.stdin), "a warning\n", 0
	}
	m := newTestManager(t, fake, nil)

	result, err := m.Exec(context.Background(), "default", ExecOptions{Stdin: strings.NewReader("hello")}, "tr", "a-z", "A-Z")
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Stdout) != "HELLO" || string(result.Stderr) != "a warning\n" || result.ExitCode != 0 {
		t.Errorf("Exec = %q, %q, %d", result.Stdout, result.Stderr, result.ExitCode)
	}
}

// "incus exec" exits with the command's status, and with 1 or 255 and an
// "Error:" line when incus itself fails. Only the second kind is a Go error.
func TestExecTellsACommandsFailureFromIncuss(t *testing.T) {
	ctx := context.Background()

	t.Run("the command fails", func(t *testing.T) {
		outcomes := []struct {
			stderr string
			code   int
		}{
			{"grep: no match\n", 1},
			{"", 3},
			{"Error: Command not found\n", 127},
			{"", 137},
			// Looks exactly like incus failing, but the instance is fine,
			// so it was the command that said this.
			{"Error: Instance not found\n", 1},
			{"Error: something else\n", 255},
		}
		for _, outcome := range outcomes {
			fake := newFake()
			fake.add("claw-default", running(false))
			fake.onExec = func(execCall) (string, string, int) { return "partial output", outcome.stderr, outcome.code }
			m := newTestManager(t, fake, nil)

			result, err := m.Exec(ctx, "default", ExecOptions{}, "tool")
			if err != nil || result.ExitCode != outcome.code || string(result.Stdout) != "partial output" || string(result.Stderr) != outcome.stderr {
				t.Errorf("command exiting %d with %q: Exec = %+v, %v; want the status and output and no error", outcome.code, outcome.stderr, result, err)
			}
		}
	})

	t.Run("there is no instance", func(t *testing.T) {
		m := newTestManager(t, newFake(), nil)
		if _, err := m.Exec(ctx, "default", ExecOptions{}, "true"); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("the instance is stopped", func(t *testing.T) {
		fake := newFake()
		fake.add("claw-default", fakeInstance{network: testOffline, workspace: testWorkspace})
		m := newTestManager(t, fake, nil)
		if _, err := m.Exec(ctx, "default", ExecOptions{}, "true"); !errors.Is(err, ErrNotRunning) {
			t.Errorf("err = %v, want ErrNotRunning", err)
		}
	})

	t.Run("the VM's agent is down", func(t *testing.T) {
		fake := newFake()
		fake.add("claw-web", running(true))
		fake.onExec = func(execCall) (string, string, int) { return "", "Error: VM agent isn't currently running\n", 255 }
		m := newTestManager(t, fake, nil)
		if _, err := m.Exec(ctx, "web", ExecOptions{}, "id"); !errors.Is(err, ErrNotReady) {
			t.Errorf("err = %v, want ErrNotReady", err)
		}
	})

	t.Run("Incus cannot be reached", func(t *testing.T) {
		fake := newFake()
		fake.fail["exec"] = "dial unix /var/lib/incus/unix.socket.user: connect: connection refused"
		fake.fail["list"] = "dial unix /var/lib/incus/unix.socket.user: connect: connection refused"
		m := newTestManager(t, fake, nil)
		if _, err := m.Exec(ctx, "default", ExecOptions{}, "true"); err == nil || !strings.Contains(err.Error(), "connection refused") {
			t.Errorf("err = %v, want incus's message", err)
		}
	})

	t.Run("incus cannot be run", func(t *testing.T) {
		m := newTestManager(t, newFake(), func(o *Options) {
			o.Run = func(context.Context, io.Reader, ...string) ([]byte, []byte, error) {
				return nil, nil, errors.New(`exec: "incus": executable file not found in $PATH`)
			}
		})
		if _, err := m.Exec(ctx, "default", ExecOptions{}, "true"); err == nil || !strings.Contains(err.Error(), "executable file not found") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestStartRestartDelete(t *testing.T) {
	ctx := context.Background()
	stopped := fakeInstance{network: testOffline, workspace: testWorkspace}

	t.Run("Start", func(t *testing.T) {
		fake := newFake()
		fake.add("claw-doc", stopped)
		m := newTestManager(t, fake, nil)

		if err := m.Start(ctx, "doc"); err != nil {
			t.Fatal(err)
		}
		// incus refuses to start a running instance, so the second Start
		// must not ask it to.
		if err := m.Start(ctx, "doc"); err != nil {
			t.Fatal(err)
		}
		if got := fake.changes(); !slices.Equal(got, []string{"start claw-doc"}) {
			t.Errorf("two Starts ran %v, want one start", got)
		}
		if err := m.Start(ctx, "missing"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Start of a missing instance: err = %v, want ErrNotFound", err)
		}
	})

	t.Run("Restart", func(t *testing.T) {
		fake := newFake()
		fake.add("claw-web", running(true))
		fake.add("claw-doc", stopped)
		fake.agentDownFor = 2 // a restarted VM needs its agent again
		m := newTestManager(t, fake, nil)

		if err := m.Restart(ctx, "web", false); err != nil {
			t.Fatal(err)
		}
		if err := m.Restart(ctx, "web", true); err != nil {
			t.Fatal(err)
		}
		// incus refuses to restart a stopped instance; it is started.
		if err := m.Restart(ctx, "doc", true); err != nil {
			t.Fatal(err)
		}
		want := []string{"restart claw-web", "restart claw-web --force", "start claw-doc"}
		if got := fake.changes(); !slices.Equal(got, want) {
			t.Errorf("Restart ran %v\nwant %v", got, want)
		}
		if fake.agentDownFor != 0 {
			t.Error("Restart returned before the agent answered")
		}
		if err := m.Restart(ctx, "missing", true); !errors.Is(err, ErrNotFound) {
			t.Errorf("Restart of a missing instance: err = %v, want ErrNotFound", err)
		}
	})

	t.Run("Delete", func(t *testing.T) {
		fake := newFake()
		fake.add("claw-web", running(true))
		m := newTestManager(t, fake, nil)

		for range 2 { // the second time there is nothing left to delete
			if err := m.Delete(ctx, "web"); err != nil {
				t.Fatal(err)
			}
		}
		if got := fake.changes(); !slices.Equal(got, []string{"delete --force claw-web", "delete --force claw-web"}) {
			t.Errorf("Delete ran %v", got)
		}
		if status, err := m.Status(ctx, "web"); err != nil || status.Exists {
			t.Errorf("Status after Delete = %+v, %v", status, err)
		}

		fake.fail["delete"] = "Failed to delete: storage pool is unavailable"
		if err := m.Delete(ctx, "web"); err == nil || !strings.Contains(err.Error(), "storage pool is unavailable") {
			t.Errorf("a failing delete must be reported: err = %v", err)
		}
	})
}

func TestCheckWorkspace(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the check compares against an unprivileged user")
	}
	workspace := t.TempDir()
	// Ensure makes the box's state; here it is made by hand.
	state := filepath.Join(workspace, "state", "default")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	// writeProbe plays the instance: it performs the write that the
	// command asks for, here on the host's own file system.
	writeProbe := func(call execCall) (string, string, int) {
		if err := os.WriteFile(call.command[len(call.command)-1], []byte(call.stdin), 0o644); err != nil {
			return "", err.Error(), 1
		}
		return "", "", 0
	}
	manager := func(fake *fakeIncus, uid int) *Manager {
		fake.add("claw-default", running(false))
		return newTestManager(t, fake, func(o *Options) { o.Workspace, o.UID, o.GID = workspace, uid, os.Getgid() })
	}
	ctx := context.Background()

	t.Run("shared and owned by the agent", func(t *testing.T) {
		fake := newFake()
		fake.onExec = writeProbe
		if err := manager(fake, os.Getuid()).CheckWorkspace(ctx, "default"); err != nil {
			t.Errorf("CheckWorkspace: %v", err)
		}
		call := fake.recorded()[0]
		if !strings.HasPrefix(call, "exec claw-default --force-noninteractive --user "+strconv.Itoa(os.Getuid())+" ") {
			t.Errorf("the probe must be written as the agent user, got %q", call)
		}
	})

	t.Run("owned by somebody else on the host", func(t *testing.T) {
		fake := newFake()
		fake.onExec = writeProbe
		err := manager(fake, os.Getuid()+1).CheckWorkspace(ctx, "default")
		if err == nil || !strings.Contains(err.Error(), "id mapping") {
			t.Errorf("err = %v, want the ownership explained", err)
		}
	})

	t.Run("not shared at all", func(t *testing.T) {
		fake := newFake() // the write succeeds inside, but nothing shows up outside
		err := manager(fake, os.Getuid()).CheckWorkspace(ctx, "default")
		if err == nil || !strings.Contains(err.Error(), "does not appear on the host") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("not writable inside", func(t *testing.T) {
		fake := newFake()
		fake.onExec = func(execCall) (string, string, int) { return "", "sh: 1: cannot create: Permission denied\n", 2 }
		err := manager(fake, os.Getuid()).CheckWorkspace(ctx, "default")
		if err == nil || !strings.Contains(err.Error(), "Permission denied") {
			t.Errorf("err = %v, want the command's complaint", err)
		}
	})

	if left, _ := os.ReadDir(state); len(left) != 0 {
		t.Errorf("probe files were left in the box's state: %v", left)
	}
}

// A spec may ask for a writable workspace and for ports offered on the
// host's loopback: a container's through a proxy to its own loopback.
// Taking a port away removes its device again.
func TestEnsureGivesAWritableWorkspaceAndExposedPorts(t *testing.T) {
	w := testWorkspace
	for _, tt := range []struct {
		kind, proxy string
	}{
		{TypeContainer, "listen=tcp:127.0.0.1:6080 connect=tcp:127.0.0.1:6080 bind=host"},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			fake := newFake()
			m := newTestManager(t, fake, nil)
			spec := Spec{Box: "home", Type: tt.kind, Image: "images:debian/13", WritableWorkspace: true, Expose: []int{6080}}
			if _, err := m.Ensure(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			calls := strings.Join(fake.changes(), "\n")
			for _, want := range []string{
				"config device add claw-home workspace disk source=" + w + " path=" + w + "\n",
				"config device add claw-home expose-6080 proxy " + tt.proxy + "\n",
			} {
				if !strings.Contains(calls, want) {
					t.Errorf("Ensure ran\n%s\nwant a line %q", calls, want)
				}
			}

			spec.Expose = nil
			if _, err := m.Ensure(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			if calls := fake.changes(); !slices.Contains(calls, "config device remove claw-home expose-6080") {
				t.Errorf("taking the port away ran %v", calls)
			}
		})
	}
}

func TestEnsureRefusesAPortThatIsNotOne(t *testing.T) {
	m := newTestManager(t, newFake(), nil)
	for _, ports := range [][]int{{0}, {70000}, {6080, 6080}} {
		_, err := m.Ensure(context.Background(), Spec{Box: "web", Type: TypeVM, Image: "images:debian/13", Expose: ports})
		if err == nil || !strings.Contains(err.Error(), "expose") {
			t.Errorf("Expose %v: err = %v", ports, err)
		}
	}
}

// A virtual machine's exposed port gets no proxy device: Incus could only
// translate addresses, which a connection the host makes to 127.0.0.1
// never survives. The kernel relays it (Relay), and a proxy device an
// earlier version added is taken away.
func TestAVirtualMachinesExposedPortGetsNoProxyDevice(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, nil)
	spec := Spec{Box: "web", Type: TypeVM, Image: "images:debian/13", Internet: true, Expose: []int{6080}}
	if _, err := m.Ensure(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	for _, call := range fake.changes() {
		if strings.Contains(call, "proxy") || strings.Contains(call, "expose-") {
			t.Errorf("Ensure of a virtual machine ran %q", call)
		}
	}
	found := instance{Name: "claw-web", ExpandedDevices: map[string]map[string]string{"expose-6080": {"type": "proxy", "listen": "tcp:127.0.0.1:6080", "connect": "tcp:0.0.0.0:6080", "nat": "true"}}}
	if changes := m.changes(found, spec); !slices.ContainsFunc(changes, func(c []string) bool { return strings.Join(c, " ") == "config device remove claw-web expose-6080" }) {
		t.Errorf("the old proxy device stays: %q", changes)
	}
}

// Relay offers the port on the host's 127.0.0.1 and passes each
// connection to the same port at the instance's current address, both
// ways, until the relay is stopped.
func TestRelayPassesConnectionsToTheInstancesAddress(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("no second loopback address here: %v", err)
	}
	defer upstream.Close()
	port := upstream.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			conn, err := upstream.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, _ := bufio.NewReader(conn).ReadString('\n')
				fmt.Fprintf(conn, "instance got %s", line)
			}()
		}
	}()
	fake := newFake()
	fake.listing = []byte(`[{
		"name": "claw-web", "status": "Running", "type": "virtual-machine",
		"expanded_config": {"volatile.eth0.hwaddr": "10:66:6a:80:df:2e"},
		"state": {"network": {"eth0": {"hwaddr": "10:66:6a:80:df:2e", "addresses": [{"family": "inet", "address": "127.0.0.2", "scope": "global"}]}}}
	}]`)
	m := newTestManager(t, fake, nil)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- m.Relay(ctx, "web", port) }()

	var reply string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && reply == ""; time.Sleep(20 * time.Millisecond) {
		conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		fmt.Fprintf(conn, "hello\n")
		conn.(*net.TCPConn).CloseWrite()
		answer, _ := io.ReadAll(conn)
		conn.Close()
		reply = string(answer)
	}
	if reply != "instance got hello\n" {
		t.Errorf("through the relay: %q", reply)
	}
	if err := m.Relay(context.Background(), "web", port); err == nil {
		t.Error("a second relay on a port in use did not fail")
	}
	cancel()
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("Relay after its context ended: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Relay did not return when its context ended")
	}
	if conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err == nil {
		conn.Close()
		t.Error("the port is still offered after the relay stopped")
	}
}
