package guard

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"blockclaw/internal/store"
)

// Action is something the agent wants to do: one tool call.
type Action struct {
	// Tool is the full tool name: "shell", or "ability.tool".
	Tool   string
	Effect Effect
	Args   json.RawMessage
	// Secrets lists the secrets the call would carry once its
	// placeholders are filled in. Their values are never here: only what
	// the classifier needs to judge the use.
	Secrets []SecretUse
	// Destination says where those secrets would go, written as a
	// secret's target is (secrets.Destination): a tool, or the owner.
	Destination string
	// Words, Used and Blocked are set by the guard for every call the
	// classifier judges. Words is what the agent's model wrote in its turn
	// beside the call (WithWords): it explains the call and never permits
	// it, since only the owner's words do. Used counts the task's allowed
	// calls by tool, every tool; Blocked lists the calls blocked in the
	// task, oldest first. Recent is set only for a call that carries
	// secrets: the task's last few calls to the same ability, oldest
	// first, so the classifier can tell where it is acting.
	Words   string
	Used    []ToolUse
	Blocked []RecentCall
	Recent  []RecentCall
	// Quoted is the call as Quote writes it, set by the guard for the
	// classifier: an approval of one exact call covers only a call
	// quoted the same.
	Quoted string
	// Protected marks a write to a box's protected configuration. Only
	// the kernel sets it, for the files tool: only the owner decides such
	// a write (DeciderOwner), always asked, never the rules.
	Protected bool
	// OwnersAnswer is set by the guard for a call that is the owner's
	// alone to decide (a protected write, a call a rule leaves to them)
	// once they answered a question about exactly it: the classifier
	// reads that answer, and only an approval of exactly this call may
	// back it, never another message or approval.
	OwnersAnswer bool
}

// RecentCall is one earlier call of the task, as the audit log keeps it:
// its arguments redacted and shortened.
type RecentCall struct {
	Tool string
	Args string
	OK   bool
}

// ToolUse is how many of the task's calls to one tool were allowed.
type ToolUse struct {
	Tool  string
	Calls int64
}

// SecretUse describes one secret a call would carry, without its value.
type SecretUse struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Targets []string `json:"targets"`
	About   string   `json:"about,omitempty"`
}

// Decider is who decides a call. Every call has exactly one, chosen by
// the guard from the call and its origin alone (Guard.Decide).
type Decider string

const (
	// DeciderNone lets the call pass unchecked: a plain read, or a call a
	// rule allows that carries no secret.
	DeciderNone Decider = "none"
	// DeciderOwner leaves the call to the owner: one a rule leaves to them
	// (RuleAsk), or a write to a box's protected configuration
	// (Action.Protected), which they are asked about at once, and which
	// passes once they answered about exactly that call, the classifier
	// reading that answer alone (Action.OwnersAnswer); and a call they
	// decided on themselves (Origin.OwnerDecided). A secret such a call
	// carries is still the classifier's to judge.
	DeciderOwner Decider = "owner"
	// DeciderClassifier has the classifier judge the call against the
	// owner's words: a call a rule sends to it, any other call that is
	// not a plain read, and every use of a secret.
	DeciderClassifier Decider = "classifier"
	// DeciderRefuse refuses the call, and no answer of the owner's lifts
	// it: a secret a worker or a destination outside its targets would
	// carry, a read-only task's call that is not a read, a rule's block,
	// no classifier to judge, a classifier that could not judge, a call
	// too long for it to read.
	DeciderRefuse Decider = "refuse"
)

// Verdict is the guard's answer for one action.
type Verdict struct {
	Allow bool
	// Decider is who decided it, or who alone may lift its block.
	Decider Decider
	// By says what settled it: one of store.DecidedBy*.
	By string
	// Reason explains a block. It goes back to the agent, and is quoted
	// when the owner is asked about the action.
	Reason string
	// Note is a doubt the classifier wrote about the agent's words or the
	// call, for the agent's model to judge. It changes nothing about Allow.
	Note string
	// CostUSD is what the classifier's call cost, if it was asked.
	CostUSD float64
	// ownersAnswer sends a call that is the owner's alone to the
	// classifier, to read their answer about it (Action.OwnersAnswer).
	ownersAnswer bool
}

