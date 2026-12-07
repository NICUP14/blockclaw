---
name: example-guide
description: Questions about the example block - what it adds, setting it up, why a call failed, updating or removing it
---

# The example block's guide

Use this when the owner asks about the example block, or a call to
one of its tools fails in a way you do not understand. Answer from this
guide and its documents, not from memory. Every guide has these sections,
in this order; add your own between them when needed.

## What it is

Reads and updates tickets in the example.com helpdesk. It never deletes a
ticket.

## What it adds

- the `example` ability; its tools that only look are `read`,
  `update_ticket` is `external`, so the owner's words are checked first;
- the `example-check` job, which reports waiting tickets in the
  **Helpdesk** chat.

## Where it runs

In Claw's `protected` box, which holds the helpdesk's token. No
code of yours runs there.

## Setting it up

Installing the block asks for its token; the owner sets it on the host:

    sudo claw secret setup

## What it changes in Claw

Nothing but the ability, its step in `protected`, this skill and the job.

## Safety

It cannot delete a ticket: the server has no such tool. A change to a
ticket is checked against the owner's words.

## When it fails

Read `/opt/claw/skills/owner/example-guide/docs/setup.md`, section
"When it fails".

## Updating

The owner changes the pin in `blocks/example/src/package.json`, makes
the new lockfile, then runs `sudo claw install example`.

## Removing it

The commands are in the block's `README.md`, section "Remove".

## More detail

| Document | Answers |
|---|---|
| `/opt/claw/skills/owner/example-guide/docs/setup.md` | Installing it, its secrets, checking that it works |

## How to answer

Read only the part you need with `files` (action `read`, with `offset`
and `limit`). When something must be done on the host, give the owner the
exact commands, in order. Never run them yourself, and never ask for a
password or key in chat.
