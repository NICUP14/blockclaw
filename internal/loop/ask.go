// One way to ask the owner. Every question of a task (about its plan,
// blocked calls, a protected write, a final message that carries a
// secret, a needs_you question, files sent without a word) goes through
// ownerAnswers: it posts the question, waits for the answer
// (waitForOwner) and records it. The caller keeps only what is its own:
// where it asks, how long it waits, the status line, what must fit, and
// what follows.
//
// The kernel never reads an answer for a yes or a no: the classifier
// does. The owner's answer is recorded as the reply to each item the
// question asked about (an approval naming the item, guard.Approval), in
// place of the answer as one of their messages: so it backs only what an
// item covers (guard.Cover), checked in code, and the classifier judges
// each call against what the answer says about it.
// The replies offered under a question are suggestions the owner may
// send instead of typing; a press is their words like any.

package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// question is one question to the owner.
type question struct {
	// chat is where it is asked: a named chat, or "" for the task's own.
	chat string
	// post is the question as posted. Its replies are the caller's,
	// except under a question about several items, which suggests one per
	// item (pickReplies).
	post chat.Post
	// wait is how long the owner has to answer.
	wait time.Duration
	// items are what the question asks about, each recorded with the
	// owner's reply; none for a question their words answer alone.
	items []askItem
	// whole, when set, is what the reply is recorded against besides the
	// items: a plan and its calls, which cover more than its requests.
	whole []askItem
	// asked is the question each approval names as the one its item was
	// part of.
	asked string
}

// askItem is one thing the question asks about, recorded with the
// owner's reply on its own.
type askItem struct {
	// text is the item as the question lists it.
	text string
	// name is the item as its approval names it, such as "The call: …".
	name string
	// covers is the calls its approval covers.
	covers guard.Cover
}

// answer is the owner's answer to a question.
type answer struct {
	reply   inboxItem
	verdict ownerVerdict
}

// ownerVerdict is whether the owner answered: what the answer says is
// the classifier's to judge, never the kernel's.
type ownerVerdict int

const (
	noAnswer ownerVerdict = iota
	answerPassedOn
	answered
)

// ownerAnswers posts a question to the owner, waits for the answer up to
// its wait and, when they answer, records it against each item asked
// about (recordAnswer). What the owner passed on never answers.
func (a *agent) ownerAnswers(ctx context.Context, q question) (answer, error) {
	post := q.post
	if len(q.items) > 1 {
		post.Replies = pickReplies(len(q.items))
	}
	reply, replied, err := a.waitForOwner(ctx, q.chat, post, q.wait)
	switch {
	case err != nil:
		return answer{verdict: noAnswer}, err
	case !replied:
		return answer{reply: reply, verdict: noAnswer}, nil
	case reply.untrusted:
		return answer{reply: reply, verdict: answerPassedOn}, nil
	}
	// The whole (a plan and its calls) and each item the question numbers.
	items := slices.Clip(q.whole)
	for _, item := range q.items {
		if item.name != "" {
			items = append(items, item)
		}
	}
	if len(items) > 0 {
		approvals := make([]guard.Approval, len(items))
		for i, item := range items {
			approvals[i] = approvalOf(item, q.asked, reply)
		}
		a.recordAnswer(reply, approvals)
	}
	return answer{reply: reply, verdict: answered}, nil
}

// approvalOf is the owner's reply to one item, in the one form every
// approval takes: the item, then the question it was part of; their
// reply beside them, as one of their messages is written, so a reply
// pressed from the ones suggested still shows them (guard.OwnerWrote).
// What it may cover is the item's; what it does cover is the
// classifier's to read from the reply.
func approvalOf(item askItem, asked string, reply inboxItem) guard.Approval {
	return guard.Approval{Asked: item.name + "\n(asked in: " + asked + ")", Reply: textutil.Or(reply.intent, reply.words), Covers: item.covers}
}

// said is what the agent reads after the owner answered a question about
// blocked actions or several requests: what they answered and what was
// not done.
func (q question) said(ans answer) contract.Result {
	switch ans.verdict {
	case noAnswer:
		return contract.ErrorResult("The owner did not answer. Nothing asked about was done.")
	case answerPassedOn:
		return contract.ErrorResult("The owner passed something on, which is not an approval. Nothing asked about was done.")
	}
	return contract.TextResult("The owner answered: " + ans.reply.text +
		"\nNothing has run yet: a call asked about, made again, is judged against their answer.")
}

// notAskedAgain is what the agent reads of a block in the step where the
// owner already answered about the same tool, or about its plan, without
// approving it.
func notAskedAgain(said contract.Result) contract.Result {
	return contract.ErrorResult("Not asked again: the owner already answered about this in this step: " + said.Text())
}

// recordAnswer records the owner's reply to each item a question asked
// about, for this run and any later one: the approvals take the reply's
// place as one of their messages (waitForOwner added it), so the reply
// backs only what an item covers.
func (a *agent) recordAnswer(reply inboxItem, approvals []guard.Approval) {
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
	a.origin.Approvals = append(slices.Clip(a.origin.Approvals), approvals...)
	lines := make([]store.IntentLine, len(approvals))
	now := e.Now() // one reply: its approvals share its time
	for i, approval := range approvals {
		covers, err := json.Marshal(approval.Covers)
		if err != nil {
			e.Logger.Error("could not record the owner's answer", "task", a.state.task.ID, "error", err)
			return
		}
		lines[i] = store.IntentLine{Text: approval.Reply, Kind: store.IntentApproval, At: now, Answers: approval.Asked, Covers: string(covers)}
	}
	if err := e.Core.Approve(a.state.task.ID, reply.intent, lines); err != nil {
		e.Logger.Error("could not record the owner's answer", "task", a.state.task.ID, "error", err)
	}
}

// The replies suggested under a question about several items besides one
// per item, numbered: the owner may send one instead of typing.
const (
	replyEvery = "All"
	replyNone  = "None"
)

// pickReplies are the replies suggested under a question about n items:
// All, then each item's number, then None.
func pickReplies(n int) []string {
	replies := []string{replyEvery}
	for i := 1; i <= n; i++ {
		replies = append(replies, strconv.Itoa(i))
	}
	return append(replies, replyNone)
}

// numberedList numbers items from 1.
func numberedList(items []string) []string {
	lines := make([]string, len(items))
	for i, item := range items {
		lines[i] = fmt.Sprintf("%d. %s", i+1, item)
	}
	return lines
}

// numbered lists items one per line, numbered from 1.
func numbered(items []string) string { return strings.Join(numberedList(items), "\n") }
