// What happens when the guard blocks an action: the task does not end.
// The classifier is a quick check and can be wrong, so the agent may try
// once more, with the call fixed or with its words saying what the check
// missed; or it states its plan, Claw asks the owner once about the
// plan, and the owner's reply decides: a yes approves the plan, so the
// actions that carry it out go through; anything outside it is asked
// about again. A block after the retry goes on to the owner.
//
// Each question goes through ownerAnswers (ask.go), which waits for the
// answer, sorts it and records what it approved; no single yes approves
// several requests.
//
// What the model reads in each case is a fact: what was blocked, what
// the owner answered, what was not done. How to go on is said once, in
// system.md, and what it says is enforced here: one retry, then the plan
// or the owner; a call asked about once is refused after; a worker never
// asks.

package loop

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// settleBlocked handles the calls of one step that the classifier did not
// allow, once every call of the step has run. A block the lead has not
// planned for waits for its plan, which the model states with report
// kind plan, and Claw then asks the owner once (askPlan); the model reads
// the block alone. A call made again while it waits, or one that cannot
// wait, is asked about on its own, all of them in one question. A worker
// never asks: it is told it cannot. reason is what the model wrote beside
// the calls, shown to the owner as the agent's own words.
//
// A call a rule leaves to the owner (contract.Blocked.OwnerOnly) is asked
// about at once, with the step's others like it.
//
// The blocks of the first step that has any are offered one retry: the
// classifier judges the call made again, or a fixed one, as any call.
// Once offered, the next block goes the way it went before there were
// retries, until the owner is asked: two models never argue back and
// forth.
func (a *agent) settleBlocked(ctx context.Context, results []contract.Result, reason string) {
	a.passed(results)
	retry := !a.retried
	var ask []int
	batch := map[string]int{} // a quoted action already settled in this step
	same := map[int]int{}     // a call identical to one settled
	for i := range results {
		block := results[i].Blocked
		if block == nil {
			continue
		}
		if a.worker != nil {
			results[i] = contract.ErrorResult(results[i].Text() + "\nA worker cannot ask the owner.")
			continue
		}
		if said, answered := a.answeredInStep(*block); answered {
			results[i] = said
			continue
		}
		if first, twice := batch[block.Action]; twice {
			same[i] = first
			continue
		}
		batch[block.Action] = i
		switch {
		case block.OwnerOnly:
			// Only the owner decides it (a rule that asks them): no
			// retry and no plan stand in for their answer.
			ask = append(ask, i)
		case a.planAnswer != nil:
			results[i] = a.planAnswer.after(*block)
		case a.asked[block.Action] || a.isWaiting(block.Action):
			ask = append(ask, i)
		default:
			a.waiting = append(a.waiting, *block)
			a.waitingReason = textutil.Or(reason, a.waitingReason)
			if retry {
				a.retried = true
				if a.offered == nil {
					a.offered = map[string]bool{}
				}
				a.offered[block.Action] = true
			}
		}
	}
	if len(ask) > 0 {
		blocks := make([]contract.Blocked, len(ask))
		for j, i := range ask {
			blocks[j] = *results[i].Blocked
		}
		_, said := a.askAboutAll(ctx, blocks, reason)
		for j, i := range ask {
			results[i] = said[j]
		}
	}
	for i, first := range same {
		results[i] = results[first]
	}
}

// passed stops counting as waiting a block whose call the guard has since
// allowed: quoted the same, the call made again after the retry or after
// the owner approved it; or, in the step right after the retry was
// offered, any allowed call of the same tool, the retry with the call
// fixed (unless the blocked call was also made again and blocked again:
// that one is asked about on its own, as before). A changed call allowed later cannot be told from another call
// of the same tool, so its block waits on: the plan's question still
// lists it.
func (a *agent) passed(results []contract.Result) {
	offered := a.offered
	a.offered = nil // only the step right after the offer is its retry
	if len(a.waiting) == 0 {
		return
	}
	allowed, tools, again := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, result := range results {
		if result.AllowedAs != "" {
			allowed[result.AllowedAs] = true
			tools[quotedTool(result.AllowedAs)] = true
		}
		if result.Blocked != nil {
			again[result.Blocked.Action] = true // made again and blocked: asked about on its own
		}
	}
	a.waiting = slices.DeleteFunc(a.waiting, func(waiting contract.Blocked) bool {
		return allowed[waiting.Action] || offered[waiting.Action] && tools[quotedTool(waiting.Action)] && !again[waiting.Action]
	})
	if len(a.waiting) == 0 {
		a.waitingReason = ""
	}
}

