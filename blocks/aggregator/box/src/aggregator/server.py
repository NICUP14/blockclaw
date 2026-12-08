"""The aggregator's MCP server: the tools the agent sees, over streamable
HTTP on port 8090 of the box (python -m aggregator.server).

Each tool is a thin layer over the modules beside it, answers in compact
text, and fails with a message that says what to do.
"""

import functools
import json
import threading
import time
import urllib.parse
from pathlib import Path
from typing import Annotated, Literal

import httpx
from mcp.server.mcpserver import MCPServer
from mcp.server.mcpserver.exceptions import ToolError
from mcp.server.transport_security import TransportSecuritySettings
from mcp_types import ToolAnnotations
from pydantic import BaseModel, Field

from . import config, embed, extract, feedref, pipeline, present, sources, store, youtube
from .polite import Fetcher, Refused, check_public
from .reader import Reader, ReaderError
from .topics import feedback as apply_feedback
from .topics import save as save_topic

PORT = 8090

server = MCPServer(
    "aggregator",
    instructions="News and feeds collected and scored against the owner's topics, searches on demand, "
                 "and any page or YouTube video as clean text.",
)
embedder = embed.Embedder()
_fetcher: Fetcher | None = None
_fetcher_lock = threading.Lock()


def fetcher() -> Fetcher:
    global _fetcher
    with _fetcher_lock:
        if _fetcher is None:
            _fetcher = Fetcher()
        return _fetcher


LOOKS = ToolAnnotations(read_only_hint=True, open_world_hint=False)
READS_WEB = ToolAnnotations(read_only_hint=True, open_world_hint=True)
CHANGES = ToolAnnotations(read_only_hint=False, destructive_hint=False, open_world_hint=False)


def tool(annotations: ToolAnnotations, name: str | None = None):
    """Registers a tool whose expected failures reach the agent as a plain
    message; anything else is reported with where to look."""
    def register(fn):
        @functools.wraps(fn)
        def run(*args, **kwargs):
            try:
                return fn(*args, **kwargs)
            except (Refused, ReaderError, youtube.TranscriptError, ValueError) as err:
                raise ToolError(str(err)) from err
            except (httpx.HTTPError, OSError) as err:
                raise ToolError(f"{type(err).__name__}: {err}. If it persists, the box's log says more: "
                                "journalctl -u mcp-aggregator") from err
        return server.tool(name=name, annotations=annotations, structured_output=False)(run)
    return register


def db():
    return store.connect()


def every_minutes() -> int:
    """How often a site or standing search is read: at the first scorer run
    once it is due."""
    current = config.settings()
    return round(max(current.site_every_minutes, current.score_every_minutes))


# --- read: looking -----------------------------------------------------------

@tool(LOOKS)
def check(since: str = "", topic: str | None = None,
          min_score: Annotated[float, Field(ge=0, le=1)] | None = None) -> str:
    """The relevant stories not marked seen that came, or gained an item, after since, of one topic when given,
    newest first, one line each: headline, topic, score and number of sources; without since, every one kept,
    however old. since: a date and time with its UTC offset, such as 2026-12-07T10:05:00+02:00. min_score: list
    only stories scoring at least this (0 to 1); without it, those at notable or above. When it lists any, its
    first line gives the time of the newest, which as since next time lists only what came or grew after it;
    with nothing new the answer stays the same. What a digest has shown makes no difference. Model-free and
    cheap. Writes nothing."""
    database, now = db(), time.time()
    if not database.execute("SELECT 1 FROM topics LIMIT 1").fetchone():
        return "No topics set: nothing is scored. Ask the owner what to follow, then set_topics."
    stale = ""
    last_run = float(store.get(database, "last_run", "0") or 0)
    # Four runs missed: a run may be late, but not that late.
    late = 4 * config.settings().score_every_minutes
    if now - last_run > late * 60:
        stale = (f"\nThe scorer has not run for over {late} minutes "
                 "(journalctl -u aggregator-score in the box).")
    rows = store.notable_since(database, store.since_time(since), topic, min_score)
    after = f"since {since}" if since else "of all kept"
    if min_score is not None:
        after += f" scoring at least {min_score:g}"
    if not rows:
        return f"No relevant story {after}." + stale
    noun = "story" if len(rows) == 1 else "stories"
    lines = "\n".join(present.headline(row, row["sources"]) for row in rows)
    # The newest time leads: past the input guard only the beginning of
    # an answer is read, and the next check needs this.
    newest = store.as_since(max(row["last"] for row in rows))
    return f"{len(rows)} relevant {noun} {after}, the newest at {newest}:\n{lines}" + stale


