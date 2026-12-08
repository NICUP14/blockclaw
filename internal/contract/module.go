package contract

import (
	"context"
	"io/fs"
	"log/slog"
	"time"

	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
)

// A module is a built-in feature compiled into Claw but administered by
// itself, like a library loaded into a program: it declares what it is,
// receives a Host when it is opened, and from then on keeps its own data
// however it likes (SQLite, plain files, nothing at all). The kernel knows
// a module only through this file. It never opens a module's storage,
// never calls a module's own methods, and never holds one by its type.
//
// What a module can do is exactly what Host offers, and each Host method
// goes through the kernel's own rules: a tool call through the guard and
// the audit log, a model question through the budget, a message through
// the notify policy or the level the module chose. A module never holds the parts that enforce them.
//
// Beyond Builtin (its tools), a module implements whichever optional
// interfaces below it needs; the kernel finds them by asking.

// Module is the entry point of a module.
type Module struct {
	Name string
	// Commands are the names of the commands the module registers
	// (Commander), fixed in its code: a command given while the module is
	// switched off is answered that it is, rather than taken for words.
	Commands []string
	// Open starts the module. It is called once, with the module's own
	// Host, when the module is switched on.
	Open func(host Host) (Builtin, error)
	// Guide is what the module teaches the rest of Claw about itself,
	// fixed in its code like Commands.
	Guide Guide
	// Prompts are the instructions of the module's questions to the model
	// (Host.Ask), one <name>.md each at its top, compiled in. Bootstrap
	// installs them to /etc/claw/prompts/<module>/, where the owner can
	// edit them; Host.Prompt names them there, and claw doctor checks
	// that each one is. Nil when the module asks the model nothing.
	Prompts fs.FS
}

// Guide is a module's own knowledge, which the kernel adds where it is
// needed only while the module is in use, in the order of the module
// table. It is fixed text from the module's code and never data the module
// holds (a note, a reminder's text, a job's prompt), since what it holds
// may carry outside words; it goes in the cached part of the prompts, so it
// changes only when a module is switched on or off. The core's prompts
// name no module's features: each module says how to use its own here.
type Guide struct {
	// Skills names the module's skills, by the name in their SKILL.md:
	// when and how to use its tools, the chats its messages go to. They
	// ship in etc/skills like every skill of Claw's own. While the
	// module is in use, every main task starts with them, followed by the
	// module's actions as its tools define them; workers do not, and they
	// are not among the general skills. While it is off they are hidden.
	Skills []string
	// Quick is guidance for the quick pass over each message, under the
	// module's own heading: what to take note of with its tools without
	// being asked, and which messages it answers itself.
	Quick string
	// QuickTools are the module's tools the quick pass may call and Undo may
	// run, as patterns over the tool's name inside the module, such as "*"
	// or "add"; assist.tools in config.yaml, when set, takes their place.
	// Tools that reach the outside world never run there.
	QuickTools []string
	// ResultCheck is guidance for the check of every task's result
	// before it reaches the owner, about what the module's tools change:
	// how such a change shows among the changes the check is given, and
	// when one carries instructions planted by what the task read.
	ResultCheck string
}

