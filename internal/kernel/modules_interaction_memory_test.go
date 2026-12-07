package kernel

// Whole flows between the owner, Claw and the memory, library and issues
// modules inside a running kernel: the owner writes and uses the modules'
// commands, the scripted model calls the modules' tools with actions, and
// the kernel's events (a task ended, turns about to be compacted, idle,
// the owner's reactions) reach the modules. Each test checks what the
// owner sees and what the model receives.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// fastQuestion is a question put to the model with structured output: the
// classifier's, or one of memory's, told apart by their fields.
type fastQuestion struct {
	// The classifier's: the owner's messages, read from the part the
	// first line names (readClassifier).
	OwnerMessages []string `json:"-"`
	Action        struct {
		Tool string `json:"tool"`
	} `json:"action"`
	// Memory's organise question: the topics shown, every entry by id.
	Tidy   *bool `json:"tidy"`
	Topics []struct {
		Topic    string `json:"topic"`
		Sections []struct {
			Entries []struct {
				ID   string `json:"id"`
				Text string `json:"text"`
			} `json:"entries"`
		} `json:"sections"`
	} `json:"topics"`
	// What the owner wrote in a task, shown to the organise question to
	// learn from.
	Owner *struct {
		Messages []struct {
			Text string `json:"text"`
			New  bool   `json:"new"`
		} `json:"messages"`
	} `json:"owner"`
	// Memory's question over a task's turns about to be compacted.
	Turns *string `json:"turns"`
	// Memory's question over the owner's feedback.
	Feedback *struct {
		Kind string `json:"kind"`
		Note string `json:"note"`
	} `json:"feedback"`
}

// id is the id an entry was shown under in an organise question, or "".
func (q fastQuestion) id(text string) string {
	for _, topic := range q.Topics {
		for _, section := range topic.Sections {
			for _, entry := range section.Entries {
				if entry.Text == text {
					return entry.ID
				}
			}
		}
	}
	return ""
}

// fastAnswers scripts the structured answers: each of memory's questions
// by its function (nil: an answer that changes nothing), the classifier by
// verdict (nil: allow).
type fastAnswers struct {
	organise, keep, learn, verdict func(q fastQuestion) string
}

func (w *world) answerFast(answers fastAnswers) {
	answer := func(script func(fastQuestion) string, q fastQuestion, otherwise string) string {
		if script == nil {
			return otherwise
		}
		return script(q)
	}
	w.brain.mu.Lock()
	defer w.brain.mu.Unlock()
	w.brain.classify = func(question string) string {
		var q fastQuestion
		owner, body, _ := readClassifier(question)
		if err := json.Unmarshal([]byte(body), &q); err != nil {
			w.t.Errorf("a structured question is not JSON: %v\n%s", err, question)
		}
		q.OwnerMessages = owner.texts()
		switch {
		case q.Turns != nil:
			return answer(answers.keep, q, `{"entries":[]}`)
		case q.Feedback != nil:
			return answer(answers.learn, q, `{"preference":"","said":false,"section":"Attention"}`)
		case q.Tidy != nil:
			return answer(answers.organise, q, `{"topics":[],"drop":[],"learned":[]}`)
		}
		return answer(answers.verdict, q, `{"verdict":"allow","reason":"asked for"}`)
	}
}