@tool(CHANGES)
def digest(limit: Annotated[int, Field(ge=1, le=30)] = 8, topic: str | None = None,
           new_only: bool = True, hours: Annotated[int, Field(ge=1, le=24 * 90)] = 48) -> str:
    """The best stories, each with its sources, score and why it matched. new_only (default): stories not shown
    by an earlier digest; showing them moves the digest's mark, so check then counts only later ones. new_only
    false: every story of the last hours not marked seen, shown or not."""
    database, now = db(), time.time()
    query = "SELECT * FROM stories WHERE seen = 0 AND last > ? AND score >= ?"
    params: list = [now - hours * 3600, config.settings().candidate]
    if new_only:
        query += " AND shown = 0"
    if topic:
        query += " AND topic = ?"
        params.append(topic)
    rows = database.execute(query + " ORDER BY score DESC", params).fetchall()
    if not rows:
        return "No stories to show" + (" that are new since the last digest." if new_only else f" in the last {hours} h.")
    shown = rows[:limit]
    blocks = []
    for row in shown:
        items = database.execute("SELECT * FROM items WHERE story = ? ORDER BY score DESC", (row["id"],)).fetchall()
        blocks.append(present.story(row, items, now))
    if new_only:
        database.executemany("UPDATE stories SET shown = 1 WHERE id = ?", [(row["id"],) for row in shown])
    more = f" ({len(rows) - len(shown)} more below these)" if len(rows) > len(shown) else ""
    return f"{len(shown)} stor{'y' if len(shown) == 1 else 'ies'}{more}:\n\n" + "\n\n".join(blocks)


@tool(READS_WEB)
def article(item: int | None = None, url: str | None = None, offset: Annotated[int, Field(ge=0)] = 0,
            max_chars: Annotated[int, Field(ge=500, le=40000)] = 6000) -> str:
    """The extracted text of a collected item (by its item number) or of an article's address, in parts:
    offset continues where the previous part ended."""
    if item is None and not url:
        raise ValueError("give item (a number from digest or search) or url")
    database = db()
    if item is not None:
        row = database.execute("SELECT * FROM items WHERE id = ?", (item,)).fetchone()
        if row is None:
            raise ValueError(f"there is no item {item}; digest and search give item numbers")
        header = f"{row['title']}\n{row['url']} · {row['feed_title']}"
        text = row["fulltext"]
        if not text:
            text = read_page(row["url"])[1]
            database.execute("UPDATE items SET fulltext = ? WHERE id = ?", (text, item))
        return present.part(header, text, offset, max_chars)
    header, text = read_page(url)
    return present.part(header, text, offset, max_chars)


def read_page(url: str) -> tuple[str, str]:
    """(header, text) of a page, kept a day so later parts are not fetched again."""
    database = db()
    kept = store.load_text(database, "page:" + url, 86400)
    if kept:
        return kept
    page = fetcher().get(url)
    found = extract.article(page.body, page.url)
    if found is None:
        raise Refused(f"{page.url} has no main text to extract (a listing, a form or a login page?)")
    header = "\n".join(part for part in (found.title, page.url + (f" · {found.site}" if found.site else "")) if part)
    store.save_text(database, "page:" + url, header, found.text)
    return header, found.text


