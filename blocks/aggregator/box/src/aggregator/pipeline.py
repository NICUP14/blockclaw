"""The scorer: new entries -> language -> copies -> vectors -> topics -> full
text for candidates -> stories. aggregator-score.timer starts it every few
minutes (python -m aggregator.pipeline), and it runs when the setting
score_every_minutes says one is due; the query tool uses rank() on search
results the same way, without keeping them.
"""

import sys
import time
from dataclasses import dataclass

import numpy as np
import py3langid

from . import config, embed, extract, score, store
from .polite import Fetcher, Refused
from .reader import Reader, ReaderError
from .sources import Found, refresh_query, refresh_site

# Seconds of slack in deciding what is due, for the timer's jitter.
SLACK = 60


def language_of(text: str) -> str:
    """The language's ISO 639-1 code, or "" for a text too short to tell."""
    if len(text.strip()) < 20:
        return ""
    return py3langid.classify(text)[0]


def followed_languages(topics: list[score.Topic]) -> set[str] | None:
    """The languages some topic takes; None when one takes any."""
    if not topics or any(not topic.languages for topic in topics):
        return None
    return {code for topic in topics for code in topic.languages}


def load_topics(db) -> list[score.Topic]:
    return [score.Topic(row["name"], row["description"], store.loads(row["keywords"]), row["weight"],
                        store.loads(row["languages"]), embed.from_blob(row["vector"]))
            for row in db.execute("SELECT * FROM topics ORDER BY name")]


def refresh_local(db, reader: Reader, fetcher: Fetcher, now: float) -> list[str]:
    """Reads the followed sites and standing queries that are due, and has
    Miniflux read their local feeds at once. A minute's slack keeps the
    timer's own jitter from skipping a run."""
    notes = []
    due = now - (config.settings().site_every_minutes * 60 - SLACK)
    for table, refresh in (("sites", refresh_site), ("queries", refresh_query)):
        for row in db.execute(f"SELECT * FROM {table} WHERE last_run <= ?", (due,)).fetchall():
            added, error = 0, None
            try:
                added = refresh(db, fetcher, row)
            except Refused as err:
                error = str(err)
            if added and row["feed_id"]:
                try:
                    reader.refresh(row["feed_id"])
                except ReaderError as err:  # Miniflux reads it on its own schedule anyway
                    error = (f"{error}; " if error else "") + f"Miniflux refresh: {err}"
            db.execute(f"UPDATE {table} SET last_run = ?, last_error = ? WHERE id = ?", (now, error, row["id"]))
            notes.append(f"{table[:-1]} {row['id']}: {added} new" + (f" ({error})" if error else ""))
    return notes


@dataclass
class Pending:
    row: dict
    text: str
    duplicate_of: int | None = None
    content: str = ""