// isWaiting reports whether a quoted action waits for the agent's plan.
func (a *agent) isWaiting(action string) bool {
	for _, block := range a.waiting {
		if block.Action == action {
			return true
		}
	}
	return false
}

// planAnswer is the owner's answer about a plan, for the rest of the step
// it was given in: a call of the same step that was blocked is not asked
// about again.
type planAnswer struct {
	approved bool
	said     contract.Result
}

// after is what the model is told of a call of the step that was blocked
// while the owner was answering about the plan.
func (p *planAnswer) after(block contract.Blocked) contract.Result {
	if p.approved {
		return contract.ErrorResult(fmt.Sprintf("Blocked: %s was made before the owner approved your plan in this step. It was not done.", block.Action))
	}
	return notAskedAgain(p.said)
}

// askPlan asks the owner about the agent's plan for the calls that were
// blocked and wait for it: one question, the plan's first sentence and
// the question first, the steps and the calls below. A yes approves the
// plan: it joins the owner's approvals, covering the tools of the calls
// blocked under it, so the classifier may allow the actions that carry it
// out, item by item as listed, and each blocked call quoted joins them as
// approved itself. An answer in words stops the plan, as for any
// question about a block, and stays one of the owner's messages.
//
// A plan of several separate requests lists them numbered, and the owner
// picks: All approves the plan as a yes does; the requests picked by
// number are approved alone, each an approval of its own that covers the
// same tools, and the blocked calls are then judged against them like
// any call.
func (a *agent) askPlan(ctx context.Context, text string, requests []string) contract.Result {
	e := a.state.engine
	if len(a.waiting) == 0 {
		return contract.ErrorResult("No blocked call waits for a plan, so the owner was not asked.")
	}
	blocks, reason, before := a.waiting, a.waitingReason, a.plan
	room, err := a.approvalRoom(ctx)
	if err != nil {
		return contract.ErrorResult("the question could not be posted: " + err.Error())
	}
	plan := e.fitPlan(room, e.Redact(strings.TrimSpace(text)), before, requests, blocks, reason)
	a.waiting, a.waitingReason = nil, ""
	a.retried = false // the owner is asked: a later block has its own retry
	if a.asked == nil {
		a.asked = map[string]bool{}
	}
	for _, block := range blocks {
		a.asked[block.Action] = true
	}

	asked := e.planQuestion(plan, before, requests, blocks, reason)
	if len(requests) > 1 {
		plan += "\n" + numbered(requests)
	}
	tools := guard.Cover{Tools: blockedTools(blocks)}
	q := question{asked: firstLine(asked), whole: []askItem{{name: "The plan: " + plan, covers: tools}}}
	for _, block := range blocks {
		q.whole = append(q.whole, callItem(block))
	}
	if len(requests) > 1 {
		for i, request := range requests {
			q.items = append(q.items, askItem{text: request, name: fmt.Sprintf("Request %d: %s", i+1, request), covers: tools})
		}
	} else {
		q.items = []askItem{{text: "your plan"}}
	}
	ans, err := a.putToOwner(ctx, asked, q)
	if err != nil {
		return contract.ErrorResult(err.Error())
	}
	switch {
	case ans.verdict == answeredYes && ans.picked != nil:
		summary, _, _ := strings.Cut(plan, "\n")
		picked := make([]string, len(ans.picked))
		for j, i := range ans.picked {
			picked[j] = fmt.Sprintf("%d. %s", i+1, requests[i])
		}
		a.plan = summary + "\n" + strings.Join(picked, "\n")
	case ans.verdict == answeredYes:
		a.plan = plan
	}
	said := q.said(ans)
	a.planAnswer = &planAnswer{approved: ans.verdict == answeredYes, said: said}
	return said
}

