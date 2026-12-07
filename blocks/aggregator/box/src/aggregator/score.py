"""The arithmetic of the pipeline, with no input or output but the
settings' bonuses: how close an item is to a topic and why, which story it
belongs to, whether it is a copy.

Vectors are unit length (embed.py), so a dot product is a cosine.
"""

import math
import re
import unicodedata
from dataclasses import dataclass, field

import numpy as np
from trafilatura.deduplication import Simhash

from . import config


@dataclass
class Topic:
    name: str
    description: str
    keywords: list[str] = field(default_factory=list)
    weight: float = 1.0
    languages: list[str] = field(default_factory=list)
    vector: np.ndarray | None = None

    def accepts(self, language: str | None) -> bool:
        return not self.languages or not language or language in self.languages


@dataclass
class Verdict:
    score: float
    topic: str | None
    why: str


def item_text(title: str, summary: str) -> str:
    """What an item is judged by: its title and the start of its summary."""
    title, summary = (title or "").strip(), (summary or "").strip()
    return (f"{title}. {summary}" if summary else title)[:600]


def unit(vector: np.ndarray) -> np.ndarray:
    norm = float(np.linalg.norm(vector))
    return vector / norm if norm else vector


def fold(text: str) -> str:
    """Lower case without accents, so "Café" matches "cafe"."""
    decomposed = unicodedata.normalize("NFKD", text)
    return "".join(c for c in decomposed if not unicodedata.combining(c)).casefold()


def keyword_hits(text: str, keywords: list[str]) -> list[str]:
    """The keywords (words or phrases) that text mentions as whole words."""
    folded = fold(text)
    return [k for k in keywords if k.strip() and re.search(r"(?<!\w)" + re.escape(fold(k.strip())) + r"(?!\w)", folded)]


def topic_vector(description: np.ndarray, keywords: np.ndarray, positives: np.ndarray,
                 negatives: np.ndarray) -> np.ndarray:
    """A topic's direction: its description, pulled towards its keywords and
    the items the owner called relevant, pushed away from those they did not."""
    vector = unit(description)
    if len(keywords):
        vector = unit(vector + 0.5 * unit(keywords.mean(axis=0)))
    if len(positives):
        vector = vector + 0.5 * unit(positives.mean(axis=0))
    if len(negatives):
        vector = vector - 0.25 * unit(negatives.mean(axis=0))
    return unit(vector).astype(np.float32)


def judge(vector: np.ndarray, text: str, language: str | None, topics: list[Topic],
          feed_topic: str | None = None, source_weight: float = 1.0) -> Verdict:
    """The item's best topic, its score from 0 to 1, and why."""
    best = Verdict(0.0, None, "")
    current = config.settings()
    for topic in topics:
        if topic.vector is None or not topic.accepts(language):
            continue
        similarity = float(vector @ topic.vector)
        hits = keyword_hits(text, topic.keywords)
        own = feed_topic is not None and feed_topic == topic.name
        bonus = (min(current.keyword_bonus * len(hits), current.keyword_bonus_max)
                 + (current.own_topic_bonus if own else 0.0))
        score = max(0.0, min(1.0, (similarity + bonus) * topic.weight * source_weight))
        if score > best.score:
            reasons = [f"close to {topic.name} ({similarity:.2f})"]
            if hits:
                reasons.append("mentions " + ", ".join(hits[:5]))
            if own:
                reasons.append("from a feed filed under it")
            if topic.weight != 1.0:
                reasons.append(f"topic weight {topic.weight:g}")
            if source_weight != 1.0:
                reasons.append(f"source weight {source_weight:.2f}")
            best = Verdict(round(score, 3), topic.name, "; ".join(reasons))
    return best


def simhash(text: str) -> int:
    return Simhash(text, length=64).hash


def distance(a: int, b: int) -> int:
    return (a ^ b).bit_count()


def duplicate_of(fingerprint: int, recent: list[tuple[int, int]], bits: int) -> int | None:
    """The id of a recent item whose text is the same as this one's
    (simhashes at most bits apart), or None."""
    for item_id, other in recent:
        if distance(fingerprint, other) <= bits:
            return item_id
    return None


def nearest_story(vector: np.ndarray, stories: list[tuple[int, np.ndarray]], threshold: float) -> int | None:
    """The story whose centre is closest to the item, if close enough."""
    best, best_similarity = None, threshold
    for story_id, centroid in stories:
        similarity = float(vector @ centroid)
        if similarity >= best_similarity:
            best, best_similarity = story_id, similarity
    return best


def merge(centroid: np.ndarray, size: int, vector: np.ndarray) -> np.ndarray:
    """A story's centre after one more item joins it."""
    return unit((centroid * size + vector) / (size + 1)).astype(np.float32)


def story_score(best_item: float, sources: int) -> float:
    """A story is as good as its best item, a little better when more
    sources carry it."""
    return round(min(1.0, best_item + config.settings().sources_bonus * math.log(max(sources, 1))), 3)
