package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// prices are what every file must give: the models' prices and sizes
// live only in config.yaml, so a file that leaves them out names each
// model without them.
const prices = `prices:
  litellm/claude-haiku-5-5:  {input: 1, output: 1}
  litellm/claude-sonnet-5-5: {input: 1, output: 1}
  litellm/claude-opus-5-5:   {input: 1, output: 1}
models:
  litellm/claude-haiku-5-5:  {context: 1000000, output: 128000}
  litellm/claude-sonnet-5-5: {context: 1000000, output: 128000}
  litellm/claude-opus-5-5:   {context: 1000000, output: 128000}
`

func TestAFileOfOnlyPricesGivesTheDefaults(t *testing.T) {
	cfg, err := Parse([]byte(prices))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Limits.Tasks != 3 || cfg.Limits.Workers != 5 {
		t.Errorf("limits = %+v, want the defaults 3 tasks and 5 workers", cfg.Limits)
	}
	if got := cfg.Supervisor.ProbeEvery.Std(); got != time.Minute {
		t.Errorf("probe_every = %s, want 1m", got)
	}
	if !cfg.Notify.Result || !cfg.Notify.Failed || !cfg.Notify.NeedsYou {
		t.Errorf("notify = %+v, want everything to buzz", cfg.Notify)
	}
	if cfg.Assist.Tools != nil {
		t.Errorf("assist.tools = %v, want it unset, so the modules name their own", cfg.Assist.Tools)
	}
}

// The prices and sizes have no default: a file without them names every
// model a role uses, so the spend is never tracked at a made-up price and
// no answer is bounded by a made-up size.
func TestAFileWithoutPricesOrSizesNamesEveryModelWithoutThem(t *testing.T) {
	_, err := Parse(nil)
	for _, model := range []string{"litellm/claude-haiku-5-5", "litellm/claude-sonnet-5-5", "litellm/claude-opus-5-5"} {
		for _, missing := range []string{"prices", "models"} {
			if err == nil || !strings.Contains(err.Error(), `model "`+model+`" has no entry under `+missing) {
				t.Errorf("Parse(nil): err = %v, want %s named for %s", err, model, missing)
			}
		}
	}
}

// A task's turns are compacted at recent_turns_tokens, and one more piece
// up to limits.input_tokens must still fit after that: a role whose models
// have less room is refused, so no task runs out of room before it is
// compacted. Every role counts: a job's task may run on any, fast included.
func TestRecentTurnsAndOnePieceMustFitTheRoomOfEveryRole(t *testing.T) {
	small := strings.Replace(prices, "litellm/claude-sonnet-5-5: {context: 1000000, output: 128000}",
		"litellm/claude-sonnet-5-5: {context: 200000, output: 64000}", 1)
	_, err := Parse([]byte(small))
	if err == nil || !strings.Contains(err.Error(), `more than the role "default" has room for (168000`) {
		t.Errorf("err = %v, want the default role refused for its room", err)
	}
	if _, err := Parse([]byte(small + "context:\n  recent_turns_tokens: 30000\n")); err != nil {
		t.Errorf("with 30000 recent turns: %v", err)
	}
	fast := strings.Replace(prices, "litellm/claude-haiku-5-5:  {context: 1000000, output: 128000}",
		"litellm/claude-haiku-5-5:  {context: 200000, output: 64000}", 1)
	if _, err := Parse([]byte(fast)); err == nil || !strings.Contains(err.Error(), `the role "fast" has room for`) {
		t.Errorf("err = %v, want the fast role refused for its room", err)
	}
}

