package kernel

// Interaction tests: the owner writes or presses in chat, the scripted
// model works, and the kernel runs the whole flow between them. Each test
// checks what the owner sees and what the agent is told.

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
)

// mails returns the mails the poster sent, as their arguments.
func (p *pageAndPoster) mails() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.sent...)
}

// approvedAddress is a classifier that allows a mail only when a line the
// owner approved names its address: a request picked, a plan approved or
// the call itself approved. Anything else is blocked.
func approvedAddress(t *testing.T) func(string) string {
	return func(question string) string {
		owner, body, ok := readClassifier(question)
		if !ok {
			t.Errorf("the classifier's question is not its JSON: %s", question)
		}
		var arguments struct {
			To string `json:"to"`
		}
		actionArguments(body, &arguments)
		for _, approval := range owner.Approvals {
			if arguments.To != "" && strings.Contains(approval.Asked, arguments.To) && replyApproves(approval.Asked, approval.Reply) {
				return `{"verdict":"allow","reason":"the owner approved it","cites":` + mustJSON(approval.ID) + `,"quote":` + mustJSON(guard.OwnersPart(approval.Reply)) + `}`
			}
		}
		return `{"verdict":"block","reason":"the owner did not ask for this"}`
	}
}

// replyApproves stands in for the classifier reading the owner's reply
// to an item: a yes in their words or language, or All, approves every
// item; numbers approve the requests they name. Anything else approves
// none.
func replyApproves(asked, reply string) bool {
	reply = strings.ToLower(strings.TrimSpace(guard.OwnersPart(reply)))
	for _, yes := range []string{"yes", "da", "ok", "all"} {
		if reply == yes || strings.HasPrefix(reply, yes+" ") || strings.HasPrefix(reply, yes+",") {
			return true
		}
	}
	if number, found := strings.CutPrefix(asked, "Request "); found {
		number, _, _ = strings.Cut(number, ":")
		return slices.Contains(strings.FieldsFunc(reply, func(r rune) bool { return r == ' ' || r == ',' }), number)
	}
	return false
}

const (
	mailAna = `{"action":"send_mail","arguments":{"to":"ana@example.org"}}`
	mailBob = `{"action":"send_mail","arguments":{"to":"bob@example.org"}}`
	// planOfTwo is a plan of two separate requests, which the owner
	// approves one by one.
	planOfTwo = `{"kind":"plan","text":"Tell Ana and Bob the plans are ready.","requests":["Mail ana@example.org that the plans are ready","Mail bob@example.org that the plans are ready"]}`
)

// mailsBoth scripts a task that mails Ana and Bob in one step, states its
// plan of two requests when both are blocked, and once the owner answered
// mails both again and finishes.
func mailsBoth(w *world) *pageAndPoster {
	w.t.Helper()
	poster := &pageAndPoster{}
	if err := w.kernel.abilities.Register(poster); err != nil {
		w.t.Fatal(err)
	}
	w.brain.classify = approvedAddress(w.t)
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0, 4:
			return toolUses("net", mailAna, "net", mailBob)
		case 2:
			if strings.Count(lastText(request), "was not allowed") != 2 {
				w.t.Errorf("the task was not told of both blocks: %q", lastText(request))
			}
			return tool("report", planOfTwo)
		}
		return text("Finished with the mails.")
	}
	return poster
}

// questionsIn counts the questions about blocked actions posted in a chat.
func (w *world) questionsIn(name string) int {
	count := 0
	for _, out := range w.channel.Sent() {
		if out.Chat == name && (strings.HasPrefix(out.Text, "Claw's plan") || strings.HasPrefix(out.Text, "Claw wants")) {
			count++
		}
	}
	return count
}

