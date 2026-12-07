# Where things go

What kind of thing goes where: in the repository, on the host, and what an update replaces or keeps. Read this before adding a file, a text or a setting. How the parts work together is [architecture.md](architecture.md); the package by package view is [architecture.md: Packages](architecture.md#packages).

## In this page

- [The folders](#the-folders)
- [Each kind of thing](#each-kind-of-thing)
- [Who installs what](#who-installs-what)
- [What Claw keeps while it runs](#what-claw-keeps-while-it-runs)

## The folders

```
cmd/claw/        the command line: run, bootstrap, doctor, status, abilities, secret, and the modules' commands
internal/        the kernel and its packages (architecture.md: Packages)
etc/             installs to /etc/claw: config, rules, prompts, the core skills, shipped jobs, settings
boxes/           Claw's own boxes: default (the shell), home, protected
blocks/          one folder per block, and their installer; not part of the binary
tools/deploy/    systemd units, AppArmor profiles, host preparation and update, the pinned model gateway
tools/debug/     make debug: a read-only report of what Claw did
tools/test/      the test runner that logs (go-test.sh) and the virtual-machine tests
docs/            this documentation, which also ships as the claw-guide skill
logs/            what the host scripts and test runs printed, one file per run; git-ignored
```

## Each kind of thing

| Kind of thing | In the repository | On the host | `bootstrap --update` |
|---|---|---|---|
| How Claw behaves in general | `etc/prompts/system.md` | `/etc/claw/prompts/system.md` | replaces it |
| A separate question to a model (the classifier, the quick pass, compaction…) | `etc/prompts/<name>.md` | `/etc/claw/prompts/` | replaces it |
| A module's own questions to a model | `internal/base/<module>/prompts/` | `/etc/claw/prompts/<module>/` | replaces them |
| A module's rules | its skill, `etc/skills/using-<module>/` (and others it names) | `/etc/claw/skills/` | replaces them |
| A tool's description | where the tool is implemented: a module's Go code next to the action, an ability's server, a program's `--help` ([development.md: Writing for the model and the owner](development.md#writing-for-the-model-and-the-owner)) | in the binary, or in the box | with the code |
| Claw's configuration and policy | `etc/config.yaml`, `etc/rules.yaml`, `etc/litellm.yaml` | `/etc/claw/` | keeps yours |
| The kernel's settings | `etc/kernel/config.yaml` | `/etc/claw/kernel/config.yaml` | keeps yours |
| A module's settings | `etc/<module>/config.yaml` | `/etc/claw/<module>/config.yaml` | keeps yours |
| Claw's shipped jobs | `etc/jobs/*.yaml` | `/etc/claw/jobs/` | keeps yours |
| Claw's boxes | `boxes/<name>/` | `/etc/claw/boxes/<name>/` | replaces them |
| A block, all its parts | `blocks/<name>/` | placed by its installer (below) | never: run its installer again |
| The documentation | `docs/` | `/etc/claw/skills/claw-guide/` | replaces it |
| systemd units | `tools/deploy/*.service` | `/etc/systemd/system/` from a checkout; a package's in `/usr/lib/systemd/system/` | rewrites a checkout's when they differ; a package updates its own |
| AppArmor profiles | `tools/deploy/apparmor/` | `/etc/apparmor.d/` | keeps one in place (`--force` replaces it) |
| Tests | beside the code they test; a block's in `blocks/blocks_test.go`; tests against the real model in `internal/evals` | none | none |

"Keeps yours": the file you edit stays as it is on an update; one missing is installed; `bootstrap --force` replaces it and keeps yours beside it as `<name>.before-force`. From the kernel's and a module's settings, an update removes the keys the new version no longer knows, keeping the old file as `<name>.before-update`.

## Who installs what

Each installs its own, never the other's ([AGENTS.md](../AGENTS.md), rule 3).

- **`claw bootstrap`** installs what Claw ships: `etc/`, `boxes/`, the modules' prompts, the documentation, the units and profiles. A receipt of what it put in `/etc/claw`, `/var/lib/claw/bootstrap/installed`, lets `--update` remove what a version no longer ships and `--remove` remove Claw's own files, never yours.
- **A block's installer** (`sudo claw install <name>`, `blocks/install`) places only the block's parts:
  - its box into `/etc/claw/boxes/<name>/`, or its step in one of Claw's boxes into `/etc/claw/boxes/<box>/recipe.d/<name>.sh` and `box.d/<name>.yaml`;
  - its abilities as protected abilities, `/etc/claw/abilities/<name>.yaml`;
  - its skills into `/etc/claw/skills/<skill>/`, its docs into its guide skill;
  - its jobs into `/etc/claw/jobs/`;
  - requests for the secrets in its `secrets.yaml`;
  - a receipt of all of it, `/var/lib/claw/blocks/<name>.installed`, which `blocks/uninstall` reads to remove exactly that.

Both receipts are kept the same way, by one package, `internal/receipt`: root's alone, each entry checked against where its installer writes before anything is removed, and a file removed only while it is what was installed.

## What Claw keeps while it runs

Nothing here is in the repository.

| What | Where |
|---|---|
| The kernel's databases | `/var/lib/claw/db/` |
| Each module's own folder | `/var/lib/claw/modules/<module>/` |
| Secret requests waiting for you | `/var/lib/claw/secret-requests/` |
| Block receipts | `/var/lib/claw/blocks/` |
| Bootstrap's receipt of Claw's own files | `/var/lib/claw/bootstrap/` |
| The workspace: tasks, shared files, each box's state | `/home/claw/.claw/` |
| Sealed secrets | `/etc/credstore.encrypted/` |
