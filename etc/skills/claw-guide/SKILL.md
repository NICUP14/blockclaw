---
name: claw-guide
description: Questions about Claw itself - how it works, what a blocked action, a limit or a refusal means, how the owner sets up or changes something - and building something new for Claw (an ability, a skill, a job), answered from Claw's own documentation
---

# Claw's guide

Use this when the owner asks about Claw itself, or when you meet a blocked action, a limit or a refusal you do not understand. The answer is in Claw's documentation, the same documents the owner reads. Answer from them, not from memory.

## How to answer

1. Pick the document, and the section in it, from the map below. Most questions need one section.
2. Read only that part with `files` (action `read`): give `offset` and `limit`, about 80 lines at a time. Each document starts with its sections, under `## In this page`; read that first, then move on until you reach the section. Never read a whole document at once.
3. Answer the owner briefly, in their language. When something must be done on the host, give the exact command from the document, in order, and say what each line does.
4. Never run a host command yourself: the host is the owner's.
5. Never ask the owner to paste a password, key or token into chat. A secret is set only with the command the documents give (`sudo claw secret setup` for the ones asked for, or `sudo claw secret set <name> --target <target>`; the target can be left out only for a secret that is already set).
6. If the documents do not answer the question, or say something that is not so, tell the owner plainly and file it with `issues.report_issue` (kind `skill-gap`), so the documentation can be fixed.

## Blocks have their own guides

A block (a folder the owner installed with `sudo claw install <name>`) brings its own help, the same way for every block:

- `/opt/claw/skills/owner/<name>-guide/SKILL.md`, its guide skill: what it is, setting it up, when it fails, updating, removing. Load it with `load_skill` (`<name>-guide`).
- `/opt/claw/skills/owner/<name>-guide/docs/`, the block's longer documents (setup, troubleshooting), the same files the owner reads in the repository under `blocks/<name>/docs/`. The guide names each one and what it answers.

For a question about a block, or an error from one of its tools, load its guide first; this guide does not describe blocks. The skills in no box are listed at the end of your instructions; a box's own skills are in its catalog.

## The owner's settings

`files` reads these as the owner's, read-only. They hold no secret.

- `/etc/claw/config.yaml`: Claw's own settings (models and roles, budget, limits, chat, features). What each key means: operations.md, Configuration.
- `/etc/claw/rules.yaml`: the guard's rules and redaction. What they mean: security.md, Rules.
- `/etc/claw/litellm.yaml`: the model gateway's models and providers. operations.md, Models and the gateway.

## Building something new

When the owner asks you to give Claw something new, pick the smallest thing that does it, in this order:

