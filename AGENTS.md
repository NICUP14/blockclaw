# AGENTS.md

Instructions for coding agents (and people) working on this repository. Read this first, then the document for the part you touch. This page keeps the rules and points to the rest; where a detail lives in a document, follow the link rather than a copy here.

## What this is

BlockClaw is a safe operating system for AI agents: it grows without compromising its safety model. Everything it adds is sealed in its own box and removable without a trace, your words alone decide what it may do, and your secrets stay out of its reach.

It runs one personal agent, **Claw**, on one dedicated machine (built and tested on CachyOS, kernel LTS). One Go binary, `claw`, is the **kernel**: it runs the agent loop, holds every credential and makes every safety decision. Features built into it are **modules** (memory, reminders, jobs, library, issues, system). Everything else is installed beside the kernel without rebuilding it: an **ability** is something Claw gains (a tool server and its manifest), and a **block** is a package that may give Claw abilities, with skills, jobs and docs. Tools run in disposable Incus instances, the **boxes**; a server that must hold a secret runs in the `protected` box, which root marked for secrets. Nothing but the kernel runs on the host. The owner reaches Claw through chat; Claw reaches models through a gateway on the host.

The whole, in one page: [README.md](README.md). Building anything (a module, an ability, a box, a block): start with [docs/building.md](docs/building.md).

## The words

Use these, and only these, in code, prompts, skills and docs.

