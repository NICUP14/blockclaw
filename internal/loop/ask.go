// One way to ask the owner. Every question of a task (about its plan,
// blocked calls, a protected write, a final message that carries a
// secret, a needs_you question, files sent without a word) goes through
// ownerAnswers: it posts the question, waits for the answer
// (waitForOwner), sorts the answer once and records one approval for
// each item the owner approved. The caller keeps only what is its own: where it asks, how
// long it waits, the status line, what must fit, and what follows.
//
// No single yes approves several items. A question about several lists
// them numbered and offers one reply per item besides All and None: only
// what the owner picks, one number or several, is approved.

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

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/store"
)

// question is one question to the owner.
type question struct {
	// chat is where it is asked: a named chat, or "" for the task's own.
	chat string
	// post is the question as posted. Its replies are the caller's,
	// except under a question about several items, which offers one per
	// item (pickReplies).
	post chat.Post
	// wait is how long the owner has to answer.
	wait time.Duration
	// items are what the owner approves: none for a question their words
	// answer, one approved by a yes, several picked by number.
	items []askItem
	// whole, when set, is what a yes to every item approves in place of
	// the items' own approvals: a plan's, which covers more than its
	// requests.
	whole []askItem
	// asked is the question each approval names as the one its item was
	// part of.
	asked string
}

// askItem is one thing the owner approves on its own.
type askItem struct {
	// text is the item as the agent reads it among what was approved,
	// and as the question lists it when it is asked back.
	text string
	// name is the item as its approval names it, such as "The call: …".
	name string
	// covers is the calls its approval covers.
	covers guard.Cover
}

// answer is the owner's answer to a question, sorted.
type answer struct {
	reply   inboxItem
	verdict ownerVerdict
	// picked are the items approved, by index, when only some were; nil
	// when the answer approved all of them or none.
	picked []int
}

// ownerVerdict sorts the owner's answer to a question.
type ownerVerdict int

const (
	noAnswer ownerVerdict = iota
	answerPassedOn
	answeredNo
	answeredYes
	answeredInWords
)

// ownerAnswers posts a question to the owner, waits for the answer up to
// its wait, sorts the answer and, when it approves, records each item
// approved.
//
// The answer to a question about one item is a yes or a no when it starts
// with one (approves, declines), else the owner's words; to a question
// with no item, always their words. A question about several is answered
// by picking: All, one number or several ("1 and 3"; every number, each
// once, counts as All) or None. An answer that picks no offered reply, a
// plain yes among them or a number not offered, approves nothing: Claw
// asks back once which, with the same replies, and an answer then that
// picks none is the owner's words, which the classifier judges like any.
// Matching is the chat layer's (chat.Picked, chat.PickedSeveral). What
// the owner passed on never answers.
func (a *agent) ownerAnswers(ctx context.Context, q question) (answer, error) {
	post := q.post
	if len(q.items) > 1 {
		post.Replies = pickReplies(len(q.items))
	}
	for round := 0; ; round++ {
		reply, answered, err := a.waitForOwner(ctx, q.chat, post, q.wait)
		switch {
		case err != nil:
			return answer{verdict: noAnswer}, err
		case !answered:
			return answer{reply: reply, verdict: noAnswer}, nil
		case reply.untrusted:
			return answer{reply: reply, verdict: answerPassedOn}, nil
		case len(q.items) == 0:
			return answer{reply: reply, verdict: answeredInWords}, nil
		case len(q.items) == 1 && declines(reply.words):
			return answer{reply: reply, verdict: answeredNo}, nil
		case len(q.items) == 1 && approves(reply.words):
			return a.approved(q, answer{reply: reply, verdict: answeredYes}), nil
		case len(q.items) == 1:
			return answer{reply: reply, verdict: answeredInWords}, nil
		}
		switch picked, ok := chat.Picked(post.Replies, reply.words); {
		case ok && picked == 0:
			return a.approved(q, answer{reply: reply, verdict: answeredYes}), nil
		case ok && picked == len(post.Replies)-1:
			return answer{reply: reply, verdict: answeredNo}, nil
		}
		// The numbers picked are the items', from 1: reply 0 is All.
		if picked, ok := chat.PickedSeveral(post.Replies, reply.words); ok {
			ans := answer{reply: reply, verdict: answeredYes}
			// Every number named, each once, is All: a plan is then
			// approved whole, as when All is picked.
			if len(picked) < len(q.items) {
				for _, number := range picked {
					ans.picked = append(ans.picked, number-1)
				}
			}
			return a.approved(q, ans), nil
		}
		if round > 0 {
			return answer{reply: reply, verdict: answeredInWords}, nil
		}
		texts := make([]string, len(q.items))
		for i, item := range q.items {
			texts[i] = item.text
		}
		post.Text, post.Files = askBack+"\n\n"+numbered(texts), nil
	}
}

// approved records what a yes approved: each item picked, or, for a yes
// to every item, the question's whole approval when it has one, else
// every item's own. One reply: one approval per item.
func (a *agent) approved(q question, ans answer) answer {
	items := q.items
	switch {
	case ans.picked != nil:
		items = make([]askItem, len(ans.picked))
		for j, i := range ans.picked {
			items[j] = q.items[i]
		}
	case q.whole != nil:
		items = q.whole
	}
	approvals := make([]guard.Approval, len(items))
	for i, item := range items {
		approvals[i] = approvalOf(item, q.asked, ans.reply)
	}
	a.approve(ans.reply, approvals)
	return ans
}

// approvalOf is the owner's approval of one item, in the one form every
// approval takes: the item, then the question it was part of; their
// reply beside them. What it covers is the item's.
func approvalOf(item askItem, asked string, reply inboxItem) guard.Approval {
	return guard.Approval{Asked: item.name + "\n(asked in: " + asked + ")", Reply: reply.words, Covers: item.covers}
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
	case answeredNo:
		return contract.ErrorResult("The owner said no. Nothing asked about was done.")
	case answeredInWords:
		return contract.TextResult("The owner answered instead: " + ans.reply.text + "\nNothing asked about was done.")
	}
	if ans.picked != nil {
		lines := make([]string, len(ans.picked))
		for j, i := range ans.picked {
			lines[j] = fmt.Sprintf("%d. %s", i+1, q.items[i].text)
		}
		return contract.TextResult("The owner approved only: " + strings.Join(lines, "; ") + "\nNothing else asked about is approved, and nothing has run yet.")
	}
	approved := q.items[0].text
	if len(q.items) > 1 {
		texts := make([]string, len(q.items))
		for i, item := range q.items {
			texts[i] = item.text
		}
		approved = strings.Join(numberedList(texts), "; ")
	}
	return contract.TextResult("The owner approved: " + approved + "\nNothing has run yet.")
}

// notAskedAgain is what the agent reads of a block in the step where the
// owner already answered about the same tool, or about its plan, without
// approving it.
func notAskedAgain(said contract.Result) contract.Result {
	return contract.ErrorResult("Not asked again: the owner already answered about this in this step: " + said.Text())
}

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

// The replies offered under a question about several items besides one
// per item, numbered: the owner picks, and only what they pick is
// approved.
const (
	replyEvery = "All"
	replyNone  = "None"
)

// pickReplies are the replies offered under a question about n items:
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

// askBack asks again which items the owner approves, after an answer
// that picked none of the replies offered.
const askBack = "Which of these do you approve? A yes alone approves none of them: reply with their numbers (such as 1 and 3), All or None."

// Replies that say yes or no on their own to a question about one item.
// Anything else is the owner telling the task what to do instead. A
// question about several is answered by picking, never by these.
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