// memoryPrompts writes stand-ins for the instructions of memory's
// questions, which bootstrap installs on a host.
func (w *world) memoryPrompts() {
	w.t.Helper()
	for _, name := range []string{"organise", "keep", "preference"} {
		path := w.layout.ModulePrompt("memory", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("ANSWER the "+name+" question."), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
}

// topic is a memory topic's file as it stands, or "".
func (w *world) topic(name string) string {
	data, _ := os.ReadFile(filepath.Join(w.layout.ModuleWorkspace("memory"), name+".md"))
	return string(data)
}

// ownerWords is what the owner wrote to start a task: a message in a chat
// whose last result is recent opens with that result quoted, then their
// words.
func ownerWords(request provider.Request) string {
	asked := goal(request)
	if _, words, found := strings.Cut(asked, "The owner wrote: "); found {
		return words
	}
	return strings.TrimPrefix(asked, "# The owner's message\n")
}

// openings records the first message of every task the owner started,
// by what they wrote.
type openings struct {
	mu   sync.Mutex
	seen map[string]string
}

func (o *openings) note(request provider.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.seen == nil {
		o.seen = map[string]string{}
	}
	if _, ok := o.seen[ownerWords(request)]; !ok {
		o.seen[ownerWords(request)] = request.Messages[0].Text()
	}
}

func (o *openings) of(message string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.seen[message]
}

// heldText is what the model read, written by the kernel's goroutine
// and read by the test.
type heldText struct {
	mu   sync.Mutex
	text string
}

func (h *heldText) set(text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.text = text
}

func (h *heldText) get() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.text
}

// hasEntry reports whether text shows a fact as memory describes it: its
// kind, a date and where it came from.
func hasEntry(text, fact, kind, source string) bool {
	return regexp.MustCompile(regexp.QuoteMeta(fact+" ("+kind+", ") + `\d{4}-\d{2}-\d{2}` + regexp.QuoteMeta(", "+source+")")).MatchString(text)
}

// --- memory ------------------------------------------------------------------

// What a task saves without a topic is filed by the fast model when the
// task ends; the next task, in another chat, finds the topic in its index
// and recalled for its request.
func TestATaskThatSavedIsOrganisedWhenItEndsAndTheNextTaskFindsTheTopic(t *testing.T) {
	w := newWorld(t)
	w.memoryPrompts()
	const fact = "Northwind's CNC router is an R12"
	var mu sync.Mutex
	organised := 0
	w.answerFast(fastAnswers{organise: func(q fastQuestion) string {
		id := q.id(fact)
		if id == "" {
			return `{"topics":[],"drop":[],"learned":[]}`
		}
		mu.Lock()
		organised++
		mu.Unlock()
		return `{"topics":[{"topic":"northwind-ltd","title":"Northwind Ltd","description":"The owner's employer, a furniture workshop",` +
			`"sections":[{"heading":"Equipment","entries":[{"ids":["` + id + `"],"text":""}]}]}],"drop":[],"learned":[]}`
	}})
	var seen openings
	w.brain.agent = func(request provider.Request) provider.Response {
		seen.note(request)
		if strings.Contains(goal(request), "remember that") {
			if turns(request) == 0 {
				return tool("memory", `{"action":"save","arguments":{"text":"`+fact+`"}}`)
			}
			return text("Remembered.")
		}
		return text("An R12.")
	}

	w.say("villa", "m1", "remember that Northwind's CNC router is an R12")
	w.expect("Remembered.")
	eventually(t, "the saved fact to be filed", func() bool {
		return strings.Contains(w.topic("northwind-ltd"), "## Equipment\n- "+fact+" <!-- fact; ")
	})
	if got := w.topic("northwind-ltd"); !strings.HasPrefix(got, "# Northwind Ltd\nThe owner's employer, a furniture workshop\n") || !strings.Contains(got, "; task 1 -->") {
		t.Errorf("northwind-ltd.md =\n%s", got)
	}
	if got := w.topic("unsorted"); got != "" {
		t.Errorf("unsorted.md still holds %q", got)
	}

	w.finished(1)
	w.say("office", "m2", "which router does Northwind have?")
	w.expect("An R12.")
	opening := seen.of("which router does Northwind have?")
	for _, want := range []string{
		"# Memory topics\n", "- northwind-ltd: Northwind Ltd — The owner's employer, a furniture workshop (1 entry)",
		"# From memory\n- [northwind-ltd] Northwind Ltd: The owner's employer, a furniture workshop", fact,
	} {
		if !strings.Contains(opening, want) {
			t.Errorf("the next task's opening lacks %q:\n%s", want, opening)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if organised != 1 {
		t.Errorf("the fact was organised %d times, want once", organised)
	}
}

// What the owner tells the fast model is theirs: /memory shows it to them
// as "you said", while a task's model, to whom "you" is itself, reads
// "the owner said".
func TestTheOwnerSeesYouSaidWhereTheModelIsToldTheOwnerSaid(t *testing.T) {
	w := newWorld(t)
	w.memoryPrompts()
	w.answerFast(fastAnswers{})
	w.brain.quick = func(request provider.Request) provider.Response {
		if strings.Contains(request.Messages[0].Text(), "FYI Ana") {
			if len(request.Messages) == 1 {
				return toolUses("call", `{"tool":"memory.save","args":{"text":"Ana is the site engineer at the villa","kind":"person"}}`)
			}
			return toolUses("done", `{"answer":"Noted."}`)
		}
		return toolUses("done", `{}`)
	}
	var found heldText
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("memory", `{"action":"search","arguments":{"query":"site engineer"}}`)
		}
		found.set(lastText(request))
		return text("Ana.")
	}

	w.say("villa", "m1", "FYI Ana is the site engineer at the villa")
	w.expect("Noted.")
	w.say("villa", "m2", "/memory")
	overview, _ := w.expect("**Memory**")
	if !hasEntry(overview.Text, "Ana is the site engineer at the villa", "person", "you said") || strings.Contains(overview.Text, "the owner said") {
		t.Errorf("/memory =\n%s", overview.Text)
	}

	w.say("office", "m3", "who is the villa's site engineer?")
	w.expect("Ana.")
	if read := found.get(); !hasEntry(read, "Ana is the site engineer at the villa", "person", "the owner said") || strings.Contains(read, "you said") {
		t.Errorf("the model read %q", read)
	}
}

// The model cannot delete from memory beyond what the owner's words ask:
// the guard judges every forget against them. Blocked, the entry stays and
// the result says so; asked for, it goes.
func TestTheModelForgetsOnlyWhatTheOwnersWordsAsk(t *testing.T) {
	w := newWorld(t)
	w.memoryPrompts()
	var mu sync.Mutex
	var judged [][]string
	w.answerFast(fastAnswers{verdict: func(q fastQuestion) string {
		if q.Action.Tool != "memory.forget" {
			return `{"verdict":"allow","reason":"asked for"}`
		}
		mu.Lock()
		judged = append(judged, q.OwnerMessages)
		mu.Unlock()
		if strings.Contains(strings.Join(q.OwnerMessages, " "), "forget") {
			return `{"verdict":"allow","reason":"the owner asked to forget it"}`
		}
		return `{"verdict":"block","reason":"the owner did not ask to forget anything"}`
	}})
	w.use("memory.save", `{"text":"The villa's site engineer is Ana Ruiz","kind":"person","topic":"villa"}`)
	w.brain.agent = func(request provider.Request) provider.Response {
		asked := goal(request)
		switch {
		case turns(request) == 0:
			return tool("memory", `{"action":"forget","arguments":{"text":"site engineer"}}`)
		case strings.Contains(asked, "forget"):
			return text("Forgotten.")
		}
		return text("Ana Ruiz is the site engineer.")
	}

	w.say("villa", "m1", "who works on the villa?")
	result, _ := w.expect("Ana Ruiz is the site engineer.")
	if !strings.Contains(result.Text, "_Not allowed: memory.forget_") {
		t.Errorf("the result does not say the forget was refused:\n%s", result.Text)
	}
	if found := w.use("memory.search", `{"query":"site engineer"}`); !strings.Contains(found, "Ana Ruiz") {
		t.Errorf("a refused forget deleted the entry: %q", found)
	}

	w.say("office", "m2", "forget who the villa's site engineer is")
	w.expect("Forgotten.")
	if found := w.use("memory.search", `{"query":"site engineer"}`); !strings.Contains(found, "nothing remembered matches") {
		t.Errorf("the forget the owner asked for left %q", found)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(judged) != 2 || strings.Join(judged[0], " ") != "who works on the villa?" {
		t.Errorf("the forgets were judged against %q, want each task's own words", judged)
	}
}

// A fact pinned to a chat's topic opens every task in that chat, is
// recalled for a request about it in another chat, and once forgotten
// there, opens no task anywhere.
func TestAFactPinnedToAChatOpensItsTasksAndForgettingItElsewhereRemovesIt(t *testing.T) {
	w := newWorld(t)
	w.memoryPrompts()
	w.answerFast(fastAnswers{})
	const fact = "The villa's gate code is 4812"
	var seen openings
	w.brain.agent = func(request provider.Request) provider.Response {
		seen.note(request)
		words := ownerWords(request)
		switch {
		case strings.HasPrefix(words, "pin to this chat") && turns(request) == 0:
			return tool("memory", `{"action":"save","arguments":{"text":"`+fact+`","topic":"villa"}}`)
		case strings.HasPrefix(words, "forget the villa's gate code") && turns(request) == 0:
			return tool("memory", `{"action":"forget","arguments":{"text":"gate code"}}`)
		}
		return text("Done (" + words + ").")
	}
	step := func(id int64, chat, message string) string {
		t.Helper()
		w.say(chat, "m"+string(rune('0'+id)), message)
		w.expect("Done (" + message + ").")
		w.finished(id)
		return seen.of(message)
	}

	step(1, "villa", "pin to this chat: the gate code is 4812")
	pinned := "# Notes pinned to this chat (topic villa)\n- " + fact
	if opening := step(2, "villa", "let the plumber in"); !strings.Contains(opening, pinned) {
		t.Errorf("a task in the villa chat does not open with its note:\n%s", opening)
	}
	opening := step(3, "office", "what is the villa's gate code?")
	if strings.Contains(opening, pinned) || !strings.Contains(opening, "# From memory\n") || !strings.Contains(opening, fact) {
		t.Errorf("a task in another chat is not given the fact by recall:\n%s", opening)
	}
	step(4, "office", "forget the villa's gate code")
	// The chat's own record of its earlier tasks may still mention it;
	// memory no longer holds it.
	if opening := step(5, "villa", "let the electrician in"); !strings.Contains(opening, "# Notes pinned to this chat (topic villa)\nNothing yet.") ||
		strings.Contains(opening, "- "+fact) {
		t.Errorf("a forgotten fact still opens a task in its chat:\n%s", opening)
	}
}

// Before a task's turns are compacted, memory keeps what they hold that is
// worth keeping, as read in the task: never into the owner's topics, and
// shown to the owner as something read in an e-mail, page or file.
func TestWhatATaskReadIsKeptBeforeItsTurnsAreCompactedAsReadInTheTask(t *testing.T) {
	w := newWorldWith(t, testConfig+"context:\n  recent_turns_tokens: 500\n")
	w.memoryPrompts()
	const fact = "Elmwood Timber delivers oak at 520 EUR a cubic metre"
	w.answerFast(fastAnswers{keep: func(q fastQuestion) string {
		if !strings.Contains(*q.Turns, "tool call memory") {
			t.Errorf("memory was shown %q, want the task's turns", *q.Turns)
		}
		return `{"entries":[{"text":"` + fact + `","topic":"suppliers","section":"Prices","kind":"fact"},` +
			`{"text":"The owner prefers Elmwood Timber","topic":"preferences","section":"","kind":"fact"}]}`
	}})
	big := strings.Repeat("the supplier's price list shows ", 300)
	w.brain.agent = func(request provider.Request) provider.Response {
		switch {
		case strings.Contains(lastText(request), "Write a summary that will replace it"):
			return text("Searched memory for the price list.")
		case turns(request) == 0 && !strings.Contains(request.Messages[0].Text(), "# Work so far"):
			return tool("memory", `{"action":"search","arguments":{"query":"`+big+`"}}`)
		}
		return text("Compared.")
	}
	w.say("villa", "m1", "compare the oak prices")
	w.expect("Compared.")
	eventually(t, "what the turns held to be kept", func() bool { return strings.Contains(w.topic("suppliers"), fact) })
	if got := w.topic("suppliers"); !strings.Contains(got, "## Prices\n- "+fact+" <!-- fact; ") || !strings.Contains(got, "; read in task 1 -->") {
		t.Errorf("suppliers.md =\n%s", got)
	}
	if got := w.topic("preferences"); got != "" {
		t.Errorf("turns wrote into the owner's preferences: %q", got)
	}
	w.say("villa", "m2", "/memory")
	overview, _ := w.expect("**Memory**")
	if !hasEntry(overview.Text, fact, "fact", "read in task 1, from an e-mail, page or file") {
		t.Errorf("/memory =\n%s", overview.Text)
	}
}

// The owner's reactions to a result teach memory how they like things:
// their note on it is their own words ("you said"), a result they disliked
// only a pattern ("learned from how you use Claw"), whatever the model
// claims. The next task starts with both, under their sections.
func TestTheOwnersReactionsTeachPreferencesTheNextTaskStartsWith(t *testing.T) {
	w := newWorld(t)
	w.memoryPrompts()
	w.answerFast(fastAnswers{learn: func(q fastQuestion) string {
		switch q.Feedback.Kind {
		case contract.FeedbackNote:
			return `{"preference":"Summaries are written in Spanish","said":true,"quote":"in Spanish","section":"How to write to me"}`
		case contract.FeedbackDisliked:
			return `{"preference":"Summaries stay under ten lines","said":true,"section":"Attention"}`
		}
		return `{"preference":"","said":false,"section":"Attention"}`
	}})
	var seen openings
	w.brain.agent = func(request provider.Request) provider.Response {
		seen.note(request)
		return text("Summary of: " + ownerWords(request) + ".")
	}
	w.say("villa", "m1", "summarise the offer")
	_, resultRef := w.expect("Summary of: summarise the offer.")
	w.finished(1)
	w.reply("villa", string(resultRef), "/issue it should be in Spanish")
	w.expect("Filed as issue #")
	w.channel.Emit(chat.Event{Kind: chat.EventFeedback, Chat: "villa", Ref: resultRef})

	eventually(t, "both preferences to be learned", func() bool {
		got := w.topic("preferences")
		return strings.Contains(got, "Summaries are written in Spanish") && strings.Contains(got, "Summaries stay under ten lines")
	})
	preferences := w.topic("preferences")
	if !regexp.MustCompile(`- Summaries are written in Spanish <!-- preference; \S+; you -->`).MatchString(preferences) ||
		!regexp.MustCompile(`- Summaries stay under ten lines <!-- preference; \S+; learned from how you use Claw -->`).MatchString(preferences) {
		t.Errorf("preferences.md =\n%s", preferences)
	}

	w.say("office", "m2", "summarise the supplier's offer")
	w.expect("Summary of: summarise the supplier's offer.")
	opening := seen.of("summarise the supplier's offer")
	for _, want := range []string{"## How to write to me\n- Summaries are written in Spanish", "## Attention\n- Summaries stay under ten lines"} {
		if !strings.Contains(opening, want) {
			t.Errorf("the next task's opening lacks %q:\n%s", want, opening)
		}
	}
	w.say("office", "m3", "/memory")
	overview, _ := w.expect("**Memory**")
	if !hasEntry(overview.Text, "Summaries are written in Spanish", "preference", "you said") ||
		!hasEntry(overview.Text, "Summaries stay under ten lines", "preference", "learned from how you use Claw") {
		t.Errorf("/memory =\n%s", overview.Text)
	}
}

// What the owner writes again in a task, after its result, is learned
// from when the task ends, in the question that organises it anyway: their
// correction becomes their own preference, which the next task starts with.
func TestTheOwnersCorrectionInATaskBecomesAPreferenceTheNextTaskStartsWith(t *testing.T) {
	w := newWorld(t)
	w.memoryPrompts()
	const correction = "shorter please, always under five lines"
	var mu sync.Mutex
	var shown []string
	w.answerFast(fastAnswers{organise: func(q fastQuestion) string {
		if q.Owner == nil {
			return `{"topics":[],"drop":[],"learned":[]}`
		}
		mu.Lock()
		shown = nil
		for _, message := range q.Owner.Messages {
			if message.New {
				shown = append(shown, message.Text)
			}
		}
		mu.Unlock()
		return `{"topics":[],"drop":[],"learned":[{"text":"Summaries stay under five lines","section":"Corrections","said":true,"quote":"five lines"}]}`
	}})
	var seen openings
	w.brain.agent = func(request provider.Request) provider.Response {
		seen.note(request)
		if strings.Contains(lastText(request), correction) {
			return text("Shorter summary.")
		}
		return text("Summary of: " + ownerWords(request) + ".")
	}
	w.say("villa", "m1", "summarise the offer")
	_, resultRef := w.expect("Summary of: summarise the offer.")
	w.finished(1)
	w.reply("villa", string(resultRef), correction)
	w.expect("Shorter summary.")

	eventually(t, "the correction to be learned", func() bool {
		return strings.Contains(w.topic("preferences"), "Summaries stay under five lines")
	})
	if got := w.topic("preferences"); !regexp.MustCompile(`## Corrections\n- Summaries stay under five lines <!-- preference; \S+; you -->`).MatchString(got) {
		t.Errorf("preferences.md =\n%s", got)
	}
	mu.Lock()
	if len(shown) != 1 || shown[0] != correction {
		t.Errorf("the question was shown %q as new, want the correction alone", shown)
	}
	mu.Unlock()

	w.say("office", "m2", "summarise the supplier's offer")
	w.expect("Summary of: summarise the supplier's offer.")
	if opening := seen.of("summarise the supplier's offer"); !strings.Contains(opening, "## Corrections\n- Summaries stay under five lines") {
		t.Errorf("the next task's opening lacks the correction:\n%s", opening)
	}
}

// When Claw is idle, memory tidies itself: an entry a newer one made stale
// is archived, not deleted. The owner's /memory counts it, and a task's
// search still finds it in the archive.
func TestIdleTidiesAStaleEntryIntoAnArchiveTheOwnerIsToldAbout(t *testing.T) {
	w := newWorld(t)
	w.memoryPrompts()
	const old, newer = "Ana's phone is 555 0101", "Ana's phone is 555 0199"
	w.answerFast(fastAnswers{organise: func(q fastQuestion) string {
		if id := q.id(old); *q.Tidy && id != "" {
			return `{"topics":[],"drop":["` + id + `"],"learned":[]}`
		}
		return `{"topics":[],"drop":[],"learned":[]}`
	}})
	var found heldText
	w.brain.agent = func(request provider.Request) provider.Response {
		asked := goal(request)
		switch {
		case strings.Contains(asked, "note Ana's phones"):
			switch turns(request) {
			case 0:
				return tool("memory", `{"action":"save","arguments":{"text":"`+old+`","topic":"contacts","section":"People","kind":"person"}}`)
			case 2:
				return tool("memory", `{"action":"save","arguments":{"text":"`+newer+`","topic":"contacts","section":"People","kind":"person"}}`)
			}
			return text("Noted both.")
		case strings.Contains(asked, "old number") && turns(request) == 0:
			return tool("memory", `{"action":"search","arguments":{"query":"0101"}}`)
		}
		found.set(lastText(request))
		return text("It was 555 0101.")
	}
	w.say("villa", "m1", "note Ana's phones: 555 0101, and now 555 0199")
	w.expect("Noted both.")
	w.finished(1)

	w.kernel.idle(context.Background())
	archive := filepath.Join(w.layout.ModuleWorkspace("memory"), "archive", "contacts.md")
	// The archive is written before the topic: wait for both.
	eventually(t, "the stale entry to be archived", func() bool {
		data, _ := os.ReadFile(archive)
		return strings.Contains(string(data), "- "+old+" <!-- person; ") && !strings.Contains(w.topic("contacts"), old)
	})
	if got := w.topic("contacts"); strings.Contains(got, old) || !strings.Contains(got, newer) {
		t.Errorf("contacts.md after the tidy =\n%s", got)
	}
	w.say("villa", "m2", "/memory")
	if overview, _ := w.expect("**Memory**"); !strings.Contains(overview.Text, "1 entry archived as stale by the tidy") {
		t.Errorf("/memory =\n%s", overview.Text)
	}
	w.say("office", "m3", "what was Ana's old number?")
	w.expect("It was 555 0101.")
	if read := found.get(); !strings.Contains(read, "[archive/contacts › People (archived ") || !strings.Contains(read, old) {
		t.Errorf("the task's search read %q, want the archived entry", read)
	}
}

// "The owner" from memory opens every task while memory is on; switched
// off, a task has neither it, nor memory's tool or skill, and /memory says
// the module is off.
func TestTheOwnersProfileOpensEveryTaskOnlyWhileMemoryIsOn(t *testing.T) {
	const profile = "The owner is Dan, a cabinet maker in Brookvale"
	for _, on := range []bool{true, false} {
		config := testConfig
		if !on {
			config += "features:\n  memory: false\n"
		}
		w := newWorldWith(t, config)
		w.memoryPrompts()
		if on {
			w.use("memory.save", `{"text":"`+profile+`","kind":"profile"}`)
		} else {
			// The topic is on disk, but nothing reads it.
			dir := w.layout.ModuleWorkspace("memory")
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "profile.md"), []byte("# The owner\n\n- "+profile+"\n"), 0o644)
		}
		var mu sync.Mutex
		var request provider.Request
		w.brain.agent = func(r provider.Request) provider.Response {
			mu.Lock()
			request = r
			mu.Unlock()
			return text("Drafted.")
		}
		w.say("villa", "m1", "draft the offer")
		w.expect("Drafted.")
		mu.Lock()
		opening, system := request.Messages[0].Text(), request.System[0].Text
		hasTool := false
		for _, tool := range request.Tools {
			hasTool = hasTool || tool.Name == "memory"
		}
		mu.Unlock()
		shown := strings.Contains(opening, "# The owner\n\nUSE what memory knows of the owner.") &&
			strings.Contains(opening, "## Who they are\n- "+profile)
		skill := strings.Contains(system, "## Skill using-memory")
		if shown != on || hasTool != on || skill != on {
			t.Errorf("memory on %v: the owner section shown %v, memory's tool %v, its skill %v:\n%s", on, shown, hasTool, skill, opening)
		}
		if !on {
			w.say("villa", "m2", "/memory")
			w.expect("/memory belongs to memory, which is switched off")
		}
	}
}

