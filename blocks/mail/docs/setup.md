# Setting up mail

Every step here is the owner's: on the host, from the repository, except the account, which is set in chat. There is nothing to click through.

## Contents

- 1. Install the block
- 2. The account
- 3. The user name and password
- 4. Check
- How the pieces fit together
- Another mailbox
- A second mailbox
- Allowing another tool

## 1. Install the block

```sh
sudo claw install mail
```

This installs:

- the server's step in Claw's `protected` box, `/etc/claw/boxes/protected/recipe.d/mail.sh`, which installs the pinned server there from its lockfile, `recipe.d/mail/` beside it;
- the `mail` ability, `/etc/claw/abilities/mail.yaml`, whose server runs in that box;
- the inbox watch, `/etc/claw/jobs/mail.yaml`;
- the guide, `/etc/claw/skills/mail-guide`, with these documents in its `docs/`;
- `/etc/claw/boxes/protected/box.d/mail.yaml`, its part of the `protected` box's contract: a line of description and the guide, in that box's tool and catalog.

Claw picks everything up within seconds and rebuilds the `protected` box with the new step, which takes a few minutes the first time. The ability and the watch in `/etc/claw` are the owner's copies from then on: change those on the host, never the repository's files. Running the installer again keeps a copy that differs.

## 2. The account

The server reads its account from its own file, in its home, in its own format: `.imap-mcp/accounts.json` in the `protected` box's state, `/home/claw/.claw/state/protected`.

Tell Claw in chat, for example: "Set up my mailbox: the IMAP server is imap.example.com, port 993 with TLS." Claw writes the file and asks you first, in the **Approvals** chat, quoting the box, the path and the whole content:

```text
Claw wants to: write .imap-mcp/accounts.json in the protected configuration of the protected box (/home/claw/.claw/state/protected/.imap-mcp/accounts.json), 114 B:
Reply yes to allow it, or tell me what to do instead.

———
[{"id": "mail", "name": "mail", "host": "imap.example.com", "port": 993, "tls": true, "user": "", "password": ""}]
Blocked: only you change a box's protected configuration: it tells its programs where to connect and log in
```

Check the host, then reply `yes`. Claw writes exactly that and restarts the server. Any other reply leaves the file as it was.

The file is **protected configuration**: the block's step names it (`claw-protect .imap-mcp/accounts.json`), so inside the virtual machine neither the server nor any tool call can write, move or replace it. Only your yes in chat changes it. An account file from an earlier install is locked as it is at the box's next build; there is nothing to do.

The fields:

- `host`: the provider's IMAP server. Gmail: `imap.gmail.com`. iCloud: `imap.mail.me.com`. Outlook: `outlook.office365.com`.
- `port` and `tls`: `993` with `true` is TLS from the start. Use it whenever the server offers it.
- For a server on port 143 that switches to TLS with STARTTLS, write `143` and `false`. Be aware: on 143 the mail library upgrades to TLS only if the server says it can. Otherwise it logs in unencrypted, password included. A server without STARTTLS, or anyone in between who hides it, then sees the password.
- `name` must stay `mail`. The manifest hands the server the credentials in variables named after it.
- `user` and `password` stay empty. They come from the secrets below and are never written to disk.

## 3. The user name and password

Installing the block asked for them: `imap_user` and `imap_password`, each with the target `start:mail`. Set them, sealed to this machine like every other secret:

```sh
sudo claw secret setup
```

It shows each request, `the mail block asks for imap_user`, with its target, and asks for the value without showing it: the user name (usually the e-mail address), then the password. Enter on an empty value skips one; it stays for the next `setup`. `start:mail` means: hand it to the `mail` server when it starts, and nowhere else. Claw passes it to the process through its input as it starts it in the `protected` virtual machine; it is never written to a file there or on the host. Each value must be one line.

With Gmail, iCloud and most large providers the password is an **app password**, made in the provider's security settings, not the login password.

Setting the secrets restarts Claw. To change one later: `sudo claw secret set imap_password`. Writing the account file through chat restarts the server by itself.

## 4. Check

```sh
sudo claw abilities info mail
```

Then ask in chat: "How many unread mails do I have?"

## How the pieces fit together

- The server runs in the `protected` box, a virtual machine where no code of the agent's runs: no shell, nothing installed at runtime.
- It reads `~/.imap-mcp/accounts.json` in its home, the box's state `/home/claw/.claw/state/protected`, as its own documentation describes. The file is protected configuration: locked inside the machine, changed only with your yes in chat. The server keeps its key, `.imap-mcp/.key`, beside it.
- Claw gives it the two secrets as `IMAP_MCP_ACCOUNT_MAIL_IMAP_USERNAME` and `IMAP_MCP_ACCOUNT_MAIL_IMAP_PASSWORD`, in its environment as it starts.
- The server fills the empty fields of the account named `mail` from them, keeps them encrypted in memory, and removes them from its environment.
- Which tools exist is fixed by `IMAP_MCP_ENABLED_TOOLS` in the manifest, `/etc/claw/abilities/mail.yaml`, installed from the block's `ability.yaml`.
- An attachment the agent downloads is saved, unless the call says where, into the server's home, `Downloads/imap-attachments` in the box's state, which no other box sees. To work on one, the agent saves it with the tool's `savePath` into the box's share folder, `/home/claw/.claw/share/protected/`, where every box and the `files` tool read it.

## Another mailbox

To move to a different mailbox:

1. Tell Claw the new server in chat, and say yes to the file it quotes, as in step 2.
2. Set the two secrets again: `sudo claw secret set imap_user`, then `sudo claw secret set imap_password`; each keeps its target.
## A second mailbox

1. Copy `/etc/claw/abilities/mail.yaml` to a file of its own, outside the repository.
2. In the copy, give it a new `name:` (say `work-mail`) and two new secret names, both under `secrets:` and in the two `${secret:…}` lines. Give it a home of its own inside the box's state, so it reads its own account file: add `HOME: /home/claw/.claw/state/protected/work-mail` under `env:`. Leave everything else as it is, including the `IMAP_MCP_ACCOUNT_MAIL_…` variable names.
3. Add it: `sudo claw abilities add mcp <file> --protected`.
4. Protect its account file with a step of your own in the box, then let Claw rebuild it:

   ```sh
   echo 'claw-protect work-mail/.imap-mcp/accounts.json' | sudo tee /etc/claw/boxes/protected/recipe.d/work-mail.sh
   ```

5. Ask Claw in chat to write its account file, `/home/claw/.claw/state/protected/work-mail/.imap-mcp/accounts.json`, as in step 2, with the account still named `mail`, and say yes.
6. Set its two secrets, with the target `start:work-mail`.

The inbox watch looks at the first mailbox only.

## Allowing another tool

1. `sudoedit /etc/claw/abilities/mail.yaml`, the owner's copy on the host. Never the repository's file: that one is the block's, for everyone who installs it.
2. Add the tool to `IMAP_MCP_ENABLED_TOOLS`.
3. Give it an effect class under `effects:` (a tool with none counts as `read` here, the manifest's default).

The kernel picks up the change within seconds. `sudo claw install mail` keeps a copy that differs from the block's (`kept ability mail: yours differs …`); to take a newer one from the block, note your changes, delete yours, run the installer again and make them again.

A sending tool must be `external`, and needs an SMTP account, which this setup never writes. Think twice: drafts exist so that nothing leaves in the owner's name unread.
