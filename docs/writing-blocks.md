# Writing a block

A block is a package that gives Claw new abilities (tool servers, each with its manifest), or skills and jobs, with everything they need, kept apart from Claw: a folder in `blocks/<name>/` of the repository, installed with `sudo claw install <name>` and removed with `sudo claw uninstall <name>` (from a checkout, `sudo bin/claw install <name>`: see [Installing](#installing)). Claw's binary names no block, so adding or changing one never needs a new binary: the running kernel picks each part up by itself.

This document takes you from an empty folder to an installed block. Whether you need a block at all, or only a skill, a job, an ability or a module, and how the parts fit: [building.md](building.md). How a box is built and how an ability is written, step by step: [abilities.md: Building a box](abilities.md#building-a-box) and [Building an ability](abilities.md#building-an-ability); every field of every file is in [reference.md](reference.md).

## In this page

- [The blocks that ship](#the-blocks-that-ship)
- [The standard](#the-standard)
- [Its own box, or protected](#its-own-box-or-protected)
- [The folder](#the-folder)
- [Choosing a name](#choosing-a-name)
- [A worked example](#a-worked-example)
- [Recipes](#recipes)
  - [Where a box writes](#where-a-box-writes)
  - [Exposing a port](#exposing-a-port)
  - [Protecting configuration](#protecting-configuration)
- [Pinning what a recipe installs](#pinning-what-a-recipe-installs)
- [A server that listens over HTTP](#a-server-that-listens-over-http)
- [A server that holds a secret](#a-server-that-holds-a-secret)
- [Skills](#skills)
- [Jobs](#jobs)
- [What the tests enforce](#what-the-tests-enforce)
- [Testing a block](#testing-a-block)
- [Installing](#installing)
- [Updating](#updating)
- [Uninstalling](#uninstalling)

## The blocks that ship

Read these before you write your own. Each shows one shape.

| Block | Shape | Look at |
|---|---|---|
| `doc` | A box with command-line programs (`cli` transport), pinned `.deb` | `blocks/doc/box/` |
| `cad` | A box with a stdio MCP server from a pinned AppImage, a systemd service for its display, a skill | `blocks/cad/` |
| `web` | A VM box with an HTTP MCP server as `mcp-browser.service`, npm and Python packages pinned by hash in `box/src/`, two skills | `blocks/web/` |
| `mail` | A protected ability whose server runs in Claw's `protected` box: `install.sh`, its step there, installing from the npm lockfile in `src/`; secrets, a job, a guide skill with `docs/` | `blocks/mail/` |
| `aggregator` | An online container with services of its own (Miniflux and its PostgreSQL, SearXNG), its own Python MCP server in `box/src/`, tested in the build, models pinned by checksum, a timer, its settings in a protected `config.yaml` shown by its `config` tool, a skill that makes jobs whose check needs no model, two skills in all. The best example of [the standard](#the-standard) | `blocks/aggregator/` |
| `extras` | No box and no server: only jobs and skills, each job loading a skill that ships | `blocks/extras/` |

What each one is, installs and needs is in its own `README.md` (`blocks/<name>/README.md`). This document is about how they are built.

## The standard

Every block follows these rules. Check a change against them before you call it done. When this list and a block disagree, fix the block, or change the list on purpose. [What the tests enforce](#what-the-tests-enforce) checks what a test can; how a description or a message reads is checked by review. How a message to the owner reads is in [development.md: Writing for the model and the owner](development.md#writing-for-the-model-and-the-owner).

### The folder and its names

- **One folder, one of two shapes:** its own box, `box/`, with the files its recipe installs from in `box/src/`; or a step in one of Claw's boxes, `install.sh` and `src/`, with an `ability.yaml` naming the box ([Its own box, or protected](#its-own-box-or-protected)).
- **The block** is one lower-case word, or words joined by dashes: `blocks/<name>/`. Its own box has the same name.
- **Its guide skill** is `<name>-guide`.
- **A server that runs all the time** is the systemd unit `mcp-<ability>` in the instance, so the supervisor can restart it.
- **A job** is `jobs/<job>.yaml`, named after what it does.
- **The secrets it asks for are in `secrets.yaml`:** every secret its `ability.yaml` names, each with its target and a line saying what it is and where the owner gets it. The owner sets them with `sudo claw secret setup` ([reference.md: Secret requests](reference.md#secret-requests)).
- **Owner-specific setup never ships:** no accounts, links, feeds or topics of one person.

### Where it keeps things

- **A box writes only its own `state/<box>/`** (its whole work folder: home, configs, caches, downloads, exports) **and `share/<box>/`**, the files it shares on purpose. Nothing else in the workspace ([Where a box writes](#where-a-box-writes)).
- **Its settings are `config.yaml`** in its box's state, `/home/claw/.claw/state/<box>/`, protected with `claw-protect`. Always `config.yaml`, never `settings.yaml` or another name.

### Its settings

A block with a server of its own keeps its settings this way; the aggregator is the example. A block that runs another project's server keeps that server's configuration in the server's own files and format ([abilities.md: Configuration](abilities.md#configuration)).

- **Every number goes in `config.yaml`:** values the owner may tune (times, schedules, thresholds, retention) and internal limits (text clipping, list sizes, chunk sizes, timeouts). Nothing that sets behaviour needs a rebuild to change.
- **Every key has a comment** saying what it does and its unit.
- **Defaults live in the code.** The file written at the first build lists every key with exactly that default.
- **A missing key or file is the default.** An unknown key or a bad value keeps the default, or the last good file, and is reported: in its `config` tool, and as a warning from its listing tool. Never silently ignored.
- **A changed file applies without a restart or a rebuild:** it is read again when it changes. A timer ticks often and decides from the settings whether its work is due.
- **A tool named `config` shows it** (`aggregator.config`): the file, the values in force and any problem. Never `settings`.
- **Only the owner changes it,** through Claw, after their yes in chat. The agent never changes it on its own.

### Its box's contract

- **Its own box says what it is for:** `box/box.yaml` carries `description`, one line that becomes the box's tool's description (what the agent can do with it, not how it is built), and `skills`, the block's skills about the box, by name, its guide among them.
- **A block that runs in one of Claw's boxes ships its part of that box's contract:** a `box.yaml` at the top of its folder, holding only `description` (one line on what its tools do there) and `skills` (its skills). The box's own `box.yaml` is Claw's, so the installer copies the block's, as root, to `/etc/claw/boxes/<box>/box.d/<name>.yaml`. Its skills join the box's, and its description follows the box's own, headed by the block's name ([abilities.md: Boxes](abilities.md#boxes)). A test holds every such block to it.

### The manifest

- **Every effect is declared:** a tool that only looks is `read`; everything else is `local` or `external`, and is checked against the owner's words. A comment says why.
- **A probe is a plain read that writes nothing,** safe to call every minute.

### Tools

These hold for a block's own server, and for a module's tools ([modules.md: The standard](modules.md#the-standard)). A block that runs another project's server keeps that server's tool names.

- **Names are short lower-case words joined by `_`** (`add_feed`, `feeds`, `config`).
- **The description starts with what the tool does,** in one sentence, then what it needs.
- **Results lead with the point,** then the details.
- **Things are named as the owner knows them:** a title, an address, a person, a file. An internal id may appear beside the name, never alone. A tool that takes an item accepts its name or address, not only its id.
- **A change says what it changed,** by name.
- **Errors say what to do next.**
- **Adding checks what is there:** a tool that adds an item refuses, or reports, one that already exists rather than adding it twice.

### The recipe

- **Everything is pinned:** releases by version and SHA-256, packages by lockfile or hashes; nothing installs at start-up ([Pinning what a recipe installs](#pinning-what-a-recipe-installs)).
- **Long-running units restart forever:** `Restart=always`, `RestartSec=2`, `StartLimitIntervalSec=0`.
- **Settings that say where a program connects or logs in are protected** with `claw-protect` ([Protecting configuration](#protecting-configuration)).
- **Nothing runs on the host.** A server that needs a secret is a step in the `protected` box.
- **Fixed files a recipe installs from live in `src/`,** never pasted into the script. A file the recipe fills with build-time values (the agent's user id, a port) may be written by the recipe itself.

### Jobs

- **The goal says when to stay quiet:** a run with nothing worth reporting ends with kind `nothing`.
- **Reports name things,** lead with what needs the owner, and go to the job's own chat.
- **A `check` of plain reads** makes a quiet run cost no model call.
- **The role fits the work:** `fast` for routine runs; a run that finds something deep hands it to a worker on `default` or `smart`.
- **The schedule is in the job file,** which the owner changes without a rebuild.

### Its documents

- **`README.md`** has these sections, in this order: What it installs, Install, Set it up, Update, Remove.
- **`docs/`** holds what needs more (setup, troubleshooting). The installer copies it into the guide skill, so the owner and the agent read the same text.
- **The guide skill** has these sections, in this order: What it is, What it adds, Where it runs, Setting it up, What it changes in Claw, Safety (or Safety and …), When it fails, Updating, Removing it, More detail (when it has `docs/`), How to answer. A block adds its own sections between these when it needs them, such as its settings.

## Its own box, or protected

| Choose | When | You write |
|---|---|---|
| **Its own box** | Almost always. The server needs no secret, or the agent can type its secret into it with a placeholder | `box/`: `box.yaml`, `recipe.sh`, one manifest per server |
| **Protected** | The server must hold a secret at its start: a password, a token in its environment or headers | `ability.yaml` naming `box: protected`, `box.yaml` (its part of that box), and `install.sh`, the step that installs the server there, with the files it installs from in `src/` |

A server in its own box runs in a disposable instance that holds no secret and is rebuilt from its recipe. A protected ability's server runs in Claw's `protected` box, a virtual machine where secrets are allowed and no code of the agent's runs: no shell, nothing installed at runtime. Nothing of a block runs on the host. [security.md: Zones](security.md#zones) says why.

## The folder

Every part is optional. The installer installs what the folder has:

| Part | Installed as |
|---|---|
| `README.md` | Not installed: the block's page for people, with the sections [the standard](#the-standard) lists |
| `box/` | The box `<name>`, copied to `/etc/claw/boxes/<name>`. The kernel builds it. Its `src/` holds the files the recipe installs from |
| `install.sh`, `src/` | Its step in the recipe of one of Claw's own boxes (`default`, `home`, `protected`), the one `ability.yaml` names: `/etc/claw/boxes/<box>/recipe.d/<name>.sh`, and `src/` beside it as `recipe.d/<name>/`. The kernel rebuilds that box with them. Its part of that box's contract is its `box.yaml` (below) |
| `box.yaml` | Required when the ability runs in one of Claw's boxes: its description and skills there, a drop-in copied to `/etc/claw/boxes/<box>/box.d/<name>.yaml` |
| `ability.yaml` | A protected ability, through `claw abilities add mcp ability.yaml --protected`, as `/etc/claw/abilities/<name>.yaml`; one already there that differs is kept |
| `secrets.yaml` | Not installed: the secrets it asks the owner to set, each with its target and a line on what it is. Every install hands it to `claw secret request --from`, which files a request for each one not set yet; the owner sets them with `sudo claw secret setup` ([reference.md: Secret requests](reference.md#secret-requests)). Required for every secret its `ability.yaml` names |
| `skills/<skill>/` | `/etc/claw/skills/<skill>` |
| `docs/` | Its longer documents (setup, troubleshooting), copied into its guide skill as `/etc/claw/skills/<name>-guide/docs/`: the owner reads them in the repository, the agent in the skill |
| `jobs/*.yaml` | `/etc/claw/jobs/`, root's: the agent cannot change them |

```
blocks/<name>/
  README.md
  box/
    box.yaml
    recipe.sh
    <server>.yaml                      one manifest per server
    src/                               what the recipe installs from
  skills/
    <name>-guide/SKILL.md
  docs/
    setup.md
  jobs/
    <job>.yaml
  ability.yaml                         protected only
  secrets.yaml                         the secrets it asks for; required with an ability.yaml that names any
  box.yaml                             protected only: its part of the protected box
  install.sh                           protected only: its step in the protected box
  src/                                 protected only: what the step installs from
```

The test refuses anything else in the folder: the installer would leave it behind unnoticed. The installer refuses a block whose `ability.yaml` names a box that is neither one of Claw's nor its own `box/`:

```
Cannot install <name>: the box "<box>" is not available. A block installs into one of Claw's boxes (default, home, protected) or provides its own in box/.
```

A skeleton to copy is in the claw-guide skill: `templates/block/` (in the repository `etc/skills/claw-guide/templates/block/`; on the host `/etc/claw/skills/claw-guide/templates/block/`).

Copy it to `blocks/<name>/`, rename every `example` in it to your block's name ([Choosing a name](#choosing-a-name)), delete the parts you do not need, and rewrite its `README.md` for your block.

The other files in `templates/` are single files with every field explained: `box.yaml`, `recipe.sh`, `box-manifest.yaml`, `cli-manifest.yaml`, `ability.yaml`, `SKILL.md`, `job.yaml`.

## Choosing a name

The folder's name is the block's name, and its box's. It must:

- be lower-case letters, digits and dashes, starting with a letter, at most 41 characters. The installer accepts a leading digit, but the kernel does not take it as a box or ability name;
- not be a word that appears anywhere in what Claw ships: its Go strings and comments, `etc/`, the prompts, the core skills. `TestClawNamesNoBlock` treats every block's name, and the name in each of its manifests, as a word Claw must never say, so a block called `example` or `notes` fails it. Choose something specific, such as `example-tool`;
- not be `litellm` or `offline-net`: the units `claw-litellm.service` and `claw-offline-net.service` are Claw's own.
- not be `default`, `home` or `protected` when it has a `box/`: those are Claw's own boxes, and the installer refuses a block's box that would replace one (`Cannot install <name>: its box/ would replace Claw's own box <name> …`). A block that runs in one of them is a step in it (`install.sh`, `box.yaml`).

Its skills need names of their own too: the installer refuses a block skill named like one of Claw's own skills, the folders of `etc/skills/` (`using-jobs`, `claw-guide` and the rest), before it installs anything (`Cannot install <name>: its skill <skill> is named like one of Claw's own skills …`).

A block's `ability.yaml` (a protected ability) must have the folder's name. A manifest in `box/` may have another (the `web` block's server is `browser`).

## A worked example

An invented block with a box of its own, `example-tool`: a stdio MCP server, `example-mcp`, from a release file, with a guide skill and a job. Every file below passes `go test ./blocks/ ./internal/base/jobs/ .` and installs with the real installer; the release itself does not exist.

### The folder

```
blocks/example-tool/
  README.md
  box/box.yaml
  box/recipe.sh
  box/example-tool.yaml
  skills/example-tool-guide/SKILL.md
  jobs/example-tool.yaml
```

### box.yaml

```yaml
# The example-tool box: the example register's server.
# It needs no outside network access.
description: Look up, add and change entries in the example register
skills: [example-tool-guide]
type: container
image: images:debian/13
internet: false
```

`description` is the box's tool's description: one line on what the agent can do with it. `skills` names the block's skills; the agent sees them in the box's catalog ([abilities.md: A box's catalog](abilities.md#a-boxs-catalog)). Use a container unless the tools face hostile content (the browser is a VM for that reason). Keep `internet: false` unless the tools need it at run time: the build is online either way. Add `cpu`, `memory` and `disk` for a heavy program.

### recipe.sh

```bash
# Recipe of the example-tool box. It runs as root in a fresh instance,
# after the base setup that every box gets.

readonly EXAMPLE_VERSION=1.4.0
readonly EXAMPLE_SHA256=0000000000000000000000000000000000000000000000000000000000000000
readonly EXAMPLE_URL="https://example.com/releases/example-mcp-${EXAMPLE_VERSION}-linux-x86_64.tar.gz"

apt-get update
apt-get install --yes --no-install-recommends ca-certificates curl

# The release is pinned by version and checksum.
workdir=$(mktemp --directory)
curl --fail --silent --show-error --location --output "${workdir}/example-mcp.tar.gz" "${EXAMPLE_URL}"
echo "${EXAMPLE_SHA256}  ${workdir}/example-mcp.tar.gz" | sha256sum --check --quiet
tar --extract --gzip --file "${workdir}/example-mcp.tar.gz" --directory /usr/local/bin example-mcp
rm --recursive --force "${workdir}"

example-mcp --help >/dev/null

apt-get clean
```

The last command before `apt-get clean` proves the program runs, so a broken download fails the build rather than the first call. The checksum is the real file's: `sha256sum example-mcp-1.4.0-linux-x86_64.tar.gz`.

### The manifest

`box/example-tool.yaml`:

```yaml
name: example-tool
description: Look up, add and change entries in the example register
transport: {kind: stdio, command: example-mcp, args: ["--stdio"]}
# Looking is read; changing an entry changes only the register's file in
# the box's state, so it is local.
effects:
  default: local
  list_entries: read
  get_entry: read
timeout: 2m
probe: {tool: list_entries}
```

- The `description` is its line in the box's catalog: say what the agent can do with it, in one line.
- Give every tool its class. Name the ones that only look `read`; put `default: external` when anything may reach the outside world, and list the harmless ones. A comment says why.
- Add a `probe` only when a ping would not notice the program hanging, and only with a tool that is harmless to call every minute and writes nothing: it runs all day. The manifest is refused unless the tool is declared `read` and its `args` name no web address: the probe must be a plain read, a call the guard would let through unchecked.

### The guide skill

Every block brings its own help: a skill named `<name>-guide` that answers the owner's questions about it. `skills/example-tool-guide/SKILL.md`, cut down:

```markdown
---
name: example-tool-guide
description: Questions about the example-tool block - what it adds, setting it up, why it fails, updating or removing it
---

# Example tool: the block's guide

Use this when the owner asks about the example-tool block itself.

## What it adds

One ability, `example-tool`, in the box of the same name.

## Updating

The owner changes the version and checksum in `blocks/example-tool/box/recipe.sh`, then:

    sudo claw install example-tool
    sudo claw abilities rebuild example-tool
```

A full guide has the sections [the standard](#the-standard) lists, in its order; the template's `skills/example-guide/` has them all. Longer material goes in the block's `docs/`, which the installer copies into the guide's folder. See [Skills](#skills).

### The job

`jobs/example-tool.yaml`:

```yaml
name: example-tool
schedule: "0 8 * * 1-5"
mode: read
prompt: >-
  Tell me about entries in the example register that changed since
  yesterday. Post your report in the "Register" chat (report with
  chat Register).
check:
  - tool: example-tool.list_entries
```

See [Jobs](#jobs).

### Check it, then install it

```sh
make lint                  # shell syntax of the recipe, among the rest
make test                  # blocks_test.go and the job and naming tests
CLAW_TEST_RECIPES=example-tool go test ./internal/kernel -run TestShippedRecipes -timeout 60m -v
make build && sudo bin/claw install example-tool
```

The installer prints one line per part:

```
changed  box example-tool (the kernel builds it, or rebuilds it when its recipe, files or definition changed)
changed  skill example-tool-guide
changed  job example-tool
```

The kernel builds the box within seconds of the folder appearing. `sudo claw status` shows it being built; `sudo claw abilities list` then lists `example-tool`.

## Recipes

A recipe runs as root in a fresh instance, after `base.sh`, as one script fed to `bash -euo pipefail`: the first failing command stops it, and so does an unset variable. It has 45 minutes. When it fails, the error holds its whole output.

It runs with these variables ([reference.md: Recipes](reference.md#recipes)):

| Variable | Value |
|---|---|
| `CLAW_UID`, `CLAW_GID` | The kernel's user and group ids, which the `agent` user in the instance shares |
| `CLAW_BOX` | The box's name |
| `CLAW_WORKSPACE` | `/home/claw/.claw`, the shared workspace: the instance reads all of it |
| `CLAW_STATE` | `/home/claw/.claw/state/<box>`, the box's state: its whole work folder, kept across rebuilds |
| `CLAW_SHARE` | `/home/claw/.claw/share/<box>`, the box's share folder |
| `CLAW_CACHE_DIR` | `CLAW_STATE/.cache`, where caches go |
| `CLAW_SRC` | Only for a recipe or step that brings files: `/opt/claw/src` (the recipe's `src/`) or `/opt/claw/src/<step>` (a step's) |
| `DEBIAN_FRONTEND` | `noninteractive` |

**Files a recipe installs from.** Fixed code, configuration and unit files go in `src/` beside `recipe.sh` (for a step, `src/` beside `install.sh`), as ordinary files, not pasted into the script. A file the recipe fills with build-time values, such as a unit naming the agent's user, may be written by the recipe. Before the script runs, Claw copies them into the instance at `$CLAW_SRC`, root's and read-only to the agent user: a copy, not a mount. They are part of the box's fingerprint, so an edit to one rebuilds it. Only boxes of root's (`/etc/claw/boxes`) get them.

`base.sh` has already made the `agent` user (home `CLAW_STATE`) and `/etc/claw/env`, for services to read, with the environment every command in the box gets: `HOME`, the `XDG_*` folders and `TMPDIR` inside the state, `CLAW_STATE`, `CLAW_SHARE`, `CLAW_BOX` and `LANG`. It has also installed `claw-protect` ([Protecting configuration](#protecting-configuration)).

### Where a box writes

The workspace is read-only in an instance. A box writes two folders, and a program in it must be pointed at one of them:

- **`state/<box>`** (`CLAW_STATE`), the box's whole work folder: its settings, profiles and logins, caches, temporary files, what it downloads or exports, and each task's work folder `tasks/<id>`, where `shell` and command-line tools start. A program's output, download or data folder goes here. It survives a rebuild; `--reset-state` empties it. No other box sees it.
- **`share/<box>`** (`CLAW_SHARE`), for files handed on on purpose. Every box, and the agent, reads all of `share`; each writes only its own. The agent copies a file there with `shell` in the box; nothing moves files by itself.

Only the `home` box, which ships with Claw, writes the rest of the workspace. A block's `box.yaml` cannot ask for that: `workspace: read-write` and `expose` are honoured only in `/etc/claw/boxes`, which the block installer writes as root. A box's catalog tells the agent where its abilities write and share.

### Exposing a port

`expose: [6080]` in `box.yaml` has Claw add an Incus proxy device that listens on the host's `127.0.0.1:6080` and forwards to port 6080 of the instance, so the address stays the same after every rebuild. In a container the program may listen on its own loopback. In a virtual machine the proxy translates addresses, so the program must listen on the machine's network address (`0.0.0.0`). To reach it from another device, point a tunnel such as Tailscale at the local port, once. The web block's remote view is the example.

Rules, each learned on a real build:

- **Write only in the box's state.** The recipe cannot write the rest of the workspace. Point every program's output, download or data folder into `${CLAW_STATE}`, and make what it needs there as the agent's user, so no file is root's: `runuser --user "$(id --user --name "${CLAW_UID}")" -- mkdir --parents …`. A VM's shared folder refuses root's writes there.
- **Make what you install readable by the agent's user.** An unpacked archive may be readable by root only: `chmod --recursive a+rX <folder>`.
- **Run services as the agent's user**: `User=${CLAW_UID}` and `EnvironmentFile=/etc/claw/env` in the unit.
- **Download nothing at run time.** An offline box is offline after its build.
- **Prove it works** at the end: run the program once (`pdfcraft-cli --help >/dev/null` in the `doc` recipe).
- **Clean up**: `apt-get clean`, and remove temporary folders.
- **Keep it repeatable.** A recipe runs again on every rebuild, in a fresh instance.

The kernel starts a stdio server inside the instance, as the agent's user, in the box's state, with the environment above and the manifest's `env` added. It needs nothing from the recipe but the program.

### Protecting configuration

A setting that says where a program connects or logs in must not be changed by the program itself, nor by a tool call that saves a file where the call says. Protect it in the recipe or step that installs the program, with its path relative to the state:

```sh
claw-protect .imap-mcp/accounts.json
```

From then on, in the running instance, the `agent` user and every program can read it but not write, rename, delete or replace it. A folder can be protected the same way, with everything in it. Only the owner changes it: they ask Claw in chat, Claw quotes the box, the path and the content, and their yes writes it ([security.md: Protected configuration](security.md#protected-configuration)). Claw then restarts the box's servers, which read it at their start.

- Protect only what the program reads and never writes. A folder where it also keeps a key, a cache or a log must stay writable: protect the file inside it. The mail step protects `accounts.json`, not `.imap-mcp`, where the server makes its key.
- A path that does not exist yet is fine: the owner's first write makes it, and it is locked from then on.
- Root makes the list, `/etc/claw/protected` in the instance, so only a recipe or step adds to it. A rebuild makes it again from the recipe.
- A `rename(2)` from elsewhere in the state into a folder on a protected path's way fails with `EXDEV`, because each such folder is a mount point. Programs that write a temporary file beside the target are not affected.

## Pinning what a recipe installs

Everything a block installs is pinned (AGENTS.md, rule 6). How, by source:

| Source | How | Example |
|---|---|---|
| A release file | Version and SHA-256 in `readonly` lines, checked with `sha256sum --check` before use | `blocks/cad/box/recipe.sh`, `blocks/doc/box/recipe.sh` |
| npm packages | `package.json` and `package-lock.json` (with `integrity` hashes) in `src/`, `npm ci --ignore-scripts --omit=dev` | `blocks/mail/src/`, `blocks/web/box/src/playwright-mcp/` |
| Python packages | A `requirements.txt` in `src/` with every package's `--hash`, `pip install --require-hashes --only-binary=:all: --no-deps` | `blocks/aggregator/box/src/requirements.txt`; SearXNG's in `blocks/web/box/src/searxng/` |
| A git repository | A full commit: `git fetch --depth 1 <url> <commit>`, `git checkout FETCH_HEAD` | SearXNG's in `blocks/web/box/recipe.sh` |
| Debian packages | Not pinned: they come from the distribution as on the day of the build | |

Write next to each pin how to move it; the web recipe does, for both its lockfile and its requirements.

## A server that listens over HTTP

A server that must run all the time (it holds a browser, a display, a session) runs as a systemd unit in the instance, named `mcp-<ability>.service`. The supervisor restarts it by that name (`systemctl restart mcp-<name>.service`) before it restarts the whole instance. From the web recipe, cut down:

```bash
cat >/etc/systemd/system/mcp-browser.service <<UNIT
[Unit]
Description=Playwright MCP server
StartLimitIntervalSec=0
After=network-online.target

[Service]
User=${CLAW_UID}
EnvironmentFile=/etc/claw/env
WorkingDirectory=${CLAW_STATE}
ExecStart=/opt/playwright-mcp/node_modules/.bin/playwright-mcp --host 0.0.0.0 --port 8931 …
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable --now mcp-browser.service
```

`Restart=always`, `RestartSec=2` and `StartLimitIntervalSec=0` make it restart forever. By default systemd gives up after five quick failures, and nothing in the instance would start it again. Give every long-running unit in a recipe (a display, a window manager, a search engine) the same three lines.

The manifest names the box as the URL's host, and the kernel puts the instance's address there:

```yaml
transport: {kind: http, url: "http://web:8931/mcp"}
```

Listening on every address is safe: each instance's port is isolated, so only the host reaches it ([security.md: Instances](security.md#instances)).

## A server that holds a secret

The mail block is the shipped example; read its files alongside this.

1. **`install.sh`**, the step that installs the server in Claw's `protected` box, pinned like any recipe ([Pinning what a recipe installs](#pinning-what-a-recipe-installs)), and **`src/`**, the files it installs from: the mail step copies `package.json` and `package-lock.json` from `$CLAW_SRC` and runs `npm ci --ignore-scripts --omit=dev`. It runs as root after the box's own recipe and installs the server and nothing else.
2. **`ability.yaml`**, a protected ability's manifest named like the folder, with `box: protected`. `command` is the absolute path of the installed program in the instance, such as `/opt/imap-mcp/node_modules/.bin/imap-mcp-server`. Secrets are listed under `secrets` and used as `${secret:name}` in `env` or `headers` only ([abilities.md: Secrets in a protected ability](abilities.md#secrets-in-a-protected-ability)).
3. **`box.yaml`**, its part of the `protected` box's contract: a description and its skills ([Its box's contract](#its-boxs-contract)).
4. **Its configuration**, in the server's own files in its home, the box's state `/home/claw/.claw/state/protected`. The installer does not write it. The step protects what says where the server connects or logs in ([Protecting configuration](#protecting-configuration)), and the guide skill tells the agent how to write it, so the owner sets it up in chat with a yes, as the mail guide does for `accounts.json`.
5. **Its secrets**, in `secrets.yaml`: one entry for each secret `ability.yaml` names, with the target `start:<name>` and a line saying what it is and where the owner gets it. The installer files a request for each one not set yet, and the owner sets them with `sudo claw secret setup` ([reference.md: Secret requests](reference.md#secret-requests)).

The server starts like any server in a box, as the `agent` user, with `HOME` in the box's state and what the manifest's `env` lists. The values with a secret reach it through its input as it starts, never a file ([security.md: Secrets](security.md#secrets)). The kernel starts it when first needed, and the supervisor restarts it when it fails. Every server in `protected` shares that state: name the server's own files so they cannot clash.

What the server saves (an attachment, an export) goes into the box's state unless the call names another place. Tell the agent, in the guide, to save a file it wants to hand on into `share/protected/`, where every box reads it.

## Skills

A block's skills go to `/etc/claw/skills`, the owner's folder: the agent trusts them and cannot change them. Each is a folder with `SKILL.md` and, if needed, scripts and reference files ([abilities.md: Skills](abilities.md#skills)).

- The folder's name is the skill's `name`.
- `description` is one line saying when to use it.
- No link to a particular machine (`https://…`): those belong in configuration. Only `http://localhost:` links pass the test.
- Name the block's tools freely: skills are the block's own.
- A skill named in its box's contract ([Its box's contract](#its-boxs-contract)), by its box's `box.yaml` or by its own drop-in in `box.d`, is listed in that box's catalog. Any other is general, listed in every task.

**The guide skill.** Every block brings a skill named `<name>-guide`, its own help, so that Claw's guide never has to know the block. It answers the owner's questions: what the block adds, where it runs, how to set it up, what it may and may not do, what its errors mean, how to update and remove it, each with the exact host commands. Claw's own `claw-guide` skill covers Claw; the agent loads a block's guide for questions about that block. `blocks/mail/skills/mail-guide/` is the model.

**One text for the owner and the agent.** A block's documentation lives in the block: `README.md` for people, and longer documents in `docs/`. The installer copies `docs/` into the guide skill's folder, so the guide cites them where they are installed, `/opt/claw/skills/owner/<name>-guide/docs/<file>`, and the owner reads the same files in the repository. A guide skill has no `docs/` of its own; the test checks that every file a skill cites exists.

## Jobs

A block's jobs go to `/etc/claw/jobs`, where they are the owner's: the agent can read them but not change them. The mail block's:

```yaml
name: mail
schedule: "*/15 * * * *"
mode: read
role: fast
chat: Mail
prompt: >-
  Tell me about new mail that needs me: …
check:
  - tool: mail.imap_get_latest_emails
    args:
      count: 15
      folder: INBOX
```

- The file is named after the job: `<job>.yaml`.
- **Where it reports is its `chat`**: the chat its runs start in, so everything they post lands there without the model naming it. Without one, it reports in the jobs module's chat, **Jobs**. Claw has no table of chats to add to.
- A job with a `check` (or an `until`) is a watch: it must be `mode: read`. Its `check` calls must be `read`-class tools that exist, with arguments that fit. They run without a model, and a full run starts only when their output changed.
- Installing again keeps a job the owner edited, or emptied to switch it off.

Every field is in [reference.md: Job file](reference.md#job-file); how the owner sees and switches off jobs in [using.md: Jobs and watches](using.md#jobs-and-watches).

## What the tests enforce

`make test` checks every folder in `blocks/`, so a block that passes installs:

| Rule | Test |
|---|---|
| The folder's name is lower-case letters, digits and dashes | `TestEveryBlockFollowsTheInstallersRules` |
| The folder holds only what the installer installs, and its `README.md`: `box/`, `install.sh`, `src/`, `ability.yaml`, `box.yaml`, `secrets.yaml`, `skills/`, `docs/`, `jobs/` | the same |
| `secrets.yaml` parses as `claw secret request --from` reads it, each entry's name on a `name:` line of its own; it asks for every secret `ability.yaml` names | the same |
| `ability.yaml` is a valid protected manifest, named like the folder; its `box` is one Claw ships that allows secrets | the same |
| `install.sh` and `src/` go with an `ability.yaml` that names one of Claw's boxes; a block that runs in one of Claw's boxes has a `box.yaml` with a description and only its own skills | the same |
| `docs/` goes with a `<name>-guide` skill, which has no `docs/` of its own; every file a skill cites where it is installed exists in the block | the same |
| `box/box.yaml` is valid; `box/recipe.sh` exists and is not empty; every other `box/*.yaml` is a valid box manifest | the same |
| Each skill loads, has the folder's name, and holds no link but `http://localhost:` | the same |
| Only the `web` and `aggregator` boxes are online. A new block that needs `internet: true` must be added to this test, on purpose | `TestOnlyBoxesThatReadTheWebAreOnline` |
| No recipe or step names `CLAW_WORKSPACE`, `/home/claw` or `CLAW_STATE_HOME`: a program writes in `${CLAW_STATE}` or `${CLAW_SHARE}` | `TestNoRecipeWritesOutsideItsBoxsFolders` |
| The web box exposes its remote view's port 6080 | `TestTheWebBoxExposesItsRemoteView` |
| The mail step protects the server's account file | `TestTheMailBlockCannotSendOrDelete` |
| The aggregator's manifest declares every tool of its server, `read` for those that only look and `local` for the rest, never `external`; its probe is the feed list; its recipe protects the Miniflux key and `config.yaml`, pins every package, release and model file, and runs the server's tests | `TestTheAggregatorKeepsToItsBox` |
| Each job parses, is named like its file, and a watch is `mode: read` | `TestEveryBlocksJobsParse` in `internal/base/jobs` |
| Each job's goal says when to end with kind `nothing` and names its chat; it names its role | `TestEveryBlocksJobStaysQuietAndReportsInItsChat` |
| The extras' jobs need no other block, and load skills that ship | `TestTheExtrasJobsDependOnNoBlockAndLoadSkillsThatShip` |
| Each `README.md` has the standard's sections, in order; each guide skill has the standard's sections in order (`More detail` when it has `docs/`). The template too | `TestEveryBlocksReadmeAndGuideHaveTheStandardSections` |
| Every long-running unit a recipe or step writes has `Restart=always`, `RestartSec=2`, `StartLimitIntervalSec=0` | `TestEveryLongRunningUnitRestartsForever` |
| The aggregator's tool names are lower-case words joined by `_` | `TestTheAggregatorsToolNamesAreLowerCaseWords` |
| Nothing Claw ships names a block or a block's server | `TestClawNamesNoBlock` in `architecture_test.go` |
| The mail server runs in `protected`, installed by its step from the lockfile; its allowlist has no tool that sends or deletes; the browser excludes `browser_run_code_unsafe` and its page scripts are external, so the classifier judges them | `TestTheMailBlockCannotSendOrDelete`, `TestTheBrowserIsGuardedByTheShippedPolicy` |

`make lint` checks the shell syntax of every `blocks/*/box/recipe.sh`, every `blocks/*/install.sh` and of `blocks/install`.

## Testing a block

```sh
make lint
make test
```

Then build the real recipe in real Incus (your account must be in the `incus` group; it takes minutes):

```sh
CLAW_TEST_RECIPES=<name> go test ./internal/kernel -run TestShippedRecipes -timeout 60m -v
```

It builds the box from its folder, `src/` included, online even if it is offline in production, and lists the tools of every server in it. It refuses to run when an instance `claw-<name>` already exists.

A server of the block's own keeps its unit tests in `src/` and runs them in the build, so a recipe whose tests fail does not build. The aggregator's recipe copies its Python modules and `tests/` from `$CLAW_SRC`, then runs `python -m unittest discover -s tests -t .` before it starts anything.

A block's step in the protected box is built with `CLAW_TEST_RECIPES=protected`, which takes Claw's `protected` box with every block's `install.sh` and `src/` that goes there. Its server needs its configuration and secrets to answer, so test the manifest against the real server as the mail block does (`CLAW_TEST_MAIL_MCP`, [development.md: Tests against the real thing](development.md#tests-against-the-real-thing)).

Tests that belong to one block go in `blocks/blocks_test.go`, or in the package that reads its files. [development.md](development.md#tests-against-the-real-thing) lists the other real tests.

### Rehearsing the installer without root

`blocks/install` needs root, but a user namespace is enough to see what it does. Make scratch folders and shims for `claw` and `apparmor_parser`, then bind the scratch folders over the targets (they must exist on the host):

```sh
S=~/.cache/rehearse; mkdir -p $S/etc/boxes/protected $S/apparmor $S/var $S/home $S/bin
cp boxes/protected/box.yaml $S/etc/boxes/protected/
for c in claw apparmor_parser; do printf '#!/bin/sh\necho "%s $*" >&2\n' $c > $S/bin/$c; chmod +x $S/bin/$c; done
unshare -rm sh -c "mount --bind $S/etc /etc/claw \
  && mount --bind $S/apparmor /etc/apparmor.d && mount --bind $S/var /var/lib/claw && mount --bind $S/home /home/claw \
  && PATH=$S/bin:\$PATH blocks/install <name>"
```

Run it twice: the second run must print only `ok` (and `changed ability`, since the shim does not install it).

## Installing

```sh
sudo claw install <name>
```

`claw install` and `claw uninstall` run the scripts `install` and `uninstall` of the blocks of the build that runs them: the package's `claw` those in `/usr/share/blockclaw/blocks`, a `bin/claw` built in a checkout (`make build`) those in the checkout's `blocks/`. While you write a block in a checkout, run `sudo bin/claw install <name>` there; the commands below are the same with `bin/claw`. Every argument goes to the script unchanged, and its output and exit status are claw's.

It prints one line per part: `changed`, `ok`, or `kept` with the reason, and ends with `blocks/install: <name> installed, every step ok`. It is safe to run again: unchanged parts are left alone, changed ones replaced. Two things already on the host are kept when they differ, because they are the owner's to change there:

| Kept | Message | To take the folder's |
|---|---|---|
| A job | `kept job <job>: yours differs from the folder's (diff …)`, or `switched off, by the empty …` | Delete `/etc/claw/jobs/<job>.yaml`, run again |
| A protected ability | `kept ability <name>: yours differs from the folder's (diff …)` | Delete `/etc/claw/abilities/<name>.yaml`, run again |

So an owner changes these copies on their host (`sudoedit /etc/claw/abilities/<name>.yaml`), never the repository's files: an edit in the repository is the block's, for everyone who installs it.

It writes down what it placed in a receipt, `/var/lib/claw/blocks/<name>.installed`, root's alone (folder 700, file 600), one entry per line: what it is (`box`, `step`, `step-files`, `box-part`, `skill`, `job`, `ability`), its path, and for a job or an ability the checksum of the file as installed. A job or an ability it kept is listed as `kept-job` or `kept-ability`: it is the owner's, not the block's. The secrets the block's ability names, and those its `secrets.yaml` asks for, are listed as `secret`: `sudo claw secret setup` names the block as who asked for one. `blocks/uninstall` reads the receipt, and `claw doctor` checks that every file it lists is still there. A skill, a job or an ability belongs to one block: when another block's receipt lists the same name, the installer refuses before it installs anything, naming the block that has it (`Cannot install <name>: its skill <skill> is the block <other>'s …`); rename it in one of them, or uninstall the other first. It refuses the same way a skill named like one of Claw's own, or a `box/` named like one of Claw's own boxes ([Choosing a name](#choosing-a-name)). The format, the kinds of entry and how a receipt is trusted and replayed: [reference.md: Receipts](reference.md#receipts). The scripts do every step of it through `claw receipt` (`internal/receipt`).

Nothing of Claw is restarted. The kernel notices a new box, step, skill, job or protected ability within seconds, and builds a box whose recipe changed. For each secret in the block's `secrets.yaml` that is not set yet, it files a request (`secret   Requested <name> …`), on every run; then the owner sets them with `sudo claw secret setup`, and for a protected block writes its configuration as its guide says.

## Updating

Change the pin in the folder, then run the installer again.

| What changed | Then |
|---|---|
| A recipe or `box.yaml` | `sudo claw install <name>`: the changed fingerprint makes the kernel recreate the instance and build it again, its state kept ([abilities.md: Boxes](abilities.md#boxes)) |
| A manifest in `box/` | `sudo claw install <name>`; the kernel reads the new manifest within seconds and starts the server afresh |
| A skill | `sudo claw install <name>`; nothing else |
| A job | Delete the owner's copy if it differs (`sudo rm /etc/claw/jobs/<job>.yaml`), then `sudo claw install <name>` |
| A file in `src/` or `box/src/` | `sudo claw install <name>`: the changed fingerprint rebuilds the box, as for a recipe |
| `install.sh` (a protected server's pin) | `sudo claw install <name>`: the kernel rebuilds the box the step is for, and starts the server afresh |
| `docs/` | `sudo claw install <name>`: the guide skill gets the new documents |
| `ability.yaml` | Delete the owner's copy if it differs (`sudo rm /etc/claw/abilities/<name>.yaml`, after noting their changes), then `sudo claw install <name>`; the kernel picks up the new manifest within seconds |

Run again, the installer also removes what the block no longer ships: what the last receipt lists and this run did not place (a job dropped from `jobs/`, a skill renamed). A job or an ability the owner changed since it was installed is kept. Then the new receipt replaces the old one.

`claw abilities update` does not apply to a block from `blocks/`: it says `<name> was not installed from a source that can be updated`.

## Uninstalling

```sh
sudo claw uninstall <name> --dry-run    # what it would remove and keep
sudo claw uninstall <name>
sudo claw uninstall <name> --purge      # also its box's state and share folders
```

One script, the same for every block: no block ships an uninstall of its own, and nothing has to be kept in step by hand. It reads the block's receipt and removes exactly what it lists as the block's, and nothing else. It keeps, and says so:

| Kept | Why | To remove it too |
|---|---|---|
| A job or a protected ability the installer kept, or that the owner edited or switched off since | it is the owner's, as at install | `sudo rm <path>`, as the line says |
| The data of the block's own box: `/home/claw/.claw/state/<name>`, `share/<name>` | logins, settings, what it saved | `--purge` |
| What a server in one of Claw's boxes kept in that box's state | shared with the rest of the box | the block's guide says which files |
| Its secrets | a secret may serve something else too; a request for one still waiting, the installer's, is removed (one Claw filed stays) | `sudo claw secret remove <secret>`, as the line says |

Nothing of Claw is restarted, and the script waits for nothing. Within seconds the kernel's reload drops the ability and the skills, and the jobs module, which reads `/etc/claw/jobs` each time it looks, no longer finds the jobs; a box whose recipe lost the block's step has another fingerprint, so the kernel rebuilds it without the step, its state kept; and the instance of a box whose folder is gone is deleted ([abilities.md: Boxes](abilities.md#boxes)).

Without a receipt it refuses. A block installed before receipts existed gets one at the next `sudo tools/deploy/host-update.sh`, which installs it once for that, or from `sudo claw install <name>`; then it uninstalls. A receipt that is not root's alone, or that lists a path the installer never writes, is refused too.

Only the owner can uninstall a block, on the host, as root. Claw cannot, by any route: the script runs only on the host and no tool reaches it; the receipts are root's and the kernel's user cannot read them; no instance mounts `/var/lib/claw/blocks` or the repository (Incus lets them mount only `/home/claw` and the two skill folders); and the agent's `abilities.remove` refuses what lives in `/etc/claw`, a block's ability, box and skills included. The general removal steps, and removing Claw itself: [operations.md: Uninstalling](operations.md#uninstalling).