// askAbout asks the owner whether one blocked action may happen; see
// askAboutAll.
func (a *agent) askAbout(ctx context.Context, block contract.Blocked) (allowed bool, said contract.Result) {
	if said, answered := a.answeredInStep(block); answered {
		return false, said
	}
	allowed, results := a.askAboutAll(ctx, []contract.Blocked{block}, "")
	return allowed, results[0]
}

// askAboutAll asks the owner, in Approvals, whether blocked
// actions may happen, without a plan: one question for all of them, each
// numbered, and waits as for any question. It serves what is asked about
// on its own: a protected write, a message to the owner that carries a
// secret, a call made again while it waited for the plan. allowed reports
// that the owner allowed every one of them: a yes to a single action, or
// All to several, which the owner picks one by one. Each approval joins
// the owner's approvals, covering exactly the action quoted, so each
// identical action may pass the classifier when the agent makes it
// again, and any other is checked afresh. said holds what the model is
// told, action by action.
//
// The same action is asked about once per run: blocked again, it is
// refused at once. An answer other than yes stops the agent's plan, and
// further blocks of the same tool in the same step get that answer
// without asking again (answeredInStep).
func (a *agent) askAboutAll(ctx context.Context, blocks []contract.Blocked, reason string) (allowed bool, said []contract.Result) {
	e := a.state.engine
	said = make([]contract.Result, len(blocks))
	var asking []int
	for i, block := range blocks {
		if a.asked[block.Action] {
			said[i] = contract.ErrorResult(fmt.Sprintf("Blocked again: %s. The owner was already asked about exactly this.", block.Action))
			continue
		}
		if a.asked == nil {
			a.asked = map[string]bool{}
		}
		a.asked[block.Action] = true
		asking = append(asking, i)
	}
	if len(asking) == 0 {
		return false, said
	}
	a.retried = false // the owner is asked: a later block has its own retry
	// A call asked about here no longer waits for a plan.
	a.waiting = slices.DeleteFunc(a.waiting, func(waiting contract.Blocked) bool { return a.asked[waiting.Action] })
	asked := make([]contract.Blocked, len(asking))
	var q question
	for j, i := range asking {
		asked[j] = blocks[i]
		q.items = append(q.items, callItem(blocks[i]))
	}
	text := e.question(asked, reason)
	q.asked = firstLine(text)

	ans, err := a.putToOwner(ctx, text, q)
	told := q.said(ans)
	if err != nil {
		told = contract.ErrorResult(err.Error())
	}
	for j, i := range asking {
		said[i] = told
		if ans.picked != nil && !slices.Contains(ans.picked, j) {
			said[i] = contract.ErrorResult(told.Text()) // not picked: not done
		}
	}
	switch {
	case err != nil, ans.verdict == noAnswer:
		return false, said
	case ans.verdict == answeredYes:
		return ans.picked == nil, said
	}
	// Anything but a yes stands for the rest of the step: another block
	// of the same tool gets the same answer rather than a new question.
	if a.stepAnswers == nil {
		a.stepAnswers = map[string]contract.Result{}
	}
	for _, i := range asking {
		a.stepAnswers[toolOf(blocks[i])] = said[i]
	}
	return false, said
}

// callItem is a blocked call as the owner approves it: that call alone,
// quoted the same.
func callItem(block contract.Blocked) askItem {
	return askItem{text: block.Action, name: "The call: " + block.Action, covers: guard.Cover{Call: block.Action}}
}

// firstLine is a question's first line: what its approvals name as the
// question they were part of.
func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

// ApprovalsChat is the named chat where Claw asks the owner about what
// the guard blocked: a plan, blocked calls, protected configuration. A
// task's other questions go where they always go.
const ApprovalsChat = "Approvals"

