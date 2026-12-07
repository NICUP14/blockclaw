# Setting up the aggregator

Every host step here is the owner's, from the repository. The rest is done in chat.

## Contents

- 1. Install the block
- 2. Topics and sources, in chat
- 3. The News job
- 4. Settings
- Starting over
- Removing it

## 1. Install the block

```sh
sudo claw install aggregator
```

This installs the box's files into `/etc/claw/boxes/aggregator` (its recipe, and the server's code in `src/`), the skills `aggregate` and `aggregator-guide` (with these documents in its `docs/`) into `/etc/claw/skills`, and the job `aggregator` into `/etc/claw/jobs`. The kernel builds the container by itself, in about five minutes (it downloads Miniflux, the Python packages and two models, about 1.5 GB, and runs the server's tests).

```sh
sudo claw status           # shows the box being built, then ready
sudo claw abilities list   # lists the aggregator ability
```

At its first build the box makes Miniflux's admin and the server's key to it, inside the box, in `state/aggregator/miniflux/`. Both are protected: nothing in the box can change them. The owner sets no secret.

## 2. Topics and sources, in chat

Nothing ships followed. The owner tells Claw what they care about; Claw sets the topics (`set_topics`), proposes sources as replies, and follows the ones the owner picks (`add_feed`, `add_site`, `watch_query`, `import_opml`). The `aggregate` skill says how.

An export from another feed reader is an OPML file: the owner sends it in chat with a word on what to do (a file alone makes Claw ask), and Claw imports it in one call. A list of addresses in a message is imported the same way. Claw names each feed by its title and address, and does not follow a site twice: `add_site` refuses a site whose feed is already followed.

From then on, every 30 minutes (by default: see [Settings](#4-settings)) Miniflux reads the feeds and the scorer scores what came in; every hour the News job reports the new stories that matter.

## 3. The News job

`/etc/claw/jobs/aggregator.yaml`, root's. Every hour at :05, five minutes after the scorer's run at :00, it runs `aggregator.check` without a model: one line per relevant story no digest has shown, with its headline, topic, score and number of sources. A story stays in that list until a digest shows it, it is marked seen or called not relevant, or two days pass without a new item; the job reads no digest, so the list holds the last two days' unshown stories. When the list is the same as last time, nothing more happens. When a story was added, the `fast` model reads the new lines and either posts what matters in the **News** chat, one line per story by its headline, or stays quiet; only when it cannot tell from the lines does a full run of the job follow. Its schedule is not one of the aggregator's settings: the job is Claw's, and the owner changes it there, without a rebuild. To change when it runs or what it reports:

```sh
sudoedit /etc/claw/jobs/aggregator.yaml
```

To switch it off, keeping everything else:

```sh
sudo install -m 644 /dev/null /etc/claw/jobs/aggregator.yaml
```

Installing the block again keeps a job the owner changed or emptied. To take the block's version again: `sudo rm /etc/claw/jobs/aggregator.yaml`, then `sudo claw install aggregator`.

## 4. Settings

Every number of the aggregator is in one file, the server's own, in the box's state: `/home/claw/.claw/state/aggregator/config.yaml`. How often it scores, reads sites and polls feeds; how gently it treats sites; the scoring thresholds; how long it keeps items; how much one run does; how long a video it transcribes. The build writes it with the defaults, every line commented, when it is missing, and keeps it at every rebuild after that.

It decides how often and how hard the aggregator reads the sites, so it is protected configuration: nothing in the box can change it, not the server, not a tool call. Only the owner changes it, in chat:

1. Ask Claw, for example "score the news every hour" or "be gentler with example.com: ten seconds between requests".
2. Claw reads the file (`aggregator.config`), changes the line and writes the whole file back. It always asks you first, quoting the file.
3. Your yes writes it. Nothing else does.

A change applies within five minutes, without a rebuild:

| Setting | How it applies |
|---|---|
| `score_every_minutes` | The scorer's timer ticks every 5 minutes; the scorer runs at the first tick of each period, on the clock (every 30 minutes: :00 and :30) |
| `site_every_minutes` | Sites and standing searches are read at the first scorer run once they are due |
| `feeds_every_minutes`, `feeds_per_site`, `feeds_at_once` | Miniflux reads them only at its start; it is restarted as soon as the file changes |
| Everything else | The server and the scorer read the file again whenever it changed |

After changing `score_every_minutes`, keep the News job's `schedule` a few minutes after one of the scorer's runs ([3. The News job](#3-the-news-job)). At 30 or 60 minutes, its `"5 * * * *"` already is.

A setting left out keeps its default. A value that is not a number, or out of its range, keeps its default too, and so does every setting when the file is not valid YAML; `aggregator.config` lists each problem, and `aggregator.feeds` says there are some. To go back to the defaults, ask Claw: `aggregator.config` lists every setting that differs from its default, with the default.

## Starting over

```sh
sudo claw abilities rebuild aggregator                # the container again from its recipe; feeds, topics, settings and scores kept
sudo claw abilities rebuild aggregator --reset-state  # ...and wipe its state: every feed, topic, score, the settings, the database and the key
```

After `--reset-state` the build makes a new admin and key and writes the default settings, and the owner sets topics and sources again in chat.

## Removing it

Only the owner removes it, on the host, as root; `claw abilities remove` refuses what a block installed.

```sh
sudo claw uninstall aggregator --dry-run    # what it would remove and keep
sudo claw uninstall aggregator              # everything blocks/install placed; its data stays
sudo claw uninstall aggregator --purge      # also feeds, topics, scores, settings, the key: /home/claw/.claw/state/aggregator and share/aggregator
```

Claw deletes its container by itself within seconds. If `sudo claw abilities list` still shows abilities in the `aggregator` box, the agent installed them there: remove each with `sudo claw abilities remove <name>` first, or the box stays.
