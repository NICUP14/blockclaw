package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// TaskStatus is where a task is in its life.
type TaskStatus string

const (
	TaskQueued  TaskStatus = "queued"  // waiting for a free slot
	TaskRunning TaskStatus = "running" // the loop is working on it
	TaskWaiting TaskStatus = "waiting" // blocked on an answer from the owner
	TaskDone    TaskStatus = "done"
	TaskFailed  TaskStatus = "failed"
	TaskStopped TaskStatus = "stopped" // cancelled with /stop
)

// Finished reports whether the task will not run again on its own.
func (s TaskStatus) Finished() bool {
	return s == TaskDone || s == TaskFailed || s == TaskStopped
}

// Task kinds.
const (
	KindChat = "chat" // started by a message from the owner
	// KindModule is a task a module started. It is stored as "job", its
	// name from when only the scheduler started tasks.
	KindModule = "job"
)

// Task is one goal, run to completion in its own context.
type Task struct {
	ID     int64
	ChatID int64
	Kind   string
	// Module names the module that started the task, for work that did not
	// come from the owner; Label is what it is a run of, such as a job's
	// name (stored in the column job).
	Module   string
	Label    string
	ReadOnly bool // limited to read-class tools
	// Level is how much the result of a module's task asks of the owner's
	// attention (contract.Level); empty for the owner's own tasks.
	Level string
	// Continues is the earlier task this one continues, 0 for none: the
	// owner started it by replying to a message of that task after its
	// context had gone cold.
	Continues int64
	Goal      string
	Status    TaskStatus
	Role      string
	Tokens    int64
	CostUSD   float64
	Steps     int

	StatusRef string // the status message the kernel keeps editing
	ResultRef string // the message that carried the result

	Result  string
	Summary string // one paragraph written back to the chat
	Error   string

	Created  time.Time
	Started  time.Time
	Finished time.Time
}

const taskColumns = `id, space_id, kind, module, job, read_only, level, continues, goal, status, role, tokens,
	cost_usd, steps, status_ref, result_ref, result, summary, error, created, started, finished`

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var readOnly int
	var created, started, finished int64
	err := row.Scan(&t.ID, &t.ChatID, &t.Kind, &t.Module, &t.Label, &readOnly, &t.Level, &t.Continues, &t.Goal, &t.Status, &t.Role,
		&t.Tokens, &t.CostUSD, &t.Steps, &t.StatusRef, &t.ResultRef, &t.Result,
		&t.Summary, &t.Error, &created, &started, &finished)
	t.ReadOnly = readOnly != 0
	t.Created, t.Started, t.Finished = fromUnix(created), fromUnix(started), fromUnix(finished)
	return t, notFound(err)
}

// CreateTask stores a new task and returns it with its id filled in.
func (c *Core) CreateTask(t Task) (Task, error) {
	return c.CreateTaskWith(t, nil, nil)
}

