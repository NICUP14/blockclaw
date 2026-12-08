package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	ctxbuild "blockclaw/internal/ctx"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// taskState is what a lead task and its workers share.
type taskState struct {
	engine *Engine
	active *run
	chat   store.Chat
	prefix ctxbuild.Prefix

	mu   sync.Mutex
	task store.Task
	// started is when this run of the task began; its time limit counts
	// from here.
	started time.Time
	// spent counts the fresh tokens used since this run of the task began,
	// by the lead and all its workers. The per-task limit applies to it.
	spent atomic.Int64
	// lastWorkerAtStart is the newest worker that existed when this run
	// began; findings up to it may be reused after a restart, each once.
	lastWorkerAtStart int64
	reused            map[int64]bool
}

// agent is one model context at work: a lead task, or one of its workers.
type agent struct {
	state    *taskState
	worker   *store.Worker // nil for the lead
	role     string
	origin   guard.Origin
	messages []provider.Message
	// own is a worker's fixed prefix, taken when it starts; the lead's is
	// the task's (taskState.prefix).
	own *ctxbuild.Prefix
	// catalogs holds the boxes whose catalog this context read, each
	// with what the catalog said then (CatalogVersion), so a change to one
	// is told once (catalogNotes).
	catalogs map[string]string
	// tokens counts what this context alone has used.
	tokens int64
	// used is the size of the last request and its answer, in tokens, as
	// the model counted them: what the next request starts from (fit).
	used int
	// retried is set once a block of the lead's was offered its one
	// retry; until the owner is asked, a block after it waits for the
	// plan, or goes to the owner when made again (settleBlocked).
	retried bool
	// offered holds the blocks, quoted, that were offered the retry in
	// the step just run: a call of the same tool that the guard allows in
	// the next step is the retry, fixed, and the block it replaces waits
	// no more (passed).
	offered map[string]bool

	// The rest is used by the lead only.

	// outbox holds files queued with files.send for the next message.
	outbox []string
	// ending is set when a tool ended the task.
	ending *ending
	// waited is the time spent waiting for the owner, which does not
	// count towards the task's time limit.
	waited time.Duration
	// reviewed is set once the result has been checked in this run; it may
	// then be sent back no more.
	reviewed bool
	// taken lists the inbox messages taken into the turn being built; they
	// leave the store's inbox once the turn is stored.
	taken []int64
	// cutOffs counts the model's answers in a row that reached the output
	// limit.
	cutOffs int
	// asked holds the blocked actions the owner was asked about in this
	// run, quoted, so the same one is never asked twice.
	asked map[string]bool
	// stepAnswers holds, by tool, what the model was told after the owner
	// answered anything but yes in this step, so another block of the
	// same tool is not asked about again.
	stepAnswers map[string]contract.Result
	// waiting holds the blocked calls that wait for the agent's plan, and
	// waitingReason the agent's words beside them (settleBlocked).
	waiting       []contract.Blocked
	waitingReason string
	// plan is the plan the owner answered about last in this run, as
	// they read it; planAnswer is their answer about a plan in this step.
	plan       string
	planAnswer *planAnswer
}

// ending is how a task finished. It is stored with the step that ended the
// task, so a restart delivers the same result.
type ending struct {
	Status  store.TaskStatus `json:"status"`
	Kind    chat.Kind        `json:"kind"`
	Text    string           `json:"text"`
	Files   []string         `json:"files,omitempty"`
	Replies []string         `json:"replies,omitempty"`
	// Important marks the result of a module's task as worth a
	// notification, at the level the module chose (contract.LevelNormal).
	Important bool `json:"important,omitempty"`
	// Urgent makes the owner's phone buzz whatever the notify settings say.
	Urgent bool `json:"urgent,omitempty"`
	// Done says the task's purpose is fulfilled, such as a watch that
	// found what it was waiting for. The module that started it hears so.
	Done bool `json:"done,omitempty"`
	// Silent means nothing is posted: a module's task that found nothing.
	Silent bool `json:"silent,omitempty"`
	// AtLimit says the task stopped at one of its limits and told the owner
	// a reply continues it, however long after (see StoppedAtLimit).
	AtLimit bool `json:"at_limit,omitempty"`
	// Chat names the chat the result is posted in; empty means the
	// task's own. Stored under its old name, thread.
	Chat string `json:"thread,omitempty"`
	// Fill names the secrets the result may have filled in as it leaves,
	// once checkMessage allowed them.
	Fill []string `json:"fill,omitempty"`
	// Unchecked says why the result check could not check the result,
	// for the owner, under it; empty when it was checked or not asked.
	Unchecked string `json:"unchecked,omitempty"`
	// Outbox holds the files queued with files.send when the task ended.
	Outbox []string `json:"outbox,omitempty"`
	// At is how many messages the context held once the ending step was
	// stored. A follow-up adds one, and the stored ending no longer counts.
	At int `json:"at"`
}

