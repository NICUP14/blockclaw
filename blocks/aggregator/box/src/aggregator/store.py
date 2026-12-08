"""The aggregator's own database: scores, stories, topics, cursors, caches.

Miniflux keeps the feeds and their entries; this SQLite file keeps what the
aggregator adds to them. The server, the scorer and the local feeds share
it, so it runs in WAL mode and every connection waits for a lock.
"""

import json
import math
import sqlite3
import time
from datetime import datetime
from pathlib import Path

from . import config

SCHEMA = """
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT);
CREATE TABLE IF NOT EXISTS topics (
    name TEXT PRIMARY KEY,
    description TEXT NOT NULL,
    keywords TEXT NOT NULL DEFAULT '[]',
    weight REAL NOT NULL DEFAULT 1.0,
    languages TEXT NOT NULL DEFAULT '[]',
    vector BLOB
);
CREATE TABLE IF NOT EXISTS examples (
    id INTEGER PRIMARY KEY,
    topic TEXT NOT NULL,
    relevant INTEGER NOT NULL,
    vector BLOB NOT NULL,
    at REAL NOT NULL
);
CREATE TABLE IF NOT EXISTS sources (
    feed_id INTEGER PRIMARY KEY,
    weight REAL NOT NULL DEFAULT 1.0,
    muted INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS items (
    id INTEGER PRIMARY KEY,
    feed_id INTEGER,
    feed_title TEXT,
    url TEXT,
    title TEXT,
    summary TEXT,
    published REAL,
    language TEXT,
    simhash TEXT,
    score REAL NOT NULL DEFAULT 0,
    topic TEXT,
    why TEXT,
    vector BLOB,
    story INTEGER,
    fulltext TEXT,
    starred INTEGER NOT NULL DEFAULT 0,
    added REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS items_story ON items (story);
CREATE INDEX IF NOT EXISTS items_added ON items (added);
CREATE INDEX IF NOT EXISTS items_feed ON items (feed_id, added);
CREATE TABLE IF NOT EXISTS stories (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    topic TEXT,
    score REAL NOT NULL,
    title TEXT,
    centroid BLOB,
    size INTEGER NOT NULL DEFAULT 1,
    first REAL NOT NULL,
    last REAL NOT NULL,
    shown INTEGER NOT NULL DEFAULT 0,
    seen INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS sites (
    id INTEGER PRIMARY KEY,
    url TEXT UNIQUE NOT NULL,
    kind TEXT NOT NULL,
    source TEXT NOT NULL,
    title TEXT,
    feed_id INTEGER,
    last_run REAL NOT NULL DEFAULT 0,
    last_error TEXT
);
CREATE TABLE IF NOT EXISTS queries (
    id INTEGER PRIMARY KEY,
    text TEXT UNIQUE NOT NULL,
    languages TEXT NOT NULL DEFAULT '[]',
    feed_id INTEGER,
    last_run REAL NOT NULL DEFAULT 0,
    last_error TEXT
);
CREATE TABLE IF NOT EXISTS local_items (
    feed TEXT NOT NULL,
    url TEXT NOT NULL,
    title TEXT,
    summary TEXT,
    content TEXT,
    published REAL,
    added REAL NOT NULL,
    PRIMARY KEY (feed, url)
);
CREATE TABLE IF NOT EXISTS http_cache (
    url TEXT PRIMARY KEY,
    etag TEXT,
    modified TEXT,
    type TEXT,
    body BLOB,
    fetched REAL NOT NULL
);
CREATE TABLE IF NOT EXISTS hosts (
    host TEXT PRIMARY KEY,
    next_at REAL NOT NULL DEFAULT 0,
    robots TEXT,
    robots_at REAL
);
CREATE TABLE IF NOT EXISTS texts (
    key TEXT PRIMARY KEY,
    header TEXT,
    text TEXT NOT NULL,
    at REAL NOT NULL
);
"""


_ready: set[Path] = set()