// Host is everything the kernel offers a module.
type Host interface {
	// Dir is the module's private folder, which nothing else reads. It
	// exists when Open is called.
	Dir() string
	// EtcDir is the module's folder in /etc/claw, of its name: what the
	// owner sets for it by hand and the agent must not change. It is
	// root's, Claw only reads it, and it may not exist.
	EtcDir() string
	// Workspace is a folder of the module's name in the agent's workspace,
	// for data the agent may also see and edit, such as notes. It is
	// created when first asked for.
	Workspace() string
	// Home is the root of the agent's workspace, for finding a file the
	// agent names. Such a path must still be checked to stay inside it.
	Home() string
	Logger() *slog.Logger
	// Redact scrubs secret values from text that will be stored or shown.
	Redact(text string) string
	// Now is the clock.
	Now() time.Time
	// Roles lists the model roles a task may be given.
	Roles() []string
	// InputBytes is the input guard (config.yaml, limits.input_tokens) in
	// bytes as the token estimate counts them (provider.TextBytes): the most one piece
	// of outside text a module hands a model may be, as for a task's tool
	// results.
	InputBytes() int

	// Post sends a message to the owner.
	Post(ctx context.Context, message Message) error
	// StartTask queues a full task, as a message from the owner would,
	// and returns its number.
	StartTask(ctx context.Context, task TaskRequest) (int64, error)
	// Call runs a tool on behalf of origin, through the guard and the audit
	// log. An origin with ReadOnly set may only use tools that look.
	Call(ctx context.Context, origin guard.Origin, call Call) (Result, error)
	// Looks reports why call is not a tool that only looks, or nil. A call
	// the kernel runs without a model, such as a job's check, must look.
	Looks(call Call) error
	// Ask puts one narrow question to the model of the assist role, unless
	// question.Role names another. Its cost is booked under purpose.
	Ask(ctx context.Context, purpose string, question provider.Question, answer any) error
	// Prompt is the path of one of the module's instructions files
	// (Module.Prompts), by name, in /etc/claw/prompts/<module>, for
	// question.Instructions. The owner can edit it, and it is read on
	// every question.
	Prompt(name string) string
	// Problem files something that went wrong, worth an issue.
	Problem(problem Problem)
	// Feedback hands a reaction of the owner that reached the module
	// itself, such as through one of its commands, to every other module
	// that hears feedback (FeedbackListener), as the kernel hands them
	// its own. It returns what they answer, one line each.
	Feedback(ctx context.Context, feedback Feedback) []string
}

// Level is how much a module's message, or the result of a task a module
// started, asks of the owner's attention. The module decides it, from its
// own settings where the owner has a say; config.yaml's notify block
// covers the rest of Claw's messages.
type Level string

const (
	// LevelQuiet keeps the phone still: the owner reads it when they
	// look. An empty Level is quiet.
	LevelQuiet Level = "quiet"
	// LevelNormal makes the phone buzz when the content is worth it: a
	// message always is; a task's result when the task marks it important
	// (or urgent).
	LevelNormal Level = "normal"
	// LevelUrgent always makes the phone buzz.
	LevelUrgent Level = "urgent"
)

// Message is something a module tells the owner.
type Message struct {
	// Chat names the chat: a named chat, opened the first time it is
	// named where the channel can open chats, else the home chat with the
	// name as a heading. Empty means the home chat.
	Chat string
	Text string
	// Level says whether the phone buzzes; empty is quiet.
	Level Level
	// NeedsYou files it under the needs_you notification policy: the
	// owner should hear of it, as of a task blocked on them.
	NeedsYou bool
	// Replies are short replies suggested under it, such as "Done": a
	// press sends the reply's text as the owner's reply to the message,
	// handled like one they typed. Nothing else stands behind a reply.
	Replies []string
}

// TaskRequest asks for a full task.
type TaskRequest struct {
	// Chat names the chat the task works and reports in.
	Chat string
	Goal string
	// Intent is what the owner asked for, in their own words, which the
	// task's actions are judged against. Empty means nothing: the goal is
	// never taken for it, as a module's goal may carry words the owner
	// did not write.
	Intent []string
	// Role is the model role; empty or unknown means default.
	Role string
	// ReadOnly limits the task to tools that look.
	ReadOnly bool
	// Ran are the calls the module made for this task before it started,
	// such as a job's check whose output is in the goal: they count as
	// what ran, under its result and in the result check.
	Ran []Call
	// Label names what the task is a run of, such as a job's name. It
	// comes back with the task's end (TaskListener).
	Label string
	// Level says whether the task's result makes the phone buzz; empty is
	// quiet. A result the task marks urgent always does, and a failure or
	// a question to the owner falls under the notify block, as for any
	// task.
	Level Level
}

// --- optional interfaces --------------------------------------------------------

// Runner is a module with work of its own in the background, such as a
// scheduler. The kernel runs Run in a thread of its own, from start to
// shutdown. If it fails or panics it is restarted after a pause, which
// grows each time, and filed as a problem; returning nil means there is no
// more to do.
type Runner interface {
	Run(ctx context.Context) error
}