// errLimit is returned when a context hits one of its limits.
type errLimit struct{ what string }

func (e *errLimit) Error() string { return e.what }

// runTask works on one task until it finishes, fails, is stopped, or the
// kernel shuts down.
func (e *Engine) runTask(ctx context.Context, taskID int64, active *run) {
	// A crash fails this task alone; the kernel and every other task go on.
	defer func() {
		if crash := recover(); crash != nil {
			e.crashed(ctx, taskID, crash)
		}
	}()
	state, lead, err := e.load(ctx, taskID, active)
	if state == nil {
		e.Logger.Error("could not load a queued task", "task", taskID, "error", err)
		return
	}
	if err != nil {
		state.finish(ctx, lead, &ending{Status: store.TaskFailed, Kind: chat.KindFailed, Text: "I could not start: " + err.Error()})
		return
	}
	task, chat := state.task, state.chat
	e.updateView(active, func(view *TaskView) { view.Chat, view.Goal = chat.Name, task.Goal })

	state.started = e.Now()
	outcome, err := lead.work(ctx, state.started)
	switch {
	case err == nil:
		state.finish(ctx, lead, outcome)
	case ctx.Err() != nil:
		state.interrupted(lead)
	default:
		state.finish(ctx, lead, lead.failure(err))
	}
}

// load reads a task and prepares its lead. A nil state means the task
// could not be read at all; an error with a state, that its context could
// not be prepared.
//
// A follow-up is never written while a task loads, so the task starts with
// all of it, or receives it in its inbox (see followUp).
func (e *Engine) load(ctx context.Context, taskID int64, active *run) (*taskState, *agent, error) {
	e.follow.Lock()
	defer e.follow.Unlock()
	task, err := e.Core.Task(taskID)
	if err != nil {
		return nil, nil, err
	}
	chat, err := e.Core.Chat(task.ChatID)
	if err != nil {
		return nil, nil, err
	}
	state := &taskState{engine: e, active: active, chat: chat, task: task}
	if earlier, err := e.Core.Workers(taskID); err == nil && len(earlier) > 0 {
		state.lastWorkerAtStart = earlier[len(earlier)-1].ID
	}
	lead := &agent{state: state, role: task.Role}
	e.loadInbox(active, taskID)
	return state, lead, lead.prepare(ctx)
}

// prepare loads or builds the lead's context.
func (a *agent) prepare(ctx context.Context) error {
	state, e := a.state, a.state.engine
	task := &state.task

	a.origin = guard.Origin{
		TaskID: task.ID, ChatID: task.ChatID, Chat: state.chat.Name,
		ReadOnly: task.ReadOnly, Module: task.Module, Label: task.Label,
	}
	if err := e.ownerWords(*task, &a.origin); err != nil {
		return err
	}

	var err error
	if state.prefix, err = e.Builder.Prefix(false); err != nil {
		return err
	}
	stored, err := e.Core.Messages(task.ID)
	if err != nil {
		return err
	}
	if len(stored) == 0 {
		return a.open()
	}
	for _, raw := range stored {
		var message provider.Message
		if err := json.Unmarshal(raw, &message); err != nil {
			return fmt.Errorf("a stored message of task %d is unreadable: %w", task.ID, err)
		}
		a.messages = append(a.messages, message)
	}
	return a.adoptPrefix()
}

// ownerWords fills in what counts as the owner's words in a task: its own
// intent lines, after those of the earlier task it continues, whose
// owner's words still stand behind the reply. They are the owner's
// messages, with the questions of Claw's they answer, and their
// approvals. Outside content that task read is not in them, and stays
// outside content.
func (e *Engine) ownerWords(task store.Task, origin *guard.Origin) error {
	tasks := []int64{task.ID}
	if task.Continues != 0 {
		tasks = []int64{task.Continues, task.ID}
	}
	for _, id := range tasks {
		lines, err := e.Core.IntentLines(id)
		if err != nil {
			return fmt.Errorf("the owner's words of task %d: %w", id, err)
		}
		for _, line := range lines {
			switch {
			case line.Kind == store.IntentApproval:
				var covers guard.Cover
				if err := json.Unmarshal([]byte(line.Covers), &covers); err != nil {
					return fmt.Errorf("an approval of the owner's in task %d is unreadable: %w", id, err)
				}
				origin.Approvals = append(origin.Approvals, guard.Approval{Asked: line.Answers, Reply: line.Text, Covers: covers})
			case line.Message():
				origin.AddMessage(line.Text, line.Answers)
			}
		}
	}
	return nil
}

