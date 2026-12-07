---
name: web-guide
description: Questions about the web block - the browser and search, setting up the remote view and site logins, what the browser may do, its limits, why it fails, updating or removing it
---

# Web: the block's guide

Use this when the owner asks about the browser itself: how to set it up, how to see it from their phone, how to give you a login for a site, what you may and may not do on a page, a browser that fails, or how to update or remove it. Answer from this guide, not from memory. For doing web work, load `browse`.

## Contents

- What it is
- What it adds
- Where it runs
- Setting it up
- What it changes in Claw
- Safety
- When it fails
- Updating
- Removing it
- More detail
- How to answer

## What it is

The `web` block gives Claw a real desktop browser and a search engine of its own:

- Chromium (Debian's) on a virtual display, with a persistent profile, so sites see an ordinary browser and logins survive;
- Playwright MCP 0.0.86, which drives it, pinned with every package's hash;
- a remote view of that display (x11vnc and noVNC), for the owner to solve a captcha or sign in;
- SearXNG, a local metasearch engine at `http://localhost:8888` inside the box, pinned to a commit.

## What it adds

One ability, `browser`. Its classes, from `blocks/web/box/browser.yaml`:

| Tools | Class |
|---|---|
| `browser_navigate`, `browser_navigate_back`, `browser_snapshot`, `browser_take_screenshot`, `browser_tabs`, `browser_wait_for`, `browser_find`, `browser_hover`, `browser_resize`, `browser_mouse_wheel`, `browser_console_messages`, `browser_network_requests`, `browser_network_request`, `browser_get_config` | read |
| `browser_pdf_save` | local |
| everything else, such as `browser_click`, `browser_type` and `browser_evaluate` | external |

`browser_run_code_unsafe` is never offered (see Safety).

Two skills come with it, both in the `web` box's catalog: `browse` (reading, searching, signing in, captchas, downloads) and this guide. The agent reaches the browser through one tool, `web`: its catalog (action `catalog`) lists the browser's tools with their arguments.

A search goes through the browser: a quick one is a single navigation to a search engine's results page, whose snapshot comes back as text; a bigger one then opens the pages that matter.

## Where it runs

In the box `web`, an Incus **virtual machine**, not a container: a browser is the part most exposed to hostile content, so it gets its own kernel.

| | |
|---|---|
| Image | `images:debian/13` |
| Internet | yes |
| Resources | 2 CPUs, 4 GiB memory, 20 GiB disk |
| First build | about six minutes |

Inside it, each part is a systemd service the supervisor can restart: `xvfb` (display `:99`, 1440x900), `openbox`, `mcp-browser` (port 8931), `x11vnc`, `novnc` (port 6080), `searxng`. The box exposes port 6080 (`expose: [6080]` in its `box.yaml`): Claw offers the remote view on the host at `127.0.0.1:6080`, the same address after every rebuild.

Where its files are:

- The profile, with its logins and cookies: `/home/claw/.claw/state/web/chromium-profile`. Only the `web` instance sees it. It survives a rebuild.
- Downloads, screenshots and saved PDFs: `/home/claw/.claw/state/web/downloads`, without a dialog. The browser writes nothing else of the workspace but its share folder, `/home/claw/.claw/share/web`; the agent copies a file there to hand it on.

## Setting it up

1. `sudo claw install web`. The kernel builds the box by itself; `sudo claw status` shows when it is ready.
2. Optional: the remote view, so the owner can step in at a captcha or a second factor. It needs Tailscale on the host.
3. Optional: a login for each site you should sign in to, `login_<site>`, with `at:<site>`.

The exact commands: `docs/setup.md` in this skill's folder.

## What it changes in Claw

- **Skills.** `browse` and this guide, in `/etc/claw/skills`, root's.
- **Jobs.** None.
- **Messages to the owner.** When a page needs the owner in person, a "needs you" message carries the remote view link (`${secret:remote_view_link}`, filled in by Claw as it leaves). While that secret is not set, such a task stops and its report says how to set it.
- **The workspace.** Its own two folders: `state/web` (profile, downloads) and `share/web`.

## Safety

- **Reading is free; acting is checked.** Reading what is open (a snapshot, the text of a page) is a plain read. Opening an address is checked, as every call with a `url` is. Clicking, typing, submitting and anything else that can change something on a site is `external`: each call goes to the rules and the classifier, which hold back what submits, sends or buys unless the owner asked for it.
- **No arbitrary code.** `browser_run_code_unsafe` would run any code with the whole logged-in profile at hand. The manifest excludes it. A page script (`browser_evaluate`) is `external`, so the classifier judges it against the owner's words, like every other click and keystroke.
- **Session data stays out of reach.** The server's cookie and storage tools are not switched on. Every tool result has cookies, `Authorization` and similar fields replaced before you see it (`redact_fields` in `/etc/claw/rules.yaml`).
- **Addresses.** Every address you open is checked against the owner's words, so one that carries data out of the task is stopped. A link that serves what they asked for passes.
- **Logins.** You never see a user name or password. A login is filled into `browser_type` only for the lead task, only where its target allows, and only when the classifier sees, from your recent browser calls, that you are on the site the login is for and the owner asked for something that needs it. When it refuses, you state your plan and Claw asks the owner once.
- **The remote view has no password.** It is reachable from the host only, at `127.0.0.1:6080`. Forwarded over Tailscale, anyone on the owner's tailnet who opens it can use the browser, logins included.
- **Isolation.** The VM reaches the internet, but no other instance: every instance's network port is isolated. The host reaches the browser's server; nothing on the LAN does.
- **Never ask the owner for a password in chat.** Logins are set only on the host.

## When it fails

Common failures, their messages and what to do: `docs/troubleshooting.md` in this skill's folder.

The first things to look at:

```sh
sudo claw status                  # is the box built?
sudo claw abilities info browser  # its state
journalctl -u claw                # the kernel's log
```

The supervisor probes the browser with a snapshot of the page, which needs the browser itself to answer and writes nothing. A browser that fails is restarted, then its VM; a VM that is gone or half-built is built again. All by itself, and retried for as long as it takes.

## Updating

The pins are SearXNG's commit in `blocks/web/box/recipe.sh`, and the files in `blocks/web/box/src/`: the Playwright MCP `package.json` and lockfile in `playwright-mcp/`, SearXNG's `requirements.txt` in `searxng/`. The recipe says how to move each. Then:

```sh
sudo claw install web
```

The changed recipe changes the box's fingerprint, so Claw builds the VM again by itself within seconds, its state kept. `sudo claw abilities list` shows it building.

A rebuild keeps the profile and its logins.

## Removing it

Only the owner removes it, on the host, as root; `claw abilities remove` refuses what a block installed.

```sh
sudo claw uninstall web --dry-run    # what it would remove and keep
sudo claw uninstall web              # everything blocks/install placed; its data stays
sudo claw uninstall web --purge      # also the profile with every login, downloads, shared files: /home/claw/.claw/state/web and share/web
```

Claw deletes its VM by itself within seconds. If `sudo claw abilities list` still shows abilities in the `web` box, the agent installed them there: remove each with `sudo claw abilities remove <name>` first, or the box stays.

Then remove its secrets: `sudo claw secret remove remote_view_link`, and each `login_<site>` for the browser (`sudo claw secret list` shows them). Last, stop forwarding the port: `sudo tailscale serve status` shows it, and `tailscale serve --help` says how to turn it off in the installed version.

## More detail

Files in this skill's folder, read-only: the block's `docs/`, which the installer puts here. Read them with `files` (action `read`):

| File | Answers |
|---|---|
| `/opt/claw/skills/owner/web-guide/docs/setup.md` | Installing; the remote view over Tailscale and `remote_view_link`; site logins; starting over; removing it |
| `/opt/claw/skills/owner/web-guide/docs/troubleshooting.md` | A box that does not build; a degraded browser; the remote view not loading; a refused login; blocked sites; lost logins; logs inside the VM |

## How to answer

1. Pick the section or file that answers the question.
2. Answer briefly, in the owner's language. When something must be done on the host, give the exact commands from this guide, in order, and say what each line does.
3. Never run a host command yourself, never ask for a password in chat, and never write the remote view link yourself.
4. If this guide does not answer the question, or says something that is not so, tell the owner plainly and file it with `issues.report_issue` (kind `skill-gap`).
