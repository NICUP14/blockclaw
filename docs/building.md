# Building on BlockClaw

Start here to make Claw do something new. This page is for people and for coding agents alike. It explains the four things you can build, how each one works inside, which one fits what you want, and walks through a small, real example of each. The detailed documents and their checklists are linked from every section.

## In this page

- [The four things you can build](#the-four-things-you-can-build)
- [Module or ability](#module-or-ability)
- [How the mechanisms work](#how-the-mechanisms-work)
  - [How a box is built](#how-a-box-is-built)
  - [How an ability starts and its tools reach Claw](#how-an-ability-starts-and-its-tools-reach-claw)
  - [How the guard judges a call](#how-the-guard-judges-a-call)
  - [How a module hooks into the kernel](#how-a-module-hooks-into-the-kernel)
- [What to build: a decision guide](#what-to-build-a-decision-guide)
- [Build an ability](#build-an-ability)
- [Build a box](#build-a-box)
- [Build a block](#build-a-block)
- [Build a module](#build-a-module)
- [Skills and jobs on their own](#skills-and-jobs-on-their-own)
- [The rules that decide](#the-rules-that-decide)
- [Checklists](#checklists)

## The four things you can build

| Thing | What it is | Where it runs | Who adds it |
|---|---|---|---|
| **Module** | A feature built into the kernel, in Go: tools, plus hooks into the kernel itself (a task ended, turns are compacted, Claw is idle, a runner thread, its own prompts and commands). Like a Linux kernel module | Inside `claw`, on the host | A developer, reviewed with the kernel, then a new binary |
| **Ability** | A tool server and its manifest: an MCP server, or programs run as tools. Tools only. Sandboxed: it sees only its box | In a box | A block gives it, the owner adds it (`claw abilities add`), or Claw installs one itself (`abilities.install`) |
| **Box** | A sandboxed Incus instance with its own rules: network or none, secrets allowed or not, what it may write. Built from a recipe | Incus, beside the host | A block brings one; an install can create a plain one |
| **Block** | The installable package: a folder in `blocks/` that may ship abilities, a box or a step in one of Claw's boxes, skills, jobs and docs | Nowhere itself: it installs the parts | The owner, with `sudo claw install <name>` |

How they fit:

```
                 the owner, in chat
                        │
┌───────────────────────▼──────────────────────────────────────┐
│ claw, the kernel (host)                                      │
│   agent loop · guard · secrets · credentials                 │
│   modules: memory  reminders  jobs  library  issues  system  │
│   (compiled in: tools + hooks into the kernel)               │
└──────┬──────────────────┬──────────────────────┬─────────────┘
       │ one tool per box │                      │
┌──────▼──────┐   ┌───────▼──────────┐   ┌───────▼──────────────┐
│ box default │   │ box <a block's>  │   │ box protected (VM)   │
│ the shell   │   │  ability A       │   │  ability C, with its │
│             │   │  ability B       │   │  secrets at its start│
└─────────────┘   └──────────────────┘   └──────────────────────┘

  a block = a folder that installs some of: a box (or a step in one of
  Claw's boxes), abilities' manifests, skills, jobs, docs
```

A block is the agent's package, and `blocks/install` is its package manager. One block installs much more than a command:

- abilities with their manifests and effects;
- a box built from a pinned recipe, or a step in one of Claw's;
- the skills that teach Claw to use them, jobs, protected settings;
- its docs, carried into its guide skill.

Running the installer again updates it. In the OS picture: modules are kernel modules, abilities are programs, boxes are the isolation, blocks are packages.

Installing the mail block gives Claw the mail ability, in the `protected` box, with its guide skill and a job. The extras block ships no ability at all: only skills and jobs.

## Module or ability

Claw's tools come from two places:

- **modules**, inside the kernel;
- **abilities**, tool servers in boxes.

The difference is trust and reach.

| | Module | Ability |
|---|---|---|
| Lives | In the kernel's process, on the host | In an Incus instance, its box |
| Written in | Go, compiled into `claw` | Anything: an MCP server, or command-line programs |
| Can reach | In principle anything the kernel can, since it runs in the kernel's process; by the standard, only what its `Host` gives it: its own folders, posting to the owner, starting tasks, asking the model, calling other tools through the guard | Only its box: the workspace read-only, its own `state/<box>` and `share/<box>`, the network if its box has it |
| Adds | Tools, and behaviour: hooks into the kernel's events, a runner, commands, quick-pass guidance, its own prompts | Tools only |
| Trusted because | It is reviewed with the kernel and shipped in the binary | It is sandboxed: whatever it does stays in its box |
| Secrets | Holds none | Only a protected ability (root's manifest), at its server's start |
| Changing it needs | A new binary | No rebuild of `claw`: a file and a box build |

So: a module can do things an ability never can, and that is why there are few of them and each is reviewed. An ability can do much less, and that is why anyone, Claw included, can add one.

To the model both look the same. Each is one tool with a description, skills and actions: a box's tool lists its abilities' tools in its `catalog`; a module's tool lists its actions, and its skills are loaded at the start of every main task. Nothing else to learn ([abilities.md: What the agent sees](abilities.md#what-the-agent-sees-boxes-and-modules)).

In the code the two share some names: a module's tools are a `contract.Builtin`, and `claw abilities list` shows modules too. That is because both offer tools. The table above is the difference that matters.

## How the mechanisms work

### How a box is built

A box is a folder; the kernel turns it into an instance. You never start the build: the kernel builds every box it does not find built, at start and within seconds of a change to a box's files.

```
/etc/claw/boxes/<box>/          (root's: Claw's own, or a block's)
  box.yaml  recipe.sh  recipe.d/*.sh  src/  <ability>.yaml
/var/lib/claw/boxes/<box>/      (runtime: what was installed later)
  box.yaml  recipe.d/<ability>.sh  <ability>.yaml
                │
                ▼
1. create the instance claw-<box> from `image`, container or vm,
   with the workspace mounted (read-only, except its state and share)
2. put it online for the build, even if `internet: false`
3. base.sh: the `agent` user (the kernel's uid), /etc/claw/env, claw-protect
4. recipe.sh, then recipe.d/ steps: root's first, then the runtime ones,
   each as root under bash -euo pipefail, at most 45 minutes each
5. offline again if it should be; mark it built with a fingerprint
```

The fingerprint covers `base.sh`, `recipe.sh`, every step, the files they install from (`src/`) and the machine's values in `box.yaml` (not its `description` or `skills`, which rebuild nothing). Change any of them and the kernel recreates the instance and builds it again; the box's state in `state/<box>` is kept. That is the whole update mechanism: edit the files, the box follows.

Why it is built this way:

- **Disposable.** An instance can always be thrown away and rebuilt from its recipe. A broken box is cured by `sudo claw abilities rebuild <box>`.
- **Offline after the build.** A box that needs no network at run time gets none. Nothing it holds can leak, even if a tool is tricked.
- **Everything pinned.** A recipe installs exact versions (a release by SHA-256, packages by lockfile or hashes), so a rebuild gives the same box.

Details: [abilities.md: Building a box](abilities.md#building-a-box), [reference.md: Recipes](reference.md#recipes).

### How an ability starts and its tools reach Claw

```
manifest (<box>/<ability>.yaml)    the folder decides its zone; the box is built
        │
        ▼  first call, or the supervisor's first probe
start the server
  stdio: a process inside the instance, as `agent`, in state/<box>
         (a protected one gets its secrets on its standard input, never a file)
  http:  connect to http://<box>:<port>/..., the box's name replaced by
         the instance's address
  cli:   no server: each program in `commands` is a tool
        │
        ▼
list its tools  ──►  the box's catalog:  <ability>.<tool> {arguments}: what it does
        │
        ▼  a task calls the box's tool with action "<ability>.<tool>"
guard ──► server ──► result: secrets scrubbed, long text trimmed ──► the model
```

- Servers start when first needed and stay warm. One that exits is noticed; the next call starts a new one.
- The supervisor probes each box every minute and climbs a ladder (retry, restart the server, restart the instance, rebuild) until it works again. One that keeps failing is marked degraded, and Claw keeps trying ([abilities.md: Supervision](abilities.md#supervision)).
- A task keeps the tools it started with. When a box it read changes, it is told once: "The <box> box changed."

### How the guard judges a call

Every call of every tool goes through the guard, under its full name (`<ability>.<tool>`), with its effect class from the manifest:

```
call ─► secret: a worker, or not its target? ─► read-only job? ─► first matching rule in rules.yaml
                                                                    │ allow / block / ask / classify
                                                                    ▼ (no rule)
                                    plain read? ── yes ─► runs, audited
                                         │ no
                                         ▼
                        the classifier: do the owner's words
                        ask for this action?  yes, quoting them,
                                              quote found ─► runs, audited
                                              no  ─► one retry, then the
                                                     plan, asked in Approvals
```

- **`read`** tools that carry no web address run without a check. Every other effect, `local` or `external`, is judged against the owner's words: what the owner wrote for the task, and their replies. Never what a page, a mail or a skill says.
- **So the effects you declare matter.** Calling a tool `read` takes it out of the check. Give `read` only to tools that only look; a comment in the manifest says why.
- An ability Claw installed itself is not trusted on its word: none of its tools counts as `read`.

The full picture: [security.md: The one rule](security.md#the-one-rule).

### How a module hooks into the kernel

```
moduleTable (internal/kernel/modules.go)
   │  at start, for each module switched on under `features`
   ▼
Open(host contract.Host) ─► contract.Builtin  (its tools: Name, Description, Tools, Call)
   │
   │  the kernel asks which optional interfaces it implements:
   ├─ Runner           a thread of its own, restarted when it fails
   ├─ Commander        /command in chat, `claw <command>` on the host
   ├─ HealthReporter   lines in `claw doctor`
   ├─ Background, Contextual, Recaller   text in every task's context
   ├─ TaskListener, IdleListener, CompactionListener,
   │  FeedbackListener    the kernel's events
   └─ Closer           released at shutdown
   │
   └─ Guide: its skills, quick-pass and result-check guidance, the tools
      the quick pass may use; added only while the module is on
```

The kernel never names a module outside that table. It finds what a module does by the interfaces it implements, so adding a feature is a package and one line. The `Host` is the module's only door to the rest of Claw, and every door goes through the kernel's rules: `Host.Call` passes the guard, `Host.Post` goes to a chat, `Host.Ask` books its cost.

Details: [modules.md: How a module is built](modules.md#how-a-module-is-built).

## What to build: a decision guide

Go down the list; the first row that fits wins.

| I want Claw to … | Build | Why |
|---|---|---|
| know how to do something it already has the tools for | **A skill** | A skill is instructions. No code, no box. Skills are tried first ([Skills and jobs on their own](#skills-and-jobs-on-their-own)) |
| do something on a schedule, or watch for something | **A job** | The jobs module runs it like a task from chat, with the same guard |
| use a program or a server that needs no secret | **An ability**, in a box | Sandboxed tools; Claw can even install it itself ([Build an ability](#build-an-ability)) |
| use a service that needs a password, a token or an API key | **A protected ability**, as a **block** | A secret reaches a server only at its start, only in a box of root's that allows secrets; only the owner adds one ([A server that holds a secret](writing-blocks.md#a-server-that-holds-a-secret)) |
| reach an outside service at all (any network) | An ability in a box **with `internet: true`** | A box is offline unless its tools need the network |
| give a tool a different, isolated machine: a VM for hostile content, ports, more memory | **A box**, shipped by a block | The machine is root's to choose; Claw's own installs only get a plain container ([Build a box](#build-a-box)) |
| share any of the above with everyone who installs BlockClaw | **A block** | The one installable package ([Build a block](#build-a-block)) |
| change how the kernel itself behaves: react when a task ends, run in the background, add a chat command, keep data the kernel trusts | **A module** | Only a module hooks into the kernel. It is reviewed with the kernel ([Build a module](#build-a-module)) |

When in doubt, choose the smaller one. A module only for what needs the kernel; a box only when no existing box fits; a block only when the work is meant to ship.

What Claw may build by itself, when the owner asks: a skill, a job, and an ability in a box (`abilities.install`): an existing box that does not allow secrets, or a plain container it creates. What only the owner can do: install a block, add a protected ability or set a secret, choose a box's machine (VM, ports, writable workspace, secrets), and add a module, which needs a new binary.

## Build an ability

The example: the `qrencode` program as a tool, so Claw can make QR codes. It needs no secret and no network, so it is an ordinary ability in a box of its own.

### 1. The manifest

`qr-codes.yaml`, from the claw-guide skill's `templates/cli-manifest.yaml`:

```yaml
name: qr-codes
description: Make QR codes from text or a link, as PNG or SVG files
transport: {kind: cli, commands: [qrencode]}
# qrencode only writes the file it is told to, in the task's work folder.
effects:
  default: local
```

- `transport` says how Claw reaches it. `cli` makes each program a tool (`qr-codes.qrencode`), called with a list of arguments, no shell. `stdio` and `http` are MCP servers ([abilities.md: Transports](abilities.md#transports)).
- `effects` is what each tool may do, and decides how the guard treats it ([How the guard judges a call](#how-the-guard-judges-a-call)).

### 2. The steps that install it

`qr-codes-steps.sh`, run as root in the box:

```sh
apt-get update
apt-get install --yes --no-install-recommends qrencode
```

### 3. Install it

As the owner, on the host:

```sh
sudo claw abilities add mcp ./qr-codes.yaml --box qr-codes \
     --box-description "Make QR codes as PNG or SVG files" --steps ./qr-codes-steps.sh
```

The box does not exist yet, so the install creates it: a container, offline (no `--internet`). Then it builds the box, smoke-tests the ability (for `cli`: each program is found) and records it.

Or ask Claw in chat: "Install qrencode as a tool, in a box of its own." It drafts the manifest in its shell box's state and calls `abilities.install` with `kind: mcp`, the manifest's path as `source`, `box`, `box_description` and `steps`. The owner's request is what allows it: the install is checked against their words like every change.

### 4. Try it

```sh
sudo claw abilities list          # qr-codes (mcp, ok, in qr-codes, …)
sudo claw abilities info qr-codes
```

In chat: "Make a QR code for https://example.com". The task reads the `qr-codes` box's catalog, then calls `qr-codes.qrencode` with `{"args": ["-o", "link.png", "https://example.com"]}`; the file lands in the task's work folder in the box.

The same ability can come as an npm or PyPI package, a git repository or a plugin; the source's kind changes, nothing else ([abilities.md: Installing](abilities.md#installing)). Full guide: [abilities.md: Building an ability](abilities.md#building-an-ability).

## Build a box

Most abilities need no box of their own design: an install creates a plain container. Design a box when the machine itself matters:

| Need | Field in `box.yaml` | Only in a box of root's |
|---|---|---|
| Hostile content (a browser): its own kernel | `type: vm` | no |
| The network at run time | `internet: true` | no |
| More CPU, memory or disk | `cpu`, `memory`, `disk` | no |
| A port the owner opens from the host (a remote view) | `expose: [6080]` | yes |
| Write the whole workspace | `workspace: read-write` | yes (only `home` has it) |
| Hold the secrets of protected abilities | `secrets: allowed` | yes (only `protected` has it) |

"Only in a box of root's" means `/etc/claw/boxes`, where Claw's own boxes and blocks' boxes go. That is why a box with any of these comes in a block, which the owner installs as root.

A box is a folder: `box.yaml` (what machine, what it is for), `recipe.sh` (what to install) and one manifest per ability. The `qr-codes` box, as a block ships it:

```yaml
# box.yaml
description: Make QR codes as PNG or SVG files
skills: [qr-codes-guide]
type: container
image: images:debian/13
internet: false
```

```sh
# recipe.sh: root, in a fresh instance, after the base setup
apt-get update
apt-get install --yes --no-install-recommends qrencode
qrencode --version >/dev/null      # prove it runs, so a bad build fails here
apt-get clean
```

`description` is what the model reads as the box's tool's description: what the agent can do with it, not how it is built. `skills` are listed in its catalog.

**A new box, or a step in an existing one?** A new box when the work needs a different machine, its own network rule, or stays apart from the rest. A step in one of Claw's boxes (`recipe.d/<block>.sh`, and a `box.d/<block>.yaml` drop-in for its line in the box's description) when the server must live there: that is how every protected ability is added to the `protected` box. Full guide: [abilities.md: Building a box](abilities.md#building-a-box).

## Build a block

A block ships the parts above together, for everyone. The `qr-codes` block:

```
blocks/qr-codes/
  README.md                          the block's page: What it installs, Install, Set it up, Update, Remove
  box/box.yaml                       the box (above)
  box/recipe.sh                      its recipe (above)
  box/qr-codes.yaml                  the ability's manifest (above)
  skills/qr-codes-guide/SKILL.md     its help: the guide's standard sections
```

Steps:

```sh
cp -r etc/skills/claw-guide/templates/block blocks/qr-codes   # the skeleton
# rename every "example", keep box/, skills/, README.md; delete the protected parts
make lint                                                       # the recipe's shell syntax
make test                                                       # blocks_test.go checks the folder
CLAW_TEST_RECIPES=qr-codes go test ./internal/kernel -run TestShippedRecipes -timeout 60m -v
sudo claw install qr-codes
```

The third command builds the box in real Incus and lists its tools (it needs the `incus` group). The installer prints one line per part (`changed  box qr-codes …`); the kernel builds the box within seconds.

A name is used once: if Claw installed `qr-codes` itself earlier, `sudo claw abilities remove qr-codes` first.

For a server that needs a secret, the block's shape changes: an `ability.yaml` naming `box: protected`, an `install.sh` that is its step in that box, `src/` with what it installs, and a `box.yaml` drop-in. The mail block is the shipped example ([writing-blocks.md: A server that holds a secret](writing-blocks.md#a-server-that-holds-a-secret)).

Full guide, and the standard every block follows: [writing-blocks.md](writing-blocks.md).

## Build a module

A module is Go in the kernel, so it is for what nothing else can do. The walk-through, with a real, tested example (a `tally` module that keeps named counters, with Undo and a `/tally` command), is in [modules.md: Your first module](modules.md#your-first-module). In short:

```sh
mkdir internal/base/tally                 # the package: Module, Open, its tools
$EDITOR internal/kernel/modules.go        # one line in moduleTable
mkdir etc/tally etc/skills/using-tally    # its config.yaml (equal to its defaults) and its skill
make lint && make test
make build && sudo bin/claw bootstrap --update && sudo systemctl restart claw
```

## Skills and jobs on their own

Often no code is needed.

**A skill** is a folder with a `SKILL.md`: when to use it, and the steps. Copy `templates/SKILL.md` from the claw-guide skill.

```sh
sudo claw abilities add skill ./plot-sheets          # yours, trusted
sudo claw abilities add skill ./plot-sheets --box qr-codes   # listed in that box's catalog
```

Or ask Claw: it writes the skill and installs it with `abilities.install` (`kind: skill`, `name`, `content`). A skill that should ship goes in a block's `skills/` ([abilities.md: Skills](abilities.md#skills)).

**A job** is a YAML file: a name, a `schedule`, a `prompt`. Copy `templates/job.yaml`.

```yaml
name: week-ahead
schedule: "0 18 * * 0"
mode: read
role: fast
chat: Week
prompt: >-
  Tell me what the coming week holds: my reminders for the next seven
  days, by day, each by its text. If there is none, end with kind nothing.
```

Put it in `/etc/claw/jobs/week-ahead.yaml` (yours: the agent cannot change it), or ask Claw ("every Sunday evening, tell me what the week holds"), which saves it with `jobs.save`. A job that should ship goes in a block's `jobs/` ([reference.md: Job file](reference.md#job-file)).

## The rules that decide

These come from [AGENTS.md](../AGENTS.md) and shape every choice above:

- **The core names no block or ability** (rule 1). `claw`, its prompts, its policy and its core skills never mention a particular tool or service. So anything about one lives in its block: its manifest, its skills, its docs. A test (`TestClawNamesNoBlock`) checks it.
- **The kernel stays lean** (rule 2). A module brings its own knowledge through its contract; the kernel holds no channel's, reply's or module's details.
- **Generic mechanisms, kept small** (rule 3). Prefer what exists: an ability, a skill, a job, a block's `jobs/`, a secret's targets. Never a key, flag or code path for one ability. Add no limit nobody asked for, and hardcode no value: a number that tunes behaviour lives in a settings file.
- **Each installs its own** (rule 3). `claw bootstrap` installs what Claw ships; a block's installer installs what the block ships. Neither installs the other's.
- **One set of rules for the owner's things and Claw's** (rule 3). Whether a job, ability or skill is the owner's or Claw's decides only who may change it, never what a run, a call or a tool may do (except what root vouched for, below, and where a secret may go, rule 4).
- **What root installed is vouched for** (rule 3). Files root installed (what Claw ships, a block's, your own) are trusted: their tools' declared effects are believed, and their jobs' prompts count as your words. What Claw made itself never is.
- **Secrets** (rule 4). Only a protected ability, root's, may name one, and it reaches the server only at its start, in a box that allows secrets. Never in chat, a file or a log.
- **A prompt is never the guard** (rule 4). A rule the model is told in a skill, a prompt or a tool's description is also enforced by the code, or by who owns the file.
- **No silent failures** (rule 4). A refusal never quietly drops part of the work: it says why and what to do instead, so the caller can retry.
- **Nothing of a block runs on the host** (rule 7). A server that holds a secret is a step in the `protected` box.
- **Everything is pinned** (rule 6).

## Checklists

Before you call it done, check it against the standard for what you built:

| Built | Standard |
|---|---|
| A block, its box, its abilities, skills and jobs | [writing-blocks.md: The standard](writing-blocks.md#the-standard) |
| A module | [modules.md: The standard](modules.md#the-standard) |
| A prompt, a tool's description, a message to the owner, a skill | [development.md: Writing for the model and the owner](development.md#writing-for-the-model-and-the-owner) |
| Anything in the kernel | [AGENTS.md](../AGENTS.md) and [architecture.md](architecture.md) |

Every field of every file: [reference.md](reference.md).
