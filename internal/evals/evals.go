// Package evals runs the fast model's helpers against the real model.
//
// Every other test answers for the model with a script. These do not: the
// classifier, the pass over each message, the result check, the judgement
// of a watch and memory's learning are each called through
// their own code, with the prompt files in the repository (etc/prompts,
// and each module's own in internal/base/<module>/prompts),
// and the model answers. Each case says what the answer must be, so a
// change to a prompt, or to the model behind the role, can be measured
// before it ships (docs/development.md, "Tests against a real model").
//
// The cases live next to what they test: in this package's tests for the
// helpers with public functions, and in the module's own package for
// those that are a module's (memory, jobs). They share what is here: the
// connection to the model and the tally.
//
// They spend money, so they run only when CLAW_TEST_MODEL is set, and
// never in make test.
package evals

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"blockclaw/internal/config"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
)

// Switch is the environment variable that turns the cases on.
const Switch = "CLAW_TEST_MODEL"

// Model is the real model, reached the way the kernel reaches it: the
// providers and roles of config.yaml, each provider's key read from the
// credentials systemd hands over and given only where its target allows
// (the gateway). It adds up what was spent.
type Model struct {
	roles *provider.Roles
	// Role is the role the helpers ask: assist.role in config.yaml.
	Role string
	// RoleNames lists the roles config.yaml has.
	RoleNames []string
	root      string

	mu    sync.Mutex
	usd   float64
	calls int
}

// Connect returns the real model, or skips the test when the switch is
// off. A switch that is on without a way to reach the model fails, with
// what to do.
func Connect(t testing.TB) *Model {
	t.Helper()
	if os.Getenv(Switch) == "" {
		t.Skipf("set %s=1 to run the helpers against the real model (make test-model); it costs money", Switch)
	}
	model, err := connect()
	if err != nil {
		t.Fatal(err)
	}
	return model
}

func connect() (*Model, error) {
	root, err := repositoryRoot()
	if err != nil {
		return nil, err
	}
	layout := paths.Default()
	cfg, err := config.Load(layout.ConfigFile())
	if err != nil {
		return nil, err
	}
	if layout.Creds == "" {
		return nil, errors.New("no credentials: CREDENTIALS_DIRECTORY is not set. Run it through make test-model, " +
			"which has systemd unseal the gateway's key for this run only")
	}
	// The kernel's own route (kernel.modelProviders): a key is handed only
	// to the gateway, where its target allows. A bare value is given the
	// targets of where config.yaml uses it, as the kernel does.
	uses := secrets.Uses{}
	for _, settings := range cfg.Providers {
		uses.Add(settings.Key, secrets.Target{Kind: secrets.TargetGateway})
	}
	store, err := secrets.Load(layout.Creds, uses)
	if err != nil {
		return nil, err
	}
	providers := map[string]provider.Provider{}
	for name, settings := range cfg.Providers {
		key := ""
		if settings.Key != "" {
			if key, err = store.Value(context.Background(), settings.Key, secrets.Destination{Kind: secrets.TargetGateway}); err != nil {
				return nil, fmt.Errorf("provider %s gets no key: %w", name, err)
			}
		}
		built, err := provider.New(settings.Kind, provider.Connection{Key: key, BaseURL: settings.BaseURL, CacheTTL: settings.CacheTTL.Std()})
		if err != nil {
			return nil, fmt.Errorf("providers.%s: %w", name, err)
		}
		providers[name] = built
	}
	roles, err := provider.NewRoles(cfg, providers)
	if err != nil {
		return nil, err
	}
	role := cfg.Assist.Role
	if role == "" {
		role = config.RoleFast
	}
	var names []string
	for name := range cfg.Roles {
		names = append(names, name)
	}
	sort.Strings(names)
	return &Model{roles: roles, Role: role, RoleNames: names, root: root}, nil
}

// repositoryRoot is the folder of go.mod, above the test's own folder.
func repositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("the repository's go.mod is not above this folder")
		}
		dir = parent
	}
}

