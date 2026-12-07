---
name: example-skill
description: One line saying when to use this skill - the agent sees only this line until it loads the skill, so name the requests it serves
---

# Example skill

A skill is a folder: this SKILL.md, and any scripts or reference files it
uses beside it. The owner's skills are in /etc/claw/skills/<name>/ (the
agent reads them at /opt/claw/skills/owner/<name>/); the folder's name
is the skill's name. Keep the body short: steps, not essays.

Use this when the owner asks for ... (say when, and when not).

## Steps

1. Read the catalog of the box this is about (its tool, action
   `catalog`): it lists the tools with their arguments.
2. Do the work in small steps, checking each result before the next.
3. Read a reference file only when you need it, with `files` (action
   `read`): `/opt/claw/skills/owner/example-skill/reference.md`.
4. Reply with what was done and where the files are.

## What goes wrong

- A known failure, and what to do about it.
