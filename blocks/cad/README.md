# cad

Technical drawing with Open CAD Studio, driven through its own MCP endpoint: Claw draws, edits and exports DWG, DXF and PDF.

## What it installs

| Part | Where |
|---|---|
| The box `cad`, an offline container with the pinned Open CAD Studio release (version and SHA-256 in `box/recipe.sh`) and its ability `cad`, 22 tools | `/etc/claw/boxes/cad`, from `box/` |
| The skills `cad-drafting` (the steps of a drawing) and `cad-guide` (its help) | `/etc/claw/skills/` |

## Install

```sh
sudo claw install cad
sudo claw status        # "- cad: being built since …" until "- cad: ready"
```

The first build takes about a minute.

## Set it up

Nothing to set up.

## Update

Change `OCS_VERSION` and `OCS_SHA256` in `box/recipe.sh`, then `sudo claw install cad`. Claw builds the container again by itself, its state kept.

## Remove

```sh
sudo claw uninstall cad --dry-run    # what it would remove and keep
sudo claw uninstall cad              # everything blocks/install placed; its data stays
sudo claw uninstall cad --purge      # also its settings, drawings and shared files: /home/claw/.claw/state/cad and share/cad
```

Claw deletes its container by itself within seconds. Drawings elsewhere in the workspace stay.
