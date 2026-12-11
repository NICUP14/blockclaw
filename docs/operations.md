# Operations

The host reference: every command, every setting, every file, and what to do when something is wrong. The install route is [install.md](install.md). Using Claw from chat (chats, memory, reminders, jobs, chat commands) is [using.md](using.md). A block's own setup and help is in its page, `blocks/<name>/README.md`, and its guide skill, which installs with it.

Commands that change the host need root. Claw never runs them for you: you type them.

## In this page

- [Commands](#commands)
  - [The claw command](#the-claw-command)
  - [Exit codes and output](#exit-codes-and-output)
  - [Examples](#examples)
  - [tools/deploy/host-prep.sh](#toolsdeployhost-prepsh)
- [Configuration](#configuration)
  - [When a change takes effect](#when-a-change-takes-effect)
  - [Models: providers, roles, effort, prices, sizes](#models-providers-roles-effort-prices-sizes)
  - [Budget, limits and context](#budget-limits-and-context)
  - [Supervisor](#supervisor)
  - [Chat and notifications](#chat-and-notifications)
  - [Features and the fast model's helpers](#features-and-the-fast-models-helpers)
  - [Shell box and time zone](#shell-box-and-time-zone)
  - [Module settings](#module-settings)
  - [Kernel settings](#kernel-settings)
  - [The shipped jobs](#the-shipped-jobs)
- [Files and folders](#files-and-folders)
- [Bootstrap](#bootstrap)
  - [What each step does](#what-each-step-does)
  - [What --update replaces, and what it never does](#what---update-replaces-and-what-it-never-does)
  - [--force: start again from the shipped files](#--force-start-again-from-the-shipped-files)
  - [Changing a service unit](#changing-a-service-unit)
- [Doctor](#doctor)
  - [Host checks](#host-checks)
  - [Checks of the running kernel](#checks-of-the-running-kernel)
- [Secrets](#secrets)
  - [Set a secret](#set-a-secret)
  - [Set a login](#set-a-login)
  - [Change, switch off, remove, list](#change-switch-off-remove-list)
  - [Rotate the provider key](#rotate-the-provider-key)
  - [Rotate the gateway key](#rotate-the-gateway-key)
- [Models and the gateway](#models-and-the-gateway)
  - [Add a model or a provider](#add-a-model-or-a-provider)
  - [Change which model a role uses](#change-which-model-a-role-uses)
  - [Move the LiteLLM pin](#move-the-litellm-pin)
- [Updating](#updating)
  - [Update Claw](#update-claw)
  - [Update from a checkout](#update-from-a-checkout)
  - [From a checkout to the package](#from-a-checkout-to-the-package)
  - [Roll back](#roll-back)
  - [Update the host](#update-the-host)
- [Verifying a host](#verifying-a-host)
- [Backup and restore](#backup-and-restore)
  - [What to back up](#what-to-back-up)
  - [Take a backup](#take-a-backup)
  - [Restore on the same machine](#restore-on-the-same-machine)
  - [Move to new hardware](#move-to-new-hardware)
- [Boxes without KVM](#boxes-without-kvm)
- [Stopping and pausing](#stopping-and-pausing)
- [Uninstalling](#uninstalling)
  - [Remove a block](#remove-a-block)
  - [Remove BlockClaw](#remove-blockclaw)
- [Logs](#logs)
  - [The host scripts' logs](#the-host-scripts-logs)
  - [What Claw did: make debug](#what-claw-did-make-debug)
- [AppArmor: from complain to enforce](#apparmor-from-complain-to-enforce)
- [Troubleshooting](#troubleshooting)
  - [A database is reported corrupt](#a-database-is-reported-corrupt)
  - [The disk is full](#the-disk-is-full)

## Commands

### The claw command

`claw help` (or `claw` alone) prints the list. Commands that talk to the running kernel go through its control socket, `/run/claw/control.sock` (mode 660, folder 750, the `claw` user's), so they need `sudo`.

| Command | sudo | What it does |
|---|---|---|
| `claw run` | no (the service) | Runs the kernel. Only `claw.service` runs this |
| `claw status` | yes | Running and queued tasks; every box, ready, being built, degraded or not ready; then one line that counts them, such as `1 running · 1 queued · 4 of 5 boxes ready · 1 degraded` |
| `claw doctor` | yes, for every check | Checks the host, then asks the kernel for its own health ([Doctor](#doctor)) |
| `claw doctor --deep` | required | The same, then tries the services, the gateway, the secrets and every box's instance from the inside ([Verifying a host](#verifying-a-host)) |
| `claw bootstrap` | required | Sets up the host; safe to run again ([Bootstrap](#bootstrap)) |
| `claw bootstrap --update` | required | The same, and replaces shipped files that changed, and removes those this version no longer ships while unchanged ([What --update replaces](#what---update-replaces-and-what-it-never-does)) |
| `claw bootstrap --force` | required | The same, and replaces every shipped file, yours included; each one replaced is kept as `<name>.before-force` ([--force](#--force-start-again-from-the-shipped-files)) |
| `claw version` | no | Prints the version |
| `claw abilities list` | yes | Everything installed: kind, status, source |
| `claw abilities info <name>` | yes | One ability in full |
| `claw abilities add <plugin\|skill\|mcp> <source> [flags]` | yes | Installs an ability. The kind is always stated |
| `claw abilities remove <name>` | yes | Deletes one the agent or you installed at runtime. Shipped and protected ones can only be disabled |
| `claw abilities enable\|disable <name>` | yes | Offers it again, or stops offering it (left out of its box's catalog); nothing is rebuilt |
| `claw abilities update <name>` | yes | Fetches the newest version and tests it; restores the old one on failure |
| `claw abilities pin\|unpin <name>` | yes | `update` skips a pinned one, and the agent does not replace a pinned skill |
| `claw abilities rebuild <box> [--reset-state]` | yes | Recreates the box's instance from its recipe. `--reset-state` also deletes its settings and logins (`/home/claw/.claw/state/<box>`) |
| `claw secret set <name> --target <t>... [--about "<text>"]` | required | Seals a secret to the TPM ([Secrets](#secrets)) |
| `claw secret set <name> --login --target <t>...` | required | Seals a login: a user name and a password |
| `claw secret target <name> <target>...` | required | Replaces its targets |
| `claw secret disable\|enable <name>` | required | Switches it off (filled in nowhere) or on |
| `claw secret list` | required | Name, kind, targets, the line about it, switched off. Never a value. It ends with a count, such as `3 secrets · 1 switched off` |
| `claw secret remove <name>` | required | Deletes it |
| `claw secret request <name> --target <t>... [--about "<text>"] [--login [--user <name>]]` | required | Files a request for a secret that is not set yet ([Requests: set what is asked for](#requests-set-what-is-asked-for)) |
| `claw secret request --from <secrets.yaml>` | required | Files a block's requests; `claw install` runs it |
| `claw secret setup` | required | Goes through the requests one by one: you type each value, or press Enter to skip it |
| `claw secret help` | no | The targets and how to write a placeholder |
| `claw install` | no | Lists the blocks there are to install |
| `claw install <block> [args]` | required | Installs a block: runs the blocks' `install` script with the arguments unchanged, keeping its output and exit status. The package's `claw` runs those in `/usr/share/blockclaw/blocks`; a `bin/claw` built in a checkout, the checkout's `blocks/` |
| `claw uninstall <block> [--dry-run] [--purge]` | required | Removes what the block's install placed: runs the blocks' `uninstall` script the same way ([Remove a block](#remove-a-block)) |
| `claw bootstrap --remove [--dry-run]` | required | Removes Claw's own files from `/etc/claw` as bootstrap's receipt lists them, each while unchanged; yours stay ([Remove BlockClaw](#remove-blockclaw)) |
| `claw receipt <command> <block> …` | required | A block's receipt: what `blocks/install` and `blocks/uninstall` run, not for you to type |
| `claw <command> [<subcommand>] [args] [--name value]` | yes | A built-in module's command, carried out by the running kernel; the module reads its own words. Those that ship are below |
| `claw issues` | yes | The open issues, as `/issues` shows them |
| `claw issues export [--status open\|fixed\|ignored]` | yes | The issue log as markdown. Default: open and fixed |
| `claw issues fix\|ignore\|reopen <id>` | yes | Changes an issue's state. A fixed issue that recurs reopens |
| `claw help` | no | The list of commands |

`abilities add` takes the kind, the source and flags; what each kind accepts, every flag, and what an install does are in [abilities.md: Installing](abilities.md#installing). Removing, updating, pinning and switching an ability off are in the sections after it.

`secret set` reads the value from the terminal without showing it. When standard input is not a terminal, it reads one line for a secret, and two (user name, then password) for a login. `secret setup` reads its answers the same way.

### Exit codes and output

| Command | Exit code |
|---|---|
| Any command that worked | 0 |
| Any error | 1, with `claw: <what went wrong>` on standard error |
| `doctor` | 1 when any line, host or kernel, is `FAIL`. `warn`, `skip` and `info` do not fail it. It prints `claw: some checks failed`. `doctor --deep` without root: 1 before any check, `claw: doctor --deep … run: sudo claw doctor --deep` |
| `bootstrap` | 1 when a step failed: `claw: <n> step(s) failed; fix them and run bootstrap again`. The doctor report it prints after does not change the code |

`doctor`, `doctor --deep` and `bootstrap` print the problems first, under `Problems:`: every `warn` and `FAIL` line, each with what to do. They end with one line that counts every check, the running kernel's too, such as `38 OK · 2 warnings · 1 FAIL` (and `· 3 skipped`, `· 1 for information` when there are any).

`doctor` without `sudo` on a running host fails on purpose: `FAIL  the kernel does not answer: permission denied on the control socket; run this command with sudo`.

### Examples

```sh
sudo claw status
sudo claw doctor
sudo claw abilities list
sudo claw abilities info reminders
sudo claw abilities add skill ./plot-sheets
sudo claw abilities add mcp npm:@acme/ocr-server@1.4.0 --box ocr
sudo claw abilities add mcp ./server.yaml --protected
sudo claw abilities disable library
sudo claw abilities rebuild default
sudo claw abilities rebuild default --reset-state
sudo claw secret set anthropic_api_key --target gateway
sudo claw secret list
sudo claw issues export > issues.md
sudo claw issues export --status ignored
sudo claw issues fix 12
claw version
```

### tools/deploy/host-prep.sh

To update a host later, use `tools/deploy/host-update.sh` ([Update Claw](#update-claw)).

```sh
sudo tools/deploy/host-prep.sh             # once, before bootstrap; then reboot
sudo tools/deploy/host-prep.sh --cleanup   # removes the AppArmor self-test profile
```

Run it with `sudo` from your own account, not from a root shell. Both bootloader changes are optional, and Claw runs without them (doctor warns where AppArmor is off). It:

1. Adds `lsm=landlock,lockdown,yama,integrity,apparmor,bpf` to `GRUB_CMDLINE_LINUX_DEFAULT` unless AppArmor is on already, makes `/boot/vmlinuz-linux-cachyos-lts` the default entry (`GRUB_TOP_LEVEL`) where it is installed (the LTS kernel is recommended, not required), and regenerates `/boot/grub/grub.cfg` when either changed. The first run keeps the originals as `/etc/default/grub.pre-claw` and `/boot/grub/grub.cfg.pre-claw`. Without GRUB (another bootloader, or a VPS) it leaves the bootloader alone and says what it would have done.
2. Enables `apparmor.service` and installs a self-test profile, `/etc/apparmor.d/claw-preflight`.

That is the part that needs a reboot. Incus's first set-up and the firewall are bootstrap's ([What each step does](#what-each-step-does)).

It ends with the checks to run after the reboot. Every step looks first, so a second run is safe. Run `--cleanup` once the checks pass: until then the self-test profile also shows up in the doctor report, as `AppArmor profile claw-preflight`.

To undo the bootloader change: copy `/etc/default/grub.pre-claw` back over `/etc/default/grub`, then `sudo grub-mkconfig -o /boot/grub/grub.cfg`.

## Configuration

`/etc/claw/config.yaml` is root's and Claw's own. Every key is optional: one you leave out takes the default below. A key Claw does not know is an error, named with its line. An ability's settings are never here; each keeps its own ([abilities.md: Configuration](abilities.md#configuration)).

```sh
sudoedit /etc/claw/config.yaml
sudo claw doctor                  # the config.yaml line names any mistake, with its line number
sudo systemctl restart claw
```

With a mistake in the file, the kernel does not start. systemd tries again every 2 seconds, and the log says `claw: /etc/claw/config.yaml: line <n>: …`.

### When a change takes effect

| File | Read | After you edit it |
|---|---|---|
| `/etc/claw/config.yaml` | at start | `sudo systemctl restart claw` |
| `/etc/claw/rules.yaml` | checked every 2 seconds | nothing. A file that does not parse is logged (`rules.yaml changed but is invalid; keeping the previous policy`) and the last good rules stay |
| `/etc/claw/prompts/*.md`, `/etc/claw/prompts/<module>/*.md` | each time it is used | nothing |
| `/etc/claw/litellm.yaml` | when the gateway starts | `sudo systemctl restart claw-litellm`; after naming a new secret, `sudo claw secret set …` ([Add a model or a provider](#add-a-model-or-a-provider)) |
| `/etc/claw/abilities/`, `/etc/claw/skills/`, `/etc/claw/boxes/` | checked every 3 seconds | nothing |
| `/etc/claw/<module>/config.yaml` | on its next use | nothing. A file with an unknown key or a bad value is logged and reported by `claw doctor`; the last good settings stay ([Module settings](#module-settings)) |
| `/etc/claw/kernel/config.yaml` | on its next use | nothing, as for a module's settings ([Kernel settings](#kernel-settings)) |
| `/etc/claw/jobs/` | within half a minute | nothing ([using.md](using.md)) |
| a secret | at start | `claw secret …` restarts Claw and the gateway itself |

### Models: providers, roles, effort, prices, sizes

| Key | Default | What it does |
|---|---|---|
| `providers.<name>.kind` | `anthropic` | The API format Claw speaks to it. `anthropic` (Anthropic Messages) is the only one |
| `providers.<name>.base_url` | `http://127.0.0.1:4000` | Where it listens. Left out, it is the gateway, never a provider's public address |
| `providers.<name>.key` | `litellm_key` | The name of the secret that holds its key. Never the key itself |
| `providers.<name>.cache_ttl` | the kind's own: `1h` for `anthropic` | How long the provider keeps the fixed start of each request cached, one of the lifetimes its kind offers (`anthropic`: `5m` or `1h`; doctor and the start refuse another). It is also how long after a task finished a reply to one of its messages continues it, instead of starting a new task |
| `roles.<role>` | `fast: [litellm/claude-haiku-5-5]`, `default: [litellm/claude-sonnet-5-5]`, `smart: [litellm/claude-opus-5-5]` | The models of each role, written `provider/model`. Several are fallbacks, tried in order. `fast` and `default` are required. The work decides which role runs: [using.md: Which model runs](using.md#which-model-runs) |
| `worker_role` | `default` | The role workers run on, unless the task names another for one (`spawn` with `role`). Never `fast` |
| `effort.<role>` | `fast: high`, `default: medium`, `smart: high` | How hard the role's model thinks: `low`, `medium`, `high`, `xhigh` or `max` |
| `prices.<provider/model>` | none: only what the file says | US dollars per million tokens: `input`, `output`, `cache_read`. Every model in a role needs one, or Claw does not start and `claw doctor` names each model without one. The shipped file prices the three models above |
| `models.<provider/model>` | none: only what the file says | What the model can take and write, in tokens, as its provider documents it: `context`, its context window (the request and the answer together), and `output`, the most one answer may be, thinking included. Every request asks for `output`, or `limits.output_tokens` when that is less; a tool result too big for `context` less that answer, after what the task already holds, is saved to a file and the model gets what fits. Every model in a role needs one, as with `prices`. The shipped file sizes the three models above. A provider may count the answer asked for against a per-minute output limit when the request starts: if requests are refused for that (HTTP 429), lower `limits.output_tokens` |

A provider you write replaces the default entry whole; its `cache_ttl` and `base_url` still default. The `provider` part of a model name (`litellm/…`) is a key under `providers`; the `model` part is a `model_name` in `litellm.yaml`.

### Budget, limits and context

| Key | Default | What it does |
|---|---|---|
| `budget.monthly_usd` | `200` | The monthly cap, counted from what providers report and `prices` |
| `budget.warn_at` | `[75, 90, 100]` | Percent of the cap; one warning each per month. Nothing is cut back by itself |
| `limits.tasks` | `3` | Tasks running at once; the rest wait in a queue |
| `limits.workers` | `5` | Workers running at once, across all tasks |
| `limits.task_tokens` | `400000` | Tokens a task may use, its workers included |
| `limits.task_steps` | `80` | Model turns a task may take. Then it stops and says `the step limit of 80 was reached` |
| `limits.task_time` | `1h` | How long a task may run, not counting time waiting for you |
| `limits.output_tokens` | `32000` | The output guard: the most one answer may be, thinking included, against a model writing without end. A model's own `output` under `models` is used when it is less. An answer cut off at it counts toward `tasks.cut_offs` in the kernel's settings |
| `limits.input_tokens` | `100000` | The input guard: the most one piece may put into a model's context, a tool's result, a file read or a question to the safety check. It guards against garbage, such as a huge log, being read and paid for on every step. A result over it is saved whole to a file in the task's folder and the model shown its beginning; a file read stops there and says where to read on; a question to the safety check over it is refused, and the agent told to make the call smaller. Nothing else cuts what a model reads |
| `context.recent_turns_tokens` | `100000` | Recent turns kept whole in a task's context; older ones are summarised. With `limits.input_tokens` it must fit the room of every role that runs tasks (each model's `context` less the answer it is asked for), or doctor and the start refuse it |

### Supervisor

| Key | Default | What it does |
|---|---|---|
| `supervisor.probe_every` | `1m` | How often each box and each protected ability is checked |
| `supervisor.failures` | `3` | This many failed checks… |
| `supervisor.window` | `5m` | …within this time mark it degraded |
| `supervisor.needs_you_after` | `1h` | Degraded this long sends you one message: `**<name>** has been failing for over 1h0m0s. …` |
| `supervisor.tool_timeout` | `60s` | Deadline of one tool call, unless its manifest sets its own |

How supervision climbs from retry to rebuild: [abilities.md: Supervision](abilities.md#supervision).

### Chat and notifications

| Key | Default | What it does |
|---|---|---|
| `channels.telegram.token` | none | The name of the secret holding the bot's token (shipped: `telegram_bot_token`) |
| `channels.telegram.owner_ids` | none | Your Telegram user ids. Only they are heard, in any chat the bot is in. Everyone else is dropped and logged. A channel's keys other than `token` are its adapter's own: the Telegram adapter reads and checks them, and `claw doctor` reports what it refuses |
| `notify.result` | `true` | A result makes your phone buzz |
| `notify.failed` | `true` | A failed task buzzes |
| `notify.needs_you` | `true` | A question for you buzzes |

`false` under `notify` means the message comes silently, not that it is not sent. An urgent message always buzzes. A module's own messages, and the results of the tasks it starts, buzz as its own settings say: a job's report and the digest by `notify` in `/etc/claw/jobs/config.yaml` ([Module settings](#module-settings)), a reminder always. Claw talks to you through one chat channel: `channels` holds one entry, and it needs a token and at least one owner id.

### Features and the fast model's helpers

| Key | Default | What it does |
|---|---|---|
| `features.<name>` | every feature on | `false` switches a built-in off. The names: `issues`, `jobs`, `library`, `memory`, `reminders`, `system`. A protected ability of the same name replaces one. An unknown name stops the kernel at start |
| `assist.quick` | `true` | The fast model goes over every message you send: takes note with the tools of the modules in use (remembers, sets reminders and watches, as each module's `quick.md` says), answers what needs no task |
| `assist.check` | `true` | The fast model checks every result against what actually ran |
| `assist.role` | `fast` | The role of these helpers, and also of judging actions (the classifier) and picking tools |
| `assist.max_steps` | `3` | Turns the pass over a message may take, 1 to 10 |
| `assist.tools` | unset: each module in use names its own (`memory`, `reminders` and `jobs` name all their tools) | Patterns over `ability.tool` the fast model may run. Set, the list replaces the modules' (`[]` allows none). Undo is not limited by it: it runs the reverse a module wrote, because you chose to. Tools that reach the outside world never run outside a task, whatever is listed |

What these helpers do from your side: [using.md](using.md). Their prompts: [reference.md](reference.md).

### Shell box and time zone

| Key | Default | What it does |
|---|---|---|
| `shell_box` | `default` | The box where shell commands and skill scripts run when a task names no other (`shell` takes a `box`). It must have a box folder |

There is no time zone key. Reminders and schedules use the system's zone, read when Claw starts:

```sh
sudo timedatectl set-timezone Europe/Vienna
sudo systemctl restart claw
```

The doctor report shows it (`ok    timezone: CET (UTC+1), from the system`), and so does the log line `claw is running`.

### Module settings

```sh
sudoedit /etc/claw/memory/config.yaml
```

Each built-in module has its own settings file: `/etc/claw/<name>/config.yaml`, for `issues`, `jobs`, `library`, `memory`, `reminders` and `system`. It holds every limit, period and size the module uses: how many results a search returns, how much of memory a task is shown, how often reminders are looked at, how long a removed document can be put back, whether a job's report buzzes. Bootstrap installs each one with every key at its default and a comment saying what it does; the files in the repository's `etc/<name>/config.yaml` are the same and serve as the reference.

- Change a value and save. The module reads the file again on its next use: no restart.
- Leave a key out, or delete the file, and the default applies. A plain bootstrap puts a deleted file back.
- A file with an unknown key or a bad value (a word where a number goes, a number out of range) is not used at all. The module keeps the last good settings, logs the problem, and `claw doctor` reports `FAIL  /etc/claw/<name>/config.yaml is not used, …: line <n>: …` until you fix it.
- `bootstrap --update` removes from your file the keys the new version no longer has, and only them; it keeps your old file as `config.yaml.before-update` ([What --update replaces](#what---update-replaces-and-what-it-never-does)).
- Numbers must be above zero unless the comment says otherwise. Durations are written `30s`, `10m`, `6h`; days in hours (`720h` is 30 days).
- `config.yaml` in `/etc/claw` stays Claw's own: the kernel's configuration (models, budget, supervisor, chat) is there, never in a module's file.

The agent can read these files but never change them: they are root's.

### Kernel settings

```sh
sudoedit /etc/claw/kernel/config.yaml
```

The kernel's own limits that are not in `config.yaml` have a file of their own, `/etc/claw/kernel/config.yaml`, in the same form as a module's: how a task runs and ends (`tasks`), when a chat's summary is rewritten (`chats`), and how much of each description a catalog shows (`catalog`). Every key is in the shipped file with its default and a comment on what it does; [reference.md: Kernel settings](reference.md#kernel-settings) lists them.

It behaves as a module's file does: a change applies from the next use, with no restart; a key left out, or a deleted file, means the default; a file with an unknown key or a bad value is not used, the last good settings stay, and `claw doctor` reports `FAIL  /etc/claw/kernel/config.yaml is not used, …: line <n>: …` until you fix it; `bootstrap --update` removes the keys the new version no longer has. Every number must be above zero. The agent can read it, never change it.

### The shipped jobs

```sh
sudoedit /etc/claw/jobs/daily-digest.yaml
```

The jobs Claw ships (the evening digest and the cleanup) are ordinary job files that bootstrap installs into `/etc/claw/jobs`, from the repository's `etc/jobs`. That is the one place they live: to move the digest to 21:30, change its `schedule` there; to change what it reports, its `prompt`. The scheduler reads the folder every half minute, so no restart and no new binary. To switch one off, ask in chat ("switch off retention"), which keeps the switch in the module's own folder and can be undone; or on the host, empty it (`sudo truncate -s 0 /etc/claw/jobs/retention.yaml`), which wins over chat. Deleting it is not enough, since bootstrap puts a missing one back. The agent cannot change them. `/etc/claw/jobs/config.yaml` is the jobs module's settings, not a job.

## Files and folders

| Path | Owner, mode | Written by | Safe to delete? | Back up? |
|---|---|---|---|---|
| `/etc/claw/config.yaml`, `rules.yaml`, `litellm.yaml` | root, 644 | bootstrap once, then you | no: bootstrap puts back the shipped one, losing your edits | yes |
| `/etc/claw/offline.nft` | root, 644 | bootstrap | yes: bootstrap puts it back | no |
| `/etc/claw/prompts/` | root, 755 | bootstrap; `--update` replaces. A module's own are in a folder of its name (`prompts/memory/`, `prompts/jobs/`) | a file: bootstrap puts it back | if you edited one |
| `/etc/claw/abilities/` | root, 755 | `abilities add … --protected`, blocks | a manifest: that ability is gone | yes |
| `/etc/claw/skills/` | root, 755 | bootstrap (shipped skills), blocks, you | a skill: it is gone | yes |
| `/etc/claw/skills/claw-guide/` | root | bootstrap: `SKILL.md`, `README.md` and `docs/*.md`, the documents the agent reads | yes: bootstrap puts it back | no |
| `/etc/claw/boxes/` | root, 755 | bootstrap (`default`, `home`, `protected`), blocks (a box, or a step in `<box>/recipe.d/`: `<name>.sh` and its files in `<name>/`, and its part of the box in `<box>/box.d/<name>.yaml`) | a box: it is no longer built | yes |
| `/etc/claw/<module>/config.yaml`, `/etc/claw/kernel/config.yaml` | root, 644 | bootstrap once, then you | yes: bootstrap puts back the shipped one, and its defaults apply | if you edited one |
| `/etc/claw/jobs/` | root, 755 | bootstrap (the shipped jobs and `config.yaml`), blocks, you | a job: it no longer runs (a shipped one comes back with the next bootstrap; empty it to switch it off) | yes |
| `/var/lib/claw/` | claw, 700 | the kernel | no | yes |
| `/var/lib/claw/db/core.db`, `audit.db` | claw | the kernel: tasks, messages, spend, abilities; the audit log | **no** | yes |
| `/var/lib/claw/db/catalog.db` | claw | the kernel: the index of tools, resources and skills | yes, with Claw stopped: rebuilt at start | no |
| `/var/lib/claw/modules/issues/issues.db`, `reminders/reminders.db` | claw | the built-in modules | **no** | yes |
| `/var/lib/claw/modules/memory/index.db`, `library/library.db` | claw | the built-in modules: indexes over the workspace | yes, with Claw stopped: rebuilt at start | no |
| `/var/lib/claw/modules/jobs/` | claw | the jobs the agent made, their state and every job's runs, `.undo` | no | yes |
| `/var/lib/claw/boxes/`, `skills/` | claw, 700 | boxes and skills installed at runtime | yes: they are gone, as if never installed | yes |
| `/var/lib/claw/incus/` | claw, 700 | the Incus client's own settings | yes: made again | no |
| `/var/lib/claw/secret-requests/` | claw, 700; each request the account that filed it: root (a block's installer, you) or claw (Claw) | the secrets asked for, one file each, until `sudo claw secret setup` sets them | yes: what was asked for is not asked any more | no |
| `/var/lib/claw/blocks/<block>.installed` | **root**, folder 700, files 600 | `blocks/install`: its receipt, what it placed for the block; read by `blocks/uninstall` and `claw doctor` | yes: `sudo claw uninstall` then refuses until `sudo claw install <block>` writes it again | yes |
| `/var/lib/claw/bootstrap/installed` | **root**, folder 700, file 600 | `claw bootstrap`: its receipt of Claw's own files in `/etc/claw`; read by `bootstrap --update` and `bootstrap --remove` | yes: the next bootstrap writes it again, and until then nothing is removed | yes |
| `/home/claw/` | claw, 755 | the claw user's home: it holds the workspace and nothing else | no | yes |
| `/home/claw/.claw/` | claw, 755, default ACL `user:claw:rwX` | the workspace; every instance reads it | no | yes |
| `.claw/tasks/<id>/in`, `out` | claw | what you sent, and the results | `in`, `out`: no. Anything else in a finished task: yes | yes |
| `.claw/inbox/` | claw | files received in chat | older than a week: yes | no |
| `.claw/modules/memory/` | claw | memory, one document per topic, and in `archive/` what the tidy archived | no | yes |
| `.claw/modules/library/` | claw | reference documents | no | yes |
| `.claw/modules/<name>/` | claw | the other built-in modules' folders | no | yes |
| `.claw/archive/` | claw | old task folders, moved by the retention job | yes, if you do not need old results | yes |
| `.claw/share/<box>/` | claw | files a box handed on; the retention job deletes those older than 30 days | yes | optional |
| `.claw/state/<box>/` | claw | each box's whole work folder: settings, logins, browser profile, caches, downloads, exports, and each task's work folder `tasks/<id>` (removed after two weeks untouched, `tasks.work_folder_days` in the [kernel settings](#kernel-settings)). In `protected`, the home of the protected abilities' servers: their own settings, such as the mail account file, and what they save. What a recipe protects is locked inside the instance; on the host it looks as before | yes: logins and settings are lost (`abilities rebuild --reset-state` does this) | yes, encrypted |
| `.claw/.outbox`, `.plugins` | claw | long messages turned into files; the files of installed plugins | `.outbox`: yes. `.plugins`: no, while the plugin is installed | no |
| `/usr/local/bin/claw` | root, 755 | bootstrap | no | no: built from the repository |
| `/usr/local/lib/claw/litellm/run` | root, 755 | bootstrap | no | no |
| `/usr/local/lib/claw/litellm/venv` | root | bootstrap: a link to `venv-<hash>`, the pinned gateway | no | no |
| `/usr/local/lib/claw/litellm/venv-<hash>` | root | bootstrap; one per pin, old ones removed after the switch | not the one `venv` points to | no |
| `/run/claw/control.sock` | claw, 660 | the kernel at start | it is made again at start | no |
| `/etc/systemd/system/claw.service`, `claw-litellm.service`, `claw-offline-net.service` | root, 644 | bootstrap, **overwritten** when they differ | no | no |
| `/etc/systemd/system/claw-litellm.service.d/credentials.conf` | root, 644 | bootstrap and `claw secret …`: the secrets the gateway gets | yes: bootstrap writes it again | no |
| `/etc/apparmor.d/claw`, `claw-litellm` | root, 644 | bootstrap once, then you | no | yes, once you switched them to enforce |
| `/var/cache/claw-litellm` | the gateway's own user | the gateway (`CacheDirectory=`; with `DynamicUser=` it is a link into `/var/cache/private/`) | yes, with the gateway stopped | no |
| `/etc/credstore.encrypted/claw.<name>` | root, folder 700 | `claw secret …`, bootstrap (`litellm_key`) | no | only for this machine: useless on another |

The agent can change none of `/etc/claw` and cannot see `/var/lib/claw`, except the two skill folders every instance reads. Which folders the agent and the instances see: [security.md: Instances](security.md#instances).

## Bootstrap

```sh
sudo claw bootstrap
```

From a checkout: `make build && sudo bin/claw bootstrap` ([development.md: The developer route](development.md#the-developer-route-from-a-checkout)).

First it checks the system: an Arch-based one or Debian 13 and later (from `/etc/os-release`, its `ID`, then `ID_LIKE`), with systemd 254 or later. On any other it stops before changing anything, with `FAIL     system: <why>`.

Each step prints `ok`, `changed`, `warn     <step>: <what>` (works, but not as intended) or `FAIL     <step>: <reason>`. It keeps going after a failed step, so one run shows everything. It ends with a doctor report and the next steps. A second run changes nothing.

### What each step does

| Step | What it does |
|---|---|
| `packages` | From a checkout: installs what is missing, with the family's package manager. Arch: `incus apparmor acl nftables nodejs npm python ca-certificates tpm2-tss qemu-base edk2-ovmf virtiofsd dnsmasq` with `pacman --sync --needed --noconfirm`. Debian: `incus apparmor apparmor-utils acl nftables nodejs npm python3 python3-venv ca-certificates libtss2-esys-3.0.2-0t64 libtss2-rc0t64 qemu-system-x86 ovmf virtiofsd dnsmasq-base` with `apt-get install --yes`. With the package: nothing, its dependencies are installed |
| `AppArmor is active` | Checks `/sys/kernel/security/lsm`. Changes nothing: the bootloader is yours ([host-prep.sh](#toolsdeployhost-prepsh)). Off, it is a `warn`, not a failure: Claw runs without its profiles |
| `user claw` | Creates `claw` (home `/home/claw`, without the skeleton files, shell `/usr/bin/nologin`), adds it to `incus`. Fails if it is in `incus-admin` |
| `id mappings` | Adds `root:1000000:1000000000` and `root:<claw's uid>:1` to `/etc/subuid`, and the same with its gid to `/etc/subgid` |
| `folders` | Creates `/etc/claw` and its `abilities`, `skills`, `boxes`, `prompts` (root, 755); `/var/lib/claw` and its `db`, `modules`, `boxes`, `skills`, `incus`, `secret-requests` (claw, 700); `/home/claw`, the workspace `/home/claw/.claw` and its `tasks`, `archive`, `inbox`, `share`, `state`, `modules` (claw, 755); sets a default ACL `user:claw:rwX` on the workspace. Puts back wrong owners and modes. Moves a module's folder an older version kept in `/home/claw/<module>` (such as `memory`) to `.claw/modules/<module>`, unless that is there already |
| `secret requests` | Changes nothing: tries, in `/var/lib/claw/secret-requests`, a rename that refuses to replace a file (`RENAME_NOREPLACE`), which Claw's requests need so that it can add one but never replace one. FAIL on a filesystem that cannot do it (ext4, btrfs and xfs can), with what to do |
| `configuration in /etc/claw` | Copies the shipped files into `/etc/claw` and `/etc/claw/boxes`, and the documents into `/etc/claw/skills/claw-guide/`. A file already there is kept |
| `binary` | From a checkout: copies the running binary to `/usr/local/bin/claw`; a running kernel keeps the old one until it restarts. With the package (`/usr/bin/claw` exists): the binary is the package manager's, and a `/usr/local/bin/claw` a checkout's bootstrap left is removed, with a line that says so ([From a checkout to the package](#from-a-checkout-to-the-package)) |
| `model gateway (pinned)` | Writes `/usr/local/lib/claw/litellm/run`. If the pin changed, builds a new `venv-<hash>` from binary wheels with every hash checked, switches `venv` to it in one step, restarts a running gateway, and removes the old one. A failed build leaves the running gateway as it was |
| `model gateway key` | Makes `litellm_key` (target `gateway`) and seals it, once |
| `AppArmor profiles` | Installs `claw` and `claw-litellm` in complain mode and loads them. A profile already in place is **kept**, and loaded if it is not. Where AppArmor is off, they are put in place and not loaded |
| `Incus` | Enables and starts `incus.socket` and `incus-user.socket`, each that is not, waits for Incus, runs `incus admin init --minimal` and waits again if there is no storage pool (Incus was never initialised; one that was is left as it is), creates the claw user's project `user-<uid>`, and sets `restricted.devices.disk=allow`, `restricted.devices.disk.paths=/home/claw,/etc/claw/skills,/var/lib/claw/skills`, `restricted.idmap.uid`, `restricted.idmap.gid`, `restricted.networks.access=incusbr-<uid>,claw-offline` and `restricted.devices.proxy=allow` (for the ports a box in `/etc/claw/boxes` exposes on `127.0.0.1`) |
| `offline network` | When the distribution's AppArmor profile for dnsmasq is there (`/etc/apparmor.d/usr.sbin.dnsmasq`), adds what is missing of the rules that let it read Incus's network files to `/etc/apparmor.d/local/usr.sbin.dnsmasq` (your own lines there stay) and reloads the profile. Then creates the bridge `claw-offline` (`ipv4.nat=false`, `ipv6.address=none`, `raw.dnsmasq=no-resolv`) |
| `firewall` | When ufw is active: lets `incusbr-<uid>` in and routed both ways, and DHCP only from `claw-offline`. Doctor reports it when it is wrong |
| `service units` | From a checkout: writes the three units to `/etc/systemd/system`, **overwriting** ones that differ. With the package they are in `/usr/lib/systemd/system`, the package manager's, and none is written; a unit in `/etc/systemd/system` that a checkout's bootstrap wrote (its first line is `# /etc/systemd/system/<name>`) is disabled and removed, since it would hide the package's, and one of yours of the same name is kept and named. Then enables them and starts `claw-offline-net`. It does not start `claw` or `claw-litellm` |
| `model gateway secrets` | Writes `claw-litellm.service.d/credentials.conf`: one `LoadCredentialEncrypted=` line for each secret `litellm.yaml` names whose targets include `gateway` and that is switched on; restarts a running gateway if it changed |

Bootstrap installs Claw and nothing else. Blocks install with `sudo claw install <name>` (from a checkout: `sudo bin/claw install <name>` in the repository); `sudo claw install` alone lists them ([abilities.md: The blocks that ship](abilities.md#the-blocks-that-ship)).

### What --update replaces, and what it never does

```sh
sudo claw bootstrap --update
```

| | Plain bootstrap | `--update` |
|---|---|---|
| prompts, shipped skills, Claw's boxes (`boxes/default`, `home`, `protected`; a block's step in `recipe.d/` and its drop-in in `box.d/` stay), `offline.nft` | added when missing | **replaced** when they differ |
| the guide's documents | added when missing | **replaced** when they differ |
| `config.yaml`, `rules.yaml`, `litellm.yaml`, the kernel's `kernel/config.yaml`, each module's `<module>/config.yaml`, the shipped jobs in `jobs/` | added when missing | **never replaced**; `--update` names each one that differs (`kept /etc/claw/…: yours differs from the shipped one`) |
| keys in the kernel's and the modules' settings that the new version no longer has | kept | **removed**, the rest of the file as it is; yours is kept as `config.yaml.before-update`. A module whose shipped file has no settings left (`system`) has every key removed, and its file is written back as `{}` |
| a file or folder Claw shipped before and this version no longer does | kept, still listed in the receipt | **removed** while it is what bootstrap installed; one you changed is **kept** and named (`kept /etc/claw/…: this version no longer ships it, but yours differs …`) |
| AppArmor profiles already in place | kept | **kept** |
| service units | **replaced** when they differ | **replaced** when they differ |
| the binary, the gateway's start script and its pin | replaced when they differ | replaced when they differ |

A file you deleted comes back on the next run.

Bootstrap knows what is Claw's by its receipt ([reference.md: Receipts](reference.md#receipts)), `/var/lib/claw/bootstrap/installed` (root's, folder 700, file 600): each file it installed into `/etc/claw` with its checksum, and each folder it made there. Only what the receipt lists is ever removed, and only while it is unchanged. It never lists your `config.yaml`, `rules.yaml`, `litellm.yaml`, the settings files or the jobs, nor a file it found different and left alone, so none of those is removed; nor is anything you added (your own skills, a file in one of Claw's folders), a block's files, which have their own receipts, or a `.before-*` copy. A host bootstrapped before the receipt existed gets one at its next bootstrap; what an older version left there before that is not in it, and stays until you delete it. A new version may bring new keys or rules in the shipped `config.yaml`, `rules.yaml` or `litellm.yaml`, a new setting in a module's file, or a better prompt in a shipped job. Compare yours with the repository's after an update:

```sh
diff /etc/claw/config.yaml etc/config.yaml
diff /etc/claw/rules.yaml etc/rules.yaml
diff /etc/claw/litellm.yaml etc/litellm.yaml
diff /etc/claw/kernel/config.yaml etc/kernel/config.yaml
diff -r /etc/claw/memory etc/memory        # and each module that --update said it kept
diff /etc/claw/jobs/daily-digest.yaml etc/jobs/daily-digest.yaml
```

A setting missing from your module's or the kernel's file keeps its default, so an older file goes on working. A key the new version dropped would make the whole file unused, so `--update` takes it out of the kernel's and each module's settings file. It removes only those keys; your other values and comments stay. It keeps your old file beside it as `config.yaml.before-update` and prints a line for each file it changed:

```
         removed from /etc/claw/memory/config.yaml the keys this version no longer knows: organise.waiting; yours is /etc/claw/memory/config.yaml.before-update
```

A file with no such key is not touched; one that does not parse is left as it is, and `claw doctor` says what is wrong. `--force` does not do this: it replaces the file.

A kept AppArmor profile may differ from the one the new version ships:

```sh
diff /etc/apparmor.d/claw tools/deploy/apparmor/claw
diff /etc/apparmor.d/claw-litellm tools/deploy/apparmor/claw-litellm
```

To take the new one: delete yours, run bootstrap, and switch it to enforce again ([AppArmor](#apparmor-from-complain-to-enforce)).

```sh
sudo rm /etc/apparmor.d/claw
sudo claw bootstrap
sudo systemctl restart claw
```

When a release adds a rule to `etc/rules.yaml`, your `rules.yaml` does not get it. `claw doctor` warns, naming the rules that ship but are missing from yours (rules match by `name`). Copy the rules you want with `sudoedit /etc/claw/rules.yaml`, or take the shipped file whole with `--force`.

### --force: start again from the shipped files

```sh
sudo claw bootstrap --force
```

Replaces every shipped file that differs from the binary's, yours included: `config.yaml`, `rules.yaml`, `litellm.yaml`, the kernel's and the modules' settings, the shipped jobs (one you switched off is switched on again) and the AppArmor profiles (a replaced profile is loaded at once, in complain mode again). Each file it replaces is kept beside it as `<name>.before-force`, and a line names it. It never touches data, secrets, or files that do not ship with Claw (a block's jobs, your own prompts). Copy what you want back from the `.before-force` files, then restart Claw.

### Changing a service unit

Bootstrap overwrites the units. Put your changes in a drop-in, which it never touches:

```sh
sudo systemctl edit claw          # writes /etc/systemd/system/claw.service.d/override.conf
sudo systemctl restart claw
```

Do not name it `credentials.conf` in `claw-litellm.service.d`: that one is Claw's.

## Doctor

```sh
sudo claw doctor
```

It changes nothing. It prints the problems first (`Problems:`, every `warn` and `FAIL` line), then the host checks, then `The running kernel:` and what the kernel reports, and ends with a count of every check, such as `38 OK · 2 warnings · 1 FAIL`. Each line is a status, a name, and after a colon what is wrong and what to do: `see: <command>` for where to look, `run: <command>` for the fix. `sudo claw doctor --deep` prints the same report with more lines of the same form ([Verifying a host](#verifying-a-host)).

| Status | Means |
|---|---|
| `ok` | as it should be |
| `warn` | works, but not as intended |
| `FAIL` | broken; the exit code is 1 |
| `skip` | could not be checked from here; the line says why, usually `run: sudo claw doctor`. Without root, the secrets' sealing, the services and Incus are always `skip`: Claw's own health check (`system.health`, which the agent runs) runs inside the service, where they cannot be seen, so a `skip` there is not a problem |
| `info` | for your information (a box being built) |

### Host checks

| Line | FAIL or warn means | Fix |
|---|---|---|
| `config.yaml` | the file has a mistake; the line is named | fix that line; restart Claw |
| `rules.yaml` | FAIL: the file does not parse. warn: `lacks rules this Claw ships: …` | FAIL: fix it; the guard picks it up within 2 seconds. Missing rules: copy them from `etc/rules.yaml`, or `sudo claw bootstrap --force` ([What --update replaces](#what---update-replaces-and-what-it-never-does)) |
| `prompts/<name>.md: missing or empty`, `prompts/<module>/<name>.md: missing or empty` | a prompt is gone or empty | delete an empty one, then `sudo claw bootstrap` |
| `installed file: …` | a manifest, skill or box file is invalid; it is ignored | fix or remove the file it names |
| `installed` | always ok: how many abilities, skills and boxes | |
| `shell_box` | `config.yaml` names a box with no folder | fix `shell_box`, or add the box |
| `timezone` | always ok: the system's zone | [Shell box and time zone](#shell-box-and-time-zone) |
| `features` | `config.yaml` switches a feature that does not exist | use one of the names it lists |
| `provider <name>` | an unknown `kind` | `kind: anthropic` |
| `channel <name>` | Claw has no chat channel of that name | the channels it lists |
| `AppArmor` | warn: `not active, so Claw and its gateway run without their AppArmor profiles` | where the bootloader is yours: [host-prep.sh](#toolsdeployhost-prepsh), reboot. Otherwise nothing to do; the systemd sandbox still applies |
| `AppArmor profile <name>` | warn: `in complain mode`; FAIL: `not loaded` | warn: [switch to enforce](#apparmor-from-complain-to-enforce) when ready. FAIL: `sudo claw bootstrap` |
| `user claw` | missing, not in `incus`, or in `incus-admin` | `sudo claw bootstrap`; for `incus-admin`: `sudo gpasswd --delete claw incus-admin` |
| `/etc/claw`, `…/config.yaml`, `…/rules.yaml`, `/usr/local/bin/claw` | not root's, or writable by others | `sudo claw bootstrap`, or `sudo chown root: <path>; sudo chmod go-w <path>` |
| `/var/lib/claw` | not claw's, or open to others | `sudo claw bootstrap` |
| `/home/claw` | not claw's | `sudo claw bootstrap` |
| `block <name>` | warn: `missing what blocks/install placed: …`; a file its receipt lists is gone | `sudo claw install <name>` |
| `service unit` | not installed, uses `EnvironmentFile=`, not run as claw, or does not start the binary (with the package: a checkout's `/etc/systemd/system/claw.service` hides the package's) | `sudo claw bootstrap` (`--update` after installing the package), which removes a checkout's unit; remove any drop-in that sets these |
| `environment files` | a `*.env` or `.env*` in `/etc/claw` | move each value into `claw secret set`, delete the file |
| `secrets` | ok: `sealed to the TPM`. warn: `sealed with the host key: root on this machine (and a VPS provider) could decrypt them`, where systemd can use no TPM; `A TPM is there but systemd cannot use it` when the chip is there ([security.md: Where secrets are sealed](security.md#where-secrets-are-sealed)) | where the machine has a TPM: enable it in the firmware setup; `systemd-creds has-tpm2` says what is missing. Then set the secrets again to seal them to it |
| `secret <name>` | FAIL `not set; run: sudo claw secret set <name> --target …`; FAIL `cannot be unsealed on this machine`; warn `switched off` | run the command it gives; for one that cannot be unsealed (another machine, a cleared TPM, or sealed as a bare value), set it again; `sudo claw secret enable <name>` |
| `Incus` | its sockets are not active | `sudo claw bootstrap` |
| `boxes` | ok: `virtual machines`. warn: `containers (no KVM): a kernel exploit inside a box could reach the host`; FAIL: Incus does not say | [Boxes without KVM](#boxes-without-kvm) |
| `Incus project user-<uid>` | a restriction is not as it should be | `sudo claw bootstrap` |
| `Incus network <name>` | `incusbr-<uid>` or `claw-offline` is missing | `sudo claw bootstrap` |
| `dnsmasq profile` | the distribution's dnsmasq profile lacks the rules for Incus's network files | `sudo claw bootstrap` |
| `offline network` | upstream DNS on, the firewall table not loaded, or an older table | `sudo claw bootstrap`; `sudo systemctl restart claw-offline-net` |
| `database <name>` | an integrity check failed | [A database is reported corrupt](#a-database-is-reported-corrupt) |
| `service` | FAIL: `<unit> is enabled but not running`; warn: not enabled | `journalctl -u <unit>`, then `sudo systemctl restart <unit>`; warn: `sudo claw bootstrap` |
| `model gateway secrets` | `credentials.conf` is missing or no longer matches `litellm.yaml` | `sudo claw bootstrap` |

### Checks of the running kernel

| Line | Means | Fix |
|---|---|---|
| `skip  the claw service is not running …` | Claw is stopped and not enabled | `sudo systemctl start claw` |
| `FAIL  the kernel does not answer: …` | Claw is enabled but does not answer, or you ran without `sudo` | run with `sudo`; else `journalctl -u claw` |
| `info  the <c> box is being built` / `is not built yet` | first start, a rebuild, or a new block | wait; `sudo claw status` |
| `FAIL  <c> is degraded since <time>: <error>` | its checks keep failing | nothing at first: it keeps retrying. Then `sudo claw abilities rebuild <c>` |
| `FAIL  the <c> box could not be built (it is retried): <error>` | its recipe failed | read the error; it is retried by itself. A network error clears when the network is back |
| `ok/FAIL  shared folder in <c>` | a file written inside the instance does not belong to `claw` on the host | `sudo claw bootstrap` (id mappings, project), then `sudo claw abilities rebuild <c>` |
| `FAIL  secrets not loaded: <names>` | secrets `config.yaml` names did not reach the kernel | `sudo claw secret set <name> --target …`, which restarts it |
| `FAIL  chat channel <name> could not be set up` | no token, or the channel refused to start | `journalctl -u claw -o cat \| grep "chat channel"` |
| `FAIL  chat channel <name>: stopped, failing <n> time(s) since …; restarting by itself` | the network is down, or the token was rejected | a token: `sudo claw secret set telegram_bot_token`. Otherwise it recovers by itself |
| `FAIL  /etc/claw/<module>/config.yaml is not used, the last good settings stay in force until it is fixed: line <n>: …` | a module's settings file, or the kernel's (`kernel/config.yaml`), has an unknown key or a bad value | fix the line it names; it is read again on its next use ([Module settings](#module-settings), [Kernel settings](#kernel-settings)) |
| `ok    jobs: <n> scheduled` / `FAIL  job file <problem>` | a job file cannot be read, so it never runs | fix or remove the file it names |
| `warn  job <name> names the role "<role>", which config.yaml does not have (…); it runs on <another role>` | the job runs on the jobs' settings' `role` (`fast`) instead, or on the default role when that one is missing too | add the role to `roles:`, or change the job's `role` |
| `warn  the jobs' settings name the role "<role>", which config.yaml does not have (…)` | a job naming no role runs on the default role | add the role to `roles:`, or change `role` in `/etc/claw/jobs/config.yaml` |

## Secrets

How targets and filling in work, and why: [security.md: Secrets](security.md#secrets). Never paste a secret into chat, a file or a shell command line.

### Set a secret

```sh
sudo claw secret set <name> --target <target> [--target <target>]... [--about "<one line>"]
```

It asks for the value without showing it, seals it to this machine in `/etc/credstore.encrypted/claw.<name>` (to its TPM and host key, or with the host key alone where systemd can use no TPM; it says which: [security.md: Where secrets are sealed](security.md#where-secrets-are-sealed)), brings the gateway's `credentials.conf` in line with `litellm.yaml`, and restarts `claw` and `claw-litellm` if they run. A name is lower-case letters, digits and underscores, starting with a letter.

| Target | Where it may be filled in |
|---|---|
| `gateway` | a key `litellm.yaml` names, and Claw's own model connection (`litellm_key`) |
| `channel:<name>` | a chat channel's token, such as `channel:telegram` |
| `start:<ability>` | a protected ability's start: the environment or headers its manifest names |
| `owner` | a message to you, such as a link you open |
| `tool:<ability.tool>` | a tool call's arguments; a pattern such as `tool:notes.*` works |
| `'tool:<ability.tool> at:<place>'` | the same, only while the tool acts at that place, in your words (usually a domain). The classifier judges it; Claw never matches it ([security.md: Where a tool acts](security.md#where-a-tool-acts)) |

Setting a secret again changes its value and keeps its targets, its line and whether it is switched off, unless you give new ones. Setting one that is asked for ([below](#requests-set-what-is-asked-for)) removes its request.

From a script, pipe it in rather than typing it, from a password manager, never from an `echo` in your shell history:

```sh
pass show provider/key | sudo claw secret set anthropic_api_key --target gateway
```

Without a TPM it seals with the host key and says so: `Sealed <name> with this machine's host key (no TPM systemd can use: root here could decrypt it)`.

### Set a login

```sh
sudo claw secret set login_<place> --login --target '<target>' [--about "<one line>"]
```

It asks for the user name, then the password. Piped in: two lines. The agent writes `${secret:login_<place>.user}` and `${secret:login_<place>.password}`. Which target a block's tool needs is in that block's guide skill.

### Requests: set what is asked for

```sh
sudo claw secret setup
```

A block's installer and Claw ask for a secret the same way: they file a request, which names the secret, its target and what it is for, never a value. `sudo claw install <block>` files one for each secret in the block's `secrets.yaml` that is not set yet; Claw files one when a task needs a secret it does not have (`system.request_secret`), and tells you in chat.

`setup` goes through them one by one, each shown the same way: who asked (`the mail block`, `root`, or `Claw`, from the account that filed it, never from what the request says), the secret's name, the target exactly as written, and what it is for. You type the value without it being shown; for a login, the user name first (Enter keeps the one offered). Typing it is your yes: it is sealed with the request's targets, as `claw secret set` seals, its description becomes its line, and the request is removed. Press Enter on an empty value to skip one: it stays for the next `setup`. Nothing of a value is printed. When it sealed anything, Claw and the gateway are restarted; reply to Claw's message and the task carries on.

To file one yourself:

```sh
sudo claw secret request <name> --target <target>... [--about "<one line>"] [--login [--user <name>]]
```

A request for a secret that is set already changes nothing, and says so. The requests are files in `/var/lib/claw/secret-requests/`, one per secret ([reference.md: Secret requests](reference.md#secret-requests)).

### Change, switch off, remove, list

```sh
sudo claw secret target <name> <target>...    # replaces the targets; the value stays
sudo claw secret disable <name>              # sealed, filled in nowhere
sudo claw secret enable <name>
sudo claw secret remove <name>
sudo claw secret list                        # ends with a count, such as 3 secrets · 1 switched off
claw secret help
```

Each one that changes a secret decrypts it as root, changes it, seals it again, then syncs the gateway's secrets and restarts Claw and the gateway. `list` prints one line each, such as `anthropic_api_key (secret): gateway`, with ` [switched off]` at the end when it is.

### Rotate the provider key

Make the new key at the provider, then:

```sh
sudo claw secret set anthropic_api_key        # keeps the target gateway
```

Claw and the gateway restart onto it. Revoke the old key at the provider once a task works.

### Rotate the gateway key

`litellm_key` is made by bootstrap. To make a new one:

```sh
sudo claw secret remove litellm_key
sudo claw bootstrap
sudo systemctl restart claw-litellm claw
```

Bootstrap makes a key only when none is sealed. The last line restarts both onto the new one.

## Models and the gateway

Claw speaks the Anthropic Messages format to one gateway: LiteLLM, the service `claw-litellm`, on `127.0.0.1:4000`, under its own AppArmor profile and a user that exists only while it runs. It holds the provider keys; Claw holds only `litellm_key`. Its configuration is `/etc/claw/litellm.yaml`, which bootstrap never overwrites.

In `litellm.yaml` a key is written `os.environ/NAME`: the gateway gets the secret `name` (lower case), and only if its targets include `gateway` and it is switched on. A secret that is not set is reported in its log: `the secret for NAME is not set, or not handed to the gateway: sudo claw secret set name --target gateway`.

### Add a model or a provider

An example: a model `extra-model` from a provider whose key you seal as `extra_api_key`.

1. Add it to `litellm.yaml`. The `model:` value is written as LiteLLM's provider documentation says for that provider.
   ```sh
   sudoedit /etc/claw/litellm.yaml
   ```
   ```yaml
   model_list:
     # …the entries already there…
     - model_name: extra-model
       litellm_params:
         model: <provider>/<model id>
         api_key: os.environ/EXTRA_API_KEY
   ```
2. Seal its key. This also hands it to the gateway and restarts it:
   ```sh
   sudo claw secret set extra_api_key --target gateway
   ```
3. Name it in a role, and give it a price and its sizes, in `config.yaml`:
   ```sh
   sudoedit /etc/claw/config.yaml
   ```
   ```yaml
   roles:
     smart: [litellm/claude-opus-5-5, litellm/extra-model]   # a fallback after the first
   prices:
     litellm/extra-model: {input: 3, output: 15, cache_read: 0.30}
   models:
     litellm/extra-model: {context: 200000, output: 64000}   # from the provider's documentation
   context:
     recent_turns_tokens: 68000   # so a task's turns and one more piece fit this model's room
   ```
   Add the price under the `prices` your file already has, and the sizes under its `models`: neither has a default, so every model a role names needs its line in both. Only the roles you write change; the others keep their defaults.

   A model with a smaller context also bounds how far a task's turns may grow. `context.recent_turns_tokens` plus `limits.input_tokens` must fit the room of every role's models: each one's `context` less the answer it is asked for (its `output`, or `limits.output_tokens` when that is less). Here that is 200000 less 32000, so 168000, and with the input guard of 100000 the turns may reach at most 68000. Otherwise `claw doctor` refuses the file and Claw does not start.
4. Check and restart:
   ```sh
   sudo claw doctor
   sudo systemctl restart claw
   ```

A model that is not Anthropic's gets Claw's requests through LiteLLM's translation. Prompt caching and `effort` may not carry over. This has not been verified here.

A change to `litellm.yaml` that names no new secret needs only `sudo systemctl restart claw-litellm`.

### Change which model a role uses

```sh
sudoedit /etc/claw/config.yaml       # roles, and a price for any new model
sudo claw doctor
sudo systemctl restart claw
```

Every model in a role must be a `model_name` in `litellm.yaml` (written `litellm/<model_name>`) and have a price. `fast` is also the classifier's role unless `assist.role` says otherwise.

### Move the LiteLLM pin

The gateway is pinned, with every dependency and its hash, in `tools/deploy/litellm/requirements.txt`. Today: 1.106.2. Releases 1.82.7, 1.82.8 and 1.107.0 were compromised. Before moving it, read the project's security advisories. Then, in the repository, as the file's header says:

```sh
cd tools/deploy/litellm
echo 'litellm[proxy]==<version>' > requirements.in
pip-compile --generate-hashes --allow-unsafe --strip-extras --no-header -o requirements.txt requirements.in
cd ../../..
make build
sudo bin/claw bootstrap
```

Use the host's Python version. The lock is built into the binary, so plain bootstrap sees the new pin: it builds the new gateway beside the running one, switches, restarts it, and removes the old one. A failed build leaves the running one. Keep the original header comment in `requirements.txt`.

## Updating

### Update Claw

Download the new release's package and check it ([install.md, step 1](install.md#1-download-and-check-the-package)). Read its release notes first: a version may need a key in `config.yaml` that it cannot start without, which `--update` never writes there for you, since the file is yours. Add it before installing; otherwise Claw stops at its start, and `sudo claw doctor` names what is missing. (The version that brought `models:` needs one line there for every model a role names: [Models](#models-providers-roles-effort-prices-sizes).) Then install it over the old one:

```sh
sudo apt install ./blockclaw_<version>-1_amd64.deb          # Debian
sudo pacman -U blockclaw-<version>-1-x86_64.pkg.tar.zst      # Arch
```

When bootstrap has set the host up, the package's own script then:

1. stops `claw`, if it runs, so it never reads files of the newer version while they are replaced;
2. runs `claw bootstrap --update` ([What --update replaces](#what---update-replaces-and-what-it-never-does)): the shipped prompts, skills and recipes that changed, and a new gateway when its pin moved. Your `config.yaml`, `rules.yaml`, `litellm.yaml`, the kernel's and the modules' settings and jobs stay; from the settings it removes only the keys the new version no longer has, keeping your old file as `config.yaml.before-update`. When it reports a `FAIL`, the package is installed all the same and the last line says to fix it and run `sudo claw bootstrap --update`;
3. restarts `claw-offline-net` and `claw-litellm` if they run, and starts `claw` again if it ran. Unfinished tasks resume.

The units and the binary come with the package. An AppArmor profile you changed (to enforce) is kept: `apt` asks whether to keep yours, `pacman` writes the new one beside it as `<name>.pacnew`.

Then:

- install again each block you have, so it gets the new version's files: `sudo claw install <name>`. What is yours stays, as on the first install;
- compare your `config.yaml`, `rules.yaml` and `litellm.yaml`, and each settings file or shipped job bootstrap said it `kept`, with the new shipped ones in `/usr/share/blockclaw/etc` ([What --update replaces](#what---update-replaces-and-what-it-never-does));
- `sudo claw doctor`, and for the full check `sudo claw doctor --deep` ([Verifying a host](#verifying-a-host)).

### Update from a checkout

On a host installed from the repository ([development.md: The developer route](development.md#the-developer-route-from-a-checkout)):

```sh
git pull
sudo tools/deploy/host-update.sh
```

Run it with `sudo` from your own account, not from a root shell. It:

1. Builds `bin/claw` as you (`make build`), so the Go cache stays yours. Then stops `claw` while its files are replaced; it is started again however the script ends.
2. Runs `bin/claw bootstrap --update` ([What --update replaces](#what---update-replaces-and-what-it-never-does)). It stops there when bootstrap reports a `FAIL`: fix that and run it again.
3. Restarts `claw-offline-net`, which loads the offline firewall table again.
4. Runs `blocks/install <name>` again for each block that has a receipt in `/var/lib/claw/blocks`. A block installed before receipts existed is found once by what it put on the host (its box, its step in one of Claw's boxes, or its protected ability as the block ships it) and installed once, which writes its receipt: `-- <name>: no receipt yet: installed once to write one`. From then on receipts alone decide. A receipt of a block whose folder is no longer in `blocks/` is reported, not installed: remove that block with `sudo claw uninstall <name>`. A reinstall keeps what is yours: a job you edited or switched off, a protected ability's manifest that differs, and every box's state and share folders, which `blocks/install` never touches.
5. Restarts `claw-litellm` and `claw`, and waits up to a minute for Claw to answer. Unfinished tasks resume.
6. Runs `claw doctor`. Its `FAIL` lines say what is left to do; the script does not stop on them. Its last lines remind you to compare your settings with the shipped ones, and of the full check: `sudo claw doctor --deep` ([Verifying a host](#verifying-a-host)).

What it prints, doctor's report included, is also kept in `logs/host-update-<date>-<time>.log` in the repository ([The host scripts' logs](#the-host-scripts-logs)).

Then compare your `config.yaml`, `rules.yaml` and `litellm.yaml`, and each settings file or shipped job bootstrap said it `kept`, with the new shipped ones ([What --update replaces](#what---update-replaces-and-what-it-never-does)). A block installer that says `kept … differs` has a newer job or manifest for you to look at.

While testing, to start again from the shipped files:

```sh
sudo tools/deploy/host-update.sh --force
```

The same, with `bootstrap --force` in place of `--update`: `config.yaml`, `rules.yaml`, `litellm.yaml`, the kernel's and the modules' settings, the shipped jobs and the AppArmor profiles are replaced too, each kept beside as `<name>.before-force` ([--force](#--force-start-again-from-the-shipped-files)). Your `owner_ids` are carried over into the new `config.yaml`, even when bootstrap fails, so Claw still hears you. They are read from `config.yaml`, or from `config.yaml.before-force` when `config.yaml` has only the shipped placeholder.

### From a checkout to the package

A host set up from a checkout has the binary in `/usr/local/bin/claw` and the units in `/etc/systemd/system`, written by bootstrap. Install the package over it, as for an update ([install.md, step 1](install.md#1-download-and-check-the-package) to check it first):

```sh
sudo pacman -U blockclaw-<version>-1-x86_64.pkg.tar.zst      # Arch
```

The package's script sees a host set up before (`/var/lib/claw` exists) and brings it up as for an update: it stops `claw`, runs `claw bootstrap --update`, restarts the gateway and starts `claw` again. Bootstrap, finding the package's `/usr/bin/claw`:

- removes `/usr/local/bin/claw`;
- disables and removes `claw.service`, `claw-litellm.service` and `claw-offline-net.service` in `/etc/systemd/system`, the copies a checkout's bootstrap wrote, which would hide the package's in `/usr/lib/systemd/system`, then enables the package's. A unit there that bootstrap did not write (its first line is not `# /etc/systemd/system/<name>`) is yours: it is kept, and named;
- says `removed <path>` for each.

Everything else stays as it was: `/etc/claw` and your edits, `/var/lib/claw`, `/home/claw`, the secrets, the gateway in `/usr/local/lib/claw`, its `credentials.conf` drop-in and the blocks' receipts. The AppArmor profiles are at the same path either way: yours stay, and `pacman` puts the package's beside them as `/etc/apparmor.d/claw.pacnew` and `claw-litellm.pacnew` where they differ (AppArmor does not load `.pacnew` files); compare and delete them.

**Check:**

```sh
systemctl show -p FragmentPath claw                           # /usr/lib/systemd/system/claw.service
sudo readlink /proc/$(systemctl show -p MainPID --value claw)/exe   # /usr/bin/claw
ls /usr/local/bin/claw /etc/systemd/system/claw*.service      # No such file
sudo claw doctor                                              # ok  service unit: runs /usr/bin/claw as claw
```

Then install each block again from the package's folder, `sudo claw install <name>`, so its receipt and files come from the same version. `tools/deploy/host-update.sh` is for checkouts: once the package is installed, update with the package ([Update Claw](#update-claw)).

### Roll back

Install the package of the version you had, downloaded and checked as in [install.md, step 1](install.md#1-download-and-check-the-package):

```sh
sudo apt install --allow-downgrades ./blockclaw_<older version>-1_amd64.deb
sudo pacman -U blockclaw-<older version>-1-x86_64.pkg.tar.zst
```

From a checkout, build the version you had and install it:

```sh
git log --oneline                     # find the commit you ran before
git checkout <commit>
make build
sudo bin/claw bootstrap --update
sudo systemctl restart claw
git checkout main                     # when you are done
```

If the newer version changed a database, the older binary refuses it: `database is at schema version <n>, newer than this binary's <m>`. Then restore the `/var/lib/claw` you backed up before the update ([Restore on the same machine](#restore-on-the-same-machine)), or go forward again.

### Update the host

```sh
sudo apt update && sudo apt upgrade   # Debian
sudo pacman -Syu                      # Arch
sudo reboot                           # when the kernel, systemd or Incus changed
```

After the reboot:

```sh
uname -r                              # ends in -lts, where you use the LTS kernel
cat /sys/kernel/security/lsm          # lists apparmor, where it is on
sudo claw doctor
```

The LTS kernel stays the default entry while `GRUB_TOP_LEVEL` in `/etc/default/grub` names it. Boxes that stop working after an Incus update are restarted and rebuilt by the supervisor by themselves.

## Verifying a host

```sh
sudo claw doctor --deep
```

The plain doctor looks at how things are set up. `--deep` also tries them: it prints the doctor's report, then more lines in the same form (`ok`, `warn`, `FAIL`, `skip`, each saying what to look at), then the kernel's health, then what only you can check in chat. It exits 1 when any line is `FAIL`. Run it after `sudo tools/deploy/host-update.sh`, after a reboot, and whenever something seems off.

It needs root and refuses without it. It changes nothing of Claw's: the one thing it writes is an empty file named `.doctor-<random>`, from inside an instance, which it removes at once; that is how it proves what an instance may write.

| Line | What it checks | When it is wrong |
|---|---|---|
| `service` | `claw` runs as `claw`, with no new privileges, under its AppArmor profile, with its credentials folder; the gateway under its profile; `claw-offline-net` is active | the line names the unit setting to look at, or `aa-status` |
| `watchdog`, `restarts` | the watchdog is set and did not fire in the last day; how often Claw restarted (warn above 3) | `journalctl -u claw \| grep -iE 'watchdog\|panic'` |
| `model gateway` | it answers on `127.0.0.1:4000` | `journalctl -u claw-litellm -n 50` |
| `TPM` | `systemd-creds` can use it | `systemd-creds has-tpm2` |
| `secrets in files` | no sealed secret's value lies in a file in `/etc/claw` or the modules' folders | delete the value from the file it names |
| `shipped files`, `guide` | the kernel's and every module's `config.yaml` and every shipped job are in `/etc/claw`; the guide's documents are this Claw's (warn) | `sudo claw bootstrap`; `--update` for the guide |
| the `.claw` and `/var/lib/claw` folders, `workspace ACL`, `module folders` | the workspace's folders are claw's, 755, with the default ACL; the kernel's are claw's, 700; no module folder is left in `/home/claw` | `sudo claw bootstrap` |
| `AppArmor profile <name>` | the complaints in the kernel log of the last week, for Claw, the gateway and dnsmasq (warn) | `journalctl -k --since -7d \| grep 'profile="<name>'`; [AppArmor](#apparmor-from-complain-to-enforce) |
| `box <name>`, for each box | its instance runs, of the right type, on the right network; an offline one cannot look a name up or reach the internet, an online one can look names up; as the agent's user it writes the workspace only when its `box.yaml` says `read-write`, never the modules' folders, always its own share folder, and sees only its own state; each protected path is a read-only mount; each exposed port answers on `127.0.0.1` | `sudo claw abilities rebuild <name>`; the line names the Incus command to look with |

At the end it lists what only you can check, by talking to Claw: an answer and its status, Undo, a plan you approve, a file sent without words, two messages in one chat, `/jobs run`, a named chat deleted and opened again, a protected setting changed through chat, a question to the guide, and AppArmor after a week.

## Backup and restore

### What to back up

| Precious: back it up | Rebuildable: skip it |
|---|---|
| `/etc/claw` (your configuration, jobs, protected abilities, the blocks' boxes and skills) | `/var/lib/claw/incus` |
| `/var/lib/claw` except `incus` (tasks, audit log, issues, reminders, the agent's jobs and installs) | `/var/lib/claw/db/catalog.db`, `/var/lib/claw/modules/*/index.db` |
| `/home/claw/.claw` (results, memory and library in `modules`, archive, shared files, each box's settings and logins in `state`) | the Incus instances: rebuilt from their recipes; `.claw/state/*/.cache` and `.claw/state/*/tmp` |
| `/etc/apparmor.d/claw*`, once you switched them to enforce | the package's files (`/usr/bin/claw`, `/usr/share/blockclaw`), `/usr/local/bin/claw`, `/usr/local/lib/claw`, `/var/cache/claw-litellm` |
| the output of `sudo claw secret list` | |

`/home/claw/.claw/state` holds logins, session cookies and the protected abilities' servers' settings. Keep the backup encrypted.

Secrets cannot be backed up for another machine: each is sealed to this machine, to its TPM chip and its host key `/var/lib/systemd/credential.secret`, or to the host key alone where there is no TPM ([security.md: Where secrets are sealed](security.md#where-secrets-are-sealed)). `/etc/credstore.encrypted` restores only onto this same machine with the same TPM and host key, and not even there once the TPM was reset (cleared in the firmware, or the board replaced) or the disk rebuilt. If the machine is damaged or replaced, its TPM reset or its host key lost, you set every secret again from the original values. Keep those somewhere safe of your own, such as a password manager, and keep the `secret list` output (names, targets, notes; no values) so you know what to set again.

### Take a backup

Stop Claw first, so the databases are consistent (they use a write-ahead log):

```sh
sudo claw secret list > secrets-list.txt
sudo systemctl stop claw
sudo tar --create --zstd --file claw-backup.tar.zst --exclude=var/lib/claw/incus \
    /etc/claw /var/lib/claw /home/claw /etc/apparmor.d/claw* /etc/credstore.encrypted
sudo systemctl start claw
```

Tasks that were running resume. Move the archive somewhere encrypted.

### Restore on the same machine

```sh
sudo systemctl stop claw
sudo tar --extract --zstd --file claw-backup.tar.zst --directory /
sudo claw bootstrap
sudo systemctl start claw
sudo claw doctor
```

Bootstrap puts back owners and modes of Claw's folders.

### Move to new hardware

1. On the old machine: `sudo claw secret list`, and [take a backup](#take-a-backup), leaving out `/etc/credstore.encrypted`: it is useless elsewhere.
2. On the new one, follow [install.md](install.md) through step 4, `sudo claw bootstrap`. Do not start Claw yet.
3. Restore your files:
   ```sh
   sudo tar --extract --zstd --file claw-backup.tar.zst --directory / \
       etc/claw var/lib/claw home/claw
   sudo chown -R claw:claw /var/lib/claw /home/claw
   sudo chown -R root:root /var/lib/claw/blocks    # the blocks' receipts stay root's; skip it if there is none
   sudo claw bootstrap
   ```
   The `claw` user may have another uid here. `chown` makes the files its own, except the blocks' receipts, which are root's; bootstrap sets the modes and Incus's id mapping for the new uid.
4. Set every secret again, from the values you kept, with the targets from your list: `sudo claw secret set <name> --target <target>…`. The old machine's sealed files cannot be opened here. Leave out `litellm_key`: bootstrap made a new one.
5. Install each block again: `sudo claw install <name>`.
6. Start and check:
   ```sh
   sudo systemctl start claw
   sudo claw doctor
   ```
   The boxes build by themselves; `sudo claw status` shows them.
7. AppArmor starts in complain mode on the new machine. Copy your enforce-mode profiles from the backup, or switch again ([AppArmor](#apparmor-from-complain-to-enforce)).

## Boxes without KVM

The boxes of `type: vm` (`protected`, and `web`) run as virtual machines where Incus can run them, and as hardened containers where it cannot ([security.md: Boxes without KVM](security.md#boxes-without-kvm)).

**How to check:**

```sh
sudo claw doctor | grep boxes:              # ok  boxes: virtual machines | warn  boxes: containers (no KVM): …
ls -l /dev/kvm                              # there where the machine has KVM
incus info | grep 'driver:'                 # lists qemu where Incus runs virtual machines
```

Without KVM on a VPS, ask the provider for nested virtualisation, or choose a plan or a dedicated server that has it.

**Moving to a host with KVM**, or giving this one KVM (turned on in the firmware, the `kvm_intel` or `kvm_amd` module loaded): restart Claw, then rebuild each box that is a container standing in:

```sh
sudo systemctl restart claw                 # Claw asks Incus again once restarted
sudo claw doctor | grep boxes:              # ok  boxes: virtual machines
sudo claw abilities rebuild protected       # and web, if you installed it
```

Until then the kernel reports `the protected instance no longer matches its box definition; recreate it with: claw abilities rebuild protected`. A rebuild keeps the box's state and share folders; its servers start again with their secrets. The same holds the other way, a box made as a virtual machine on a host that lost KVM. To move to new hardware with KVM, follow [Move to new hardware](#move-to-new-hardware): the boxes are built there as virtual machines from the start.

## Stopping and pausing

```sh
sudo systemctl stop claw           # stop now; tasks resume at the next start
sudo systemctl start claw
sudo systemctl disable claw        # do not start at boot
sudo systemctl enable --now claw
```

Nothing is lost. Each task resumes from its last completed step. Messages sent to a task are kept. A reminder that fell due meanwhile is sent late, marked late; a job neither repeats nor skips its run. Messages you send while it is stopped wait at Telegram, which holds a bot's updates for a limited time (24 hours).

Stopping takes up to 30 seconds while commands finish. `claw secret …` and `bootstrap` (for the gateway) restart services that run: run them when a restart does no harm.

To stop one task, not Claw: `/stop` in chat ([using.md](using.md)). To take one ability away without stopping anything: `sudo claw abilities disable <name>`.

Stopping `claw-litellm` alone makes every model call fail; tasks fail with a provider error.

## Uninstalling

### Remove a block

```sh
sudo claw uninstall <name> --dry-run    # what it would remove and keep
sudo claw uninstall <name>              # remove it
sudo claw uninstall <name> --purge      # also delete its box's state and share folders
```

From a checkout: `sudo bin/claw uninstall <name>` in the repository, with the same flags. Both run the script `uninstall` of the blocks of the build that runs them, and pass every argument to it unchanged.

It removes exactly what `blocks/install` placed, as the block's receipt in `/var/lib/claw/blocks/<name>.installed` lists it: its box, its step in one of Claw's boxes and that step's files, its part of that box, its skills, its jobs and its protected ability. It keeps, and says so:

- a job or a protected ability that is yours: one the installer kept because yours differed, or one you edited or switched off since;
- the block's data: its own box's `/home/claw/.claw/state/<name>` and `share/<name>`, unless you give `--purge`. A block that ran in one of Claw's boxes (such as `protected`) kept its server's files in that box's state, shared with the rest of it: its guide says which they are;
- its secrets, because one may serve something else too. It prints `sudo claw secret remove <secret>` for each.

Claw notices within seconds, as it notices an install: the ability and skills are gone from its tasks, the jobs no longer run, a box that had the block's step is rebuilt without it (its state kept), and the instance of a box whose folder is gone is deleted. The script waits for none of it.

A block installed before receipts existed has none, and the script refuses: run `sudo claw install <name>` once, which writes it, then uninstall. Only you can uninstall a block, on the host: no tool of Claw's reaches the script or the receipts ([writing-blocks.md: Uninstalling](writing-blocks.md#uninstalling)).

To stop a block without removing it, switch it off: `sudo claw abilities disable <name>` ([abilities.md](abilities.md#switching-an-ability-off-and-on)).

A job you delete from `/etc/claw/jobs` that has a built-in default of the same name brings the default back. To switch a job off instead, ask in chat, or leave an empty file of its name.

### Remove BlockClaw

Remove each block first (`sudo claw uninstall <name>`). Then Claw's own files in `/etc/claw`, and the package:

```sh
sudo systemctl stop claw
sudo claw bootstrap --remove --dry-run   # what it would remove and keep
sudo claw bootstrap --remove
```

`--remove` takes away what bootstrap's receipt lists: each prompt, skill, box and document Claw installed, while it is unchanged, and each folder it made, once empty. It keeps, and names, a file you changed. It never touches what the receipt does not list: your `config.yaml`, `rules.yaml`, `litellm.yaml`, settings files and jobs, your own skills, jobs and abilities, a block's files (it warns when a block is still installed), `/var/lib/claw`, `/home/claw` and the secrets. Without a receipt it refuses.

```sh
sudo apt remove blockclaw           # Debian; apt purge also deletes the AppArmor profiles
sudo pacman -R blockclaw            # Arch; a profile you changed is kept as <name>.pacsave
```

It stops and disables the services and removes the binary, the units and `/usr/share/blockclaw`. It deletes nothing of yours: what is left in `/etc/claw`, `/var/lib/claw`, `/home/claw`, the secrets in `/etc/credstore.encrypted`, the gateway in `/usr/local/lib/claw`, the logs in `/var/log/blockclaw`, the `claw` user and Claw's Incus instances stay, so installing the package again picks up where it left off. To delete them too, carry on with the steps below from `sudo incus list`, leaving out what the package removed.

From a checkout, or to delete everything:

```sh
sudo systemctl disable --now claw claw-litellm claw-offline-net
sudo rm -rf /etc/systemd/system/claw.service /etc/systemd/system/claw-litellm.service \
    /etc/systemd/system/claw-litellm.service.d /etc/systemd/system/claw-offline-net.service \
    /etc/systemd/system/claw.service.d
sudo systemctl daemon-reload
sudo incus list --project user-$(id -u claw)                       # then delete each instance:
sudo incus delete --force --project user-$(id -u claw) claw-<box>
sudo incus network delete claw-offline
sudo apparmor_parser --remove /etc/apparmor.d/claw
sudo apparmor_parser --remove /etc/apparmor.d/claw-litellm
sudo rm /etc/apparmor.d/claw /etc/apparmor.d/claw-litellm
sudo rm /etc/credstore.encrypted/claw.*
sudo rm /usr/local/bin/claw
sudo rm -r /usr/local/lib/claw /etc/claw /var/lib/claw
sudo rm -rf /var/cache/claw-litellm /var/cache/private/claw-litellm
sudo userdel --remove claw                                         # also deletes /home/claw
```

Take a backup first if you may want anything back. Left in place: the packages, Incus itself and its project `user-<uid>` (delete it with `sudo incus project delete user-<uid>` once it is empty), the lines in `/etc/subuid` and `/etc/subgid`, ufw rules, and what host-prep.sh changed in GRUB. These steps have not been rehearsed on a host.

## Logs

```sh
journalctl -u claw -f                                   # follow the kernel's log
journalctl -u claw -o cat --since "1 hour ago"          # without the systemd prefix
journalctl -u claw -p warning                           # warnings and errors only
journalctl -u claw -o cat | grep 'level=ERROR'
journalctl -u claw-litellm                              # the model gateway
journalctl -k | grep apparmor                              # what AppArmor logged
```

Each line is one record: `level=<LEVEL> msg="<what happened>" key=value …`. Under systemd the time is journald's own. Examples:

```
level=INFO msg="Claw is running" version=… timezone="CET (UTC+1)"
level=WARN msg="telegram: dropped an update that is not from the owner" kind=message sender_id=123456789 chat_id=-100…
level=WARN msg="installed file ignored" error="…"
level=ERROR msg="chat channel has no token" channel=telegram error="…"
```

Secret values are redacted before anything is logged.

For more detail, including what each protected ability's server writes to its error output (`msg="ability output" ability=<name> line="…"`):

```sh
sudo systemctl edit claw
```

```ini
[Service]
Environment=CLAW_DEBUG=1
```

```sh
sudo systemctl restart claw
```

Remove the lines and restart again when done.

AppArmor's lines name the profile and what it decided. In complain mode it logs `apparmor="ALLOWED"`; once enforcing, `apparmor="DENIED"`:

```sh
journalctl -k | grep 'apparmor="DENIED"'
journalctl -k | grep apparmor | grep 'profile="claw'
```

### The host scripts' logs

`tools/deploy/host-update.sh`, `blocks/install`, `blocks/uninstall` and `make debug` print to the screen as before, and keep the same text in `logs/` at the root of the repository, one file per run, named after the script and the local time. With the package, `claw install` and `claw uninstall` (the scripts in `/usr/share/blockclaw/blocks`) keep them in `/var/log/blockclaw` (`/usr/share/blockclaw/logs` is a link to it):

```
logs/host-update-2026-12-02-1530.log
logs/install-<block>-2026-12-02-1531.log
logs/uninstall-<block>-2026-12-02-1540.log
logs/debug-report-2026-12-02-1610.log
logs/test-model-2026-12-02-1700.log           # make test-model (docs/development.md)
```

The folder and the files are yours (the account that ran `sudo`), mode 700 and 600: they hold task texts. A second run in the same minute adds to the same file. Nothing deletes them: remove what you no longer need. Git ignores the folder.

### What Claw did: make debug

```sh
make debug               # the last 3 hours
make debug HOURS=8       # the last 8
```

It asks for `sudo` and runs `tools/debug/debug-report.sh`, which only reads: `claw status`; the tasks created in those hours, what you wrote to them and the messages waiting for one; the model calls by task and purpose, and each call of the most expensive task; every tool call with its check, from the audit log; the jobs: each run's result and chat, when each last ran, when what its check read last changed (at its last run: that run saw a change, judged by a watch call or a task; earlier: nothing changed since), whether its check is broken, and each job's notebook; and Claw's log. The databases are opened read-only. Arguments in the audit log are redacted by Claw already. The report lands in `logs/debug-report-<date>-<time>.log`, to read or to show.

## AppArmor: from complain to enforce

The profiles ship in complain mode: they log what they would deny, and deny nothing. After a week of normal use, read the log, then switch each profile.

```sh
journalctl -k | grep apparmor | grep 'profile="claw'     # what would have been denied
sudoedit /etc/apparmor.d/claw          # in flags=(...), remove "complain"; keep attach_disconnected
sudo apparmor_parser --replace /etc/apparmor.d/claw
sudo systemctl restart claw
```

Do the same for `/etc/apparmor.d/claw-litellm` (restart `claw-litellm`). One at a time, using Claw after each. Blocks bring no profile: nothing of theirs runs on the host.

Keep `attach_disconnected` in every profile's flags. Without it the service fails at start, in either mode.

**Check:**

```sh
sudo aa-status | grep claw          # each in "enforce mode"
sudo claw doctor                    # ok    AppArmor profile claw: enforcing
```

**Roll back** one that breaks something: put `complain` back into its flags, `sudo apparmor_parser --replace <file>`, restart its service. Then read the `DENIED` lines, add what was missing, and try again.

`aa-logprof` can suggest lines from the log. It reads a log file (`/var/log/syslog`, or auditd's `/var/log/audit/audit.log`); on a system that keeps only the journal, such as CachyOS, give it one:

```sh
LC_ALL=C journalctl -k -g 'apparmor="(ALLOWED|DENIED)"' -o short --no-pager > ~/apparmor.log
sudo aa-logprof -f ~/apparmor.log
```

Review each line it suggests, and only for Claw's profiles: those named `incus-…` are the Incus instances', which Incus writes itself. No line about `claw` or `claw-litellm` in the journal means the profile already allows what Claw does. Never let it narrow or rewrite the block for the workspace and the temporary folders: every Claw profile carries the same block, so a file one program made is never out of reach of another ([security.md: AppArmor](security.md#apparmor)).

Bootstrap keeps a profile already in place. A newer shipped profile reaches you only when you delete yours ([What --update replaces](#what---update-replaces-and-what-it-never-does)).

## Troubleshooting

Start with `sudo claw doctor`: every failing line says what to do ([Doctor](#doctor)). Then the log ([Logs](#logs)).

| What you see | Check | Fix |
|---|---|---|
| No answer in chat | `systemctl status claw`; `journalctl -u claw -o cat \| grep "dropped an update"` | Not running: see the next rows. `dropped an update that is not from the owner … sender_id=<id>`: put that id in `channels.telegram.owner_ids`, restart |
| Claw restarts every 2 seconds | `journalctl -u claw -o cat -n 20` | The line `claw: …` says why: a `config.yaml` line, an unknown feature, a module that could not open |
| `chat channel has no token` in the log | `sudo claw secret list` | `sudo claw secret set telegram_bot_token --target channel:telegram`, or `sudo claw secret target telegram_bot_token channel:telegram` |
| doctor: `chat channel telegram: stopped, failing … restarting by itself` | the error after the colon | A rejected token: set it again. A network error: it recovers by itself |
| `the model provider gets no key` in the log | `sudo claw secret list` | `litellm_key` is missing: `sudo claw bootstrap`, then restart Claw |
| Tasks fail with a provider error | `journalctl -u claw-litellm`; `sudo claw doctor` | The gateway is down, a key is missing or wrong, or the provider is down. Set the key again ([Rotate the provider key](#rotate-the-provider-key)) |
| The gateway log: `the secret for NAME is not set, or not handed to the gateway` | `sudo claw secret list` | `sudo claw secret set name --target gateway` |
| `**<name>** has been failing for over …` in chat | `sudo claw doctor`; `sudo claw status` | Nothing at first: Claw keeps retrying and tells you when it works. A box: `sudo claw abilities rebuild <name>`. A protected ability: its secrets (doctor) and `journalctl -u claw -o cat \| grep <name>` |
| `installed file ignored` in the log, or doctor `installed file: …` | the path in the error | Fix or remove the file. It is picked up within 3 seconds |
| `job file ignored` in the log, or doctor `FAIL  job file …` | the path in the error | Fix or remove the job file |
| `the <c> instance no longer matches its box definition` | `sudo claw doctor \| grep boxes:` | The instance was changed outside Claw (its type or network differs from `box.yaml`), or the host gained or lost KVM since it was made ([Boxes without KVM](#boxes-without-kvm)); an edit of `box.yaml` itself is rebuilt by itself: `sudo claw abilities rebuild <c>` |
| `the <c> box is still being built` | `sudo claw status` | Wait. A first build can take several minutes |
| A task says a secret was not used: `… with the secret <name>: <reason>` | the reason says which, where, why | A target, a missing or switched-off secret: run the command the reason gives (`sudo claw secret target`, `set`, `enable`). The classifier's no: Claw asked you in the chat; reply yes, or ask again in words that cover the use |
| `Claw's plan: …`, `Claw wants to change the plan you answered about: …` or `Claw wants to: …` in a chat | | Claw asks about the agent's plan, or an action, its check blocked. Reply yes (or react 👍) to approve it, or answer in your own words ([using.md: A blocked action](using.md#a-blocked-action)) |
| `You sent <file>. What should I do with it?` | | You sent files without words. Say what to do with them; the task goes on with the files ([using.md: Sending files](using.md#sending-files-to-claw)) |
| `database is at schema version <n>, newer than this binary's <m>` | `claw version` | You run an older binary on newer data: update, or restore the backup from before ([Roll back](#roll-back)) |
| Instances on `claw-offline` get no address; `journalctl -k \| grep apparmor` shows `DENIED profile="dnsmasq" name="/var/lib/incus/networks/claw-offline/dnsmasq.raw"` (or `.../dnsmasq.hosts/`) | doctor's `dnsmasq profile` line | `sudo claw bootstrap`: it adds the rules for Incus's files to `/etc/apparmor.d/local/usr.sbin.dnsmasq` and reloads the profile |
| A service fails with an AppArmor error | `journalctl -k \| grep apparmor`; doctor's `AppArmor profile` lines | `sudo claw bootstrap` loads a profile that is not loaded. Check `attach_disconnected` is still in its flags |
| `permission denied on the control socket; run this command with sudo` | | Run it with `sudo` |
| `the claw service is not running` | | `sudo systemctl start claw` |

### A database is reported corrupt

doctor says `FAIL  database <name>: …`. The files:

| Database | File | What to do |
|---|---|---|
| `catalog` | `/var/lib/claw/db/catalog.db` | An index. Stop Claw, delete it (and `-wal`, `-shm`), start: it is rebuilt |
| `memory/index` | `/var/lib/claw/modules/memory/index.db` | The same: rebuilt from `/home/claw/.claw/modules/memory` |
| `library/library` | `/var/lib/claw/modules/library/library.db` | The same: rebuilt from `/home/claw/.claw/modules/library`. Removed documents still waiting for Undo can no longer be put back |
| `core` | `/var/lib/claw/db/core.db` | Tasks, messages, spend. Restore it from a backup |
| `audit` | `/var/lib/claw/db/audit.db` | The audit log. Restore it from a backup |
| `issues/issues` | `/var/lib/claw/modules/issues/issues.db` | The issue log. Restore it from a backup |
| `reminders/reminders` | `/var/lib/claw/modules/reminders/reminders.db` | Your reminders. Restore it from a backup |

```sh
sudo systemctl stop claw
sudo rm /var/lib/claw/db/catalog.db /var/lib/claw/db/catalog.db-wal /var/lib/claw/db/catalog.db-shm
sudo systemctl start claw
```

An index that cannot even be opened is deleted and rebuilt at start by itself (`an index could not be opened and is rebuilt`). Never delete one of the others: there is no source to rebuild it from.

### The disk is full

```sh
df -h / /home /var
sudo du -sh /home/claw/.claw/* /home/claw/.claw/state/* /var/lib/claw/* 2>/dev/null | sort -h
```

Safe to delete, roughly from first to last:

| What | How |
|---|---|
| The journal | `sudo journalctl --vacuum-size=500M` |
| The package cache | `sudo paccache -r` (in `pacman-contrib`) |
| The gateway's cache | `sudo systemctl stop claw-litellm; sudo rm -rf /var/cache/private/claw-litellm/*; sudo systemctl start claw-litellm` |
| Kernel leftovers | `/home/claw/.claw/.outbox` |
| Old received files | `/home/claw/.claw/inbox/*` older than a week |
| Scratch in finished tasks | anything in `/home/claw/.claw/tasks/<id>/` except `in` and `out`. The retention job does this every day when idle |
| Old shared files | `/home/claw/.claw/share/<box>/*`; the retention job deletes those older than 30 days. Keep the `<box>` folders themselves |
| Old task folders | `/home/claw/.claw/archive/*`, if you no longer need their results |
| A box's caches and downloads | `/home/claw/.claw/state/<box>/.cache`, `tmp`, and what its guide names (the browser's `downloads`); work folders `state/<box>/tasks/<id>` of finished tasks |

Never delete `/var/lib/claw/db/core.db`, `audit.db`, the modules' `issues.db` and `reminders.db`, `.claw/modules/memory`, `.claw/modules/library`, or a box's `state` unless you mean to lose its logins.
