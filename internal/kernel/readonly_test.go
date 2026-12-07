package kernel

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every instance, home's with its writable workspace included, sees the
// modules' folders read-only as a whole: each module's folder, and the
// folder that holds them, where a folder for a module enabled later could
// otherwise be planted.
func TestInstancesSeeTheModulesFoldersReadOnlyAsAWhole(t *testing.T) {
	w := newWorld(t)
	readOnly := w.kernel.instanceReadOnly()
	if !slices.Contains(readOnly, w.layout.ModulesWorkspace()) {
		t.Fatalf("read-only folders = %q; want %s among them", readOnly, w.layout.ModulesWorkspace())
	}
	for _, folder := range append(w.kernel.moduleFolders(), filepath.Join(w.layout.ModulesWorkspace(), "later")) {
		if !slices.ContainsFunc(readOnly, func(parent string) bool { return folder == parent || strings.HasPrefix(folder, parent+"/") }) {
			t.Errorf("%s is not under a read-only folder", folder)
		}
	}
}

// Each exposed port of a virtual machine gets one relay for as long as
// the kernel runs; a relay that stopped (its port was taken) is started
// again at the next offer.
func TestRelaysRunOncePerExposedPortAndComeBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	started := map[string]int{}
	fail := make(chan error)
	r := &relays{lifetime: ctx, logger: slog.New(slog.DiscardHandler), run: func(ctx context.Context, box string, port int) error {
		mu.Lock()
		started[box+":"+strconv.Itoa(port)]++
		mu.Unlock()
		if port == 7000 {
			return <-fail
		}
		<-ctx.Done()
		return nil
	}}
	count := func(key string) int {
		mu.Lock()
		defer mu.Unlock()
		return started[key]
	}
	waitFor := func(key string, want int) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); count(key) != want; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s started %d times, want %d", key, count(key), want)
			}
		}
	}
	for range 3 {
		r.offer("web", 6080)
		r.offer("web", 7000)
	}
	waitFor("web:6080", 1)
	waitFor("web:7000", 1)
	fail <- errors.New("address already in use")
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		gone := !r.running["web:7000"]
		r.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the failed relay is still counted as running")
		}
	}
	r.offer("web", 7000)
	waitFor("web:7000", 2)
	waitFor("web:6080", 1)
	go func() { fail <- nil }()
}
