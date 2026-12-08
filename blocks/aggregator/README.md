# aggregator

News that matters to you, gathered from feeds, sites without feeds and standing searches, scored against your topics without a language model, grouped into stories and reported by the news jobs you ask Claw for, one per topic. It also searches the news on demand and turns any web page or YouTube video into text.

## What it installs

| Part | Where |
|---|---|
| The box `aggregator`, an online container: Miniflux and its PostgreSQL, a SearXNG of its own, the aggregator's MCP server and its scorer, two models | `/etc/claw/boxes/aggregator`, from `box/` |
| The server's code and tests, copied into the container at each build | `box/src/` |
| The skills `aggregate` (using it) and `aggregator-guide` (its help, with [docs/](docs/) in it) | `/etc/claw/skills/` |
| No job: ask Claw for a news job on a topic; its check costs nothing, and a model looks only when a story came, or gained a source, since its last check | the jobs module, as any job Claw makes |
| Its settings, every number it works by (timings, manners on the web, thresholds, retention, limits), written with the defaults at its first build; protected, changed by the owner in chat | `config.yaml` in the box's state |

It holds none of your secrets. Everything it runs is pinned: Miniflux by version and SHA-256, SearXNG by commit, the Python packages by hash (`box/src/requirements.txt`), the two models by revision and checksum.

## Install

```sh
sudo claw install aggregator
sudo claw status        # "- aggregator: being built since …" until "- aggregator: ready"
```

The first build takes about five minutes on a laptop and downloads about 1.5 GB; it runs the server's tests, and a build whose tests fail does not finish.

## Set it up

In chat. Nothing is followed until you say what you care about: tell Claw your topics, and it proposes feeds, sites and searches for them as replies; it follows the ones you pick. An OPML export from another reader can be sent in chat. Then ask for news on a topic to come by itself ("every hour, tell me the road project news"): Claw makes a job for it, which posts the new stories that matter in a chat of its own. Details: [docs/setup.md](docs/setup.md).

To change how often it reads or scores, how gently it treats sites, its thresholds or its limits, ask Claw: it quotes the changed settings file and your yes writes it. It applies within five minutes, without a rebuild ([docs/setup.md: 4. Settings](docs/setup.md#4-settings)). A news job's schedule is in the job: ask Claw to change it.

## Update

After a change to this folder (a pin in `box/recipe.sh`, a file in `box/src/`):

```sh
sudo claw install aggregator
```

Claw builds the container again by itself; feeds, topics, settings, scores and the Miniflux key are kept. A change of a setting needs none of this.

## Remove

```sh
sudo claw uninstall aggregator --dry-run    # what it would remove and keep
sudo claw uninstall aggregator              # everything blocks/install placed; its data stays
sudo claw uninstall aggregator --purge      # also feeds, topics, scores, settings, the key: /home/claw/.claw/state/aggregator and share/aggregator
```

Claw deletes its container by itself within seconds. If `sudo claw abilities list` still shows abilities in the `aggregator` box, the agent installed them there: remove each with `sudo claw abilities remove <name>` first, or the box stays.

When something fails: [docs/troubleshooting.md](docs/troubleshooting.md).