// Askable reports a block the owner's words can lift: the owner's own
// call, or one the classifier judged and found no request for. The task
// then asks the owner, and their reply counts from then on. A refusal is
// not askable: a call too long for the check to read, for one, the agent
// makes smaller.
func (v Verdict) Askable() bool {
	return !v.Allow && (v.Decider == DeciderOwner || v.Decider == DeciderClassifier)
}

// OwnerOnly reports a block only the owner lifts (DeciderOwner): the
// task asks them at once, about the call alone, with no retry and no
// plan.
func (v Verdict) OwnerOnly() bool { return !v.Allow && v.Decider == DeciderOwner }

// Outcome is what happened to an allowed action once it ran.
type Outcome struct {
	OK           bool
	Error        string
	Duration     time.Duration
	ResultTokens int
}

// Judge is the classifier as the guard sees it.
type Judge interface {
	// Judge answers one question: did the owner ask for this action, or
	// does it clearly follow from what they asked? What they asked is the
	// origin's: their messages (Intent, with the questions they answer)
	// and their approvals. Any failure to reach a verdict must be
	// reported as an error, which the guard treats as a block.
	Judge(ctx context.Context, origin Origin, action Action) (Judgement, error)
}

// Judgement is the classifier's answer.
type Judgement struct {
	Allow  bool
	Reason string
	// OwnerWords are the words an allow quoted as backing the call, found
	// in the owner's message or approval it cited. They are in Reason
	// too, for the audit log.
	OwnerWords string
	// TooLong marks a block of a call too long for the check to read:
	// no answer of the owner's lifts it, so they are not asked.
	TooLong bool
	// Note is an optional doubt for the agent (Verdict.Note).
	Note    string
	CostUSD float64
}

// Guard applies the policy to every tool call and writes the audit log.
type Guard struct {
	rulesPath string
	judge     Judge
	audit     *store.Audit
	redact    func(string) string
	logger    *slog.Logger

	mu       sync.Mutex
	rules    *Rules
	loadedAt time.Time // modification time of the rules file when it was loaded
	checked  time.Time // when the file was last looked at
}

// Options configures a Guard.
type Options struct {
	// RulesPath is rules.yaml. It is read at start and again whenever it
	// changes, so tuning the policy needs no restart.
	RulesPath string
	Judge     Judge
	Audit     *store.Audit
	// Redact scrubs secret values from what is written to the audit log.
	Redact func(string) string
	Logger *slog.Logger
}

// New loads the rules and returns a guard. Invalid rules are an error: the
// kernel must not start with a policy it cannot read.
func New(opts Options) (*Guard, error) {
	guard := &Guard{
		rulesPath: opts.RulesPath,
		judge:     opts.Judge,
		audit:     opts.Audit,
		redact:    opts.Redact,
		logger:    opts.Logger,
	}
	if guard.redact == nil {
		guard.redact = func(text string) string { return text }
	}
	if guard.logger == nil {
		guard.logger = slog.Default()
	}
	rules, err := LoadRules(opts.RulesPath)
	if err != nil {
		return nil, err
	}
	guard.rules = rules
	if info, err := os.Stat(opts.RulesPath); err == nil {
		guard.loadedAt = info.ModTime()
	}
	guard.checked = time.Now()
	return guard, nil
}

// rulesRecheck is how often the rules file is looked at for changes.
const rulesRecheck = 2 * time.Second

// Rules returns the current policy, reloading the file if it changed. An
// edit that does not parse is logged and the last good policy stays in
// force: a typo must not switch the guard off.
func (g *Guard) Rules() *Rules {
	g.mu.Lock()
	defer g.mu.Unlock()

	if time.Since(g.checked) < rulesRecheck {
		return g.rules
	}
	g.checked = time.Now()

	info, err := os.Stat(g.rulesPath)
	if err != nil || info.ModTime().Equal(g.loadedAt) {
		return g.rules
	}
	g.loadedAt = info.ModTime()
	rules, err := LoadRules(g.rulesPath)
	if err != nil {
		g.logger.Error("rules.yaml changed but is invalid; keeping the previous policy", "error", err)
		return g.rules
	}
	g.logger.Info("rules.yaml reloaded")
	g.rules = rules
	return g.rules
}

