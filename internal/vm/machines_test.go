package vm

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRunsVirtualMachinesReadsIncusOwnListOfDrivers(t *testing.T) {
	for _, tt := range []struct {
		server string
		want   bool
		err    bool
	}{
		{`{"environment":{"driver":"lxc | qemu"}}`, true, false},
		{`{"environment":{"driver":"qemu | lxc"}}`, true, false},
		{`{"environment":{"driver":"lxc"}}`, false, false},
		{`{"environment":{}}`, false, true},
		{`not json`, false, true},
	} {
		got, err := RunsVirtualMachines([]byte(tt.server))
		if got != tt.want || (err != nil) != tt.err {
			t.Errorf("%s: %v, %v; want %v, error %v", tt.server, got, err, tt.want, tt.err)
		}
	}
}

// Without KVM a box that asks for a virtual machine gets a container,
// hardened past what every container gets: ids of its own, no nesting,
// never privileged. Everything else is what the box asks for: its network,
// its mounts, and its exposed port, offered by a proxy device as for any
// container.
func TestWithoutKVMAVirtualMachineBoxRunsInAHardenedContainer(t *testing.T) {
	fake := newFake()
	fake.noKVM = true
	m := newTestManager(t, fake, withMounts)
	spec := Spec{Box: "web", Type: TypeVM, Image: "images:debian/13", Internet: true, Memory: "4GiB", Expose: []int{6080}}

	created, err := m.Ensure(context.Background(), spec)
	if err != nil || !created {
		t.Fatalf("Ensure = %v, %v; want a new instance", created, err)
	}
	want := slices.Concat(
		[]string{"init images:debian/13 claw-web --network br-online --config user.claw.building=true " +
			"--config security.idmap.isolated=true --config security.nesting=false --config security.privileged=false --config limits.memory=4GiB"},
		mountsOf("claw-web", "web"),
		[]string{"config device add claw-web expose-6080 proxy listen=tcp:127.0.0.1:6080 connect=tcp:127.0.0.1:6080 bind=host", "start claw-web"},
	)
	// The devices in any order, between the init and the start.
	got := fake.changes()
	slices.Sort(got[1 : len(got)-1])
	slices.Sort(want[1 : len(want)-1])
	if !slices.Equal(got, want) {
		t.Errorf("Ensure ran\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if fake.instances["claw-web"].vm {
		t.Error("a virtual machine was made where Incus cannot run one")
	}

	// The same box again: nothing to change, nothing made.
	if created, err := m.Ensure(context.Background(), spec); err != nil || created {
		t.Fatalf("second Ensure = %v, %v", created, err)
	}
	if got := fake.changes(); len(got) != 0 {
		t.Errorf("second Ensure changed something: %v", got)
	}
	status, err := m.Status(context.Background(), "web")
	if err != nil || status.Type != TypeContainer {
		t.Errorf("Status = %+v, %v; want a container", status, err)
	}
}

// A box of type container gets none of that: what it always got.
func TestWithoutKVMAContainerBoxIsUnchanged(t *testing.T) {
	fake := newFake()
	fake.noKVM = true
	m := newTestManager(t, fake, nil)
	if _, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeContainer, Image: "images:debian/13"}); err != nil {
		t.Fatal(err)
	}
	for _, call := range fake.recorded() {
		if strings.HasPrefix(call, "query") || strings.Contains(call, "security.") && !strings.Contains(call, "port_isolation") {
			t.Errorf("a container box ran %q", call)
		}
	}
}

// An instance made when the host could run virtual machines, or before it
// could, no longer matches: the box has to be rebuilt, and the error says
// why. So does a plain container where a hardened one stands in for a
// virtual machine.
func TestAnInstanceMadeForTheOtherKindOfHostIsAMismatch(t *testing.T) {
	spec := Spec{Box: "doc", Type: TypeVM, Image: "images:debian/13"}
	for _, tt := range []struct {
		name     string
		noKVM    bool
		instance func(m *Manager) fakeInstance
		want     string
	}{
		{"a virtual machine, and no KVM now", true, func(m *Manager) fakeInstance { return upToDate(m, "doc", running(true)) }, "no KVM"},
		{"a plain container, and no KVM", true, func(m *Manager) fakeInstance { return upToDate(m, "doc", running(false)) }, "security.idmap.isolated=true"},
		{"a container that stands in, and KVM now", false, func(m *Manager) fakeInstance {
			state := upToDate(m, "doc", running(false))
			state.config = map[string]string{"security.idmap.isolated": "true", "security.nesting": "false"}
			return state
		}, "the spec asks for a vm"},
		{"a stand-in that allows nesting", true, func(m *Manager) fakeInstance {
			state := upToDate(m, "doc", running(false))
			state.config = map[string]string{"security.idmap.isolated": "true", "security.nesting": "true"}
			return state
		}, "security.nesting=false"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFake()
			fake.noKVM = tt.noKVM
			m := newTestManager(t, fake, nil)
			fake.add("claw-doc", tt.instance(m))
			_, err := m.Ensure(context.Background(), spec)
			if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Ensure: %v; want a mismatch that says %q", err, tt.want)
			}
			if got := fake.changes(); len(got) != 0 {
				t.Errorf("a mismatched instance was changed: %v", got)
			}
		})
	}
}

// A stand-in that has its settings is used as it is.
func TestWithoutKVMAHardenedStandInIsKept(t *testing.T) {
	fake := newFake()
	fake.noKVM = true
	m := newTestManager(t, fake, nil)
	state := upToDate(m, "doc", running(false))
	state.config = map[string]string{"security.idmap.isolated": "true"}
	fake.add("claw-doc", state)
	if created, err := m.Ensure(context.Background(), Spec{Box: "doc", Type: TypeVM, Image: "images:debian/13"}); err != nil || created {
		t.Fatalf("Ensure = %v, %v; want the existing stand-in", created, err)
	}
	if got := fake.changes(); len(got) != 0 {
		t.Errorf("the stand-in was changed: %v", got)
	}
}

// Without KVM a container's proxy device offers the port, so Relay leaves
// it alone: it returns at once and never listens.
func TestWithoutKVMRelayLeavesThePortToTheProxyDevice(t *testing.T) {
	fake := newFake()
	fake.noKVM = true
	m := newTestManager(t, fake, nil)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	done := make(chan error, 1)
	go func() { done <- m.Relay(context.Background(), "web", port) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Relay: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Relay kept running without KVM")
	}
	if conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err == nil {
		conn.Close()
		t.Error("Relay listened on the port")
	}
}

// Incus is asked once whether it runs virtual machines, not at every
// Ensure.
func TestIncusIsAskedOnceWhetherItRunsVirtualMachines(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, nil)
	spec := Spec{Box: "doc", Type: TypeVM, Image: "images:debian/13"}
	for range 3 {
		if _, err := m.Ensure(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	asked := 0
	for _, call := range fake.recorded() {
		if call == "query /1.0" {
			asked++
		}
	}
	if asked != 1 {
		t.Errorf("asked %d times", asked)
	}
}
