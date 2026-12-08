# When the aggregator does not work

## Contents

- Where to look
- Symptoms and what to do
- Logs inside the container

## Where to look

```sh
sudo claw status                     # is the aggregator box built, or still building?
sudo claw abilities info aggregator  # the ability and its state
sudo claw doctor                     # host and kernel health
journalctl -u claw                   # the kernel's log
```

In chat, `aggregator.feeds` shows each source's last read, errors and items a week, and says when config.yaml has problems; `aggregator.check` says when the scorer has missed four runs (two hours by default); `aggregator.config` shows the settings in force and what is wrong with the file.

## Symptoms and what to do

| Symptom | Likely cause | What to do |
|---|---|---|
| "the aggregator box is still being built" | First start or a rebuild; the first build takes about five minutes | Wait; `/status` in chat shows it |
| The ability shows as degraded | The server or Miniflux keeps failing the `feeds` probe | Nothing at first: the supervisor restarts the server, then the container, retrying with growing pauses. If it stays broken: `sudo claw abilities rebuild aggregator` |
| A build that fails | A passing cause (the network, a download), or a pin that no longer builds | The supervisor retries by itself. After a fix: `sudo claw abilities rebuild aggregator` |
| "the Miniflux key … cannot be read" or "Miniflux refused the key" | The state was changed outside the box, or the database was lost | `sudo claw abilities rebuild aggregator`: the build checks the key and makes a new one when Miniflux no longer takes it |
| "Miniflux does not answer" | Miniflux or its PostgreSQL is restarting | Try again in a minute; see the logs below if it lasts |
| Nothing is ever reported | No topics, no sources, or every score below `notable` (0.45 by default) | `aggregator.topics` and `aggregator.feeds` in chat; describe the topic better or add keywords; `feedback` with `relevant` on good items |
| Too much is reported | Topics too broad, or a noisy source | Narrow the description, lower the topic's weight, `feedback` with `not_relevant` or `never_this_source` |
| A feed shows an error | The site moved its feed, or refuses readers | Replace it: `add_feed` with the site's address finds its current feed; or `add_site` |
| `add_site` says the site is already followed | A feed of the same site is followed already (the answer names it) | Nothing: the site is covered. To replace that feed, `remove_feed` it by its address first |
| `add_site` or `fetch` says robots.txt does not allow it | The site forbids automated reading of that page | Use another source; the aggregator does not get round it |
| A site answers 403 or 429 | It blocks or rate-limits readers | It is left alone for the time it asks; use another source |
| `query` says GDELT was not reached | GDELT answers at most one request every five seconds per address, and refuses busy addresses with HTTP 429 | Nothing: SearXNG and the collected items still answer; GDELT is asked again next time |
| `transcript` says YouTube refused | YouTube blocks some addresses from reading captions or downloading audio | Nothing to set; the video cannot be read from this machine for now. Try later |
| `transcript` refuses a long video | It has no captions, and transcribing here is limited by the setting `audio_max_minutes` (30 by default) | Only videos with captions can be read whole; or the owner raises the setting |
| `feeds` says config.yaml has problems | A value out of its range, not a number, an unknown name, or a file that is not valid YAML; each such setting keeps its default | `aggregator.config` names each; the owner asks Claw to correct the file ([setup.md: 4. Settings](setup.md#4-settings)) |
| A changed setting seems not to apply | The scorer applies it at its next tick, within 5 minutes; Miniflux's polling settings when it restarts | Wait five minutes. If Miniflux still polls as before, restart it; no rebuild is needed: `sudo -u claw env INCUS_CONF=/var/lib/claw/incus incus exec claw-aggregator -- systemctl restart miniflux` |
| A news job reports at the wrong moments | `score_every_minutes` changed, the job's schedule did not | Ask Claw to move the job's `schedule` to a few minutes after one of the scorer's runs ([setup.md: 3. News jobs](setup.md#3-news-jobs)) |

## Logs inside the container

The services keep their own journal. From the host:

```sh
sudo -u claw env INCUS_CONF=/var/lib/claw/incus incus exec claw-aggregator -- journalctl -u mcp-aggregator -n 50
```

The other units are `aggregator-score` (each scorer run ends with a line of counts: entries, copies, other languages, candidates; a tick when no run is due writes nothing; a problem with the settings file is written as a `settings:` line), `miniflux`, `aggregator-postgres`, `searxng`, `aggregator-feeds` and `aggregator-config` (Miniflux restarted after a settings change). `systemctl list-timers aggregator-score.timer` in the same way shows the next tick.