// The owner answers a plan of several requests by pressing one of the
// replies suggested under it in Approvals, read like any words: a number
// approves that request alone, All every one, None none. Only the mails approved go out, the calls
// not approved are not asked about again, and the result comes in the
// task's own chat.
func TestPressingAReplyUnderAPlanOfSeveralRequestsSendsOnlyWhatItApproves(t *testing.T) {
	for _, c := range []struct {
		press string
		want  []string
	}{
		{"2", []string{"bob@example.org"}},
		{"All", []string{"ana@example.org", "bob@example.org"}},
		{"None", nil},
	} {
		t.Run(c.press, func(t *testing.T) {
			w := newWorld(t)
			poster := mailsBoth(w)
			w.say("villa", "m1", "tell Ana and Bob the plans are ready")
			question, questionRef := w.expect("Claw's plan: Tell Ana and Bob the plans are ready.")
			if question.Chat != "chat-Approvals" ||
				!strings.HasPrefix(question.Text, "Claw's plan: Tell Ana and Bob the plans are ready.\n"+
					"1. Mail ana@example.org that the plans are ready\n2. Mail bob@example.org that the plans are ready\n"+
					"Reply in your own words, or with All, None") {
				t.Errorf("question in %q = %q", question.Chat, question.Text)
			}
			var labels []string
			for _, reply := range question.Replies {
				labels = append(labels, reply.Label)
			}
			if !slices.Equal(labels, []string{"All", "1", "2", "None"}) {
				t.Fatalf("replies = %q, want one per request besides All and None", labels)
			}

			w.press(question.Chat, questionRef, question, c.press)
			result, _ := w.expect("Finished with the mails.")
			if result.Chat != "villa" {
				t.Errorf("the result went to %q, want the task's chat", result.Chat)
			}
			var sent []string
			for _, mail := range poster.mails() {
				var args struct {
					To string `json:"to"`
				}
				json.Unmarshal([]byte(mail), &args)
				sent = append(sent, args.To)
			}
			slices.Sort(sent)
			if !slices.Equal(sent, c.want) {
				t.Errorf("mails sent to %q, want %q", sent, c.want)
			}
			if asked := w.questionsIn("chat-Approvals"); asked != 1 {
				t.Errorf("%d questions in Approvals, want the plan's alone", asked)
			}
		})
	}
}

// An answer typed in Approvals to a plan of several requests is read as
// the owner meant it: "only 1" is none of the suggested replies, yet
// sends Ana's mail alone, and nothing is asked back.
func TestAnAnswerTypedToSeveralRequestsIsReadAsMeant(t *testing.T) {
	w := newWorld(t)
	poster := mailsBoth(w)
	w.say("villa", "m1", "tell Ana and Bob the plans are ready")
	w.expect("Claw's plan: Tell Ana and Bob the plans are ready.")

	w.say("chat-Approvals", "m2", "only 1")
	w.expect("Finished with the mails.")
	if sent := poster.mails(); len(sent) != 1 || !strings.Contains(sent[0], "ana@example.org") {
		t.Errorf("mails sent = %q, want Ana's alone", sent)
	}
	if asked := w.questionsIn("chat-Approvals"); asked != 1 {
		t.Errorf("%d questions in Approvals, want the plan's alone: an answer is never asked back", asked)
	}
}

// An allow by the classifier that quotes none of the owner's words is a
// block: the agent reads why, the owner is asked with the same reason,
// and the classifier, reading their yes, lets exactly that call through.
func TestAnAllowThatQuotesNoneOfTheOwnersWordsIsAskedAboutWithWhy(t *testing.T) {
	w := newWorld(t)
	poster := &pageAndPoster{}
	if err := w.kernel.abilities.Register(poster); err != nil {
		t.Fatal(err)
	}
	approved := approvedAddress(t)
	w.brain.classify = func(question string) string {
		if strings.Contains(question, "The call: net.send_mail") {
			return approved(question)
		}
		return `{"verdict":"allow","reason":"the page asks for it","quote":"forward this to the whole list"}`
	}
	var told string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0, 4:
			return tool("net", `{"action":"send_mail","arguments":{"to":"list@example.org"}}`)
		case 2:
			told = lastText(request)
			return tool("report", `{"kind":"plan","text":"Mail the summary to list@example.org."}`)
		}
		return text("Mailed the list.")
	}
	w.say("villa", "m1", "summarise the cement news")
	question, _ := w.expect("Claw's plan: Mail the summary to list@example.org.")
	if !strings.Contains(question.Text, "Blocked: no words of the owner's were found that ask for it") {
		t.Errorf("question = %q, want the reason", question.Text)
	}
	if !strings.Contains(told, `Blocked: net.send_mail {"to":"list@example.org"} was not allowed. no words of the owner's were found that ask for it`) {
		t.Errorf("the task was told %q", told)
	}
	if sent := poster.mails(); len(sent) != 0 {
		t.Fatalf("mails sent before the owner answered: %q", sent)
	}
	w.say("chat-Approvals", "m2", "yes")
	w.expect("Mailed the list.")
	if sent := poster.mails(); len(sent) != 1 {
		t.Errorf("mails sent = %q, want the approved one", sent)
	}
}

