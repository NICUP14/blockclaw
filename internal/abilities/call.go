// Call runs one tool of an ability: checks it, has the guard decide,
// routes it to whatever implements the ability, and keeps the result
// small, redacted and audited.

package abilities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// Call runs one tool on behalf of the origin carried by ctx: it validates
// the arguments, asks the guard, routes the call under a deadline, trims
// the result and writes the audit log.
//
// Everything the model can act on comes back as a Result, failures
// included. The error is non-nil only when ctx itself was cancelled.
func (s *Service) Call(ctx context.Context, fullName string, args json.RawMessage) (contract.Result, error) {
	ability, toolName, ok := strings.Cut(strings.TrimSpace(fullName), ".")
	if !ok || ability == "" || toolName == "" {
		return contract.ErrorResult(fmt.Sprintf("%q is not a tool name: write it as ability.tool, as the catalog shows it", fullName)), nil
	}
	if !s.visible(ability) {
		return contract.ErrorResult(fmt.Sprintf("there is no ability named %q", ability)), nil
	}

	if manifest, ok := s.manifest(ability); ok && manifest.Excludes(toolName) {
		return contract.ErrorResult(fmt.Sprintf("%s is not offered: Claw leaves it out on purpose.", fullName)), nil
	}
	hit, found, err := s.lookup(ability, toolName)
	if err != nil {
		return contract.ErrorResult("the ability index could not be read"), nil
	}
	if !found {
		return contract.ErrorResult(s.unknownTool(ability, toolName)), nil
	}
	if err := ValidateArgs(hit.Schema, args); err != nil {
		// The call never reaches the ability. It is still worth an
		// issue: a tool whose arguments keep being got wrong has a schema
		// or a description that misleads.
		s.report(contract.Problem{
			Kind: "tool-failure", Where: ability, TaskID: guard.OriginFrom(ctx).TaskID,
			Summary:  fmt.Sprintf("%s was called with arguments that do not fit its schema", fullName),
			Evidence: err.Error(),
		})
		// The schema comes back with the refusal, so one retry is enough.
		return contract.ErrorResult(fmt.Sprintf("%s was not called: %v\nIts arguments: %s", fullName, err, CompactSchema(hit.Schema))), nil
	}

	action := guard.Action{Tool: ability + "." + toolName, Effect: hit.Effect, Args: args}
	if action.Effect == "" {
		action.Effect = s.guard.DefaultEffect()
	}
	// A block the owner is asked about says what the tool does.
	about := textutil.FirstSentence(hit.Description, 200)
	// A call that carries secrets goes through the guard's gate for them,
	// with where they would go.
	refs, err := secrets.RefsJSON(args)
	if err != nil {
		return contract.ErrorResult(fmt.Sprintf("%s was not called: %v. Nothing was sent.", action.Tool, err)), nil
	}
	var carried *guard.Carried
	var verdict guard.Verdict
	if len(refs) > 0 {
		carried = &guard.Carried{Store: s.secrets, Refs: refs, To: secrets.Destination{Kind: secrets.TargetTool, Name: action.Tool}}
		verdict = s.guard.DecideSecrets(ctx, action, *carried)
	} else {
		verdict = s.guard.Decide(ctx, action)
	}
	if !verdict.Allow && carried != nil {
		return s.secretsRefused(action, refs, verdict).Describing(action.Tool, about), nil
	}
	if !verdict.Allow {
		s.guard.Record(ctx, action, verdict, guard.Outcome{})
		return contract.Refused(s.guard.Quote(action), verdict).Describing(action.Tool, about), nil
	}

	callArgs := args
	if carried != nil {
		filled, err := s.secrets.FillJSON(args, carried.To)
		if err != nil {
			refused := guard.Verdict{Decider: guard.DeciderRefuse, By: secrets.ByTarget, Reason: err.Error()}
			s.guard.RecordSecrets(ctx, action, *carried, refused)
			return s.secretsRefused(action, refs, refused), nil
		}
		s.guard.RecordSecrets(ctx, action, *carried, verdict)
		callArgs = filled
	}

	started := time.Now()
	result, callErr := s.route(ctx, ability, toolName, callArgs)
	outcome := guard.Outcome{Duration: time.Since(started)}

	if callErr != nil {
		if ctx.Err() != nil && !errors.Is(callErr, context.DeadlineExceeded) {
			return contract.Result{}, ctx.Err() // the task was stopped
		}
		outcome.Error = callErr.Error()
		s.guard.Record(ctx, action, verdict, outcome)
		var refused unavailable
		if errors.As(callErr, &refused) {
			// Nothing was tried, so nothing failed: the supervisor already
			// knows, and an issue would only repeat it.
			return contract.ErrorResult(fmt.Sprintf("%s was not called: %v", action.Tool, callErr)), nil
		}
		s.callFailed(ctx, ability, action.Tool, callErr)
		return contract.ErrorResult(s.redact(fmt.Sprintf("%s failed: %v", action.Tool, callErr))), nil
	}

	result = s.finish(ctx, result)
	outcome.OK = !result.IsError
	if result.IsError {
		outcome.Error = result.Text()
	}
	outcome.ResultTokens = provider.EstimateTokens(result.Blocks)
	s.guard.Record(ctx, action, verdict, outcome)
	if outcome.OK {
		s.countUse(ability)
	}
	return contract.Allowed(result, s.guard.Quote(action), verdict), nil
}