@tool(READS_WEB)
def fetch(url: str, offset: Annotated[int, Field(ge=0)] = 0,
          max_chars: Annotated[int, Field(ge=500, le=40000)] = 6000) -> str:
    """Any public web page as clean text (its main content, as markdown), fetched politely (robots.txt
    honoured). In parts: offset continues where the previous part ended."""
    header, text = read_page(url)
    return present.part(header, text, offset, max_chars)


@tool(LOOKS)
def search(text: str, days: Annotated[int, Field(ge=1, le=365)] = 30,
           limit: Annotated[int, Field(ge=1, le=50)] = 10) -> str:
    """Full-text search over everything collected from the feeds (words, "phrases", -exclusions)."""
    found = Reader().search(text, limit, after=time.time() - days * 86400)
    if not found:
        return f"Nothing collected in the last {days} days matches {text!r}."
    database = db()
    lines = []
    for entry in found:
        row = database.execute("SELECT score, topic FROM items WHERE id = ?", (entry["id"],)).fetchone()
        scored = f" · {row['score']:.2f} {row['topic']}" if row and row["topic"] else ""
        when = present.ago(extract.parse_date(entry.get("published_at")))
        lines.append(f"[item {entry['id']}] {when} · {present.clip(entry['feed']['title'], 40)}{scored}\n"
                     f"  {present.clip(entry['title'], 160)} — {entry['url']}")
    return f"{len(found)} collected items match:\n" + "\n".join(lines)


@tool(READS_WEB)
def query(text: str, days: Annotated[int, Field(ge=1, le=90)] = 3, languages: list[str] | None = None,
          limit: Annotated[int, Field(ge=1, le=20)] = 8) -> str:
    """Searches now, beyond the feeds: GDELT's worldwide news index, the box's own SearXNG and what is
    collected, then drops copies and groups the results into stories, best first. languages: ISO 639-1
    codes such as en or fr to keep; none keeps every language."""
    languages = [code.lower() for code in languages or []]
    found, missed = [], []
    searches = {
        "GDELT": lambda: sources.gdelt(fetcher(), text, days, languages, 75),
        "SearXNG": lambda: sources.searxng(text, days, languages, 40),
        "collected": lambda: [sources.Found(e["url"], e["title"], extract.plain(e.get("content") or "", 300),
                                            e["feed"]["title"], extract.parse_date(e.get("published_at")))
                              for e in Reader().search(text, 40, after=time.time() - days * 86400)],
    }
    for name, search_ in searches.items():
        try:
            found += search_()
        except (Refused, ReaderError) as err:
            missed.append(f"{name}: {err}")
    groups = pipeline.rank(found, embedder.vector(text), embedder, languages)
    if not groups:
        return f"Nothing found for {text!r} in the last {days} days." + (f" Not reached: {'; '.join(missed)}" if missed else "")
    blocks = []
    for number, group in enumerate(groups[:limit], 1):
        lead = group.found[0]
        newest = max((f.published or 0) for f in group.found)
        lines = [f"{number}. {group.score:.2f} · {present.count_sources(len({f.source for f in group.found}))} · "
                 f"{present.ago(newest) if newest else 'undated'}",
                 present.clip(lead.title, 200)]
        if lead.summary:
            lines.append(present.clip(lead.summary, 240))
        lines += [f"- {present.clip(f.source, 40)}: {f.url}" for f in group.found[:4]]
        blocks.append("\n".join(lines))
    footer = f"\n\nNot reached: {'; '.join(missed)}" if missed else ""
    return f"{len(groups)} stories from {len(found)} results; the best {len(blocks)}:\n\n" + "\n\n".join(blocks) + footer


@tool(LOOKS, name="topics")
def list_topics() -> str:
    """The topics followed: description, keywords, weight, languages and how much feedback each has had."""
    database = db()
    rows = database.execute("SELECT * FROM topics ORDER BY name").fetchall()
    if not rows:
        return "No topics yet. set_topics adds them."
    lines = []
    for row in rows:
        good, bad = database.execute("SELECT SUM(relevant), SUM(1 - relevant) FROM examples WHERE topic = ?",
                                     (row["name"],)).fetchone()
        keywords = ", ".join(store.loads(row["keywords"])) or "none"
        languages = ", ".join(store.loads(row["languages"])) or "any"
        lines.append(f"{row['name']} (weight {row['weight']:g}; languages {languages}; "
                     f"feedback +{good or 0}/-{bad or 0})\n  {row['description']}\n  keywords: {keywords}")
    return "\n".join(lines)


