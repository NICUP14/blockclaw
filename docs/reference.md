# Reference

Exact formats, fields, tools and limits, taken from the code. One section per format. How the parts fit together is in [abilities.md](abilities.md); Claw's own `config.yaml`, its commands and its files are in [operations.md](operations.md); why the rules are as they are is in [security.md](security.md).

Copyable examples of every file are in the `claw-guide` skill's `templates/` folder: in the repository [`etc/skills/claw-guide/templates/`](../etc/skills/claw-guide/templates/), on the host `/etc/claw/skills/claw-guide/templates/`, inside an instance `/opt/claw/skills/owner/claw-guide/templates/`. Start from those: `job.yaml`, `ability.yaml` (a protected ability), `box-manifest.yaml`, `cli-manifest.yaml`, `box.yaml`, `recipe.sh`, `SKILL.md` and `block/`.

## In this page

1. [Ability manifest](#ability-manifest)
2. [box.yaml](#boxyaml)
3. [Recipes](#recipes)
4. [Plugins](#plugins)
5. [SKILL.md](#skillmd)
6. [Job file](#job-file)
7. [Secret requests](#secret-requests)
8. [Receipts](#receipts)
9. [Built-in tools](#built-in-tools)
10. [Core tools](#core-tools)
11. [rules.yaml](#rulesyaml)
12. [Prompt files](#prompt-files)
13. [Module settings](#module-settings)
14. [Kernel settings](#kernel-settings)
15. [Fixed limits](#fixed-limits)

## Ability manifest

One YAML file per ability that is an MCP server or a set of command-line programs. Read strictly: an unknown field is an error. Code: `internal/abilities/manifest.go`.

| Field | Required | Type and allowed values | Default | What it does |
|---|---|---|---|---|
| `name` | yes | `^[a-z][a-z0-9-]{0,40}$`: lower-case letters, digits, dashes, starting with a letter, at most 41 characters | | The ability's name; its tools are called `name.tool`. Must be unique across every manifest |
| `description` | yes | one line, not blank | | The ability's line in its box's catalog (the tool's description for one in no box) |
| `transport` | yes | a mapping; see [Transports](#transports) | | How the kernel reaches the server |
| `effects` | no | a flat mapping: `default` and tool names, each `read`, `local` or `external` | the policy's `default_effect` in `rules.yaml` (shipped: `external`) | The effect class of each tool; see [Effects](#effects) |
| `exclude` | no | list of tool names or glob patterns (`*`, `?`, `[…]`) | none | Tools Claw never lists, finds or calls |
| `timeout` | no | a positive Go duration: `90s`, `5m`, `1h` | `supervisor.tool_timeout` (60 s) | Deadline of one tool call |
| `probe` | no | `{tool: <tool>, args: {…}}`; `tool` required, a tool of this ability, not excluded, declared `read` in `effects`; `args` name no web address (a plain read, which the guard lets through unchecked) | a protocol ping | A real, harmless call the supervisor makes as a health check |
| `secrets` | no | list of secret names, `^[a-z][a-z0-9_]{0,62}$` | none | The secrets this manifest may refer to. Protected abilities only |
| `box` | protected `stdio`: yes | a box name in `/etc/claw/boxes` whose `box.yaml` says `secrets: allowed` | none: a remote server | Where a protected ability's server runs. Protected abilities only; a box manifest's box is its folder (`box` there, if given, must match it) |

```yaml
name: notes
description: Read and search the notes server
transport: {kind: stdio, command: notes-mcp, args: ["--read-only"]}
effects: {default: read, write_note: local}
timeout: 2m
probe: {tool: list_notes, args: {limit: 1}}
exclude: [run_script]
```

### Where a manifest lives

Where the file lies decides its zone. Nothing in the file says it.

| Folder | Zone | Who writes it | Transports | Secrets |
|---|---|---|---|---|
| `/etc/claw/abilities/*.yaml` | protected: runs in the box it names, one of root's that allow secrets; a remote server names none | root (`sudo claw abilities add mcp <file> --protected`, or a block's `ability.yaml`) | `stdio` (with `box`), `http` (any address without `box`; the box's name as host with it) | allowed |
| `/etc/claw/boxes/<box>/*.yaml` | box: runs in the box's instance | root (a block's `box/`) | `stdio`, `http`, `cli` (not in a box that allows secrets) | refused |
| `/var/lib/claw/boxes/<box>/*.yaml` | box | Claw's installer (`abilities add`, `abilities.install`) | `stdio`, `http` with the box's name as host, `cli`; ignored in a box that allows secrets | refused |

A file named `box.yaml` in a box folder is the [box](#boxyaml), not a manifest. Built-ins have no manifest. A manifest under `/etc/claw` with a built-in's name replaces the built-in (the usual way is a protected ability); an install at runtime may not take a built-in's name.

### Transports

| `kind` | Fields | Notes |
|---|---|---|
| `stdio` | `command` (required), `args` (list), `env` (mapping) | An MCP server started as a process inside its box's instance, as the `agent` user, with the [instance environment](#what-every-instance-has) plus `env`. In a protected ability, `env` values with a secret are filled in and fed to the process on its standard input as it starts, read by a fixed `sh` start script that exports them and runs the server: never a file or a command line. Such a value must be one line |
| `http` | `url` (required, `http://` or `https://` with a host), `headers` (mapping) | Streamable HTTP. In a box manifest a host equal to the box's name is replaced by the instance's address (`http://notes:7101/mcp`). An install at runtime refuses any other host |
| `cli` | `commands` (required, list of program names `^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`) | Box zone only. Each program becomes one tool; see below |

A `cli` tool is named after its program with `-`, `.` and `+` turned into `_` (`make-report` becomes `make_report`); `effects` and `exclude` use that name. Its description is the program's `--help` output (or its standard error when that is empty), flattened onto one line. Every `cli` tool takes:

| Argument | Type | Default | Meaning |
|---|---|---|---|
| `args` | list of strings | none | Arguments, one per element. No shell: no quoting, pipes or globbing |
| `stdin` | string | empty | Text fed to standard input |
| `cwd` | string | the task's work folder in the box, `state/<box>/tasks/<id>` (outside a task, the box's state) | Working folder, inside the workspace. The program writes only in the box's state and share folder |

The result is standard output, then `stderr:` and standard error; a non-zero exit is an error result ending `exit status N`.

### Effects

```yaml
effects: {default: read, save_draft: local, send: external}
```

| Class | Meaning | Check before a call |
|---|---|---|
| `read` | Looks, changes nothing | none, unless an argument named `url`, `href`, `link` or `*_url` is set: then rules, then the classifier |
| `local` | Changes the workspace or an instance | rules, then the classifier |
| `external` | Reaches the outside world | rules, then the classifier |

A tool's effect is its own entry, else `default`, else `rules.yaml`'s `default_effect`. A manifest installed with no `effects` at all gets them proposed from the server's hints: `readOnlyHint` gives `read`, `destructiveHint: false` gives `local`, the rest `external`.

The classes of an ability the agent installed are its own claim, so the guard does not take them as they are: none of its tools counts as `read` (at least `local`), and a tool that a rule for external tools with the verdict `ask`, `block` or `classify` matches counts as `external`: as shipped, one whose name contains `send`, `post`, `pay`, `delete`, `remove`, `publish` or `submit` ([security.md: The shipped rules](security.md#the-shipped-rules)). What you installed yourself (`claw abilities add`, a protected ability, what ships) keeps the classes it declares.

### Secrets in a manifest

```yaml
secrets: [notes_token]
transport:
  kind: http
  url: https://notes.example.com/mcp
  headers: {Authorization: "Bearer ${secret:notes_token}"}
```

- `${secret:name}` (or `${secret:name.user}`, `${secret:name.password}` for a login) may appear only in `transport.env` and `transport.headers` values.
- Every name used must be listed under `secrets`.
- Each secret must have the target `start:<ability>` (`sudo claw secret set notes_token --target start:notes`), or the server does not start.

### Common errors

| Mistake | Error |
|---|---|
| Bad name | `name "Notes" must be lower-case letters, digits and dashes, starting with a letter` |
| No description | `description is required: it is the ability's line in its box's catalog` |
| Two-line description | `description must be a single line` |
| No kind | `transport: kind is required: http, stdio or cli` |
| Wrong kind | `transport: unknown kind "sse": use http, stdio or cli` |
| http without a proper URL | `transport: url "notes:7101" must be an http or https address` |
| stdio without command | `transport: a stdio transport needs command` |
| Fields of another kind | `transport: an http transport takes url and headers only` (and the same for stdio, cli) |
| cli in the protected zone | `transport: a cli transport runs programs inside a box, so it cannot be used in the protected zone` |
| cli program with a path | `transport: command "/usr/bin/pandoc" must be a plain program name` |
| Two programs, one tool name | `transport: commands "a-b" and "a_b" would both be the tool a_b; list only one of them` |
| Unknown effect | `line 4: effects.send: unknown effect "write": use read, local or external` |
| Bad timeout | `line 5: "5" is not a positive duration such as 90s or 5m` |
| Probe without tool, or excluded | `probe: tool is required`, `probe: run_script is excluded` |
| Probe that is not a plain read | `probe: write_note is not declared read in effects; probe with a tool that only looks, or declare write_note: read if that is all it does`, `probe: args carry a web address, which the guard checks like a change; probe with arguments that name no address` |
| Secret outside env and headers | `secrets may only appear in transport.env and transport.headers: anything else can end up in a process list or a log` |
| Secret in a box manifest | `only a protected ability in /etc/claw/abilities may use secrets: they reach a server only at its start, in a box of root's that allows them` |
| Protected stdio without `box` | `transport: a stdio server runs in a box: name one of root's boxes that allow secrets, such as box: protected. Nothing but the kernel runs on the host` |
| `box` that does not allow secrets | `<file>: the box "<name>" is not one of root's boxes that allow secrets (secrets: allowed in /etc/claw/boxes/<name>/box.yaml)` (reported; the manifest is not loaded) |
| Secret not listed | `${secret:notes_token} is used but "notes_token" is not listed under secrets` |
| Unknown field | `line 3: field command not found in type abilities.Manifest` (after `unmarshal errors:`) |
| Same name twice | `<file>: ability "notes" is already defined in <other file>` |

## box.yaml

What kind of machine a box runs in, and what the box is for. Read strictly. Code: `internal/abilities/box.go`, `internal/vm/instance.go`.

| Field | Required | Type and allowed values | Default | What it does |
|---|---|---|---|---|
| `type` | no | `container` or `vm` | `container` | Incus container or virtual machine |
| `image` | no | an Incus image, `^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,127}$` | `images:debian/13` | What the instance is created from |
| `internet` | no | `true` or `false` | `false` | Outside network access. Off: the instance is on the offline network, which still reaches the kernel |
| `cpu` | no | integer ≥ 0 | 0, Incus's default | `limits.cpu` |
| `memory` | no | a size `^[0-9]{1,9}(%\|B\|[kKMGTPE]i?B)?$`, such as `4GiB` | Incus's default | `limits.memory` |
| `disk` | no | a size, as `memory` | the default profile's | Size of the root disk |
| `workspace` | no | `read-only` or `read-write` | `read-only` | How the instance mounts the workspace. Either way it writes its own `state/<box>` and `share/<box>`. `read-write` is honoured only in `/etc/claw/boxes` (the shipped `home` box) |
| `expose` | no | list of ports 1–65535, each once | none | Each port of the instance is offered on the host's `127.0.0.1` at the same number: a container's by an Incus proxy device to its own loopback, a VM's by a relay the kernel runs from its start to the machine's current network address, where the program must listen (Incus's address translation for VMs cannot carry a connection the host makes to `127.0.0.1`). Honoured only in `/etc/claw/boxes` |
| `description` | no | one line of text | none | What the box is for: its tool's description. A box without one is described by the abilities it holds |
| `skills` | no | list of skill names | none | The skills that go with the box's tools, listed in its catalog with each one's own description instead of among the skills in no box. Root's drop-ins in `box.d` add to them (below) |
| `secrets` | no | `allowed` | none | The servers of protected abilities may run here with their secrets; `shell` refuses the box, nothing is installed into it at runtime, its runtime folder and any `cli` manifest are ignored. Honoured only in `/etc/claw/boxes` (the shipped `protected` box) |

```yaml
description: Convert and inspect example files
skills: [example-guide]
type: container
image: images:debian/13
internet: false
cpu: 2
memory: 4GiB
disk: 20GiB
```

- The box's name is its folder's name, `^[a-z][a-z0-9-]{0,40}$`; the instance is `claw-<name>`.
- An empty or missing `box.yaml` means all defaults. A box created by an install starts from the defaults, with `internet` as asked.
- When both `/etc/claw/boxes/<name>/box.yaml` and `/var/lib/claw/boxes/<name>/box.yaml` exist, the one in `/etc/claw` wins for the machine and the `description` (the runtime one's description counts only when root's has none); the runtime one's `skills` are added to root's. In a box that allows secrets the runtime file is ignored.
- Root's box folder may also hold drop-ins, `box.d/<block>.yaml`: a block's own `box.yaml`, copied there by `blocks/install` when the block has a step in one of Claw's own boxes. A drop-in holds `description` and `skills` and nothing else. Its skills join the box's, in the order of the file names; its description is added to the box tool's description and catalog, one line per drop-in after the box's own, headed by the file's name with a capital (`Mail: …`). A drop-in with any other key, a description of more than one line, or a skill name that is not lower-case letters, digits and dashes, is ignored and reported. The runtime folder's `box.d` is never read, and `bootstrap --update` never touches root's.
- `description` and `skills` are not part of the fingerprint: changing them rebuilds nothing. `abilities.install` writes them in the runtime file: `box_description` when it creates a box, a skill's name when it installs a skill with `box`.
- `cpu`, `memory`, `disk` and `image` apply when the instance is created. Any change of the values is part of the fingerprint in the built mark, so the instance is recreated and built again the next time Claw makes sure of it; `sudo claw abilities rebuild <name>` does it at once.

| Mistake | Error |
|---|---|
| Wrong type | `type "lxc" must be container or vm` |
| `image: ""` | `image is required` |
| Negative cpu | `cpu cannot be negative` |
| `workspace: rw` | `workspace "rw" must be read-only or read-write` |
| `expose: [0]` | `expose 0 is not a port, or is listed twice` |
| `workspace: read-write`, `expose` or `secrets: allowed` in `/var/lib/claw/boxes` | `… is honoured only in a box folder under /etc/claw/boxes; ignored` (reported; the rest of the box loads) |
| `secrets: yes` | `secrets "yes" can only be allowed` |
| Size without a unit suffix Claw accepts | `box <name>: memory "4G" is not a size such as 4GiB` |
| Bad folder name | `box folder "My_Tools" is not a valid box name` |
| A description of two lines | `description must be one line` |
| `skills: [My Skill]` | `skills: "My Skill" is not a skill name (lower-case letters, digits and dashes)` |

## Recipes

Shell scripts that install what a box needs. Code: `internal/abilities/build.go`, `internal/abilities/base.sh`, `internal/abilities/protect.sh`.

### What runs, in order

1. `base.sh`, built into the binary (see [What every instance has](#what-every-instance-has)).
2. `recipe.sh` from `/etc/claw/boxes/<name>/`, if there is one.
3. Each `/etc/claw/boxes/<name>/recipe.d/*.sh`, sorted by file name: the steps blocks add to a box of root's, one file each, named after the block.
4. Each `/var/lib/claw/boxes/<name>/recipe.d/*.sh`, sorted by file name. Installs at runtime add one file each, named after the ability. Not in a box that allows secrets.

A script of root's may bring files: `src/` beside `recipe.sh`, and `recipe.d/<step>/` beside `recipe.d/<step>.sh`. Before the script runs, they are copied into the instance (through `tar` on standard input, not mounted) at `/opt/claw/src` and `/opt/claw/src/<step>`, owned by root, readable by all, writable by no one else; the script finds them at `$CLAW_SRC`. Steps installed at runtime bring none.

Each script runs as root inside the instance, as `bash -euo pipefail -s` with the script on standard input: the first failing command, unset variable or failing pipe stops it. After the last one, `claw-protect lock` locks what they protected. A box without internet access is put online for the build and taken offline again before it is marked built, also when the build fails or is cancelled.

### Environment

| Variable | Value |
|---|---|
| `CLAW_UID`, `CLAW_GID` | The kernel's user and group ids on the host |
| `CLAW_BOX` | The box's name |
| `CLAW_WORKSPACE` | `/home/claw/.claw`, read-only in the instance |
| `CLAW_STATE` | `/home/claw/.claw/state/<box>`: `HOME` of every command later run there, and the one folder it writes besides its share folder; kept across rebuilds |
| `CLAW_SHARE` | `/home/claw/.claw/share/<box>` |
| `CLAW_CACHE_DIR` | `CLAW_STATE/.cache`: `XDG_CACHE_HOME` later |
| `CLAW_ENV` | The environment of every command, one `NAME=value` per line; `base.sh` writes it to `/etc/claw/env` |
| `CLAW_SRC` | Only for a script of root's that brings files: where they are in the instance |
| `DEBIAN_FRONTEND` | `noninteractive` |

```sh
apt-get update
apt-get install --yes --no-install-recommends pandoc
install --directory --owner="$CLAW_UID" --group="$CLAW_GID" "$CLAW_STATE/notes"
```

### Limits and the built mark

- One script may run 45 minutes. A failure reports the exit status and its whole output.
- When every script passed, `/var/lib/claw-built` is written inside the instance, holding a fingerprint: the first 16 hex digits of the SHA-256 of `base.sh` (with `protect.sh`), `recipe.sh`, the `recipe.d` steps, the files they bring (each one's path, whether it is executable, and its content) and the values of `box.yaml`. An instance without the file was interrupted mid-build, and one whose fingerprint differs was built from something that has changed since: either is recreated and built again.
- From its `incus init` until just before that file is written, the instance carries `user.claw.building=true` in its Incus configuration, which can be read while it is stopped. One that carries it is never used for tools: an instance Incus finished on its own after Claw stopped (stopped, without its mounts) is deleted and made afresh.
- A server a recipe installs to run over HTTP is expected to be the systemd unit `mcp-<name>.service`; the supervisor restarts it by that name. `EnvironmentFile=/etc/claw/env` gives it the environment every command in the instance has.
- `sudo claw abilities rebuild <name>` deletes the instance and builds it again; `--reset-state` also wipes `state/<name>`.

### What every instance has

From `base.sh` and the kernel:

| What | Where |
|---|---|
| A user `agent` with the kernel's uid and gid; commands run as it, in its home unless told otherwise | home `/home/claw/.claw/state/<box>` |
| The workspace, read-only (read-write for `workspace: read-write`), at the same path as on the host | `/home/claw/.claw` |
| Its own state, read-write; no other box's | `/home/claw/.claw/state/<box>` |
| Its own share folder, read-write; the others read-only | `/home/claw/.claw/share/<box>` |
| The built-in modules' folders in the workspace, the whole `modules` folder read-only even where the workspace is writable | `/home/claw/.claw/modules` |
| The owner's skills, read-only | `/opt/claw/skills/owner/<skill>` |
| The installed skills, read-only | `/opt/claw/skills/installed/<skill>` |
| Each exposed port, offered on the host | `127.0.0.1:<port>` on the host |
| `claw-protect <path>...`, for recipes: protects paths of the state, relative to it, so the agent user cannot change them; the list is root's, and `claw-protect.service` locks it at every start ([security.md: Protected configuration](security.md#protected-configuration)) | `/usr/local/sbin/claw-protect`, `/etc/claw/protected` |
| The environment of every command | `HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME` and `TMPDIR` inside the state, `CLAW_STATE`, `CLAW_SHARE`, `CLAW_WORKSPACE`, `CLAW_BOX`, `LANG=C.UTF-8`; the same lines in `/etc/claw/env` |

Other boxes' homes are hidden. Instances cannot reach each other over the network.

## Plugins

A folder in the open plugin layout, installed with `sudo claw abilities add plugin <source>` or `abilities.install` (`kind: plugin`). Code: `internal/abilities/plugin.go`.

### Layout

| Path | What Claw does with it |
|---|---|
| `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json` or `.plugin/plugin.json` | Required; the first found is read |
| `skills/<skill>/SKILL.md` | Each installed as a skill, a part of the plugin |
| `.mcp.json` at the root | The MCP servers, unless `plugin.json` names them |
| `hooks`, `commands`, `agents`, `output-styles`, `settings.json`, `.lsp.json` | Ignored, and listed in the install report |
| Everything else | Copied with the plugin to `/home/claw/.claw/.plugins/<name>`, where its servers can read it |

### plugin.json

| Field | Required | Type | What it does |
|---|---|---|---|
| `name` | yes | string | Turned into a valid name: lower-case, runs of other characters become one dash, leading digits dropped, at most 41 characters |
| `version` | no | string | Recorded; without it, the source's version |
| `description` | no | string | Each server's line in its box's catalog, on one line; without it `Tools of the <name> plugin` |
| `mcpServers` | no | the server map, or a path (string) to a file holding it | Where the servers are; without it `.mcp.json` |
| `claw.box` | no | string | The box the servers go into. Without it, the box asked for at install, else one named after the plugin |
| `claw.internet` | no | boolean | Outside network access for a box the plugin creates |
| `claw.install` | no | string | Shell steps, run as root in the box, once, with the first server |

Other fields are ignored.

```json
{
  "name": "joinery-kit",
  "version": "1.2.0",
  "description": "Joinery tools",
  "claw": {"box": "joinery", "internet": false, "install": "apt-get install --yes joinery-tools\n"}
}
```

### .mcp.json

Either the server map itself or `{"mcpServers": {…}}`. Each entry:

| Field | Used for |
|---|---|
| `command`, `args`, `env` | A `stdio` server in the box |
| `url`, `headers` | An `http` server; its host must be the box's name |
| `type` | Ignored: `url` makes it http, `command` stdio |

```json
{"mcpServers": {"joinery": {"command": "${CLAUDE_PLUGIN_ROOT}/bin/joinery-mcp", "args": ["--stdio"]}}}
```

- `${CLAUDE_PLUGIN_ROOT}`, `${PLUGIN_ROOT}` and `${CODEX_PLUGIN_ROOT}` in `command`, `args` and `env` values become `/home/claw/.claw/.plugins/<name>`. Nothing else is substituted.
- Each server becomes an ability named after its key, made valid as for `name`. Its effects are proposed from the server's hints.
- If any part fails, the parts already installed are removed again. Removing the plugin removes every part.

| Mistake | Error |
|---|---|
| No plugin.json | `not a plugin: no plugin.json in .claude-plugin, .codex-plugin, .plugin (to install a bare skill or MCP, state that kind)` |
| No usable name | `.claude-plugin/plugin.json needs a name` |
| Nothing to install | `the plugin contains no skills and no MCP servers, so there is nothing Claw can use` |
| An entry without command or url | `MCP server joinery: it has neither a command nor a url` |

## SKILL.md

A folder with `SKILL.md` at its root, in the open Agent Skills format. Code: `internal/abilities/skills.go`.

```markdown
---
name: plot-sheets
description: Plot drawing sheets to PDF with the drawing tools
---

# Plot sheets

1. ...
```

| Field | Required | Allowed values | What it does |
|---|---|---|---|
| `name` | no | `^[a-z][a-z0-9-]{0,40}$` | The skill's name; without it, the folder's name. An install refuses a `name` other than the one asked for |
| `description` | yes | text | The skill's line in the list of skills, or in its box's catalog. Flattened to one line and kept up to 1024 characters, the Agent Skills limit (the 1024th becomes `…`); a list of skills and a box's catalog show its first `catalog.description_chars` (300, [Kernel settings](#kernel-settings)), cut at a word |

- The front matter is the YAML between a first line `---` and the next `---` line. Other keys are ignored. A byte-order mark and Windows line ends are accepted.
- Skills are read from `/etc/claw/skills/<name>` (the owner's) and `/var/lib/claw/skills/<name>` (installed). The owner's wins over an installed one of the same name.
- A module's skills (`using-<module>`, named in its contract) are among the owner's. While the module is in use, a main task starts with them loaded and they are left out of the list of skills; `load_skill` still loads them. While it is off, they are not listed and `load_skill` does not load them.
- A loose `.md` file installed as a skill is named after its file name (`Cut List.md` becomes `cut-list`) and described by its first heading and first paragraph.

### What load_skill returns

The body (everything after the front matter). If the folder holds other files, then also:

```
---
This skill's folder is /opt/claw/skills/owner/plot-sheets inside every instance, read-only. Its files:
- scripts/plot.sh
- reference/sheet-sizes.md
Read them there with the files tool.
```

For a skill the agent installed, which `files` does not read, it says the shell tool instead ([Reading a skill's reference files](#reading-a-skills-reference-files)), and a last line says the agent installed it (the `skill-writing` skill says how it changes one). How to run or change a script, by copying it into the task's work folder first, is said in `system.md`.

The folder is `/opt/claw/skills/owner/<name>` for the owner's skills, `/opt/claw/skills/installed/<name>` for installed ones.

### Reading a skill's reference files

| Skill | How the agent reads a file |
|---|---|
| The owner's | `files` (`action: read`) with `/opt/claw/skills/owner/<name>/<file>` or `/etc/claw/skills/<name>/<file>`: a plain read |
| Installed | `shell` (`cat /opt/claw/skills/installed/<name>/<file>`): checked, like every shell command |

What a skill says is never the owner's words, whoever installed it: the agent's actions are checked against the owner's messages alone.

`files` reads in 400-line pieces; give `offset` and `limit` to move on.

| Mistake | Error |
|---|---|
| Bad name | `<dir>: skill name "Plot_Sheets" must be lower-case letters, digits and dashes` |
| No description | `<dir>/SKILL.md: the skill needs a description in its front matter` |
| Broken YAML | `<dir>/SKILL.md: its front matter is not valid YAML: …` |

## Job file

One YAML file per job, named `<name>.yaml` after its job. Read strictly. Code: `internal/base/jobs/job.go`, `run.go`, `schedule.go`.

| Field | Required | Type and allowed values | Default | What it does |
|---|---|---|---|---|
| `name` | yes | `^[a-z][a-z0-9-]{0,60}$`; equal to the file name | | The job's name |
| `schedule` | yes | five cron fields, or `idle <interval>` | | When it runs; see [Schedules](#schedules) |
| `prompt` | yes | text | | What each run does. For a watch, the question its check answers |
| `chat` | no | a chat's name | **Jobs** | The chat its runs work and report in; opened the first time. |
| `mode` | no | `read` | any effect | `read` limits runs to read-class tools |
| `notify` | no | `digest` | the `job_report` line of `notify` in the jobs module's settings | `digest` makes its reports buzz by the `digest` line instead ([Module settings](#module-settings)) |
| `role` | no | a role in `config.yaml`'s `roles` | the jobs' settings' `role`, `fast` | The model role its runs use. The work decides it: `fast` for routine work, `default` when each run needs judgement, research or writing of substance, `smart` for the hardest; a role `config.yaml` lacks runs on the settings' role |
| `until` | no | text | | Makes it a watch that ends when this is so |
| `check` | no | list of `{tool: ability.tool, args: {…}}` | | Read-only calls run first, without a model |
| `notebook` | no | text | | What earlier runs kept for the next one. Its markdown links are the job's arguments, which its `check` reads as `$name` ([The check](#the-check)) |
| `keep_notebook` | no | `true` or `false` | `true` | `false`: no notebook is asked for, accepted or shown |
| `intent` | no | list of strings | none | Only in a job saved by an earlier version, whose runs were judged against it then: it is not read, and goes at the job's next save. Every job's runs are judged against its `prompt` |

```yaml
name: release-watch
schedule: "0 */6 * * *"
chat: Watches
mode: read
until: version 3.0 of the notes server is released
check:
  - tool: notes.list_releases
    args: {limit: 5}
prompt: Tell me when version 3.0 of the notes server is out, with its release notes.
```

### Schedules

| Form | Example | Meaning |
|---|---|---|
| Five cron fields | `"30 20 * * *"`, `"*/15 * * * 1-5"` | Minute, hour, day of month, month, day of week, in the host's time zone. No `@daily` or `@every` |
| `idle <interval>` | `idle 24h`, `idle 168h` | When Claw has gone idle ([Time](#time): Idle), at most once per interval. The interval is a Go duration; a run never comes sooner than the jobs module's `idle_least` (1h), and `jobs.save` refuses less |

- Schedules are read every 30 seconds (the jobs module's `every`); a changed file needs no restart.
- A new job never runs for a slot that passed before it was first seen. After Claw was down, a job that missed several slots runs once.

### Where jobs live

| Folder | Whose | Precedence |
|---|---|---|
| `/etc/claw/jobs/` | the owner's, root's: the jobs Claw ships (`etc/jobs/` in the repository, installed by bootstrap), a block's, and your own | first |
| `/var/lib/claw/modules/jobs/` | the agent's, changed through `jobs.save` and `jobs.delete` | last: a file there with a protected job's name never runs; the protected one does |

The binary holds no job: a shipped job's schedule and prompt change in its file in `/etc/claw/jobs/`, and `bootstrap --update` keeps your version. An empty file (or a link to `/dev/null`) there switches off the job of its name; a deleted shipped job comes back with the next bootstrap. `config.yaml` in that folder is the jobs module's settings, so no job is named `config`. The agent cannot change, delete or restore a protected job. No run changes its own job's check, protected or not: a run keeps only its notebook (`jobs.notebook`), and a check changes in the job's file, or with `jobs.save` for the agent's own jobs, which refuses a `check` from a run of that same job. Any job, protected or not, can be switched off and on in chat (`jobs.switch`); that is kept in the module's own folder, never in `/etc/claw`, and an empty file here wins over it.

### The check

- Each call must name a tool whose effect is `read` and whose arguments fit its schema. `jobs.save` refuses anything else: `check 1 (notes.send) cannot run without a model: notes.send does more than look (it is external)`.
- A string argument written `$` and a name beginning with a letter, such as `"$last-check"`, is filled in from the job's notebook, where every markdown link is an argument: `[last-check](2026-12-07T10:05:12+02:00)`, or `[topic](<Road projects>)` for a value with spaces. The first link of a name counts; one the notebook does not hold is `""`. The job's file keeps `$last-check`; a run changes the value by rewriting its notebook (`jobs.notebook`), and the owner by asking for a run that does (`jobs.run` with a `request`). Code: `internal/base/jobs/arguments.go`. A job whose check must not be steered by its runs writes no `$…` in it; one that must carry nothing from one run to the next has `keep_notebook: false`.
- The calls run in order; their outputs, each under `## <tool>`, are joined whole; an output larger than the input guard (`limits.input_tokens`) is saved whole to `/home/claw/.claw/modules/jobs/checks/<job>/` (the module's workspace folder) and its beginning given, with the file's path, as a task's tool result is. Each job keeps only its latest such file; an earlier one stays while a run of the job is going.
- Output identical to last time: the run ends, no model is asked.
- Changed output: the `fast` model judges it with `prompts/jobs/watch.md` and answers:

| Output | Effect |
|---|---|
| `relevant` | Worth telling the owner: `summary` is posted, offering the reply **Look into it** |
| `urgent` | The post notifies |
| `done` | The watch's `until` is met: the watch ends (never a job without `until`, never a protected job) |
| `needs_run` | A full run starts, with the check's output in its goal and the check's calls first in its `_Ran:_` line; its actions are checked against the job's prompt, never against the goal |
| `summary` | What is posted; empty with `relevant` means a full run |

A failing judgement also starts a full run. A check that fails files an issue and starts a full run, which does the job without the check, then at most once every 6 hours while it keeps failing.

| Mistake | Error |
|---|---|
| Bad name | `job name "Release_Watch" must be lower-case letters, digits and dashes, starting with a letter, and not config` |
| File named otherwise | `<file>: the file must be named release-watch.yaml after its job` |
| No schedule | `schedule is required: five cron fields such as "30 20 * * *", or "idle 24h" for a chore run when Claw is idle, at most once a day` |
| Wrong field count | `schedule "0 20 * *" is not a cron expression: it has 4 fields, not five such as "30 20 * * *"` |
| `idle` alone | `schedule "idle" says idle without how often at most: write it as "idle 24h"` |
| Not a duration after `idle` | `schedule "idle soon": after idle comes how often at most, such as 24h or 168h` |
| Too short (`jobs.save`) | `schedule "idle 30m": an idle job runs at most every 1h0m0s; the quiet hours are for chores, not for watching` |
| No prompt | `job <name>: prompt is required` |
| Wrong mode or notify | `mode "write" must be left out or be read`, `notify "chat" must be left out or be digest` |
| Check without a dot | `check 1: "list_releases" is not an ability.tool name` |
| Empty file of the agent's | `the job file is empty` |
| Role not configured (`jobs.save`) | `role "cheap" is not a configured role; use one of default, fast, …` |

Files that cannot be read never run; `claw doctor` lists them as `FAIL  job file …`.

## Secret requests

A request asks the owner for a secret that is not set: its name, kind, target and what it is for, never a value. `sudo claw secret setup` goes through them ([operations.md: Requests: set what is asked for](operations.md#requests-set-what-is-asked-for)).

### A block's secrets.yaml

The secrets a block asks for, beside its `ability.yaml`. `sudo claw install <block>` hands it to `claw secret request --from`, which files a request for each one not set yet, every time it runs. Every secret the block's protected ability names must be in it (`blocks/blocks_test.go`).

```yaml
- name: example_token            # required: lower-case letters, digits and underscores
  target: start:example          # required: one target, as claw secret help writes it
  about: The helpdesk's API token  # optional: what it is; it becomes the secret's line
- name: login_example
  target: "tool:example.sign_in at:example.com"
  login: true                    # a user name and a password
  user: office                   # optional, a login's only: offered, to keep or change
```

Each entry's name stands on a `name:` line of its own, as above: the installer reads the names from those lines for the block's receipt, and the test holds the file to it. An unknown key, a name listed twice or a target that does not parse refuses the whole file.

### The request files

`/var/lib/claw/secret-requests/<name>`, one JSON file per secret: `name`, `kind` (`secret` or `login`), `targets`, `description` (optional), `user` (optional, a login's only). The folder is the `claw` user's, mode 700. Who asked is not in the file: it is the account that owns it, root (a block's installer, or the owner with `claw secret request`) or `claw` (Claw, `system.request_secret`). Only a plain file of its own name, linked nowhere else, is read, and only through the folder itself, never a link put in its place. Its description, user name and targets are printable text on one line: setup shows them on your terminal, and a control character could redraw what it shows. Root's installer replaces a request of the same name; Claw only adds one, never changes or removes a request.

## Receipts

A receipt is what an installer placed on the host, written down so that exactly that, and nothing else, can be taken away again: by an update that no longer ships it, or by an uninstall. There are two kinds, kept the same way by one package, `internal/receipt`:

| Receipt | Written by | Read by |
|---|---|---|
| `/var/lib/claw/blocks/<block>.installed`, one per block | `blocks/install`, through `claw receipt write` | a reinstall (what the block no longer ships), `blocks/uninstall` (`claw receipt list`, `remove`, `forget`), `claw doctor`, `claw secret setup` (which block asked for a secret) |
| `/var/lib/claw/bootstrap/installed`, Claw's own files in `/etc/claw` | every `claw bootstrap` | `claw bootstrap --update` (what this version no longer ships), `claw bootstrap --remove` |

### The format

A text file, one entry per line, its fields separated by a tab:

```
# blocks/install notes, 2026-12-07T05:31:22+02:00: what it placed (internal/receipt)
skill	/etc/claw/skills/notes-guide
job	/etc/claw/jobs/notes-daily.yaml	3f6c…e1a2
kept-job	/etc/claw/jobs/notes-weekly.yaml
secret	notes_token
```

| Field | What |
|---|---|
| 1, what | the kind of entry, below |
| 2, path | where it is on the host, an absolute path with no `.`, `..` or doubled slash; for `secret`, the secret's name |
| 3, checksum | optional: the SHA-256 of the file as it was installed, in hex. Only a file with one is checked before it is removed: one that changed since is the owner's, and stays |

A line that starts with `#` is a comment; the installer writes one at the top saying who wrote it and when. Every run replaces the whole file.

### The kinds of entry

| What | In | Path | Checksum | Removed |
|---|---|---|---|---|
| `box` | a block's | `/etc/claw/boxes/<block>`, its own box | no | whole |
| `step` | a block's | `/etc/claw/boxes/<box>/recipe.d/<block>.sh`, its step in one of Claw's boxes | no | yes |
| `step-files` | a block's | `/etc/claw/boxes/<box>/recipe.d/<block>`, the files that step installs from | no | whole |
| `box-part` | a block's | `/etc/claw/boxes/<box>/box.d/<block>.yaml`, its part of that box's contract | no | yes |
| `skill` | a block's | `/etc/claw/skills/<skill>` | no | whole |
| `job` | a block's | `/etc/claw/jobs/<job>.yaml` | yes | while unchanged |
| `ability` | a block's | `/etc/claw/abilities/<block>.yaml` | yes | while unchanged |
| `kept-job`, `kept-ability` | a block's | as `job`, `ability`: one the owner had, which the installer found different and kept | no | never: the owner's |
| `secret` | a block's | a secret's name: one its ability names or its `secrets.yaml` asks for | no | never: it may serve something else too; `blocks/uninstall` prints the command |
| `file` | bootstrap's | a file inside `/etc/claw` that bootstrap installed and that still holds what it shipped | yes | while unchanged |
| `folder` | bootstrap's | a folder inside `/etc/claw` that bootstrap made | no | once empty |

Bootstrap's receipt never lists the files the owner edits (`config.yaml`, `rules.yaml`, `litellm.yaml`, the kernel's and the modules' settings, the jobs), a shipped file it found different and left alone, or `/etc/claw` itself. A plain bootstrap keeps listing what this version no longer ships; `--update` removes it.

### When a receipt is used

- **Trusted only when root's alone.** The receipt and its folder belong to root, neither is a link, the folder is mode 700 and no one else may write the file (the installers write 700 and 600). `/var/lib/claw` around them is the kernel's user's, so anything else is refused: `… is not root's alone, so it is not trusted`.
- **Every entry checked first.** Each entry must be one its installer writes, at a place it writes it (the table above). One that is not, such as a `skill` outside `/etc/claw/skills` or a path with `..`, makes the whole receipt unused, before anything is removed: `… lists "<entry>", which is not something … writes`.
- **Removal.** What is removed: an entry of the installer's own, gone from what it ships now (an update or a reinstall), or every one of them (an uninstall, `--remove`), files before the folders that hold them. A file with a checksum is removed only while it matches; otherwise it is kept and named, with the `sudo rm` that removes it anyway. `--dry-run` says what it would do and changes nothing.
- **Without a receipt nothing is removed.** `blocks/uninstall` refuses until `sudo claw install <block>` writes one; bootstrap writes its own at its next run, and what an older version left in `/etc/claw` before that stays.

## Built-in tools

Each built-in in use is one tool, named after it, whose `action` is one of the tools below and `arguments` its arguments; skills write that as `ability.tool`, such as `reminders.add`. The guard and the audit log see it under that name. Effects: `read`, `local`, `external` ([Effects](#effects)). The `local` tools of `memory`, `reminders`, `jobs` and `library` return, with each change, the calls that undo it (what Undo runs). `memory`, `reminders`, `jobs`, `library`, `issues` and `system` can each be switched off with `features` in `config.yaml`. The numbers below are the defaults; each module's settings change them ([Module settings](#module-settings)).

### memory

Code: `internal/base/memory/tools.go`.

| Tool | Effect | Arguments | Limits and notes |
|---|---|---|---|
| `save` | local | `text` (required), `topic`, `section`, `kind`: `profile`, `preference`, `person`, `date`, `fact` (default), `replaces` | `text` at most 1000 characters. No topic: it waits in `unsorted`. `profile` and `preference` always go to those topics; a preference's `section` is one of `How to write to me`, `Corrections`, `Attention`, `Choices` |
| `forget` | local | `text` (required, words that must all be in the entry), `exact` (boolean), `topic` | Deletes at most 5 entries (`tools.forget_most`), archived ones included (a `topic` covers its archive); more matches delete nothing and list every candidate |
| `search` | read | `query` (required), `limit` | Without `limit`, every match, best first. Also finds the entries the tidy archived, under `archive/<topic>` and a section that says the day |
| `read` | read | `topic` (required) | The whole topic |
| `recent` | read | `days` | Default 1 |
| `organise` | local | `topics` (list; none means all), `tidy` (boolean: also archive stale entries) | Runs by itself after every task that saved something |
| `restore` | local | `lines` (`{topic, section, line}`), `documents` (`{topic, text, expect}`) | What the owner's Undo runs after save, forget or organise; refused in a task |

### reminders

Code: `internal/base/reminders/tools.go`, `reminders.go`.

| Tool | Effect | Arguments | Limits and notes |
|---|---|---|---|
| `add` | local | `text` (required), `why` (required: what it is for, said with it), `at` (required), `repeat`: `daily`, `weekly`, `monthly`, `yearly`, `chat` | `text` and `why` at most 300 characters each (`text_chars`). `at` in local time: `2026-12-04 09:00`, `2026-12-04T09:00`, with seconds, RFC 3339, or a date alone for 09:00 (`morning_hour`). Not more than a minute in the past. The same text at the same time twice is set once. Without `chat`, it is said in Reminders, opened the first time |
| `list` | read | `days` | Without `days`, every reminder still to come; also lists those said but not marked done |
| `done` | local | `id` or `text` | The reminder by its number, or by its text or words of it; words that fit several are refused with the list |
| `snooze` | local | `id` or `text`, `minutes` (≥ 1) or `until` (a local time) | One of the two times |
| `cancel` | local | `id` or `text` | |
| `reopen` | local | `id` or `text` | Brings back one marked done or cancelled; `text` looks among those |

A monthly or yearly repeat counts from its first date: one on the 31st falls on a shorter month's last day. A reminder is said within 30 seconds of its time, again after an hour without an answer, and called late when said more than 10 minutes after its time.

### jobs

Code: `internal/base/jobs/jobs.go`.

| Tool | Effect | Arguments | Notes |
|---|---|---|---|
| `list` | read | none | |
| `save` | local | `name` (required), `schedule`, `prompt`, `chat`, `mode` (`read`), `role`, `until`, `notify` (`digest`), `check` | Creates, or changes only what is given. An empty `mode`, `until` or `notify` clears it. Refused for a protected job, and with a `check` or a `prompt` from a run of the same job: the check decides when a run starts, the prompt what its runs may do |
| `delete` | local | `name` (required) | Keeps a backup for `restore` |
| `notebook` | read | `text` (required, the whole notebook) | Only inside a run of a job that keeps a notebook; replaces it. Its markdown links are the job's arguments. Refused with a `check`: no run changes its job's check |
| `restore` | local | `backup` (required, the id a change returned) | |
| `run` | local | `name` (required), `request` | Starts one full run now, as its schedule would (same role, mode, chat and notebook), without its check; the schedule and next run are unchanged. `request` is what the owner asks this run also to do, in the agent's words: the run's goal has it under `# The owner asks this run also` after the job's prompt, and the run is judged against the job's prompt plus the owner's messages of the task that asked. Works for every job, the owner's too. Refused for an unknown job, one switched off on the host (an empty file in `/etc/claw/jobs`), and one whose run started within 2 hours (`running_for`) and has not ended; one switched off in chat runs once and stays off. The owner's `/jobs run <name>` does the same, without a request |
| `runs` | read | `name` (required), `since_hours`, `limit` | The job's runs, newest first; without `since_hours` or `limit`, every one: number, time, how it went (`unchanged`, `not worth telling`, `told the owner`, `started a task`, `check broken`, `check broken, waiting`, `could not go on`), the task it started, and why: the judge's reason, what it told the owner, the check's error. Kept like tasks; deleted with the job, or when a watch ends |
| `run_info` | read | `name` (required), `run` (required, its number) | One run whole; one that started a task names it, to read with `system` action `task` |
| `switch` | local | `name` (required), `on` (required, boolean) | Switches any job off or on, protected ones included, without touching its file. Switched off, it does not run on its schedule or when idle, `run` (and `/jobs run`) still runs it once and it stays off, and `list` and `/jobs` show it as `switched off in chat`; switched on, it runs at its next slot, never for one it missed. Refused to switch on a job switched off on the host (an empty file in `/etc/claw/jobs`) |

### library

Code: `internal/base/library/tools.go`.

| Tool | Effect | Arguments | Limits and notes |
|---|---|---|---|
| `add` | local | `path` (required), `markdown` | `markdown` required unless the file is `.md`, `.markdown` or `.txt`. The rendering, of any size, is split at its headings into sections, each everything under its heading. A document indexed by an earlier version keeps its sections as they were (parts of at most 6000 characters, headings of at most 120, none above 64 MiB) until its file changes or it is added again |
| `list` | read | none | |
| `outline` | read | `document` (required) | Every heading |
| `search` | read | `query` (required), `document`, `limit` | Without `limit`, every match, best first; each with its section's whole text |
| `read` | read | `section` (required), such as `manual.pdf#12` | One section, whole |
| `remove` | local | `document` (required) | Returns a `restore` call as its Undo; the files wait in the module's folder for 30 days |
| `restore` | local | `removed` (required, what `remove` returned) | Puts a removed document back as it was; returns a `remove` as its Undo. `add` of a new document returns a `remove` the same way |

### issues

Code: `internal/base/issues/tools.go`.

| Tool | Effect | Arguments | Notes |
|---|---|---|---|
| `report_issue` | read | `kind` (required), `summary` (required), `where`, `evidence`, `suggested_fix` | The same problem again raises the count of the known issue |
| `list` | read | `status`: `open` (default), `fixed`, `ignored`; `limit`; `since_hours` | Without `limit` or `since_hours`, every issue of the status |

`kind` is one of `tool-failure`, `timeout`, `missing-ability`, `skill-gap`, `false-block`, `cost-spike`, `user-flagged`. A site that refuses access is a `tool-failure`. No tool closes an issue: that is the owner's.

### system

Code: `internal/base/system/system.go`. The kernel's own state, built by the kernel rather than a module.

| Tool | Effect | Arguments | Notes |
|---|---|---|---|
| `tasks` | read | `since_hours`, `limit` | Without them, every task, newest first |
| `task` | read | `task` (required), `offset`, `limit` | One task: the owner's request (the owner's words it is judged against), what it started with, its result, its conversation (what it wrote, each call with its arguments, each result headed "(Content read from outside)"), the task it continues, and where its work folder is now: `tasks/<id>`, `archive/<id>` once retention moved it, or no longer kept. Read in parts by lines like `files` read: `offset` the first line, `limit` how many, 400 by default |
| `audit` | read | `since_hours`, `limit`, `task`, `verdict`: `allow` or `block`, `tool` (a name, or a prefix ending in `*`) | Without `since_hours` or `limit`, every matching call, newest first |
| `spend` | read | none | This month, by chat, role and ability |
| `abilities` | read | none | The installed abilities with their status, and any box that is degraded or being built |
| `health` | read | none | The same checks as `claw doctor`, run inside the service without root, so those that need root are `skip`. Never the active checks of `sudo claw doctor --deep` ([operations.md: Verifying a host](operations.md#verifying-a-host)) |
| `request_secret` | local | `name` (required, `^[a-z][a-z0-9_]{0,62}$`), `why` (required), `target` (required, one target, as `claw secret help` writes it), `login` (boolean), `user` (a login's user name, optional) | Files a request ([Secret requests](#secret-requests)), `why` as its description, and tells the owner to run `sudo claw secret setup`. A target that does not parse is refused. A request already waiting for that name, a block's or Claw's, is left as it is and the owner is not told again. The value is never asked for in chat |
| `open_chat` | local | `name` (required) | Opens or finds a named chat. Where the channel cannot open chats, posts naming it go to the home chat under its name |

### abilities

Code: `internal/abilities/manager.go`. What the agent installs is recorded as installed by the agent, always in the box zone.

| Tool | Effect | Arguments | Notes |
|---|---|---|---|
| `list` | read | none | |
| `info` | read | `name` (required) | |
| `install` | local | `kind` (required): `plugin`, `skill`, `mcp`; `source`; `content`, `files` (a skill written as text); `box`, `internet`, `box_description`, `name`, `description`, `command`, `steps` | `source`: a workspace path, a git URL (`url#ref`), `npm:package[@version]`, `pypi:package[==version]`. An mcp needs `box`; a new box gets `box_description` as its description and may not take a built-in's name. A skill with `box` joins that box's skills (written in its runtime `box.yaml`); the box must exist and must not allow secrets. The result says the box changed, or, for a box the task created, that it is not among the task's tools and a worker starts with it. The description says a server that needs an API key or a login is the owner's, as a protected ability; `system.md` points to the manifest templates in `claw-guide` |
| `remove` | local | `name` (required) | Rebuilds the box without it |
| `enable`, `disable` | local | `name` (required) | Offers it again, or stops offering it (left out of its box's catalog); nothing is rebuilt |
| `update` | local | `name` (required) | Fetches a newer version, smoke-tests it, keeps the old one on failure |
| `pin` | local | `name` (required), `pinned` (default `true`) | `update` skips a pinned ability |
| `rebuild` | local | `box` (required), `reset_state` | |

## Core tools

The five tools every task is given. Beside them it gets one tool per box, whether or not it holds an ability, and one per built-in in use, both taking `action` and `arguments` ([abilities.md: What the agent sees](abilities.md#what-the-agent-sees-boxes-and-modules)). Code: `internal/loop/tools.go`, `handlers.go`.

| Tool | Effect | Arguments | What it does |
|---|---|---|---|
| `load_skill` | read | `name` (required) | Returns the skill's instructions ([What load_skill returns](#what-load_skill-returns)) |
| `shell` | local | `cmd` (required), `box`, `cwd`, `timeout_seconds` (1–3600) | Runs programs and skill scripts, only for what no skill, box's tool or module's tool does. Runs `bash -c` in `box`, by default the `shell_box` (`default`), never on the host, and never in a box that allows secrets (`protected`). `cwd` defaults to the task's work folder in that box, `/home/claw/.claw/state/<box>/tasks/<id>`, made on first use and kept from one call to the next, and deleted 14 days after its last change; the command writes only there, in the box's state and its share folder (in `home`, the whole workspace), and reads no other box's state. `CLAW_STATE`, `CLAW_SHARE` and `CLAW_BOX` name the two folders and the box. Timeout default `supervisor.tool_timeout` (60 s), at most 1 hour |
| `files` | read (`read`, `list`), local (`write`, `append`, `send`) | `action` (required), `path` (required), `content`, `offset` (≥ 1), `limit` (≥ 1) | See below |
| `spawn` | read | `brief` (required), `role` | Starts a worker with its own small context; several in one step run in parallel. `role` is a role from `config.yaml` (`smart` for a part that needs deep thinking); left out, `worker_role`; an unknown role, or `fast`, is refused, naming the roles there are. A worker shares its task's token limit, cannot spawn, report or send files, and cannot ask the owner: a blocked action goes back to the lead in its finding |
| `report` | read | see below | Posts to the owner |

### files

| `action` | What it does |
|---|---|
| `read` | Text: lines `offset` to `offset+limit-1` (default: every line from `offset`, which defaults to 1), headed `<path> (lines a-b of n)`; a read that would be larger than the input guard (`limits.input_tokens` in `config.yaml`, in bytes as the token estimate counts them (`provider.TextBytes`: four bytes a token, less a block's fixed share)) stops there and says in which line, to read on from there. `.png`, `.jpg`, `.jpeg`, `.gif`, `.webp` up to 20 MB are returned as an image. Binary files are named, not read |
| `list` | A folder's entries with sizes, all of them |
| `write`, `append` | Creates or changes a file, making its folders. Refused in a built-in module's workspace folder (`/home/claw/.claw/modules/memory` and the like) and in the boxes' states (`/home/claw/.claw/state`), except a box's protected configuration: there `write` (not `append`) of text whose question to the owner fits one message of their channel (its own limit, 4096 on Telegram), without a secret's value, by the lead (not a worker, not a read-only job), always asks the owner, quoting the box, the path and the content, without the rules. When the classifier, shown their answer about exactly that write and nothing else of theirs, reads it as approving, it is written through root inside the instance and locked again; the audit log says `decided_by: classifier` |
| `send` | Attaches the file to the next report or the result. Not for workers |

`path` is inside the workspace (a relative path starts at `/home/claw/.claw`). `read` and `list` also open, read-only, as plain reads: `/opt/claw/skills/owner/…` and `/etc/claw/skills/…`, each module's folder `/etc/claw/<module>` (such as `/etc/claw/jobs`), and the files `/etc/claw/config.yaml`, `/etc/claw/rules.yaml` and `/etc/claw/litellm.yaml`. A path that leaves one of those through `..` or a link is refused.

### report

| Argument | Type | Meaning |
|---|---|---|
| `text` | string, required except for `nothing` | Simple markdown |
| `kind` | `update` (default), `result`, `failed`, `needs_you`, `nothing`, `plan` | `update` posts silently and the task goes on; `result` and `failed` end the task; `needs_you` asks and waits, without a task slot; `nothing` ends a task a module started (such as a job's run) without posting (refused in the owner's own tasks); `plan`, only after an action was blocked, puts the agent's plan to the owner once with the blocked calls, and waits like `needs_you` (refused when nothing is blocked) |
| `files` | list of workspace paths | Attached |
| `replies` | list of strings | Short replies suggested under the message (`update`, `result`, `failed`, `needs_you`). A press sends that text as the owner's reply to it |
| `requests` | list of strings | For `needs_you` and `plan`: the separate requests the owner is asked to approve. With several, they are listed numbered, with `All`, one number per request and `None` as suggested replies (the agent's `replies` are not used); the owner's answer, a suggested reply or their own words ("1 and 3", "only the first"), is recorded against each request, and the classifier reads how far it approves each. With one or none, the question is answered as any |
| `default` | string | For `needs_you`: what happens without an answer |
| `deadline` | duration, such as `30m`, `2h` | For `needs_you`: how long to wait, at most 24 h. Default 1 h with a `default`, 24 h without. Without an answer the task goes with its `default`, or else stops, as when the owner stops it |
| `important` | boolean | For the result of a task a module started: worth a notification, at the module's normal level (`contract.Level`) |
| `urgent` | boolean | For a result: the phone buzzes |
| `done` | boolean | For a task a module started: what it was started for is fulfilled, and the module hears so (a watch's `until` is met: the watch ends) |
| `chat` | string | A named chat to post in instead of the task's own; opened the first time. The task's status stays where it was. |

## rules.yaml

`/etc/claw/rules.yaml`, root's, read again within 2 seconds of a change. What the rules mean and why they are as they are: [security.md: Rules](security.md#rules).

| Key | Holds |
|---|---|
| `default_effect` | `read`, `local` or `external`: the class of a tool its manifest gives none. Shipped: `external` |
| `lists` | Named lists of strings: `known_contacts`, `allowed_domains`, your own |
| `redact_fields` | Field names whose values are replaced in every tool result |
| `rules` | Tried in order; the first that matches decides |

A rule:

| Key | Required | Holds |
|---|---|---|
| `name` | no | Shown in the audit log when there is no `reason`; the doctor matches shipped rules by it |
| `tool` | yes | A pattern over `ability.tool` (or `shell`, `files`, …), or a list of patterns, any of which may match; `*` matches anything; case is ignored |
| `effect` | no | `read`, `local` or `external`, or a list of them; left out, `external` |
| `args` | no | Conditions, all of which must hold: `"pattern"`, `{regex}`, `{in}`, `{not_in}`, `{domain_in}`, `{domain_not_in}` (each naming a list), `{empty: true/false}` |
| `verdict` | yes | `allow`, `ask`, `block` or `classify` |
| `reason` | no | What the agent is told on a block |

Unknown keys are errors.

| Mistake | Error |
|---|---|
| A misspelt key | `/etc/claw/rules.yaml: line 1: field defualt_effect not found in type guard.Rules` |
| No `tool` | `rule "x": tool is required` |
| An empty pattern in `tool` | `rule "x": a tool pattern is empty` |
| Another verdict | `rule 1: verdict "maybe" must be allow, ask, block or classify` |
| A list not defined | `rule "r": argument "to": list "nobody" is not defined under lists` |
| Two conditions on one argument | `give exactly one of glob, regex, in, not_in, domain_in, domain_not_in, empty` |

## Prompt files

Instructions in `/etc/claw/prompts`, root's: Claw's own at its top, and each built-in module's in a folder of its name, `/etc/claw/prompts/<module>/`, shipped in the binary from `internal/base/<module>/prompts/` ([modules.md: Prompts](modules.md#prompts)). Each is read afresh on every use, so an edit takes effect at once, without a restart. `sudo claw bootstrap --update` replaces those that differ from the shipped ones; `--force` also replaces `config.yaml`, `rules.yaml` and `litellm.yaml`, keeping yours as `<name>.before-force` ([operations.md](operations.md#--force-start-again-from-the-shipped-files)). Each must keep the input and answer fields its helper uses; a test holds the shipped files to them.

| File | Read by | When | Editing it changes |
|---|---|---|---|
| `system.md` | the main model, at the head of every task and worker | every request | How the agent works: its rules, tone and habits, and what it does after a block, an answer of the owner's about one, or a change the result check flags. It is the start of the cached prefix, so a change makes the next request of each chat pay to read the prefix again. In a main task each built-in in use adds its own skills after it, from `/etc/claw/skills`, and its actions, from the binary ([modules.md: Guide](modules.md#guide)); workers do without |
| `classifier.md` | the classifier (`assist.role`, normally `fast`) | every checked call (not a plain read) and every secret's use that the rules did not settle | What is allowed and blocked against the owner's words, how an approval the owner gave when asked counts, that the agent's words explain a call and never permit it, and when to add a note. It is shown a first line naming the field the owner's words are in (`owner_` and a marker made for each question: their `messages` and `approvals`), then the question as JSON, everything the agent wrote a string in it. It answers `verdict` (`allow` or `block`), `reason` (one sentence the owner could read), for an allow `cites` (the id of the message or approval of the owner's that backs it) and `quote` (its words, copied from that entry; missing, not found there, or an entry that does not cover the call, the allow is a block the owner is asked about), and, optionally, `note` with `note_quote`: a doubt for the agent, which changes nothing about the verdict, and the words of the agent's or the call's arguments it doubts (not found there, the note is dropped). One bar for every task |
| `quick.md` | the message pass (`assist.quick`) | every message from the owner, before the task | Taking note without being asked and the quick answer. What is saved to memory, which reminders are set and which watches are started is each module's own guidance, added after it from the binary ([modules.md: Guide](modules.md#guide)) |
| `result-check.md` | the result check (`assist.check`) | before a task's result is posted | What counts as a claim that did not happen, and which of the task's changes seem to carry planted instructions: it flags them, each with a reason (`flag`), and undoes nothing. How each module's changes show, and when one is planted, is the module's own guidance, added after it from the binary ([modules.md: Guide](modules.md#guide)) |
| `jobs/watch.md` | the watch judgement | a job's check output changed | What counts as relevant, urgent, done or needing a full run |
| `memory/organise.md` | memory | after a task that saved something or in which the owner wrote again after their request; `memory.organise`; the weekly tidy | How entries are filed into topics, merged and tidied, and which preferences the owner's messages show |
| `memory/keep.md` | memory | before a task's older turns are summarised away | Which facts from those turns are kept |
| `memory/preference.md` | memory | the owner presses Undo, reacts 👎 or uses `/issue` (kinds `undo`, `disliked`, `note`) | Whether a lasting preference is saved, and under which section |
| `memory/owner.md` | memory, at the head of its "The owner" section | every task and the message pass | How the agent uses what memory knows of the owner: their name and work, how to write to them, what deserves their attention, corrections, and that none of it is a permission |
| `compact.md` | the chat summary | Claw is idle and a chat's summary is over `chats.compact_above_chars` (2400) of the kernel's settings | How a chat's rolling summary is shortened |
| `task-compact.md` | the task's own model, as its last message | a task's turns passed `context.recent_turns_tokens` | What the summary that replaces a long task's turns keeps. Without the file the task stops |
| `chat-log.md` | the task's own model, as its last message | a task of more than two steps finished well | What the one paragraph for the chat's summary says. Without the file the task is summed up from its request and result |

`claw doctor` fails when one of these files is missing.

What the agent reads after a block, after the owner answers a question about one (or a `needs_you` question), and when the result check flags a change is no prompt file: the code writes what happened, as facts ("Blocked: <call> was not allowed. <reason>", "The owner answered: <their words>. Nothing has run yet …", "The result check flags: <change>, because <why>. Undo: <calls>."), and `system.md` says how to go on. Each rule it states for these flows is also enforced by the code ([architecture.md](architecture.md)).

## Module settings

Every limit, period and size of a built-in module, `system` included, is in its settings file, `/etc/claw/<name>/config.yaml`, read again on its next use ([operations.md: Module settings](operations.md#module-settings)). The shipped files list every key with its default and a comment on what it does, and are the reference: a test holds each to its module's defaults.

| Module | File in the repository | Keys | Groups |
|---|---|---|---|
| `issues` | `etc/issues/config.yaml` | 8 | `stored` (what one issue keeps), `complaint` (a result the owner disliked, or `/issue`) |
| `jobs` | `etc/jobs/config.yaml` | 7 | `every`, `idle_least`, `check` (a watch's check: broken retry), `running_for`, `notify` (whether a job's report, and the digest, buzz: `job_report` `true`, `false` or `when_relevant`; `digest`), `role` (the model role of a job that names none: `fast`) |
| `library` | `etc/library/config.yaml` | 2 | `documents` (how long a removed one is kept), `search` (how a heading weighs) |
| `memory` | `etc/memory/config.yaml` | 22 | `shown` (what every task sees), `owner` ("The owner", and the log of the owner's messages kept), `search` (how matches rank), `tools`, `topics`, `keep`, `organise` (and the tidy), `overview` (`/memory`) |
| `reminders` | `etc/reminders/config.yaml` | 7 | `say` (how often, again after, late after), `ahead` (the days every task is told about), `morning_hour`, `text_chars`, `later` (the snooze reply) |
| `system` | `etc/system/config.yaml` | 0 | none: the file stays, as every module's does |

What stays in the code is part of a format, not a limit: the shape of a name (a job's 61 characters, a topic's file name), a heading's length as a memory topic is read, how an issue is fingerprinted, file permissions, buffer sizes.

## Kernel settings

The kernel's own limits that are not in `config.yaml` are in its settings file, `/etc/claw/kernel/config.yaml` (in the repository `etc/kernel/config.yaml`). It works as a module's settings file does: read again on its next use, no restart; a key left out is its default; a file with an unknown key or a bad value is not used, the last good settings stay, and `claw doctor` names the line ([operations.md: Kernel settings](operations.md#kernel-settings)). The shipped file lists every key with its default and a comment, and a test holds it to the defaults in code (`config.KernelDefaults`). Every number must be above zero.

| Key | Default | What it bounds | Used in |
|---|---|---|---|
| `tasks.cut_offs` | 3 | answers in a row that may reach the model's output limit before the task, or a worker, gives up | `internal/loop/run.go`, `worker.go` |
| `tasks.short_steps` | 2 | steps a task may take and still be summed up in its chat from its own request and answer, without asking the model | `internal/loop/finish.go` |
| `tasks.work_folder_days` | 14 | days a task's work folder in a box is kept after nothing in it changed | `internal/abilities/sessions.go` |
| `chats.compact_above_chars` | 2400 | characters above which a chat's summary is rewritten more compactly when Claw is idle | `internal/loop/maintain.go` |
| `catalog.description_chars` | 300 | characters of each description a box's catalog and the list of skills show: a skill's, an ability's, a tool's and each of its arguments', a resource's; a longer one is cut at a word | `internal/abilities/catalog.go` |

## Fixed limits

Values in the code, not in `config.yaml`, the kernel's settings or a module's settings. Changing one needs a new binary. Limits that `config.yaml` sets (task steps, tokens and time, budget, supervisor timing, the tool timeout) are in its own comments ([operations.md](operations.md#configuration)); the kernel's in its settings ([Kernel settings](#kernel-settings)); the modules' in theirs ([Module settings](#module-settings)).

### What reaches the model

| Limit | Value | Applies to | Set in |
|---|---|---|---|
| Tool result | Whole, never cut for its kind: no list, line, entry or image count. The one guard is the input guard, `limits.input_tokens` in `config.yaml` (tokens estimated as `provider.EstimateTokens` counts them: four bytes a token, and a fixed share per block): a result larger than it, or than what is left of the context of the role's models (`models`: context less output), is saved whole to `/home/claw/.claw/tasks/<id>/results/result-*.txt`, and the model gets as much of the beginning as fits, with a note naming the file, the two together within the guard; the same result gives the same file; an image that does not fit is left out, and the model told so. A block's message is the kernel's, about the agent's own call: only the room bounds it | every tool result in a task | `internal/loop/run.go` (`fit`), `internal/contract/trim.go` (`Spill`) |
| Images in a result | longest side downscaled to 1024 px; pictures over 50 megapixels not decoded | every tool result | the same |
| `files` read | images up to 20 MB; text whole, stopped at the input guard | `files` | `internal/loop/handlers.go` |
| `system.task` read | every line from `offset` unless the call names `limit` | `system` | `internal/base/system/task.go` |
| Answer length | All the model can write, thinking included: its `output` under `models` in `config.yaml`, up to the output guard, `limits.output_tokens` (32000); how many cut-off answers in a row a task survives is `tasks.cut_offs` ([Kernel settings](#kernel-settings)) | every model request | `internal/provider/roles.go` |
| Request deadline | 15 minutes | every model request | `internal/provider/anthropic.go` |
| Turns handed to a compaction | every part whole; memory reads the newest parts that fit the input guard, each whole | summarising a long task | `internal/loop/run.go` |
| `cli` usage text | whole, 15 s to answer | `cli` tools | `internal/abilities/sessions.go` |
| Description in a catalog | `catalog.description_chars` of the kernel's settings (300), cut at a word and ended in `…`: a skill's, an ability's, a tool's and each of its arguments', a resource's; the whole stays in the index, and a call to a tool's wrong name shows the whole of the one meant | the list of skills and a box's catalog | `internal/abilities/catalog.go` |
| Status line | the task's request whole, its first line; shortened only to fit one message of the channel (its own limit, 4096 on Telegram) | a task's status in chat | `internal/chat/status.go` |

### Time

| Limit | Value | Applies to | Set in |
|---|---|---|---|
| `shell` | default `supervisor.tool_timeout`, at most 1 hour | `shell` | `internal/loop/handlers.go` |
| `abilities.install`, `abilities.update`, `abilities.remove`, `abilities.rebuild` | 1 hour, not `supervisor.tool_timeout`: they build a box | the agent's calls | `internal/abilities/manager.go` |
| Recipe script | 45 minutes each | builds | `internal/abilities/build.go` |
| Command in an instance with no other deadline | 30 minutes | Incus calls | `internal/vm/incus.go` |
| Host command | 90 minutes | `claw abilities …` and other commands over the control socket | `internal/kernel/control.go` |
| Server start and handshake | 45 s; listing tools 30 s | MCP servers | `internal/abilities/sessions.go` |
| Idle | no task or message for as long as the provider keeps a cached prompt: its kind's own lifetime (an hour for `anthropic`), or `cache_ttl` | `idle` jobs, memory's tidy, chat compaction | `internal/kernel/idle.go` |
| Degraded unit | the repair ladder again after 1, 5 and 15 minutes, then every hour | supervision | `internal/abilities/supervisor.go` |
| Module thread restart | 5 s, doubling to 10 minutes | built-in modules | `internal/kernel/supervise.go` |
| Chat channel restart | 2 s, doubling to 15 minutes; reset after 10 minutes up | chat adapters | `internal/chat/channels.go` |
| `needs_you` | 1 hour with a default, 24 hours without; a deadline at most 24 hours | `report` | `internal/loop/handlers.go` |
| A blocked action | one retry offered after a block, until the owner is asked; 24 hours for the owner's answer; blocks wait for the agent's plan and are asked about in one question with it; a plan cut so that the whole question fits one message of the owner's channel (its own limit, 4096 on Telegram); once approved, only an action outside it asks again; the same action asked about once per run; after an answer other than yes, nothing else asked about in that step | the guard's classifier blocks | `internal/loop/blocked.go` |
| Files sent without a word | 24 hours for the owner to say what to do with them; nothing is done without an answer | a message of files alone | `internal/loop/files_only.go` |

### Sizes

| Limit | Value | Set in |
|---|---|---|
| Recipe failure output | whole | `internal/abilities/build.go` |
| A task's name for the owner | the whole first line of, in order: the owner's own words it started with (never the context lines of the replies they answered), its label (what a module's task is a run of, such as a job's name), the first of the owner's words it is judged against, its goal; quoted, with its number; `/status` shows the same | `internal/loop/names.go` |
| A blocked action, quoted to the owner | its whole arguments, redacted; a question over one message of the channel goes along as a file | `internal/guard/guard.go` |
| Arguments the classifier sees | whole, as text; a question larger than the input guard (`limits.input_tokens`, in bytes as the token estimate counts them (`provider.TextBytes`: four bytes a token, less a block's fixed share)) or the room of the classifier's models is not put to the model: the action is blocked, not asked about, and the agent told to make it smaller | `internal/guard/classifier.go` |
| What the classifier sees of the task | every tool used, with counts; every blocked call; for a call that carries secrets, every allowed call of the task to the same ability; each earlier call's arguments as the audit log keeps them (2000 bytes); the agent's words of the turn, whole | `internal/guard/guard.go`, `internal/guard/classifier.go` |
| What the result check reads | the result and the owner's request whole, and each call that ran with its arguments as the audit log keeps them | `internal/assist/result.go`, `internal/loop/account.go` |
| Names | ability, box, skill 41 characters; job 61; secret 63 | `internal/abilities/manifest.go`, `internal/base/jobs/job.go`, `internal/secrets/secrets.go` |

### Telegram

Set in `internal/channels/telegram/telegram.go`. Longer text is split; a file over a limit is refused with the reason.

| Limit | Value |
|---|---|
| Message text | 4096 UTF-16 units |
| Caption | 1024 UTF-16 units |
| File sent | 50 MB |
| Photo sent as a photo | 10 MB; larger goes as a document |
| File received | 20 MB |
| A reply's id (button data) | 64 bytes |
| Long poll | 50 s, given up 15 s later; retries from 1 s doubling to 1 minute, on a new connection after one given up |
| API call | 60 s; an upload or download 10 minutes |