// open writes the first message of a new context and stores it.
func (a *agent) open() error {
	state, e := a.state, a.state.engine
	task := &state.task

	goal := task.Goal
	if early, err := e.Core.Get(followUpKey(task.ID)); err == nil && early != "" {
		goal = strings.TrimSpace(goal + "\n\n" + early)
		e.Core.Set(followUpKey(task.ID), "")
		// Words that came before the task started say what to do with
		// files sent without any: nothing is left to ask.
		e.Core.Set(filesOnlyKey(task.ID), "")
	}
	opening := a.opening()
	opening.Goal = goal
	a.messages = []provider.Message{e.Builder.Open(opening)}

	task.Status, task.Started = store.TaskRunning, e.Now()
	if err := e.Core.SaveTask(*task); err != nil {
		return err
	}
	if err := e.Core.Set(prefixKey(task.ID), state.prefix.Hash()); err != nil {
		return err
	}
	return a.persist(a.messages...)
}

// opening describes the start of this task's context.
func (a *agent) opening() ctxbuild.Opening {
	e, task := a.state.engine, a.state.task
	opening := ctxbuild.Opening{
		Chat: a.state.chat, TaskID: task.ID, Goal: task.Goal, Module: task.Module, Label: task.Label, Role: task.Role,
		InDir: e.Layout.TaskIn(task.ID), OutDir: e.Layout.TaskOut(task.ID),
	}
	if task.Continues != 0 {
		opening.Continues = e.continuesLine(task)
	}
	if files, err := listFiles(opening.InDir); err == nil {
		opening.Files = files
	}
	if stored, err := e.Core.Get(recallKey(task.ID)); err == nil && stored != "" {
		var recall []contract.Recalled
		if json.Unmarshal([]byte(stored), &recall) == nil {
			opening.Recall = recall
		}
	}
	return opening
}

// continuesLine tells a task that continues an earlier one which task
// that is: the owner replies to one of its messages.
func (e *Engine) continuesLine(task store.Task) string {
	return fmt.Sprintf("The owner replies to a message of an earlier task, %s. "+
		"What they wrote in that task counts as their words here too.",
		e.TaskNameOf(task.Continues))
}

// prefixKey records which fixed prefix a task's context was started under.
func prefixKey(taskID int64) string { return fmt.Sprintf("task:%d:prefix", taskID) }

// adoptPrefix handles a context that was started under an older prefix,
// for example before something was installed. The model's reasoning is
// bound to the exact conversation that produced it, prefix included, so
// that reasoning is dropped once; the visible conversation stays.
func (a *agent) adoptPrefix() error {
	e, task := a.state.engine, a.state.task
	stored, err := e.Core.Get(prefixKey(task.ID))
	if err != nil {
		return err
	}
	current := a.state.prefix.Hash()
	if stored == current {
		return nil
	}
	a.messages = provider.WithoutThinking(a.messages)
	if err := a.replaceStored(); err != nil {
		return err
	}
	return e.Core.Set(prefixKey(task.ID), current)
}

// persist appends messages to the lead's stored context. Workers keep
// their steps in memory only.
func (a *agent) persist(messages ...provider.Message) error {
	if a.worker != nil {
		return nil
	}
	encoded := make([]json.RawMessage, len(messages))
	for i, message := range messages {
		raw, err := json.Marshal(message)
		if err != nil {
			return err
		}
		encoded[i] = raw
	}
	return a.state.engine.Core.AppendMessages(a.state.task.ID, encoded)
}

// replaceStored rewrites the lead's whole stored context.
func (a *agent) replaceStored() error {
	if a.worker != nil {
		return nil
	}
	encoded := make([]json.RawMessage, len(a.messages))
	for i, message := range a.messages {
		raw, err := json.Marshal(message)
		if err != nil {
			return err
		}
		encoded[i] = raw
	}
	return a.state.engine.Core.ReplaceMessages(a.state.task.ID, encoded)
}

