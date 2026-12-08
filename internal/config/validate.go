package config

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// reporter records one problem at the line of the given key.
type reporter func(path []string, format string, args ...any)

// validate returns one message per problem, each starting with its line.
// Each section of config.yaml is checked by a function of its own.
func (c Config) validate(at locator) []string {
	var problems []string
	report := func(path []string, format string, args ...any) {
		problems = append(problems, at.describe(path)+fmt.Sprintf(format, args...))
	}
	for _, check := range []func(reporter){
		c.validateProviders, c.validateRoles, c.validateBudget, c.validateLimits,
		c.validateBoxes, c.validateChannels, c.validateAssist,
	} {
		check(report)
	}
	return problems
}

// validateProviders checks each model provider.
func (c Config) validateProviders(report reporter) {
	for _, name := range slices.Sorted(maps.Keys(c.Providers)) {
		p := c.Providers[name]
		if p.Kind == "" {
			report([]string{"providers", name}, "provider %q needs kind: the API format it speaks, as the shipped config.yaml's provider names it", name)
		}
		if p.Key == "" {
			report([]string{"providers", name}, "provider %q needs key: the name of its secret", name)
		}
	}
}

// validateRoles checks roles, effort and prices, which refer to each other.
func (c Config) validateRoles(report reporter) {
	for _, role := range slices.Sorted(maps.Keys(c.Roles)) {
		models := c.Roles[role]
		if len(models) == 0 {
			report([]string{"roles", role}, "role %q lists no model", role)
		}
		for _, model := range models {
			provider, id, ok := strings.Cut(model, "/")
			if !ok || provider == "" || id == "" {
				report([]string{"roles", role}, "model %q must be written as provider/model", model)
				continue
			}
			if _, known := c.Providers[provider]; !known {
				report([]string{"roles", role}, "model %q names the unknown provider %q", model, provider)
			}
			if _, priced := c.Prices[model]; !priced {
				report([]string{"roles", role}, "model %q has no entry under prices, so its spend could not be tracked", model)
			}
			if _, sized := c.Models[model]; !sized {
				report([]string{"roles", role}, "model %q has no entry under models, so how much it can take and write is not known", model)
			}
		}
	}
	for _, role := range slices.Sorted(maps.Keys(c.Effort)) {
		if _, ok := c.Roles[role]; !ok {
			report([]string{"effort", role}, "effort is set for %q, which is not a defined role", role)
		}
		if !isEffortLevel(c.Effort[role]) {
			report([]string{"effort", role}, "effort %q is not one of %s", c.Effort[role], strings.Join(EffortLevels, ", "))
		}
	}
	for _, model := range slices.Sorted(maps.Keys(c.Prices)) {
		if p := c.Prices[model]; p.Input <= 0 || p.Output <= 0 || p.CacheRead < 0 {
			report([]string{"prices", model}, "the price of %q needs a positive input and output", model)
		}
	}
	for _, model := range slices.Sorted(maps.Keys(c.Models)) {
		if m := c.Models[model]; m.Context <= 0 || m.Output <= 0 || m.Output >= m.Context {
			report([]string{"models", model}, "%q needs a positive context and output, the output smaller than the context", model)
		}
	}
	for _, role := range []string{RoleFast, RoleDefault} {
		if _, ok := c.Roles[role]; !ok {
			report([]string{"roles"}, "role %q is required", role)
		}
	}
	if _, ok := c.Roles[c.WorkerRole]; !ok {
		report([]string{"worker_role"}, "worker_role %q is not a defined role", c.WorkerRole)
	}
	if c.WorkerRole == RoleFast {
		report([]string{"worker_role"}, "workers must not run on the fast role, which is reserved for the classifier")
	}
}

// validateBudget checks the monthly cap and its warnings.
func (c Config) validateBudget(report reporter) {
	if c.Budget.MonthlyUSD <= 0 {
		report([]string{"budget", "monthly_usd"}, "monthly_usd must be positive")
	}
	for _, percent := range c.Budget.WarnAt {
		if percent <= 0 || percent > 100 {
			report([]string{"budget", "warn_at"}, "warn_at holds percentages between 1 and 100, not %d", percent)
		}
	}
}

