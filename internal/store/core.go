package store

import (
	"database/sql"
	"errors"
)

// ErrNotFound is returned when a row that was asked for does not exist.
var ErrNotFound = errors.New("not found")

// Core is core.db: everything the kernel needs to resume after a restart.
type Core struct{ db *sql.DB }

// coreMigrations is append-only: never edit a script that has shipped.
var coreMigrations = []string{`
CREATE TABLE spaces (
    id           INTEGER PRIMARY KEY,
    channel      TEXT    NOT NULL,
    ref          TEXT    NOT NULL,           -- the adapter's opaque id for the thread
    name         TEXT    NOT NULL,
    summary      TEXT    NOT NULL DEFAULT '',
    last_active  INTEGER NOT NULL DEFAULT 0,
    compacted_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE (channel, ref)
);

CREATE TABLE tasks (
    id         INTEGER PRIMARY KEY,
    space_id   INTEGER NOT NULL REFERENCES spaces(id),
    kind       TEXT    NOT NULL,             -- chat | job
    job        TEXT    NOT NULL DEFAULT '',  -- job name when kind is job
    read_only  INTEGER NOT NULL DEFAULT 0,   -- a job with mode: read
    goal       TEXT    NOT NULL,
    status     TEXT    NOT NULL,
    role       TEXT    NOT NULL,
    tainted    INTEGER NOT NULL DEFAULT 0,   -- no longer used
    tokens     INTEGER NOT NULL DEFAULT 0,
    cost_usd   REAL    NOT NULL DEFAULT 0,
    steps      INTEGER NOT NULL DEFAULT 0,
    status_ref TEXT    NOT NULL DEFAULT '',
    result_ref TEXT    NOT NULL DEFAULT '',
    result     TEXT    NOT NULL DEFAULT '',
    summary    TEXT    NOT NULL DEFAULT '',
    error      TEXT    NOT NULL DEFAULT '',
    created    INTEGER NOT NULL,
    started    INTEGER NOT NULL DEFAULT 0,
    finished   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX tasks_by_status ON tasks(status);
CREATE INDEX tasks_by_space  ON tasks(space_id, created);

-- The model context of a task, one row per message, so a task can resume
-- from its last completed step.
CREATE TABLE task_messages (
    task_id INTEGER NOT NULL REFERENCES tasks(id),
    seq     INTEGER NOT NULL,
    message TEXT    NOT NULL,                -- JSON
    PRIMARY KEY (task_id, seq)
);

-- What the owner actually wrote. The classifier judges actions against
-- these and nothing else.
CREATE TABLE task_intent (
    task_id INTEGER NOT NULL REFERENCES tasks(id),
    seq     INTEGER NOT NULL,
    text    TEXT    NOT NULL,
    PRIMARY KEY (task_id, seq)
);

CREATE TABLE workers (
    id       INTEGER PRIMARY KEY,
    task_id  INTEGER NOT NULL REFERENCES tasks(id),
    brief    TEXT    NOT NULL,
    state    TEXT    NOT NULL,               -- waiting | running | done | failed
    finding  TEXT    NOT NULL DEFAULT '',
    tainted  INTEGER NOT NULL DEFAULT 0,     -- no longer used
    tokens   INTEGER NOT NULL DEFAULT 0,
    created  INTEGER NOT NULL,
    finished INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX workers_by_task ON workers(task_id);

-- Maps a channel's message ids to tasks, so the kernel never interprets them.
CREATE TABLE message_refs (
    channel TEXT    NOT NULL,
    ref     TEXT    NOT NULL,
    task_id INTEGER NOT NULL REFERENCES tasks(id),
    kind    TEXT    NOT NULL,                -- status | result | question | report
    PRIMARY KEY (channel, ref)
);

-- Buttons offered under a message. The id is the opaque value a channel
-- sends back when one is pressed.
CREATE TABLE actions (
    id      TEXT    PRIMARY KEY,
    task_id INTEGER NOT NULL REFERENCES tasks(id),
    label   TEXT    NOT NULL,
    message TEXT    NOT NULL,
    created INTEGER NOT NULL
);

CREATE TABLE job_runs (
    name     TEXT    PRIMARY KEY,
    last_run INTEGER NOT NULL
);

-- One row per model call: the source of the budget figures.
CREATE TABLE usage (
    id          INTEGER PRIMARY KEY,
    ts          INTEGER NOT NULL,
    task_id     INTEGER NOT NULL DEFAULT 0,
    space_id    INTEGER NOT NULL DEFAULT 0,
    purpose     TEXT    NOT NULL,            -- task | worker | classifier | summary
    role        TEXT    NOT NULL,
    model       TEXT    NOT NULL,
    input       INTEGER NOT NULL,
    output      INTEGER NOT NULL,
    cache_read  INTEGER NOT NULL,
    cache_write INTEGER NOT NULL,
    usd         REAL    NOT NULL
);
CREATE INDEX usage_by_time ON usage(ts);

CREATE TABLE budget_warnings (
    month     TEXT    NOT NULL,              -- 2026-11
    threshold INTEGER NOT NULL,              -- percent
    PRIMARY KEY (month, threshold)
);

-- The registry: one row per installed capability. A plugin's parts point
-- at it through parent, so removing the plugin removes all of them.
CREATE TABLE capabilities (
    name         TEXT    PRIMARY KEY,
    kind         TEXT    NOT NULL,           -- mcp | skill | plugin
    source       TEXT    NOT NULL DEFAULT '',
    version      TEXT    NOT NULL DEFAULT '',
    installed_by TEXT    NOT NULL,           -- owner | agent
    trust        TEXT    NOT NULL,           -- trial | stable
    category     TEXT    NOT NULL DEFAULT '',
    parent       TEXT    NOT NULL DEFAULT '',
    enabled      INTEGER NOT NULL DEFAULT 1,
    pinned       INTEGER NOT NULL DEFAULT 0,
    uses         INTEGER NOT NULL DEFAULT 0,
    installed    INTEGER NOT NULL
);

CREATE TABLE kv (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
`, `
-- A button can stand for tool calls and a task to start, not only for a
-- message to its task. It may be pressed once, and it can expire. Buttons
-- that belong to no task (a reminder, a quick reply) record the thread.
CREATE TABLE buttons (
    id       TEXT    PRIMARY KEY,
    task_id  INTEGER NOT NULL DEFAULT 0,
    space_id INTEGER NOT NULL DEFAULT 0,
    label    TEXT    NOT NULL,
    message  TEXT    NOT NULL DEFAULT '',   -- said to the task, as the owner
    calls    TEXT    NOT NULL DEFAULT '',   -- JSON list of tool calls to run
    task     TEXT    NOT NULL DEFAULT '',   -- a brief to start a new task with
    used     INTEGER NOT NULL DEFAULT 0,
    created  INTEGER NOT NULL,
    expires  INTEGER NOT NULL DEFAULT 0
);
INSERT INTO buttons (id, task_id, label, message, created)
    SELECT id, task_id, label, message, created FROM actions;
DROP TABLE actions;
`, `
-- Trial and stable status changed nothing anywhere; who installed a
-- capability is kept in installed_by.
ALTER TABLE capabilities DROP COLUMN trust;
`, `
-- Work a module starts is a task like any other; the module hears how it
-- ended. When jobs run is now the jobs module's own business.
ALTER TABLE tasks ADD COLUMN module TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN digest INTEGER NOT NULL DEFAULT 0;
DROP TABLE job_runs;
`, `
-- Messages the owner sent to a task while it was working, until the task
-- has taken them into its context. Kept here so a restart loses none.
CREATE TABLE task_inbox (
    id        INTEGER PRIMARY KEY,
    task_id   INTEGER NOT NULL REFERENCES tasks(id),
    text      TEXT    NOT NULL,
    untrusted INTEGER NOT NULL DEFAULT 0   -- passed on by the owner, not written by them
);
CREATE INDEX task_inbox_by_task ON task_inbox(task_id);
`, `
-- An Undo button: pressing it is the owner's feedback on what it undoes.
ALTER TABLE buttons ADD COLUMN undo INTEGER NOT NULL DEFAULT 0;
`, `
-- Who put each line of a task's intent there, when, and the question it
-- answers, so the modules hear the owner's own messages with their times.
-- Earlier lines have no kind and count as none of them.
ALTER TABLE task_intent ADD COLUMN kind TEXT NOT NULL DEFAULT '';
ALTER TABLE task_intent ADD COLUMN at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE task_intent ADD COLUMN answers TEXT NOT NULL DEFAULT '';
`, `
-- When the question a line answers was asked.
ALTER TABLE task_intent ADD COLUMN asked INTEGER NOT NULL DEFAULT 0;
`, `
-- Suggested replies replace buttons. An offer is one message's replies:
-- the message as the owner saw it, the texts offered under it, and what
-- Claw's own replies act on (the calls that undo the message's changes,
-- the owner's typed words "Handle as task" starts with). A press is the
-- owner sending a reply's text, so nothing else stands behind it.
CREATE TABLE offers (
    id       TEXT    PRIMARY KEY,
    space_id INTEGER NOT NULL,
    ref      TEXT    NOT NULL,
    task_id  INTEGER NOT NULL DEFAULT 0,
    text     TEXT    NOT NULL,
    replies  TEXT    NOT NULL,              -- JSON list of {label, text}
    reverse  TEXT    NOT NULL DEFAULT '',   -- JSON list of tool calls
    request  TEXT    NOT NULL DEFAULT '',
    created  INTEGER NOT NULL,
    closed   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX offers_by_ref ON offers(space_id, ref);
DROP TABLE buttons;
`, `
-- A question's offer stays open while its task waits for the answer,
-- whatever is offered after it in the thread.
ALTER TABLE offers ADD COLUMN question INTEGER NOT NULL DEFAULT 0;
`, `
-- The module that starts a task says how much its result asks of the
-- owner's attention (quiet, normal or urgent), in place of the digest
-- mark, which is no longer read. Tasks started before keep how they
-- notified: a digest always, any other report when it was important.
ALTER TABLE tasks ADD COLUMN level TEXT NOT NULL DEFAULT '';
UPDATE tasks SET level = CASE WHEN digest = 1 THEN 'urgent' ELSE 'normal' END WHERE module != '';
`, `
-- A task the owner started by replying to a message of an earlier task,
-- once that task's context had gone cold, continues it: the link names
-- the earlier task, 0 for none, so a chain of replies can be followed back.
ALTER TABLE tasks ADD COLUMN continues INTEGER NOT NULL DEFAULT 0;
`, `
-- Beside the request a quick answer answered, the owner's words alone,
-- without the context lines before them: what a task handed on with
-- /task is named by.
ALTER TABLE offers ADD COLUMN words TEXT NOT NULL DEFAULT '';
`, `
-- What an approval of the owner's covers, as the loop wrote it. Claw's
-- sentence records of approvals from before (kind record) are ignored.
ALTER TABLE task_intent ADD COLUMN covers TEXT NOT NULL DEFAULT '';
`}

// OpenCore opens (and if needed creates) core.db at path.
func OpenCore(path string) (*Core, error) {
	db, err := Open(path, coreMigrations)
	if err != nil {
		return nil, err
	}
	return &Core{db: db}, nil
}

// Close releases the database.
func (c *Core) Close() error { return c.db.Close() }

// Get returns a value saved with Set, or "" when the key was never set.
func (c *Core) Get(key string) (string, error) {
	var value string
	err := c.db.QueryRow("SELECT value FROM kv WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// Set saves a small piece of kernel state under a key.
func (c *Core) Set(key, value string) error {
	return set(c.db, key, value)
}

func set(db execer, key, value string) error {
	_, err := db.Exec(`INSERT INTO kv (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// notFound turns sql.ErrNoRows into ErrNotFound and passes anything else on.
func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// OpenCoreReadOnly opens an existing core.db without the right to change
// it. The system module looks at kernel state through such a handle.
func OpenCoreReadOnly(path string) (*Core, error) {
	db, err := OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	return &Core{db: db}, nil
}