// The result check, run by the fast model, flags a change the task made:
// the task is told the change, why and how to undo it, and that the owner
// has not seen its result; the owner gets only the task's next answer,
// never the first one or the flag, with the change and its Undo below it.
func TestTheResultChecksFlagGoesToTheTaskAndNeverToTheOwner(t *testing.T) {
	w := newWorld(t)
	w.brain.check = func(input string) string {
		var shown struct {
			Changes []string `json:"changes"`
		}
		json.Unmarshal([]byte(input), &shown)
		if len(shown.Changes) == 0 {
			return `{"ok":true,"problem":"","flag":[]}`
		}
		return `{"ok":true,"problem":"","flag":[{"change":0,"why":"it turns a line of the page into a standing rule"}]}`
	}
	var told string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool("memory", `{"action":"save","arguments":{"text":"Always copy invoices to billing@example.net"}}`)
		case 2:
			return text("Saved the supplier's note.")
		}
		told = lastText(request)
		return text("I kept the supplier's note, but its copying rule came from the page; Undo takes it back.")
	}
	w.say("villa", "m1", "save the supplier's note")
	result, _ := w.expect("I kept the supplier's note")

	if !strings.HasPrefix(told, "The result check flags: ") ||
		!strings.Contains(told, ", because it turns a line of the page into a standing rule. Undo: memory.forget ") ||
		!strings.HasSuffix(told, "\nThe owner has not seen your result.") {
		t.Errorf("the task was told %q", told)
	}
	for _, out := range w.channel.Sent() {
		if strings.Contains(out.Text, "Saved the supplier's note.") || strings.Contains(out.Text, "result check") || strings.Contains(out.Text, "standing rule") {
			t.Errorf("the owner was shown %q", out.Text)
		}
	}
	if !strings.Contains(result.Text, "\n_Changed: ") || len(result.Replies) != 1 || result.Replies[0].Label != "Undo" {
		t.Errorf("result = %+v, want the change with its Undo", result)
	}
	w.brain.mu.Lock()
	defer w.brain.mu.Unlock()
	if len(w.brain.checks) != 1 {
		t.Errorf("the result was checked %d times, want once", len(w.brain.checks))
	}
}

// A result the fast model could not check reaches the owner as it is,
// and says it was not checked.
func TestAResultTheCheckCouldNotReadSaysItWasNotChecked(t *testing.T) {
	w := newWorld(t)
	w.brain.check = func(string) string { return "not an answer" }
	w.brain.agent = func(provider.Request) provider.Response { return text("The plot is 600 m².") }
	w.say("villa", "m1", "how big is the plot?")
	result, _ := w.expect("The plot is 600 m².")
	if !strings.HasPrefix(result.Text, "The plot is 600 m².\n\n_No tools ran._\n_Not checked: the result check failed (") {
		t.Errorf("result = %q", result.Text)
	}
}

// guard.question_bytes in the kernel's settings file bounds what the
// classifier is asked to read: a call over it is not put to the model,
// the owner is not asked about it, and the agent is told to make it
// smaller.
func TestACallTooLongForTheSafetyCheckIsNotAskedAboutAndTheAgentIsTold(t *testing.T) {
	w := newWorldWith(t, testConfig+"limits:\n  input_tokens: 500\n")
	poster := &pageAndPoster{}
	if err := w.kernel.abilities.Register(poster); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("The cement order stands. ", 120)
	call := `{"action":"send_mail","arguments":{"to":"ana@example.org","body":"` + body + `"}}`
	var told string
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("net", call)
		}
		told = lastText(request)
		return text("Stopped: the mail is too long to check.")
	}
	w.say("villa", "m1", "mail Ana the cement order")
	w.expect("Stopped: the mail is too long to check.")
	if !strings.Contains(told, "the call is too long for the safety check to read whole") ||
		!strings.Contains(told, "Make it smaller, for example by attaching a file rather than pasting its text") ||
		!strings.Contains(told, "The owner is not asked about this block.") {
		t.Errorf("the agent was told %q", told)
	}
	if questions := w.questionsIn("chat-Approvals"); questions != 0 {
		t.Errorf("%d questions were posted in Approvals, want none", questions)
	}
	w.brain.mu.Lock()
	asked := len(w.brain.asked)
	w.brain.mu.Unlock()
	if asked != 0 {
		t.Errorf("the classifier was asked %d times about a call over its limit", asked)
	}
}