// approvalRoom finds Approvals, opening it the first time, and returns
// how much more text one message there takes with a post, heading
// included where the home chat stands in for it.
func (a *agent) approvalRoom(ctx context.Context) (func(chat.Post) int, error) {
	to, heading, err := a.state.resolve(ctx, ApprovalsChat)
	if err != nil {
		return nil, err
	}
	return func(post chat.Post) int { return a.state.engine.Messenger.Room(to, headed(heading, post)) }, nil
}

// fitPlan cuts a plan so that the question about it, with everything else
// it says (planQuestion), fits one message where it is posted (room): the
// owner approves what they read. When the rest alone does not fit, the
// plan keeps one message's worth, and the channel's limit sends the rest
// of the question along as a file.
func (e *Engine) fitPlan(room func(chat.Post) int, plan, before string, requests []string, blocks []contract.Blocked, reason string) string {
	left := func(plan string) int {
		return room(questionPost(e.planQuestion(plan, before, requests, blocks, reason), len(requests)))
	}
	if left("") <= 0 {
		return textutil.Clip(plan, room(chat.Post{}))
	}
	for over := -left(plan); over > 0; over = -left(plan) {
		plan = textutil.Clip(plan, utf8.RuneCountInString(plan)-over)
	}
	return plan
}

// approvalReplies are offered under a question about one blocked action
// or one plan.
var approvalReplies = []string{"Yes", "No"}

// questionPost is a question to the owner about blocked actions, as it is
// posted in Approvals: about one request, with Yes and No; about several,
// with one reply for each (pickReplies).
func questionPost(text string, requests int) chat.Post {
	replies := approvalReplies
	if requests > 1 {
		replies = pickReplies(requests)
	}
	return chat.Post{Kind: chat.KindNeedsYou, Text: text, Replies: replies}
}

// putToOwner asks the owner about blocked actions in Approvals, after
// saying in the task's status where it waits, and waits as long as for a
// question without a default.
func (a *agent) putToOwner(ctx context.Context, text string, q question) (answer, error) {
	a.showAwaitingApproval(ctx)
	q.chat, q.post, q.wait = ApprovalsChat, questionPost(text, len(q.items)), approvalWait
	return a.ownerAnswers(ctx, q)
}

// showAwaitingApproval tells the owner, in the task's status message,
// where its question waits: the question is in Approvals, not beside the
// task. The next step's progress replaces it.
func (a *agent) showAwaitingApproval(ctx context.Context) {
	if a.worker != nil || a.state.task.Kind != store.KindChat {
		return
	}
	state := a.state
	state.mu.Lock()
	task := state.task
	state.mu.Unlock()
	text := onIt(task) + textutil.FirstLine(task.Goal, 140) + "\nWaiting for your approval in " + ApprovalsChat
	state.engine.Messenger.Status(ctx, state.chat, task.ID, text, true)
}

// answeredInStep returns the owner's answer when a block of the same tool
// was already asked about in this step and not allowed.
func (a *agent) answeredInStep(block contract.Blocked) (contract.Result, bool) {
	said, answered := a.stepAnswers[toolOf(block)]
	if !answered {
		return contract.Result{}, false
	}
	return notAskedAgain(said), true
}

// quotedTool is the tool of a call quoted by guard.Guard.Quote: its
// first word. A block and an allowed call are compared by it, as both
// are quoted the same way.
func quotedTool(quoted string) string {
	tool, _, _ := strings.Cut(quoted, " ")
	return tool
}

// toolOf is the tool a block is about: the one named, or else the first
// word of the quoted action.
func toolOf(block contract.Blocked) string {
	if block.Tool != "" {
		return block.Tool
	}
	tool, _, _ := strings.Cut(block.Action, " ")
	return tool
}

// The owner's questions about blocked actions lead with the message and
// what to reply; the details follow below a rule.
const (
	replyOne  = "Reply yes to allow it, or tell me what to do instead."
	replyPick = "Reply with the numbers of those to approve (such as 2, or 1 and 3), All to approve every one, or None."
	replyPlan = "Reply yes to approve the plan, or tell me what to do instead."
	rule      = "\n\n———\n"
)