def local_sources(database) -> dict:
    """The feed numbers of sites and standing searches: a site's address,
    or None for a search (feedref)."""
    local = {row["feed_id"]: row["url"] for row in database.execute("SELECT feed_id, url FROM sites")}
    local.update({row["feed_id"]: None for row in database.execute("SELECT feed_id FROM queries")})
    return local


@tool(LOOKS)
def feeds(topic: str | None = None) -> str:
    """Every followed feed by title and address, with its number, its topic and its health: when it was last
    read, its error if any, items a week, and the weight feedback gave it. Sites and standing searches show as
    local feeds. Writes nothing."""
    database, now = db(), time.time()
    per_week = dict(database.execute("SELECT feed_id, COUNT(*) FROM items WHERE added > ? GROUP BY feed_id",
                                     (now - 7 * 86400,)).fetchall())
    weights = {row["feed_id"]: row for row in database.execute("SELECT * FROM sources")}
    local = local_sources(database)
    searches = {row["feed_id"]: row["text"] for row in database.execute("SELECT feed_id, text FROM queries")}
    rows = Reader().feeds()
    if topic:
        rows = [f for f in rows if (f.get("category") or {}).get("title", "").casefold() == topic.casefold()]
    if not rows:
        return "No feeds" + (f" under {topic}." if topic else " yet. add_feed, add_site, import_opml or watch_query add them.")
    lines = []
    for feed in sorted(rows, key=lambda f: ((f.get("category") or {}).get("title", ""), f["title"].casefold())):
        checked = extract.parse_date(feed.get("checked_at"))
        source = weights.get(feed["id"])
        state = " · muted" if source and source["muted"] else (f" · weight {source['weight']:.2f}" if source and source["weight"] != 1.0 else "")
        kind = "site · " if local.get(feed["id"]) else (f"search {searches[feed['id']]!r} · " if feed["id"] in searches else "")
        lines.append(f"{feedref.describe(feed, local)}\n  {kind}{(feed.get('category') or {}).get('title', '')} · "
                     f"read {present.ago(checked, now)} · {per_week.get(feed['id'], 0)}/week{state}")
        if feed.get("parsing_error_count"):
            lines.append(f"  error ({feed['parsing_error_count']}x): {present.clip(feed.get('parsing_error_message'), 160)}")
    return f"{len(rows)} feeds:\n" + "\n".join(lines) + config_warning()


def config_warning() -> str:
    problems = config.settings().problems
    return f"\nconfig.yaml has {len(problems)} problem(s); config shows them." if problems else ""


@tool(LOOKS, name="config")
def show_config() -> str:
    """The aggregator's configuration (config.yaml): how often it reads and scores, its manners on the web, its scoring thresholds,
    retention and limits; the file as it is, the values in force and any problem with it. Only the owner
    changes it: write the whole file back with the change, keeping its comments, and Claw asks the owner.
    Writes nothing."""
    current = config.settings()
    try:
        text = config.SETTINGS_FILE.read_text(encoding="utf-8")
    except OSError:
        text = "(no file: every default is in force; the next build writes it)\n"
    differ = [f"{key}: {getattr(current, key)!r} (default {setting.default!r})"
              for key, setting in config.SETTINGS.items() if getattr(current, key) != setting.default]
    lines = [f"File: {config.SETTINGS_FILE} (protected configuration of the box aggregator)", "", text.rstrip(), ""]
    lines.append("Not at their default: " + ("; ".join(differ) if differ else "none") + ".")
    lines.append("Problems: " + ("; ".join(current.problems) if current.problems else "none") + ".")
    return "\n".join(lines)