// lookup finds a tool in the index, including the synthetic read_resource
// of an ability that offers documents. Each takes its effect through
// effectOf, read_resource declared a read like any tool that only looks.
func (s *Service) lookup(ability, tool string) (Hit, bool, error) {
	hit, found, err := s.index.Tool(ability, tool)
	if found {
		hit.Effect = s.effectOf(ability, tool, hit.Effect)
	}
	if err != nil || found || tool != readResourceTool {
		return hit, found, err
	}
	entries, err := s.index.Of(ability)
	if err != nil {
		return Hit{}, false, err
	}
	for _, entry := range entries {
		if entry.Kind == KindResource {
			return Hit{Kind: KindTool, Ability: ability, Name: readResourceTool,
				Schema: json.RawMessage(readResourceSchema), Effect: s.effectOf(ability, tool, guard.Read)}, true, nil
		}
	}
	return Hit{}, false, nil
}

// effectOf is a tool's effect as the guard sees it. The classes of a
// ability the agent installed are its own claim, declared in its
// manifest or proposed from the server's hints, so they are not taken as
// they are (guard.Rules.Unvouched). The owner vouches for them by
// installing the same source themselves (claw abilities add), which makes
// the record theirs; protected and shipped abilities keep their classes.
func (s *Service) effectOf(ability, tool string, declared guard.Effect) guard.Effect {
	if s.core == nil {
		return declared
	}
	row, err := s.core.Ability(ability)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return declared // protected or shipped: no record, root's files
	case err == nil && row.InstalledBy != store.InstalledByAgent:
		return declared
	}
	// The agent's, or the record cannot be read: fail closed.
	if declared == "" {
		declared = s.guard.DefaultEffect()
	}
	return s.guard.Rules().Unvouched(ability, tool, declared)
}

// unavailable is the error of a call that was refused before it was
// tried, because what would run it cannot take calls right now. It is not
// a failure of the tool: it is neither counted nor filed as an issue.
type unavailable struct{ reason string }

func (u unavailable) Error() string { return u.reason }

