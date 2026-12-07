# Writing a skill well

## Contents

- The layout
- A template
- Descriptions that get a skill loaded
- Instructions that hold up
- Scripts
- Walking it through before you install
- Before you install: a checklist

## The layout

```
<name>/
  SKILL.md            what every use needs: when, steps, what goes wrong
  references/         read only when SKILL.md says so
    <topic>.md
  scripts/            run, not read
    <script>
```

The name is lower-case letters, digits and dashes, and says the activity: `plotting-sheets`, `filing-receipts`, not `helper` or `files`. Keep references one level deep: `SKILL.md` points to each file it needs, and no reference file sends you on to another. A reference file longer than about a hundred lines starts with a list of its sections.

## A template

```markdown
---
name: filing-receipts
description: Files receipts and invoices the owner sends into the month's folder and totals them by category. Use when the owner sends a receipt, invoice or bill, or asks what was spent in a month.
---

# Filing receipts

## Steps

1. Read the amount, date, seller and currency from the receipt.
2. ...

## What goes wrong

- Scanned receipts in a language other than the owner's: ... because ...
```

Shape the body to the work: numbered steps for a sequence, a short checklist for a long one, a table for choices. Leave out sections that would be empty.

## Descriptions that get a skill loaded

The list of skills, or a box's catalog, shows only the name and the description, and a task picks the skill from those alone. So the description carries the words a request would contain.

| Weak | Why | Better |
|---|---|---|
| Helps with documents | Says nothing a request would match | Converts scanned letters to searchable PDFs and files them by sender. Use when the owner sends a scan or photo of a letter, or asks to find one. |
| I can plot drawings | First person; no trigger | Plots drawing sheets to PDF at their set scale. Use when the owner asks to print, plot or export sheets of a drawing. |
| Use this skill whenever you need to do anything at all related to receipts, invoices, bills, expenses, spending, money, ... | Claims too much, so it is loaded for requests it cannot help | Files receipts and invoices into the month's folder and totals them. Use when the owner sends a receipt or invoice, or asks what was spent in a month. |

Write it in the third person; the triggers come early, since a long line may be read only in part.

## Instructions that hold up

- Write what the reader would not know or would get wrong; skip what any capable reader knows.
- Give one way to do a thing, with an exception only where it is really needed ("For a scanned file, run OCR first").
- Give the reason with the rule: "Check the totals against the receipt, because the reader sometimes misreads commas as decimal points" lets the next task spot a case the rule did not name.
- Use one word for one thing throughout.
- Nothing that dates: no "until next month", no versions that will change, unless the skill is about them.
- Give a short example when the form of a result matters (a file name, a message, a table).

## Scripts

Write a script for a step that must come out the same every time, or that is easy to get subtly wrong by hand: a conversion, a check of a result, a fixed sequence of commands.

- Say in `SKILL.md` how to run it, what it needs and what it prints: "copy `scripts/check.sh` from the skill's folder into the work folder, then `sh check.sh <file>`; it prints `OK` or each problem on its own line."
- You give it to `abilities.install` in `files`, like the rest of the skill; one in `scripts/` is made executable. The installed copy is read-only, so a task copies it with `shell` into its work folder in the box first and runs or edits that copy. It writes only into the folder it runs in, or into `$CLAW_SHARE` for a file another box needs.
- It handles its errors and says what went wrong in words that tell the next step what to do, instead of failing with a bare trace.
- Explain each fixed value it uses in a comment.
- If it needs a program the box may not have, say so; to have it for good, it is installed into a box with `abilities.install`.

## Walking it through before you install

Take two or three requests of this kind, worded as the owner would: the one that taught you, and two that differ (other words, another input, an edge you saw). For each, read only the skill's line in that list, then the skill, as a task that knows nothing else would:

1. Would the description make you load it for this request? And not for a nearby request it cannot help?
2. At each step, do you know what to do with what you have at that point?
3. Does anything depend on the task that taught you (a name, a path, a date)?

Fix what fails and walk it through again. After it is installed, a task that uses it and stumbles is the next lesson: improve it then.

## Before you install: a checklist

- The description says what and when, in the third person, triggers first, within 1024 characters.
- `SKILL.md` is about a page; longer material is in `references/`, each file named from `SKILL.md` with when to read it.
- Every rule that matters carries its reason.
- Nothing is specific to one task.
- Scripts are named in `SKILL.md` with what they need and print, and that they are copied into the work folder before they run; they write only into the folder they run in or `$CLAW_SHARE`.
- The front matter has `name` and `description` only.