// work runs the loop: ask the model, run the tools it wants, repeat until
// it answers without tools or a tool ends the task.
func (a *agent) work(ctx context.Context, started time.Time) (*ending, error) {
	// A restart can leave a result that was never delivered: one a tool
	// gave, stored with its step, or a final answer.
	if outcome := a.storedEnding(); outcome != nil {
		return outcome, nil
	}
	if last := a.messages[len(a.messages)-1]; last.Role == provider.RoleAssistant {
		return a.answered(last.Text()), nil
	}
	if outcome, err := a.askAboutFiles(ctx); err != nil || outcome != nil {
		return outcome, err
	}

	for step := 1; ; step++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := a.withinLimits(step, started); err != nil {
			return nil, err
		}
		a.showProgress(ctx, step)

		response, err := a.ask(ctx, store.PurposeTask)
		if err != nil {
			return nil, err
		}
		// An answer that arrives after the task was stopped is dropped:
		// stop means nothing more is done or delivered.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if response.Stop == provider.StopRefusal {
			return nil, fmt.Errorf("the model declined to continue (%s)", textutil.Or(response.Refusal, "no reason given"))
		}

		var outcome *ending
		calls := response.Message().ToolUses()
		switch {
		case response.Stop == provider.StopMaxTokens:
			err = a.cutOff(response)
		case len(calls) == 0:
			a.cutOffs = 0
			outcome, err = a.finalAnswer(ctx, response)
		default:
			a.cutOffs = 0
			outcome, err = a.step(ctx, response, calls)
		}
		if err != nil || outcome != nil {
			return outcome, err
		}
	}
}

// withinLimits says which of the task's limits a step would break, if any.
func (a *agent) withinLimits(step int, started time.Time) error {
	e := a.state.engine
	limits := e.Config().Limits
	switch {
	case step > limits.TaskSteps:
		return &errLimit{fmt.Sprintf("the step limit of %d was reached", limits.TaskSteps)}
	case e.Now().Sub(started)-a.waited > limits.TaskTime.Std():
		return &errLimit{fmt.Sprintf("the time limit of %s was reached", limits.TaskTime)}
	case a.state.spent.Load() >= int64(limits.TaskTokens):
		return &errLimit{fmt.Sprintf("the token limit of %d was reached", limits.TaskTokens)}
	}
	return nil
}

// finalAnswer handles a turn without tool calls: the task's result, unless
// the check sends it back, in which case the loop goes on (nil outcome).
func (a *agent) finalAnswer(ctx context.Context, response provider.Result) (*ending, error) {
	outcome := a.answered(response.Text())
	notes, err := a.review(ctx, outcome)
	if err != nil {
		return nil, err
	}
	stored := []provider.Message{response.Message()}
	if len(notes) > 0 {
		turn := provider.Message{Role: provider.RoleUser, Blocks: notes}
		turn.Blocks = append(turn.Blocks, a.newsBlocks()...)
		stored = append(stored, turn)
	}
	// Without a note the answer ends the task, and a message the owner
	// sent meanwhile stays in the inbox: it becomes a follow-up.
	if err := a.store(stored...); err != nil {
		return nil, err
	}
	if len(notes) > 0 {
		return nil, nil
	}
	fill, refused := a.checkMessage(ctx, outcome.Text)
	if refused != nil && refused.Blocked != nil {
		// Asked and answered, the message is checked again with the
		// owner's answer among their words.
		if replied, _ := a.askAbout(ctx, *refused.Blocked); replied {
			fill, refused = a.checkMessage(ctx, outcome.Text)
		}
	}
	if refused != nil {
		return &ending{Status: store.TaskFailed, Kind: chat.KindFailed, Text: refused.Text()}, nil
	}
	outcome.Fill = fill
	return outcome, nil
}

// step runs the tools of one turn and stores the turn with their results.
// It returns the task's ending when a tool ended it.
func (a *agent) step(ctx context.Context, response provider.Result, calls []provider.Block) (*ending, error) {
	results := a.runTools(ctx, calls, response.Text())
	if err := ctx.Err(); err != nil {
		return nil, err // stopped mid-step: the step is not recorded
	}
	turn := provider.Message{Role: provider.RoleUser, Blocks: results}
	// A result the check has a note on goes back once.
	notes, err := a.review(ctx, a.ending)
	if err != nil {
		return nil, err
	}
	if len(notes) > 0 {
		a.ending = nil
	}
	// A message the owner sent meanwhile is placed after the tool results,
	// never inside one. When the step ends the task it stays in the inbox
	// instead, and becomes a follow-up once the result is delivered.
	if a.ending == nil {
		turn.Blocks = append(turn.Blocks, a.newsBlocks()...)
	}
	turn.Blocks = append(turn.Blocks, notes...)

	// The model's turn and the results of its tools are stored together:
	// this is the step a restart resumes after. The ending is stored with
	// it, so a restart delivers the same result rather than asking again.
	if err := a.store(response.Message(), turn); err != nil {
		return nil, err
	}
	a.state.saveProgress()
	if a.ending != nil {
		a.keepEnding()
		return a.ending, nil
	}
	return nil, a.compactIfNeeded(ctx)
}

