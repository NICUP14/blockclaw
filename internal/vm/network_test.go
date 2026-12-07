package vm

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSetInternetMovesAndRestartsTheInstance(t *testing.T) {
	fake := newFake()
	fake.add("claw-cad", running(false)) // on the offline network
	m := newTestManager(t, fake, nil)
	ctx := context.Background()

	if err := m.SetInternet(ctx, "cad", true); err != nil {
		t.Fatal(err)
	}
	changes := fake.changes()
	if len(changes) != 2 || !strings.HasPrefix(changes[0], "config device set claw-cad ") ||
		!strings.HasSuffix(changes[0], " network="+testOnline) || changes[1] != "restart claw-cad --force" {
		t.Errorf("SetInternet(true) ran %v", changes)
	}
	if status, _ := m.Status(ctx, "cad"); status.Network != testOnline {
		t.Errorf("network = %q, want %q", status.Network, testOnline)
	}

	// Already there: nothing to do.
	if err := m.SetInternet(ctx, "cad", true); err != nil {
		t.Fatal(err)
	}
	if got := fake.changes(); len(got) != 0 {
		t.Errorf("a second SetInternet(true) ran %v", got)
	}

	if err := m.SetInternet(ctx, "cad", false); err != nil {
		t.Fatal(err)
	}
	if status, _ := m.Status(ctx, "cad"); status.Network != testOffline {
		t.Errorf("network = %q, want %q", status.Network, testOffline)
	}
}

func TestSetInternetOnAStoppedInstanceDoesNotStartIt(t *testing.T) {
	fake := newFake()
	stopped := running(false)
	stopped.running = false
	fake.add("claw-cad", stopped)
	m := newTestManager(t, fake, nil)

	if err := m.SetInternet(context.Background(), "cad", true); err != nil {
		t.Fatal(err)
	}
	if got := fake.changes(); len(got) != 1 || slices.Contains(got, "restart claw-cad --force") {
		t.Errorf("SetInternet on a stopped instance ran %v, want only the device change", got)
	}
}

func TestSetInternetFailures(t *testing.T) {
	fake := newFake()
	m := newTestManager(t, fake, nil)
	if err := m.SetInternet(context.Background(), "missing", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing instance: %v, want ErrNotFound", err)
	}

	// Without an offline network there is nowhere to move an instance to.
	fake.add("claw-cad", fakeInstance{running: true, network: testOnline, workspace: testWorkspace})
	online := newTestManager(t, fake, func(opts *Options) { opts.OfflineNetwork = "" })
	if err := online.SetInternet(context.Background(), "cad", false); err == nil {
		t.Error("taking an instance offline without an offline network did not fail")
	}
}
