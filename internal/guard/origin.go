package guard

import (
	"context"
	"slices"
	"strings"
)

// Origin says on whose behalf an action is taken. The loop attaches it to
// the context of every tool call, and the guard, the audit log and the
// built-in abilities read it from there.
type Origin struct {
	TaskID   int64
	WorkerID int64 // 0 for the lead task
	ChatID   int64
	// Chat is the name of the task's chat.
	Chat string
	// Intent holds the owner's own words for the task: their messages, and
	// their replies to what Claw asked them. Nothing else ever counts
	// as intent. A worker carries its parent's intent, never the brief the
	// lead wrote for it, so a lead cannot approve its own actions by
	// putting them in a brief.
	Intent []string
	// Answers holds, at the index of a message of Intent that answered a
	// question of Claw's, that question, in Claw's words: shown beside
	// the answer, never counted as the owner's. It may be shorter than
	// Intent.
	Answers []string
	// Approvals are the owner's answers to what Claw asked them, one for
	// each thing asked about, each with what it may cover; how far a
	// reply approves it is the classifier's to read. Only the loop adds
	// one, from the owner's own reply; a worker carries its parent's.
	Approvals []Approval
	// ReadOnly limits the task to read-class tools (a job with mode: read).
	ReadOnly bool
	// Module names the module that started the task, if one did, and
	// Label what the task is a run of, as the module named it, such as a
	// job's name. A module reads them to know a call comes from its own
	// work.
	Module, Label string
	// OwnerDecided marks calls the owner decided on themselves, outside any
	// task: the reverse calls of an Undo they sent (/undo, or "Handle as
	// task", which takes a quick answer's changes back), which the kernel
	// took from what a tool said undoes its change. No classifier judges
	// them; a rule's block and a secret's checks still apply. Only the
	// kernel sets it, never for calls the agent wrote.
	OwnerDecided bool
}

// AddMessage appends one message of the owner's, with the question of
// Claw's it answers, or "".
func (o *Origin) AddMessage(text, answers string) {
	if answers != "" {
		o.Answers = append(o.Answers, make([]string, max(0, len(o.Intent)-len(o.Answers)))...)
		o.Answers = append(o.Answers, answers)
	}
	o.Intent = append(o.Intent, text)
}

// OwnerWrote begins the line of the owner's own words in a message that
// came with context lines, such as the replies Claw suggested under the
// message it answers: the lines before it are Claw's, each on one line,
// and only what follows it is the owner's.
const OwnerWrote = "The owner wrote: "

// OwnersPart is what of a message the owner wrote: what follows the first
// line that begins OwnerWrote, or the whole text when it came without
// context. Only that part can back an allow.
func OwnersPart(text string) string {
	if _, words, found := strings.Cut(text, "\n"+OwnerWrote); found {
		return words
	}
	return text
}

// Approval is the owner's answer to something Claw asked them: what they
// were asked, their reply as one of their messages is written (with the
// replies Claw suggested, when it did), and the calls it may cover.
type Approval struct {
	Asked  string
	Reply  string
	Covers Cover
}

// Cover is what calls an approval covers. One of its fields is set; an
// approval with none covers nothing.
type Cover struct {
	// Any is an answer to Claw's own question: it covers any call, as a
	// message of the owner's does.
	Any bool `json:"any,omitempty"`
	// Call is the one call approved, as Guard.Quote writes it: only a
	// call quoted the same is covered.
	Call string `json:"call,omitempty"`
	// Tools are the tools of the calls blocked under a plan: only a call
	// of one of them, or of a tool the plan names, is covered
	// (Approval.CoversCall).
	Tools []string `json:"tools,omitempty"`
}

// Covers reports whether the cover takes in a call of tool, quoted as
// Guard.Quote writes it.
func (c Cover) Covers(tool, quoted string) bool {
	switch {
	case c.Any:
		return true
	case c.Call != "":
		return c.Call == quoted
	}
	return slices.Contains(c.Tools, tool)
}

// CoversCall reports whether the approval covers a call: what its Cover
// covers, and, for an approval of a plan or one of its requests (Tools),
// also a call of a tool the plan names, the owner having read it there.
func (a Approval) CoversCall(tool, quoted string) bool {
	return a.Covers.Covers(tool, quoted) || len(a.Covers.Tools) > 0 && namesTool(a.Asked, tool)
}

// namesTool reports whether text names tool as a whole name: not as part
// of a longer one, such as a path or another tool's name.
func namesTool(text, tool string) bool {
	inName := func(r byte) bool {
		return r == '_' || r == '-' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
	}
	for start := 0; tool != ""; {
		at := strings.Index(text[start:], tool)
		if at < 0 {
			return false
		}
		at += start
		end := at + len(tool)
		// A name may end a sentence: a dot after it is not part of it
		// when nothing of a name follows the dot.
		after := end < len(text) && inName(text[end]) && !(text[end] == '.' && (end+1 == len(text) || !inName(text[end+1])))
		if (at == 0 || !inName(text[at-1])) && !after {
			return true
		}
		start = at + 1
	}
	return false
}

type originKey struct{}

// WithOrigin returns a context that carries the origin.
func WithOrigin(ctx context.Context, origin Origin) context.Context {
	return context.WithValue(ctx, originKey{}, origin)
}

// OriginFrom returns the origin carried by the context. Outside a task, for
// example a call made from the command line, it returns the zero Origin.
func OriginFrom(ctx context.Context) Origin {
	origin, _ := ctx.Value(originKey{}).(Origin)
	return origin
}

type wordsKey struct{}

// WithWords returns a context that carries the agent's words for the calls
// made under it: the text its model wrote in the turn with them. The loop
// sets them for each turn, a worker's to its own; the classifier reads
// them as an explanation, never as permission.
func WithWords(ctx context.Context, words string) context.Context {
	return context.WithValue(ctx, wordsKey{}, words)
}

// WordsFrom returns the agent's words carried by the context, or "".
func WordsFrom(ctx context.Context) string {
	words, _ := ctx.Value(wordsKey{}).(string)
	return words
}