// cutOff handles an answer that reached the model's output limit. Nothing
// in it runs, since a tool call in it may be incomplete; the model is told
// so (system.md says to work in smaller pieces). Past tasks.cut_offs of the
// kernel's settings in a row, the task gives up.
func (a *agent) cutOff(response provider.Result) error {
	a.cutOffs++
	if most := a.state.engine.settings().Tasks.CutOffs; a.cutOffs > most {
		return fmt.Errorf("the model's answers reached its output limit %d times in a row", most)
	}
	answer, turn := cutOffTurn(response)
	turn.Blocks = append(turn.Blocks, a.newsBlocks()...)
	if err := a.store(answer, turn); err != nil {
		return err
	}
	a.state.saveProgress()
	return nil
}

// cutOffTurn returns what is kept of an answer cut off at the output
// limit, and the turn that answers it: every tool call in it refused, and
// a note on what happened.
func cutOffTurn(response provider.Result) (answer, turn provider.Message) {
	answer = response.Message()
	turn = provider.Message{Role: provider.RoleUser}
	said := false
	for _, block := range answer.Blocks {
		switch block.Type {
		case provider.BlockToolUse:
			said = true
			turn.Blocks = append(turn.Blocks, provider.ToolResult(block.ToolID, true,
				provider.Text("not run: your answer was cut off before it was complete")))
		case provider.BlockText:
			said = said || strings.TrimSpace(block.Text) != ""
		}
	}
	if !said {
		// Nothing usable came before the limit; a stored turn must say
		// something, and its reasoning is no use without it.
		answer = provider.Message{Role: provider.RoleAssistant, Blocks: []provider.Block{provider.Text("[cut off]")}}
	}
	turn.Blocks = append(turn.Blocks, provider.Text("# Note from the kernel\n"+
		"Your last answer reached the output limit and was cut off, so none of it was run."))
	return answer, turn
}

// store appends messages to the context, in memory and in the store, and
// clears the inbox messages that were taken into them.
func (a *agent) store(messages ...provider.Message) error {
	if err := a.persist(messages...); err != nil {
		return err
	}
	a.messages = append(a.messages, messages...)
	if len(a.taken) > 0 {
		if err := a.state.engine.Core.RemoveInbox(a.taken...); err != nil {
			a.state.engine.Logger.Error("could not clear a task's inbox", "task", a.state.task.ID, "error", err)
		}
		a.taken = nil
	}
	return nil
}

// prefix is the fixed prefix this context runs under.
func (a *agent) prefix() ctxbuild.Prefix {
	if a.own != nil {
		return *a.own
	}
	return a.state.prefix
}

// newsBlocks is what a user turn carries after its tool results: the
// messages the owner sent meanwhile, and a line for each box whose
// catalog this context read and that has changed since.
func (a *agent) newsBlocks() []provider.Block {
	return append(a.takeInbox(), a.catalogNotes()...)
}

// readCatalog notes that this context read a box's catalog, as it is
// now.
func (a *agent) readCatalog(box string) {
	if a.catalogs == nil {
		a.catalogs = map[string]string{}
	}
	a.catalogs[box] = a.state.engine.Abilities.CatalogVersion(box)
}

// catalogNotes tells of each box whose catalog this context read and
// that changed since: something installed, removed, switched on or off, a
// server's tools, or its contract. Each change is told once, appended, so
// the conversation before it stays as it was; the next read of the catalog
// shows what changed.
func (a *agent) catalogNotes() []provider.Block {
	names := slices.Sorted(maps.Keys(a.catalogs))
	var notes []provider.Block
	for _, name := range names {
		if a.state.engine.Abilities.CatalogVersion(name) != a.catalogs[name] {
			delete(a.catalogs, name)
			notes = append(notes, provider.Text(fmt.Sprintf("The %s box changed.", name)))
		}
	}
	return notes
}

// takeInbox takes the messages the owner sent while the task was working,
// as blocks for the next user turn. What the owner wrote joins the words
// the task's actions are checked against; content they passed on is quoted
// as such and never does.
func (a *agent) takeInbox() []provider.Block {
	if a.worker != nil {
		return nil
	}
	var blocks []provider.Block
	for _, item := range a.state.engine.takeInbox(a.state.active) {
		a.taken = append(a.taken, item.id)
		if item.untrusted {
			blocks = append(blocks, provider.Text("# Passed on by the owner while you were working\n"+item.content()))
			continue
		}
		if item.intent != "" {
			a.origin.AddMessage(item.intent, "")
		}
		blocks = append(blocks, provider.Text("# Message from the owner while you were working\n"+item.text))
	}
	return blocks
}

