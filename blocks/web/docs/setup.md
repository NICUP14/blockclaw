# Setting up the web block

Every step here is the owner's, on the host, from the repository.

## Contents

- 1. Install the block
- 2. The remote view
- 3. Logins for sites
- Starting over
- Removing it

## 1. Install the block

```sh
sudo claw install web
```

This installs the box's files into `/etc/claw/boxes/web` and the skills `browse` and `web-guide` into `/etc/claw/skills`. The kernel builds the VM by itself, in about six minutes.

```sh
sudo claw status           # shows the box being built, then ready
sudo claw abilities list   # lists the browser ability
```

Then ask in chat for something that needs a web page.

## 2. The remote view

The browser's screen is served by noVNC on port 6080 of the `web` VM, and the box exposes that port: Claw offers it on the host at `127.0.0.1:6080`, the same address after every rebuild. Only the host can reach it. To see it from a phone or laptop, forward that local port over Tailscale, once. This needs Tailscale running on the host and on the device.

**Forward the port.** The syntax has changed between Tailscale versions, so check `tailscale serve --help` first:

```sh
sudo tailscale serve --bg --tcp 6080 tcp://127.0.0.1:6080
```

A rebuild of `web` keeps the address, so the forward keeps working.

**Give Claw the link**, as a secret it may put into a message to the owner:

```sh
sudo claw secret set remote_view_link --target owner --about "the browser's remote view"
```

When it asks for the value, type `http://<this machine's Tailscale name>:6080/vnc.html`.

The target `owner` means: fill it in only in a message to the owner's chat. The agent writes the placeholder `${secret:remote_view_link}` and never sees the link, so no task can change it or send it elsewhere. While it is not set, a task that needs the owner at the browser stops, and its report says how to set it.

The view has no password of its own. Anyone who can open the forwarded port can use the browser, with its logins. Keep it inside the tailnet.

## 3. Logins for sites

To let the agent sign in to a site itself, set a login for that site only:

```sh
sudo claw secret set login_<site> --login --target 'tool:browser.browser_type at:<the site's domain>' --about "<what it is>"
```

For example:

```sh
sudo claw secret set login_bank --login --target 'tool:browser.browser_type at:bank.example' --about "the bank's web banking"
```

It asks for the user name, then the password, without showing them.

- `tool:browser.browser_type` means: only in the arguments of the browser's typing tool.
- `at:bank.example` is one short line in the owner's words, usually the domain. Claw never matches it as text. The classifier is shown it with the task's last browser calls, and allows the login only when they show the browser on that site and the owner's request needs it.
- The agent types `${secret:login_bank.user}` and `${secret:login_bank.password}`; Claw fills them in as the call leaves.

To see, change or switch off a login:

```sh
sudo claw secret list
sudo claw secret target login_bank 'tool:browser.browser_type at:bank.example'
sudo claw secret disable login_bank
```

A site with no login: the agent asks the owner to sign in through the remote view instead. The session then stays in the browser's profile.

## Starting over

```sh
sudo claw abilities rebuild web                # the VM again from its recipe; logins kept
sudo claw abilities rebuild web --reset-state  # ...and wipe its state: every login and cookie, its downloads
```

The remote view keeps its address, so its forward keeps working after either.

## Removing it

Only the owner removes it, on the host, as root; `claw abilities remove` refuses what a block installed.

```sh
sudo claw uninstall web --dry-run    # what it would remove and keep
sudo claw uninstall web              # everything blocks/install placed; its data stays
sudo claw uninstall web --purge      # also the profile with every login, downloads, shared files: /home/claw/.claw/state/web and share/web
```

Claw deletes its VM by itself within seconds. If `sudo claw abilities list` still shows abilities in the `web` box, the agent installed them there: remove each with `sudo claw abilities remove <name>` first, or the box stays.

Then remove its secrets: `sudo claw secret remove remote_view_link`, and each `login_<site>` for the browser (`sudo claw secret list` shows them). Last, stop forwarding the port: `sudo tailscale serve status` shows it, and `tailscale serve --help` says how to turn it off in the installed version.
