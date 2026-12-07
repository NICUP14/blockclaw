# Plan: several people on one machine

Status: a plan, not built. It describes how BlockClaw could serve several people on one machine, so the change can be reviewed before any code is written.

## The idea

Each person gets a complete Claw of their own, named after them (`alice`, `bob`): today's single Claw, with that name in every place that holds personal data. Nothing personal is shared between two people's Claws, and the operating system keeps them apart: each runs as its own system user, so one cannot read another's files, secrets or boxes even if its agent tried. ("Instance" is not used for this here: in BlockClaw it already means an Incus instance, a box.)

What they share is the machinery underneath, which holds no personal data:

| Shared | Why it can be |
|---|---|
| The `claw` binary (`/usr/local/bin/claw`) | Code only |
| Incus itself: the daemon, its storage pool, its image cache, the offline network | Each Claw works in its own restricted Incus project; see [Incus](#incus) |
| The model gateway (`claw-litellm`) and its provider keys | One gateway, one key per Claw to reach it, so spending stays separate |
| AppArmor and systemd | One template unit and profiles written for every Claw |

Everything else is per person.

## What each person's Claw has

| Part | Today | Alice's Claw |
|---|---|---|
| System user | `claw` | `claw-alice` |
| Configuration (root's) | `/etc/claw` | `/etc/claw/alice` |
| State | `/var/lib/claw` | `/var/lib/claw/alice` |
| Workspace | `/home/claw/.claw` | `/home/claw-alice/.claw` |
| Runtime and control socket | `/run/claw` | `/run/claw/alice` |
| Service | `claw.service` | `claw@alice.service` |
| Secrets | `claw.<name>` in `/etc/credstore.encrypted` | `claw-alice.<name>` |
| Incus project | `user-<uid of claw>` | `user-<uid of claw-alice>` |
| Chat | one bot, `owner_ids` | its own bot and owner |
| Key to the gateway | `litellm_key` | its own key, made by bootstrap |
| Blocks and abilities | `/etc/claw/boxes`, `abilities`, `skills`, `jobs` | the same under that Claw's `CLAW_ETC` |

Each Claw has its own blocks. Installing one for a person installs it for that person only: its box or its step in that Claw's `protected` box, its manifest, its skills and its jobs, with that person's configuration and secrets. Nothing of a block runs on the host, so blocks need nothing per person beyond their folders.

Inside the boxes nothing changes: each Claw mounts its own workspace at `/home/claw/.claw`, so prompts, skills and recipes, which name that path, stay as they are.

## Incus

Incus is installed and initialised once. Each Claw's system user is in the restricted `incus` group, never `incus-admin`, and gets the project Incus makes for every such user (`user-<uid>`). Bootstrap confines that project exactly as today, with that Claw's values: the one mountable path is its own workspace, the one mappable id its own user, and the networks it may use its own online bridge (Incus makes one per user) and the shared offline network.

So two Claws can both have a box called `web`: they are two virtual machines, in two projects, each with its own browser profile and files, and neither can see the other's.

Open: whether the projects share the image cache (`features.images`). Shared, a second Claw builds its boxes faster and stores less; separate is the default. Decide when building.

## Memory

The machine has 16 GB. A `web` box is a virtual machine of about 4 GB; the container boxes (`cad`, `doc`, `default`) take a few hundred MB each; Claw itself and the gateway about half a gigabyte together. Two or three people who each use the browser fit; doctor should warn when all Claws' boxes, added up, exceed what the machine has.

## Changes

### BlockClaw's code: small

- **Folders:** every path already comes from `internal/paths`, and each base folder can be set by an environment variable (`CLAW_ETC`, `CLAW_STATE`, `CLAW_HOME`, `CLAW_RUN`). The template unit sets them per person. No change to the code that uses them.
- **Secrets:** the name prefix `claw.` is a constant in `internal/secrets`; it becomes `claw-<owner>.`, taken from an environment variable the unit sets, with `claw.` as the default so a machine with one Claw stays as it is.
- **The command line:** `claw <command> --owner alice` (or `CLAW_OWNER=alice`) finds that Claw's folders and control socket; without it, the single Claw as today.
- **Abilities' manifests:** a server runs inside its box's instance, at the same paths in every Claw, so a manifest is the same for everyone. The installer only needs to take the target `CLAW_ETC`.

### Deploy files: moderate

- `claw.service` becomes the template `claw@.service`: `User=claw-%i`, the four folder variables, `ImportCredential=claw-%i.*`, and its own runtime folder.
- The kernel's AppArmor profile is written for every Claw's folders (`/home/claw-*`, `/var/lib/claw/*`, `/run/claw/*`), so one profile serves all.
- The gateway unit stays as it is; its configuration accepts one key per Claw.

### Setup: moderate

- `claw bootstrap --owner alice` does what bootstrap does today, for one person: the system user, the folders, the configuration in `/etc/claw/alice`, the Incus project and its confinement, the template unit enabled for `alice`, and that Claw's key to the gateway. The shared parts (packages, Incus initialisation, the offline network, the gateway) are set up once and left alone on later runs.
- `claw doctor --owner alice` checks one person's Claw, and without it every Claw there is.
- `sudo claw install <block> --for alice` installs a block into one person's Claw.

### Moving today's machine

Today's single Claw gets a name too: its user, folders and secrets are renamed once by a migration step in bootstrap, or it stays the unnamed default Claw and new people are added beside it. The second is less work and changes nothing for the first person; decide when building.

### Docs and tests

- [install.md](install.md) gets a short section, "Adding a person", after the first install.
- Setup tests bootstrap two people's Claws on the pretend machine and check that each has its own user, folders, project, unit and secrets, and that the shared parts were set up once.
- An integration test against real Incus starts two Claws' `default` boxes and checks that neither can see the other's workspace.

## What does not change

- The safety model. Each person's Claw is today's Claw: one owner, one chat channel, the guard judging actions against that owner's words, secrets sealed to the machine and handed only to that Claw's protected servers.
- The core: the loop, the guard, the modules and the boxes do not learn about other people. Separation comes from the system users, not from code that has to remember to filter by person.

## Effort

A few days: most of it in setup, the deploy files and the block installer; small changes in BlockClaw's own code; then the docs and tests above.
