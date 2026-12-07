package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"blockclaw/internal/assist"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// A task's account of itself. The owner sees, under every result, what
// actually ran (from the audit log, never from the model), what the task
// changed with a button to undo it, and nothing the task merely claims:
// before delivery the fast model compares the result with what ran.

// change is one undoable change a task made through an ability.
type change struct {
	Tool    string          `json:"tool"`
	Text    string          `json:"text"`
	Reverse []contract.Call `json:"reverse"`
	// Checked marks a change the result check has seen.
	Checked bool `json:"checked,omitempty"`
}

func changesKey(taskID int64) string { return fmt.Sprintf("task:%d:changes", taskID) }

// recordChange keeps a change the task made. It is stored at once, so an
// Undo survives a restart.
func (s *taskState) recordChange(c change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changes := s.loadChanges()
	changes = append(changes, c)
	s.saveChanges(changes)
}

// loadChanges reads the task's changes; the caller holds s.mu.
func (s *taskState) loadChanges() []change {
	stored, err := s.engine.Core.Get(changesKey(s.task.ID))
	var changes []change
	if err == nil && stored != "" {
		json.Unmarshal([]byte(stored), &changes)
	}
	return changes
}

// saveChanges stores the task's changes; the caller holds s.mu.
func (s *taskState) saveChanges(changes []change) {
	encoded, _ := json.Marshal(changes)
	if err := s.engine.Core.Set(changesKey(s.task.ID), string(encoded)); err != nil {
		s.engine.Logger.Error("could not record a task's change", "task", s.task.ID, "error", err)
	}
}

// changes returns what the task changed.
func (s *taskState) changes() []change {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadChanges()
}

// coreTools are the loop's own tools that are plumbing, not work: they do
// not appear in a result's account of what ran.
var coreTools = map[string]bool{toolLoadSkill: true, toolReport: true, toolSpawn: true}

// ranCalls lists the calls of a task that ran and worked, oldest first:
// those its module made for it before it started (a job's check), then
// its own from the audit log, of its last tasks.result_calls (the
// kernel's settings). An error means the log could not be read: what ran
// is then unknown, never "nothing".
func (s *taskState) ranCalls() ([]store.Call, error) {
	if s.engine.Audit == nil {
		return nil, nil
	}
	calls, err := s.engine.Audit.Calls(store.CallFilter{TaskID: s.task.ID, Verdict: store.VerdictAllow,
		Limit: s.engine.settings().Tasks.ResultCalls})
	if err != nil {
		return nil, err
	}
	var ran []store.Call
	if stored, err := s.engine.Core.Get(ranBeforeKey(s.task.ID)); err == nil && stored != "" {
		var before []contract.Call
		json.Unmarshal([]byte(stored), &before)
		for _, call := range before {
			ran = append(ran, store.Call{TaskID: s.task.ID, Tool: call.Tool, Args: string(call.Args), OK: true})
		}
	}
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].OK && !coreTools[calls[i].Tool] && !strings.HasSuffix(calls[i].Tool, "."+contract.CatalogAction) {
			ran = append(ran, calls[i])
		}
	}
	return ran, nil
}

// account writes the kernel's own lines under a result: the task it
// continues, what ran, what the guard did not allow, what the task
// changed, and why the result was not checked when it was not
// (unchecked, "" when it was). What the result check flags is never
// here: it is for the agent, not the owner.
func (s *taskState) account(taskID int64, unchecked string) string {
	var counts []string
	seen := map[string]int{}
	var order []string
	ran, err := s.ranCalls()
	if err != nil {
		s.engine.Logger.Error("could not read a task's calls from the audit log", "task", taskID, "error", err)
	}
	for _, call := range ran {
		if seen[call.Tool] == 0 {
			order = append(order, call.Tool)
		}
		seen[call.Tool]++
	}
	for _, tool := range order {
		if seen[tool] > 1 {
			counts = append(counts, fmt.Sprintf("%s ×%d", tool, seen[tool]))
		} else {
			counts = append(counts, tool)
		}
	}
	text := "\n\n_No tools ran._"
	switch {
	case err != nil:
		text = "\n\n_What ran could not be read from the audit log._"
	case len(counts) > 0:
		text = "\n\n_Ran: " + strings.Join(counts, ", ") + "_"
	}
	if s.task.Continues != 0 {
		text = "\n\n_Continues " + s.engine.TaskNameOf(s.task.Continues) + "._" + strings.TrimPrefix(text, "\n")
	}
	text += s.blockedLine(taskID)
	var changed []string
	for _, c := range s.changes() {
		changed = append(changed, c.Text)
	}
	if len(changed) > 0 {
		text += "\n_Changed: " + strings.Join(changed, " · ") + "_"
	}
	if unchecked != "" {
		text += "\n_Not checked: " + unchecked + "._"
	}
	return text
}

// reverse is what undoes everything the task changed, newest first: the
// result offers Undo with it.
func (s *taskState) reverse() []contract.Call {
	var reverse []contract.Call
	for _, c := range s.changes() {
		reverse = append(append([]contract.Call(nil), c.Reverse...), reverse...)
	}
	return reverse
}

