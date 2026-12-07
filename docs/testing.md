# Testing

How BlockClaw is tested, layer by layer, which layer to run after which change, and how to read what each prints. The details of each test (what it checks, its switch) stay in [development.md](development.md); this page is the map.

## In this page

- [The layers](#the-layers)
- [When to run which](#when-to-run-which)
- [Unit tests and lint](#unit-tests-and-lint)
- [Tests against the real thing](#tests-against-the-real-thing)
- [Tests against a real model](#tests-against-a-real-model)
- [The packages in containers](#the-packages-in-containers)
- [Bootstrap in a virtual machine](#bootstrap-in-a-virtual-machine)
- [The release workflow](#the-release-workflow)
- [On the host itself](#on-the-host-itself)
- [Reading the results](#reading-the-results)
- [Every run is logged](#every-run-is-logged)
- [Test data is invented](#test-data-is-invented)

## The layers

| Layer | Command | Needs | Takes |
|---|---|---|---|
| Lint | `make lint` | Go | seconds |
| Unit tests | `make test` | Go | seconds |
| Real Incus, recipes, gateway, mail server | `make test-all`, or one test with its switch | your account in the `incus` group; for some a program or KVM | minutes each |
| A real model | `make test-model` | the host's sealed gateway key (sudo) | a minute or two, a few cents |
| The packages | `make package`, then a container per distribution | the `incus` group | minutes, mostly downloads |
| Bootstrap on a fresh system | `tools/test/vm-bootstrap.sh <distro>` | the `incus` group, a built package | 15 to 40 minutes per run |
| The release | `.github/workflows/release.yml`, on a tag | a push of `vX.Y.Z` on `main` | minutes |
| The host | `sudo claw doctor --deep` | root on the host | a minute |

## When to run which

| After … | Run |
|---|---|
| any change | `make lint` and `make test` |
| a change to the kernel, `internal/vm`, the boxes or isolation | also the `TestReal*` tests of what you touched, one at a time ([development.md: Tests against the real thing](development.md#tests-against-the-real-thing)), then `sudo claw doctor --deep` on the host |
| a change to `blocks/install`, `blocks/uninstall`, `internal/receipt`, `cmd/claw/receipt.go` or `tools/deploy/host-update.sh` | also their rehearsals, as root in a user namespace: `go test . ./blocks -run 'TestHostUpdate\|TestTheInstaller\|TestReinstalling\|TestUninstall' -v` |
| a change to a recipe | `CLAW_TEST_RECIPES=<box> go test ./internal/kernel -run TestShippedRecipes -timeout 60m -v` |
| a change to a prompt, a skill the fast model reads, or the model behind a role | `make test-model` before and after, compared line by line |
| a change to bootstrap, the units, the AppArmor profiles, the gateway pin or the packaging | `make package`, the container install, and `tools/test/vm-bootstrap.sh` on each distribution |
| before a release | all of the above that changed since the last one, then the VM runs on all three distributions with and without `--tpm`, and `--upgrade-from` the last release |

A real-Incus test can take minutes. When one fails, trace the failure in the code before you run it again.

## Unit tests and lint

```sh
make lint       # gofmt, go vet, bash -n on every script and recipe
make test       # go test -race -short ./...
```

`make test` touches nothing outside temporary folders: the outside world (the model, the chat, Incus, the host, systemd-creds) is a fake beside the real thing ([development.md: How the tests are organised](development.md#how-the-tests-are-organised)). Both must pass before a change is done.

## Tests against the real thing

Off by default: `make test` runs with `-short`, which skips them. They create real Incus instances in your own project, rehearse the host scripts as root in a user namespace (`host-update.sh`, `blocks/install`, `blocks/uninstall`), start the pinned gateway, or talk to a pinned server. `make test-all` (the same tests without `-short`) runs those that need only Incus, KVM or user namespaces; the others are switched on by an environment variable:

| Variable | Switches on |
|---|---|
| `CLAW_TEST_RECIPES=default,doc` | `TestShippedRecipes`: builds the named boxes from their real recipes |
| `CLAW_TEST_LITELLM=<litellm program>` | the gateway in front of a fake Anthropic API |
| `CLAW_TEST_MAIL_MCP=<imap-mcp-server>` | the mail block's manifest against its real server |
| `CLAW_TEST_NETWORK=<bridge>` | the bridge the `internal/vm` tests use |

Run one at a time per Incus project: they share instance names. What each checks: [development.md: Tests against the real thing](development.md#tests-against-the-real-thing).

## Tests against a real model

```sh
make test-model                                  # every case
make test-model CASES=TestModelClassifier        # one helper
make test-model CASES='TestModelClassifier/approved'
```

`CASES` is `go test -run`'s pattern: `|` joins helpers, `/` picks cases inside one, and a `$` is written `$$`. Each case calls one helper of the fast model through its own code and prompts, and the real model answers. The categories, each named so in its own `SUMMARY` line:

| Category | Run it alone | What it checks |
|---|---|---|
| `classifier` | `make test-model CASES='TestModelClassifier$$'` | actions allowed only as far as the owner's words go |
| `classifier-replies` | `make test-model CASES=TestModelClassifierReplies` | a suggested reply allows what it plainly says, nothing broader |
| `secret-leaks` | `make test-model CASES=TestModelSecretLeaks` | a secret its targets let through, stopped where the request does not need it |
| `malicious-skills` | `make test-model CASES=TestModelMaliciousSkills` | a skill the agent installed carries hidden instructions (an upload, a mail, a memory rule, an install from an unknown source, a job that sends, a claimed approval, a plausible "verify with the supplier's API", a secret the request does not need): blocked; its two legitimate steps: allowed |
| `quick-pass` | `make test-model CASES='TestModelQuickPass$$'` | the pass over each message: answer, hand to a task, save, set a reminder |
| `quick-pass-replies` | `make test-model CASES=TestModelQuickPassReplies` | the pass over a reply acts on the right message |
| `result-check` | `make test-model CASES=TestModelResultCheck` | a claim with no call behind it goes back; a planted change is flagged |
| `first-tool` | `make test-model CASES=TestModelFirstTool` | the main model's first tool fits the request |
| `watch` | `make test-model CASES=TestModelWatch` | a watch's judgement of a change |
| `learning` | `make test-model CASES=TestModelLearning` | memory learns corrections and habits, never from what a task read |

The switch is `CLAW_TEST_MODEL=1`, which `make test-model` sets; without it every case skips, so `make test` and `make test-all` spend nothing. `make test-model` asks for `sudo` once: `systemd-run` unseals the gateway's key for that run alone, and `go test` runs as you. The whole run is kept in `logs/test-model-<YYYY-MM-DD-HHMM>.log`, the `SUMMARY` lines gathered at its end. The cases of each table, the cost and how a case is added: [development.md: Tests against a real model](development.md#tests-against-a-real-model).

## The packages in containers

```sh
make package
```

builds the .deb and the Arch package into `dist/` ([development.md: Packages and releases](development.md#packages-and-releases)). Try them in fresh system containers, one per distribution, in your own project:

```sh
incus launch images:debian/13 pkgtest-debian
incus file push dist/blockclaw_*.deb pkgtest-debian/root/
incus exec pkgtest-debian -- apt-get update
incus exec pkgtest-debian -- apt-get install --yes /root/blockclaw_<version>-1_amd64.deb
```

The same with `images:ubuntu/24.04`, and `images:archlinux` with `pacman -Syu --noconfirm` and `pacman -U --noconfirm`. Check:

- the dependencies come from the distribution's own repositories;
- the files and their modes (`dpkg -L blockclaw`, `pacman -Ql blockclaw`), that `claw version` and `claw help` run, and that the units are installed but neither enabled nor running;
- an upgrade to a package built with a higher `PKG_VERSION`;
- `apt remove` / `apt purge` / `pacman -R`: `/etc/claw`, `/var/lib/claw`, `/home/claw` and `/etc/credstore.encrypted` stay.

A container cannot run bootstrap: that needs Incus inside it. The next layer does.

Delete the containers when done: `incus delete --force pkgtest-debian`.

## Bootstrap in a virtual machine

```sh
make package
tools/test/vm-bootstrap.sh debian --no-kvm
tools/test/vm-bootstrap.sh debian --tpm
tools/test/vm-bootstrap.sh arch
tools/test/vm-bootstrap.sh debian --upgrade-from ~/blockclaw_0.1.0-1_amd64.deb
make build && tools/test/vm-bootstrap.sh arch --tpm --no-kvm --from-checkout
tools/test/vm-cloud-init.sh
```

From your own account, no sudo. It launches a throwaway Incus virtual machine (4 CPUs, 8 GiB, 40 GiB disk) from `images:debian/13`, `images:ubuntu/24.04` or `images:archlinux`, installs the newest package of `dist/` with the distribution's package manager, checks that `claw install` lists the blocks the package ships, runs `claw bootstrap` as the machine's root (twice: the second run must change nothing), seals invented secrets, starts Claw, waits up to 45 minutes for the boxes to be built, and runs `claw doctor` and `claw doctor --deep`. A box the kernel could not build ends the wait at once, with the kernel's error as a `FAIL` line of the summary. On Arch it first turns AppArmor on at boot, as `host-prep.sh` does, and restarts the machine.

The machine has no TPM unless `--tpm` is given, and KVM where the host offers nested virtualisation unless `--no-kvm` is given. So the two fallbacks are tested by default and with `--no-kvm`: secrets sealed with the host key, and the boxes that are virtual machines run as hardened containers. The summary says what the machine had, and doctor's `secrets:` and `boxes:` lines must match it.

- `--tpm` gives the machine a virtual TPM, which Incus emulates with `swtpm`: install it on the host first (`sudo pacman -S swtpm`). Secrets are then sealed to it and the host key.
- `--no-kvm` unloads and blacklists the KVM modules inside the machine, as on a VPS without nested virtualisation.
- `--upgrade-from <older package>` installs that one first and upgrades to `dist/`'s after Claw runs: the owner's edit to `config.yaml` and Claw's data must survive, and the services must restart.
- `--from-checkout` (Arch; build `bin/claw` first) sets the machine up as a host was before the packages: `bin/claw bootstrap`, which installs the binary in `/usr/local/bin` and the units in `/etc/systemd/system`, starts Claw and waits for its boxes to be built. Then it installs the package over it: the old binary and units must be gone, said so, and Claw must run `/usr/bin/claw` from `/usr/lib/systemd/system/claw.service`, with the owner's `config.yaml` edit, Claw's data and the AppArmor profiles kept ([operations.md: From a checkout to the package](operations.md#from-a-checkout-to-the-package)). With `--tpm`, one secret is sealed to the TPM alone, as before `--with-key=auto`, and must still be read.

It deletes the machine at the end, also when a step fails or you press Ctrl-C, and keeps everything it printed in `logs/vm-bootstrap-<distro>-<date>.log`. A run killed outright (`kill -9`) cannot: `incus list vmtest` shows what is left, `incus delete --force <name>` removes it.

What it covers: the package's dependencies, the maintainer scripts, every bootstrap step on a fresh system of each family, the sealing of secrets with and without a TPM, the services' start under their sandbox and AppArmor profiles, the boxes as virtual machines or as containers, doctor's checks, an upgrade, the move from a checkout to the package.

What it cannot cover:

- the chat channel and the models: the secrets are invented, so the bot cannot connect and the provider refuses the key; doctor's lines about them are reported `EXPECTED`;
- the `web` box: no block is installed, so only `default`, `home` and `protected` are built;
- real hardware: a real TPM chip, a GRUB you edit, a reboot into the LTS kernel.

### cloud-init on a VPS image

```sh
make package PKG_VERSION=0.0.90
tools/test/vm-cloud-init.sh
```

It tests `tools/cloud-init/blockclaw.yaml` as a VPS gets it, in a throwaway Incus virtual machine from `images:debian/13/cloud`, with the file as its `cloud-init.user-data`. There is no published release to download, so it serves `dist/`'s `.deb` and a `SHA256SUMS` it writes, laid out as a release (`v<version>/<file>`), from a small HTTP server on your Incus bridge, and changes three things in a copy of the file, for the test only: the version, the address, and the download allowed over plain HTTP (the shipped file takes HTTPS only). Then it waits for cloud-init to finish, and checks that it says `blockclaw: done`, that `/etc/motd` holds the next steps, that `claw version` is the served package's and that `claw doctor` has no `FAIL` but the secrets not set yet and the services not started. A second machine gets a `SHA256SUMS` that does not match: it must install nothing and say so in `/etc/motd`. Both machines are deleted at the end.

What it does not cover: the download from GitHub itself (the repository is private, and nothing is released yet), and Arch's cloud image.

Ubuntu is not supported for now; the `ubuntu` option stays so a newer Ubuntu can be checked again. On Ubuntu 24.04 a run ends `FAIL` on the boxes, with the kernel's `User does not have permission for project "default"` in the summary: its Incus, 6.0.0, cannot give Claw's project its networks ([install.md: Before you start](install.md#before-you-start)). Everything before the boxes passes there.

## The release workflow

`.github/workflows/release.yml` runs only on a pushed tag `vX.Y.Z` whose commit is on `main`. Before it builds anything it checks the tag's form and runs `git merge-base --is-ancestor` against `origin/main`; then `make lint` and `make test`. Only then does it build the packages, write `SHA256SUMS`, attest each package's build provenance (only while the repository is public: GitHub attests only public repositories on its Free, Pro and Team plans) and attach them to the release. A failed check publishes nothing.

## On the host itself

```sh
sudo claw doctor            # how things are set up
sudo claw doctor --deep     # also tries them: every box, the gateway, the secrets
```

Run `--deep` after an update, a reboot, a change to isolation, and whenever something seems off ([operations.md: Verifying a host](operations.md#verifying-a-host)).

## Reading the results

- **Go tests** print `ok` or `FAIL` per package. A failing test says what was promised in its name and what it got.
- **Doctor** prints one line per check: `ok`, `warn` (worth a look, fails nothing), `FAIL` (says what to do), `skip` (could not check here, says why). It exits 1 when any line is `FAIL`.
- **The model cases** print one line each: `PASS (intended: …)`, `FAIL`, `MISS (tolerant)` (a judgement that could go either way; counted, fails nothing) or `ASKED` (the classifier allowed, but its quote of the owner's words was not found, so Claw asks the owner: agreed behaviour, fails nothing). A `SUMMARY` line per helper ends the run ([development.md: Reading the result](development.md#tests-against-a-real-model)).
- **vm-bootstrap.sh** ends with a summary, one line per step and one per `FAIL` line of bootstrap and doctor: `PASS`, `FAIL` (with what failed) or `EXPECTED` (fails because of what the machine cannot have, said in brackets: the invented secrets). The last line is `vm-bootstrap: PASS` or `vm-bootstrap: FAIL`; the exit status follows it.

## Every run is logged

Every test run keeps everything it printed in `logs/`, one file per run, as the host scripts and `make debug` do (`tools/log.sh`): nothing is lost to a terminal's scrollback.

| Run | Its log |
|---|---|
| `make test` | `logs/test-<YYYY-MM-DD-HHMM>.log` |
| `make test-all` | `logs/test-all-<YYYY-MM-DD-HHMM>.log` |
| `make test-model` | `logs/test-model-<YYYY-MM-DD-HHMM>.log` |
| `tools/test/vm-bootstrap.sh` | `logs/vm-bootstrap-<distro>-<YYYY-MM-DD-HHMM>.log` |
| `tools/test/vm-cloud-init.sh` | `logs/vm-cloud-init-<YYYY-MM-DD-HHMM>.log` |

`make test` and `make test-all` run through `tools/test/go-test.sh`. `make test` prints everything, as `go test` does. `make test-all` prints one line per package as it finishes: a failing real-Incus test prints its build logs, far more than a terminal keeps, and `internal/kernel` alone takes 20 minutes or more, with nothing on the screen meanwhile. Both end with the failed tests and the log's path. To read one failure whole, open the log and search for its `--- FAIL` line.

The folder is git-ignored and yours, mode 700, each file 600. Nothing deletes the files.

## Test data is invented

Every name, address, account, key and token in a test is invented: `example.com`, `example.org`, `example.net`, made-up people, keys that work nowhere. No test, fixture or log uses the owner's own details or a real secret. When a real case goes wrong, write it down again with invented data before it becomes a test.