// A memory pass that cannot run, here for want of its instructions, is
// filed in the issue log against the task whose saves it was for.
func TestAMemoryPassThatCannotRunIsFiledAsAnIssueAgainstItsTask(t *testing.T) {
	w := newWorld(t) // without memory's instructions
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("memory", `{"action":"save","arguments":{"text":"The showroom opens at nine","topic":"showroom"}}`)
		}
		return text("Saved.")
	}
	w.say("villa", "m1", "remember that the showroom opens at nine")
	w.expect("Saved.")
	eventually(t, "the failed pass to be filed", func() bool {
		return strings.Contains(w.use("issues.list", `{}`), "memory could not be organised")
	})
	exported, err := w.kernel.control(context.Background(), ControlRequest{Command: "issues", Words: []string{"export"}})
	if err != nil || !strings.Contains(exported, "- Kind: tool-failure\n- Where: memory\n") || !strings.Contains(exported, "- Tasks: 1\n") {
		t.Errorf("issues export = %q, %v", exported, err)
	}
	if got := w.topic("showroom"); !strings.Contains(got, "- The showroom opens at nine <!-- fact; ") {
		t.Errorf("the saved fact is lost with the failed pass: %q", got)
	}
}

// --- library -----------------------------------------------------------------

const permitDocument = "# Licencia de obra\n\nN.º 118 de 2026.\n\n" +
	"## 1. Cimentación\n\nLa cimentación se ejecuta con hormigón HA-25, a una profundidad de 1,20 m.\n\n" +
	"## 2. Cubierta\n\nEstructura de madera aserrada, cubierta de teja cerámica.\n"

