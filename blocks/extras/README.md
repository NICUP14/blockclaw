# extras

Additional functionality that is nice to have but not required. It brings jobs and skills only: no box, no server, no secrets.

It has two parts:

- **Discoveries**: once a week Claw looks for MCP servers, command-line programs and libraries, and skills that would help with your work, checks how well maintained and trustworthy each is, and suggests a few in the **Discoveries** chat, each with an "Install …" reply. Nothing is installed unless you reply to ask for it.
- **Skill suggestions**: once a week, when Claw is idle, it looks for kinds of request that came up at least three times in the week and that no skill covers. For each it says in the **Skill suggestions** chat what a skill would cover and which requests it would have helped, with a reply that asks for it to be written. Nothing is written unless you ask; each kind is suggested once.

## What it installs

| Part | Where |
|---|---|
| The job `discoveries`: Fridays at 19:00, at most five suggestions, most useful first; quiet when nothing is worth suggesting | `/etc/claw/jobs/discoveries.yaml` |
| The job `skill-suggestions`: when idle, at most once a week; quiet when no kind of request needs a skill. A reply that asks for one loads Claw's `skill-writing` skill, writes the skill and installs it | `/etc/claw/jobs/skill-suggestions.yaml` |
| The skill `discovering-tools`: where to search, how to judge a tool, how each kind is installed in Claw | `/etc/claw/skills/discovering-tools` |
| The skill `extras-guide`, its help | `/etc/claw/skills/extras-guide` |

The jobs learn what you work on from what Claw already has: your recent tasks and chats, facts or documents you saved, and what is installed. Discoveries searches with a search ability when one is installed, otherwise from a box with internet.

## Install

```sh
sudo claw install extras
```

Nothing is built; Claw picks the jobs and the skills up within seconds.

## Set it up

Nothing to set up. To change when a job runs, `sudoedit /etc/claw/jobs/discoveries.yaml` (the `schedule` line, five cron fields) or `/etc/claw/jobs/skill-suggestions.yaml` (`idle 168h`: when idle, at most once in 168 hours); to switch one off, ask Claw in chat, or empty its file: `sudo install -m 644 /dev/null /etc/claw/jobs/discoveries.yaml`.

## Update

After a change to this folder:

```sh
sudo claw install extras
```

Changed skills are replaced. A job you changed or emptied is kept; to take the folder's, delete yours (`sudo rm /etc/claw/jobs/discoveries.yaml`, say) and run it again.

## Remove

```sh
sudo claw uninstall extras --dry-run    # what it would remove and keep
sudo claw uninstall extras              # everything blocks/install placed
```

Claw notices within seconds. Tools and skills already installed from its suggestions stay; they are removed like any ability.
