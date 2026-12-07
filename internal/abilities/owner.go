package abilities

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
)

// Some calls are made without a full task: by the fast model going over a
// message, by the kernel undoing a change the owner chose to undo. They
// never reach the outside world. The fast model's are also limited to an
// allowlist: the owner's (assist.tools in config.yaml) when they set one,
// else the tools the modules in use name as their own
// (contract.Guide.QuickTools). An undo is not: its calls are the reverse
// a module wrote into its result, run because the owner chose to. This
// file is that limit.

// Allowed reports why a call may not be made outside a full task, or nil.
// The tool must exist, match the allowlist, not be external, and its
// arguments must fit its schema.
func (s *Service) Allowed(call contract.Call) error {
	if _, _, ok := strings.Cut(call.Tool, "."); !ok {
		return fmt.Errorf("%q is not a tool name", call.Tool)
	}
	if !s.allowlisted(call.Tool) {
		return fmt.Errorf("%s is not on the list of tools that may run without a task (assist.tools in config.yaml, or what the modules name when it is not set)", call.Tool)
	}
	return s.runsWithoutATask(call)
}

// runsWithoutATask reports why a call may not run outside a full task,
// whoever chose it, or nil: the tool must exist, not be external, and its
// arguments must fit its schema.
func (s *Service) runsWithoutATask(call contract.Call) error {
	ability, tool, ok := strings.Cut(call.Tool, ".")
	if !ok || ability == "" || tool == "" {
		return fmt.Errorf("%q is not a tool name", call.Tool)
	}
	if !s.visible(ability) {
		return fmt.Errorf("there is no ability named %q", ability)
	}
	hit, found, err := s.lookup(ability, tool)
	switch {
	case err != nil:
		return err
	case !found:
		return fmt.Errorf("%s has no tool named %q", ability, tool)
	case hit.Effect == guard.External || hit.Effect == "":
		return fmt.Errorf("%s reaches the outside world, so it only runs inside a task, under the guard", call.Tool)
	}
	args := call.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	return ValidateArgs(hit.Schema, args)
}

// allowlisted reports whether a tool name matches the allowlist.
func (s *Service) allowlisted(name string) bool {
	patterns := s.config().Assist.Tools
	if patterns == nil && s.quickTools != nil {
		patterns = s.quickTools()
	}
	for _, pattern := range patterns {
		if matched, _ := path.Match(pattern, name); matched {
			return true
		}
	}
	return false
}

// CallAllowed runs a call that Allowed accepts, through the same guard and
// audit log as any other. The caller puts who it is made for in ctx.
func (s *Service) CallAllowed(ctx context.Context, call contract.Call) (contract.Result, error) {
	if err := s.Allowed(call); err != nil {
		return contract.ErrorResult(err.Error()), nil
	}
	return s.callWithoutATask(ctx, call)
}

// CallReverse runs a reverse call the owner chose to run (an undo), which
// is not limited to the fast model's allowlist: a module wrote it, not a
// model. It still never reaches the outside world, and goes through the
// same guard and audit log as any other.
func (s *Service) CallReverse(ctx context.Context, call contract.Call) (contract.Result, error) {
	if err := s.runsWithoutATask(call); err != nil {
		return contract.ErrorResult(err.Error()), nil
	}
	return s.callWithoutATask(ctx, call)
}

func (s *Service) callWithoutATask(ctx context.Context, call contract.Call) (contract.Result, error) {
	args := call.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	return s.Call(ctx, call.Tool, args)
}

// AllowedTools lists the tools the allowlist permits, with their argument
// schemas, for the fast model's instructions.
func (s *Service) AllowedTools() []Hit {
	all, err := s.index.All()
	if err != nil {
		return nil
	}
	var tools []Hit
	for ability, hits := range all {
		if ability == "" || !s.visible(ability) {
			continue
		}
		for _, hit := range hits {
			if hit.Kind == KindTool {
				hit.Effect = s.effectOf(ability, hit.Name, hit.Effect)
			}
			if hit.Kind == KindTool && hit.Effect != guard.External && hit.Effect != "" && s.allowlisted(hit.FullName()) {
				tools = append(tools, hit)
			}
		}
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].FullName() < tools[j].FullName() })
	return tools
}

// DescribeAllowed writes the tools the allowlist permits, for the fast
// model's instructions.
func (s *Service) DescribeAllowed() string { return DescribeTools(s.AllowedTools()) }

// active returns the built-ins that are in use: enabled, and not replaced
// by an MCP server of the same name.
func (s *Service) active() []contract.Builtin {
	s.mu.RLock()
	builtins := make([]contract.Builtin, 0, len(s.builtins))
	for name, builtin := range s.builtins {
		if _, replaced := s.snapshot.Manifests[name]; !replaced {
			builtins = append(builtins, builtin)
		}
	}
	s.mu.RUnlock()
	var active []contract.Builtin
	for _, builtin := range builtins {
		if s.enabled(builtin.Name()) {
			active = append(active, builtin)
		}
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Name() < active[j].Name() })
	return active
}

// InUse reports whether the built-in of that name is in use: registered,
// enabled, and not replaced by an MCP server of the same name. The kernel
// asks before it tells a module of an event.
func (s *Service) InUse(name string) bool {
	for _, builtin := range s.active() {
		if builtin.Name() == name {
			return true
		}
	}
	return false
}

// Looking reports why a call does not merely look, or nil. A scheduled
// job's check is run by the kernel without a model, so it may only hold
// calls to read-class tools that exist, with arguments that fit.
func (s *Service) Looking(call contract.Call) error {
	ability, tool, ok := strings.Cut(call.Tool, ".")
	if !ok || ability == "" || tool == "" {
		return fmt.Errorf("%q is not a tool name", call.Tool)
	}
	if !s.visible(ability) {
		return fmt.Errorf("there is no ability named %q", ability)
	}
	hit, found, err := s.lookup(ability, tool)
	switch {
	case err != nil:
		return err
	case !found:
		return fmt.Errorf("%s has no tool named %q", ability, tool)
	case hit.Effect != guard.Read:
		return fmt.Errorf("%s does more than look (it is %s)", call.Tool, orUndeclared(hit.Effect))
	}
	args := call.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	return ValidateArgs(hit.Schema, args)
}

func orUndeclared(effect guard.Effect) string {
	if effect == "" {
		return "undeclared"
	}
	return string(effect)
}
