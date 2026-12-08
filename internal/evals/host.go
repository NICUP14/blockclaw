package evals

import (
	"context"
	"encoding/json"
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

// Host is a contract.Host for opening a module against the real model:
// its folders in a temporary directory, its questions put to the model of
// the assist role with the shipped prompts, and nothing else reachable.
type Host struct {
	root   string
	model  *Model
	module string
	// Clock is what Now returns; zero means the real clock.
	Clock time.Time

	mu    sync.Mutex
	asked []Asked
}

// Asked is a question the module put to the model and the model's answer
// as it came, for a case to show when it fails.
type Asked struct {
	Purpose string
	// Input is what the model was shown, as JSON; Answer is its text.
	Input, Answer string
}

// NewHost returns a host for one module, by its name, in a test's
// temporary directory.
func NewHost(t testing.TB, model *Model, module string) *Host {
	return &Host{root: t.TempDir(), model: model, module: module}
}

func (h *Host) folder(name string, mode os.FileMode) string {
	dir := filepath.Join(h.root, name)
	os.MkdirAll(dir, mode)
	return dir
}

func (h *Host) Dir() string               { return h.folder("state", 0o700) }
func (h *Host) EtcDir() string            { return filepath.Join(h.root, "etc") }
func (h *Host) Workspace() string         { return h.folder(filepath.Join("home", "module"), 0o755) }
func (h *Host) Home() string              { return h.folder("home", 0o755) }
func (h *Host) Logger() *slog.Logger      { return slog.New(slog.DiscardHandler) }
func (h *Host) Redact(text string) string { return text }
func (h *Host) Roles() []string           { return h.model.RoleNames }
func (h *Host) InputBytes() int {
	return provider.TextBytes(config.Default().Limits.InputTokens)
}
func (h *Host) Prompt(name string) string { return h.model.ModulePrompt(h.module, name) }
func (h *Host) Problem(contract.Problem)  {}

// Feedback reaches no other module here.
func (h *Host) Feedback(context.Context, contract.Feedback) []string { return nil }
func (h *Host) Looks(contract.Call) error                            { return nil }

func (h *Host) Now() time.Time {
	if h.Clock.IsZero() {
		return time.Now()
	}
	return h.Clock
}

func (h *Host) Post(context.Context, contract.Message) error                   { return nil }
func (h *Host) StartTask(context.Context, contract.TaskRequest) (int64, error) { return 0, nil }

func (h *Host) Call(context.Context, guard.Origin, contract.Call) (contract.Result, error) {
	return contract.Result{}, errors.New("no tools here")
}

// Ask asks the assist role, as the kernel's host does, unless the question
// names another.
func (h *Host) Ask(ctx context.Context, purpose string, question provider.Question, answer any) error {
	if question.Role == "" {
		question.Role = h.model.Role
	}
	model := &lastAnswer{model: h.model}
	err := provider.Ask(ctx, model, question, answer)
	input, _ := json.Marshal(question.Input)
	h.mu.Lock()
	h.asked = append(h.asked, Asked{Purpose: purpose, Input: string(input), Answer: model.text})
	h.mu.Unlock()
	return err
}

// Questions returns the questions asked for a purpose, in order.
func (h *Host) Questions(purpose string) []Asked {
	h.mu.Lock()
	defer h.mu.Unlock()
	var found []Asked
	for _, asked := range h.asked {
		if asked.Purpose == purpose {
			found = append(found, asked)
		}
	}
	return found
}

// lastAnswer passes questions on to the model and keeps the text of its
// last answer, so a case can show what the model said before the code
// that asked checked it. One question is asked through it at a time.
type lastAnswer struct {
	model provider.RoleModel
	text  string
}

func (l *lastAnswer) Complete(ctx context.Context, role string, req provider.Request) (provider.Result, error) {
	result, err := l.model.Complete(ctx, role, req)
	l.text = result.Text()
	return result, err
}

var _ contract.Host = (*Host)(nil)
