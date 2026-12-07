package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/paths"
)

// flaky is a module whose thread fails a few times, then panics, then
// works until it is stopped.
type flaky struct {
	mu      sync.Mutex
	runs    int
	failFor int
}

func (f *flaky) Name() string           { return "flaky" }
func (f *flaky) Description() string    { return "A module that fails" }
func (f *flaky) Tools() []contract.Tool { return nil }
func (f *flaky) Call(context.Context, string, json.RawMessage) (contract.Result, error) {
	return contract.Result{}, nil
}

func (f *flaky) Run(ctx context.Context) error {
	f.mu.Lock()
	f.runs++
	run := f.runs
	f.mu.Unlock()
	switch {
	case run < f.failFor:
		return errors.New("the database is locked")
	case run == f.failFor:
		panic("a nil map")
	}
	<-ctx.Done()
	return nil
}

func (f *flaky) started() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

func TestAFailingModuleThreadIsFiledAndStartedAgain(t *testing.T) {
	saved := firstPause
	firstPause = time.Millisecond
	t.Cleanup(func() { firstPause = saved })

	w := newWorld(t)
	thread := &flaky{failFor: 3}
	if err := w.kernel.abilities.Register(thread); err != nil {
		t.Fatal(err)
	}
	m := &module{name: "flaky", builtin: thread, host: &moduleHost{kernel: w.kernel, name: "flaky", logger: w.kernel.logger}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.kernel.supervise(ctx, m, thread)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for thread.started() < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("the thread was started %d times, want 4", thread.started())
		}
		time.Sleep(time.Millisecond)
	}
	// Each failure and the panic are filed: the same failure twice is one
	// issue seen twice.
	issues := w.use("issues.list", `{}`)
	if !strings.Contains(issues, "tool-failure module flaky ×2") || strings.Count(issues, "the flaky module's background work failed") != 2 {
		t.Errorf("issues = %s", issues)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the supervisor did not stop with the kernel")
	}
}

// echo is a module with a command.
type echo struct{ name, command string }

func (e *echo) Name() string           { return e.name }
func (e *echo) Description() string    { return "Echo" }
func (e *echo) Tools() []contract.Tool { return nil }
func (e *echo) Call(context.Context, string, json.RawMessage) (contract.Result, error) {
	return contract.Result{}, nil
}
func (e *echo) Commands() []contract.Command {
	return []contract.Command{{Name: e.command, Chat: true, Run: func(_ context.Context, request contract.CommandRequest) (string, error) {
		return "echo: " + request.Argument, nil
	}}}
}

func TestTwoCommandsOfTheSameNameAreRefused(t *testing.T) {
	// The shipped modules, checked on a kernel of their own so that the
	// running one is left alone.
	shipped := newWorld(t).kernel.modules
	if err := (&Kernel{modules: shipped}).checkCommands(); err != nil {
		t.Fatalf("the shipped modules clash: %v", err)
	}
	for _, clash := range []string{"status", "jobs", "abilities.add"} {
		modules := append(append([]*module(nil), shipped...), &module{name: "echo", builtin: &echo{name: "echo", command: clash}})
		if err := (&Kernel{modules: modules}).checkCommands(); err == nil {
			t.Errorf("a module's command %q was accepted", clash)
		}
	}
}

func TestTheFilesToolMayReadClawsSettingsButNotItsSecrets(t *testing.T) {
	layout := paths.Layout{Etc: "/etc/claw", Creds: "/var/lib/claw/creds"}
	owner := (&Kernel{layout: layout}).ownerFolders()
	for _, file := range []string{layout.ConfigFile(), layout.KernelSettings(), layout.RulesFile(), layout.GatewayConfig()} {
		if owner[file] != file {
			t.Errorf("%s is not among the owner's files the agent may read", file)
		}
	}
	for path := range owner {
		if strings.HasPrefix(path, layout.Creds) || path == layout.Etc {
			t.Errorf("%s is among the owner's files the agent may read", path)
		}
	}
}

// Doctor checks a chat channel's own keys through its adapter.
func TestCheckChatChannelAsksTheAdapter(t *testing.T) {
	if err := CheckChatChannel("telegram", config.Channel{Token: "t", Settings: map[string]any{"owner_ids": []any{42}}}); err != nil {
		t.Errorf("the owner's telegram entry is refused: %v", err)
	}
	if err := CheckChatChannel("telegram", config.Channel{Token: "t"}); err == nil || !strings.Contains(err.Error(), "owner_ids") {
		t.Errorf("a telegram entry without owner ids: %v", err)
	}
	if err := CheckChatChannel("signal", config.Channel{Token: "t"}); err == nil || !strings.Contains(err.Error(), `no chat channel named "signal"`) {
		t.Errorf("an unknown channel: %v", err)
	}
}