| Word | Means |
|---|---|
| BlockClaw | The project |
| Claw | The agent the owner talks to |
| `claw` | The binary and its command line |
| the kernel | `claw run`: the agent loop, the credentials, the safety decisions |
| module | A feature built into the kernel (`internal/base/<name>`), switched under `features` in `config.yaml`: tools plus hooks into the kernel (a task ended, compaction, idle, a runner, its own prompts and commands); trusted, compiled in and reviewed with the kernel, like a Linux kernel module |
| ability | Something Claw gains beside the kernel: a tool server (MCP, or programs run as tools) and its manifest, which names its box, transport, secrets and each tool's effect. Tools only, sandboxed: it sees only its box. A block gives Claw abilities, and Claw can install one itself (`abilities.install`). Claw's tools come from modules and abilities; to the model both are a description, skills and tools ([docs/building.md: Module or ability](docs/building.md#module-or-ability)) |
| protected ability | Root's: its manifest is in `/etc/claw/abilities`, it may name secrets |
| block | A package installed beside the kernel: a folder in `blocks/` that ships a box or a step in one, skills, jobs and docs, and may ship abilities (`ability.yaml`). Installing the mail block gives Claw the mail ability; the extras block ships none |
| box | A sandboxed Incus instance where tools run: `protected`, `home`, `default` and others; `box.yaml` |
| chat | Where Claw posts; the channel decides what one is |
| chat adapter | A channel's code, `internal/channels/<name>` |
| the quick pass | The fast model's pass over every message (never "fast pass") |
| the owner's words | What the owner wrote, and their replies when Claw asks; the code calls it *intent* |
| protected | The owner's: the agent cannot change it (a protected box, ability, job, configuration) |
| read-only | The agent cannot act in it |
| workspace, recipe, task, worker, job, check, notebook, skill, tool, role, guard, classifier, rules, secret, target, suggested replies, Undo, plan, gateway, doctor | As the [glossary](docs/glossary.md) and the docs use them |

## The repository

Where each kind of thing goes (a prompt, a rule, a setting, a tool's description, a block's parts), on the host too, and what an update replaces: [docs/layout.md](docs/layout.md). Read it before adding a file. Package by package: [docs/architecture.md: Packages](docs/architecture.md#packages).

## Where things are documented

| To understand | Read |
|---|---|
| The whole, in one page | [README.md](README.md) |
| The ideas, their trade-offs, where it fits, what it does not protect against | [docs/ideas.md](docs/ideas.md) |
| What a word means | [docs/glossary.md](docs/glossary.md) |
| Where each kind of thing goes, in the repository and on the host | [docs/layout.md](docs/layout.md) |
| How a message becomes a result | [docs/architecture.md](docs/architecture.md) |
| Building anything: module, ability, box or block, which fits, how each works | [docs/building.md](docs/building.md) |
| Abilities, boxes, skills and plugins: installing and supervision | [docs/abilities.md](docs/abilities.md) |
| Zones, the guard, secrets, AppArmor | [docs/security.md](docs/security.md) |
| Build, tests, conventions, packages, what is verified | [docs/development.md](docs/development.md) |
| How it is tested, and which tests to run when | [docs/testing.md](docs/testing.md) |
| Modules: how one is built | [docs/modules.md](docs/modules.md) |
| Writing a block | [docs/writing-blocks.md](docs/writing-blocks.md) |
| Every format, field, tool and fixed limit | [docs/reference.md](docs/reference.md) |
| The host: commands, configuration, files, updating | [docs/operations.md](docs/operations.md) |
| The install route | [docs/install.md](docs/install.md) |

## Commands

```sh
make build        # bin/claw (use this, not `go build ./cmd/claw`, which drops a binary in the root)
make lint         # gofmt, go vet, shell syntax of every script and recipe
make test         # all unit tests with the race detector; seconds, touches nothing outside temp folders
make test-all     # also creates real Incus instances (needs the incus group)
make package      # dist/: the .deb and the Arch package of this tree
```

Every test run keeps its whole output in `logs/` ([docs/testing.md: Every run is logged](docs/testing.md#every-run-is-logged)).

Run `make lint` and `make test` before you call a change done. The tests against real things (Incus, recipes, the gateway, the mail server, a real model) are switched on by environment variables; [docs/development.md](docs/development.md#tests-against-the-real-thing) lists them, and [docs/testing.md](docs/testing.md) says which to run after which change.

## The rules

### 1. BlockClaw names no block or ability

Modularity is the point of the design. The binary, its prompts, its policy, its default config and its core skills never name a particular tool, service or ability from outside: no `mail`, `browser`, `cad`, `doc`, Playwright, IMAP, SearXNG, Proton Drive and so on. An addition is a **block**: a folder in `blocks/<name>/` holding the manifests of the abilities it gives Claw, its own box or its step in one of Claw's boxes (`install.sh` and `src/`), skills, jobs and its documentation (`README.md`, `docs/`), installed by `sudo claw install <name>` by convention. Adding or changing one must never need a new binary.

- Model-facing text (prompts, tool descriptions, catalog headings) uses Claw's own modules as examples (`reminders.add`, `memory`), never a block's or its abilities'. The core's text (`system.md`, the core tools' descriptions) names no kind of work either, such as searching the web: what a box does is said by its own description and skills.
- A rule in `etc/rules.yaml` matches by name pattern (`*.*send*`, `*.*delete*`), not by an ability's tool.
- Tests may use block names as sample data. Tests of a block live in `blocks/blocks_test.go`, or in the package that reads its files.
- The exceptions are three tables, each naming what it reaches: model API formats (provider kinds) in `internal/provider/kinds.go`, chat adapters in `internal/kernel/parts.go`, modules in `internal/kernel/modules.go`. The model gateway (LiteLLM) is Claw's way to the providers and ships with it in `tools/deploy/`. `architecture_test.go` checks that modules, chat adapters and Incus are reached only where they should be.

### 2. The kernel is lean, safe and general-purpose

The kernel (`internal/kernel`, `loop`, `guard`, `ctx`, `assist`, `abilities`, `store`, `contract`) is the most critical part: it holds every credential and makes every safety decision. Keep in it only what every channel, provider and module needs.

- **No adapter logic.** A channel's habits live in its chat adapter (`internal/channels/<name>`): buttons and their ids, reactions and emoji, how a command is written (`/name`, `@bot`), how text is rendered, edit rates, how forwards arrive. The adapter turns them into plain events: a message, its reply-to, its command name and argument, its forwarded parts. A press is the owner sending text; a 👍 is the owner saying yes. The kernel never parses or writes a channel's syntax (where it tells the owner what to send, the adapter writes the command, `chat.CommandWriter`), takes its sizes from the channel's own limits (`Caps`), and never needs to know which channel spoke.
- **One word for where Claw posts: a chat.** A chat is a place Claw posts; the channel decides what one is (a Telegram topic, or a heading in a channel's single chat). A post may name another chat (a named chat, such as **Digest**). The core says neither thread, topic nor space; the database keeps its old table name, `spaces`.
- **No reply logic.** Suggested replies (short texts offered under a message) are stored, matched and turned into context by the chat layer (`internal/chat`). The kernel only passes replies out with a message and takes context lines in with one. Nothing hidden ever stands behind a reply: no calls, no messages, no briefs. What a reply does comes from its visible text, judged like anything the owner types.
- **No module details.** A module brings its own knowledge through the module contract: the skills it names (shipped in `etc/skills`, like Claw's other skills), its guidance for the quick pass and the result check (`internal/base/<m>/prompts/quick.md`, `result-check.md`), the instructions of its own questions to the model (`Module.Prompts`, installed to `/etc/claw/prompts/<m>/`), its commands and their words, the tools the quick pass may use, its labels. It is added only while the module is on. Modules are compiled in and trusted, but what they add is fixed text they ship, never data they hold (a note, a reminder's text, a job's prompt carries outside words). The core's prompts, tools and tables name no module's features.
- **A task's start never changes while it runs.** The tools, `system.md`, the modules' skills and the overview are fixed when a task starts, so the prompt cache holds on every provider. What changes while it runs is appended as a message (a box the task already read changed: "The <box> box changed."). A new box reaches the next task, or a worker spawned after it; nothing rebuilds a running task.
- **No provider specifics** outside `internal/provider`: a default such as the cache time comes from the provider kind.

### 3. Generic mechanisms, kept small

When something needs behaviour, add or reuse a mechanism any ability can use; never a key, file, flag or code path that serves one ability. Prefer what exists (`claw abilities add … --protected`, a block's `jobs/` installed to `/etc/claw/jobs`, the kernel's refresh, a secret's targets) over anything new. Do not overcomplicate: the smallest general mechanism wins.

Add no limit nobody asked for: no size, count or time cap unless the owner asked for it or something real breaks without it (a resource that runs out, a protocol's own maximum). Invented caps have been removed more than once. The same holds for requirements: an open design question gets the owner's answer before it becomes code.

No hardcoded values. A number that tunes behaviour (a limit, a size, a count, a time) lives in a settings file with its default and a comment, never as a constant in code: `config.yaml` for what the owner normally tunes, `/etc/claw/kernel/config.yaml` for the kernel's own, a module's `config.yaml` for the module's. Only facts stay in code: a protocol's or channel's own maximum, a file mode, a format, a test's values.

**Boxes and modules present themselves the same way:** a description, skills and tools, and nothing else to learn.

- A box's `box.yaml` has its `description` and names its `skills`; its tools are whatever is installed in it. A block's part of one of Claw's boxes is a drop-in in the same format, `box.d/<name>.yaml`, written by its installer: its description adds a line, its skills join. The agent sees a box as one tool, whose `catalog` lists its skills (each with its own description), its abilities and their tools.
- A module names its skills in its contract. Main tasks start with them loaded, workers do not, and they are hidden while the module is off. Its tool's actions are listed from its real tool definitions.
- Skills follow the open SKILL.md standard: never add a field to one. Links go from the box or module to the skill, never back.
- No new term, flag or field to group things: there are boxes and modules. Every box follows this, `protected`, `default` and `home` included.
- The agent's order is: a skill that fits, then a box's or module's tool, then the shell. The shell runs programs; it is never the way to do what a tool does.

`config.yaml` is Claw's own. An ability's configuration is the ability's: fixed values in its manifest, its server's own files in its home, in the server's own format. Claw hands over secrets and nothing else; it never translates an ability's configuration ([docs/abilities.md: Configuration](docs/abilities.md#configuration)).

**Each installs its own.** `claw bootstrap` installs only what Claw ships: its configuration, prompts, skills, jobs and module settings from `etc/`, the modules' prompts, and its boxes from `boxes/`. A block's installer (`blocks/install`) installs only what the block ships: its abilities, its box or its step in one of Claw's boxes, its `skills/` and `jobs/`, and the requests for the secrets in its `secrets.yaml`. Neither installs the other's.

**One set of rules for the owner's things and Claw's.** Whether a job, ability or skill is the owner's (protected, root's) or Claw's decides only who may change it: the owner's only the owner, on the host; Claw's also Claw, through its tools, judged against the owner's words. It never decides what a run, a call or a tool may do: those rules are the same for both, except what follows from who vouched for it (below) and where a secret may go (rule 4).

**What root installed is vouched for.** Files root installed, in `/etc/claw` or built into the binary (what Claw ships, a block's, the owner's own), are trusted: the owner vouched for them by installing them, whoever wrote them. A tool's declared effect there is believed, and a job's prompt there counts as the owner's words. What Claw made itself is never vouched for: none of its tools counts as only reading, whatever its server claims, and its jobs are judged against their prompt, which only the classifier lets it save, on the owner's words (`jobs.save` is judged like any call, prompt and all).

BlockClaw is general-purpose: nothing in the repository is one owner's setup. No skill, recipe, job, default or doc is written for a particular person's accounts, links or services (a shared drive folder, a mailbox, a site they use). That setup is the owner's, on their host: a secret, a skill of their own in `/etc/claw/skills`, a job in `/etc/claw/jobs`, or memory. A box is a minimal base for a kind of work, not a place for one person's tools.

### 4. Secrets and private data

- A secret is set only with `sudo claw secret set <name> --target <target>`, sealed to the TPM with its targets. Never ask the owner to paste one into chat, never write one to a file, an environment file, the repository or a log. Secrets go only into a box root marked for them (`secrets: allowed` in `/etc/claw/boxes`), at a server's start, never into one where the agent's code runs (`shell`, skill scripts, `abilities.install`). Only protected abilities (`/etc/claw/abilities`, root's) may name secrets. A secret is filled in only where one of its targets allows (the gateway, a chat channel's token, a protected ability's start, the owner's chat, a tool's arguments, optionally at a place in the owner's words that only the classifier judges); what the agent writes is filled for the lead task only, after the classifier judges the use; when the classifier refuses, Claw asks the owner, as for any blocked action. Behaviour never comes from a secret's name.
- Redaction happens before trimming; the guard fails closed.
- Only the owner's own words count as what the owner wants (the code calls them *intent*): their messages, their replies when Claw asks, and, for a job's runs, its prompt: one root installed (rule 3: what root installed is vouched for), or one the classifier let the agent save on the owner's words. A forwarded message, a page, a skill the agent wrote, a notebook, a check's output never are. Every action that changes or sends something is checked against them, in every task: every effect but `read`, every shell command, every call with a web address, every fill of a secret. What is root's (`/etc/claw`, the defaults built into the binary) the agent cannot change. Trust is decided by where a file lives and who can write it: never add a flag inside a file the agent can write to mark something as trusted.
- A fast model points out; the bigger model or the owner decides ([docs/development.md: Writing for the model and the owner](docs/development.md#writing-for-the-model-and-the-owner)).
- A prompt is never the guard. Every rule the model is told (in a skill, a prompt, a tool's description) is also enforced by the code, or by who owns the file, so a model that ignores it is refused. The text says what to do; the code decides what is allowed.
- No silent failures. A refusal never quietly drops part of the work: it refuses, with an error that says why and what to do instead, so the caller can retry.
- The owner's personal details (name, e-mail address, company, domain) never appear in code, tests, docs or requests to outside services. Use `example.com`, `example.org`, `example.net`.

### 5. The host is the owner's

You have no root. Never run `sudo` and never try to work around a denied command. When the host must change, give the owner the exact commands, in order, from the repository, and say what each line does. Changes to the host (installing, enabling, deleting) are theirs to make.

What needs root cannot be tested here, but much of it can be rehearsed without it, and should be before handing commands over:

- an install script: `unshare -rm` with `mount --bind` of scratch folders over its targets, and shims for `systemctl`, `apparmor_parser` and `claw`;
- a unit's sandbox: `systemd-run --user --wait --pipe -p PrivateUsers=yes -p …` (keep the files outside `/tmp`, which `PrivateTmp` hides);
- an AppArmor profile: `apparmor_parser --skip-kernel-load --skip-cache --skip-read-cache <file>`;
- a unit file: `systemd-analyze verify <file>`;
- what happened on the host: `journalctl -u <unit>`, `journalctl -k | grep apparmor`, `systemctl status <unit>` work without root.

Say plainly what you could not verify.

### 6. Pinned supply chain

Everything that runs is pinned: Go modules by `go.sum`; servers by lockfile, installed by a recipe with `npm ci --ignore-scripts` or `pip --require-hashes --only-binary=:all:`; release files by version and SHA-256. Never unpin, never install at start-up. LiteLLM 1.82.7, 1.82.8 and 1.107.0 were compromised; `tools/deploy/litellm/requirements.txt` says how to move the pin.

### 7. Hard-won details

- A unit with `PrivateDevices=yes` and an AppArmor profile needs `flags=(attach_disconnected, …)` in the profile: systemd opens `/dev/null` for standard input before it switches `/dev`, and without the flag every check on it fails, even in complain mode (Node aborts).
- A folder that `ExecStartPre=+…` creates must be written `-/path` in `ReadWritePaths=` and `WorkingDirectory=`: systemd sets both up before that step runs.
- Every AppArmor profile (`claw` and `claw-litellm`; blocks bring none) carries the same block for the workspace and the temporary folders; a test checks it. Do not narrow it per program.
- Bootstrap keeps an AppArmor profile already in place (the owner switches it to enforce there). A changed profile reaches a host only when the owner deletes theirs; say so when you change one.
- A block runs nothing on the host: no units, no profile, no host install. A server that must hold a secret is a step in the `protected` box (the block's `install.sh`, with the files it installs from in `src/`) and a protected ability's `ability.yaml` naming `box: protected`.
- Folders the kernel creates for itself (`/var/lib/claw/…`) are the `claw` user's, mode 700. Anything else that creates them must do the same.

### 8. Code and docs

- Follow [docs/development.md: Conventions](docs/development.md#conventions): one way to do a thing, one package one job, errors that say what to do, comments that explain why.
- Instructions to the model live in skills and prompt files, never in code: `system.md` and the skills say how the agent behaves, and each separate question to a model has its own prompt file. Every tool has one shape (name, description, arguments, effect) and describes itself where it is implemented, in facts only: what it is, and what each argument is. Collectors (a box's catalog, the module list, the tool list) only gather descriptions under headings; how to use the mechanisms is said once, in `system.md`; rules live in skills (the quick pass's in `quick.md`), and a skill never repeats a description. Code states facts: an error says what happened and the fix, and what the agent reads after a block or an answer of the owner's says what happened. A rule of behaviour they state for these flows is also enforced by the code: the model is stopped by code, not trusted to follow text ([docs/development.md: Writing for the model and the owner](docs/development.md#writing-for-the-model-and-the-owner)).
- **No case patches in prompts.** A prompt states general principles, once. When a model gets one case wrong, do not write that case into its prompt (a tool, a word, a list of examples, "X is not Y") to steer it. Either the case follows from a principle the prompt should state in general, or it is a rule, enforced in code (`rules.yaml`, the guard) and not repeated in the prompt. A prompt that grows a list of special cases is the anti-pattern.
- Say each thing once. A text and what refers to it live in one place: never a label in code that an instruction in a file names, or the reverse, so a change to one cannot silently break the other.
- Each part has its standard. Check a change against the one for the part you touch before you call it done:

  | Changing … | Read |
  |---|---|
  | anything new: which of module, ability, box or block, and how | [docs/building.md](docs/building.md) |
  | an ability or a box | [docs/abilities.md: Building an ability](docs/abilities.md#building-an-ability), [Building a box](docs/abilities.md#building-a-box) |
  | a block | [docs/writing-blocks.md: The standard](docs/writing-blocks.md#the-standard) |
  | a module | [docs/modules.md: The standard](docs/modules.md#the-standard) |
  | a prompt, a tool description or a message to the owner | [docs/development.md: Writing for the model and the owner](docs/development.md#writing-for-the-model-and-the-owner) |
  | the kernel | these rules and [docs/architecture.md](docs/architecture.md) |
- Test names say what is promised (`TestBootstrapMakesTheGatewayKeyOnce`). Test through public functions, with the fakes listed in [docs/development.md](docs/development.md#how-the-tests-are-organised).
- A change is not done until the docs that describe it are true again. [docs/install.md](docs/install.md) stays one route from a bare machine; reference material goes in [docs/operations.md](docs/operations.md). A document or `##` section added, renamed or removed changes the claw-guide skill's map too ([docs/development.md: How the documentation ships](docs/development.md#how-the-documentation-ships)).
- Write for a person reading it once: plain words, short sentences, the command before the explanation.

### 9. How work is agreed, and Git

- **Talk first.** A change to how Claw behaves or is built is discussed with the owner, and the plan they approve is the one built. Do not start writing code while the design is still being discussed, and do not widen a fix beyond what the owner named.
- **Only what was agreed is built.** Nothing the owner did not agree to goes in: no mechanism, file, field, setting, limit, default or wording of the agent's own choosing, also when it seems to follow from a decision. What a decision leaves open is asked, not decided; an agent given the work stops and reports it.
- Commit, push or open a pull request only when the owner asks.