// validateLimits checks that every limit, interval and threshold is positive.
func (c Config) validateLimits(report reporter) {
	positive := []struct {
		path  []string
		value int
	}{
		{[]string{"limits", "tasks"}, c.Limits.Tasks},
		{[]string{"limits", "workers"}, c.Limits.Workers},
		{[]string{"limits", "task_tokens"}, c.Limits.TaskTokens},
		{[]string{"limits", "task_steps"}, c.Limits.TaskSteps},
		{[]string{"limits", "task_time"}, int(c.Limits.TaskTime)},
		{[]string{"limits", "input_tokens"}, c.Limits.InputTokens},
		{[]string{"limits", "output_tokens"}, c.Limits.OutputTokens},
		{[]string{"context", "recent_turns_tokens"}, c.Context.RecentTurnsTokens},
		{[]string{"supervisor", "probe_every"}, int(c.Supervisor.ProbeEvery)},
		{[]string{"supervisor", "failures"}, c.Supervisor.Failures},
		{[]string{"supervisor", "window"}, int(c.Supervisor.Window)},
		{[]string{"supervisor", "needs_you_after"}, int(c.Supervisor.NeedsYouAfter)},
		{[]string{"supervisor", "tool_timeout"}, int(c.Supervisor.ToolTimeout)},
	}
	for _, p := range positive {
		if p.value <= 0 {
			report(p.path, "%s must be positive", strings.Join(p.path, "."))
		}
	}
	// A task's context is compacted once its turns pass
	// recent_turns_tokens; one more piece must still fit after that, or
	// the task runs out of room before it is ever compacted. Any role
	// may run a task: a job names its own, fast included.
	for _, role := range slices.Sorted(maps.Keys(c.Roles)) {
		if room, need := c.InputRoom(role), c.Context.RecentTurnsTokens+c.Limits.InputTokens; room > 0 && need > room {
			report([]string{"context", "recent_turns_tokens"}, "recent_turns_tokens and limits.input_tokens together (%d tokens) are more than the role %q has room for (%d: the smallest context of its models less the answer each is asked for): lower recent_turns_tokens", need, role, room)
		}
	}
}

// validateBoxes checks the box settings.
func (c Config) validateBoxes(report reporter) {
	if c.ShellBox == "" {
		report([]string{"shell_box"}, "shell_box must name a box")
	}
}

// validateChannels checks the chat channel: one at most, with a token.
// Its other keys are its adapter's, which checks them. Claw has one owner and talks to them in one place, so there
// is never a question of where a message goes.
func (c Config) validateChannels(report reporter) {
	if len(c.Channels) > 1 {
		report([]string{"channels"}, "Claw talks to its owner through one chat channel; channels lists %d (%s): keep one",
			len(c.Channels), strings.Join(slices.Sorted(maps.Keys(c.Channels)), ", "))
	}
	for _, name := range slices.Sorted(maps.Keys(c.Channels)) {
		ch := c.Channels[name]
		if ch.Token == "" {
			report([]string{"channels", name}, "channel %q needs token: the name of its secret", name)
		}
	}
}

// validateAssist checks the fast model's allowlist patterns.
func (c Config) validateAssist(report reporter) {
	if _, known := c.Roles[c.Assist.Role]; !known {
		report([]string{"assist", "role"}, "assist.role %q is not a role under roles", c.Assist.Role)
	}
	if c.Assist.MaxSteps < 1 || c.Assist.MaxSteps > 10 {
		report([]string{"assist", "max_steps"}, "assist.max_steps must be between 1 and 10, not %d", c.Assist.MaxSteps)
	}
	for i, pattern := range c.Assist.Tools {
		if _, err := path.Match(pattern, ""); err != nil || !strings.Contains(pattern, ".") {
			report([]string{"assist", "tools"}, "assist.tools[%d]: %q is not a pattern over ability.tool, such as memory.*", i, pattern)
		}
	}
}