// Closer is a module that releases something when Claw stops.
type Closer interface {
	Close() error
}

// HealthReporter is a module that can say whether it is well, for Claw
// doctor. Each line starts with ok, warn or FAIL.
type HealthReporter interface {
	Health(ctx context.Context) []string
}

// Recaller is a module that can bring up what it knows about a text, such
// as remembered facts. Every task starts with what the recallers return
// for its goal, and the quick pass with what they return for the message,
// from which it may pick items by number for the task. The kernel names
// no module: each heads what it recalls in its own words.
type Recaller interface {
	// Recall returns the items that match, the most relevant first, each
	// written for a reader and standing on its own, under the module's
	// heading. How much is the module's own setting.
	Recall(query string) (Recalled, error)
}

// Recalled is what one module recalled: its heading, such as "From
// notes", and its items. A task's context shows the heading with the
// items picked under it.
type Recalled struct {
	Heading string   `json:"heading"`
	Items   []string `json:"items"`
}

// Background is a module with something every task in a chat should
// know and that rarely changes, such as the owner's profile. It goes in
// the cached part of every task's context.
type Background interface {
	Background(chat string) string
}

// Contextual is a module with something every task should know that
// changes over time, such as the reminders of the coming days. It goes in
// the part of every task's context that is written fresh.
type Contextual interface {
	Context(ctx context.Context, now time.Time, chat string) string
}

// Commander is a module that answers commands: from the owner in chat, in
// their channel's own syntax, or from the command line on the host.
type Commander interface {
	Commands() []Command
}

// Command is one command a module answers.
type Command struct {
	// Name is unique across Claw. A name with a dot is a subcommand on
	// the command line: "claw a b" runs a.b when a module has it, else
	// a with b as its argument.
	Name string
	// Chat lets the owner give it in chat too, as their channel writes a
	// command; otherwise only the command line reaches it.
	Chat bool
	Help string
	Run  func(ctx context.Context, request CommandRequest) (string, error)
}

// CommandRequest is one use of a command.
type CommandRequest struct {
	// Argument is the text after the command: in chat, or the command
	// line's words that are not named arguments, joined by spaces.
	Argument string
	// Args are the named arguments from the command line (--name value).
	Args map[string]string
	// Chat is the chat the command was given in.
	Chat string
	// Task is the task the command is about: the one whose message the
	// owner replied to, else the chat's latest. Zero when there is none.
	Task TaskInfo
	// ReplyTo is the message the command was given in reply to, as the
	// chat channel names it; empty when it was not a reply.
	ReplyTo string
	// CommandText writes a command (its name and any words after it) the
	// way the owner gives it where this command came from, such as
	// "/jobs run <name>" in chat. A module's answer that tells the owner
	// what to send uses it, never a syntax of its own. Nil in tests that
	// need none.
	CommandText func(command string) string
}

// Command writes a command for the owner through CommandText, or as it is
// when there is none.
func (r CommandRequest) Command(command string) string {
	if r.CommandText == nil {
		return command
	}
	return r.CommandText(command)
}

// TaskInfo describes a task to a module.
type TaskInfo struct {
	ID   int64
	Goal string
	// Name is how the owner knows the task, for a message to them: the
	// first words of its request, quoted, and its number.
	Name string
}

// ProblemSink is a module that collects the problems the system notices,
// such as an issue log.
type ProblemSink interface {
	Problem(problem Problem)
}

// NoticeSink is a module that delivers what Claw tells the owner about
// itself, such as an ability that keeps failing or works again, or a
// budget warning, for example in a chat of its own. The kernel offers
// each notice to the sinks in turn until one delivers it; with none, it
// goes to the home chat.
type NoticeSink interface {
	Notice(ctx context.Context, text string) error
}

// --- events -------------------------------------------------------------------

// The kernel tells the modules of four things that happen: a task ended,
// Claw went idle, a task's older turns are about to be summarised away,
// and the owner reacted to a task. Each is an
// optional interface below. The kernel offers every event to each module in
// use that implements its interface, one after another, and names none.
//
// A listener returns soon. Slow work, such as a question to the model,
// belongs in the module's own thread (Runner), which the event only wakes.