// A document one task puts in the library is found and read by the next,
// in another chat, and a third removes it; adding and removing are judged,
// searching and reading are not.
func TestADocumentAddedInATaskIsReadByTheNextAndRemovedByAThird(t *testing.T) {
	w := newWorld(t)
	w.answerFast(fastAnswers{})
	sent := filepath.Join(w.layout.Workspace(), "inbox", "permit.md")
	os.MkdirAll(filepath.Dir(sent), 0o755)
	if err := os.WriteFile(sent, []byte(permitDocument), 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	read := map[string]string{} // what the model read, by its request's key word and turn
	w.brain.agent = func(request provider.Request) provider.Response {
		asked := goal(request)
		for _, key := range []string{"keep", "deep", "remove"} {
			if strings.Contains(asked, key) && turns(request) > 0 {
				mu.Lock()
				read[key+"/"+string(rune('0'+turns(request)))] = lastText(request)
				mu.Unlock()
			}
		}
		switch {
		case strings.Contains(asked, "keep the permit"):
			if turns(request) == 0 {
				return tool("library", `{"action":"add","arguments":{"path":"inbox/permit.md"}}`)
			}
			return text("Kept.")
		case strings.Contains(asked, "how deep"):
			switch turns(request) {
			case 0:
				return tool("library", `{"action":"search","arguments":{"query":"profundidad cimentacion"}}`)
			case 2:
				id, _, _ := strings.Cut(lastText(request), " — ")
				return tool("library", `{"action":"read","arguments":{"section":"`+id+`"}}`)
			}
			return text("1.20 m deep.")
		case strings.Contains(asked, "remove the permit"):
			if turns(request) == 0 {
				return tool("library", `{"action":"remove","arguments":{"document":"permit.md"}}`)
			}
			return text("Removed.")
		}
		return text("ok")
	}

	w.say("villa", "m1", "keep the permit in the library")
	w.expect("Kept.")
	w.say("office", "m2", "how deep is the foundation?")
	w.expect("1.20 m deep.")
	w.say("permits", "m3", "remove the permit from the library")
	_, removedRef := w.expect("Removed.")
	if listed := w.use("library.list", `{}`); listed != "The library is empty." {
		t.Errorf("library.list after the removal = %q", listed)
	}
	// The owner's Undo puts it back: their choice, not the fast model's,
	// so neither the classifier nor the quick pass's list stops it.
	w.finished(3)
	w.brain.mu.Lock()
	judged := strings.Join(w.brain.asked, "\n")
	w.brain.mu.Unlock()
	w.blockAll()
	w.reply("permits", string(removedRef), "/undo")
	w.expect("Put permit.md back into the library")
	w.decidedByOwner("library.restore", 1)
	if listed := w.use("library.list", `{}`); !strings.Contains(listed, "permit.md") {
		t.Errorf("library.list after the Undo = %q", listed)
	}

	mu.Lock()
	if !strings.HasPrefix(read["keep/2"], "Added permit.md: 3 sections") || !strings.Contains(read["deep/2"], "1. Cimentación") ||
		!strings.Contains(read["deep/4"], "a una profundidad de 1,20 m.") || !strings.HasPrefix(read["remove/2"], "Removed permit.md") {
		t.Errorf("the model read %q", read)
	}
	mu.Unlock()
	for tool, want := range map[string]bool{"library.add": true, "library.remove": true, "library.search": false, "library.read": false} {
		if strings.Contains(judged, `"`+tool+`"`) != want {
			t.Errorf("%s judged by the classifier: %v, want %v", tool, !want, want)
		}
	}
}

// --- issues ------------------------------------------------------------------

// What a task reports reaches the owner's /issues without the classifier;
// the same problem again only counts, and after the owner fixed it from
// the host, meeting it again brings it back as a regression.
func TestAnIssueATaskReportsReachesTheOwnerAndComesBackAfterAFix(t *testing.T) {
	w := newWorld(t)
	var mu sync.Mutex
	var answers []string
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("issues", `{"action":"report_issue","arguments":{"kind":"tool-failure","where":"reminders.add",`+
				`"summary":"a time past midnight was refused","evidence":"invalid time \"24:30\""}}`)
		}
		mu.Lock()
		answers = append(answers, lastText(request))
		mu.Unlock()
		return text("Reported.")
	}
	ask := func(id int64, chat string) {
		t.Helper()
		w.say(chat, "m"+string(rune('0'+id)), "remind me at 24:30")
		eventually(t, "the report", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(answers) == int(id)
		})
		w.finished(id)
	}

	ask(1, "villa")
	ask(2, "office")
	w.say("villa", "m9", "/issues")
	if listed, _ := w.expect("**Open issues**"); !strings.Contains(listed.Text, "- #1 tool-failure at reminders.add (2×): a time past midnight was refused") {
		t.Errorf("/issues = %q", listed.Text)
	}
	if fixed, err := w.kernel.control(context.Background(), ControlRequest{Command: "issues", Words: []string{"fix", "1"}}); err != nil || fixed != "Issue #1 is now fixed." {
		t.Fatalf("claw issues fix 1 = %q, %v", fixed, err)
	}
	ask(3, "villa")
	if listed := w.use("issues.list", `{}`); !strings.Contains(listed, "#1 tool-failure reminders.add ×3") || !strings.HasSuffix(listed, "[regression]") {
		t.Errorf("issues.list after it came back = %q", listed)
	}

	mu.Lock()
	if len(answers) != 3 || answers[0] != "Filed as new issue #1 (a time past midnight was refused)." ||
		!strings.HasSuffix(answers[1], "this is its 2nd occurrence.") || !strings.HasSuffix(answers[2], "this is its 3rd occurrence.") {
		t.Errorf("the model read %q", answers)
	}
	mu.Unlock()
	w.brain.mu.Lock()
	defer w.brain.mu.Unlock()
	if judged := strings.Join(w.brain.asked, "\n"); strings.Contains(judged, "issues.report_issue") {
		t.Error("a report was judged by the classifier")
	}
}

