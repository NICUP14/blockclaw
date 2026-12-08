// Package hosttest is a contract.Host for testing modules: folders in a
// temporary directory, and a record of everything the module asked the
// kernel to do.
package hosttest

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
)

// Host records what a module does through it. Set the function fields to
// answer calls and questions; the zero value of each refuses.
type Host struct {
	Root string
	// Clock is the time Now returns; zero means the real clock.
	Clock time.Time
	// RoleNames is what Roles returns.
	RoleNames []string
	// Input is what InputBytes returns; zero means the default guard.
	Input int

	// OnCall answers Call. OnLooks answers Looks; nil means every call looks.
	OnCall  func(ctx context.Context, origin guard.Origin, call contract.Call) (contract.Result, error)
	OnLooks func(call contract.Call) error
	// Model answers Ask through provider.Ask.
	Model provider.RoleModel
	// FailPost and FailTask make Post and StartTask fail.
	FailPost, FailTask error

	mu       sync.Mutex
	posts    []contract.Message
	tasks    []contract.TaskRequest
	problems []contract.Problem
	asked    []string
	feedback []contract.Feedback
}

// New returns a host whose folders live in a test's temporary directory.
func New(t testing.TB) *Host {
	t.Helper()
	return &Host{Root: t.TempDir(), RoleNames: []string{"default", "fast", "smart"}}
}

func (h *Host) Dir() string {
	dir := filepath.Join(h.Root, "state")
	os.MkdirAll(dir, 0o700)
	return dir
}

// EtcDir is not created: the owner's folder may well not exist.
func (h *Host) EtcDir() string { return filepath.Join(h.Root, "etc") }

// WriteSettings writes the module's settings file, config.yaml in EtcDir,
// as the owner would.
func (h *Host) WriteSettings(t testing.TB, text string) {
	t.Helper()
	if err := os.MkdirAll(h.EtcDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.EtcDir(), "config.yaml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (h *Host) Workspace() string {
	dir := filepath.Join(h.Home(), "module")
	os.MkdirAll(dir, 0o755)
	return dir
}

func (h *Host) Home() string {
	dir := filepath.Join(h.Root, "home")
	os.MkdirAll(dir, 0o755)
	return dir
}

func (h *Host) Logger() *slog.Logger      { return slog.New(slog.DiscardHandler) }
func (h *Host) Redact(text string) string { return text }
func (h *Host) Roles() []string           { return h.RoleNames }
func (h *Host) InputBytes() int {
	if h.Input > 0 {
		return h.Input
	}
	return provider.TextBytes(config.Default().Limits.InputTokens)
}
func (h *Host) Prompt(name string) string { return filepath.Join(h.Root, "prompts", name+".md") }

func (h *Host) Now() time.Time {
	if h.Clock.IsZero() {
		return time.Now()
	}
	return h.Clock
}

func (h *Host) Post(_ context.Context, message contract.Message) error {
	if h.FailPost != nil {
		return h.FailPost
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.posts = append(h.posts, message)
	return nil
}

// StartTask records the task; its number is how many were asked for
// so far, and 0 when FailTask fails it.
func (h *Host) StartTask(_ context.Context, task contract.TaskRequest) (int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tasks = append(h.tasks, task)
	if h.FailTask != nil {
		return 0, h.FailTask
	}
	return int64(len(h.tasks)), nil
}

func (h *Host) Call(ctx context.Context, origin guard.Origin, call contract.Call) (contract.Result, error) {
	if h.OnCall == nil {
		return contract.Result{}, errors.New("no tools in this test")
	}
	return h.OnCall(ctx, origin, call)
}

func (h *Host) Looks(call contract.Call) error {
	if h.OnLooks == nil {
		return nil
	}
	return h.OnLooks(call)
}

func (h *Host) Ask(ctx context.Context, purpose string, question provider.Question, answer any) error {
	h.mu.Lock()
	h.asked = append(h.asked, purpose)
	h.mu.Unlock()
	if question.Role == "" {
		question.Role = "fast"
	}
	return provider.Ask(ctx, h.Model, question, answer)
}

func (h *Host) Problem(problem contract.Problem) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.problems = append(h.problems, problem)
}

// Feedback records a reaction the module hands on; no other module
// answers here.
func (h *Host) Feedback(_ context.Context, feedback contract.Feedback) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.feedback = append(h.feedback, feedback)
	return nil
}

// HandedOn returns the reactions the module handed on, oldest first.
func (h *Host) HandedOn() []contract.Feedback {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]contract.Feedback(nil), h.feedback...)
}

// Posts returns what was posted, oldest first.
func (h *Host) Posts() []contract.Message {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]contract.Message(nil), h.posts...)
}

// Tasks returns the tasks asked for, oldest first.
func (h *Host) Tasks() []contract.TaskRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]contract.TaskRequest(nil), h.tasks...)
}

// Problems returns the problems filed, oldest first.
func (h *Host) Problems() []contract.Problem {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]contract.Problem(nil), h.problems...)
}

// Asked returns the purposes of the questions put to the model.
func (h *Host) Asked() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.asked...)
}

var _ contract.Host = (*Host)(nil)