@tool(READS_WEB)
def transcript(url: str, language: str | None = None, offset: Annotated[int, Field(ge=0)] = 0,
               max_chars: Annotated[int, Field(ge=500, le=40000)] = 12000) -> str:
    """A YouTube video as text, with a time mark every minute: its captions (the author's, else YouTube's
    automatic ones). Only when it has none is the audio transcribed here with Whisper, on the CPU, for videos
    up to a length the settings give (audio_max_minutes); that takes about a quarter of the video's length.
    language: an ISO 639-1 code to prefer.
    In parts: offset continues where the previous part ended."""
    video = youtube.video_id(url)
    if not video:
        raise ValueError(f"{url} is not a YouTube video address")
    database = db()
    key = f"video:{video}:{language or ''}"
    kept = store.load_text(database, key, 7 * 86400)
    if kept is None:
        kept = youtube.transcript(url, language)
        store.save_text(database, key, *kept)
    return present.part(kept[0], kept[1], offset, max_chars)


# --- local: changing what is followed ----------------------------------------

def public_address(url: str) -> str:
    url = url.strip()
    parts = urllib.parse.urlsplit(url)
    if parts.scheme not in ("http", "https") or not parts.hostname:
        raise ValueError(f"{url} is not a web address (http or https)")
    check_public(parts.hostname)
    return url


@tool(CHANGES)
def add_feed(url: str, topic: str | None = None) -> str:
    """Follows a feed: an RSS or Atom address, a site's address (its feed is found), or a YouTube channel or
    playlist. topic files it under a topic (made if missing). A site without any feed: add_site. For a list
    of feeds, import_opml follows them all in one call."""
    url = public_address(url)
    reader = Reader()
    candidates = [youtube.feed_url(url)] if youtube.feed_url(url) else [f["url"] for f in reader.discover(url)]
    if not candidates:
        raise ValueError(f"no feed found at {url}. If the site has none, add_site follows it from its pages.")
    feed_id = reader.subscribe(candidates[0], topic)
    feed = reader.feed(feed_id)
    others = f" The page also offers: {', '.join(candidates[1:4])}." if len(candidates) > 1 else ""
    return (f"Following {feedref.describe(feed)}, under {feed['category']['title']}. "
            f"Miniflux reads it about every {config.settings().feeds_every_minutes} minutes; "
            f"the scorer files what it brings.{others}")


@tool(CHANGES)
def remove_feed(feed: Annotated[str | int, Field(description="The feed's address or exact title, as feeds lists it (its number works too)")]) -> str:
    """Stops following a feed, a site or a standing search, named by its address or exact title. What it
    brought stays searchable until it ages out."""
    reader, database = Reader(), db()
    local = local_sources(database)
    found = feedref.find(reader.feeds(), feed, local)
    feed_id, name = found["id"], feedref.describe(found, local)
    reader.unsubscribe(feed_id)
    for table, kind in (("sites", "sites"), ("queries", "queries")):
        for row in database.execute(f"SELECT id FROM {table} WHERE feed_id = ?", (feed_id,)).fetchall():
            database.execute("DELETE FROM local_items WHERE feed = ?", (sources.local_feed(kind, row["id"]),))
            database.execute(f"DELETE FROM {table} WHERE id = ?", (row["id"],))
    database.execute("DELETE FROM sources WHERE feed_id = ?", (feed_id,))
    return f"No longer following {name}."


@tool(CHANGES)
def import_opml(path: str) -> str:
    """Follows every feed in an OPML file (an export from another reader, or one written for a list of
    sources) at a path in the workspace, in one call."""
    file = Path(path)
    if not file.is_absolute():  # as the files tool names it, from the workspace
        file = config.WORKSPACE / file
    file = file.resolve()
    if not file.is_relative_to(config.WORKSPACE.resolve()):
        raise ValueError(f"{path} is not in the workspace ({config.WORKSPACE})")
    if not file.is_file():
        raise ValueError(f"{path} is not a file")
    if file.stat().st_size > 5_000_000:
        raise ValueError(f"{path} is over 5 MB; is it really an OPML file?")
    message = Reader().import_opml(file.read_text(errors="replace"))
    return f"Miniflux: {message}. feeds lists them."


