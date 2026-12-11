// Package config loads /etc/claw/config.yaml.
//
// Every key is optional: Default returns the configuration the file falls
// back to. Load rejects unknown keys and invalid values, and every error
// names the line it came from so `claw doctor` can point at the mistake.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config mirrors config.yaml, section by section.
type Config struct {
	Providers  map[string]Provider `yaml:"providers"`
	Roles      map[string][]string `yaml:"roles"`
	Effort     map[string]string   `yaml:"effort"`
	Prices     map[string]Price    `yaml:"prices"`
	Models     map[string]Model    `yaml:"models"`
	WorkerRole string              `yaml:"worker_role"`
	Budget     Budget              `yaml:"budget"`
	Limits     Limits              `yaml:"limits"`
	Context    Context             `yaml:"context"`
	Supervisor Supervisor          `yaml:"supervisor"`
	ShellBox   string              `yaml:"shell_box"`
	Channels   map[string]Channel  `yaml:"channels"`
	Notify     Notify              `yaml:"notify"`
	Features   map[string]bool     `yaml:"features"`
	Assist     Assist              `yaml:"assist"`
}

// Provider is one model provider. Key names a secret, never the key itself.
type Provider struct {
	Kind string `yaml:"kind"`
	Key  string `yaml:"key"`
	// CacheTTL is how long the provider keeps the cached prompt prefix;
	// 0 leaves it to the provider's kind (provider.CacheTime).
	CacheTTL Duration `yaml:"cache_ttl"`
	// BaseURL overrides the provider's API address, for gateways and tests.
	BaseURL string `yaml:"base_url"`
}

// Price is what a model costs, in US dollars per million tokens. Cache
// writes are not listed: providers charge them as a multiple of Input.
type Price struct {
	Input     float64 `yaml:"input"`
	Output    float64 `yaml:"output"`
	CacheRead float64 `yaml:"cache_read"`
}

// Model is what a model can take and write, in tokens, as its provider
// documents it: facts about the model, not settings to tune.
type Model struct {
	// Context is its context window: the request and the answer together.
	Context int `yaml:"context"`
	// Output is the most it may write in one answer, thinking included.
	Output int `yaml:"output"`
}

// AnswerTokens is what a request to model asks it to write at most: its
// output, or the output guard (limits.output_tokens) when that is less.
func (c Config) AnswerTokens(model string) int {
	answer := c.Models[model].Output
	if c.Limits.OutputTokens > 0 {
		answer = min(answer, c.Limits.OutputTokens)
	}
	return answer
}

// InputRoom is how much of a request a role's models can all take while
// leaving room for the longest answer they are asked for: the smallest
// context less answer among them (models, limits.output_tokens).
func (c Config) InputRoom(role string) int {
	room := 0
	for i, model := range c.Roles[role] {
		if free := c.Models[model].Context - c.AnswerTokens(model); i == 0 || free < room {
			room = free
		}
	}
	return room
}

// Budget is the monthly spending cap and its warning thresholds.
type Budget struct {
	MonthlyUSD float64 `yaml:"monthly_usd"`
	WarnAt     []int   `yaml:"warn_at"`
}

// Limits bound concurrency and the size of a single task.
type Limits struct {
	Tasks      int      `yaml:"tasks"`
	Workers    int      `yaml:"workers"`
	TaskTokens int      `yaml:"task_tokens"`
	TaskSteps  int      `yaml:"task_steps"`
	TaskTime   Duration `yaml:"task_time"`
	// OutputTokens is the most one answer may be, thinking included: the
	// output guard, against a model writing without end. A model's own
	// output (models) is used when it is less.
	OutputTokens int `yaml:"output_tokens"`
	// InputTokens is the most one piece may put into a model's context:
	// a tool's result, or a question to a judge. It guards against
	// garbage, such as a huge log, being read and paid for on every step;
	// a result over it is saved whole to a file and the model is shown its
	// beginning.
	InputTokens int `yaml:"input_tokens"`
}