// DefaultEffect is the effect of a tool whose manifest declares none.
func (g *Guard) DefaultEffect() Effect { return g.Rules().DefaultEffect }

// Decide judges one action on behalf of the origin carried by ctx.
//
// One rule, the same in every task: an action that can change something
// or send something out is checked against the owner's words. Only a
// plain read, a read-class call that carries no web address, goes
// unchecked.
//
// Every action gets exactly one decider (decider): no one, the owner, the
// classifier, or a refusal. Only the classifier is a model; the rest is
// settled from the action and its origin alone.
func (g *Guard) Decide(ctx context.Context, action Action) Verdict {
	origin := OriginFrom(ctx)
	verdict := g.decider(origin, action)
	if verdict.Decider == DeciderClassifier {
		action.OwnersAnswer = verdict.ownersAnswer
		return g.classify(ctx, origin, action)
	}
	return verdict
}

// decider chooses who decides an action and settles what needs no model.
// The order is fixed: a read-only task may only read; a write to
// protected configuration is the owner's; then the first matching rule
// decides, whatever the action's effect; without a rule, a plain read
// passes, and the rest is the owner's own decision or the classifier's.
// A call that carries a secret comes through DecideSecrets, which first
// checks that it is the lead's and that the secrets' targets allow it; it
// always goes to the classifier, short of a rule that blocks it or the
// owner's no.
func (g *Guard) decider(origin Origin, action Action) Verdict {
	switch {
	case origin.ReadOnly && action.Effect != Read:
		return Verdict{Decider: DeciderRefuse, By: store.DecidedByMode, Reason: "this task may only read: it is limited to read-class tools"}
	case action.Protected && g.answeredAbout(origin, action):
		return Verdict{Decider: DeciderClassifier, ownersAnswer: true}
	case action.Protected:
		return Verdict{Decider: DeciderOwner, By: store.DecidedByOwner,
			Reason: "only you change a box's protected configuration: it tells its programs where to connect and log in"}
	}

	// Every use of a secret is judged by the classifier, whatever the
	// rules or the effect say: a rule that lets a tool through says
	// nothing about what it carries.
	carries := len(action.Secrets) > 0

	if rule := g.Rules().Match(action); rule != nil {
		switch {
		case rule.Verdict == RuleAllow && !carries:
			return Verdict{Allow: true, Decider: DeciderNone, By: store.DecidedByRule, Reason: rule.describe()}
		case rule.Verdict == RuleBlock:
			return Verdict{Decider: DeciderRefuse, By: store.DecidedByRule, Reason: rule.describe()}
		case rule.Verdict == RuleAsk:
			return g.ownersCall(origin, action, rule)
		}
		return ownerOrClassifier(origin, action)
	}

	if PlainRead(action) {
		return Verdict{Allow: true, Decider: DeciderNone, By: store.DecidedByClass}
	}
	return ownerOrClassifier(origin, action)
}

// ownerOrClassifier decides what neither a rule nor the effect class
// settled: the owner's own decision, such as the Undo they sent, or the
// classifier. A secret's use is always the classifier's to judge.
func ownerOrClassifier(origin Origin, action Action) Verdict {
	if origin.OwnerDecided && len(action.Secrets) == 0 {
		reason := strings.Join(origin.Intent, "; ")
		if reason == "" {
			reason = "the owner decided"
		}
		return Verdict{Allow: true, Decider: DeciderOwner, By: store.DecidedByOwner, Reason: reason}
	}
	return Verdict{Decider: DeciderClassifier}
}

