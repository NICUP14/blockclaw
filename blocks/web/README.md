# web

A real desktop browser for Claw (Chromium, driven by Playwright MCP) with a persistent profile, a search engine of its own (SearXNG), and a remote view of the browser's screen for you to solve a captcha or sign in.

## What it installs

| Part | Where |
|---|---|
| The box `web`, an Incus virtual machine with the internet, and its ability `browser` | `/etc/claw/boxes/web`, from `box/` |
| The skills `browse` (using the browser) and `web-guide` (its help, with [docs/](docs/) in it) | `/etc/claw/skills/` |

Playwright MCP and its packages are pinned by hash (`box/src/playwright-mcp/`), SearXNG by commit (`box/recipe.sh`) and its packages by hash (`box/src/searxng/`).

## Install

```sh
sudo claw install web
sudo claw status        # "- web: being built since …" until "- web: ready"
```

The first build takes about six minutes.

## Set it up

Both optional: the remote view over Tailscale, and a login for each site Claw should sign in to. Commands: [docs/setup.md](docs/setup.md).

## Update

After a change to `box/recipe.sh` or a file in `box/src/`: `sudo claw install web`. Claw builds the VM again by itself; the profile and its logins are kept.

## Remove

```sh
sudo claw uninstall web --dry-run    # what it would remove and keep
sudo claw uninstall web              # everything blocks/install placed; its data stays
sudo claw uninstall web --purge      # also the profile with every login, downloads, shared files: /home/claw/.claw/state/web and share/web
```

Claw deletes its VM by itself within seconds. If `sudo claw abilities list` still shows abilities in the `web` box, the agent installed them there: remove each with `sudo claw abilities remove <name>` first, or the box stays.

Then remove its secrets: `sudo claw secret remove remote_view_link`, and each `login_<site>` for the browser (`sudo claw secret list` shows them). Last, stop forwarding the port: `sudo tailscale serve status` shows it, and `tailscale serve --help` says how to turn it off in the installed version.

When something fails: [docs/troubleshooting.md](docs/troubleshooting.md).