// Context bounds what a task carries in its model context.
type Context struct {
	RecentTurnsTokens int `yaml:"recent_turns_tokens"`
}

// Supervisor sets how abilities are probed and when they count as broken.
type Supervisor struct {
	ProbeEvery    Duration `yaml:"probe_every"`
	Failures      int      `yaml:"failures"`
	Window        Duration `yaml:"window"`
	NeedsYouAfter Duration `yaml:"needs_you_after"`
	ToolTimeout   Duration `yaml:"tool_timeout"`
}

// Channel is one chat adapter. Token names a secret.
type Channel struct {
	Token string `yaml:"token"`
	// Settings are the adapter's own keys, such as who the owner is on
	// its service. The adapter reads and checks them; Claw does not.
	Settings map[string]any `yaml:",inline"`
}

// Assist configures the small jobs the fast role does around tasks.
type Assist struct {
	// Quick lets the fast model go over every message from the owner: it
	// remembers facts, sets reminders and watches, and answers what needs
	// no full task.
	Quick bool `yaml:"quick"`
	// Check has the fast model compare every result with what actually ran.
	Check bool `yaml:"check"`
	// Role is the model role of every small question around tasks: going
	// over messages, checking results, judging actions, picking tools and
	// judging watches.
	Role string `yaml:"role"`
	// MaxSteps bounds the turns of the pass over a message.
	MaxSteps int `yaml:"max_steps"`
	// Tools are the tools the fast model may call and that Undo may run,
	// as patterns over "ability.tool". Left out (nil), each built-in
	// module in use names its own. Tools that reach the outside world are
	// never allowed, whatever is listed here.
	Tools []string `yaml:"tools"`
}

// Notify says which message types make the owner's phone buzz. A
// module's messages, and the results of the tasks it starts, buzz at the
// level the module decides from its own settings (contract.Level).
type Notify struct {
	Result   bool `yaml:"result"`
	Failed   bool `yaml:"failed"`
	NeedsYou bool `yaml:"needs_you"`
}

// Names of the roles the kernel itself asks for.
const (
	RoleFast    = "fast"
	RoleDefault = "default"
	RoleSmart   = "smart"
)

// GatewayAddress is where the model gateway (LiteLLM) listens.
const GatewayAddress = "http://127.0.0.1:4000"

// Default returns the configuration used for every key the file leaves out.
func Default() Config {
	return Config{
		Providers: map[string]Provider{
			// The API format Claw speaks to the gateway. Which kinds
			// exist, and what each means, is the provider package's
			// business.
			"litellm": {Kind: "anthropic", Key: "litellm_key", BaseURL: GatewayAddress},
		},
		Roles: map[string][]string{
			RoleFast:    {"litellm/claude-haiku-5-5"},
			RoleDefault: {"litellm/claude-sonnet-5-5"},
			RoleSmart:   {"litellm/claude-opus-5-5"},
		},
		// Effort is how hard a role's model thinks. The fast role judges
		// every checked call and every result, and at low it blocked what
		// the owner had asked for; tasks are multi-step tool use.
		Effort: map[string]string{RoleFast: "high", RoleDefault: "medium", RoleSmart: "high"},
		// The models' prices and sizes live only in config.yaml (prices,
		// models): every model a role names needs both there.
		WorkerRole: RoleDefault,
		Budget:     Budget{MonthlyUSD: 200, WarnAt: []int{75, 90, 100}},
		Limits: Limits{
			Tasks:        3,
			Workers:      5,
			TaskTokens:   400_000,
			TaskSteps:    80,
			TaskTime:     Duration(time.Hour),
			InputTokens:  100_000,
			OutputTokens: 32_000,
		},
		Context: Context{RecentTurnsTokens: 100_000},
		Supervisor: Supervisor{
			ProbeEvery:    Duration(time.Minute),
			Failures:      3,
			Window:        Duration(5 * time.Minute),
			NeedsYouAfter: Duration(time.Hour),
			ToolTimeout:   Duration(60 * time.Second),
		},
		ShellBox: "default",
		Channels: map[string]Channel{},
		Notify:   Notify{Result: true, Failed: true, NeedsYou: true},
		Features: map[string]bool{},
		Assist:   Assist{Quick: true, Check: true, Role: RoleFast, MaxSteps: 3},
	}
}