// route sends the call to whatever implements the ability, under the
// ability's deadline.
func (s *Service) route(ctx context.Context, ability, tool string, args json.RawMessage) (contract.Result, error) {
	manifest, isManifest := s.manifest(ability)
	if !isManifest {
		builtin, ok := s.builtin(ability)
		if !ok {
			// The ability was removed while the call was on its way.
			return contract.Result{}, unavailable{fmt.Sprintf("there is no ability named %q any more", ability)}
		}
		ctx, cancel := context.WithTimeout(ctx, builtinTimeout(builtin, tool, s.config().Supervisor.ToolTimeout.Std()))
		defer cancel()
		return builtin.Call(ctx, tool, args)
	}

	unit := unitOf(manifest)
	switch {
	case s.building(unit):
		return contract.Result{}, unavailable{fmt.Sprintf("the %s box is still being built; try again in a few minutes", manifest.Box)}
	case s.degraded(unit):
		return contract.Result{}, unavailable{fmt.Sprintf("%s is degraded: it keeps failing and is being brought back in the background. Use another route for now", ability)}
	case manifest.Box != "" && !s.Ready(manifest.Box):
		return contract.Result{}, unavailable{fmt.Sprintf("the %s box's instance is not ready: it is starting, or its build failed and is being retried in the background. "+
			"Try again in a few minutes, or use another route for now", manifest.Box)}
	}

	timeout := s.config().Supervisor.ToolTimeout.Std()
	if manifest.Timeout > 0 {
		timeout = time.Duration(manifest.Timeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	result, err := s.invoke(ctx, manifest, tool, args)
	if errors.Is(err, context.DeadlineExceeded) || (err != nil && ctx.Err() == context.DeadlineExceeded) {
		return contract.Result{}, fmt.Errorf("timeout after %s: %w", timeout, context.DeadlineExceeded)
	}
	return result, err
}

// builtinTimeout is how long one call of a built-in's tool may run: what
// the tool declares, else the default.
func builtinTimeout(builtin contract.Builtin, tool string, fallback time.Duration) time.Duration {
	for _, declared := range builtin.Tools() {
		if declared.Name == tool && declared.Timeout > 0 {
			return declared.Timeout
		}
	}
	return fallback
}

// finish trims a result, removes secret values from it and notes where
// oversized output was saved.
func (s *Service) finish(ctx context.Context, result contract.Result) contract.Result {
	origin := guard.OriginFrom(ctx)
	redact := func(text string) string { return s.guard.RedactFields(s.redact(text)) }
	tools := config.KernelSettingsOf(s.settings).Tools
	trimmer := contract.Trimmer{
		SpillDir: func() string {
			if origin.TaskID == 0 {
				return ""
			}
			return filepath.Join(s.layout.TaskDir(origin.TaskID), "results")
		},
		// Again after a web page becomes text, which decodes what the
		// first pass could not recognise.
		Redact:    redact,
		ListItems: tools.ListItems, Images: tools.Images,
	}
	// Secrets and credential fields go before anything is trimmed, so a
	// long result spilled to a file is as clean as the part the model sees.
	for i := range result.Blocks {
		if result.Blocks[i].Type == provider.BlockText {
			result.Blocks[i].Text = redact(result.Blocks[i].Text)
		}
	}
	return trimmer.Trim(result)
}

// callFailed files an issue for a call that could not be completed and
// has the ability's unit supervised. The failed call is not counted
// against the unit by itself: the round's probe tells a broken server from
// a call that went wrong, and restarts what needs restarting.
func (s *Service) callFailed(ctx context.Context, ability, tool string, err error) {
	kind := "tool-failure"
	if errors.Is(err, context.DeadlineExceeded) {
		kind = "timeout"
	}
	s.report(contract.Problem{
		Kind:     kind,
		Where:    ability,
		Summary:  fmt.Sprintf("%s failed", tool),
		Evidence: s.redact(err.Error()),
		TaskID:   guard.OriginFrom(ctx).TaskID,
	})
	if manifest, ok := s.manifest(ability); ok {
		s.superviseSoon(unitOf(manifest))
	}
}

// countUse records a successful use, shown by abilities info.
func (s *Service) countUse(ability string) {
	if s.core == nil {
		return
	}
	if err := s.core.RecordUse(ability); err != nil {
		s.logger.Error("could not count an ability use", "ability", ability, "error", err)
	}
}

// unknownTool answers a call of a tool the ability does not have. A
// guessed name is usually close to a real one, so the answer names the
// closest with its arguments, and then all of them: the next attempt can
// be right at once.
func (s *Service) unknownTool(ability, tool string) string {
	entries, _ := s.index.Of(ability)
	var names []string
	byName := map[string]Hit{}
	for _, entry := range entries {
		if entry.Kind == KindTool {
			names = append(names, entry.Name)
			byName[entry.Name] = entry
		}
	}
	if len(names) == 0 {
		if manifest, ok := s.manifest(ability); ok && manifest.Box != "" && (s.building(manifest.Box) || !s.Ready(manifest.Box)) {
			return fmt.Sprintf("%s's tools are not listed yet: the %s box's instance is not ready (it is being built, or its build failed and is being retried in the background). "+
				"Try again in a few minutes, or use another route for now", ability, manifest.Box)
		}
		return fmt.Sprintf("%s has no tool named %q, and its tools are not listed yet (its box may still be starting)", ability, tool)
	}
	sort.Strings(names)
	answer := fmt.Sprintf("%s has no tool named %q.", ability, tool)
	if closest := closestName(tool, names); closest != "" {
		hit := byName[closest]
		answer += fmt.Sprintf(" Did you mean %s?\n%s: %s\n  args: %s\n", hit.FullName(), hit.FullName(), hit.Description, CompactSchema(hit.Schema))
	}
	return answer + " Its tools are: " + strings.Join(names, ", ")
}

// closestName returns the candidate most like name, or "" when none is
// close. Names are compared without case and punctuation, so report-issue,
// reportIssue and report_issue are the same.
func closestName(name string, candidates []string) string {
	plain := func(text string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, text)
	}
	wanted := plain(name)
	if wanted == "" {
		return ""
	}
	best, bestDistance := "", 0
	for _, candidate := range candidates {
		have := plain(candidate)
		distance := editDistance(wanted, have)
		// One name inside the other ("layers" for "list_layers") is close
		// whatever the difference in length, unless the shorter one is
		// too short to mean anything.
		if min(len(wanted), len(have)) >= 4 && (strings.Contains(have, wanted) || strings.Contains(wanted, have)) {
			distance = min(distance, 1)
		}
		if best == "" || distance < bestDistance {
			best, bestDistance = candidate, distance
		}
	}
	// Close means at most a third of the name differs.
	if bestDistance > max(1, len(wanted)/3) {
		return ""
	}
	return best
}

// editDistance is the number of single-character edits between two texts.
func editDistance(a, b string) int {
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(a); i++ {
		current := make([]int, len(b)+1)
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous = current
	}
	return previous[len(b)]
}