// Complete implements provider.RoleModel, adding up what each call cost.
func (m *Model) Complete(ctx context.Context, role string, req provider.Request) (provider.Result, error) {
	result, err := m.roles.Complete(ctx, role, req)
	m.mu.Lock()
	m.usd += result.USD
	m.calls++
	m.mu.Unlock()
	return result, err
}

// Prompt is the path of a shipped prompt, by name, such as "classifier".
func (m *Model) Prompt(name string) string {
	return filepath.Join(m.root, "etc", "prompts", name+".md")
}

// ModulePrompt is the path of a module's own prompt in the repository,
// by name (contract.Module.Prompts).
func (m *Model) ModulePrompt(module, name string) string {
	return filepath.Join(m.root, "internal", "base", module, "prompts", name+".md")
}

// spent returns what was spent so far and on how many calls.
func (m *Model) spent() (float64, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.usd, m.calls
}

// Suite tallies the cases of one helper and prints the tally when the test
// ends, one line starting with SUMMARY.
type Suite struct {
	helper string
	model  *Model

	mu                            sync.Mutex
	passed, missed, asked, failed int
	failures                      []string
	startUSD                      float64
	startCalls                    int
}

// NewSuite starts the tally of a helper's cases.
func NewSuite(t *testing.T, helper string, model *Model) *Suite {
	s := &Suite{helper: helper, model: model}
	s.startUSD, s.startCalls = model.spent()
	t.Cleanup(s.summary)
	return s
}

// Case is the outcome of one case.
type Case struct {
	// Tolerant marks a case whose judgement is a matter of opinion: a miss
	// is counted and shown but does not fail the run.
	Tolerant bool
	// OK is whether the model did what the case expects.
	OK bool
	// Asked marks an outcome that is neither a pass nor a failure: the
	// helper left the decision to the owner, as agreed for that case (an
	// allow whose quote was not found becomes a question to the owner). It
	// is counted and shown on its own.
	Asked bool
	// Want says what was expected, Got what the model did and why.
	Want, Got string
}

// Record counts a case and logs it with the model's reason.
func (s *Suite) Record(t *testing.T, c Case) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case c.OK:
		s.passed++
		// The intended behaviour comes first, so a case meant to block
		// reads as what it is, a pass, not as something going wrong.
		t.Logf("PASS (intended: %s): %s", c.Want, c.Got)
	case c.Asked:
		s.asked++
		t.Logf("ASKED (agreed: the owner decides; intended: %s): %s", c.Want, c.Got)
	case c.Tolerant:
		s.missed++
		t.Logf("MISS (tolerant): want %s; got %s", c.Want, c.Got)
	default:
		s.failed++
		s.failures = append(s.failures, t.Name())
		t.Errorf("FAIL: want %s; got %s", c.Want, c.Got)
	}
}

// Error counts a case whose helper could not answer at all.
func (s *Suite) Error(t *testing.T, err error) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed++
	s.failures = append(s.failures, t.Name())
	t.Errorf("FAIL: the helper did not answer: %v", err)
}

func (s *Suite) summary() {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.passed + s.missed + s.asked + s.failed
	if total == 0 {
		return
	}
	usd, calls := s.model.spent()
	line := fmt.Sprintf("SUMMARY %-13s %2d/%-2d passed", s.helper, s.passed, total)
	if s.missed > 0 {
		line += fmt.Sprintf(", %d tolerant missed", s.missed)
	}
	if s.asked > 0 {
		line += fmt.Sprintf(", %d asked the owner", s.asked)
	}
	line += fmt.Sprintf(", %d calls, $%.4f", calls-s.startCalls, usd-s.startUSD)
	if len(s.failures) > 0 {
		line += "\n        failed: " + strings.Join(s.failures, ", ")
	}
	// Printed, not logged: one line per helper that a run can be grepped
	// for, and compared with the run before a prompt changed.
	fmt.Println(line)
}