// Load reads and validates the file at path. A missing file is not an error:
// the defaults apply.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Config{}, err
	}
	cfg, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse decodes YAML over the defaults and validates the result.
func Parse(data []byte) (Config, error) {
	cfg := Default()

	// Decoding into the defaults keeps every key the file does not mention.
	// Maps are merged key by key, so naming one role keeps the others.
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return Config{}, cleanYAMLError(err)
	}
	where := locator{root: &root}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, cleanYAMLError(err)
	}

	// A provider written in the file replaces the default entry as a whole,
	// so its base_url needs its default filled in again. Without it its
	// requests, carrying the gateway's key, would go to the provider's
	// public address instead of the gateway.
	for name, p := range cfg.Providers {
		if p.BaseURL == "" {
			p.BaseURL = GatewayAddress
		}
		cfg.Providers[name] = p
	}

	if problems := cfg.validate(where); len(problems) > 0 {
		return Config{}, errors.New(strings.Join(problems, "; "))
	}
	return cfg, nil
}

// cleanYAMLError strips the "yaml: " prefixes the library adds, leaving
// messages such as "line 12: field foo not found".
func cleanYAMLError(err error) error {
	message := strings.ReplaceAll(err.Error(), "yaml: unmarshal errors:\n  ", "")
	message = strings.TrimPrefix(message, "yaml: ")
	return errors.New(strings.ReplaceAll(message, "\n  ", "; "))
}

// EffortLevels lists the reasoning efforts a role can be given, lowest first.
var EffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

func isEffortLevel(level string) bool {
	for _, known := range EffortLevels {
		if known == level {
			return true
		}
	}
	return false
}

// Enabled reports whether a feature is switched on. Features are on unless
// config.yaml switches them off; which names exist is known only to the
// kernel, which checks them with UnknownFeatures.
func (c Config) Enabled(feature string) bool {
	on, switched := c.Features[feature]
	return !switched || on
}

// UnknownFeatures returns the names under features that are not in known.
func (c Config) UnknownFeatures(known []string) []string {
	var unknown []string
	for _, name := range slices.Sorted(maps.Keys(c.Features)) {
		if !slices.Contains(known, name) {
			unknown = append(unknown, name)
		}
	}
	return unknown
}

// OwnerChannel returns the name of the one chat channel Claw talks to
// its owner through, or "" when none is configured.
func (c Config) OwnerChannel() string {
	for name := range c.Channels {
		return name
	}
	return ""
}

// SecretNames lists every secret the configuration refers to, sorted.
func (c Config) SecretNames() []string {
	seen := map[string]bool{}
	for _, p := range c.Providers {
		seen[p.Key] = true
	}
	for _, ch := range c.Channels {
		seen[ch.Token] = true
	}
	delete(seen, "")
	return slices.Sorted(maps.Keys(seen))
}

// locator finds the line of a key in the parsed YAML document.
type locator struct{ root *yaml.Node }

// describe returns "line N: " for the deepest part of path that exists in
// the file, or "" when the value came entirely from the defaults.
func (l locator) describe(path []string) string {
	node := l.root
	if node != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		node = node.Content[0]
	}
	line := 0
	for _, key := range path {
		child := mappingValue(node, key)
		if child == nil {
			break
		}
		node, line = child.value, child.key.Line
	}
	if line == 0 {
		return ""
	}
	return fmt.Sprintf("line %d: ", line)
}

type keyValue struct{ key, value *yaml.Node }

func mappingValue(node *yaml.Node, key string) *keyValue {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return &keyValue{key: node.Content[i], value: node.Content[i+1]}
		}
	}
	return nil
}