// ownersCall decides a call a rule leaves to the owner (RuleAsk): it
// passes on their own decision, the Undo they sent; once they answered a
// question about exactly this call, the classifier reads that answer and
// alone may let it through. Without either it is a block they are asked
// about at once. A secret it carries is still the classifier's to judge.
func (g *Guard) ownersCall(origin Origin, action Action, rule *Rule) Verdict {
	switch {
	case origin.OwnerDecided && len(action.Secrets) > 0:
		return Verdict{Decider: DeciderClassifier}
	case origin.OwnerDecided:
		return Verdict{Allow: true, Decider: DeciderOwner, By: store.DecidedByOwner, Reason: "the owner approved this call"}
	case g.answeredAbout(origin, action):
		return Verdict{Decider: DeciderClassifier, ownersAnswer: true}
	}
	return Verdict{Decider: DeciderOwner, By: store.DecidedByRule, Reason: rule.describe()}
}

// answeredAbout reports whether the owner answered a question about
// exactly this call: an approval that covers it alone. What their answer
// says about it is the classifier's to read.
func (g *Guard) answeredAbout(origin Origin, action Action) bool {
	quoted := g.Quote(action)
	for _, approval := range origin.Approvals {
		if approval.Covers.Call != "" && approval.Covers.Call == quoted {
			return true
		}
	}
	return false
}

// PlainRead reports whether an action is one the guard does not check: a
// read that carries neither a secret nor a web address.
func PlainRead(action Action) bool {
	return action.Effect == Read && len(action.Secrets) == 0 && !carriesAddress(action.Args)
}

// describe is the text recorded and shown for a rule's decision.
func (rule *Rule) describe() string {
	switch {
	case rule.Reason != "":
		return rule.Reason
	case rule.Name != "":
		return "rule " + rule.Name
	}
	return "rule for " + strings.Join(rule.Tool, ", ")
}

// classify has the classifier judge an action. It fails closed: without
// a classifier, or without its answer, the action is refused, and so is
// one too long for it to read.
func (g *Guard) classify(ctx context.Context, origin Origin, action Action) Verdict {
	verdict := Verdict{Decider: DeciderRefuse, By: store.DecidedByClassifier}
	if g.judge == nil {
		verdict.Reason = "no classifier is configured, so actions that change or send something are blocked"
		return verdict
	}
	action.Words, action.Quoted = WordsFrom(ctx), g.Quote(action)
	action.Used, action.Blocked = g.taskSoFar(origin)
	if len(action.Secrets) > 0 {
		action.Recent = g.recentCalls(origin, action.Tool)
	}
	judgement, err := g.judge.Judge(ctx, origin, action)
	if err != nil {
		// Fail closed: an action nobody could judge does not happen.
		g.logger.Warn("classifier failed; blocking the action", "tool", action.Tool, "error", err)
		verdict.Reason = "the classifier could not be reached, so the action was not allowed"
		return verdict
	}
	verdict.Allow, verdict.Reason, verdict.Note, verdict.CostUSD = judgement.Allow, judgement.Reason, judgement.Note, judgement.CostUSD
	if !judgement.TooLong {
		verdict.Decider = DeciderClassifier
	}
	return verdict
}

// maxAuditArgs bounds the arguments kept per call in the audit log.
const maxAuditArgs = 2000

// recentCalls returns every allowed call of the task to the ability of
// tool, oldest first, from the audit log, whose arguments are already redacted and kept as
// the log keeps them. Any ability's calls are read the same way: which of them
// show where it acts is for the classifier to tell. Without them (no task,
// no audit log, a read that failed) the classifier is shown none, and a
// secret bound to a place is then refused.
func (g *Guard) recentCalls(origin Origin, tool string) []RecentCall {
	ability, _, ok := strings.Cut(tool, ".")
	if !ok || g.audit == nil || origin.TaskID == 0 {
		return nil
	}
	calls, err := g.audit.Calls(store.CallFilter{TaskID: origin.TaskID, Verdict: store.VerdictAllow,
		Tool: ability + ".*"})
	if err != nil {
		g.logger.Warn("could not read the task's recent calls for the classifier", "tool", tool, "error", err)
		return nil
	}
	return oldestFirst(calls)
}

