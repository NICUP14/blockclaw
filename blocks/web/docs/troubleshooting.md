# When the browser does not work

## Contents

- Where to look
- Symptoms and what to do
- Logs inside the VM

## Where to look

```sh
sudo claw status                  # is the web box built, or still building?
sudo claw abilities info browser  # the ability and its state
sudo claw doctor                  # host and kernel health
journalctl -u claw                # the kernel's log
```

## Symptoms and what to do

| Symptom | Likely cause | What to do |
|---|---|---|
| "the web box is still being built" | First start or a rebuild in progress; the first build takes about six minutes | Wait; `/status` in chat shows it |
| The browser shows as degraded | Its server or the VM keeps failing the page-snapshot probe | Nothing at first: the supervisor keeps retrying with growing pauses, tells the owner once if it stays down, and again when it works. If it stays broken: `sudo claw abilities rebuild web` |
| A build that fails | A passing cause (the network was down), or a recipe that no longer builds | The supervisor retries the build by itself. After a fix: `sudo claw abilities rebuild web` |
| "instance no longer matches its box definition" | The instance was changed outside Claw (its type or network); an edit of `box.yaml` is rebuilt by itself | `sudo claw abilities rebuild web` |
| The remote view does not load | The forward is gone, or the VM is down or being rebuilt | `curl -sI http://127.0.0.1:6080/vnc.html` on the host; if that answers, forward again (`setup.md`, section 2; `sudo tailscale serve status` shows the forwards). If not, `sudo claw status`; `sudo claw doctor` shows whether the Incus project allows the proxy (`restricted.devices.proxy`) |
| A task stopped because `remote_view_link` is missing | The secret is not set | `setup.md`, section 2 |
| A task ended with "I stopped before …" and `login_<site>` | The login was refused: wrong target, switched off, a worker used it, or the classifier did not see the browser on that site or a request that needs it | `sudo claw secret list` shows the target; fix it with `sudo claw secret target login_<site> 'tool:browser.browser_type at:<domain>'`, or ask again in words that cover the sign-in |
| A site shows a block page or an endless captcha | The site blocks the browser | The agent tries another source and files a `tool-failure` issue; for a site that matters, the owner signs in once through the remote view |
| Logged out of every site | The box was rebuilt with `--reset-state`, which wipes the profile | Sign in again, or let the agent, with the logins set |
| A download is not where expected | Downloads land in `/home/claw/.claw/state/web/downloads` | The agent attaches it from there, or copies it into `share/web` or the task's `out/` |

## Logs inside the VM

The services inside the VM keep their own journal. From the host:

```sh
sudo -u claw env INCUS_CONF=/var/lib/claw/incus incus exec claw-web -- journalctl -u mcp-browser -n 50
```

The other services are `xvfb`, `openbox`, `x11vnc`, `novnc` and `searxng`. A frozen browser shows as a failing probe, and the supervisor restarts the browser's server, then the VM. A frozen display under a browser that still answers is not noticed by the probe: if the remote view shows a still picture, `sudo claw abilities rebuild web`.
