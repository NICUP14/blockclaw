# Modules

A module is a feature built into the kernel: memory, the library, the issue log, reminders, jobs. Like a Linux kernel module, it runs inside the kernel and can hook into it: it adds tools, and it can hear when a task ends, when turns are compacted, when Claw is idle; run a thread of its own; answer commands; ask the model its own questions. That is what sets it apart from an ability, a tool server in a box that only offers tools ([building.md: Module or ability](building.md#module-or-ability)). Build one only for what needs the kernel. This document is how one is built, a first module step by step, and the standard every module follows. What each module's tools take is in [reference.md: Built-in tools](reference.md#built-in-tools); how the owner changes a module's settings in [operations.md: Module settings](operations.md#module-settings).

## In this page

- [The modules that ship](#the-modules-that-ship)
- [How a module is built](#how-a-module-is-built)
  - [Host](#host)
  - [Guide](#guide)
  - [Prompts](#prompts)
  - [Optional interfaces](#optional-interfaces)
  - [Events](#events)
- [Your first module](#your-first-module)
- [What each module keeps](#what-each-module-keeps)
- [The standard](#the-standard)

## The modules that ship

| Module | What it does | Code |
|---|---|---|
| `memory` | Remembers durable facts by topic, recalls them for each task, learns the owner's preferences | `internal/base/memory/` |
| `library` | Keeps the owner's documents, split into sections, searchable | `internal/base/library/` |
| `issues` | Files problems with Claw itself, and the owner's complaints | `internal/base/issues/` |
| `reminders` | Says reminders in chat when they fall due | `internal/base/reminders/` |
| `jobs` | Runs scheduled jobs and watches | `internal/base/jobs/` |
| `system` | The kernel's own state as a tool: tasks, audit log, spend, health | `internal/base/system/` |

`system` is not a module in the strict sense: the kernel builds it (`internal/kernel/parts.go`), because it shows the kernel's own state. It is still switched under `features`, and it follows the same standard for its settings and tools.

## How a module is built

```
moduleTable (internal/kernel/modules.go)        the only place that names a module
   │  at start, each one switched on under `features` in config.yaml
   ▼
Module.Open(host contract.Host) ──► contract.Builtin: Name, Description, Tools, Call
   │                                   (one tool for the model, its actions)
   ├─ Guide: its skills, quick-pass and result-check text, the quick pass's tools
   ├─ Prompts: its questions' instructions, installed to /etc/claw/prompts/<m>/
   └─ optional interfaces the kernel looks for: Runner, Commander,
      HealthReporter, Background, Recaller, Contextual, ProblemSink,
      NoticeSink, Closer, and the events (TaskListener, IdleListener, …)
```

A module is a built-in feature compiled into the binary but run like a loaded library. It declares a `contract.Module`: its name, `Open`, the names of its commands, its `Guide` ([Guide](#guide)) and its `Prompts`, the instructions of its questions to the model ([Prompts](#prompts)). The kernel opens every module switched on in `features`, once, in the table's order (`issues` first, so problems while opening the others are filed). `Open` gets the module's own `contract.Host` and returns a `contract.Builtin`: its tools. From then on the module keeps its data however it likes.

A module **takes part** only while it is **in use**: switched on, not disabled with `claw abilities disable`, and not replaced by an MCP server of the same name (`abilities.Service.InUse`). The kernel finds what a module does by asking which interfaces it implements (`implementing[T]`), never by its name.

A new module is a package under `internal/base/<name>` and one line in `moduleTable` in `internal/kernel/modules.go`; its name becomes a feature in `config.yaml` ([development.md: Adding things](development.md#adding-things)).

### Host

Each method goes through the kernel's rules.

| Method | What it gives |
|---|---|
| `Dir` | The module's private folder, `/var/lib/claw/modules/<name>`, mode 700 |
| `EtcDir` | `/etc/claw/<name>`: what the owner sets by hand; root's, read-only, may not exist |
| `Workspace` | `/home/claw/.claw/modules/<name>`: data the agent may read. Instances and `files` see it read-only |
| `Home` | The workspace root, to find a file the agent names |
| `Logger`, `Redact`, `Now`, `Roles` | A logger tagged with the module; secret scrubbing; the clock; the model roles |
| `InputBytes` | The input guard (`limits.input_tokens`) in bytes: the most one piece of outside text the module hands a model may be, as for a task's tool results |
| `Post` | A message to the owner in the named chat it names, with the replies it suggests (`Message.Replies`): a press is the owner's reply, handled like one they typed. Its `Level` says whether the phone buzzes: quiet (or empty) never, normal and urgent always; `NeedsYou` files it under the `needs_you` line of the notify block instead |
| `StartTask` | A full task, as from chat, and its number; the module hears its end. Its `Level` says whether the result buzzes: quiet (or empty) never, normal when the agent marks the result `important`, urgent always; a result the agent marks `urgent` always buzzes, and a failure or a question falls under the notify block as for any task. A module's task may end with `report` kind `nothing`, which posts nothing, and its `done` tells the module that what the task was for is fulfilled (`TaskEnd.Done`) |
| `Call`, `Looks` | A tool call for an origin, through the guard and the audit log; whether a call only reads |
| `Ask`, `Prompt` | One narrow question to the `assist.role` model (or the role it names), booked under the module's purpose; the path of one of the module's instructions files, `/etc/claw/prompts/<module>/<name>.md` ([Prompts](#prompts)) |
| `Problem` | Files a problem worth an issue |
| `Feedback` | Hands a reaction of the owner that reached the module itself, such as a note given with one of its commands, to every other module that hears feedback, as the kernel hands them its own ([Events](#events)); returns their lines |

### Guide

`contract.Module.Guide` is what the module teaches the rest of Claw about itself: fixed text in its code, compiled in, never data it holds. The kernel adds it only while the module is in use, in the module table's order, then the `system` module's (`system.Guide`). It changes only when a module is switched on or off, so it stays in the cached part of every prompt.

| Field | Where it goes | Modules |
|---|---|---|
| `Skills` | The names of the module's skills: when and how to use its tools, which named chat its messages go to. They ship like every skill of Claw's own, in `etc/skills/using-<module>/`, installed by bootstrap to `/etc/claw/skills` (root's, read-only in the instances, so their files are reachable). Every main task starts with them loaded whole, as `load_skill` loads a skill, under the module's own heading, followed by the module's actions as its tools define them, so the list never drifts from the code ([The model's view](#the-models-view)). Workers do not get them. While the module is on they are left out of the list of skills and stay loadable with `load_skill`; while it is off they are hidden: not listed, not loadable. A missing one is left out, logged and filed as an issue (kind `tool-failure`, once per run); `sudo claw bootstrap --update` installs it | `issues`, `memory`, `library`, `reminders`, `jobs`; `system` |
| `Quick` | The quick pass's instructions, after `quick.md`: what to note with its tools without being asked, which messages it answers itself. Kept in `internal/base/<module>/prompts/quick.md` | `memory`, `reminders`, `jobs` |
| `QuickTools` | The tools the quick pass may call, as patterns over its own tool names (`*`), when `assist.tools` in `config.yaml` is not set (Undo is not limited by it) | `memory`, `reminders`, `jobs` (all their tools) |
| `ResultCheck` | The result check's instructions, after `result-check.md`: how a change of the module's shows among the task's changes, and when one carries instructions planted by what the task read. Kept in `internal/base/<module>/prompts/result-check.md` | `memory`, `reminders`, `jobs` |

#### The model's view

A module in use is one tool, named after it, described by its `Builtin.Description()` followed by the names of its actions. It takes `action`, one of its tools' names, and `arguments`. It has no catalog: its skills, loaded into every main task, say what its actions are for. Skills and prompts write an action as `module.action`, such as `reminders.add`: the `reminders` tool with action `add`. `system` and `abilities` are offered the same way.

A label of the module's own, such as the purpose a model question is booked under (`Host.Ask`), is the module's string; the kernel keeps no list of them.

### Prompts

`contract.Module.Prompts` holds the instructions of the module's questions to the model (`Host.Ask`), one `<name>.md` each, compiled in from `internal/base/<module>/prompts/` (an `embed` of those files by name; `quick.md` and `result-check.md` beside them are `Guide` text, not among them). `sudo claw bootstrap` installs them to `/etc/claw/prompts/<module>/`, root's, where the owner may edit them; `--update` replaces them as it does every shipped prompt. `Host.Prompt(name)` is the path there, read on every question, and `claw doctor` fails while one is missing or empty. The kernel and doctor find them through the module table (`kernel.ModulePrompts`), never by a module's name.

| Module | Prompts |
|---|---|
| `memory` | `organise.md`, `keep.md`, `preference.md`, `owner.md` |
| `jobs` | `watch.md` |

### Optional interfaces

| Interface | The kernel | Modules |
|---|---|---|
| `Runner` | Runs `Run` in a thread while the module is in use. A failure or panic is filed and restarted after 5 seconds, doubling up to 10 minutes; a long good run resets the pause. Returning nil ends it | `jobs` (the scheduler, every 30 s by default), `reminders` (saying them, every 30 s by default), `memory` (the chores its events leave) |
| `Commander` | Routes a command in chat, as the owner's channel writes one (when `Chat` is set), and `claw <command> [<subcommand>] [args] [--name value]` on the socket: a second word is a subcommand when the module has `<command>.<word>`, else the start of the argument. An answer that tells the owner what to send writes it with `CommandRequest.Command` (`/jobs run <name>` in Telegram, `claw jobs run <name>` on the command line), never in a syntax of its own; a `Help` line names no syntax | `issues`, `memory`, `reminders`, `jobs` |
| `Background` | Adds its text to every task's chat block and to the quick pass | `memory` ("The owner": the rules in `owner.md`, the profile, the topics that come up most, the preferences by section; bounded, in a fixed order; then the chat's topic and the index) |
| `Recaller` | Asks it for what it knows about a task's goal or a message, as much as its own settings allow: a `Recalled`, its own heading and its items. The quick pass picks items by number across all modules; the task's context shows each module's heading over the items picked from it | `memory` ("From memory") |
| `Contextual` | Adds its text to every task's volatile block and to the quick pass | `reminders` |
| `ProblemSink` | Hands it every problem the system notices | `issues` |
| `NoticeSink` | Hands it what Claw tells the owner about itself (an ability that keeps failing or works again, a budget warning). The first sink that delivers wins; with none, or if all fail, it goes to the home chat | `issues` (its **Issues** chat) |
| `HealthReporter` | Asks it for lines in `claw doctor` | `jobs`; every module, for a settings file that is not used |
| `Closer` | Closes it at shutdown | `issues`, `memory`, `library`, `reminders` |

### Events

The kernel tells the modules four things (`internal/kernel/events.go`). Each is an optional interface, offered to every module in use that implements it, one after another. A listener returns at once; slow work, such as a question to the model, goes to the module's `Runner`, which the event only wakes.

| Event | Interface | When | Carries | Modules |
|---|---|---|---|---|
| A task ended | `TaskListener.TaskEnded` → line | Every task, whoever started it, before its result is delivered | Id, chat, goal, failed, done, the module and label that started it, the chat the result goes to (empty when nothing is posted), and `Messages`: what the owner wrote in the task, oldest first, the latest 20, secrets scrubbed, each with its time, the question it answered and when that was asked. A reply that approved something comes once, however many approvals it made: their words, with what it approved as the question it answered: each approval's item and the question it was part of (`The plan: …` then `(asked in: …)`), one per line; what was passed on, and the words a module started the task with, never come. A returned line joins the result | `jobs` (ends a watch that is done; remembers where a run reported), `memory` (organises what the task saved; learns from the owner's messages) |
| Claw is idle | `IdleListener.Idle` | Once no task has run or been queued and nothing has come from the owner for as long as the providers keep a cached prompt (an hour for `anthropic`, or `cache_ttl`); again only after new activity has died down | Nothing | `jobs` (runs jobs scheduled for idle time), `memory` (organises what waits; tidies at most weekly) |
| Turns are about to be compacted | `CompactionListener.BeforeCompaction` | When a task's turns pass `context.recent_turns_tokens`; in the background, so the task never waits | The turns as text, secrets scrubbed, oldest first, each part (what was said, a call, a result) whole; how much it reads is the module's own: memory takes the newest parts that fit the input guard (`Host.InputBytes`) | `memory` (keeps what is worth keeping) |
| The owner reacted | `FeedbackListener.Feedback` → line | An Undo (`undo`, with what was undone), the channel's gesture for an unwanted message (`disliked`), or a module handing on what reached it (`Host.Feedback`), such as the issue command's note (`note`); the module that hands it on does not hear it back | Kind, task (its id, goal and `Name`, how the owner knows it: "'Check the invoices' (#41)", for a message to them), chat, note. A returned line joins the answer of the module that handed it on | `issues` (files a complaint; its issue command hands its note on), `memory` (learns a lasting preference) |

The kernel acts on two events itself. When idle, it compacts chat summaries before telling the modules. When the abilities change, it starts or stops module threads to match what is in use.

Work that is genuinely about time keeps a timer: the job scheduler, reminders, the ability supervisor, the idle watch and the watchdog. Nothing else does.

## Your first module

A walk-through of a small, complete module: `tally`, which keeps the owner's named counters ("another coffee", "read 20 pages"). It has two tools, offers Undo, answers `/tally` in chat, keeps one setting, and reports a bad settings file in `claw doctor`. Every file below compiles and passes `make test` with the real kernel; it is not shipped.

The steps:

```sh
mkdir internal/base/tally etc/tally etc/skills/using-tally
$EDITOR internal/base/tally/tally.go internal/base/tally/tally_test.go
$EDITOR etc/tally/config.yaml etc/skills/using-tally/SKILL.md
$EDITOR internal/kernel/modules.go        # tally.Module in moduleTable
make lint && make test
```

### The module and its tools

`internal/base/tally/tally.go`:

```go
// Package tally is a module that keeps named counters for the owner.
package tally

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"blockclaw/internal/settings"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
)

// Name is the module's name: its tool, its feature in config.yaml, its
// folders.
const Name = "tally"

// Module plugs the tally into the kernel.
var Module = contract.Module{
	Name:     Name,
	Open:     open,
	Commands: []string{Name},
	Guide:    contract.Guide{Skills: []string{"using-tally"}},
}

// Settings are read from /etc/claw/tally/config.yaml over these defaults.
type Settings struct {
	// Step is what tally.add adds when the call gives no amount.
	Step int `yaml:"step"`
}

// Defaults are the settings without a file.
func Defaults() Settings { return Settings{Step: 1} }

// Tally is the open module.
type Tally struct {
	mu     sync.Mutex
	file   string
	config *settings.File[Settings]
}

func open(host contract.Host) (contract.Builtin, error) {
	return &Tally{
		file:   filepath.Join(host.Dir(), "counters.json"),
		config: settings.Open(filepath.Join(host.EtcDir(), settings.FileName), Defaults(), host.Logger()),
	}, nil
}

func (t *Tally) Name() string        { return Name }
func (t *Tally) Description() string { return "The owner's named counters" }

func (t *Tally) Tools() []contract.Tool {
	return []contract.Tool{
		{
			Name:        "add",
			Description: "Add to a named counter, made at 0 if new. Returns its new value.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"What is counted, as the owner says it"},"amount":{"type":"integer","description":"How much to add; negative takes away. Left out: the step in the settings"}},"required":["name"],"additionalProperties":false}`),
			Effect:      guard.Local,
		},
		{
			Name:        "list",
			Description: "List every counter with its value.",
			Schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Effect:      guard.Read,
		},
	}
}

func (t *Tally) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	counters, err := t.load()
	if err != nil {
		return contract.Result{}, err // the module is broken: the kernel files it
	}
	switch tool {
	case "list":
		return contract.TextResult(format(counters)), nil
	case "add":
		var request struct {
			Name   string `json:"name"`
			Amount *int   `json:"amount"`
		}
		if err := json.Unmarshal(args, &request); err != nil || strings.TrimSpace(request.Name) == "" {
			return contract.ErrorResult("give the counter's name, such as {\"name\": \"coffee\"}"), nil
		}
		amount := t.config.Get().Step
		if request.Amount != nil {
			amount = *request.Amount
		}
		counters[request.Name] += amount
		if err := t.save(counters); err != nil {
			return contract.Result{}, err
		}
		result := contract.TextResult(fmt.Sprintf("%s is now %d.", request.Name, counters[request.Name]))
		// The call that undoes this one: the kernel offers it as Undo.
		undo, _ := json.Marshal(map[string]any{"name": request.Name, "amount": -amount})
		result.Reverse = []contract.Call{{Tool: Name + ".add", Args: undo}}
		return result, nil
	}
	return contract.ErrorResult(fmt.Sprintf("tally has no tool %q: its tools are add and list", tool)), nil
}

// Commands implements contract.Commander: /tally in chat, claw tally on
// the host.
func (t *Tally) Commands() []contract.Command {
	return []contract.Command{{
		Name: Name, Chat: true, Help: "the counters and their values",
		Run: func(context.Context, contract.CommandRequest) (string, error) {
			t.mu.Lock()
			defer t.mu.Unlock()
			counters, err := t.load()
			return format(counters), err
		},
	}}
}

// Health implements contract.HealthReporter: a settings file that is not
// used shows in claw doctor.
func (t *Tally) Health(context.Context) []string { return t.config.Health() }

func (t *Tally) load() (map[string]int, error) {
	counters := map[string]int{}
	data, err := os.ReadFile(t.file)
	if os.IsNotExist(err) {
		return counters, nil
	}
	if err != nil {
		return nil, err
	}
	return counters, json.Unmarshal(data, &counters)
}

func (t *Tally) save(counters map[string]int) error {
	data, _ := json.Marshal(counters)
	return os.WriteFile(t.file, data, 0o600)
}

func format(counters map[string]int) string {
	if len(counters) == 0 {
		return "No counters yet."
	}
	var names []string
	for name := range counters {
		names = append(names, name)
	}
	sort.Strings(names)
	var lines []string
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("- %s: %d", name, counters[name]))
	}
	return strings.Join(lines, "\n")
}
```

What each part does:

- **`Module`** is what the kernel's table holds: the name, `Open`, the commands it answers (so `/tally` while the module is off is answered "switched off", not taken for words), and its `Guide`.
- **`open`** gets the module's own `Host` ([Host](#host)) and returns its tools. `host.Dir()` is its private folder, `/var/lib/claw/modules/tally`; `host.EtcDir()` is the owner's `/etc/claw/tally`, where its settings live.
- **`Tools`** declares each tool's effect. `list` only looks, so it is `read` and runs unchecked; `add` changes something, so it is `local` and the guard judges every call against the owner's words, as for any ability ([building.md: How the guard judges a call](building.md#how-the-guard-judges-a-call)).
- **`Call`** returns a problem the model can fix as `ErrorResult`, and a broken module as an error. A change sets `Reverse`, the calls that undo it: that is all it takes for the owner to get Undo.
- **`Commands`** and **`Health`** are optional interfaces ([Optional interfaces](#optional-interfaces)). The kernel finds them by type; it never asks for `tally` by name.
- **The settings** go through the shared loader: a bad file keeps the last good settings and says why in `Health`, so in `claw doctor`.

### Its test

`internal/base/tally/tally_test.go`, with the fake host `hosttest`:

```go
package tally

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
	"blockclaw/internal/settings"
)

func TestAddingCountsAndOffersItsUndo(t *testing.T) {
	host := hosttest.New(t)
	module, err := open(host)
	if err != nil {
		t.Fatal(err)
	}
	result, err := module.Call(context.Background(), "add", json.RawMessage(`{"name":"coffee"}`))
	if err != nil || result.Text() != "coffee is now 1." {
		t.Fatalf("add said %q, %v", result.Text(), err)
	}
	if len(result.Reverse) != 1 || string(result.Reverse[0].Args) != `{"amount":-1,"name":"coffee"}` {
		t.Errorf("the undo is %+v", result.Reverse)
	}
}

func TestTheShippedSettingsAreTheDefaults(t *testing.T) {
	data, err := os.ReadFile("../../../etc/tally/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Same(data, Defaults()); err != nil {
		t.Error(err)
	}
}
```

### Its settings file and its skill

`etc/tally/config.yaml`, equal to the defaults, every key commented. `TestEveryFeatureShipsItsSettingsFile` fails without it, and bootstrap installs it to `/etc/claw/tally/config.yaml`:

```yaml
# The tally's settings. Every value here is the default.

# What tally.add adds when no amount is given.
step: 1
```

`etc/skills/using-tally/SKILL.md`, named in `Guide.Skills`. While the module is on, every main task starts with it loaded, followed by the module's actions from `Tools`:

```markdown
---
name: using-tally
description: Keeping the owner's named counters with the tally module.
---

- When the owner says they did something they count ("another coffee", "read 20 pages"), add it with `tally.add`, by the name they use. Give `amount` when they say a number.
- To answer "how many …", use `tally.list`.
```

### Plug it in

One line in `moduleTable`, `internal/kernel/modules.go` (and its import):

```go
var moduleTable = []contract.Module{
	issues.Module, // first, so problems while opening the others are filed
	memory.Module,
	library.Module,
	reminders.Module,
	jobs.Module,
	tally.Module,
}
```

Its name is now a feature. It is on unless `config.yaml` says otherwise; add `tally: true` under `features` in `etc/config.yaml` so the shipped file lists it.

### Try it

```sh
make lint && make test
make build
sudo bin/claw bootstrap --update        # installs the new binary, its config.yaml and its skill
sudo systemctl restart claw             # modules are opened at start
sudo claw tally                         # "No counters yet."
```

In chat: "Another coffee." The quick pass may not call `tally.add` (the module names no `QuickTools`), so it hands the message to a task, the task calls `tally.add`, and the result offers Undo. `/tally` lists the counters.

To run it without installing, use a development kernel ([development.md: Running without installing](development.md#running-without-installing)).

### Where to go from there

- **Hooks:** to act when a task ends, implement `TaskListener`; at idle, `IdleListener`; before compaction, `CompactionListener` ([Events](#events)). Return at once and leave slow work to a `Runner`.
- **The quick pass:** give `Guide.Quick` (a `prompts/quick.md`) and `Guide.QuickTools` (`[]string{"*"}`) so a message like "another coffee" is noted without a task, as reminders does.
- **Its own questions to the model:** `Host.Ask`, with the instructions in `prompts/<name>.md`, declared in `Module.Prompts` ([Prompts](#prompts)).
- **Documents:** its tools in [reference.md: Built-in tools](reference.md#built-in-tools), its settings in [operations.md: Module settings](operations.md#module-settings), how the owner uses it in [using.md](using.md).

Then check it against [the standard](#the-standard), and walk the owner through the change before it is committed: a module is part of the kernel ([AGENTS.md](../AGENTS.md), rule 9).

## What each module keeps

| Module | Keeps | Rebuildable from |
|---|---|---|
| `memory` | One file per topic in `/home/claw/.claw/modules/memory`, and in its `archive/` what the tidy archived; `index.db`, its waiting work (`chores`), what waits to be organised, when it last tidied, the owner's recent feedback and when they write (`activity.jsonl`) in its folder | The topics |
| `library` | Documents in the workspace; `library.db` in its folder: each document, when it was added, the search index, and what undoing a removal needs (removed documents wait in `.undo` for 30 days) | The documents, except what waits to be put back |
| `issues` | `issues.db` in its folder | Nothing: it is the record |
| `reminders` | `reminders.db` in its folder | Nothing: it is the record |
| `jobs` | The agent's job files and their state in its folder, every job's runs among it (kept like tasks, deleted with the job); the owner's in `/etc/claw/jobs`, the shipped ones among them (from `etc/jobs`, installed by bootstrap; the binary holds none) | The agent's jobs |
| `system` | Nothing of its own: it reads the kernel's databases | |

## The standard

Every module follows these rules. Check a change against them before you call it done. When this list and a module disagree, fix the module, or change the list on purpose. The tests check what they can; the rest is checked by review.

A module brings its own knowledge: its skills, how the quick pass should use it, the tools the quick pass may use, its labels. It supplies them through the module contract (`Guide`, [Guide](#guide)), so they are there only while the module is on, and the core's prompts name none of its features (`TestTheBasePromptsNameNoModulesTools`). What it supplies is fixed text, from its code or its skills in root's `/etc/claw/skills`, never data it holds: a note, a reminder's text or a job's prompt may carry outside words ([AGENTS.md](../AGENTS.md), rule 2).

### Folders

| What | Where |
|---|---|
| Its settings | `/etc/claw/<module>/config.yaml`, root's (`Host.EtcDir`). Always `config.yaml`, never `settings.yaml` or another name |
| Its data | `/var/lib/claw/modules/<module>/`, the kernel's, mode 700 (`Host.Dir`) |
| What the agent reads of it | `/home/claw/.claw/modules/<module>/`, read-only to instances (`Host.Workspace`) |
| Its code | `internal/base/<module>/`, listed in `internal/kernel/modules.go` |
| Its skills | `etc/skills/using-<module>/` in the repository, `/etc/claw/skills/using-<module>/` on the host, root's |
| Its prompts | `internal/base/<module>/prompts/` in the repository, `/etc/claw/prompts/<module>/` on the host, root's ([Prompts](#prompts)) |

### Settings

- **Every number goes in `config.yaml`:** values the owner may tune (times, schedules, thresholds, retention) and internal limits (text clipping, list sizes, chunk sizes, timeouts). Nothing that sets behaviour needs a rebuild to change.
- **Read through the shared loader,** `internal/settings`: a `Settings` struct with its defaults in `Defaults()`. The loader checks every value: its kind, above zero unless tagged `min:"0"`, below a `max:"…"` tag, and a `Check()` method for what depends on more than one value.
- **The shipped file equals the defaults:** `etc/<module>/config.yaml` lists every key with exactly its default.
- **Every key has a comment** saying what it does and its unit.
- **A missing key or file is the default.** An unknown key or a bad value keeps the last good settings and is reported in the module's `Health`, and so in `claw doctor`. Never silently ignored.
- **A changed file applies without a restart:** it is read again on the module's next use. A timer ticks often and decides from the settings whether its work is due.
- **Only the owner changes it,** with `sudoedit`. The agent never does.
- **`/etc/claw/config.yaml` stays the kernel's own:** no module value goes there, and no kernel value into a module's file.

### Tools

- **Its tools follow the tool rules of blocks** ([writing-blocks.md: The standard](writing-blocks.md#the-standard)): names, declared effects, descriptions, results that lead with the point, names not ids, errors that say what to do, adding that checks what is there.
- **Its actions describe themselves by the tool standard** ([development.md: Writing for the model and the owner](development.md#writing-for-the-model-and-the-owner)): each action's description and each argument's, in the module's code, say what it is, in facts only. Rules for using them go in the module's skill, which never repeats a description.
- **A change returns its reverse calls** (`contract.Result.Reverse`), so the owner is offered Undo.

### Skills and prompts

- **Its skills** are standard `SKILL.md` folders in `etc/skills/using-<module>/`, with a `name` and a one-line `description`, named in `Guide.Skills`. The `using-` prefix keeps a skill's name apart from the module's. They say when and how to use its actions and which chat its messages go to. The kernel appends the module's actions, with their arguments, from its tools.
- **Its quick-pass guidance** is `internal/base/<module>/prompts/quick.md`, and **its guidance for the result check** `internal/base/<module>/prompts/result-check.md`; both compiled in as `Guide` text.
- **The instructions of its questions to the model** are files in `internal/base/<module>/prompts/`, declared in `Module.Prompts`, never in `etc/prompts`, which holds only Claw's own. They say what the input's fields are in the names the code uses (`assets_test.go` checks them).
- **A missing ability** is the `issues` module's to record, said in its own skill; no other part carries that hint.

### Commands, health and events

- **A command** is a `contract.Command` of the module, with `Chat` set to answer it in chat too, and listed in `Module.Commands`. A subcommand is `<command>.<word>`, reached as `claw <command> <word>` on the host. Its words, subcommands and states are the module's; the command line and the kernel name none ([development.md: Adding things](development.md#adding-things)).
- **Health** comes through `HealthReporter`: at least the settings file's problems, which `claw doctor` shows.
- **Events come through the contract** ([Events](#events)): a listener returns at once and leaves slow work to the module's `Runner`. No timer waits for something an event announces, and nothing in the kernel names the module.
- **What it recalls is headed in its own words** (a `Recalled` with its own heading, such as "From memory"), so the task's context says where each item came from.

### Tests

- **The shipped file equals the defaults:** a test reads `etc/<module>/config.yaml` with `settings.Same`, which also checks that every key has a comment.
- **Behaviour is tested through public functions,** with the fake host `internal/base/internal/hosttest` ([development.md: How the tests are organised](development.md#how-the-tests-are-organised)).

### Documents

- **Its tools** are in [reference.md: Built-in tools](reference.md#built-in-tools); **its settings** in [reference.md: Module settings](reference.md#module-settings) and [operations.md: Module settings](operations.md#module-settings), and its shipped file's comments; **what it keeps** in [What each module keeps](#what-each-module-keeps); **how the owner uses it** in [using.md](using.md).