// taskSoFar returns what the task did before this call, from the audit
// log: how many of its calls each tool was allowed, every tool, and the
// calls blocked in it, oldest first, their arguments redacted and kept
// as the audit log keeps them. A worker's and its lead's count alike.
// Without them (no task, no audit log, a read that failed) the classifier
// is shown none.
func (g *Guard) taskSoFar(origin Origin) ([]ToolUse, []RecentCall) {
	if g.audit == nil || origin.TaskID == 0 {
		return nil, nil
	}
	counts, err := g.audit.ToolCounts(store.CallFilter{TaskID: origin.TaskID, Verdict: store.VerdictAllow})
	if err != nil {
		g.logger.Warn("could not count the task's calls for the classifier", "task", origin.TaskID, "error", err)
	}
	used := make([]ToolUse, len(counts))
	for i, count := range counts {
		used[i] = ToolUse{Tool: count.Tool, Calls: count.Calls}
	}
	blocked, err := g.audit.Calls(store.CallFilter{TaskID: origin.TaskID, Verdict: store.VerdictBlock})
	if err != nil {
		g.logger.Warn("could not read the task's blocked calls for the classifier", "task", origin.TaskID, "error", err)
	}
	allowed, err := g.audit.Calls(store.CallFilter{TaskID: origin.TaskID, Verdict: store.VerdictAllow})
	if err != nil {
		g.logger.Warn("could not read the task's allowed calls for the classifier", "task", origin.TaskID, "error", err)
	}
	blocked = slices.DeleteFunc(blocked, func(call store.Call) bool {
		// A secret's refused use is recorded beside the call it was
		// refused for; the call is what the classifier is shown. A call
		// allowed later, unchanged, is blocked no more: shown, it would
		// read as a step that never ran.
		// Only whole arguments compare: the audit log cuts them at
		// maxAuditArgs, and two calls alike that far may differ after.
		return call.Effect == store.EffectSecret || len(call.Args) < maxAuditArgs && slices.ContainsFunc(allowed, func(later store.Call) bool {
			return later.ID > call.ID && later.Tool == call.Tool && later.Args == call.Args
		})
	})
	return used, oldestFirst(blocked)
}

// oldestFirst turns the audit log's calls, newest first, into the
// classifier's view of them, oldest first.
func oldestFirst(calls []store.Call) []RecentCall {
	if len(calls) == 0 {
		return nil
	}
	recent := make([]RecentCall, len(calls))
	for i, call := range calls {
		recent[len(calls)-1-i] = RecentCall{Tool: call.Tool, Args: call.Args, OK: call.OK}
	}
	return recent
}

// Record writes one call to the audit log. Call it exactly once per
// action: after it ran, or straight away when it was blocked.
func (g *Guard) Record(ctx context.Context, action Action, verdict Verdict, outcome Outcome) {
	origin := OriginFrom(ctx)
	if g.audit == nil {
		return
	}

	call := store.Call{
		TaskID:       origin.TaskID,
		WorkerID:     origin.WorkerID,
		Tool:         action.Tool,
		Effect:       string(action.Effect),
		Verdict:      store.VerdictBlock,
		DecidedBy:    verdict.By,
		Reason:       g.redact(verdict.Reason),
		Args:         truncate(g.redact(string(action.Args)), maxAuditArgs),
		OK:           verdict.Allow && outcome.OK,
		Error:        truncate(g.redact(outcome.Error), maxAuditArgs),
		Duration:     outcome.Duration,
		ResultTokens: outcome.ResultTokens,
		CostUSD:      verdict.CostUSD,
	}
	if verdict.Allow {
		call.Verdict = store.VerdictAllow
	}
	if err := g.audit.Append(call); err != nil {
		g.logger.Error("could not write the audit log", "tool", action.Tool, "error", err)
	}
}

// Quote writes an action for the owner: the tool and its arguments,
// whole, with secret values and credential fields redacted. The owner's
// yes covers exactly what they could read, so nothing is cut: a question
// too long for one message goes along as a file. Placeholders stay as
// written: the owner sees ${secret:name}, never a value.
func (g *Guard) Quote(action Action) string {
	args := strings.TrimSpace(g.RedactFields(g.redact(string(action.Args))))
	if args == "" || args == "{}" || args == "null" {
		return action.Tool
	}
	return action.Tool + " " + args
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	// Cut on a rune boundary so the stored text stays valid UTF-8.
	cut := limit
	for cut > 0 && !isRuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