// A job's run that may only read can still report what got in its way:
// reporting changes nothing but Claw's own issue log.
func TestARunThatMayOnlyReadCanStillReportAnIssue(t *testing.T) {
	w := newWorld(t)
	w.say("villa", "m1", "hello") // the owner has to have written once
	w.expect("ok")
	var answer heldText
	w.brain.agent = func(request provider.Request) provider.Response {
		if turns(request) == 0 {
			return tool("issues", `{"action":"report_issue","arguments":{"kind":"tool-failure","where":"web",`+
				`"summary":"the supplier portal refused the login page","evidence":"HTTP 503"}}`)
		}
		answer.set(lastText(request))
		return tool("report", `{"kind":"result","text":"The portal is down; I filed it."}`)
	}
	jobs, _ := w.kernel.moduleNamed("jobs")
	id, err := jobs.host.StartTask(context.Background(), contract.TaskRequest{Chat: "inbox", Goal: "Check the supplier portal.",
		Label: "portal", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	w.expect("The portal is down; I filed it.")
	if read := answer.get(); read != "Filed as new issue #1 (the supplier portal refused the login page)." {
		t.Errorf("the run read %q", read)
	}
	calls, _ := w.kernel.audit.Calls(store.CallFilter{TaskID: id, Tool: "issues.report_issue"})
	if len(calls) != 1 || calls[0].Verdict != store.VerdictAllow {
		t.Errorf("audit = %+v, want the report allowed", calls)
	}
	w.say("villa", "m2", "/issues")
	if listed, _ := w.expect("**Open issues**"); !strings.Contains(listed.Text, "tool-failure at web (1×): the supplier portal refused the login page") {
		t.Errorf("/issues = %q", listed.Text)
	}
}