@tool(CHANGES)
def add_site(url: str, topic: str | None = None) -> str:
    """Follows a site that has no feed: from its news sitemap if it has one, otherwise from the page given (a
    section or 'latest' page), whose new article links are read regularly (site_every_minutes), politely. The
    site becomes a local feed in the reader, like any other."""
    url = public_address(url)
    database = db()
    if database.execute("SELECT 1 FROM sites WHERE url = ?", (url,)).fetchone():
        raise ValueError(f"{url} is already followed; feeds lists it")
    local = local_sources(database)
    followed = feedref.on_host(Reader().feeds(), url, local)
    if followed is not None:
        raise ValueError(f"{present.host(url)} is already followed: {feedref.describe(followed, local)}. "
                         "Nothing was added; remove_feed it first if this page should replace it")
    plan = sources.plan_site(fetcher(), url)
    site_id = database.execute("INSERT INTO sites (url, kind, source, title, last_run) VALUES (?, ?, ?, ?, ?)",
                               (url, plan.kind, plan.source, plan.title or present.host(url), time.time())).lastrowid
    site = database.execute("SELECT * FROM sites WHERE id = ?", (site_id,)).fetchone()
    try:
        added = sources.refresh_site(database, fetcher(), site)
        reader = Reader()
        feed_id = reader.subscribe(f"{config.LOCAL_FEEDS_URL}/sites/{site_id}.xml", topic)
    except BaseException:
        database.execute("DELETE FROM sites WHERE id = ?", (site_id,))
        database.execute("DELETE FROM local_items WHERE feed = ?", (sources.local_feed("sites", site_id),))
        raise
    database.execute("UPDATE sites SET feed_id = ? WHERE id = ?", (feed_id, site_id))
    how = f"its news sitemap {plan.source}" if plan.kind == "sitemap" else f"the article links on {plan.source}"
    feeds_note = f" Note: it announces a feed ({plan.feeds[0]}); add_feed would be lighter." if plan.feeds else ""
    return (f"Following {plan.title or present.host(url)} — {url} (feed {feed_id}), from {how}; {added} articles read now, "
            f"the next ones within {every_minutes()} minutes of appearing.{feeds_note}")


@tool(CHANGES)
def watch_query(text: str, topic: str | None = None, languages: list[str] | None = None) -> str:
    """A standing search: GDELT and SearXNG are asked regularly (site_every_minutes) for news matching text, and what they
    find comes in as a local feed, scored like the rest. languages: ISO 639-1 codes to ask for."""
    database = db()
    text = " ".join(text.split())
    if not text:
        raise ValueError("give the words to search for")
    if database.execute("SELECT 1 FROM queries WHERE text = ?", (text,)).fetchone():
        raise ValueError(f"{text!r} is already watched; feeds lists it")
    query_id = database.execute("INSERT INTO queries (text, languages, last_run) VALUES (?, ?, ?)",
                                (text, json.dumps([c.lower() for c in languages or []]), time.time())).lastrowid
    row = database.execute("SELECT * FROM queries WHERE id = ?", (query_id,)).fetchone()
    try:
        added = sources.refresh_query(database, fetcher(), row)
        feed_id = Reader().subscribe(f"{config.LOCAL_FEEDS_URL}/queries/{query_id}.xml", topic)
    except BaseException:
        database.execute("DELETE FROM queries WHERE id = ?", (query_id,))
        database.execute("DELETE FROM local_items WHERE feed = ?", (sources.local_feed("queries", query_id),))
        raise
    database.execute("UPDATE queries SET feed_id = ? WHERE id = ?", (feed_id, query_id))
    return f"Watching {text!r} as a standing search (feed {feed_id}): {added} results now, new ones every {every_minutes()} minutes."


