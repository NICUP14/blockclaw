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
	"os"
	"slices"
	"sort"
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

	// Retired names the keys the file still has that Claw no longer
	// reads, each with its line and where its setting went, for Claw
	// doctor. They do not stop the file from loading.
	Retired []string `yaml:"-"`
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
		// Effort is how hard a role's model thinks. The classifier answers one
		// narrow question; tasks are multi-step tool use.
		Effort: map[string]string{RoleFast: "low", RoleDefault: "medium", RoleSmart: "high"},
		// The models' prices live only in config.yaml (prices): every
		// model a role names needs one there.
		WorkerRole: RoleDefault,
		Budget:     Budget{MonthlyUSD: 200, WarnAt: []int{75, 90, 100}},
		Limits: Limits{
			Tasks:      3,
			Workers:    5,
			TaskTokens: 400_000,
			TaskSteps:  80,
			TaskTime:   Duration(time.Hour),
		},
		Context: Context{RecentTurnsTokens: 30_000},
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
		var rest error
		cfg.Retired, rest = retiredKeys(err, where)
		if rest != nil {
			return Config{}, cleanYAMLError(rest)
		}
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

// retired are the keys Claw no longer reads, by path, with where their
// setting went. A file written before they moved still loads, so the
// service keeps running; claw doctor names each one left.
var retired = []struct {
	path  []string
	moved string
}{
	{[]string{"notify", "job_report"}, "the jobs module's settings, /etc/claw/jobs/config.yaml (notify.job_report)"},
	{[]string{"notify", "digest"}, "the jobs module's settings, /etc/claw/jobs/config.yaml (notify.digest)"},
}

// retiredKeys takes the unknown-key errors of the retired keys out of a
// decoding error, and says where each went. rest is what remains of the
// error, nil when nothing does. The decoder reads every other key all the
// same: an unknown key is reported, not fatal, until the end.
func retiredKeys(err error, where locator) (moved []string, rest error) {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		return nil, err
	}
	var left []string
	for _, message := range typeErr.Errors {
		known := false
		for _, key := range retired {
			at := where.describe(key.path)
			if at != "" && where.has(key.path) && strings.HasPrefix(message, at+"field "+key.path[len(key.path)-1]+" not found") {
				known = true
				moved = append(moved, fmt.Sprintf("%s%s is no longer read here: it moved to %s. Move the line there, then delete it here",
					at, strings.Join(key.path, "."), key.moved))
			}
		}
		if !known {
			left = append(left, message)
		}
	}
	if len(left) > 0 {
		return moved, &yaml.TypeError{Errors: left}
	}
	return moved, nil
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
	for _, name := range sortedKeys(c.Features) {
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
	return sortedKeys(seen)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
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

// has reports whether every part of path is in the file.
func (l locator) has(path []string) bool {
	node := l.root
	if node != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		node = node.Content[0]
	}
	for _, key := range path {
		child := mappingValue(node, key)
		if child == nil {
			return false
		}
		node = child.value
	}
	return true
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
