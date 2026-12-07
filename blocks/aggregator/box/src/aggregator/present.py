"""Compact text for the agent: stories, items, feeds and long texts in parts.
Never raw HTML, never more than asked for."""

import time
import urllib.parse


def ago(moment: float | None, now: float | None = None) -> str:
    if not moment:
        return "never"
    seconds = max(0, (now or time.time()) - moment)
    if seconds < 3600:
        return f"{int(seconds // 60)} min ago"
    if seconds < 2 * 86400:
        return f"{int(seconds // 3600)} h ago"
    return f"{int(seconds // 86400)} d ago"


def clip(text: str | None, limit: int) -> str:
    text = " ".join((text or "").split())
    return text if len(text) <= limit else text[: limit - 1].rstrip() + "…"


def host(url: str) -> str:
    return (urllib.parse.urlsplit(url).hostname or "").removeprefix("www.")


def count_sources(count: int) -> str:
    return f"{count} source" + ("" if count == 1 else "s")


def headline(row, sources: int) -> str:
    """A story in one line, named by its headline: what check lists."""
    return f"{clip(row['title'], 200)} — {row['topic'] or 'no topic'}, {row['score']:.2f}, {count_sources(sources)}"


def story(row, items, now: float | None = None, sources: int = 4) -> str:
    """One story: its line, its best title, why it matched, and its sources."""
    feeds = {item["feed_id"] for item in items}
    newest = max(((item["published"] or item["added"]) for item in items), default=row["last"])
    lines = [f"#{row['id']} · {row['score']:.2f} · {row['topic'] or 'no topic'} · {count_sources(len(feeds))} · "
             f"{ago(newest, now)}",
             clip(row["title"], 200)]
    best = max(items, key=lambda item: item["score"], default=None)
    if best is not None and best["why"]:
        lines.append(f"why: {best['why']}")
    for item in sorted(items, key=lambda item: item["score"], reverse=True)[:sources]:
        lines.append(f"- {clip(item['feed_title'] or host(item['url']), 40)}: {clip(item['title'], 120)} — "
                     f"{item['url']} [item {item['id']}]")
    if len(items) > sources:
        lines.append(f"- and {len(items) - sources} more")
    return "\n".join(lines)


def part(header: str, text: str, offset: int, max_chars: int) -> str:
    """A part of a long text, saying how to read the next one."""
    offset = max(0, offset)
    chunk = text[offset: offset + max_chars]
    end = offset + len(chunk)
    note = ""
    if offset or end < len(text):
        note = f"\n\n[characters {offset}–{end} of {len(text)}"
        note += f"; call again with offset={end} for more]" if end < len(text) else "; the end]"
    return f"{header}\n\n{chunk}{note}" if header else f"{chunk}{note}"
