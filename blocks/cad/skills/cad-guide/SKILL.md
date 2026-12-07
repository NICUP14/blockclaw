---
name: cad-guide
description: Questions about the cad block - what the drawing tools can do, installing it, its limits (no internet), why it fails, updating or removing it
---

# CAD: the block's guide

Use this when the owner asks about the drawing ability itself: what it can do, how to install it, why it cannot reach something, why it fails, or how to update or remove it. Answer from this guide, not from memory. For making a drawing, load `cad-drafting`.

## Contents

- What it is
- What it adds
- Where it runs
- Setting it up
- What it changes in Claw
- Safety and limits
- When it fails
- Updating
- Removing it
- How to answer

## What it is

The `cad` block is Open CAD Studio, a desktop CAD application, driven through its own MCP endpoint (`OpenCADStudio --mcp`). It draws, edits and exports technical drawings: DWG, DXF and PDF.

The release, v2026.48, is pinned by version and SHA-256 in `blocks/cad/box/recipe.sh`.

## What it adds

One ability, `cad`, with Open CAD Studio's 22 tools, all named `ocs_…`. The `cad` box's catalog (tool `cad`, action `catalog`) lists them with the application's own descriptions.

| Tools | Class |
|---|---|
| `ocs_audit`, `ocs_capture`, `ocs_commands`, `ocs_find_text`, `ocs_inspect`, `ocs_measure`, `ocs_panels`, `ocs_query`, `ocs_read`, `ocs_render`, `ocs_sessions` | read: they only look |
| every other tool | local: it changes the drawing, the selection or a file in its box's folder |

A call may take up to 5 minutes before it times out.

One skill comes with it: `cad-drafting`, the steps for a drawing (understand, draw in small steps, preview, adjust, export DWG or DXF and PDF).

## Where it runs

In the box `cad`, an Incus container:

| | |
|---|---|
| Image | `images:debian/13` |
| Internet | no: it sits on Claw's offline bridge |
| Resources | no limits of its own: Incus's defaults |
| First build | about a minute |

Open CAD Studio runs on a virtual display (`xvfb`, display `:99`, 1600x1000) with software rendering, since the instance has no graphics card. It reads the whole workspace, `/home/claw/.claw`, and writes only its box's own two folders: `state/cad`, its work folder (its settings, and the drawings and exports it saves, kept across rebuilds), and `share/cad`, for files it hands on.

## Setting it up

```sh
sudo claw install cad
```

That is all: no secrets, no account. The kernel builds the box by itself.

```sh
sudo claw status          # shows the box being built, then ready
sudo claw abilities list  # lists the cad ability
```

Then ask in chat for a drawing.

## What it changes in Claw

- **Skills.** `cad-drafting` and this guide, in `/etc/claw/skills`, root's.
- **Jobs.** None.
- Nothing else: no messages of its own, no secrets.

## Safety and limits

- **No internet.** The container reaches neither the internet nor the owner's LAN, and its DNS asks no one upstream. It cannot download a block library, a font or a file from a link, and cannot send anything out. Inputs must already be in the workspace: a file the owner sent is in the task's `in/` folder.
- **Changes stay in its own folders, and each is checked.** Its tools that change something are `local`: they change the drawing and files in `state/cad` or `share/cad`; the rest of the workspace is read-only to it. Like every action but a plain read, each call is checked against the owner's words before it runs. Results leave through chat.
- **Deleting outside is blocked by name.** Claw's rules block any `external` tool whose name contains `delete` or `remove`. This ability's tools are `local`, so a delete in a drawing is checked against the owner's words like any other change.
- **Isolation.** It cannot reach other instances, and sees only its own folder in `state`.

## When it fails

| Symptom | Likely cause | What to do |
|---|---|---|
| "the cad box is still being built" | First start or a rebuild | Wait; `/status` in chat shows it |
| The ability shows as degraded | The application or the container keeps failing | Nothing at first: the supervisor restarts it, then the container, with growing pauses, for as long as it takes. If it stays broken: `sudo claw abilities rebuild cad` |
| A call times out | An export or render longer than 5 minutes | Export one sheet at a time |
| The application stops answering in a task | It hung or crashed | The supervisor restarts it. The agent continues from its last save |
| "instance no longer matches its box definition" | The instance was changed outside Claw (its type or network); an edit of `box.yaml` is rebuilt by itself | `sudo claw abilities rebuild cad` |
| It reaches the internet | The offline network is not in place | `sudo claw doctor`, its "offline network" line |

Where to look:

```sh
sudo claw abilities info cad
journalctl -u claw
sudo -u claw env INCUS_CONF=/var/lib/claw/incus incus exec claw-cad -- journalctl -u xvfb -n 50
```

## Updating

In `blocks/cad/box/recipe.sh`, change `OCS_VERSION` and `OCS_SHA256` to the new release and its checksum. If the new release has new tools that only look, add them as `read` in `blocks/cad/box/cad.yaml`; a tool not listed is `local`. Then:

```sh
sudo claw install cad
```

The changed recipe changes the box's fingerprint, so Claw builds the container again by itself within seconds, its state kept. `sudo claw abilities list` shows it building.

## Removing it

Only the owner removes it, on the host, as root; `claw abilities remove` refuses what a block installed.

```sh
sudo claw uninstall cad --dry-run    # what it would remove and keep
sudo claw uninstall cad              # everything blocks/install placed; its data stays
sudo claw uninstall cad --purge      # also its settings, drawings and shared files: /home/claw/.claw/state/cad and share/cad
```

Claw deletes its container by itself within seconds. Drawings elsewhere in the workspace stay.

## How to answer

1. Pick the section that answers the question.
2. Answer briefly, in the owner's language. When something must be done on the host, give the exact commands from this guide, in order, and say what each line does.
3. Never run a host command yourself.
4. If this guide does not answer the question, or says something that is not so, tell the owner plainly and file it with `issues.report_issue` (kind `skill-gap`).
