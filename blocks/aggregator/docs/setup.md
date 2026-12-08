# Setting up the aggregator

Every host step here is the owner's, from the repository. The rest is done in chat.

## Contents

- 1. Install the block
- 2. Topics and sources, in chat
- 3. News jobs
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

From then on, every 30 minutes (by default: see [Settings](#4-settings)) Miniflux reads the feeds and the scorer scores what came in; the news jobs you ask for report the new stories that matter on their topics.

## 3. News jobs

The block ships no job: news comes by topic, from the jobs you ask Claw for ("every hour, tell me the road project news"). Claw makes each one as the `aggregate` skill says: a job of its own on one topic (or all of them), `mode: read`, its runs on the `fast` model, in a chat named after it, a few minutes after a scorer run. Its check, without a model, calls `aggregator.check` with `since: "$last-check"` and the topic: the jobs module fills `$last-check` in from the link `[last-check](…)` in the job's notebook, so the check lists only the stories that came, or gained a source, since; when nothing did, its answer is the same as last time and no model looks. A run posts what matters, one line per story by its headline, or stays quiet, and writes into its notebook the time of the newest story the check gave, for the next check; a run that fails writes none, so the next reads from the same place. A check whose news the jobs module's quick judge settles by itself, without a run, writes nothing: the next check lists those stories again with any newer, and the judge, shown the check before, does not tell them twice. Right after making a job, Claw starts it once to write the first `[last-check](…)`, the time it was made. No job reads a digest, so a digest you ask for still shows you everything new. To see the strongest stories from long ago, ask Claw for them: its `check` without a time and with a higher `min_score` lists every relevant story kept that scores at least that much.

To see, change or stop one, ask Claw: `jobs` lists them, and a job Claw made is Claw's to change or delete when you ask.

## 4. Settings

Every number of the aggregator is in one file, the server's own, in the box's state: `/home/claw/.claw/state/aggregator/config.yaml`. How often it scores, reads sites and polls feeds; how gently it treats sites; the scoring thresholds and how many of your verdicts a topic learns from (`topic_examples`); how long it keeps items; how much one run does; how long a video it transcribes. The build writes it with the defaults, every line commented, when it is missing, and keeps it at every rebuild after that: a setting a later version adds is not in yours and keeps its default until you add its line.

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

After changing `score_every_minutes`, keep each news job's `schedule` a few minutes after one of the scorer's runs ([3. News jobs](#3-news-jobs)). At 30 or 60 minutes, `"5 * * * *"` already is.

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