// endingKey holds the ending of a task whose last step ended it, until
// the task is recorded as finished.
func endingKey(taskID int64) string { return fmt.Sprintf("task:%d:ending", taskID) }

// keepEnding stores the ending a tool gave, with the step that gave it.
func (a *agent) keepEnding() {
	a.ending.Outbox, a.ending.At = a.outbox, len(a.messages)
	encoded, err := json.Marshal(a.ending)
	if err == nil {
		err = a.state.engine.Core.Set(endingKey(a.state.task.ID), string(encoded))
	}
	if err != nil {
		a.state.engine.Logger.Error("could not keep a task's result", "task", a.state.task.ID, "error", err)
	}
}

// storedEnding returns the ending stored with the context's last step, if
// that step ended the task.
func (a *agent) storedEnding() *ending {
	stored, err := a.state.engine.Core.Get(endingKey(a.state.task.ID))
	if err != nil || stored == "" {
		return nil
	}
	var outcome ending
	if json.Unmarshal([]byte(stored), &outcome) != nil || outcome.At != len(a.messages) {
		// The context went on since (a follow-up): the ending is spent.
		a.state.engine.Core.Set(endingKey(a.state.task.ID), "")
		return nil
	}
	a.outbox = outcome.Outbox
	return &outcome
}

// answered turns a final message without tool calls into the task's result.
func (a *agent) answered(text string) *ending {
	if strings.TrimSpace(text) == "" {
		text = "Done."
	}
	return &ending{Status: store.TaskDone, Kind: chat.KindResult, Text: text}
}

// ask makes one model call for this context and books what it cost.
// extra messages are added to the request alone, such as an instruction
// to summarise.
func (a *agent) ask(ctx context.Context, purpose string, extra ...provider.Message) (provider.Result, error) {
	e := a.state.engine
	callCtx := guard.WithOrigin(ctx, a.origin)

	// extra is not part of the context: it is never stored, and the
	// context stays as it was whatever happens below.
	request := func() provider.Request {
		return e.Builder.Request(a.prefix(), append(a.messages[:len(a.messages):len(a.messages)], extra...))
	}
	result, err := e.Model.Complete(callCtx, a.role, request())
	if provider.IsStaleThinking(err) {
		// The provider no longer accepts the stored reasoning for this
		// conversation. Dropping it once is the documented recovery.
		a.messages = provider.WithoutThinking(a.messages)
		if err := a.replaceStored(); err != nil {
			return provider.Result{}, err
		}
		result, err = e.Model.Complete(callCtx, a.role, request())
	}
	if err != nil {
		return provider.Result{}, err
	}

	e.Spent(callCtx, purpose, a.role, result)
	usage := result.Usage
	a.used = int(usage.Input + usage.CacheRead + usage.CacheWrite + usage.Output)
	fresh := result.Usage.Fresh()
	a.tokens += fresh
	a.state.spent.Add(fresh)
	a.state.mu.Lock()
	a.state.task.Tokens += fresh
	a.state.task.CostUSD += result.USD
	a.state.mu.Unlock()
	return result, nil
}

// runTools executes the tool calls of one model turn and returns their
// results in the same order. Workers are started side by side; everything
// else runs one after another, as the model wrote it. Calls the guard
// blocked are settled once all have run: the owner is asked about them
// together. reason is what the model wrote beside the calls: the
// classifier reads it as the agent's words, and the owner when asked.
func (a *agent) runTools(ctx context.Context, calls []provider.Block, reason string) []provider.Block {
	a.stepAnswers, a.planAnswer = nil, nil // an answer stands for the step it was given in
	ctx = guard.WithWords(ctx, reason)
	results := make([]contract.Result, len(calls))
	allSpawns := len(calls) > 1
	for _, call := range calls {
		allSpawns = allSpawns && strings.EqualFold(call.ToolName, toolSpawn)
	}
	if !allSpawns {
		for i, call := range calls {
			results[i] = a.runTool(ctx, call)
		}
	} else {
		var group sync.WaitGroup
		for i, call := range calls {
			group.Add(1)
			go func() {
				defer group.Done()
				results[i] = a.runTool(ctx, call)
			}()
		}
		group.Wait()
	}
	a.settleBlocked(ctx, results, reason)
	a.fit(results)
	blocks := make([]provider.Block, len(calls))
	for i, call := range calls {
		blocks[i] = provider.ToolResult(call.ToolID, results[i].IsError, results[i].Blocks...)
	}
	return blocks
}