// review has the fast model compare a result with what ran. It returns
// the notes for the agent, nil to let the result through: one when the
// result claims something that did not happen, one naming the changes the
// check flags. The agent is sent back once per run of a task; every change
// is checked once, however often the result was. The check only points
// out: it undoes nothing. What it flags when the agent can no longer be
// told is only logged: the change stays under the result's Undo as any
// change. A result it could not check says so (outcome.Unchecked). The
// error is the task's own context ending: a stopped task delivers nothing.
func (a *agent) review(ctx context.Context, outcome *ending) ([]provider.Block, error) {
	e, state := a.state.engine, a.state
	if e.Checker == nil || !e.Config().Assist.Check || a.worker != nil ||
		outcome == nil || outcome.Silent || outcome.Status != store.TaskDone {
		return nil, nil
	}

	state.mu.Lock()
	changes := state.loadChanges()
	state.mu.Unlock()
	var unchecked []string
	var at []int
	for i, c := range changes {
		if !c.Checked {
			unchecked = append(unchecked, c.Text)
			at = append(at, i)
		}
	}
	mayReturn := !a.reviewed
	if !mayReturn && len(unchecked) == 0 {
		return nil, nil
	}
	a.reviewed = true

	calls, err := state.ranCalls()
	if err != nil {
		// Shown an empty list, the check would take every claim for one
		// with nothing behind it: the result goes out unchecked, and says so.
		e.Logger.Error("the result is delivered unchecked: the task's calls could not be read from the audit log", "task", state.task.ID, "error", err)
		outcome.Unchecked = "what ran could not be read"
		return nil, nil
	}
	var ran []string
	for _, call := range calls {
		ran = append(ran, call.Tool+": "+textutil.Clip(call.Args, 200))
	}
	verdict, err := e.Checker.CheckResult(guard.WithOrigin(ctx, a.origin), assist.ResultInput{
		Request: strings.Join(a.origin.Intent, "\n"), Result: outcome.Text, Ran: ran, Changes: unchecked,
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		e.Logger.Warn("the result could not be checked; it is delivered unchecked", "task", state.task.ID, "error", err)
		outcome.Unchecked = "the result check failed (" + textutil.FirstLine(err.Error(), 160) + ")"
		return nil, nil
	}

	var notes []provider.Block
	if !verdict.OK && mayReturn {
		problem := strings.TrimSpace(verdict.Problem)
		if problem == "" {
			problem = "The result describes something that no tool call did."
		}
		notes = append(notes, checkNote(problem))
	}
	// The flagged changes go to the agent, which decides, while it may be
	// sent back; the owner is never shown them.
	named := map[int]bool{}
	var flagged []flaggedChange
	for _, flag := range verdict.Flag {
		if flag.Change < 0 || flag.Change >= len(at) || named[at[flag.Change]] {
			continue
		}
		named[at[flag.Change]] = true
		c := changes[at[flag.Change]]
		e.Logger.Info("the result check flags a change", "task", state.task.ID, "change", c.Text, "why", flag.Why)
		flagged = append(flagged, flaggedChange{change: c, why: flag.Why})
	}
	if len(flagged) > 0 && mayReturn {
		notes = append(notes, flagNote(flagged))
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	current := state.loadChanges()
	for _, i := range at {
		if i < len(current) {
			current[i].Checked = true
		}
	}
	state.saveChanges(current)
	return notes, nil
}

// flaggedChange is a change the result check flags, and why.
type flaggedChange struct {
	change change
	why    string
}

// flagNote tells the agent which of its changes the result check flags:
// one line each, the change as the owner sees it, the check's reason and
// the calls that undo it, then that the owner has not seen the result.
// Facts only; system.md says what the agent does with them.
func flagNote(flagged []flaggedChange) provider.Block {
	lines := make([]string, len(flagged))
	for i, f := range flagged {
		line := "The result check flags: " + f.change.Text
		if why := strings.TrimRight(strings.TrimSpace(f.why), "."); why != "" {
			line += ", because " + why
		}
		var undo []string
		for _, reverse := range f.change.Reverse {
			undo = append(undo, reverse.Tool+" "+string(reverse.Args))
		}
		lines[i] = line + ". Undo: " + strings.Join(undo, "; ") + "."
	}
	return provider.Text(strings.Join(append(lines, "The owner has not seen your result."), "\n"))
}

// checkNote is what the agent is told when the check finds its result
// claims something that did not happen, or leaves the owner guessing what
// changed. The check is a smaller model that sees only the result and the
// calls: what it found is a doubt, and the agent, which knows what it was
// given and did, decides (system.md says how). Its next answer is
// delivered as it is (review sends a result back once), and the owner
// never saw the first one.
func checkNote(problem string) provider.Block {
	return provider.Text("# Check by the kernel\n" +
		"A quick check of your result, which sees only the result and your tool calls, found: " + problem + "\n" +
		"The owner has not seen your result.")
}