def connect(path: Path | str | None = None) -> sqlite3.Connection:
    """Opens the database, making it and its tables on first use. Each
    thread that writes opens its own connection; transactions are explicit."""
    path = Path(path or config.DATABASE)
    if path not in _ready:
        path.parent.mkdir(parents=True, exist_ok=True)
    db = sqlite3.connect(path, timeout=60, isolation_level=None, check_same_thread=False)
    db.row_factory = sqlite3.Row
    db.execute("PRAGMA busy_timeout=60000")
    if path not in _ready:
        db.execute("PRAGMA journal_mode=WAL")
        db.executescript(SCHEMA)
        _ready.add(path)
    db.execute("PRAGMA synchronous=NORMAL")
    return db


def since_time(since: str) -> float:
    """The moment since names, a date and time with its UTC offset (ISO
    8601); the beginning of time when it is empty. One without an offset
    is refused: whose clock it means cannot be told."""
    if not since:
        return 0.0
    try:
        moment = datetime.fromisoformat(since)
    except ValueError:
        raise ValueError(f"since {since!r} is not a date and time; write it like 2026-12-07T10:05:00+02:00") from None
    if moment.tzinfo is None:
        raise ValueError(f"since {since!r} has no UTC offset; write it like 2026-12-07T10:05:00+02:00")
    return moment.timestamp()


def as_since(moment: float) -> str:
    """A moment as check says it, to be given back as since: the next
    microsecond after it, so the story it was taken from is not listed
    again."""
    return datetime.fromtimestamp((math.floor(moment * 1_000_000) + 1) / 1_000_000).astimezone().isoformat()


def notable_since(db: sqlite3.Connection, start: float, topic: str | None = None,
                  least: float | None = None) -> list:
    """The relevant stories that came, or gained an item, after start: not
    marked seen, scored at least least (notable when it is not given), of
    one topic when it is given. A
    story that becomes relevant only as more sources carry it comes back
    then, rather than being lost. Each comes with its number of sources,
    the one changed last first. What a digest has shown makes no
    difference: whoever checks gets the same."""
    query = ("SELECT stories.*, (SELECT COUNT(DISTINCT feed_id) FROM items WHERE story = stories.id) AS sources "
             "FROM stories WHERE seen = 0 AND score >= ? AND last > ?")
    params: list = [config.settings().notable if least is None else least, start]
    if topic:
        query += " AND topic = ?"
        params.append(topic)
    return db.execute(query + " ORDER BY last DESC, id DESC", params).fetchall()


def get(db: sqlite3.Connection, key: str, default: str = "") -> str:
    row = db.execute("SELECT value FROM meta WHERE key = ?", (key,)).fetchone()
    return row["value"] if row else default


def put(db: sqlite3.Connection, key: str, value) -> None:
    db.execute("INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
               (key, str(value)))


def loads(text: str | None) -> list:
    return json.loads(text) if text else []


def save_text(db: sqlite3.Connection, key: str, header: str, text: str) -> None:
    """Keeps a long text (an article, a transcript) so it can be read in parts."""
    db.execute("INSERT OR REPLACE INTO texts (key, header, text, at) VALUES (?, ?, ?, ?)", (key, header, text, time.time()))


def load_text(db: sqlite3.Connection, key: str, max_age: float) -> tuple[str, str] | None:
    row = db.execute("SELECT header, text, at FROM texts WHERE key = ?", (key,)).fetchone()
    if row and time.time() - row["at"] < max_age:
        return row["header"], row["text"]
    return None


def prune(db: sqlite3.Connection, now: float | None = None) -> int:
    """Forgets items older than the retention, except starred ones, and what
    hangs on them. Returns how many items went."""
    now = now or time.time()
    cutoff = now - config.settings().retention_days * 86400
    gone = db.execute("DELETE FROM items WHERE added < ? AND starred = 0", (cutoff,)).rowcount
    db.execute("DELETE FROM stories WHERE last < ? AND id NOT IN (SELECT story FROM items WHERE story IS NOT NULL)", (cutoff,))
    db.execute("DELETE FROM local_items WHERE added < ?", (now - 30 * 86400,))
    db.execute("DELETE FROM http_cache WHERE fetched < ?", (now - 30 * 86400,))
    db.execute("DELETE FROM texts WHERE at < ?", (now - 7 * 86400,))
    db.execute("DELETE FROM examples WHERE id NOT IN (SELECT id FROM examples ORDER BY at DESC LIMIT 2000)")
    return gone