1. **A skill**, when the tools exist and only the steps are missing. Write it and install it with `abilities.install` (`kind: skill`, `name`, `content`, and `box` when it is about one box's tools). Template: `templates/SKILL.md`. The `skill-writing` skill says how.
2. **A job**, for work on a schedule or a watch: `jobs.save`. Template: `templates/job.yaml`.
3. **An ability in a box**, for a program or a server that needs no secret: draft its manifest with `shell` in a box's state, then `abilities.install` (`kind: mcp`, `source`, `box`, `steps`; a new box needs `box_description`, and `internet` only if its tools need the network). Templates: `templates/cli-manifest.yaml` (programs without a server), `templates/box-manifest.yaml` (an MCP server). Declare each tool's effect honestly.

Only the owner can do the rest. Tell them how, with the exact commands from the documents, and do not try another route:

- **a protected ability**: a server that needs a password, a token or an API key at its start. It is root's, and comes as a block that asks for its secret in its `secrets.yaml`; the owner sets it with `sudo claw secret setup`. Templates: `templates/ability.yaml`, `templates/block/`;
- **a block**, to install or to write: `sudo claw install <name>`. Template: `templates/block/`;
- **a box with a machine of its own**: a VM, exposed ports, more memory, a writable workspace. Templates: `templates/box.yaml`, `templates/recipe.sh`;
- **a module**: new behaviour inside the kernel (hearing when a task ends, a background thread, a new chat command). It is Go, compiled into `claw`, and reviewed with the kernel.

Which one fits, and why: `/opt/claw/skills/owner/claw-guide/docs/building.md`, section `What to build: a decision guide`. How each mechanism works: the same document, `How the mechanisms work`.

## The map

The documents are in this skill's folder, read-only. Under each, its main sections: `## heading` → the question it answers.

### `/opt/claw/skills/owner/claw-guide/README.md`

What Claw is, in one page, and which document covers what.

- `## Why people keep it running` → the claims in short, each with how it works and scenarios: it grows safely, needs no babysitting, keeps the owner in control with Undo, resists phishing (the checked quote, the tests), is honest about its work, keeps the bill low, keeps the setup the owner's
- `## An operating system for agents` → the parts (kernel, modules, boxes, abilities, blocks, adapters) in plain words, and who can add to each
- `## A principled architecture` → the problems agent systems commonly face, and the principle that answers each
- `## See it work` → a few more short examples
- `## What you need` → the machine, chip and accounts Claw needs
- `## Get started` → the install steps in short; the blocks that ship
- `## Documentation` → which document to read for what you want to do

### `/opt/claw/skills/owner/claw-guide/docs/glossary.md`

What a word means, grouped by subject.

- `## Work: tasks, runs and workers` → task, run, worker, lead, role
- `## Chats` → chat, home chat, named chat
- `## Permission` → the owner's words, check, effect class, protected
- `## The parts of Claw` → module, ability, block, box, instance
- `## Skills, jobs and watches` → skill, job, watch
- `## Secrets` → secret, target
- `## Files and folders` → workspace, owner folder

### `/opt/claw/skills/owner/claw-guide/docs/ideas.md`

The ideas behind BlockClaw: safe, clean extensibility, supported by autonomy, safety and reliability, for a curious non-expert. The README's claims as full walk-throughs (claim, how it works, scenarios); the other ideas with an everyday picture, how it works, an example and its trade-off.

- `## Words you will meet` → model, kernel, box, recipe, ability, block, skill, TPM, classifier, in plain terms
- `## 1. Safe, clean extensibility` → the principled architecture (problems and principles); kernel, modules, boxes, abilities, blocks, drivers; the trust tiers (who adds what, how contained, how removed); it grows safely (why growth cannot weaken the safety model); removable without a trace, a core that names nothing; boxes as the isolation; open standards and a swappable provider
- `## 2. Autonomy` → keeping the bill low: the check before the AI, the quick pass, roles, the prompt cache, budget; chats of its own, replying to continue; learning the owner's preferences
- `## 3. Safety` → secrets with targets, phishing resistance (the owner's words, the checked quote, one retry, Approvals, the model tests), provenance, trust by where a file lives, protected settings, the pinned supply chain, failing closed, control without micromanaging (replies, one question with a plan, Undo), honesty (the result check, planted changes flagged, the fast-model rule)
- `## 4. Reliability` → no babysitting (rebuilds, the supervisor, the watchdog, resuming tasks, one retry before asking), `doctor --deep`, the audit log and `make debug`
- `## Where BlockClaw fits` → what it is a good fit for, what it needs, what it is not trying to be, related work
- `## What it does not protect against` → the limits in plain words

### `/opt/claw/skills/owner/claw-guide/docs/building.md`

Where to start when building anything: the four things that can be built, how they work, which one fits.

- `## The four things you can build` → module, ability, box and block, and how they fit
- `## Module or ability` → the two places Claw's tools come from, and why the difference matters
- `## How the mechanisms work` → how a box is built, how an ability starts and its tools reach Claw, how the guard judges a call, how a module hooks into the kernel
- `## What to build: a decision guide` → "I want Claw to …": which thing to build, and who may build it
- `## Build an ability` → a worked example: a program as a tool, installed by the owner or by Claw
- `## Build a box` → when a box of its own is worth it; its `box.yaml` and recipe
- `## Build a block` → the same parts as an installable block
- `## Build a module` → in short, with a pointer to the walk-through
- `## Skills and jobs on their own` → a skill or a job without any code
- `## The rules that decide` → the rules behind every choice
- `## Checklists` → the standard for each thing built

### `/opt/claw/skills/owner/claw-guide/docs/install.md`

The install route from a bare machine, step by step, with a check after each.

- `## Before you start` → what the machine needs: the systems it runs on; the TPM and KVM, recommended, and what each fallback means
- `## On a VPS` → no KVM, no TPM, no bootloader access, sizing; the cloud-init file that installs on the first boot
- `## 1. Download and check the package` → the release's package, its checksum and its build attestation
- `## 2. Install the package` → `apt` or `pacman`; what the package holds
- `## 3. Turn AppArmor and the TPM on` → AppArmor at boot on Arch (`host-prep.sh`), the TPM in the firmware; both optional
- `## 4. Bootstrap` → `sudo claw bootstrap`, which also sets Incus up
- `## 5. Create the Telegram bot` → the chat bot
- `## 6. Give Claw its secrets` → the provider key and the bot token; secrets live on this machine only
- `## 7. Start, and tell Claw who you are` → starting it; the owner's chat id
- `## 8. Add blocks` → `sudo claw install` to list the blocks, `sudo claw install <name>` to install one
- `## After a week: AppArmor from complain to enforce` → tightening AppArmor
- `## When a step fails` → where to look when a step fails
- `## Where next` → what to read after installing

### `/opt/claw/skills/owner/claw-guide/docs/using.md`

Day-to-day use from chat.

- `## Messages and tasks` → what happens to a message; status messages, results, Undo
- `## Replying and follow-ups` → replying to a result, follow-up messages
- `## Questions Claw asks you` → questions with defaults and deadlines; a blocked action Claw asks about, and replying yes
- `## Limits` → a task's token, step and time limits; what happens at a limit
- `## Which model runs` → roles and models for a task
- `## Chats` → chats, named chats, the home chat
- `## Chat commands` → `/status`, `/stop`, `/budget` and the others
- `## Memory` → what Claw remembers, topics, the "The owner" section, how Claw learns the owner, forgetting
- `## Reminders` → setting and changing reminders
- `## Jobs and watches` → scheduled jobs and watches: writing, changing, switching off
- `## Teaching Claw something new` → asking Claw to write a skill, set up a job or install a tool; what only the owner can add
- `## The library` → the owner's reference documents
- `## Issues` → the issue log, `/issue`
- `## Files` → sending and receiving files
- `## Budget` → spend and warnings

### `/opt/claw/skills/owner/claw-guide/docs/operations.md`

The host: every command, setting and file, and what to do when something is wrong.

- `## Commands` → every `claw` command, its exit codes; `tools/deploy/host-prep.sh`
- `## Configuration` → every key of `config.yaml`, the kernel's and the modules' settings files, and when a change takes effect
- `## Files and folders` → what lives where on the host, whose it is
- `## Bootstrap` → what bootstrap, `--update` and `--force` do, and never do; a rules.yaml that lacks shipped rules or has old keys
- `## Doctor` → each doctor check and what to do about it
- `## Secrets` → setting, changing, rotating and removing secrets and logins
- `## Models and the gateway` → adding a model or provider, changing a role's model, the gateway's pin
- `## Updating` → updating Claw through the package manager, or from a checkout, and the host; moving from a checkout to the package; rolling back
- `## Verifying a host` → `sudo claw doctor --deep`: the active checks of the host and every box, and what only the owner can check in chat
- `## Backup and restore` → what to back up, restoring, moving to new hardware (secrets are set again there)
- `## Boxes without KVM` → whether the boxes are virtual machines or containers here; moving to a host with KVM
- `## Stopping and pausing` → stopping Claw for a while
- `## Uninstalling` → removing a block (`sudo claw uninstall`, `--dry-run`, `--purge`, what it keeps), or the package and Claw
- `## Logs` → reading the logs; the host scripts' logs in the repository's `logs/`; `make debug`, a report of what Claw did
- `## AppArmor: from complain to enforce` → switching profiles to enforce
- `## Troubleshooting` → a corrupt database, a full disk

### `/opt/claw/skills/owner/claw-guide/docs/security.md`

What Claw may do on its own, and why something was blocked.

- `## What is protected from what` → the threats and what stops each
- `## The layers` → the safety layers in order
- `## Zones` → protected and box: where things run; the boxes that allow secrets
- `## The one rule` → what is checked against the owner's words, what goes unchecked, what counts as the owner's words
- `## Why was this blocked?` → Claw asking the owner about a blocked action; a block message, its reason, what to do next
- `## Rules` → `rules.yaml`: what each rule does, how to change one
- `## The classifier` → the model that judges each checked action, and what it sees
- `## Secrets` → secrets, logins, targets, placeholders, redaction; where they are sealed (the TPM, or the host key)
- `## The fast model's helpers` → what the helpers around tasks may do
- `## Memory keeps its sources` → why a remembered fact is not the owner's words; what Claw learns about the owner, from what, and why it is never a permission
- `## Instances` → what an instance can see and reach; protected configuration: settings only the owner changes, with a yes in chat; boxes without KVM
- `## The service sandbox` → Claw's own systemd sandbox
- `## AppArmor` → the profiles, complain and enforce; a host without AppArmor
- `## The model gateway` → the gateway, its key, its pin
- `## The audit log` → what is recorded, reading it
- `## Known limits` → what the safety design does not cover

### `/opt/claw/skills/owner/claw-guide/docs/abilities.md`

What the agent can use beyond its core tools, and how the owner adds, updates, removes and watches over it.

- `## The words` → ability, block, box, module, skill, plugin
- `## Zones: where an ability runs` → protected or box
- `## What the agent sees: boxes and modules` → one tool per box and per module, the skills in every task
- `## A box's catalog` → `catalog`, running a tool, mistakes, changes while a task runs
- `## Manifests` → a manifest's fields, transports, effects, secrets in a protected ability
- `## Configuration` → where an ability's own settings live
- `## Modules` → the modules; switching one off
- `## Boxes` → what a box is; building, rebuilding, resizing one
- `## Building a box` → the ways a box comes to be, its files (`box.yaml`, `recipe.sh`, `recipe.d`, `box.d`), a new box or a step in one, testing it
- `## Building an ability` → choosing a transport, writing the manifest, secrets and protected abilities, an ability Claw installs itself, testing it
- `## Installing` → `abilities add`: every kind of source, its flags; what the agent may install
- `## What every install holds to` → why an install was refused
- `## What an MCP install does` → the steps of an install, its smoke test
- `## Seeing what is installed` → `abilities list`, `abilities info`
- `## Updating an ability` → `abilities update`, pinning; why an update was refused
- `## Removing an ability` → `abilities remove`, and what cannot be removed that way
- `## Switching an ability off and on` → `abilities disable`, `abilities enable`
- `## Skills` → skills: where they live, how one is written and installed
- `## Plugins` → plugins
- `## Supervision` → health checks, degraded abilities, recovery
- `## What instances see` → the workspace and mounts in an instance; the state and share folders
- `## The blocks that ship` → the blocks that ship, and how they install

### `/opt/claw/skills/owner/claw-guide/docs/writing-blocks.md`

How a block is built: for whoever writes one.

- `## The blocks that ship` → the shipped blocks and what each shows
- `## The standard` → the rules every block follows: names, where it keeps things, its `config.yaml`, manifest, tools, recipe, jobs, README and guide sections
- `## Its own box, or protected` → where a block's server should run
- `## The folder` → what a block's folder holds
- `## Choosing a name` → naming rules
- `## A worked example` → a small block from start to end
- `## Recipes` → writing a box's recipe; where a box writes (state, share); exposing a port; protecting configuration (`claw-protect`)
- `## Pinning what a recipe installs` → pinning each kind of source
- `## A server that listens over HTTP` → an HTTP server in a box
- `## A server that holds a secret` → a protected server in the `protected` box: its step, manifest, configuration and secrets
- `## Skills` → a block's skills; its `<name>-guide`
- `## Jobs` → a block's jobs
- `## What the tests enforce` → the checks every block must pass
- `## Testing a block` → testing one before installing
- `## Installing` → what `blocks/install` does, what it keeps, and its receipt
- `## Updating` → what to run after each kind of change
- `## Uninstalling` → `sudo claw uninstall`: what it removes and keeps, a block without a receipt; only the owner uninstalls, on the host

### `/opt/claw/skills/owner/claw-guide/docs/reference.md`

Exact formats, fields, tools and limits, for looking up one detail.

- `## Ability manifest` → every manifest field
- `## box.yaml` → every field of a box
- `## Recipes` → what a recipe gets and must do
- `## Plugins` → a plugin's layout
- `## SKILL.md` → a skill's file
- `## Job file` → every field of a job
- `## Secret requests` → a block's `secrets.yaml`, the request files `claw secret setup` goes through
- `## Receipts` → what an installer placed, so it can be removed again: the format, the kinds of entry, when a receipt is trusted, what is removed and what never is
- `## Built-in tools` → every built-in tool, its effect and arguments
- `## Core tools` → the five core tools, `files` and `report` in full
- `## rules.yaml` → every key of the guard's rules file, and its errors
- `## Prompt files` → each prompt in `/etc/claw/prompts` and what it steers
- `## Module settings` → each module's settings file, `/etc/claw/<name>/config.yaml`, and its groups of keys
- `## Kernel settings` → the kernel's settings file, `/etc/claw/kernel/config.yaml`, and every key
- `## Fixed limits` → limits set in code

### `/opt/claw/skills/owner/claw-guide/docs/layout.md`

Where each kind of thing goes, in the repository and on the host.

- `## The folders` → the repository's folders and what each holds
- `## Each kind of thing` → where a prompt, a rule, a setting, a tool's description or a block goes, and what an update replaces or keeps
- `## Who installs what` → bootstrap and a block's installer, each its own
- `## What Claw keeps while it runs` → databases, module folders, the workspace, secrets

### `/opt/claw/skills/owner/claw-guide/docs/architecture.md`

How a message becomes a result, package by package.

- `## Two zones` → the kernel and the instances
- `## What the kernel holds, and what it leaves to others` → what belongs to a chat adapter, the chat layer, a module or a provider, and stays out of the kernel
- `## From a message to a result` → the whole path of a message
- `## The context layout and caching` → what a task's context holds
- `## Repository layout` → points to layout.md, where each kind of thing goes
- `## Packages` → what each package does
- `## The module contract` → a pointer to modules.md
- `## The fast model's helpers` → each helper, its prompt and role
- `## Concurrency` → what runs at the same time
- `## What happens when things fail` → each failure and its handling
- `## Boundaries the tests enforce` → what the architecture tests check

### `/opt/claw/skills/owner/claw-guide/docs/modules.md`

The built-in modules: how one is built, and the standard every module follows.

- `## The modules that ship` → memory, library, issues, reminders, jobs, system
- `## How a module is built` → `Open`, the `Host`, the optional interfaces, the events
- `## Your first module` → a small module step by step: its tools, Undo, a command, settings, a skill, plugging it in, trying it
- `## What each module keeps` → each module's data, and what it can be rebuilt from
- `## The standard` → the rules every module follows: folders, settings, tools and Undo, commands, health, events, tests, documents

### `/opt/claw/skills/owner/claw-guide/docs/development.md`

Building, testing, conventions, and what has been verified.

- `## Build and test` → the make targets
- `## The developer route: from a checkout` → installing and updating from the repository; moving to the package
- `## Packages and releases` → `make package`, what the packages hold, the release workflow, cutting a release
- `## Set up this machine for development` → the developer's own Incus access, for the tests against real Incus
- `## Conventions` → how code is written here
- `## Writing for the model and the owner` → prompts, tool descriptions and messages: the point first, one question, names
- `## How the tests are organised` → the fakes that stand in for the outside world, and where each lives
- `## Tests against the real thing` → tests with Incus, the gateway, a server
- `## Tests against a real model` → `make test-model`, choosing cases with `CASES`
- `## Environment variables` → the variables that move Claw's folders or switch tests on
- `## Running without installing` → a development kernel
- `## How the documentation ships` → how these documents reach this skill
- `## Adding things` → where a new ability, module, channel or document goes
- `## What has been verified` → what has run on the real machine
- `## What has not been verified` → what is untested, and how to try it

### `/opt/claw/skills/owner/claw-guide/docs/testing.md`

How BlockClaw is tested, and which tests to run after which change.

- `## The layers` → every layer, its command, what it needs and how long it takes
- `## When to run which` → after which change which tests run; before a release
- `## Unit tests and lint` → `make lint`, `make test`: what every change must pass
- `## Tests against the real thing` → real Incus, recipes, the gateway, pinned servers, and their switches
- `## Tests against a real model` → `make test-model`, `CASES`, the categories (secret leaks, malicious skills and the rest)
- `## The packages in containers` → trying the packages on each distribution
- `## Bootstrap in a virtual machine` → `tools/test/vm-bootstrap.sh`: what it covers and what it cannot
- `## The release workflow` → what a release checks before it publishes
- `## On the host itself` → `claw doctor` and `claw doctor --deep`
- `## Reading the results` → `PASS`, `FAIL`, `MISS`, `ASKED`, `EXPECTED`, doctor's lines
- `## Every run is logged` → every test run's whole output in `logs/`, and where each one's log is
- `## Test data is invented` → no real names, addresses or secrets in tests

### `/opt/claw/skills/owner/claw-guide/docs/multi-user.md`

A plan, not built: several people, each with their own Claw, on one machine. It is not how Claw works today.

## Templates

`/opt/claw/skills/owner/claw-guide/templates/` holds files to copy, each with every field explained:

- `ability.yaml` → a protected ability (may use secrets, its server in a box that allows them); only the owner installs one
- `box-manifest.yaml` → an MCP server in a box
- `cli-manifest.yaml` → command-line programs in a box, offered as tools
- `box.yaml` → a box: container or VM, internet, limits; in root's folder also a writable workspace, exposed ports, secrets
- `recipe.sh` → a box's recipe: what to install, run as root in a fresh instance
- `SKILL.md` → a skill
- `job.yaml` → a scheduled job or a watch
- `block/` → the skeleton of a block: its `README.md` (the block's page, with a note on using the skeleton), a protected ability and its step in the `protected` box (`install.sh`, with what it installs from in `src/`), a box, a job, its guide skill (`skills/example-guide/`) and its `docs/`
