# Abilities, boxes and skills

What the agent can use beyond its core tools, where each thing runs, and how you build, add, update, remove and watch over it. Where to start, and whether you need an ability, a box, a block or a module: [building.md](building.md). To write a block of your own, read [writing-blocks.md](writing-blocks.md). The field-by-field tables of every file format are in [reference.md](reference.md).

## In this page

- [The words](#the-words)
- [Zones: where an ability runs](#zones-where-an-ability-runs)
- [What the agent sees: boxes and modules](#what-the-agent-sees-boxes-and-modules)
- [A box's catalog](#a-boxs-catalog)
- [Manifests](#manifests)
- [Configuration](#configuration)
- [Modules](#modules)
- [Boxes](#boxes)
- [Building a box](#building-a-box)
- [Building an ability](#building-an-ability)
- [Installing](#installing)
- [What every install holds to](#what-every-install-holds-to)
- [What an MCP install does](#what-an-mcp-install-does)
- [Seeing what is installed](#seeing-what-is-installed)
- [Updating an ability](#updating-an-ability)
- [Removing an ability](#removing-an-ability)
- [Switching an ability off and on](#switching-an-ability-off-and-on)
- [Skills](#skills)
- [Plugins](#plugins)
- [Supervision](#supervision)
- [What instances see](#what-instances-see)
- [The blocks that ship](#the-blocks-that-ship)

## The words

| Word | What it is | Where it lives |
|---|---|---|
| **Ability** | Something Claw can do: a named set of tools, such as `reminders`, served by an MCP server or a set of programs described by a manifest, or built in. Its tools are called `ability.tool`, such as `reminders.add` | A manifest, or built into Claw as a module |
| **Block** | What you install from the repository: a folder that may ship abilities, with its box or box step, skills, jobs and docs. Installing the mail block gives Claw the mail ability; Claw can also gain an ability itself (`abilities.install`) | The repository's `blocks/<name>/` |
| **Manifest** | A small YAML file that describes one ability: its name, how to reach its server, what its tools may do | `/etc/claw/abilities/` (protected) or a box folder |
| **Box** | One Incus instance (a container or a VM) and everything installed in it. An ability's server runs in one | `/etc/claw/boxes/<name>`, `/var/lib/claw/boxes/<name>` |
| **Recipe** | The shell script that builds a box from a fresh image | `recipe.sh` in the box folder, plus `recipe.d/*.sh` |
| **Skill** | A folder with `SKILL.md`: instructions for one kind of request, and optionally scripts and reference files | `/etc/claw/skills` (yours), `/var/lib/claw/skills` (installed) |
| **Plugin** | Packaging, not a third kind: one folder that bundles skills and MCP servers | Unpacked into the places above |
| **Module** | A feature built into the kernel: `memory`, `reminders`, `jobs`, `library`, `issues`, and `system`; `abilities`, which manages the others, is offered the same way. Its tools are offered like an ability's, but it is no ability: no manifest, no box, and it can hook into the kernel ([building.md: Module or ability](building.md#module-or-ability)) | The binary |

A block from the repository is installed with `sudo claw install <name>` ([The blocks that ship](#the-blocks-that-ship)).

## Zones: where an ability runs

The folder a manifest is in decides its zone. Nothing the manifest says can change it.

| Zone | Manifest in | Runs | May hold secrets | Who adds to it |
|---|---|---|---|---|
| **Protected** | `/etc/claw/abilities` | In the box it names, one of yours that allows secrets, such as Claw's `protected` box; or a remote server Claw reaches itself | Yes, at its start | Only you, as root |
| **Box** | A box folder | Inside that box's Incus instance | No | You, or the agent when you ask |
| **Built-in** | None | Inside the kernel | No | Shipped with Claw |

Keep the protected zone small: put a server there only when it must hold a secret at its start. Everything else goes in an ordinary box. Nothing but the kernel runs on the host. Secrets go only into a box you marked for them (`secrets: allowed`, honoured only in `/etc/claw/boxes`), never into one where the agent's code runs: `shell` and `abilities.install` refuse such a box. [security.md: Zones](security.md#zones) says why.

## What the agent sees: boxes and modules

Boxes and modules are offered the same way: each is one tool, with a description, skills and actions. Every task starts with these tools:

- the core tools: `load_skill`, `shell`, `files`, `spawn`, `report`;
- one tool for each box, `default`, `home` and `protected` included, whether or not it holds an ability, named after the box. Its description is the `description` in the box's `box.yaml`;
- one tool for each module in use: the modules that are switched on, `system` and `abilities`. Its description is the module's, followed by the names of its actions;
- an ability that runs in no box (a remote protected server) is a tool of its own name, with the manifest's description.

Each of these tools takes `action` and `arguments`. A box's tool has the action `catalog` and one action per tool in it, written `ability.tool`. A module's actions are its tools, such as `add` on the `reminders` tool; instructions write that as `reminders.add`. An action a module does not have comes back with the list of its actions.

The rest of the start of every task:

- **In a main task, the skills of every module in use**, in the module table's order, then `system`, then the others: under the module's own heading, each skill whole, then its actions with their arguments, written from the tools' real definitions. Workers do not get them: a module's work is the main task's.
- **The skills in no box and in no module**, each with its description. A box's own skills are in its catalog. `load_skill` loads any of them.
- **The secrets** that are switched on, by name, with no values ([security.md: Secrets](security.md#secrets)).

A box with no `description` is described by the abilities it holds. A box never takes a module's name: `abilities.install` refuses to create one, and one that has it anyway is not offered.

## A box's catalog

The action `catalog` returns what the box holds now, in this order:

1. its description, and where its abilities write (`state/<box>`) and share (`share/<box>`);
2. its skills: those its contract names under `skills`, each with the description from its own `SKILL.md`;
3. its abilities, each with its manifest's description; one that keeps failing is marked `(degraded: currently failing)`. A box that holds none says "None is installed in it now.";
4. under each ability, its tools, each as `ability.tool {arguments}: what it does`, and the documents it offers, read with its `read_resource` tool.

```
# The example box
Read and convert example files.
…
## Skills
- example-guide: …
## Abilities
- example: …
  - example.convert {"path":"string","format":"string"}: …
```

An ability whose box is still being built says its tools are not listed yet. Disabled abilities and skills are left out.

Any other action runs a tool: `action` is its full name, `ability.tool`, and `arguments` its arguments. A miss comes back with what to do next:

| Miss | Answer |
|---|---|
| A tool that is not in the box | `"<action>" is not a tool in the <box> box`, then its catalog as it is now |
| Arguments that do not fit | `… was not called: <why>` and the tool's arguments |
| An excluded tool | `… is not offered: Claw leaves it out on purpose.` |
| A box still building | `the <box> box is still being built; try again in a few minutes` |
| A degraded ability | `<name> is degraded: it keeps failing and is being brought back in the background. Use another route for now` |

Every tool call goes through the guard under its full name, `ability.tool`, with its effect, as if the box's tool were not there: a plain read runs, anything that changes or sends something is checked against your words ([Effects](#effects), [security.md: The one rule](security.md#the-one-rule)). A read-only job uses only `read` tools. Reading a catalog is a read, recorded in the audit log as `<box>.catalog`, and left out of the "Ran:" account under a result. A call that runs longer than the manifest's `timeout` (or `supervisor.tool_timeout` in `config.yaml`, 60s by default) is stopped. The `abilities` tools that build a box (`install`, `update`, `remove`, `rebuild`) have an hour.

### Changes while a task runs

A task keeps the tools it started with to its end, so the start of its conversation never changes and stays cached.

- **A new box** is not added to a running task. The `abilities.install` result that created it says so, and that a worker starts with the tools as they are when it is spawned (`system.md` says to spawn one to try it). Every task after it has the box too.
- **A changed box.** When something in a box whose catalog the task (or a worker) has read is installed, removed, switched on or off, when a server's tool list changes, or when its `box.yaml` description or skills change, one line is added after the next tool results: "The <box> box changed." (`system.md` says to read its catalog again). It is said once per read. A change in health alone says nothing.
- **A changed description** reaches the next task.

## Manifests

A manifest has three required fields, `name`, `description` and `transport`; `effects`, which says what each tool may do (leave it out and every tool counts as `external`); and five optional ones: `timeout`, `probe`, `exclude`, `secrets` and `box`. Every field is in [reference.md: Ability manifest](reference.md#ability-manifest). A real one, from the `doc` block:

```yaml
name: doc
description: Inspect, edit, fill, merge and convert documents with pdfcraft-cli, pandoc, poppler, qpdf, OCR, and ONLYOFFICE Document Builder for Word, Excel and PowerPoint files
transport:
  kind: cli
  commands: [pdfcraft-cli, pandoc, pdftotext, pdftoppm, pdfinfo, qpdf, ocrmypdf, docbuilder]
effects:
  default: local
  pdftotext: local
  pdfinfo: read
timeout: 5m
```

- `probe` names a harmless real call the supervisor makes instead of a plain ping, for a server that can freeze while still answering pings. It must be a plain read: a tool declared `read`, with no web address in its `args`; any other probe is refused when the manifest is read. The web block's browser uses `probe: {tool: browser_snapshot}`.
- `exclude` lists tools, by name or pattern, that Claw never offers: not listed, not found, refused if called. It is for a tool that would undo the guard, such as one that runs any code with everything the server can reach. The browser excludes `browser_run_code_unsafe`.
- `secrets` and `box` are for protected abilities only ([below](#secrets-in-a-protected-ability)); the box of a manifest in a box folder is the folder it is in.

Templates to copy are in the claw-guide skill's `templates/` folder (`etc/skills/claw-guide/templates/` in the repository): `box-manifest.yaml`, `cli-manifest.yaml` and `ability.yaml` (a protected one).

### Transports

| `kind` | What it is | Fields |
|---|---|---|
| `stdio` | An MCP server started as a process, always inside its box's instance, as the `agent` user, in the box's state `/home/claw/.claw/state/<box>` | `command`, `args`, `env` |
| `http` | An MCP server reached over streamable HTTP. In a box the URL's host is the box's name (`http://web:8931/mcp`); Claw puts the instance's address in its place | `url`, `headers` |
| `cli` | Not an MCP server: programs installed in a box, one tool each. Only in a box folder, never in a box that holds secrets. It is also how a program or library without a server is installed for good: this manifest with steps that install the programs (a library gets a small launcher as its command) | `commands` |

A `cli` tool takes `args` (a list, no shell), `stdin` and `cwd` (inside the workspace; by default the task's work folder in the box, `state/<box>/tasks/<id>`, where the program may write). The program's `--help` text becomes its tool description in the box's catalog. `pdf-info` becomes the tool `pdf_info`.

### Effects

Every tool has one of three effect classes:

| Class | Meaning | What the guard does |
|---|---|---|
| `read` | Looks, changes nothing | Nothing, unless a rule says otherwise or the call carries a web address (an argument named `url`, `href`, `link` or `*_url`): then it is checked |
| `local` | Changes the workspace or an instance | Checks it: the rules, then the classifier against your words |
| `external` | Reaches the outside world | Checks it: the rules, then the classifier against your words |

What goes unchecked is a plain read, and nothing else ([security.md: The one rule](security.md#the-one-rule)). So declaring a tool `read` is what takes it out of the check: give it only to tools that only look.

`effects.default` covers every tool not listed by name. A tool the manifest gives no class gets `default_effect` from `rules.yaml`, which ships as `external`. A manifest without `effects` that you install with `abilities add` gets them proposed instead ([What an MCP install does](#what-an-mcp-install-does)). Effect classes are declared, not proven: a manifest that calls a sending tool `read` takes it out of the check. Review what you install with `sudo claw abilities info <name>` and the manifest itself.

The classes of an ability the agent installed are its own claim: written in a manifest it supplied, or proposed from the server's hints. So the guard does not take them as they are. None of its tools counts as `read`, `read_resource` included: at least `local`. A tool that an `ask`, `block` or `classify` rule for external tools in `rules.yaml` matches counts as `external`: as shipped, one whose name says it sends, changes or deletes (`send`, `post`, `pay`, `delete`, `remove`, `publish`, `submit`). What you installed yourself (`claw abilities add`, a protected ability, what ships) keeps the classes it declares.

To vouch for the classes of something the agent installed, install it yourself: `sudo claw abilities add` of the same source (or with `--name` and its name) replaces the agent's install with yours, under the same name and in the same box, and the record becomes yours. Review the classes in its manifest first; `abilities info <name>` says who installed it.

### Secrets in a protected ability

From the mail block's `ability.yaml`:

```yaml
name: mail
box: protected
secrets: [imap_user, imap_password]
transport:
  kind: stdio
  command: /opt/imap-mcp/node_modules/.bin/imap-mcp-server
  env:
    IMAP_MCP_ACCOUNT_MAIL_IMAP_USERNAME: ${secret:imap_user}
    IMAP_MCP_ACCOUNT_MAIL_IMAP_PASSWORD: ${secret:imap_password}
```

- `box` is where its server runs: one of your boxes in `/etc/claw/boxes` whose `box.yaml` says `secrets: allowed`, such as Claw's `protected`. Something must install the server there: a block's step in that box's recipe, its `install.sh` ([writing-blocks.md](writing-blocks.md#a-server-that-holds-a-secret)). A remote server (`kind: http` with a remote `url`) names no box; one with a box is served by its instance (`http://<box>:<port>/…`). A protected ability whose box does not allow secrets is not loaded.
- `secrets` is the allowlist. `${secret:name}` may stand only in `transport.env` and `transport.headers`, never in `command`, `args` or `url`, which can end up in a process list or a log.
- Each secret needs the ability's start among its targets: `sudo claw secret set imap_password --target start:mail`. Otherwise the server does not start, and the error says which command fixes it.
- A manifest outside `/etc/claw/abilities` that lists or uses a secret is refused: `only a protected ability in /etc/claw/abilities may use secrets: they reach a server only at its start, in a box of root's that allows them`.

A protected server starts like any server in a box: as the `agent` user, with the box's environment (`HOME` and the XDG folders in its state, `CLAW_STATE`, `CLAW_SHARE`) and the variables its manifest lists. The ones with a secret reach the process through its standard input as it starts, never a file or a command line ([security.md: What Claw hands over itself](security.md#what-claw-hands-over-itself)). [security.md: Secrets](security.md#secrets) has the targets and how the agent uses a secret in a tool call.

## Configuration

`config.yaml` is Claw's own. An ability keeps its configuration where its server reads it, in the form its own documentation gives. Claw does not translate it.

| What | Where |
|---|---|
| Fixed values | The manifest: `env`, `args`, `headers` |
| The server's own files, in a box | The box's state, `/home/claw/.claw/state/<box>` (kept across rebuilds), or what its recipe writes |
| Secrets | `${secret:name}` in a protected ability's `env` or `headers` |

The mail block's account file is an example: `/home/claw/.claw/state/protected/.imap-mcp/accounts.json`, in the server's own format. The state of a box that allows secrets is out of sight of every other box.

A file that says where a server connects or logs in is **protected configuration**: its recipe names it with `claw-protect`, the instance locks it so that neither the server nor any tool there can change it, and only the owner changes it, by saying yes in chat to the exact content Claw quotes. The `files` tool writes nothing else in a state. The mail account file is protected; the owner sets it up by asking Claw in chat ([security.md: Protected configuration](security.md#protected-configuration), [writing-blocks.md: Protecting configuration](writing-blocks.md#protecting-configuration)).

## Modules

`memory`, `reminders`, `jobs`, `library` and `issues` are modules; `system` is the kernel's own state; `abilities` manages abilities. Each is switched on unless `config.yaml` says otherwise:

```sh
sudoedit /etc/claw/config.yaml     # under features:, set the module to false
sudo systemctl restart claw        # modules are opened at start
```

`abilities` cannot be switched off. To replace a module with an MCP server of the same name, add a protected ability of that name ([Into the protected zone](#into-the-protected-zone)); the manifest wins. What a module can add to Claw besides tools is in [modules.md](modules.md).

## Boxes

A box is one Incus instance and everything installed in it. Its folder, from the web block:

```
/etc/claw/boxes/web/
  box.yaml          what kind of machine
  recipe.sh         what to install, run as root in a fresh instance
  browser.yaml      one manifest per ability
```

```yaml
# box.yaml of the web block
type: vm
image: images:debian/13
internet: true
cpu: 2
memory: 4GiB
disk: 20GiB
expose: [6080]     # its remote view, on the host's 127.0.0.1:6080
```

A `box.yaml` also carries the box's contract, what it is for:

```yaml
description: Read and use web pages, and search, in a real browser   # one line: the box's tool's description
skills: [browse, web-guide]                                           # its skills, by name
```

The tools are not listed: they come from the abilities installed in it. The skills are ordinary skills, unchanged; the catalog shows each one's own description. Root's description stands; a skill the agent installs with `box` joins the runtime folder's list, added to root's ([Skills the agent writes](#skills-the-agent-writes)). The contract changes no instance: editing it rebuilds nothing.

A block whose server runs in one of Claw's own boxes (`default`, `home`, `protected`) cannot edit that box's `box.yaml`, which is Claw's. It ships its part as its own `box.yaml`, which `blocks/install` copies, as root, into a drop-in folder beside the box's: `box.d/<block>.yaml`.

```yaml
# /etc/claw/boxes/protected/box.d/mail.yaml
description: read, search and draft e-mail in the owner's mailbox; never sends
skills: [mail-guide]
```

A drop-in has the format of `box.yaml` but holds only `description` and `skills`; one with any other key is ignored and reported. Its skills join the box's. Its description is added to the box tool's description, one line per drop-in after the box's own, headed by the drop-in's name: "Servers that sign in to the owner's accounts with the secrets Claw holds" then "Mail: read, search and draft e-mail in the owner's mailbox; never sends". The catalog shows the same. Drop-ins are read only from root's folder, never from a runtime one, and `bootstrap --update` never touches them. A changed description reaches the next task; a running one keeps the tools it started with.

`internet` is off unless the box's tools need it. Three keys are honoured only for a box in `/etc/claw/boxes`, which is root's; in a runtime folder they are ignored and reported:

- `workspace` is `read-only` (the default) or `read-write`;
- `expose` lists ports offered on the host's `127.0.0.1` at the same number (a container's through an Incus proxy device, a virtual machine's through a relay in the kernel), so an address survives a rebuild;
- `secrets: allowed` lets the servers of protected abilities run there with their secrets, and keeps all of the agent's code out ([Zones](#zones-where-an-ability-runs)).

A box has up to two folders, merged: the shipped one in `/etc/claw/boxes/<name>` (Claw's own, or a block's) and a runtime one in `/var/lib/claw/boxes/<name>`. What is installed at runtime adds a manifest and a `recipe.d/<name>.sh` there. A block adds its step to one of Claw's boxes as `recipe.d/<block>.sh` in the shipped folder, with the files it installs from in `recipe.d/<block>/`; it runs before the runtime ones. When both folders have a `box.yaml`, the shipped one's machine and description win, and the runtime one's skills are added to its skills. A box that allows secrets ignores its runtime folder, except a `box.yaml`, which cannot allow them.

When the `box.yaml` that decides a box's machine cannot be read (a newer Claw's file read by an older kernel, or a typo), the box is neither built nor deleted: its instance stays as it is, `claw abilities rebuild` refuses it, and the problem is reported until the file is fixed.

| Box | Type | Internet | Holds |
|---|---|---|---|
| `default` | container | yes | Where `shell` and skill scripts run unless a task names another box; a minimal shell base (Python, Node, git, curl, archive tools). A task installs what else it needs. Ships with Claw |
| `home` | container | no | The one box that writes the whole workspace (`workspace: read-write`): moving a file into a task's `out/`, archiving, sorting, the retention job. Like every box it sees no other box's state: a file goes from there through that box's share folder. A full shell base without internet. Ships with Claw |
| `protected` | VM | yes | The servers of protected abilities, with their secrets (`secrets: allowed`); no shell, nothing installed at runtime. A minimal base; each server comes with a block's step in `recipe.d/`. Ships with Claw |
| `web` | VM | yes | Chromium on a virtual display, Playwright MCP, remote view, SearXNG |
| `cad` | container | no | Open CAD Studio and its MCP endpoint |
| `doc` | container | no | `pdfcraft-cli`, pandoc, poppler, qpdf, OCR, ONLYOFFICE Document Builder |

`default`, `home` and `protected` follow the same contract as a block's box: a `description` and `skills` in their `box.yaml`, and a tool with a catalog, even while they hold no ability. Their own `skills` lists are empty; a block that runs in one adds its part through `box.d`.

### How a box is built

1. The instance is created from the image, on the online or offline network, with the workspace mounted ([What instances see](#what-instances-see)). The same `incus init` marks it as being built, in its Incus configuration (`user.claw.building`).
2. A box without internet is put online for the build.
3. `base.sh` (built into Claw) creates the `agent` user with the kernel's uid and gid and its home in the box's state, and writes `/etc/claw/env`, the environment below, for the services a recipe starts.
4. `recipe.sh` runs, then each file in `recipe.d/`: root's (a block's, in `/etc/claw/boxes/<box>/recipe.d/`) first, then those installed at runtime, each folder in name order, each as root under `bash -euo pipefail`, each for at most 45 minutes.
5. The box is taken offline again if it should be. The mark of step 1 is removed, then the box is marked built. A build that fails or is cancelled is taken offline too.

The kernel builds every box it does not find built, one after another, at start and within seconds of a change to a box's files. An instance whose build was interrupted is recreated, with no one's help: one that still carries the mark of step 1 is never used, even stopped and without its mounts, as Incus leaves an `incus init` it finished after Claw stopped; it is deleted and made afresh, with the supervisor's usual pauses between tries. An ability's tools are listed in its box's catalog only once its box is built from its current recipe, and listed again when a build ends, so an instance still on an older recipe never describes tools it does not have yet.

Every command in a box runs with everything it keeps in the box's state, `/home/claw/.claw/state/<box>`, kept across rebuilds:

- `HOME` is that folder; `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME` and `XDG_CACHE_HOME` lie inside it, and `TMPDIR` is its `tmp/`;
- `CLAW_STATE` names it, `CLAW_SHARE` the box's share folder, `/home/claw/.claw/share/<box>`, `CLAW_WORKSPACE` the workspace, `/home/claw/.claw`, and `CLAW_BOX` the box.

### Rebuilding a box

```sh
sudo claw abilities rebuild <box>                # recreate it from its recipe; its state kept
sudo claw abilities rebuild <box> --reset-state  # also wipe /home/claw/.claw/state/<box>
```

A rebuild deletes the instance and builds it again. It is also how a box is cleaned. The agent can do the same with `abilities.rebuild`.

The built mark holds a fingerprint of what the instance was built from: `base.sh`, `recipe.sh`, the files in `recipe.d/`, the files a recipe or step of root's installs from (`src/`, [reference.md: Recipes](reference.md#recipes)) and the box's `box.yaml` (its values, not its comments). An instance is recreated and built again, its state in `state/<box>` kept, when it has no mark, when its build was interrupted, or when its mark differs from the current fingerprint because a recipe, a step, one of their files or the definition changed. Installing an ability runs its new step in the running instance and marks it, without rebuilding the rest.

An instance whose box is gone, with neither a shipped nor a runtime folder left (a block uninstalled, a folder deleted by hand), is deleted by the kernel, with a line in its log. An instance whose box still has a folder is never touched, and neither is one that does not mount this kernel's workspace: another kernel's in the same Incus project (a test run's), or one that never got its mounts.

### Changing a box's CPU, memory or internet

Edit its `box.yaml`. The changed definition changes the fingerprint in the built mark, so within seconds Claw recreates the instance with the new values and builds it again, keeping its state in `state/<box>`.

| Box | Edit |
|---|---|
| A block's | `blocks/<name>/box/box.yaml` in the repository, then `sudo claw install <name>` |
| One made at runtime | `sudoedit -u claw /var/lib/claw/boxes/<name>/box.yaml` |

To have it done at once:

```sh
sudo claw abilities rebuild <name>
```

## Building a box

Most abilities need no box designed for them: an install with a new `--box` name makes a plain one (a container from `images:debian/13`, offline unless `--internet`). Design one when the machine matters. Where to start: [building.md: Build a box](building.md#build-a-box).

### Three ways a box comes to be

| Way | Who | What it can be |
|---|---|---|
| A block's `box/` folder, copied to `/etc/claw/boxes/<block>` by `sudo claw install` | The owner | Anything `box.yaml` allows: a VM, exposed ports, more memory |
| An install that names a new box: `sudo claw abilities add mcp … --box <new>`, or the agent's `abilities.install` with `box` | The owner, or the agent when asked | A container from `images:debian/13`, online only if asked (`--internet`, `internet`), described by `--box-description` (`box_description`). Its folder is `/var/lib/claw/boxes/<name>` |
| Claw's own, from bootstrap: `default`, `home`, `protected` | Shipped | Fixed. A block adds to one with a step and a drop-in (below) |

### Its files

```
/etc/claw/boxes/<box>/
  box.yaml               the machine, and the box's contract (description, skills)
  recipe.sh              what to install, as root, in a fresh instance
  src/                   the files the recipe installs from, copied in at $CLAW_SRC
  <ability>.yaml         one manifest per ability in it
  recipe.d/<block>.sh    a block's step in one of Claw's boxes, with recipe.d/<block>/ (its src/)
  box.d/<block>.yaml     a block's line and skills in one of Claw's boxes
```

**`box.yaml`.** The machine: `type` (`container`, or `vm` for what faces hostile content), `image`, `internet`, `cpu`, `memory`, `disk`; three keys honoured only in `/etc/claw/boxes`: `workspace`, `expose`, `secrets`. The contract: `description`, one line on what the agent can do with the box's tools (the model reads it as the box's tool's description), and `skills`, the skills listed in its catalog. Every field, with its errors: [reference.md: box.yaml](reference.md#boxyaml). The template, with each field explained: `templates/box.yaml` in the claw-guide skill.

**`recipe.sh`.** A shell script run as root in a fresh instance, after `base.sh`, under `bash -euo pipefail`: the first failing command stops the build. It installs pinned programs, writes systemd units for servers that run all the time (`mcp-<ability>.service`, restarting forever), points every program's data at `$CLAW_STATE`, protects configuration that says where a program connects or logs in (`claw-protect`), proves the program runs, and cleans up. It runs again on every rebuild, so it must be repeatable. The rules, each learned on a real build: [writing-blocks.md: Recipes](writing-blocks.md#recipes). The variables it gets: [reference.md: Recipes](reference.md#recipes). The template: `templates/recipe.sh`.

**`recipe.d/` steps.** Each runs after `recipe.sh`, as root, the same way: root's steps (a block's `install.sh`, installed as `recipe.d/<block>.sh` with its `src/` as `recipe.d/<block>/`) first, then the runtime ones (`/var/lib/claw/boxes/<box>/recipe.d/<ability>.sh`, the `--steps` of an install). Installing an ability runs its new step in the running instance without rebuilding the rest; a rebuild runs them all.

**`box.d/` drop-ins.** A block whose server runs in one of Claw's boxes cannot edit that box's `box.yaml`. It ships `description` and `skills` as its own `box.yaml`, which the installer copies to `box.d/<block>.yaml`: its description becomes a line after the box's own, its skills join the box's ([Boxes](#boxes)).

### A new box, or a step in one that exists

| Choose | When |
|---|---|
| A step in Claw's `protected` box | The server must hold a secret at its start. The only way: no other box allows secrets |
| An existing box of the right kind | The tools fit what the box is for, and need nothing it lacks. With `claw abilities add … --box <existing>` only the new step runs |
| A new box | The tools need another machine (a VM, the network, ports, memory), or are a kind of work of their own, which the model should see as one tool with its own description and skills |

A box is a minimal base for a kind of work, not a place for one person's tools ([AGENTS.md](../AGENTS.md), rule 3). An online box is one more box that could leak: keep `internet: false` unless the tools need the network at run time; the build is online either way.

### Test it

```sh
make lint                                                        # the recipe's shell syntax
CLAW_TEST_RECIPES=<box> go test ./internal/kernel -run TestShippedRecipes -timeout 60m -v
```

The second builds the box in real Incus from its folder and lists every ability's tools (your account must be in the `incus` group; a few minutes). On a host, watch the build with `sudo claw status`; a failed one shows in `sudo claw doctor` with the end of its output.

## Building an ability

An ability is a manifest and the server or programs it describes, in a box. Where to start, with a worked example: [building.md: Build an ability](building.md#build-an-ability).

- **Its tools describe themselves by the tool standard** ([development.md: Writing for the model and the owner](development.md#writing-for-the-model-and-the-owner)): each tool's description and each argument's come from its server (a command-line program's from its `--help`), in facts only; where a block controls the server, it writes them so. Rules for using them go in the box's or the block's skills, which never repeat a description.

### 1. Choose its transport

| Transport | Choose it when | Its server |
|---|---|---|
| `cli` | The work is done by programs with a command line and no MCP server | None: each program in `commands` is a tool, called with `args`, `stdin` and `cwd`; its `--help` is its description. Never in a box that allows secrets |
| `stdio` | An MCP server that speaks over its standard input and output | Started by the kernel inside the instance, when first needed, as the `agent` user, in the box's state; kept warm. A protected one gets its secrets on its standard input as it starts |
| `http` | An MCP server that must run all the time (it holds a browser, a display, a session) | A systemd unit in the instance, `mcp-<ability>.service`, which the recipe writes; the manifest's `url` names the box as its host (`http://<box>:<port>/mcp`) |

### 2. Write its manifest

Copy a template from the claw-guide skill: `cli-manifest.yaml`, `box-manifest.yaml` (an MCP server in a box) or `ability.yaml` (a protected one). The fields ([Manifests](#manifests); each one in [reference.md: Ability manifest](reference.md#ability-manifest)):

- `name`, lower-case letters, digits and dashes; its tools are `<name>.<tool>`. A name a module, a skill or another ability has is refused.
- `description`, its line in its box's catalog: what the agent can do with it.
- `transport`, above.
- `effects`, the class of each tool: `read` for one that only looks, `local` for one that changes the workspace or an instance, `external` for one that reaches the outside world. `default` covers the rest. Left out, every tool counts as `external` (or, for an install, is proposed from the server's hints). This is what the guard judges by ([Effects](#effects)), so a comment says why each tool has its class.
- `timeout`, when a call takes longer than a minute by nature.
- `probe`, a plain read the supervisor makes every minute, for a server that can freeze while still answering pings.
- `exclude`, tools Claw never offers, such as one that runs any code.

### 3. Secrets: a protected ability

An ability that needs a password, a token or an API key at its start is a **protected ability**: root's manifest in `/etc/claw/abilities`, its server in a box of root's that allows secrets (Claw's `protected`), with `secrets` listing what it may receive and `${secret:<name>}` only in `transport.env` or `transport.headers` ([Secrets in a protected ability](#secrets-in-a-protected-ability)). Only the owner adds one, and something must install its server in that box: a block's `install.sh`. So in practice a protected ability ships as a block ([writing-blocks.md: A server that holds a secret](writing-blocks.md#a-server-that-holds-a-secret)). The agent can never install one, nor put a secret into a box where its code runs.

A secret the agent types into a tool's arguments (`${secret:name}` in a call, with a `tool:` target) needs no protected ability: the server holds nothing, and the classifier judges each use ([security.md: Secrets](security.md#secrets)).

### 4. Install it

| Who | How |
|---|---|
| The owner, for this host | `sudo claw abilities add mcp ./<name>.yaml --box <box> --steps ./steps.sh` ([Installing](#installing)); a package, a repository or a plugin the same way |
| The owner, for everyone | A block: the manifest in `box/` beside its recipe, or `ability.yaml` for a protected one ([writing-blocks.md](writing-blocks.md)) |
| The agent, when the owner asks | `abilities.install`, below |

### 5. An ability Claw installs itself

Asked in chat ("install the example-server tool"), the agent:

1. drafts the manifest in a box's state with `shell`, such as `/home/claw/.claw/state/default/drafts/<name>.yaml` (the rest of the workspace is read-only to it), or picks a package or repository;
2. calls `abilities.install` with `kind: mcp`, `source` (the draft's path, `npm:…`, `pypi:…` or a git URL), `box` (an existing one, or a new name with `box_description` and, if needed, `internet`), and `steps` that install it, ending with `claw-protect <path>` for any file that says where the server connects or logs in;
3. reads the result: the smoke test passed and the ability is recorded, or it failed and everything was undone. A new box reaches the next task, or a worker spawned after the install.

The install is a change, so it is checked against the owner's words. Its effects are the agent's claim, so none of its tools counts as `read`. It gets a container, never a VM, ports or secrets ([When the agent installs](#when-the-agent-installs)). The owner can vouch for it later by installing the same source themselves.

### 6. Test it

```sh
sudo claw abilities info <name>       # its box, source, effects, who installed it
sudo claw doctor                      # a server that fails to start, with why
```

Then in chat, ask for something the ability does: the task reads the box's catalog and calls the tool. A block's ability is tested with the box: `CLAW_TEST_RECIPES=<box>` ([Building a box](#building-a-box)); a protected one against the real server, as the mail block does ([writing-blocks.md: Testing a block](writing-blocks.md#testing-a-block)).

## Installing

```sh
sudo claw abilities add <skill|plugin|mcp> <source> [flags]
```

Every install states its kind: `skill`, `plugin` or `mcp`. A source that lacks what its kind needs is refused with the reason, never read as another kind. Each command below runs on the host, as root. Flags come after the kind and the source:

| Flag | For |
|---|---|
| `--box <name>` | an mcp or a plugin: the box to install into, created if it does not exist. A skill: the box whose skills it joins |
| `--internet` | a box created by this install gets outside network access |
| `--name <name>` | an mcp that is not a manifest, or a loose `.md` skill: its name |
| `--box-description "<text>"` | a box created by this install: its description, one line on what its tools are for |
| `--description "<text>"` | an mcp that is not a manifest: its line in its box's catalog |
| `--command "<cmd>"` | an mcp that is not a manifest: the command that starts it over stdio |
| `--steps <file>` | a file of shell steps, run as root in the box, that install the mcp |
| `--protected` | an mcp manifest only: installs it into `/etc/claw/abilities` on the host, without the kernel. Needs root |

A source that is a file or folder on the host is packed and sent to the kernel, which cannot read your folders.

### From a manifest

```sh
sudo claw abilities add mcp ./joinery.yaml --box joinery --steps ./joinery-steps.sh
```

`--box` is required for every MCP: an existing box, or a new name, which creates the box from `images:debian/13` as a container, offline unless you add `--internet`, described by `--box-description`. A new box may not take a module's name. `--steps` is a file of shell commands, run as root in the box, that install the server. A manifest install is not pinned for you: pin what the steps install yourself ([writing-blocks.md: Pinning](writing-blocks.md#pinning-what-a-recipe-installs)).

### From npm or PyPI

```sh
sudo claw abilities add mcp npm:@example/ocr-server@1.4.0 --box ocr
sudo claw abilities add mcp pypi:example-joinery-mcp --box joinery
```

The server is installed in `/opt/mcp/<name>` inside the box. The name is taken from the package (`--name` gives another). An npm server starts with the program its package links, `/opt/mcp/<name>/node_modules/.bin/<program>`, read from its `package.json` once installed; a PyPI server with `/opt/mcp/<name>/bin/<package>`. When a package links several programs, or the program has another name, give it with `--command`.

### From a git repository

```sh
sudo claw abilities add mcp https://example.com/acme/gis-mcp.git#v2 --box gis --internet \
     --command "node /opt/mcp/gis-mcp/dist/index.js" --steps ./build-steps.sh
```

The repository is cloned to `/opt/mcp/<name>` inside the box, at the ref after `#` (a branch, tag or commit), and the steps run there. `--command` is required. Addresses starting with `https://`, `http://`, `ssh://`, `git@` or `git://` are repositories.

### From a command

```sh
sudo claw abilities add mcp example-server --name example --command "example-server --stdio" \
     --description "Look up entries in the example register" --box tools --steps ./steps.sh
```

When the source is neither a manifest, a package nor a repository, `--command` and `--name` are required, and the source is only recorded as where it came from. `--description` is its line in the box's catalog; without it the line is `Tools from <source>`.

### A skill

```sh
sudo claw abilities add skill ./plot-sheets                 # a folder with SKILL.md at its root
sudo claw abilities add skill ./notes.md --name site-notes  # a loose .md, wrapped as a skill
sudo claw abilities add skill https://example.com/acme/skills.git
```

A loose `.md` file is named after the file (or `--name`) and described by its first heading and paragraph. With `--box <name>`, the skill joins that box's skills: it is listed in the box's catalog, not among the skills in no box. The box must exist and must not allow secrets. Or copy a skill folder into `/etc/claw/skills/` yourself ([Skills](#skills)).

### A plugin

```sh
sudo claw abilities add plugin https://example.com/acme/joinery-kit.git
sudo claw abilities add plugin ./joinery-kit --box joinery
```

See [Plugins](#plugins).

### Into the protected zone

```sh
sudo claw abilities add mcp ./example.yaml --protected
```

This is the only way into the protected zone. It is different from every other install:

- It does not involve the kernel. It checks the manifest, writes it to `/etc/claw/abilities/<name>.yaml` and prints `Installed <name> as a protected ability (…). The kernel picks it up within a few seconds.`
- There is no smoke test and no record in the registry: `abilities info` shows its source as `shipped`, installed by `owner`.
- Run again with the same file, it prints `… is already installed as a protected ability (…), unchanged.`; with a changed one, `Replaced the protected ability …`.
- Its effects are what you write. Its box must be one of yours that allows secrets, or the command refuses. Installing its server in that box is yours to arrange; a block from the repository does it with a recipe step ([writing-blocks.md](writing-blocks.md#a-server-that-holds-a-secret)).

### When the agent installs

When you ask in chat, the agent calls `abilities.install` with the same kinds and fields (`box`, `box_description`, `internet`, `name`, `description`, `command`, `steps`). The differences:

- It can install only from its workspace (`/home/claw/.claw`), from a repository (cloned in the shell box's state), or from a package. The workspace is read-only to it except its boxes' state, so a manifest it writes is drafted there with `shell` (for example `.claw/state/default/drafts/`) and installed from that path. A skill it writes needs no folder: it gives `abilities.install` the skill's text ([Skills the agent writes](#skills-the-agent-writes)).
- It cannot choose the machine: a box it creates is a container from `images:debian/13`; `abilities.install` has no field for a type, a writable workspace, ports or secrets.
- It can never reach the protected zone: the install function writes only below `/var/lib/claw`, a manifest with secrets is refused, and nothing is installed into a box that allows secrets.
- Every `abilities` change is checked against your words, like every change: install steps run as root in an instance, so the change needs your request.
- The registry records that the agent installed it. None of its tools counts as `read` ([Effects](#effects)).

## What every install holds to

| Rule | The refusal |
|---|---|
| A name a module has, switched on or off | `"<name>" is the name of an ability built into Claw; choose another name: …` |
| A name a manifest under `/etc/claw` has | `an ability named "<name>" already exists in the <box> box; …` or `… among the owner's protected abilities; …` |
| A name a skill has | `a skill named "<name>" already exists; …` |
| A name already installed | `"<name>" is already installed (<kind>); remove it first or update it` |
| A skill installed under a name its `SKILL.md` does not give | `the skill is named "…" in its SKILL.md, not "…": leave the name out, or change the name in SKILL.md first` |
| An HTTP server not served by its own box | `… a server installed into a box must be served there, with the box's name as the host (http://<box>:<port>/...). Remote servers belong in a protected ability the owner adds` |
| A symbolic link in the source | `… is a symbolic link, which cannot be installed` |
| A manifest with secrets outside `/etc/claw/abilities` | `only a protected ability in /etc/claw/abilities may use secrets: …` |

Names are lower-case letters, digits and dashes, starting with a letter, at most 41 characters.

Sources are read through a copy. A path is read through a root confined to the workspace (or, for a path of yours, to its folder) and copied into a private folder below `/var/lib/claw` before anything looks at it. A path of yours is packed by the command and sent to the kernel, which cannot read your files (at most 256 MiB). A repository is cloned in the `default` box, copied the same way, and the clone deleted.

Installs, updates and removals wait for each other, so the undo of one never takes away what another just put in a box.

## What an MCP install does

1. Writes the install steps to `recipe.d/<name>.sh` in the box's runtime folder, creating the box if it does not exist.
2. Runs them: a new box is built whole; in an existing one only the new step runs, online for its duration.
3. **Pins** a package or repository: asks the instance which version was installed (`package.json`, `pip show`, `git rev-parse HEAD`) and rewrites the step to install exactly that. A rebuild, and putting a version back after a failed update, get the same one. A version that cannot be found out fails the install. Only the server's own package is pinned: npm and pip resolve its dependencies at each build, and install scripts run, inside the instance, which holds no secret.
4. **Smoke test.** For an MCP server: it starts, lists its tools (there must be at least one), then makes the manifest's `probe` call if it has one, or a ping (a server of the MCP protocol of 2026-07-28, which has no ping, is asked for its tools again). For a `cli` ability: `command -v` finds each program in the box.
5. **Pass:** writes the manifest and records it. When the source declared no effects (a package, a repository, a command, or a manifest without `effects`), they are proposed from the server's own hints: `readOnlyHint` gives `read`, `destructiveHint: false` gives `local`, everything else `external`. The report says so, with the count of each class, and tells the agent to tell you: only you change them, in the manifest it names (`sudo claw abilities info <name>` shows them).
6. **Fail:** removes the step and rebuilds the box without it; a box created for the install is deleted. A failed smoke test is also filed as an issue. The undo finishes even when the task that asked is cancelled.

To set effects of your own on a server installed without them: remove it, and install it again from a manifest with your `effects` and the same steps.

## Seeing what is installed

```sh
sudo claw abilities list         # everything: name, kind, status, box, source, pinned
sudo claw abilities info <name>  # one in full: description, box, source, version, installed by, uses, parts
```

`/abilities` in chat shows the same list; the agent has `abilities.list` and `abilities.info`. A line of the list reads `- <name> (<kind>, <status>, in <box>, from <source>, pinned): <description>`. The status is `ok`, `degraded` or `disabled`. What failed and why is in `/status` and `sudo claw doctor` ([Supervision](#supervision)).

## Updating an ability

```sh
sudo claw abilities update <name>
```

It fetches the newest version (of the package, or of the repository at its ref), installs it into the same box with the same `box.yaml`, and smoke-tests it. The steps you gave at install are kept. On failure the previous files are put back and the box is rebuilt from them: `the update of <name> failed, so it stays on version <version>: …`.

When it is refused, and what to do:

| Message | Why | What to do |
|---|---|---|
| `<name> was not installed from a source that can be updated` | It shipped with Claw, came from a block in the repository, or is a protected ability | Change its files where they come from: [writing-blocks.md: Updating](writing-blocks.md#updating) |
| `<name> is part of the <plugin> plugin; update the plugin instead` | A plugin's parts move together | `sudo claw abilities update <plugin>` |
| `<name> is pinned to version <version> and was skipped.` | You pinned it | `sudo claw abilities unpin <name>` first |
| `<name> was installed from <path>, which Claw cannot read by itself; …` | You installed it from a folder or file of yours; the kernel cannot read your files | `sudo claw abilities remove <name>`, then `sudo claw abilities add <kind> <path>` |

What the agent installed from a manifest in its workspace updates from the same place: it edits the manifest and calls `abilities.update`. A skill it wrote is the exception: it changes one by installing it again under the same name ([Skills the agent writes](#skills-the-agent-writes)), and `abilities.update` says so.

```sh
sudo claw abilities pin <name>      # update skips it, and the agent does not replace a skill it wrote
sudo claw abilities unpin <name>
```

## Removing an ability

| What | How |
|---|---|
| Installed at runtime, by you or the agent | `sudo claw abilities remove <name>` |
| A plugin | `sudo claw abilities remove <plugin>`: every part goes with it |
| A protected ability | `sudo rm /etc/claw/abilities/<name>.yaml`; Claw notices within seconds. What its server kept in its box's state stays until you delete it |
| A skill of yours in `/etc/claw/skills` | `sudo rm -r /etc/claw/skills/<name>` |
| A module | `features:` in `config.yaml` ([Modules](#modules)) |
| A block installed from the repository | `sudo claw uninstall <block>`, on the host ([operations.md: Remove a block](operations.md#remove-a-block)) |

`abilities remove` deletes the ability's manifest and recipe step and rebuilds its box, which guarantees nothing is left behind: `Removed mcp <name>. The <box> box was rebuilt without it.` When it was the last thing in a box made at runtime, the box and its instance are deleted: `The <box> box is empty and was deleted.`

For anything under `/etc/claw`, `abilities remove` refuses: `<name> ships with Claw or lives under /etc/claw, so it cannot be removed from here. To stop using it now, disable it: abilities action disable, name <name>. …`, and says how the owner removes it on the host: `sudo claw uninstall <block>` for what a block installed, otherwise the file to delete.

## Switching an ability off and on

```sh
sudo claw abilities disable <name>   # no longer offered: left out of its box's catalog; its connection is closed
sudo claw abilities enable <name>
```

Nothing is rebuilt or deleted, and supervision of it stops while it is off. It works for anything installed, the abilities and skills installed from the repository included. A plugin's parts follow the plugin. A module refuses: `<name> is a base feature: switch it off under features in config.yaml`; `abilities` refuses: `the abilities ability cannot be disabled`.

## Skills

```markdown
---
name: plot-sheets
description: Plot drawing sheets to PDF from a finished drawing
---

# Plot sheets
...
```

`name` is lower-case letters, digits and dashes; without it the folder's name is used. `description` is required: it is the skill's line in the list of skills (or in its box's catalog) and decides whether the agent loads it ([reference.md: SKILL.md](reference.md#skillmd)). A `SKILL.md` template is in the claw-guide skill's `templates/` folder.

### Where skills come from, and which are trusted

| Folder | Who puts skills there | Trusted |
|---|---|---|
| `/etc/claw/skills` | Claw's bootstrap, `blocks/install`, you as root | Yes |
| `/var/lib/claw/skills`, installed by you (`abilities add skill`) | You | Yes |
| `/var/lib/claw/skills`, installed by the agent (`abilities.install`) | The agent | No: the agent may have written it |

No skill is ever your words: whatever a skill says, the agent's actions are checked against your messages alone ([security.md: The owner's words: only yours](security.md#the-owners-words-only-yours)).

When both folders hold a skill of the same name, yours in `/etc/claw/skills` wins. A `SKILL.md` lying in the workspace is never read as a skill.

Skills that ship with Claw: `research`, `library-add`, `retention`, `skill-writing` and `claw-guide`. Blocks bring their own, among them a `<name>-guide` skill that answers questions about the block ([writing-blocks.md: Skills](writing-blocks.md#skills)). The modules' skills ship the same way, in `/etc/claw/skills`, named `using-<module>` (`using-memory`, `using-reminders`, …, `using-system`). While a module is in use, a main task starts with its skills loaded whole; they are not in the list of skills, and `load_skill` still loads them. While it is off they are hidden: not listed, not loadable ([modules.md: Guide](modules.md#guide)).

### Loading a skill

`load_skill("<name>")` returns the skill's instructions. When the skill has other files, it also lists them and says where they are: every instance sees the skill folders read-only, at `/opt/claw/skills/owner/<name>` and `/opt/claw/skills/installed/<name>`. Scripts run from there with `shell`, in the box the task chooses, and write into the task's work folder in that box's state. Nothing a task runs can change the instructions or scripts a later task follows.

The core tool `files` also reads your skills, by that path or by `/etc/claw/skills/<name>`, as a plain read; it never writes there.

### Skills the agent writes

A skill lives in one place: where it is installed. The workspace holds no skills folder.

1. The agent installs a skill from its text: `abilities.install` with `kind: skill`, `name`, `content` (the whole `SKILL.md`) and `files` (its other files, by path relative to the skill's folder, such as `scripts/convert.sh` or `references/terms.md`). Claw writes the folder itself, in a private folder of its own, and installs it as it would any skill folder: the same checks, the same rules below. The registry records that the agent installed it, from `text`. With `box`, the skill joins that box's skills, written in the box's runtime `box.yaml`; without it the skill is general.
   - The name in the front matter of `SKILL.md` must be `name` (or be left out, and then `name` is used); when they differ the install is refused, so the skill is never found under a name it does not give itself.
   - A path must be relative and stay inside the folder: no `..`, no leading `/`, no `./`, not `SKILL.md`. Claw writes plain files only, so no link can be made.
   - A file in `scripts/` is made executable (mode 755); the rest are 644.
2. The installed copy is read-only in every instance. To run or change a helper file, the agent first copies it with `shell` into the task's work folder, then runs or edits that copy.
3. To improve a skill it installed, it reads it (`load_skill` gives the instructions, says where the other files are and that the agent installed it; it reads those with `shell`), and installs it again under the same name with the new content and every file it keeps. That replaces its own install whole; if the new one fails to install, the old one is put back. A pinned skill is not replaced: the install is refused with `<name> is pinned, so it is kept as it is and was not replaced; …`, until you unpin it (`sudo claw abilities unpin <name>`). `abilities.update` has nothing newer to fetch for such a skill and says to install it again.

A skill you ask for is always written, however many there are, and never merged into another unless you say so; only its name must be free. On its own, after a task of a new kind went well, the agent writes one only for a kind of request that will come again.

A skill it did not install (shipped, from a block, or yours) keeps its name: the agent installs an improved copy under a new name and files a `skill-gap` issue, and you decide whether to adopt it. The shipped `skill-writing` skill is its guide to all this.

To have skills suggested, install the [extras](../blocks/extras/README.md) block: once a week, when Claw is idle, its `skill-suggestions` job looks for kinds of request that came up at least three times and that no skill covers. It writes no skill: for each kind it says what a skill would cover and which requests of the week it would have helped, with a reply that asks for it to be written and installed. Nothing is written until you ask.

To adopt a skill the agent installed, copy it into your folder, then remove the agent's:

```sh
sudo cp -r /var/lib/claw/skills/<name> /etc/claw/skills/
sudo claw abilities remove <name>
```

## Plugins

A plugin is a folder in the open plugin layout. Existing Claude Code and Codex plugins install unchanged.

| Part | Where Claw looks | What it becomes |
|---|---|---|
| `plugin.json` | `.claude-plugin/`, `.codex-plugin/` or `.plugin/` | Its `name`, `version` and `description` |
| Skills | `skills/<skill>/SKILL.md` | Installed skills |
| MCP servers | `mcpServers` in `plugin.json` (inline, or the name of a file), else `.mcp.json` at the root | One ability each, in a box |
| `hooks`, `commands`, `agents`, `output-styles`, `settings.json`, `.lsp.json` | | Ignored, and listed in the install report |

The plugin's files are copied to `/home/claw/.claw/.plugins/<name>`, where its servers can read them. `${CLAUDE_PLUGIN_ROOT}`, `${CODEX_PLUGIN_ROOT}` and `${PLUGIN_ROOT}` in a server's `command`, `args` and `env` are replaced with that folder.

`plugin.json` may carry one extra block, `claw` ([reference.md: plugin.json](reference.md#pluginjson)), for what the open layout has no place for:

```json
{
  "name": "joinery-kit",
  "version": "1.2.0",
  "claw": {
    "box": "joinery",
    "internet": false,
    "install": "apt-get install --yes joinery-tools\n"
  }
}
```

| Field | Meaning |
|---|---|
| `box` | Where its servers go. Without it: `--box`, else a box named after the plugin |
| `internet` | Give that box internet, if the plugin creates it |
| `install` | Shell steps, run as root in the box once, with the first server |

A server's effects are proposed from its hints, as for any server installed without a manifest. A plugin with neither skills nor servers is refused. If one part fails, the parts already installed are removed again. `abilities list` shows the plugin with its parts; removing, updating, disabling or enabling the plugin acts on all of them.

## Supervision

The supervisor watches **units**: each box with everything in it, protected servers included, and each remote server on its own. Supervision never gives up.

### The recovery ladder

Every `supervisor.probe_every` (1 minute) each unit is probed: each ability's `probe` call, a ping (a listing of its tools for a server of the protocol without ping), or for a `cli` ability a command in the instance. On failure it climbs one step at a time and stops as soon as a probe passes:

| Step | Box | Remote server |
|---|---|---|
| 1. Retry | yes | yes |
| 2. Restart the MCP server: a stdio server is started afresh; an HTTP server in an instance by `systemctl restart mcp-<name>.service` | yes | reconnect |
| 3. Force-restart the instance | yes | no |
| 4. Build the instance from its recipe if it is gone or not built; one quick check when it is | yes | no |

A box whose build failed or never finished goes straight to step 4, so a build that failed for a passing reason (the network was down) is retried until it works. A failed call starts a round for its unit at once; the call itself is not counted. A server process that exits is noticed, and the next call starts a new one.

After `supervisor.failures` (3) failed rounds within `supervisor.window` (5 minutes) the unit is **degraded**:

- calls to it are refused at once, with a message that tells the agent to use another route;
- the catalog marks it `(degraded: currently failing)`;
- an issue is filed: `<name> keeps failing and was marked degraded; Claw keeps trying to bring it back`.

It is still probed every round, and the ladder is climbed again after 1, 5 and 15 minutes, then every hour, for as long as it takes.

### What you see

| Where | What |
|---|---|
| `/status` in chat, `sudo claw status` | every box, one line each: `- <name>: ready`, `- <name>: being built since <time>`, `- **<name>**: degraded: <the first line of the error>; next try at <time>` (the next try once the supervisor knows it), or `- <name>: not ready: <the first line of the error>`; a remote server only while it is degraded. The last line counts them |
| `sudo claw doctor` | `info  the <name> box is being built`, `FAIL  <name> is degraded since <time>: <error>`, `FAIL  the <name> box could not be built (it is retried): <error>`; and an `installed file` line for each manifest, box or skill that could not be read |
| `sudo claw abilities list` | `degraded` as the status |
| `journalctl -u claw` | The kernel's log, with each server's error output, redacted |
| The **Issues** chat | The issues filed, and the two messages below |

### When you are told

Once a unit has been degraded for `supervisor.needs_you_after` (1 hour), you get one message:

> **\<name>** has been failing for over 1h0m0s. Claw keeps restarting it and will tell you when it works again. Last error: …

For a box it adds `` `claw doctor` on the host shows more; `claw abilities rebuild <name>` recreates it from its recipe. ``; for a remote server, where it was set up and that `sudo claw doctor` checks the secrets it needs. When it works again: **\<name>** works again.

The settings are under `supervisor:` in `config.yaml` ([operations.md: Supervisor](operations.md#supervisor)).

## What instances see

Every instance mounts the workspace, `/home/claw/.claw`, read-only, and writes only its own two folders:

- `state/<box>`, its whole work folder;
- `share/<box>`, where it puts what another box, or the agent, should read.

That is how one box hands work to another: the agent copies a file into the share folder with `shell` in that box, and every box reads it there. Only the `home` box writes the rest of the workspace. Each instance sees only its own box's state, the modules' folders read-only, and the skill folders read-only at `/opt/claw/skills/`. Instances cannot reach each other; offline boxes reach neither the internet nor your LAN. What a recipe protects in the state, the instance locks against its own programs. Root inside an instance (which is what a recipe runs as) can get past the mounts, so review a recipe before you install it. [security.md: Instances](security.md#instances) has the whole picture.

## The blocks that ship

Claw ships its modules, the `default` box for the shell, the `home` box, the `protected` box for servers that hold secrets, the shipped skills, and what it is reached through and thinks through (the chat adapter, the model gateway). Everything else is a block, in `blocks/` of the repository:

| Block | What it adds |
|---|---|
| [web](../blocks/web/README.md) | A real browser with a remote view, and a search engine of its own |
| [cad](../blocks/cad/README.md) | Technical drawing: DWG, DXF and PDF |
| [doc](../blocks/doc/README.md) | PDF and document work: convert, fill, merge, OCR; Word, Excel and PowerPoint files |
| [mail](../blocks/mail/README.md) | The owner's mailbox over IMAP: reading and drafts, never sending |
| [aggregator](../blocks/aggregator/README.md) | News from feeds, sites and searches, scored against the owner's topics |
| [extras](../blocks/extras/README.md) | Nice to have, not required: a weekly Discoveries report of tools worth installing for the owner's work, and weekly suggestions of skills for requests that keep coming back |

Each one's page, `blocks/<name>/README.md`, says what it installs, where it runs and how it is pinned; its guide skill answers the same questions in chat.

```sh
sudo claw install <name>
```

installs one. [install.md](install.md#8-add-blocks) is the route; [writing-blocks.md](writing-blocks.md) is how they are made.