// CreateTaskWith stores a new task together with what it must have before
// it can run: its intent lines, and the values keys returns for its id
// (saved as Set would; keys may be nil). All of it is written or none, so
// a queued task is never seen without the owner's words: the engine's
// start picks up every queued task it finds.
func (c *Core) CreateTaskWith(t Task, intent []IntentLine, keys func(id int64) map[string]string) (Task, error) {
	if t.Created.IsZero() {
		t.Created = time.Now()
	}
	if t.Status == "" {
		t.Status = TaskQueued
	}
	err := c.inTx(func(tx *sql.Tx) error {
		result, err := tx.Exec(`INSERT INTO tasks (space_id, kind, module, job, read_only, level, continues, goal, status, role, created)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			t.ChatID, t.Kind, t.Module, t.Label, boolToInt(t.ReadOnly), t.Level, t.Continues, t.Goal, t.Status, t.Role,
			toUnix(t.Created))
		if err != nil {
			return err
		}
		if t.ID, err = result.LastInsertId(); err != nil {
			return err
		}
		for _, line := range intent {
			if err := addIntent(tx, t.ID, line); err != nil {
				return err
			}
		}
		if keys == nil {
			return nil
		}
		for key, value := range keys(t.ID) {
			if err := set(tx, key, value); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

// SaveTask writes every mutable field of a task back.
func (c *Core) SaveTask(t Task) error {
	_, err := c.db.Exec(`UPDATE tasks SET status = ?, role = ?, tokens = ?, cost_usd = ?,
		steps = ?, status_ref = ?, result_ref = ?, result = ?, summary = ?, error = ?, started = ?, finished = ?
		WHERE id = ?`,
		t.Status, t.Role, t.Tokens, t.CostUSD, t.Steps, t.StatusRef, t.ResultRef,
		t.Result, t.Summary, t.Error, toUnix(t.Started), toUnix(t.Finished), t.ID)
	return err
}

// SetGoal changes what a task is for, such as when the owner says what
// to do with files they sent without a word.
func (c *Core) SetGoal(id int64, goal string) error {
	_, err := c.db.Exec(`UPDATE tasks SET goal = ? WHERE id = ?`, goal, id)
	return err
}

// ReopenTask queues a finished task again, for a follow-up. It reports
// false, and changes nothing, when the task is not finished: another
// follow-up reopened it first, and it is queued or running already.
func (c *Core) ReopenTask(id int64) (bool, error) {
	result, err := c.db.Exec(`UPDATE tasks SET status = ?, finished = 0, error = ''
		WHERE id = ? AND status IN (?, ?, ?)`, TaskQueued, id, TaskDone, TaskFailed, TaskStopped)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

// Task returns one task by id.
func (c *Core) Task(id int64) (Task, error) {
	return scanTask(c.db.QueryRow("SELECT "+taskColumns+" FROM tasks WHERE id = ?", id))
}

// TasksWithStatus lists tasks in any of the given states, oldest first.
func (c *Core) TasksWithStatus(statuses ...TaskStatus) ([]Task, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	args := make([]any, len(statuses))
	for i, s := range statuses {
		args[i] = s
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",")
	rows, err := c.db.Query("SELECT "+taskColumns+" FROM tasks WHERE status IN ("+placeholders+") ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanTask)
}

// TasksSince lists tasks created at or after the given time, newest first,
// at most limit of them (0 means no limit).
func (c *Core) TasksSince(since time.Time, limit int) ([]Task, error) {
	query := "SELECT " + taskColumns + " FROM tasks WHERE created >= ? ORDER BY id DESC"
	args := []any{toUnix(since)}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := c.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanTask)
}

// LastFinishedTask returns the most recently finished task of a chat.
func (c *Core) LastFinishedTask(chatID int64) (Task, error) {
	return scanTask(c.db.QueryRow("SELECT "+taskColumns+` FROM tasks
		WHERE space_id = ? AND finished > 0 ORDER BY finished DESC, id DESC LIMIT 1`, chatID))
}

// --- context transcript ----------------------------------------------------

// AppendMessages adds messages to the end of a task's stored context.
// All of them are written or none, which is what makes a step atomic.
func (c *Core) AppendMessages(taskID int64, messages []json.RawMessage) error {
	if len(messages) == 0 {
		return nil
	}
	return c.inTx(func(tx *sql.Tx) error {
		var next int
		if err := tx.QueryRow("SELECT COALESCE(MAX(seq) + 1, 0) FROM task_messages WHERE task_id = ?", taskID).Scan(&next); err != nil {
			return err
		}
		for i, message := range messages {
			if _, err := tx.Exec("INSERT INTO task_messages (task_id, seq, message) VALUES (?, ?, ?)", taskID, next+i, string(message)); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReplaceMessages swaps a task's whole stored context, used after trimming.
func (c *Core) ReplaceMessages(taskID int64, messages []json.RawMessage) error {
	return c.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM task_messages WHERE task_id = ?", taskID); err != nil {
			return err
		}
		for i, message := range messages {
			if _, err := tx.Exec("INSERT INTO task_messages (task_id, seq, message) VALUES (?, ?, ?)", taskID, i, string(message)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Messages returns a task's stored context in order.
func (c *Core) Messages(taskID int64) ([]json.RawMessage, error) {
	rows, err := c.db.Query("SELECT message FROM task_messages WHERE task_id = ? ORDER BY seq", taskID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (json.RawMessage, error) {
		var message string
		err := row.Scan(&message)
		return json.RawMessage(message), err
	})
}

// --- intent ----------------------------------------------------------------

// Kinds of intent line: who put the owner's words into it.
const (
	// IntentMessage is a message the owner wrote in the task's chat.
	IntentMessage = "message"
	// IntentRequest is the owner's words a module passed on when it
	// started the task, such as a job's request, written another time.
	IntentRequest = "request"
	// IntentApproval is the owner's yes to something Claw asked them,
	// recorded by Claw: their reply (Text), what they were shown
	// (Answers) and what it covers (Covers). Lines of the kind "record",
	// Claw's sentences of approvals from before there were these, are
	// ignored.
	IntentApproval = "approval"
)

// IntentLine is one line of what the owner asked for in a task.
type IntentLine struct {
	Text string
	Kind string
	At   time.Time
	// Answers is the question the line answers, in Claw's words, when
	// the owner wrote it in reply to one; "" otherwise. Asked is when that
	// question was put.
	Answers string
	Asked   time.Time
	// Covers is what an approval covers, as the loop wrote it; "" for
	// any other line.
	Covers string
}

// AddIntent records something the owner wrote for this task.
func (c *Core) AddIntent(taskID int64, line IntentLine) error {
	return addIntent(c.db, taskID, line)
}

func addIntent(db execer, taskID int64, line IntentLine) error {
	_, err := db.Exec(`INSERT INTO task_intent (task_id, seq, text, kind, at, answers, asked, covers)
		SELECT ?, COALESCE(MAX(seq) + 1, 0), ?, ?, ?, ?, ?, ? FROM task_intent WHERE task_id = ?`,
		taskID, line.Text, line.Kind, toUnix(line.At), line.Answers, toUnix(line.Asked), line.Covers, taskID)
	return err
}

// MarkAnswer notes that the owner's latest message of this text in a task
// answered question, asked at asked.
func (c *Core) MarkAnswer(taskID int64, text, question string, asked time.Time) error {
	_, err := c.db.Exec(`UPDATE task_intent SET answers = ?, asked = ? WHERE task_id = ? AND seq =
		(SELECT MAX(seq) FROM task_intent WHERE task_id = ? AND text = ? AND kind = ?)`,
		question, toUnix(asked), taskID, taskID, text, IntentMessage)
	return err
}

// Approve records the approvals one reply of the owner's gave, in place
// of the reply as a message: the owner's latest message of this text in
// the task goes, and each approval takes its time and when it was asked.
// All of it is written or none.
func (c *Core) Approve(taskID int64, reply string, approvals []IntentLine) error {
	return c.inTx(func(tx *sql.Tx) error {
		var seq, at, asked int64
		err := tx.QueryRow(`SELECT seq, at, asked FROM task_intent WHERE task_id = ? AND seq =
			(SELECT MAX(seq) FROM task_intent WHERE task_id = ? AND text = ? AND kind = ?)`,
			taskID, taskID, reply, IntentMessage).Scan(&seq, &at, &asked)
		found := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if found {
			if _, err := tx.Exec("DELETE FROM task_intent WHERE task_id = ? AND seq = ?", taskID, seq); err != nil {
				return err
			}
		}
		for _, line := range approvals {
			if found {
				line.At, line.Asked = fromUnix(at), fromUnix(asked)
			}
			if err := addIntent(tx, taskID, line); err != nil {
				return err
			}
		}
		return nil
	})
}

// Intent returns the owner's messages for a task, in order: every line
// but their approvals and Claw's old records.
func (c *Core) Intent(taskID int64) ([]string, error) {
	lines, err := c.IntentLines(taskID)
	var texts []string
	for _, line := range lines {
		if line.Message() {
			texts = append(texts, line.Text)
		}
	}
	return texts, err
}

// Message reports whether the line is one of the owner's messages for the
// task: neither an approval nor one of Claw's old records.
func (line IntentLine) Message() bool {
	return line.Kind != IntentApproval && line.Kind != intentRecord
}

// intentRecord is the kind of Claw's sentence records of approvals from
// before approvals had lines of their own: ignored.
const intentRecord = "record"

// IntentLines returns every line of a task's intent, in order, with its
// kind and time.
func (c *Core) IntentLines(taskID int64) ([]IntentLine, error) {
	rows, err := c.db.Query("SELECT text, kind, at, answers, asked, covers FROM task_intent WHERE task_id = ? ORDER BY seq", taskID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (IntentLine, error) {
		var line IntentLine
		var at, asked int64
		err := row.Scan(&line.Text, &line.Kind, &at, &line.Answers, &asked, &line.Covers)
		line.At, line.Asked = fromUnix(at), fromUnix(asked)
		return line, err
	})
}

// --- inbox -----------------------------------------------------------------

// InboxMessage is a message the owner sent to a task while it was working,
// not yet taken into the task's context.
type InboxMessage struct {
	ID     int64
	TaskID int64
	Text   string
	// Untrusted marks content the owner passed on rather than wrote.
	Untrusted bool
}

// AddInbox keeps a message for a task and returns its id.
func (c *Core) AddInbox(taskID int64, text string, untrusted bool) (int64, error) {
	result, err := c.db.Exec("INSERT INTO task_inbox (task_id, text, untrusted) VALUES (?, ?, ?)", taskID, text, boolToInt(untrusted))
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// Inbox returns a task's waiting messages, oldest first.
func (c *Core) Inbox(taskID int64) ([]InboxMessage, error) {
	rows, err := c.db.Query("SELECT id, task_id, text, untrusted FROM task_inbox WHERE task_id = ? ORDER BY id", taskID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (InboxMessage, error) {
		var m InboxMessage
		var untrusted int
		err := row.Scan(&m.ID, &m.TaskID, &m.Text, &untrusted)
		m.Untrusted = untrusted != 0
		return m, err
	})
}

// RemoveInbox deletes messages once their task has them for good.
func (c *Core) RemoveInbox(ids ...int64) error {
	return c.inTx(func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.Exec("DELETE FROM task_inbox WHERE id = ?", id); err != nil {
				return err
			}
		}
		return nil
	})
}

// TasksWithInbox lists the tasks that have waiting messages.
func (c *Core) TasksWithInbox() ([]int64, error) {
	rows, err := c.db.Query("SELECT DISTINCT task_id FROM task_inbox ORDER BY task_id")
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (int64, error) {
		var id int64
		err := row.Scan(&id)
		return id, err
	})
}

// --- workers ---------------------------------------------------------------

// Worker states.
const (
	WorkerWaiting = "waiting"
	WorkerRunning = "running"
	WorkerDone    = "done"
	WorkerFailed  = "failed"
)

// Worker is a sub-agent owned by a task. Only its brief, state and finding
// are kept; its individual steps are not.
type Worker struct {
	ID       int64
	TaskID   int64
	Brief    string
	State    string
	Finding  string
	Tokens   int64
	Created  time.Time
	Finished time.Time
}

func scanWorker(row interface{ Scan(...any) error }) (Worker, error) {
	var w Worker
	var created, finished int64
	err := row.Scan(&w.ID, &w.TaskID, &w.Brief, &w.State, &w.Finding, &w.Tokens, &created, &finished)
	w.Created, w.Finished = fromUnix(created), fromUnix(finished)
	return w, notFound(err)
}

// CreateWorker records a new worker in the waiting state.
func (c *Core) CreateWorker(taskID int64, brief string) (Worker, error) {
	w := Worker{TaskID: taskID, Brief: brief, State: WorkerWaiting, Created: time.Now()}
	result, err := c.db.Exec("INSERT INTO workers (task_id, brief, state, created) VALUES (?, ?, ?, ?)",
		w.TaskID, w.Brief, w.State, toUnix(w.Created))
	if err != nil {
		return Worker{}, err
	}
	w.ID, err = result.LastInsertId()
	return w, err
}

// SaveWorker writes a worker's state, finding and counters back.
func (c *Core) SaveWorker(w Worker) error {
	_, err := c.db.Exec("UPDATE workers SET state = ?, finding = ?, tokens = ?, finished = ? WHERE id = ?",
		w.State, w.Finding, w.Tokens, toUnix(w.Finished), w.ID)
	return err
}

// Workers lists a task's workers, oldest first.
func (c *Core) Workers(taskID int64) ([]Worker, error) {
	rows, err := c.db.Query(`SELECT id, task_id, brief, state, finding, tokens, created, finished
		FROM workers WHERE task_id = ? ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanWorker)
}

// --- message refs and actions ----------------------------------------------

// Kinds of message a ref can point at.
const (
	RefStatus   = "status"
	RefResult   = "result"
	RefQuestion = "question"
	RefReport   = "report"
)

// PutRef remembers which task a channel message belongs to.
func (c *Core) PutRef(channel, ref string, taskID int64, kind string) error {
	_, err := c.db.Exec(`INSERT INTO message_refs (channel, ref, task_id, kind) VALUES (?, ?, ?, ?)
		ON CONFLICT (channel, ref) DO UPDATE SET task_id = excluded.task_id, kind = excluded.kind`,
		channel, ref, taskID, kind)
	return err
}

// TaskForRef finds the task a channel message belongs to.
func (c *Core) TaskForRef(channel, ref string) (taskID int64, kind string, err error) {
	err = c.db.QueryRow("SELECT task_id, kind FROM message_refs WHERE channel = ? AND ref = ?", channel, ref).Scan(&taskID, &kind)
	return taskID, kind, notFound(err)
}

// ToolCall is a tool call written down to be run later: to reverse what an
// earlier call changed, or as a scheduled job's check.
type ToolCall struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
}

// toolCallYAML is how a ToolCall looks in a YAML file such as a job:
// its arguments as an ordinary mapping rather than JSON text.
type toolCallYAML struct {
	Tool string         `yaml:"tool"`
	Args map[string]any `yaml:"args,omitempty"`
}

// MarshalYAML writes the arguments as a mapping.
func (c ToolCall) MarshalYAML() (any, error) {
	out := toolCallYAML{Tool: c.Tool}
	if len(c.Args) > 0 {
		if err := json.Unmarshal(c.Args, &out.Args); err != nil {
			return nil, fmt.Errorf("the arguments of %s are not a JSON object: %w", c.Tool, err)
		}
	}
	return out, nil
}

// UnmarshalYAML reads the arguments from a mapping.
func (c *ToolCall) UnmarshalYAML(node *yaml.Node) error {
	var in toolCallYAML
	if err := node.Decode(&in); err != nil {
		return err
	}
	c.Tool, c.Args = in.Tool, nil
	if len(in.Args) > 0 {
		encoded, err := json.Marshal(in.Args)
		if err != nil {
			return fmt.Errorf("line %d: the arguments of %s: %w", node.Line, in.Tool, err)
		}
		c.Args = encoded
	}
	return nil
}

// Reply is one reply suggested under a message: Label is what the owner
// sees, Text what pressing it sends. They are the same except for
// Claw's own commands ("Undo" sends "/undo"), whose press is the
// command named by Command.
type Reply struct {
	Label   string `json:"label"`
	Text    string `json:"text"`
	Command string `json:"command,omitempty"`
}

// Offer is the replies suggested under one message. Nothing stands behind
// a reply but its text; Reverse and Request are what Claw's own
// commands act on. The chat layer decides which offer a message answers
// and when one closes; the store only keeps them.
type Offer struct {
	ID     string
	ChatID int64
	// Ref is the message the replies are under.
	Ref    string
	TaskID int64
	// Text is the message as the owner saw it, before any secret in it was
	// filled in.
	Text    string
	Replies []Reply
	// Question marks the offer under a question a task asked.
	Question bool
	// Reverse undoes what the message's sender changed, newest change
	// first: what /undo runs.
	Reverse []ToolCall
	// Request is Claw's copy of what the owner typed, which /task starts
	// a task with.
	Request string
	// Words is the owner's words alone, without the context lines Request
	// holds before them.
	Words   string
	Created time.Time
	// Closed is set once the offer no longer stands for its chat's
	// messages, such as once it was answered.
	Closed time.Time
}

// PutOffer stores the replies offered under a message.
func (c *Core) PutOffer(o Offer) error {
	replies, err := json.Marshal(o.Replies)
	if err != nil {
		return err
	}
	reverse := ""
	if len(o.Reverse) > 0 {
		encoded, err := json.Marshal(o.Reverse)
		if err != nil {
			return err
		}
		reverse = string(encoded)
	}
	_, err = c.db.Exec(`INSERT INTO offers (id, space_id, ref, task_id, text, replies, question, reverse, request, words, created)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ID, o.ChatID, o.Ref, o.TaskID, o.Text, string(replies), boolToInt(o.Question), reverse, o.Request, o.Words, toUnix(time.Now()))
	return err
}

const offerColumns = "id, space_id, ref, task_id, text, replies, question, reverse, request, words, created, closed"

// Offer returns an offer by its id.
func (c *Core) Offer(id string) (Offer, error) {
	return scanOffer(c.db.QueryRow("SELECT "+offerColumns+" FROM offers WHERE id = ?", id))
}

// OfferAt returns the offer under a message of a chat, open or closed.
func (c *Core) OfferAt(chatID int64, ref string) (Offer, error) {
	return scanOffer(c.db.QueryRow("SELECT "+offerColumns+" FROM offers WHERE space_id = ? AND ref = ? ORDER BY created DESC LIMIT 1", chatID, ref))
}

// OpenOffers returns the open offers of a chat, newest first.
func (c *Core) OpenOffers(chatID int64) ([]Offer, error) {
	rows, err := c.db.Query("SELECT "+offerColumns+" FROM offers WHERE space_id = ? AND closed = 0 ORDER BY created DESC, rowid DESC", chatID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row interface{ Scan(...any) error }) (Offer, error) { return scanOffer(row) })
}

// CloseOffer marks an offer as closed.
func (c *Core) CloseOffer(id string) error {
	_, err := c.db.Exec("UPDATE offers SET closed = ? WHERE id = ? AND closed = 0", toUnix(time.Now()), id)
	return err
}

// TakeReverse closes an offer and returns the calls that undo its
// message's changes, once: a second take returns none, so an undo never
// runs twice.
func (c *Core) TakeReverse(id string) ([]ToolCall, error) {
	var calls []ToolCall
	err := c.inTx(func(tx *sql.Tx) error {
		var reverse string
		if err := tx.QueryRow("SELECT reverse FROM offers WHERE id = ?", id).Scan(&reverse); err != nil {
			return notFound(err)
		}
		if reverse != "" {
			if err := json.Unmarshal([]byte(reverse), &calls); err != nil {
				return fmt.Errorf("offer %s holds unreadable calls: %w", id, err)
			}
		}
		_, err := tx.Exec("UPDATE offers SET reverse = '', closed = CASE closed WHEN 0 THEN ? ELSE closed END WHERE id = ?", toUnix(time.Now()), id)
		return err
	})
	return calls, err
}

func scanOffer(row interface{ Scan(...any) error }) (Offer, error) {
	var o Offer
	var replies, reverse string
	var question int
	var created, closed int64
	err := row.Scan(&o.ID, &o.ChatID, &o.Ref, &o.TaskID, &o.Text, &replies, &question, &reverse, &o.Request, &o.Words, &created, &closed)
	if err != nil {
		return Offer{}, notFound(err)
	}
	if err := json.Unmarshal([]byte(replies), &o.Replies); err != nil {
		return Offer{}, fmt.Errorf("offer %s holds unreadable replies: %w", o.ID, err)
	}
	if reverse != "" {
		if err := json.Unmarshal([]byte(reverse), &o.Reverse); err != nil {
			return Offer{}, fmt.Errorf("offer %s holds unreadable calls: %w", o.ID, err)
		}
	}
	o.Question, o.Created, o.Closed = question != 0, fromUnix(created), fromUnix(closed)
	return o, nil
}

// execer is what writes: the database, or a transaction on it.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// inTx runs fn in a transaction and commits unless it returns an error.
func (c *Core) inTx(fn func(*sql.Tx) error) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
