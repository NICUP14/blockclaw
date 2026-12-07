# Installing BlockClaw

One route, from a bare machine to Claw answering you in Telegram, then the blocks you want. Every step ends with a check. Do not go on until it passes. Every step can be run again safely: each one looks at the current state first.

You end up with:

- **Claw**: the kernel, `claw`, as the service `claw`, with its modules (memory, reminders, jobs, library, issues, system); a sandbox for its shell (the `default` box); the `home` box, the one sandbox that may change its workspace `/home/claw/.claw`; and the `protected` box, a virtual machine (a hardened container where there is no KVM) for the servers that hold a password or token;
- **the model gateway**: LiteLLM, as the service `claw-litellm`, holding your Anthropic key;
- **the chat channel**: your Telegram bot;
- **blocks**, if you want them.

Plan an hour. Most of it is waiting for builds.

## In this page

- [Before you start](#before-you-start)
- [On a VPS](#on-a-vps)
- [1. Download and check the package](#1-download-and-check-the-package)
- [2. Install the package](#2-install-the-package)
- [3. Turn AppArmor and the TPM on](#3-turn-apparmor-and-the-tpm-on)
- [4. Bootstrap](#4-bootstrap)
- [5. Create the Telegram bot](#5-create-the-telegram-bot)
- [6. Give Claw its secrets](#6-give-claw-its-secrets)
- [7. Start, and tell Claw who you are](#7-start-and-tell-claw-who-you-are)
- [8. Add blocks](#8-add-blocks)
- [After a week: AppArmor from complain to enforce](#after-a-week-apparmor-from-complain-to-enforce)
- [When a step fails](#when-a-step-fails)
- [Where next](#where-next)

## Before you start

You need:

- **A dedicated x86-64 machine**, or a VPS ([On a VPS](#on-a-vps)). Two things are recommended, not required:
  - **a TPM 2.0 chip.** Secrets are sealed to it and to the machine's host key. Without one they are sealed with the host key alone, which root on the machine (and a VPS provider) could decrypt ([security.md: Where secrets are sealed](security.md#where-secrets-are-sealed));
  - **KVM**, for the boxes that are virtual machines (`protected`, and `web` if you add it). Without it they run as hardened containers, which share the host's kernel: a kernel exploit inside one could reach the host ([security.md: Known limits](security.md#known-limits)).
- **One of these systems:** CachyOS or another Arch-based system (built and tested on CachyOS), or Debian 13 or later, with systemd 254 or later (bootstrap refuses an older one, and any other system). The LTS kernel is recommended, not required.
  - **Ubuntu is not supported for now.** Ubuntu 24.04's Incus (6.0.0) does not let Claw's restricted project use the networks bootstrap gives it, so no box can be built (the kernel logs `Failed loading network "incusbr-<uid>": User does not have permission for project "default"`). Use Debian 13 or an Arch-based system.
- **An Anthropic API key**, and a **Telegram** account.

To build BlockClaw from the repository instead, as a developer does, see [development.md: The developer route](development.md#the-developer-route-from-a-checkout).

## On a VPS

The same route works on a VPS with Debian 13 or an Arch-based image. What usually differs, and what it means:

- **No KVM** (no nested virtualisation): the `protected` and `web` boxes run as hardened containers. `sudo claw doctor` says `warn  boxes: containers (no KVM): a kernel exploit inside a box could reach the host`.
- **No TPM**, unless the provider offers a virtual one: secrets are sealed with the host key. Doctor says `warn  secrets: sealed with the host key: root on this machine (and a VPS provider) could decrypt them`. The provider can read the machine's disk and memory in any case.
- **Often no say over the bootloader**, so step 3 may not be possible. On Debian AppArmor is on anyway. On Arch without the kernel parameter Claw runs without its AppArmor profiles (systemd's sandbox still applies), and doctor warns.
- **Size**, as a guide: 4 CPUs, 8 GiB of memory and 40 GiB of disk hold Claw, the gateway's build and the three boxes it starts with; the `web` block wants 2 more CPUs, 4 GiB and 20 GiB for its box. Less works more slowly, or for fewer boxes.
- The `web` block's **remote view** (noVNC on `127.0.0.1:6080`, reached through a tunnel of yours) is work in progress and has not been tested on a VPS.

**On the first boot.** [tools/cloud-init/blockclaw.yaml](../tools/cloud-init/blockclaw.yaml) does steps 1, 2 and 4 when the server is created: paste it as the server's user data (cloud-init) after setting the release's version and address at its top. It downloads the package and `SHA256SUMS`, installs nothing whose checksum does not match, installs the package and runs `claw bootstrap`. Log in when it is done (`/var/log/cloud-init-output.log` ends with `blockclaw: done`): `/etc/motd` repeats the next steps, from [step 5](#5-create-the-telegram-bot) on. It checks the checksum, not the attestation: once the repository is public, run step 1's `gh attestation verify` on the package it left in `/run/blockclaw-first-boot/download` if you want that too.

- Never put a secret in cloud-init or a provider's form: it stays readable there and on the server. Secrets are set on the server, in step 6.
- While the repository is private, its release files cannot be fetched without a token, which does not belong in the file either: serve the two files from a place of your own and give that address.
- Tested with the Debian 13 cloud image in an Incus virtual machine, with the files served from the test's own machine ([testing.md: cloud-init on a VPS image](testing.md#cloud-init-on-a-vps-image)); not yet against a published release, and not on Arch.

## 1. Download and check the package

Download the package for your system and `SHA256SUMS` into one folder, then check the package:

```sh
gh release download v<version> -R <owner>/blockclaw -p 'blockclaw_<version>-1_amd64.deb' -p SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
```

`<owner>/blockclaw` is the repository, as in its address on GitHub. On Arch the package is `blockclaw-<version>-1-x86_64.pkg.tar.zst`. `gh` is GitHub's command line (`sudo apt install gh`, `sudo pacman -S github-cli`); it asks you to log in once with `gh auth login`. It downloads from a private repository you have access to as well as from a public one.

Every release is built by GitHub Actions from a version tag on `main`, and nowhere else. Once the repository is public, each release also carries a build provenance attestation; check it too:

```sh
gh attestation verify blockclaw_<version>-1_amd64.deb --repo <owner>/blockclaw
```

**Check:**

- `sha256sum` prints `<file>: OK`.
- `gh attestation verify`, where there is an attestation, ends with `✓ Verification succeeded!` and names the workflow `.github/workflows/release.yml` and the tag. Anything else: do not install the file.

## 2. Install the package

Debian:

```sh
sudo apt install ./blockclaw_<version>-1_amd64.deb
```

Arch:

```sh
sudo pacman -U blockclaw-<version>-1-x86_64.pkg.tar.zst
```

The package manager installs what BlockClaw needs from your distribution: Incus, QEMU and its firmware with virtiofsd, AppArmor and its tools, acl, nftables, dnsmasq, Python with venv, ca-certificates, the TPM 2.0 libraries systemd seals with, and systemd 254 or later. The package holds:

- `/usr/bin/claw`, the kernel;
- the units `claw`, `claw-litellm` and `claw-offline-net` in `/usr/lib/systemd/system`;
- the AppArmor profiles `/etc/apparmor.d/claw` and `/etc/apparmor.d/claw-litellm`;
- in `/usr/share/blockclaw`: the shipped configuration, prompts, skills, jobs and boxes, the blocks, and this documentation.

It starts nothing and makes no user. It ends with `BlockClaw is installed. Next: sudo claw bootstrap`.

**Check:**

```sh
claw version                        # the version you downloaded
systemctl is-enabled claw           # disabled: nothing runs before bootstrap
```

## 3. Turn AppArmor and the TPM on

Both are recommended, neither is required: without AppArmor Claw runs without its profiles, without a TPM secrets are sealed with the host key, and doctor warns about each. Do what your machine allows; on a VPS that is often nothing ([On a VPS](#on-a-vps)).

On Debian AppArmor is on already. On Arch the kernel needs a parameter at boot. With GRUB:

```sh
sudo /usr/share/blockclaw/tools/deploy/host-prep.sh
```

Run it with `sudo` from your own account, not from a root shell. It:

- adds `lsm=landlock,lockdown,yama,integrity,apparmor,bpf` to the kernel command line in `/etc/default/grub`, unless AppArmor is on already, makes the CachyOS LTS kernel the default entry (`GRUB_TOP_LEVEL`) where it is installed (`sudo pacman -S linux-cachyos-lts`; without it the default kernel stays), and regenerates `/boot/grub/grub.cfg`. The first run keeps the originals as `/etc/default/grub.pre-claw` and `/boot/grub/grub.cfg.pre-claw`. Without GRUB it changes no bootloader and says so: see [Without GRUB](#without-grub);
- enables `apparmor.service` and installs a self-test profile, `claw-preflight`.

If it stops with `GRUB_CMDLINE_LINUX_DEFAULT already has a different lsm= entry`, your kernel line already names its security modules. Add `apparmor` to that `lsm=` list by hand in `/etc/default/grub`, then run the script again.

Then **reboot**. If the machine has a TPM, open the firmware setup on the way up and enable it. It is usually under Security, named TPM, TPM 2.0 or Security Chip.

**Check** after the reboot, logged in as yourself:

```sh
cat /sys/kernel/security/lsm     # lists apparmor, where it could be turned on
aa-enabled                       # Yes, likewise
ls /dev/tpmrm0                   # exists, where the machine has a TPM
```

**Optional check** on Arch that AppArmor really denies, then remove the self-test profile:

```sh
aa-exec -p claw-preflight -- cat /etc/os-release                    # prints the file
aa-exec -p claw-preflight -- cat /etc/hostname                      # Permission denied
sudo /usr/share/blockclaw/tools/deploy/host-prep.sh --cleanup       # removes claw-preflight
```

### Without GRUB

Without GRUB `host-prep.sh` leaves the bootloader alone. With another bootloader that is yours to change, do its part by hand:

1. Add `lsm=landlock,lockdown,yama,integrity,apparmor,bpf` to the kernel command line of the kernel's entry.
2. Make that entry the default.
3. Run `sudo systemctl enable apparmor.service`, then reboot and enable the TPM as above.

This route has not been tested; the checks above still apply.

## 4. Bootstrap

```sh
sudo claw bootstrap
```

It sets up:

- the `claw` user, the folders and the configuration in `/etc/claw`, copied from what the package ships (a file already there is kept);
- the pinned model gateway, built here from binary wheels with every hash checked, and its key;
- the AppArmor profiles, loaded (where AppArmor is off, put in place for the boot that has it);
- Incus (its sockets, root's id range and, the first time, `incus admin init --minimal`: a storage pool and the bridge `incusbr0`), Claw's Incus project, the offline network and the firewall for its bridges (if ufw is active);
- the service units, enabled but not started.

It prints one line per step, then a doctor report: its problems first, under `Problems:`, then every check. It ends with a count of the checks, such as `38 OK · 2 warnings · 3 FAIL`.

**Check:**

- Every step says `ok` or `changed`, none `FAIL`. A `FAIL` line says what is wrong: fix that and run bootstrap again. `warn  AppArmor is active` is expected where AppArmor is off (step 3).
- The doctor report says what secrets are sealed to and what the boxes run as: `ok  secrets: sealed to the TPM` or `warn  secrets: sealed with the host key: …`, and `ok  boxes: virtual machines` or `warn  boxes: containers (no KVM): …`. A `warn` there is what the machine allows ([Before you start](#before-you-start)).
- Run `sudo claw bootstrap` once more: now every step says `ok`.
- The doctor report still has `FAIL` lines, and these are expected until step 7:
  - `secret anthropic_api_key: not set` and `secret telegram_bot_token: not set` (step 6);
  - `service: claw.service is enabled but not running`, and the same for `claw-litellm.service` (step 7).
- `warn … in complain mode` for each AppArmor profile is expected too: profiles start in complain mode ([After a week](#after-a-week-apparmor-from-complain-to-enforce)).

Any other `FAIL` line says what to do. Fix it before you go on.

## 5. Create the Telegram bot

1. In Telegram, talk to **@BotFather**: send `/newbot` and pick a name. It gives you the bot's **token**. Keep the chat open for step 6.
2. Create a **group**, turn on **Topics** in its settings, and add the bot as an **administrator** with at least **Manage Topics**.
   - It needs that to see your messages and reactions there, to open topics, and to keep posting in a topic that was closed. Without it, a post meant for a topic Claw may not post in goes to the home chat, headed by the topic's name.
   - Claw opens a topic for each kind of message that recurs (reminders, job reports, its own issues), and each topic you open is a chat of its own.

Claw answers you wherever you write to it: in your direct chat with the bot, or in a group the bot is in. The group with topics is the better home: without topics, every post lands in one chat.

## 6. Give Claw its secrets

```sh
sudo claw secret set anthropic_api_key --target gateway
sudo claw secret set telegram_bot_token --target channel:telegram
```

Each prompts `Value for …` without showing what you type, and seals the value to this machine, together with its target: the only place it is ever filled in ([security.md: Targets](security.md#targets)). It says what it sealed to: `to this machine's TPM`, or `with this machine's host key` where there is no TPM systemd can use. Paste a secret nowhere else: no file, no chat, no cloud-init.

You never type the third secret, `litellm_key`, the key between Claw and its gateway. Bootstrap made it.

A sealed secret lives on this machine only: with a TPM it is bound to the chip and the host key, without one to the host key, `/var/lib/systemd/credential.secret`. A backup of it does not restore anywhere else, nor here after the TPM is reset or the host key is lost: if the machine is damaged or replaced, its TPM cleared or its disk rebuilt, you set every secret again. Keep the original values somewhere safe of your own, such as a password manager.

**Check:**

```sh
sudo claw secret list
```

It shows these three lines, then their count:

```
anthropic_api_key (secret): gateway
litellm_key (secret): gateway. the key Claw and its model gateway share
telegram_bot_token (secret): channel:telegram
3 secrets
```

## 7. Start, and tell Claw who you are

Claw listens only to the Telegram user ids under `owner_ids` in `/etc/claw/config.yaml`, in any chat the bot is in. The shipped file has a placeholder there, `123456789`. Replace it with your own id.

The simplest way to learn your id: start Claw, write to it, and read its log. It logs the sender of every message it drops.

```sh
sudo systemctl start claw
```

Write anything to the bot, in its direct chat or in the group. Then:

```sh
journalctl -u claw -o cat | grep "dropped an update"    # sender_id=<your id>
sudoedit /etc/claw/config.yaml                          # under channels.telegram: owner_ids: [<your id>]
sudo systemctl restart claw
```

`sudo claw doctor` checks that `owner_ids` holds Telegram user ids, but cannot know whether one is yours: a wrong id passes it, and Claw simply stays silent. If it does not answer below, look for `dropped an update` in the log again.

**Check:**

```sh
sudo claw doctor                   # no FAIL lines; the warn lines about complain mode stay
systemctl status claw claw-litellm  # both active (running)
```

Then write "hello" to the bot. It answers.

The first start also builds the `default` box, the shell's sandbox, the `home` box and the `protected` box (a virtual machine, or a hardened container without KVM) in the background. That takes about five minutes. `sudo claw status` lists every box, such as `- default: being built since Dec 4 10:12`, until each says `ready`.

BlockClaw is installed. Everything from here on is optional.

## 8. Add blocks

A block is a folder in `/usr/share/blockclaw/blocks` that gives Claw new abilities (tools and everything they need), or skills and jobs, kept apart from the kernel. `sudo claw install` lists them. Pick the ones you want; each page says what it installs, how long its first build takes and what to set up after:

| Block | What it adds | Install |
|---|---|---|
| [web](../blocks/web/README.md) | A real browser with a remote view, and a search engine of its own | `sudo claw install web` |
| [cad](../blocks/cad/README.md) | Technical drawing: DWG, DXF and PDF | `sudo claw install cad` |
| [doc](../blocks/doc/README.md) | PDF and document work: convert, fill, merge, OCR; Word, Excel and PowerPoint files | `sudo claw install doc` |
| [mail](../blocks/mail/README.md) | Your mailbox over IMAP: reading and drafts, never sending | `sudo claw install mail` |
| [aggregator](../blocks/aggregator/README.md) | News from feeds, sites and searches, scored against your topics | `sudo claw install aggregator` |
| [extras](../blocks/extras/README.md) | Nice to have: a weekly Discoveries report of tools worth installing for your work, and suggestions of skills for requests that keep coming back | `sudo claw install extras` |

The installer prints one line per part, `changed` or `ok`, and keeps what it printed in `/var/log/blockclaw`. A block that needs secrets (`mail`) asks for them: `secret   Requested <name> …`. Set them, after its page's first steps:

```sh
sudo claw secret setup      # each secret asked for: who asked, where it goes, what it is; type it, or Enter to skip
```

 `sudo claw uninstall <name>` removes a block again ([operations.md: Remove a block](operations.md#remove-a-block)).

**Check:**

```sh
sudo claw abilities list    # lists its abilities and skills
sudo claw status            # "- <name>: being built since …" until "- <name>: ready"
```

Then ask in chat for something that needs it, or "How do I set up <name>?": each block brings its own guide, and Claw answers from it with the commands to run on the host.

Message Claw: "What can you do?" It answers from what is installed. Try a watch: "tell me when the invoice from Northwind arrives".

## After a week: AppArmor from complain to enforce

The AppArmor profiles start in complain mode: they log what they would deny, and deny nothing. After a week of normal use, review the log and switch them to enforce, as [operations.md: AppArmor](operations.md#apparmor-from-complain-to-enforce) describes.

## When a step fails

Each failing line says what to do. `sudo claw doctor` checks everything again without changing anything. Where to look next, by part: [operations.md: Troubleshooting](operations.md#troubleshooting).

## Where next

- [using.md](using.md): talking to Claw day to day.
- [operations.md](operations.md): the commands on the host, configuration, secrets, updating to a new version, backups and troubleshooting.
- To update to a new version later: download and check the new package as in step 1, and install it as in step 2 ([operations.md: Updating](operations.md#updating)).
- [abilities.md](abilities.md): installing, updating and removing abilities, skills and plugins.
- [writing-blocks.md](writing-blocks.md): how a block is built, if you want to write one.
- [security.md](security.md): what Claw may do on its own, and why something was blocked.
