"""Topics and the owner's feedback: what is followed, and how each verdict
moves a topic and a source."""

import json
import time

import numpy as np

from . import config, embed, score, store

WEIGHT_STEP = 0.1
SOURCE_MIN, SOURCE_MAX = 0.3, 2.0


def matrix(rows) -> np.ndarray:
    vectors = [embed.from_blob(row["vector"]) for row in rows]
    return np.array(vectors, dtype=np.float32) if vectors else np.zeros((0, embed.DIMENSIONS), dtype=np.float32)


def compute_vector(db, embedder: embed.Embedder, name: str, description: str, keywords: list[str]) -> np.ndarray:
    """A topic's direction from its words and the feedback it has had."""
    vectors = embedder.vectors([description] + keywords)
    examples = db.execute("SELECT relevant, vector FROM examples WHERE topic = ? ORDER BY at DESC LIMIT ?",
                          (name, config.settings().topic_examples)).fetchall()
    return score.topic_vector(vectors[0], vectors[1:], matrix([e for e in examples if e["relevant"]]),
                              matrix([e for e in examples if not e["relevant"]]))


def save(db, embedder: embed.Embedder, name: str, description: str, keywords: list[str], weight: float,
         languages: list[str]) -> None:
    vector = compute_vector(db, embedder, name, description, keywords)
    db.execute("INSERT INTO topics (name, description, keywords, weight, languages, vector) VALUES (?, ?, ?, ?, ?, ?) "
               "ON CONFLICT (name) DO UPDATE SET description = excluded.description, keywords = excluded.keywords, "
               "weight = excluded.weight, languages = excluded.languages, vector = excluded.vector",
               (name, description, json.dumps(keywords, ensure_ascii=False), weight,
                json.dumps(languages), embed.to_blob(vector)))


def recompute(db, embedder: embed.Embedder, name: str) -> None:
    row = db.execute("SELECT * FROM topics WHERE name = ?", (name,)).fetchone()
    if row is not None:
        save(db, embedder, name, row["description"], store.loads(row["keywords"]), row["weight"],
             store.loads(row["languages"]))


def item_vector(db, embedder: embed.Embedder, item) -> np.ndarray:
    """An item's vector: kept for candidates, computed for the others."""
    if item["vector"] is not None:
        return embed.from_blob(item["vector"])
    return embedder.vector(score.item_text(item["title"], item["summary"]))


def adjust_source(db, feed_id: int, step: float, mute: bool | None = None) -> float:
    row = db.execute("SELECT weight, muted FROM sources WHERE feed_id = ?", (feed_id,)).fetchone()
    weight = min(SOURCE_MAX, max(SOURCE_MIN, (row["weight"] if row else 1.0) + step))
    muted = (row["muted"] if row else 0) if mute is None else int(mute)
    db.execute("INSERT OR REPLACE INTO sources (feed_id, weight, muted) VALUES (?, ?, ?)", (feed_id, weight, muted))
    return weight


def feedback(db, embedder: embed.Embedder, item, verdict: str, topic: str | None) -> str:
    """Applies one verdict on one item. Returns what changed."""
    topic = topic or item["topic"]
    changes = []
    if verdict in ("relevant", "not_relevant"):
        if topic and db.execute("SELECT 1 FROM topics WHERE name = ?", (topic,)).fetchone():
            db.execute("INSERT INTO examples (topic, relevant, vector, at) VALUES (?, ?, ?, ?)",
                       (topic, int(verdict == "relevant"), embed.to_blob(item_vector(db, embedder, item)), time.time()))
            recompute(db, embedder, topic)
            changes.append(f"topic {topic} moved {'towards' if verdict == 'relevant' else 'away from'} it")
        step = WEIGHT_STEP if verdict == "relevant" else -WEIGHT_STEP
        weight = adjust_source(db, item["feed_id"], step, mute=False if verdict == "relevant" else None)
        changes.append(f"source {item['feed_title'] or item['feed_id']} weight {weight:.2f}")
        if verdict == "not_relevant" and item["story"]:
            db.execute("UPDATE stories SET seen = 1 WHERE id = ?", (item["story"],))
    else:
        adjust_source(db, item["feed_id"], 0.0, mute=True)
        db.execute("UPDATE stories SET seen = 1 WHERE id IN (SELECT story FROM items WHERE feed_id = ?)", (item["feed_id"],))
        changes.append(f"source {item['feed_title'] or item['feed_id']} muted: its items are no longer scored "
                       "(feedback relevant on one of its items lifts it)")
    return "; ".join(changes)
