// What happens when the guard blocks an action: the task does not end.
// The classifier is a quick check and can be wrong, so the agent may try
// once more, with the call fixed or with its words saying what the check
// missed; or it states its plan, Claw asks the owner once about the
// plan, and the owner's reply decides: a yes approves the plan, so the
// actions that carry it out go through; anything outside it is asked
// about again. A block after the retry goes on to the owner.
//
// No single yes approves several requests. A question about several
// (a plan's separate requests, several blocked calls asked about
// together, a needs_you question's) lists them numbered and offers one
// reply per request besides All and None (askEach): only what the owner
// picks, one number or several, is approved.
//
// What the model reads in each case is a fact: what was blocked, what
// the owner answered, what was not done. How to go on is said once, in
// system.md, and what it says is enforced here: one retry, then the plan
// or the owner; a call asked about once is refused after; a worker never
// asks.

package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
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
			results[i] = a.planAnswer.after(a, *block)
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
func (p *planAnswer) after(a *agent, block contract.Blocked) contract.Result {
	if p.approved {
		return contract.ErrorResult(fmt.Sprintf("Blocked: %s was made before the owner approved your plan in this step. It was not done.", block.Action))
	}
	return contract.ErrorResult(fmt.Sprintf("Not asked again: the owner already answered about your plan in this step, and %s was not done. Their answer:\n%s",
		block.Action, p.said.Text()))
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
// picks (askEach): All approves the plan as a yes does; the requests
// picked by number are approved alone, each an approval of its own that
// covers the same tools, and the blocked calls are then judged against
// them like any call.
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

	reply, approved, verdict, err := a.putToOwner(ctx, e.planQuestion(plan, before, requests, blocks, reason), requests)
	if err != nil {
		return contract.ErrorResult(err.Error())
	}
	if len(requests) > 1 {
		plan += "\n" + numbered(requests)
	}
	var said contract.Result
	switch {
	case verdict == noAnswer:
		said = contract.ErrorResult("The owner did not answer about your plan. Nothing blocked was done.")
	case verdict == answerPassedOn:
		said = contract.ErrorResult("The owner answered about your plan by passing something on, which is not an approval. Nothing blocked was done.")
	case verdict == answeredNo:
		said = contract.ErrorResult("The owner said no to your plan. Nothing blocked was done.")
	case verdict == answeredYes && approved != nil:
		summary, _, _ := strings.Cut(plan, "\n")
		var picked []string
		var approvals []guard.Approval
		for _, i := range approved {
			approvals = append(approvals, guard.Approval{Asked: fmt.Sprintf("Request %d of the plan \"%s\": %s", i+1, summary, requests[i]),
				Reply: reply.words, Covers: guard.Cover{Tools: blockedTools(blocks)}})
			picked = append(picked, fmt.Sprintf("%d. %s", i+1, requests[i]))
		}
		a.approve(reply, approvals)
		a.plan = summary + "\n" + strings.Join(picked, "\n")
		said = contract.TextResult("The owner approved only these requests of your plan: " + strings.Join(picked, "; ") + "\nNothing blocked has run yet.")
	case verdict == answeredYes:
		approvals := []guard.Approval{{Asked: "The plan: " + plan, Reply: reply.words, Covers: guard.Cover{Tools: blockedTools(blocks)}}}
		for _, block := range blocks {
			approvals = append(approvals, callApproval(block, reply))
		}
		a.approve(reply, approvals)
		a.plan = plan
		said = contract.TextResult("The owner approved your plan. Nothing blocked has run yet.")
	case len(requests) > 1:
		said = contract.TextResult("The owner answered without picking which requests of your plan they approve, so none is approved: " +
			reply.text + "\nNothing blocked was done.")
	default:
		said = contract.TextResult("The owner answered instead of approving your plan: " + reply.text + "\nNothing blocked was done.")
	}
	a.planAnswer = &planAnswer{approved: verdict == answeredYes, said: said}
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
// All to several, which the owner picks one by one (askEach). Each
// approval joins the owner's approvals, covering exactly the action
// quoted, so each identical action may pass the classifier when the
// agent makes it again, and any other is checked afresh. said holds what
// the model is told, action by action.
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
	for j, i := range asking {
		asked[j] = blocks[i]
	}
	answer := func(result func(block contract.Blocked) contract.Result) {
		for _, i := range asking {
			said[i] = result(blocks[i])
		}
	}
	var requests []string
	if len(asked) > 1 {
		for _, block := range asked {
			requests = append(requests, block.Action)
		}
	}

	reply, approved, verdict, err := a.putToOwner(ctx, e.question(asked, reason), requests)
	switch {
	case err != nil:
		answer(func(contract.Blocked) contract.Result { return contract.ErrorResult(err.Error()) })
		return false, said
	case verdict == noAnswer:
		answer(func(block contract.Blocked) contract.Result {
			return contract.ErrorResult(fmt.Sprintf("The owner did not answer about %s. It was not done.", block.Action))
		})
		return false, said
	case verdict == answerPassedOn:
		answer(func(block contract.Blocked) contract.Result {
			return contract.ErrorResult(fmt.Sprintf("The owner answered about %s by passing something on, which is not an approval. It was not done.", block.Action))
		})
	case verdict == answeredNo:
		answer(func(block contract.Blocked) contract.Result {
			return contract.ErrorResult(fmt.Sprintf("The owner said no to %s. It was not done.", block.Action))
		})
	case verdict == answeredYes:
		var approvals []guard.Approval
		for j, i := range asking {
			if approved != nil && !slices.Contains(approved, j) {
				said[i] = contract.ErrorResult(fmt.Sprintf("The owner allowed only other calls asked about with it, not %s. It was not done.", blocks[i].Action))
				continue
			}
			approvals = append(approvals, callApproval(blocks[i], reply))
			said[i] = contract.TextResult(fmt.Sprintf("The owner allowed %s. It has not run yet.", blocks[i].Action))
		}
		a.approve(reply, approvals)
		return approved == nil, said
	case len(asked) > 1:
		answer(func(block contract.Blocked) contract.Result {
			return contract.TextResult(fmt.Sprintf("The owner answered without picking which of the calls asked about together they allow, so none is allowed: %s\n%s was not done.",
				reply.text, block.Action))
		})
	default:
		answer(func(block contract.Blocked) contract.Result {
			return contract.TextResult(fmt.Sprintf("The owner answered instead of allowing %s: %s\nIt was not done.", block.Action, reply.text))
		})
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

// ownerVerdict sorts the owner's reply to a question about blocked
// actions.
type ownerVerdict int

const (
	noAnswer ownerVerdict = iota
	answerPassedOn
	answeredNo
	answeredYes
	answeredInWords
)

// ApprovalsChat is the named chat where Claw asks the owner about what
// the guard blocked: a plan, blocked calls, protected configuration. A
// task's other questions go where they always go.
const ApprovalsChat = "Approvals"

// approvalReplies are offered under a question about one blocked action
// or one plan.
var approvalReplies = []string{"Yes", "No"}

// questionPost is a question to the owner about blocked actions, as it is
// posted in Approvals: about one request, with Yes and No; about several,
// with one reply for each (pickReplies).
func questionPost(question string, requests int) chat.Post {
	replies := approvalReplies
	if requests > 1 {
		replies = pickReplies(requests)
	}
	return chat.Post{Kind: chat.KindNeedsYou, Text: question, Replies: replies}
}

// The replies offered under a question about several requests besides
// one per request, numbered: the owner picks, and only what they pick is
// approved.
const (
	replyEvery = "All"
	replyNone  = "None"
)

// pickReplies are the replies offered under a question about n requests:
// All, then each request's number, then None.
func pickReplies(n int) []string {
	replies := []string{replyEvery}
	for i := 1; i <= n; i++ {
		replies = append(replies, strconv.Itoa(i))
	}
	return append(replies, replyNone)
}

// numberedList numbers requests from 1.
func numberedList(requests []string) []string {
	lines := make([]string, len(requests))
	for i, request := range requests {
		lines[i] = fmt.Sprintf("%d. %s", i+1, request)
	}
	return lines
}

// numbered lists requests one per line, numbered from 1.
func numbered(requests []string) string { return strings.Join(numberedList(requests), "\n") }

// askBack asks again which requests the owner approves, after an answer
// that picked none of the replies offered.
const askBack = "Which of these do you approve? A yes alone approves none of them: reply with their numbers (such as 1 and 3), All or None."

// askEach puts a question about several requests to the owner in the
// named chat and waits, up to wait. One reply is offered per request,
// numbered, besides All and None; only a picked reply approves, and the
// owner may pick several numbers in one answer ("1 and 3"); every
// number, each once, counts as All. approved
// lists the requests picked, by index, and is nil when All was (verdict
// answeredYes); None approves none (answeredNo). An answer that picks no
// offered reply, a plain yes among them or a number not offered, approves
// nothing: Claw asks back once which, with the same replies, and an
// answer then that picks none is the owner's words (answeredInWords),
// which the classifier judges like any. Matching is the chat layer's
// (chat.Picked, chat.PickedSeveral).
func (a *agent) askEach(ctx context.Context, name string, post chat.Post, requests []string, wait time.Duration) (reply inboxItem, approved []int, verdict ownerVerdict, err error) {
	post.Replies = pickReplies(len(requests))
	for round := 0; ; round++ {
		reply, answered, err := a.waitForOwner(ctx, name, post, wait)
		switch {
		case err != nil:
			return reply, nil, noAnswer, err
		case !answered:
			return reply, nil, noAnswer, nil
		case reply.untrusted:
			return reply, nil, answerPassedOn, nil
		}
		switch picked, ok := chat.Picked(post.Replies, reply.words); {
		case ok && picked == 0:
			return reply, nil, answeredYes, nil
		case ok && picked == len(post.Replies)-1:
			return reply, nil, answeredNo, nil
		}
		// The numbers picked are the requests', from 1: reply 0 is All.
		if picked, ok := chat.PickedSeveral(post.Replies, reply.words); ok {
			// Every number named, each once, is All: a plan is then
			// approved whole, as when All is picked.
			if len(picked) == len(requests) {
				return reply, nil, answeredYes, nil
			}
			approved := make([]int, len(picked))
			for i, number := range picked {
				approved[i] = number - 1
			}
			return reply, approved, answeredYes, nil
		}
		if round > 0 {
			return reply, nil, answeredInWords, nil
		}
		post.Text, post.Files = askBack+"\n\n"+numbered(requests), nil
	}
}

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

// putToOwner posts a question about blocked actions in Approvals, says in
// the task's status where it waits, waits for the reply as for any
// question, and sorts it. A question about several requests is put with
// one reply per request (askEach); approved is then the ones picked, and
// nil when the yes covers all that was asked.
func (a *agent) putToOwner(ctx context.Context, question string, requests []string) (inboxItem, []int, ownerVerdict, error) {
	a.showAwaitingApproval(ctx)
	if len(requests) > 1 {
		return a.askEach(ctx, ApprovalsChat, questionPost(question, len(requests)), requests, approvalWait)
	}
	reply, answered, err := a.waitForOwner(ctx, ApprovalsChat, questionPost(question, 1), approvalWait)
	switch {
	case err != nil:
		return reply, nil, noAnswer, err
	case !answered:
		return reply, nil, noAnswer, nil
	case reply.untrusted:
		return reply, nil, answerPassedOn, nil
	case declines(reply.words):
		return reply, nil, answeredNo, nil
	case approves(reply.words):
		return reply, nil, answeredYes, nil
	}
	return reply, nil, answeredInWords, nil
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
	return contract.ErrorResult(fmt.Sprintf("Not asked again: the owner already answered about %s in this step, and this call was not done. Their answer:\n%s",
		toolOf(block), said.Text())), true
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

// approve records what the owner approved with one reply, for this run
// and any later one: each approval joins their words in place of the
// reply as one of their messages (waitForOwner added it), so the reply
// backs only what it approved.
func (a *agent) approve(reply inboxItem, approvals []guard.Approval) {
	e := a.state.engine
	for i := len(a.origin.Intent) - 1; i >= 0 && reply.intent != ""; i-- {
		if a.origin.Intent[i] != reply.intent {
			continue
		}
		// New slices: a worker may hold the old ones.
		a.origin.Intent = slices.Concat(a.origin.Intent[:i], a.origin.Intent[i+1:])
		if i < len(a.origin.Answers) {
			a.origin.Answers = slices.Concat(a.origin.Answers[:i], a.origin.Answers[i+1:])
		}
		break
	}
	a.origin.Approvals = append(a.origin.Approvals, approvals...)
	lines := make([]store.IntentLine, len(approvals))
	now := e.Now() // one reply: its approvals share its time
	for i, approval := range approvals {
		covers, err := json.Marshal(approval.Covers)
		if err != nil {
			e.Logger.Error("could not record the owner's approval", "task", a.state.task.ID, "error", err)
			return
		}
		lines[i] = store.IntentLine{Text: approval.Reply, Kind: store.IntentApproval, At: now, Answers: approval.Asked,
			Covers: string(covers)}
	}
	if err := e.Core.Approve(a.state.task.ID, reply.intent, lines); err != nil {
		e.Logger.Error("could not record the owner's approval", "task", a.state.task.ID, "error", err)
	}
}

// callApproval is the owner's approval of one blocked call: it covers
// that call alone, quoted the same.
func callApproval(block contract.Blocked, reply inboxItem) guard.Approval {
	return guard.Approval{Asked: "The call: " + block.Action, Reply: reply.words, Covers: guard.Cover{Call: block.Action}}
}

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

// Replies that say yes or no on their own to a question about one
// request. Anything else is the owner telling the task what to do
// instead. A question about several is answered by picking (askEach),
// never by these.
var (
	yesWords = []string{"yes", "y", "yep", "yeah", "ok", "okay", "sure", "allow", "allowed", "approve", "approved", "go ahead", "do it"}
	noWords  = []string{"no", "n", "nope", "don't", "dont", "do not", "stop", "cancel"}
)

func approves(reply string) bool { return firstWords(reply, yesWords) }
func declines(reply string) bool { return firstWords(reply, noWords) }

// firstWords reports whether the reply starts with one of the phrases, as
// whole words: "yes", "Yes, go on", "ok!" but not "yesterday".
func firstWords(reply string, phrases []string) bool {
	reply = strings.ToLower(strings.TrimSpace(reply))
	for _, phrase := range phrases {
		rest, found := strings.CutPrefix(reply, phrase)
		if !found {
			continue
		}
		if r := []rune(rest); len(r) == 0 || !unicode.IsLetter(r[0]) && !unicode.IsDigit(r[0]) && r[0] != '\'' {
			return true
		}
	}
	return false
}