// fit hands the results of one step over whole, unless one read from
// outside is larger than the input guard (config.yaml,
// limits.input_tokens) or the step's
// results would not fit in what is left of the context of the role's
// models (models). Then each text that does not fit is saved whole in the
// task's results folder and the model gets as much of its beginning as
// fits, with the file's path; an image that does not fit is left out, and
// the model told so.
func (a *agent) fit(results []contract.Result) {
	e := a.state.engine
	cfg := e.Config()
	left := cfg.InputRoom(a.role) - a.used
	for i := range results {
		budget := min(cfg.Limits.InputTokens, left)
		if results[i].Refusal {
			// A block's message is the kernel's, about the agent's own
			// call, not text from outside: only the room bounds it.
			budget = left
		}
		for j, block := range results[i].Blocks {
			tokens := provider.EstimateTokens([]provider.Block{block})
			if tokens > budget {
				switch block.Type {
				case provider.BlockText:
					dir := filepath.Join(e.Layout.TaskDir(a.state.task.ID), "results")
					block = provider.Text(contract.Spill(dir, block.Text, provider.TextBytes(budget)))
				case provider.BlockImage:
					block = provider.Text("[An image was left out: the result is too big to read at once (limits.input_tokens in config.yaml, or what is left of the context). Ask for fewer images.]")
				}
				results[i].Blocks[j] = block
				tokens = provider.EstimateTokens([]provider.Block{block})
			}
			budget -= tokens
			left -= tokens
		}
	}
}

// compactIfNeeded replaces a context that has grown past the recent-turns
// cap with a summary of it. The stored conversation is never edited in
// place: a fresh one starts from the same opening plus the summary.
func (a *agent) compactIfNeeded(ctx context.Context) error {
	e := a.state.engine
	if ctxbuild.TurnTokens(a.messages) <= e.Config().Context.RecentTurnsTokens {
		return nil
	}
	// Read at each use, like every prompt file, so an edit counts at once.
	// Without it the task cannot go on: it stops, and the problem is filed.
	instruction, err := readInstructions(e.Layout.Prompt("task-compact"))
	if err != nil {
		return fmt.Errorf("the instructions for summarising a long task cannot be read: %w", err)
	}
	response, err := a.ask(ctx, store.PurposeSummary, provider.UserText(instruction))
	if err != nil {
		return err
	}

	if e.Compacting != nil {
		a.state.mu.Lock()
		task := a.state.task
		a.state.mu.Unlock()
		// The opening (the chat, memory, the goal) is not a turn: it is
		// built afresh and comes back after the compaction.
		turns := turnsText(a.messages[1:])
		for i := range turns {
			turns[i] = e.Redact(turns[i])
		}
		e.Compacting(ctx, task, turns)
	}

	var first provider.Message
	if a.worker != nil {
		first = e.Builder.Resume(ctxbuild.Opening{Worker: true, TaskID: a.state.task.ID, Goal: a.worker.Brief}, response.Text())
	} else {
		first = e.Builder.Resume(a.opening(), response.Text())
	}
	a.messages = []provider.Message{first}
	a.catalogs = nil // the catalogs it read are summarised away
	return a.replaceStored()
}

// turnsText writes a conversation as plain text for a reader, oldest
// first: what was said, which tools were called with what, and what they
// answered, each part whole.
func turnsText(messages []provider.Message) []string {
	var parts []string
	for _, message := range messages {
		for _, block := range message.Blocks {
			switch block.Type {
			case provider.BlockText:
				parts = append(parts, string(message.Role)+": "+strings.TrimSpace(block.Text))
			case provider.BlockToolUse:
				parts = append(parts, "tool call "+block.ToolName+" "+string(block.Input))
			case provider.BlockToolResult:
				parts = append(parts, "tool result: "+strings.TrimSpace(provider.Message{Blocks: block.Content}.Text()))
			}
		}
	}
	return parts
}

// showProgress updates the lead's status message.
func (a *agent) showProgress(ctx context.Context, step int) {
	if a.worker != nil || a.state.task.Kind != store.KindChat {
		return
	}
	state, e := a.state, a.state.engine
	e.updateView(state.active, func(view *TaskView) {
		view.Step = step
		state.mu.Lock()
		view.Tokens, view.CostUSD = state.task.Tokens, state.task.CostUSD
		state.mu.Unlock()
	})
	e.Messenger.Status(ctx, state.chat, state.task.ID, state.progressText(step), step == 1)
}

