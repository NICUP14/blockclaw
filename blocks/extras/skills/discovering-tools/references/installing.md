# Installing a candidate in Claw

## Contents

- What a suggestion says
- An MCP server from a package
- An MCP server from a git repository
- A program or library without a server
- A skill
- One that needs a key or a login
- After the install

## What a suggestion says

Each suggestion is offered with a reply "Install" and its name, such as "Install pdf-tables". The owner's reply is all they say: the task that carries it out sees the suggestion it answers, and installs from what it says. So the suggestion says everything the install needs, in plain words:

- what to install, by name, with the exact source and version you checked;
- its kind, and the box: an existing one by name, or a new name, and whether it needs internet;
- for a manifest install, what the steps must do and how each thing is pinned.

```
pdf-tables: an MCP server that pulls tables out of PDFs. Installed with
abilities.install, kind mcp, source pypi:pdf-tables-mcp==2.3.1, into the
existing documents box (no internet needed).
```

For a skill, say what it would cover and where the original is, if there is one.

When the owner replies "Install …", load this skill, follow this file, and install exactly what the suggestion says. Afterwards, list its tools, try one read-only tool on a sample, and tell the owner the effects the install proposed.

## An MCP server from a package

```
abilities.install {"kind": "mcp", "source": "npm:@example/ocr-server@1.4.0", "box": "ocr"}
abilities.install {"kind": "mcp", "source": "pypi:example-joinery-mcp==0.9.2", "box": "joinery"}
```

The server goes into `/opt/mcp/<name>` in the box; Claw pins the version it installed. When the package has several programs, give `command`.

## An MCP server from a git repository

```
abilities.install {"kind": "mcp", "source": "https://example.com/acme/gis-mcp.git#v2.1.0", "box": "gis",
  "command": "node /opt/mcp/gis-mcp/dist/index.js", "steps": "npm ci --ignore-scripts && npm run build"}
```

Use a tag or a commit after `#`, never a branch: a branch moves.

## A program or library without a server

Draft a `cli` manifest with `shell` (in `state/default/drafts/`, say), from the claw-guide skill's `templates/cli-manifest.yaml`, then install it from that path with steps that install the programs, pinned:

```
abilities.install {"kind": "mcp", "source": "/home/claw/.claw/state/default/drafts/tables.yaml",
  "box": "documents", "steps": "<the steps>"}
```

| Source | Pinned by |
|---|---|
| A Debian package | Nothing more: `apt-get install --yes --no-install-recommends <package>` |
| A release file | Its version and SHA-256 in the steps, checked with `sha256sum --check` before use |
| A Python program or library | A venv and `pip install <package>==<version>`; a library gets a launcher, such as a link to the venv's `python` |
| An npm program | `npm install --global <package>@<version>` |

End the steps by running the program once (`<program> --version`), so a broken install fails now rather than at the first call.

## A skill

Load the skill-writing skill and follow it. A skill found elsewhere is a starting point: it may assume tools Claw does not have, so check each step against your tools and the boxes' catalogs before relying on it, and never copy in a script you have not read.

## One that needs a key or a login

A server that needs an API key, a token or a login is a protected ability, which only the owner installs on the host. Do not install it, and never ask for the key in chat. Tell the owner how, from the claw-guide skill (its section on the protected zone).

## After the install

- `abilities.install` proposes effects from the server's own hints when the source declared none; only the owner changes them. Tell them the counts it reports.
- A failed install is undone by itself; say what failed and what would fix it.