def due(last_run: float, now: float, every_minutes: float) -> bool:
    """Whether a scorer run is due. The timer starts the scorer every few
    minutes; it runs at the first start in each period of
    score_every_minutes, counted from midnight UTC, so that runs fall on the
    clock (every 30 minutes: at :00 and :30) and a news job can follow
    them. A run missed while the machine was off is made at the next start."""
    period = every_minutes * 60

    def slot(moment: float) -> int:
        return int((moment + SLACK) // period)
    return slot(now) > slot(last_run)


def fetched_text(fetcher: Fetcher, url: str) -> str | None:
    """An article's whole text, fetched (politely) and extracted."""
    try:
        page = fetcher.get(url)
    except Refused:
        return None
    article = extract.article(page.body, page.url)
    return article.text if article else None


def process(db, entries: list[dict], topics: list[score.Topic], feed_topics: dict[int, str],
            fetcher: Fetcher, embedder: embed.Embedder, now: float, budget: list[int]) -> dict:
    """Scores one batch of Miniflux entries and files them. Returns counts."""
    sources = {row["feed_id"]: row for row in db.execute("SELECT * FROM sources")}
    current = config.settings()
    window = current.story_hours * 3600
    recent = [(row["id"], int(row["simhash"], 16)) for row in db.execute(
        "SELECT id, simhash FROM items WHERE added > ? AND simhash IS NOT NULL", (now - window,))]
    languages = followed_languages(topics)
    pending = []
    counts = {"entries": len(entries), "copies": 0, "other_language": 0, "muted": 0, "candidates": 0}
    for entry in entries:
        summary = extract.plain(entry.get("content") or "", 500)
        text = score.item_text(entry.get("title") or "", summary)
        fingerprint = score.simhash(text)
        row = {"id": entry["id"], "feed_id": entry["feed_id"], "feed_title": (entry.get("feed") or {}).get("title", ""),
               "url": entry.get("url") or "", "title": entry.get("title") or "", "summary": summary,
               "published": extract.parse_date(entry.get("published_at")), "language": language_of(text),
               "simhash": f"{fingerprint:016x}", "score": 0.0, "topic": None, "why": "", "vector": None,
               "story": None, "fulltext": None, "starred": int(bool(entry.get("starred"))), "added": now}
        item = Pending(row, text, content=entry.get("content") or "")
        pending.append(item)
        source = sources.get(entry["feed_id"])
        if source is not None and source["muted"]:
            row["why"] = "source muted"
            counts["muted"] += 1
            continue
        item.duplicate_of = score.duplicate_of(fingerprint, recent, current.duplicate_bits)
        recent.append((entry["id"], fingerprint))
        if item.duplicate_of is not None:
            counts["copies"] += 1
            continue
        if languages is not None and row["language"] and row["language"] not in languages:
            row["why"] = f"in {row['language']}, which no topic follows"
            counts["other_language"] += 1
            continue

    to_judge = [p for p in pending if p.duplicate_of is None and not p.row["why"]]
    if topics and to_judge:
        vectors = embedder.vectors([p.text for p in to_judge])
        stories = [(row["id"], embed.from_blob(row["centroid"])) for row in db.execute(
            "SELECT id, centroid FROM stories WHERE last > ? AND centroid IS NOT NULL", (now - window,))]
        for item, vector in zip(to_judge, vectors, strict=True):
            row = item.row
            weight = sources[row["feed_id"]]["weight"] if row["feed_id"] in sources else 1.0
            verdict = score.judge(vector, item.text, row["language"], topics, feed_topics.get(row["feed_id"]), weight)
            row.update(score=verdict.score, topic=verdict.topic, why=verdict.why)
            if verdict.score < current.candidate:
                continue
            counts["candidates"] += 1
            row["vector"] = embed.to_blob(vector)
            # The whole text: from the feed when it carries it, otherwise
            # fetched, for a limited number of candidates per run.
            carried = extract.plain(item.content)
            if len(carried) >= 1500:
                row["fulltext"] = carried
            elif budget[0] > 0 and row["url"]:
                budget[0] -= 1
                row["fulltext"] = fetched_text(fetcher, row["url"])
            story = score.nearest_story(vector, stories, current.same_story)
            if story is None:
                # Stamped when it is written, not when the run began: a
                # check (since) between the two still finds it next time.
                written = time.time()
                story = db.execute("INSERT INTO stories (topic, score, title, centroid, size, first, last) "
                                   "VALUES (?, ?, ?, ?, 1, ?, ?)",
                                   (verdict.topic, verdict.score, row["title"], embed.to_blob(vector), written, written)).lastrowid
                stories.append((story, vector))
            else:
                old = db.execute("SELECT centroid, size FROM stories WHERE id = ?", (story,)).fetchone()
                centroid = score.merge(embed.from_blob(old["centroid"]), old["size"], vector)
                db.execute("UPDATE stories SET centroid = ? WHERE id = ?", (embed.to_blob(centroid), story))
                stories = [(s, centroid if s == story else c) for s, c in stories]
            row["story"] = story

    # A copy counts as one more source of the item it copies.
    by_id = {p.row["id"]: p.row for p in pending}
    for item in pending:
        if item.duplicate_of is None:
            continue
        original = by_id.get(item.duplicate_of) or db.execute(
            "SELECT score, topic, story FROM items WHERE id = ?", (item.duplicate_of,)).fetchone()
        if original is not None:
            item.row.update(score=original["score"], topic=original["topic"], story=original["story"])
        item.row["why"] = f"same text as item {item.duplicate_of}"

    columns = list(pending[0].row) if pending else []
    db.execute("BEGIN")
    try:
        db.executemany(f"INSERT OR IGNORE INTO items ({', '.join(columns)}) VALUES ({', '.join('?' * len(columns))})",
                       [tuple(p.row[c] for c in columns) for p in pending])
        for story in {p.row["story"] for p in pending if p.row["story"] is not None}:
            update_story(db, story)
        db.execute("COMMIT")
    except BaseException:
        db.execute("ROLLBACK")
        raise
    return counts


def update_story(db, story: int) -> None:
    """A story's score, size and title from its items, and last, when it
    changed: stamped when it is written, after the story's own insert, so
    the time a check gives back as since never passes a later change."""
    best = db.execute("SELECT title, score, topic FROM items WHERE story = ? ORDER BY score DESC LIMIT 1",
                      (story,)).fetchone()
    size, sources = db.execute("SELECT COUNT(*), COUNT(DISTINCT feed_id) FROM items WHERE story = ?", (story,)).fetchone()
    if best is None:
        return
    db.execute("UPDATE stories SET score = ?, title = ?, topic = ?, size = ?, last = ? WHERE id = ?",
               (score.story_score(best["score"], sources), best["title"], best["topic"], size, time.time(), story))


def run(db=None, reader: Reader | None = None, fetcher: Fetcher | None = None,
        embedder: embed.Embedder | None = None, now: float | None = None) -> str:
    """One scorer run. Returns a one-line summary."""
    db = db or store.connect()
    reader, fetcher = reader or Reader(), fetcher or Fetcher()
    embedder = embedder or embed.Embedder()
    now = now or time.time()
    started = time.monotonic()
    notes = refresh_local(db, reader, fetcher, now)
    topics = load_topics(db)
    feed_topics = {feed["id"]: (feed.get("category") or {}).get("title", "") for feed in reader.feeds()}
    cursor = int(store.get(db, "cursor", "0"))
    totals: dict[str, int] = {}
    current = config.settings()
    budget = [current.fulltext_per_run]
    while totals.get("entries", 0) < current.entries_per_run:
        entries = reader.entries_after(cursor)
        if not entries:
            break
        for key, value in process(db, entries, topics, feed_topics, fetcher, embedder, now, budget).items():
            totals[key] = totals.get(key, 0) + value
        cursor = entries[-1]["id"]
        store.put(db, "cursor", cursor)
    pruned = store.prune(db, now)
    store.put(db, "last_run", now)
    summary = ", ".join(f"{value} {key.replace('_', ' ')}" for key, value in totals.items()) or "no new entries"
    if not topics:
        summary += " (no topics set: nothing is scored)"
    return f"scored {summary}; {pruned} old items pruned; {'; '.join(notes) or 'no site or query due'}; " \
           f"took {time.monotonic() - started:.1f} s"


# --- on demand ----------------------------------------------------------

@dataclass
class Group:
    score: float
    found: list[Found]


def rank(found: list[Found], query: np.ndarray, embedder: embed.Embedder, languages: list[str]) -> list[Group]:
    """Search results as stories, best first: copies dropped, other
    languages dropped, each judged by closeness to the query."""
    current = config.settings()
    seen_urls, kept, prints = set(), [], []
    for item in found:
        text = score.item_text(item.title, item.summary)
        fingerprint = score.simhash(text)
        if item.url in seen_urls or score.duplicate_of(fingerprint, prints, current.duplicate_bits) is not None:
            continue
        if languages and (language := language_of(text)) and language not in languages:
            continue
        seen_urls.add(item.url)
        prints.append((len(kept), fingerprint))
        kept.append(item)
    if not kept:
        return []
    vectors = embedder.vectors([score.item_text(item.title, item.summary) for item in kept])
    similarity = vectors @ query
    groups: list[tuple[np.ndarray, int, Group]] = []
    for index in np.argsort(-similarity):
        vector, item = vectors[index], kept[index]
        story = score.nearest_story(vector, [(i, centroid) for i, (centroid, _, _) in enumerate(groups)], current.same_story)
        if story is None:
            groups.append((vector, 1, Group(round(float(similarity[index]), 3), [item])))
        else:
            centroid, size, group = groups[story]
            group.found.append(item)
            groups[story] = (score.merge(centroid, size, vector), size + 1, group)
    ranked = [group for _, _, group in groups]
    for group in ranked:
        group.score = score.story_score(group.score, len({f.source for f in group.found}))
    return sorted(ranked, key=lambda g: g.score, reverse=True)


def main() -> int:
    try:
        database = store.connect()
        last_run = float(store.get(database, "last_run", "0") or 0)
        if not due(last_run, time.time(), config.settings().score_every_minutes):
            return 0
        print(run(database), flush=True)
    except Exception as err:  # the journal says what went wrong; the timer runs again
        print(f"scorer run failed: {type(err).__name__}: {err}", file=sys.stderr, flush=True)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