func (s *taskState) progressText(step int) string {
	s.mu.Lock()
	task := s.task
	s.mu.Unlock()
	s.engine.mu.Lock()
	working := 0
	for _, worker := range s.active.view.Workers {
		if worker.State == store.WorkerRunning {
			working++
		}
	}
	s.engine.mu.Unlock()

	parts := []string{fmt.Sprintf("step %d", step)}
	if working > 0 {
		parts = append(parts, fmt.Sprintf("%d worker(s)", working))
	}
	parts = append(parts, elapsed(s.engine.Now().Sub(task.Started)), fmt.Sprintf("$%.2f", task.CostUSD))
	return onIt(task) + textutil.FirstLine(task.Goal, 0) + "\nWorking · " + strings.Join(parts, " · ")
}

// saveProgress stores the counters of a completed step.
func (s *taskState) saveProgress() {
	s.mu.Lock()
	s.task.Steps++
	task := s.task
	s.mu.Unlock()
	if err := s.engine.Core.SaveTask(task); err != nil {
		s.engine.Logger.Error("could not save task progress", "task", task.ID, "error", err)
	}
}

// failure turns an error into the ending of a task that gave up.
func (a *agent) failure(err error) *ending {
	state, e := a.state, a.state.engine
	text := "I had to stop: " + e.Redact(err.Error()) + "."
	if out, listErr := listFiles(e.Layout.TaskOut(state.task.ID)); listErr == nil && len(out) > 0 {
		text += "\nWhat I produced so far is in " + e.Layout.TaskOut(state.task.ID) + "."
	}

	var limit *errLimit
	problem := contract.Problem{Kind: "tool-failure", Where: "loop", Summary: "a task failed", Evidence: err.Error(), TaskID: state.task.ID}
	if errors.As(err, &limit) {
		problem.Kind, problem.Summary = "cost-spike", "a task hit one of its limits"
		text += "\nReply to continue from where I stopped."
	} else {
		problem.Where = "provider"
	}
	e.Report(problem)
	return &ending{Status: store.TaskFailed, Kind: chat.KindFailed, Text: text, AtLimit: limit != nil}
}

// interrupted handles a cancelled context: either the owner stopped the
// task, or the kernel is shutting down and the task must resume later.
func (s *taskState) interrupted(lead *agent) {
	e := s.engine
	e.mu.Lock()
	byOwner := s.active.stopped
	e.mu.Unlock()
	if !byOwner {
		return // left as it is in the store: Run picks it up again
	}
	ctx := context.WithoutCancel(e.lifeCtx)
	s.mu.Lock()
	s.task.Status, s.task.Finished = store.TaskStopped, e.Now()
	task := s.task
	s.mu.Unlock()
	if err := e.Core.SaveTask(task); err != nil {
		e.Logger.Error("could not mark a task stopped", "task", task.ID, "error", err)
	}
	e.Messenger.EndStatus(ctx, s.chat, task.ID, fmt.Sprintf("Stopped after %d step(s) · $%.2f", task.Steps, task.CostUSD))
	_ = lead
}

// crashed fails a task whose run panicked, and tells the owner.
func (e *Engine) crashed(ctx context.Context, taskID int64, crash any) {
	e.Logger.Error("a task crashed", "task", taskID, "panic", crash, "stack", string(debug.Stack()))
	e.Report(contract.Problem{Kind: "tool-failure", Where: "loop", Summary: "a task crashed",
		Evidence: fmt.Sprint(crash), TaskID: taskID})
	ctx = context.WithoutCancel(ctx)
	task, err := e.Core.Task(taskID)
	if err != nil {
		return
	}
	text := "I had to stop: something went wrong inside Claw itself. The problem was filed. Reply to try again."
	task.Status, task.Finished, task.Error = store.TaskFailed, e.Now(), text
	if err := e.Core.SaveTask(task); err != nil {
		e.Logger.Error("could not mark a crashed task failed", "task", taskID, "error", err)
	}
	to, err := e.Core.Chat(task.ChatID)
	if err != nil {
		return
	}
	if _, err := e.Messenger.Send(ctx, to, chat.Post{Kind: chat.KindFailed, Text: text, TaskID: taskID}); err != nil {
		e.Logger.Error("could not tell the owner a task crashed", "task", taskID, "error", err)
	}
	e.Messenger.EndStatus(ctx, to, taskID, "Stopped with a problem")
}

// readInstructions reads a prompt file that is sent to the model as it
// is, trimmed; an empty one is an error.
func readInstructions(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return text, nil
}
