# mail

Reads your mailbox over IMAP and saves draft replies in its Drafts folder. It never sends and never deletes: those tools of the server are not allowed.

## What it installs

| Part | Where |
|---|---|
| Its protected ability, `mail`: the pinned `imap-mcp-server`, which gets your IMAP user name and password at its start | `/etc/claw/abilities/mail.yaml`, from `ability.yaml` |
| Its step in Claw's `protected` box, which installs the server from the lockfile in `src/` | `/etc/claw/boxes/protected/recipe.d/mail.sh` and `mail/`, from `install.sh` and `src/` |
| The inbox watch, `mail` | `/etc/claw/jobs/mail.yaml` |
| The `mail-guide` skill, with [docs/](docs/) in it | `/etc/claw/skills/mail-guide` |
| Its part of the `protected` box's contract (description and skills), from `box.yaml` | `/etc/claw/boxes/protected/box.d/mail.yaml` |

## Install

```sh
sudo claw install mail
sudo claw secret setup        # the IMAP user name (usually the e-mail address), then the password
```

Claw rebuilds the `protected` box with the server: a few minutes.

## Set it up

Tell Claw in chat your IMAP server ("the IMAP server is imap.example.com, port 993 with TLS"); it asks you before it writes the account file. Every step: [docs/setup.md](docs/setup.md).

## Update

Change the version in `src/package.json`, make the new lockfile beside it (the top of `install.sh` says how), then:

```sh
sudo claw install mail
```

Claw rebuilds the `protected` box; the account file is kept.

## Remove

```sh
sudo claw uninstall mail --dry-run    # what it would remove and keep
sudo claw uninstall mail              # everything blocks/install placed
```

It also removes the inbox watch job, unless you changed it, and Claw rebuilds the protected box without the server. It keeps the secrets and says how to remove them: `sudo claw secret remove imap_user`, `sudo claw secret remove imap_password`. The server's files stay in the protected box's state, which other servers share; to delete the account file and the attachments it saved:

```sh
sudo -u claw rm -r /home/claw/.claw/state/protected/.imap-mcp /home/claw/.claw/state/protected/Downloads/imap-attachments
```

When something fails: [docs/troubleshooting.md](docs/troubleshooting.md).