class TopicSpec(BaseModel):
    name: Annotated[str, Field(min_length=1, max_length=60)]
    description: Annotated[str, Field(min_length=3, description="What the owner wants to hear about, in a sentence or two")]
    keywords: list[str] = Field(default_factory=list, description="Words or phrases that mark an item as on topic")
    weight: Annotated[float, Field(ge=0.1, le=3.0, description="How much the topic matters; 1 is usual")] = 1.0
    languages: list[str] = Field(default_factory=list, description="ISO 639-1 codes to keep; empty keeps all")


@tool(CHANGES)
def set_topics(topics: list[TopicSpec] | None = None, remove: list[str] | None = None) -> str:
    """Adds or replaces topics by name, and removes the ones named in remove. Items are scored against
    every topic from the next scorer run on."""
    database = db()
    changed = []
    for spec in topics or []:
        languages = [code.lower().strip() for code in spec.languages if code.strip()]
        keywords = [k.strip() for k in spec.keywords if k.strip()]
        save_topic(database, embedder, spec.name.strip(), spec.description.strip(), keywords, spec.weight, languages)
        changed.append(spec.name.strip())
    removed = []
    for name in remove or []:
        if database.execute("DELETE FROM topics WHERE name = ?", (name,)).rowcount:
            database.execute("DELETE FROM examples WHERE topic = ?", (name,))
            removed.append(name)
    if not changed and not removed:
        raise ValueError("nothing to do: give topics to set or names to remove")
    parts = []
    if changed:
        parts.append("set " + ", ".join(changed))
    if removed:
        parts.append("removed " + ", ".join(removed))
    return "Topics: " + "; ".join(parts) + f". They count from the next scorer run (every {config.settings().score_every_minutes} minutes)."


@tool(CHANGES)
def feedback(verdict: Literal["relevant", "not_relevant", "never_this_source"], item: int | None = None,
        story: int | None = None, topic: str | None = None) -> str:
    """The owner's verdict on an item or a story (its best item): relevant pulls its topic towards it, raises
    its source's weight and stars it so it is kept; not_relevant does the opposite and marks the story seen;
    never_this_source mutes the feed. topic: the topic meant, if not the one it was filed under."""
    database = db()
    if item is None and story is None:
        raise ValueError("give item or story (numbers from digest or search)")
    if item is None:
        row = database.execute("SELECT * FROM items WHERE story = ? ORDER BY score DESC LIMIT 1", (story,)).fetchone()
    else:
        row = database.execute("SELECT * FROM items WHERE id = ?", (item,)).fetchone()
    if row is None:
        raise ValueError(f"there is no {'item ' + str(item) if item is not None else 'story ' + str(story)}")
    changes = apply_feedback(database, embedder, row, verdict, topic)
    if verdict == "relevant":
        try:
            Reader().star(row["id"])
        except ReaderError:
            pass
        database.execute("UPDATE items SET starred = 1 WHERE id = ?", (row["id"],))
        changes += f"; kept past the {config.settings().retention_days} days"
    return f"Noted on \u201c{row['title'] or row['url']}\u201d (item {row['id']}): {changes}."


@tool(CHANGES)
def mark_seen(stories: list[int] | None = None, all: bool = False) -> str:
    """Marks stories as seen, so neither check nor digest shows them again; all marks every story."""
    database = db()
    if all:
        count = database.execute("UPDATE stories SET seen = 1 WHERE seen = 0").rowcount
    elif stories:
        count = database.executemany("UPDATE stories SET seen = 1 WHERE id = ?", [(s,) for s in stories]).rowcount
    else:
        raise ValueError("give stories (numbers from digest) or all")
    return f"{count} stor{'y' if count == 1 else 'ies'} marked seen."


def release_idle_models():
    while True:
        time.sleep(60)
        embedder.release_if_idle()


def main():
    threading.Thread(target=release_idle_models, daemon=True).start()
    server.run("streamable-http", host="0.0.0.0", port=PORT, stateless_http=True,
               transport_security=TransportSecuritySettings(enable_dns_rebinding_protection=False))


if __name__ == "__main__":
    main()
