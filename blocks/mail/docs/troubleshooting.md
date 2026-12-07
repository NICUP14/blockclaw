# When mail does not work

## Contents

- Where to look
- Messages and their causes
- Is the protected box built?
- The watch reports nothing

## Where to look

```sh
sudo claw abilities info mail  # the ability and its state
journalctl -u claw             # the kernel's log, with the server's last output
```

When the server cannot start, the error the owner or the agent gets ends with the server's last output. The same appears in the kernel's log.

A server that keeps failing is shown as degraded. The supervisor keeps retrying it by itself, with growing pauses, so a passing failure (the network was down) needs nothing.

## Messages and their causes

| Message | Cause | What to do |
|---|---|---|
| `No accounts configured` | The account file is missing or empty | Step 2 of `setup.md`: ask Claw in chat |
| `No account named "mail"` | The account in the file has another name | Ask Claw to write it again with `"name": "mail"`, and say yes |
| `EROFS`, `read-only file system` or `Device or resource busy` on `.imap-mcp/accounts.json` | Something tried to change the protected account file inside the machine | Nothing: that is the lock working. Change it through chat, step 2 of `setup.md` |
| `IMAP credentials marked as environment-managed, but this variable was not set` | A secret is missing, or not for `start:mail` | `sudo claw secret set imap_user --target start:mail`, and the same for `imap_password` |
| `a secret is passed to a server as one line, and this one has a line break` | A secret's value has a line break | Set it again, on one line |
| `getaddrinfo ENOTFOUND …` | The host does not exist | Check the spelling of `host` |
| Authentication fails | Wrong user name, or the provider wants an app password | Set the secrets again; make an app password in the provider's security settings |
| A timeout or a TLS error | `port` and `tls` do not match the server | `993` with `true`, or `143` with `false` |

Writing the account file through chat restarts the server; setting a secret restarts Claw.

## Is the protected box built?

The server runs in Claw's `protected` box, a virtual machine. While it is being built (a few minutes after the block is installed or its step changes), calls say the box is still being built.

```sh
sudo claw abilities list                # the protected box and its state
sudo claw doctor                        # a failed build, with the recipe's last output
sudo claw abilities rebuild protected   # builds it again from its recipe and steps
```

Its state, with the account file, survives a rebuild. A protected ability whose box does not allow secrets is not loaded; `claw doctor` says so under `installed file`.

## The watch reports nothing

- It reports only mail that needs the owner. Newsletters, ads and notifications are left out on purpose.
- Its check reads the latest 15 messages every 15 minutes. Only when that list changed does a model look.
- An empty `/etc/claw/jobs/mail.yaml` means the owner switched it off. Delete the file and run `sudo claw install mail` to get it back.
- `/jobs` in chat lists the jobs and watches.
