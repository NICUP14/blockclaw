# The example block

<!-- The skeleton of a block. Copy this folder to blocks/<name>/,
rename every `example` to the block's name, keep the parts it needs
and delete the rest. Then rewrite this README for people: what it is, what
it installs, the install command, how long the first build takes, setup,
update and removal. Longer documents go in docs/, which the installer
copies into the guide skill, so the agent reads the same text.

| Part | What it is | Installed to |
|---|---|---|
| `README.md` | This page, for people | not installed |
| `ability.yaml` | A protected MCP server, which may receive secrets at its start; its `box:` is one of Claw's own (here `protected`) | `/etc/claw/abilities/<name>.yaml`, via `claw abilities add mcp … --protected` |
| `secrets.yaml` | The secrets it asks you to set, each with its target and what it is; every secret `ability.yaml` names | not installed: each install files a request for the ones not set, which `sudo claw secret setup` goes through |
| `install.sh`, `src/` | Its step in that box's recipe, and the files the step installs from (at `$CLAW_SRC` in the build, read-only) | `/etc/claw/boxes/<box>/recipe.d/<name>.sh` and `<name>/` |
| `box.yaml` | Its part of that box's contract: a description line and its skills; required with `ability.yaml` naming one of Claw's boxes | `/etc/claw/boxes/<box>/box.d/<name>.yaml` |
| `box/` | Or: a box of its own named `<name>`: `box.yaml`, `recipe.sh`, its manifests and `src/` | `/etc/claw/boxes/<name>/` |
| `skills/<skill>/` | Its skills, each folder whole | `/etc/claw/skills/<skill>/` |
| `skills/<name>-guide/` | Its help for the agent: what it is, setting it up, fixing it | `/etc/claw/skills/<name>-guide/` |
| `docs/` | Its longer documents, for the owner and the agent | `/etc/claw/skills/<name>-guide/docs/` |
| `jobs/*.yaml` | Its scheduled jobs, the owner's from then on | `/etc/claw/jobs/` |

A block whose ability.yaml names a box that is neither one of
Claw's (default, home, protected) nor its own `box/` is refused. -->

Reads and updates tickets in the example.com helpdesk. It never deletes a
ticket.

## What it installs

- the `example` ability, a protected server that holds the helpdesk's
  token, in Claw's `protected` box;
- its step in that box's recipe, which installs the pinned server;
- the `example-guide` skill, with [docs/](docs/) in it;
- the `example-check` job.

## Install

```sh
sudo claw install example
sudo claw secret setup        # the helpdesk's API token, which the install asked for
```

The `protected` box is rebuilt with the server: about two minutes.

## Set it up

Its token is the second command above; nothing else is set up. Checks,
and what to do when it fails: [docs/setup.md](docs/setup.md).

## Update

After a change to this folder, run `sudo claw install example`
again: unchanged parts are left alone, and Claw rebuilds the box.

## Remove

```sh
sudo claw uninstall example --dry-run    # what it would remove and keep
sudo claw uninstall example              # everything blocks/install placed
```

It keeps its secret and says how to remove it: `sudo claw secret remove example_token`.