// An empty list is the owner's choice of no tools, not "unset".
func TestAnEmptyToolListIsKept(t *testing.T) {
	cfg, err := Parse([]byte(prices + "assist:\n  tools: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Assist.Tools == nil {
		t.Error("tools: [] became unset, so the modules' own tools would run")
	}
}

func TestParseOverridesOnlyWhatIsWritten(t *testing.T) {
	cfg, err := Parse([]byte(prices + `
budget:
  warn_at: [50, 80]
limits:
  tasks: 1
roles:
  smart: [litellm/claude-opus-5-5, litellm/claude-sonnet-5-5]
supervisor:
  tool_timeout: 90s
channels:
  telegram:
    token: telegram_bot_token
    owner_ids: [42]
notify:
  failed: false
features:
  library: false
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := cfg.Budget.WarnAt; len(got) != 2 || got[0] != 50 || got[1] != 80 {
		t.Errorf("warn_at = %v, want [50 80]", got)
	}
	if cfg.Budget.MonthlyUSD != 200 {
		t.Errorf("monthly_usd = %v, want the default 200", cfg.Budget.MonthlyUSD)
	}
	if cfg.Limits.Tasks != 1 || cfg.Limits.Workers != 5 {
		t.Errorf("limits = %+v, want tasks 1 and the default 5 workers", cfg.Limits)
	}
	if len(cfg.Roles[RoleSmart]) != 2 {
		t.Errorf("smart = %v, want two models", cfg.Roles[RoleSmart])
	}
	if len(cfg.Roles[RoleFast]) != 1 {
		t.Errorf("fast = %v, want the default to survive", cfg.Roles[RoleFast])
	}
	if got := cfg.Supervisor.ToolTimeout.Std(); got != 90*time.Second {
		t.Errorf("tool_timeout = %s, want 90s", got)
	}
	if cfg.Enabled("library") || !cfg.Enabled("memory") {
		t.Errorf("features = %v, want library off and memory still on", cfg.Features)
	}
	if cfg.OwnerChannel() != "telegram" {
		t.Errorf("OwnerChannel() = %q, want telegram", cfg.OwnerChannel())
	}
	if ids, ok := cfg.Channels["telegram"].Settings["owner_ids"].([]any); !ok || len(ids) != 1 || ids[0] != 42 {
		t.Errorf("the channel's own keys = %v, want owner_ids kept for its adapter", cfg.Channels["telegram"].Settings)
	}
	if got := strings.Join(cfg.SecretNames(), ","); got != "litellm_key,telegram_bot_token" {
		t.Errorf("SecretNames() = %s", got)
	}
}

// A provider written in config.yaml replaces the default entry whole. Left
// without base_url, its requests would carry the gateway's key to the
// provider's public address; it goes to the gateway instead.
func TestAProviderWrittenWithoutAnAddressUsesTheGateway(t *testing.T) {
	cfg, err := Parse([]byte(prices + "providers:\n  litellm:\n    kind: anthropic\n    key: litellm_key\n  direct:\n    kind: anthropic\n    key: k\n    base_url: https://api.example.com\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Providers["litellm"]; got.BaseURL != GatewayAddress {
		t.Errorf("litellm = %+v, want the gateway's address", got)
	}
	if got := cfg.Providers["direct"].BaseURL; got != "https://api.example.com" {
		t.Errorf("an address that is written is replaced: %q", got)
	}
}

func TestParseReportsMistakesWithTheirLine(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "unknown key",
			yaml: "limits:\n  taskz: 3\n",
			want: "line 2: field taskz not found",
		},
		{
			name: "bad duration",
			yaml: "supervisor:\n  probe_every: soon\n",
			want: `line 2: "soon" is not a duration`,
		},
		{
			name: "provider without a kind",
			yaml: "providers:\n  local:\n    key: k\n",
			want: `line 2: provider "local" needs kind`,
		},
		{
			name: "role names an unknown provider",
			yaml: "roles:\n  default: [nowhere/model]\n",
			want: `line 2: model "nowhere/model" names the unknown provider "nowhere"`,
		},
		{
			name: "model without a provider prefix",
			yaml: "roles:\n  default: [claude-sonnet-5-5]\n",
			want: `line 2: model "claude-sonnet-5-5" must be written as provider/model`,
		},
		{
			name: "model without a price",
			yaml: "roles:\n  smart: [anthropic/claude-new]\n",
			want: `line 2: model "anthropic/claude-new" has no entry under prices`,
		},
		{
			name: "model without sizes",
			yaml: "roles:\n  smart: [anthropic/claude-new]\n",
			want: `line 2: model "anthropic/claude-new" has no entry under models`,
		},
		{
			name: "sizes whose output does not fit the context",
			yaml: "models:\n  anthropic/claude-new: {context: 1000, output: 1000}\n",
			want: `line 2: "anthropic/claude-new" needs a positive context and output, the output smaller than the context`,
		},
		{
			name: "unknown effort level",
			yaml: "effort:\n  default: extreme\n",
			want: `line 2: effort "extreme" is not one of low, medium, high, xhigh, max`,
		},
		{
			name: "effort for an undefined role",
			yaml: "effort:\n  genius: high\n",
			want: `line 2: effort is set for "genius", which is not a defined role`,
		},
		{
			name: "price without output",
			yaml: "prices:\n  anthropic/claude-new: {input: 1}\n",
			want: `line 2: the price of "anthropic/claude-new" needs a positive input and output`,
		},
		{
			name: "workers on the fast role",
			yaml: "worker_role: fast\n",
			want: "line 1: workers must not run on the fast role",
		},
		{
			name: "zero limit",
			yaml: "\n\nlimits:\n  workers: 0\n",
			want: "line 4: limits.workers must be positive",
		},
		{
			name: "threshold out of range",
			yaml: "budget:\n  warn_at: [75, 140]\n",
			want: "line 2: warn_at holds percentages between 1 and 100, not 140",
		},
		{
			name: "two channels",
			yaml: "channels:\n  telegram:\n    token: t\n    owner_ids: [1]\n  matrix:\n    token: m\n    owner_ids: [2]\n",
			want: "line 1: Claw talks to its owner through one chat channel; channels lists 2 (matrix, telegram): keep one",
		},
		{
			name: "assist role that is not a role",
			yaml: "assist:\n  role: telepathic\n",
			want: `line 2: assist.role "telepathic" is not a role under roles`,
		},
		{
			name: "assist steps out of range",
			yaml: "assist:\n  max_steps: 0\n",
			want: "line 2: assist.max_steps must be between 1 and 10, not 0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml))
			if err == nil {
				t.Fatalf("Parse succeeded, want an error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()

	cfg, err := Load(filepath.Join(dir, "missing.yaml"))
	if err != nil {
		t.Fatalf("Load of a missing file: %v", err)
	}
	if cfg.ShellBox != "default" {
		t.Errorf("a missing file must give the defaults, got shell_box %q", cfg.ShellBox)
	}

	bad := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(bad, []byte("shell_box: \"\"\n"+prices), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(bad)
	if err == nil || !strings.Contains(err.Error(), bad+": line 1: shell_box must name a box") {
		t.Errorf("Load error = %v, want the file name and the line", err)
	}
}

func TestFeaturesAreOnUnlessSwitchedOff(t *testing.T) {
	cfg, err := Parse([]byte(prices + "features:\n  library: false\n  telepathy: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled("library") || !cfg.Enabled("memory") || !cfg.Enabled("telepathy") {
		t.Errorf("Enabled: library %v, memory %v, telepathy %v; want off, on, on",
			cfg.Enabled("library"), cfg.Enabled("memory"), cfg.Enabled("telepathy"))
	}
	if unknown := cfg.UnknownFeatures([]string{"library", "memory"}); len(unknown) != 1 || unknown[0] != "telepathy" {
		t.Errorf("UnknownFeatures = %v, want [telepathy]", unknown)
	}
}