// planQuestion is what the owner is asked about the agent's plan: its
// first sentence and the question first; below the rule, the rest of the
// plan's steps, the blocked calls with what each tool does and why it was
// asked, the agent's own words beside them, and the plan approved before,
// when this one changes it. A plan of several separate requests lists
// them numbered after its first sentence, and the owner picks.
func (e *Engine) planQuestion(plan, before string, requests []string, blocks []contract.Blocked, reason string) string {
	summary, steps, _ := strings.Cut(plan, "\n")
	lead := "Claw's plan: " + strings.TrimSpace(summary)
	if before != "" {
		lead = "Claw wants to change the plan you approved: " + strings.TrimSpace(summary)
	}
	reply := replyPlan
	if len(requests) > 1 {
		lead += "\n" + numbered(requests)
		reply = replyPick
	}
	var details []string
	if steps = strings.TrimSpace(steps); steps != "" {
		details = append(details, "The plan:\n"+steps)
	}
	details = append(details, e.blockedCalls(blocks))
	if because := e.agentsReason(reason); because != "" {
		details = append(details, because)
	}
	if before != "" {
		details = append(details, "The plan you approved before:\n"+before)
	}
	return lead + "\n" + reply + rule + strings.Join(details, "\n\n")
}

// question is what the owner is asked about blocked actions without a
// plan: what Claw wants to do and the question first; below the rule,
// each call as quoted, what its tool does and why it was blocked, and the
// agent's own words beside the calls, marked as its own.
func (e *Engine) question(blocks []contract.Blocked, reason string) string {
	var lead, details string
	if len(blocks) == 1 {
		first, rest, _ := strings.Cut(blocks[0].Action, "\n")
		lead = "Claw wants to: " + first + "\n" + replyOne
		if rest != "" {
			details = rest + "\n"
		}
		details += e.describe(blocks[0], "")
	} else {
		lead = fmt.Sprintf("Claw wants to do %d things, listed below.\n%s", len(blocks), replyPick)
		details = e.blockedCalls(blocks)
	}
	if because := e.agentsReason(reason); because != "" {
		details += "\n\n" + because
	}
	return lead + rule + details
}

// blockedCalls lists blocked calls, numbered, each with what its tool
// does and why it was blocked.
func (e *Engine) blockedCalls(blocks []contract.Blocked) string {
	var text strings.Builder
	text.WriteString("Blocked calls:")
	for i, block := range blocks {
		fmt.Fprintf(&text, "\n%d. %s\n%s", i+1, block.Action, e.describe(block, "   "))
	}
	return text.String()
}

// describe says what a blocked call's tool does and why it was blocked.
func (e *Engine) describe(block contract.Blocked, indent string) string {
	var lines []string
	if about := strings.TrimSpace(block.About); about != "" {
		lines = append(lines, indent+"What it does: "+about)
	}
	return strings.Join(append(lines, indent+"Blocked: "+e.Redact(strings.TrimSpace(block.Reason))), "\n")
}

// agentsReason is the agent's own words beside the blocked calls, marked
// as its own, or "".
func (e *Engine) agentsReason(reason string) string {
	if reason = textutil.OneLine(e.Redact(reason), reasonChars); reason != "" {
		return "Its reason: " + reason
	}
	return ""
}

// reasonChars bounds the agent's own words quoted in a question.
const reasonChars = 300

// blockedTools are the tools of the blocked calls a plan was asked about:
// what its approval covers.
func blockedTools(blocks []contract.Blocked) []string {
	var tools []string
	for _, block := range blocks {
		if tool := toolOf(block); !slices.Contains(tools, tool) {
			tools = append(tools, tool)
		}
	}
	return tools
}

// approvalWait is how long a task waits for the owner's answer about a
// blocked action: as long as for a question without a default.
var approvalWait = maxAnswerWait
