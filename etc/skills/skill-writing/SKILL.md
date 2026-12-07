---
name: skill-writing
description: Writes a new skill or improves one, and installs it. Use when the owner asks for a skill, asks to teach or remember how to do a kind of task, or picks a reply that suggests one; and after a task of a new kind went well, or a skill misled you or missed a step, so the next such request goes better.
---

# Writing a skill

A skill is a folder with a `SKILL.md`: instructions for one kind of request, and sometimes scripts and reference files beside it. It lives in one place only, where the `abilities` tool's `install` puts it, and it is read-only there. You give `install` its text, and Claw writes the folder itself: there is no copy of yours to keep.

## Before you write

- **The owner asked for it** (in words, or by picking a suggested reply): write it, however many skills there are. Do not fold it into another skill unless they say so. Only its name must be free: the list of skills and the boxes' catalogs name those taken.
- **On your own, after a task:** write one only for a kind of request that will come again, never for a one-off. If a skill already covers it, improve that one instead of writing a second beside it. A problem with the stack (a tool that fails, an ability that is missing) is not a skill: report it with the `issues` tool, action `report_issue`.
- **Improving a skill you installed:** `load_skill` gives its instructions, lists its other files and their folder, and says you installed it. Read those files with `shell` (`cat <folder>/<file>`), then install it again under the same name with the new text of `SKILL.md` and every other file it keeps, the unchanged ones included: the install replaces the whole skill, and if it fails the old one stays.
- **Improving a skill you did not install** (it shipped with Claw, came with a block, or is the owner's): you cannot change it, and its name stays taken. Install your improved copy under a new name and file a `skill-gap` issue saying what you changed and why, so the owner can adopt it.

## Steps

1. Draft `SKILL.md`, and any `scripts/` and `references/` files, as text.
2. Walk it through two or three realistic requests of this kind, in the words the owner would use. Would the description make you load it? Does each step say what to do with what you have at that point? Fix what is unclear or missing.
3. Install it, with the name that is in its front matter:
   the `abilities` tool, action `install`, arguments `{"kind": "skill", "name": "<name>", "content": "<the whole SKILL.md>", "files": {"scripts/convert.sh": "<its text>", "references/terms.md": "<its text>"}}`.
   Leave `files` out when there are none. When the skill is about one box's tools, add `"box": "<box>"`: it then joins that box's skills and its catalog lists it. Paths are relative to the skill's folder, without `..`; a file in `scripts/` is made executable.

`load_skill` reaches it at once; the list of skills, or its box's catalog, shows it from your next task on.

## What makes it work

- **The description decides whether the skill is ever loaded.** Say what it does and when to use it, in the words a request would use, triggers first: "Plots drawing sheets to PDF. Use when the owner asks to print, plot or export sheets of a drawing." Third person, at most 1024 characters, never as vague as "helps with files".
- **Lean.** About a page: you are a capable reader, so write only what you would not know or would get wrong. Longer material (formats, tables, many examples) goes in `references/<topic>.md`, with a line in `SKILL.md` saying when to read it.
- **Explain why** a step matters instead of shouting MUST: a reason lets the next task handle a case the skill did not foresee.
- **General.** Write for the kind of request, not the task that taught you: no one task's names, paths, dates or people.
- **Scripts for what must be done the same way every time** (a conversion, a check, a fixed sequence). Say what each needs and prints. The installed copy is read-only, so a task copies a script with `shell` into its work folder first (`cp <folder>/scripts/check.sh .`) and runs or changes that copy; write `SKILL.md` to say so. A script writes only into the folder it runs in (the task's work folder) or into `$CLAW_SHARE` for a file another box needs.
- Keep the standard front matter, `name` and `description` only, so the skill stays portable. A skill taken from outside, written for other agents, may assume tools Claw does not have: check before you rely on it.

`references/writing-well.md` has the layout, a template, good and weak descriptions, how to write scripts, and a checklist. Read it before you write a skill with scripts or references, or when you are unsure how to word the description.