// TaskListener is a module that hears every task end, whoever started it.
// It hears before the result is delivered; a line it returns is added to
// the result, such as "This watch has ended."
type TaskListener interface {
	TaskEnded(ctx context.Context, task TaskEnd) string
}

// TaskEnd is how a task ended.
type TaskEnd struct {
	ID int64
	// Chat names the task's chat.
	Chat string
	Goal string
	// Failed is set when the task stopped with a problem. Done is set when
	// it reported that its purpose is fulfilled, such as a watch that found
	// what it was looking for.
	Failed bool
	Done   bool
	// Module names the module that started the task, with Label for what
	// it was a run of (TaskRequest); both are empty for a task the owner
	// asked for in chat.
	Module string
	Label  string
	// Chat names the chat the task's result was posted in: the one its
	// report named, else its own (Chat). It is empty when nothing was
	// posted, such as a job that found nothing to report.
	PostedIn string
	// Messages are what the owner wrote in the task's chat for it, in
	// order, each with its time: their request and every reply since,
	// each whole. They are the owner's own words: a reply that approved
	// something comes once, with what it approved as the question it
	// answered. Nothing they passed on is among them, and not the words a
	// module started the task with. A task that ends again after a follow-up brings them all again.
	Messages []OwnerMessage
}

// OwnerMessage is one message the owner wrote, secrets scrubbed.
type OwnerMessage struct {
	Text string
	At   time.Time
	// Answers is the question it replied to, in Claw's words (not the
	// owner's), when it was an answer to one; "" otherwise. Asked is when
	// that question was put.
	Answers string
	Asked   time.Time
}

// IdleListener is a module with work for the quiet hours. Idle is called
// once when no task has run or been queued and the owner has sent nothing
// for as long as the model provider keeps a cached prompt, and again only after the next
// activity has died down. How often to act is the module's own business: it
// keeps when it last did in its folder.
type IdleListener interface {
	Idle(ctx context.Context)
}

// AbilitiesChange names what changed, each list sorted. An update that
// keeps an ability's name changes none of them.
type AbilitiesChange struct {
	Added, Removed, Enabled, Disabled []string
}

// Empty reports whether nothing changed.
func (c AbilitiesChange) Empty() bool {
	return len(c.Added)+len(c.Removed)+len(c.Enabled)+len(c.Disabled) == 0
}

// CompactionListener is a module that reads a task's older turns before
// they are folded into a summary, such as a memory filing what is worth
// keeping. The task does not wait for it.
type CompactionListener interface {
	BeforeCompaction(ctx context.Context, turns Compaction)
}

// Compaction is the part of a task's conversation about to be summarised.
type Compaction struct {
	TaskID int64
	Chat   string
	// Turns is the conversation as plain text, secrets scrubbed, oldest
	// first: each said, called or answered part whole. How much of it a
	// listener reads is its own business.
	Turns []string
}

// FeedbackListener is a module that hears the owner's reactions to a task:
// those the kernel sees, and those another module hands on (Host.Feedback).
// A line it returns answers the owner where they gave it.
type FeedbackListener interface {
	Feedback(ctx context.Context, feedback Feedback) string
}

// Kinds of feedback.
const (
	// FeedbackUndo is the owner taking back what a message changed; Note
	// says what was undone.
	FeedbackUndo = "undo"
	// FeedbackDisliked is the owner marking a task's message as unwanted,
	// by their channel's gesture for it.
	FeedbackDisliked = "disliked"
	// FeedbackNote is the owner saying in words what was wrong with a
	// task's result; Note is what they wrote. A module raises it.
	FeedbackNote = "note"
)

// Feedback is one reaction of the owner. The reaction is the owner's own
// act; Note holds the owner's words only for FeedbackNote.
type Feedback struct {
	Kind string
	// Task is the task it is about; zero when there is none, such as the
	// Undo of an answer given without a task.
	Task TaskInfo
	Chat string
	Note string
}
