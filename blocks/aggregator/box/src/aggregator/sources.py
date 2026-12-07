"""Sources that are not feeds: searches (GDELT and the box's own
SearXNG), and sites without a feed, read from their news sitemap or a
section page. A site or a standing query becomes a local feed (localfeeds.py)
that Miniflux subscribes to, so every source goes through one pipeline.
"""

import calendar
import json
import time
import urllib.parse
from dataclasses import dataclass

import httpx
import lxml.etree
import lxml.html

from . import config, extract, store
from .polite import Fetcher, Refused


@dataclass
class Found:
    url: str
    title: str
    summary: str
    source: str
    published: float | None


# GDELT filters by source language by name; other languages are filtered
# after detection, in the pipeline.
GDELT_LANGUAGES = {
    "en": "english", "fr": "french", "de": "german", "es": "spanish", "it": "italian", "pt": "portuguese",
    "nl": "dutch", "pl": "polish", "ro": "romanian", "hu": "hungarian", "cs": "czech", "sk": "slovak",
    "bg": "bulgarian", "el": "greek", "ru": "russian", "uk": "ukrainian", "tr": "turkish", "sv": "swedish",
    "da": "danish", "fi": "finnish", "no": "norwegian", "hr": "croatian", "sr": "serbian", "sl": "slovenian",
    "ar": "arabic", "zh": "chinese", "ja": "japanese", "ko": "korean", "he": "hebrew", "hi": "hindi",
}
GDELT_URL = "https://api.gdeltproject.org/api/v2/doc/doc"


def gdelt_query(text: str, languages: list[str]) -> str:
    names = [GDELT_LANGUAGES[code] for code in languages if code in GDELT_LANGUAGES]
    if not names:
        return text
    if len(names) == 1:
        return f"{text} sourcelang:{names[0]}"
    return f"{text} (" + " OR ".join(f"sourcelang:{name}" for name in names) + ")"


def gdelt(fetcher: Fetcher, text: str, days: int, languages: list[str], limit: int = 50) -> list[Found]:
    """Articles GDELT has seen in the last days that match text (no key)."""
    params = {"query": gdelt_query(text, languages), "mode": "artlist", "format": "json",
              "maxrecords": str(min(max(limit, 1), 250)), "timespan": f"{max(1, min(days, 90))}d", "sort": "datedesc"}
    page = fetcher.get(GDELT_URL + "?" + urllib.parse.urlencode(params))
    try:
        articles = json.loads(page.text()).get("articles", [])
    except json.JSONDecodeError:
        # GDELT answers a malformed query with a sentence instead of JSON.
        raise Refused(f"GDELT did not take the query: {page.text()[:200].strip()}") from None
    found = []
    for article in articles:
        seen = article.get("seendate", "")
        try:
            published = calendar.timegm(time.strptime(seen, "%Y%m%dT%H%M%SZ")) if seen else None
        except ValueError:
            published = None
        found.append(Found(article.get("url", ""), article.get("title", ""), "", article.get("domain", ""), published))
    return [f for f in found if f.url]


def searxng(text: str, days: int, languages: list[str], limit: int = 30) -> list[Found]:
    """News results from the box's own SearXNG, which asks its engines."""
    time_range = "day" if days <= 1 else "week" if days <= 7 else "month" if days <= 31 else "year"
    params = {"q": text, "format": "json", "categories": "news", "time_range": time_range}
    if len(languages) == 1:
        params["language"] = languages[0]
    try:
        response = httpx.get(config.SEARXNG_URL + "/search", params=params, timeout=40)
        response.raise_for_status()
        results = response.json().get("results", [])
    except (httpx.HTTPError, json.JSONDecodeError) as err:
        raise Refused(f"the box's SearXNG did not answer ({type(err).__name__}); it restarts by itself") from err
    found = []
    for result in results[:limit]:
        published = extract.parse_date(result.get("publishedDate"))
        host = urllib.parse.urlsplit(result.get("url", "")).hostname or ""
        found.append(Found(result.get("url", ""), result.get("title", ""), result.get("content", ""),
                           host.removeprefix("www."), published))
    return [f for f in found if f.url]


# --- sites without a feed ------------------------------------------------

NEWS_SITEMAP_PATHS = ("/news-sitemap.xml", "/sitemap_news.xml", "/sitemap-news.xml", "/news_sitemap.xml")


@dataclass
class Plan:
    kind: str          # "sitemap" or "section"
    source: str        # the sitemap's or the section page's address
    title: str
    feeds: list[str]   # feeds the page announces, if any
    articles: int      # article links seen now


def recent_sitemap_entries(fetcher: Fetcher, url: str, depth: int = 0) -> list[extract.SitemapEntry]:
    """A news sitemap's pages, newest first; an index is followed to its
    most recent children."""
    page = fetcher.get(url, fresh_for=config.settings().site_every_minutes * 60)
    pages, children = extract.sitemap(page.body)
    if children and depth == 0:
        for child in children[-2:]:
            try:
                pages += recent_sitemap_entries(fetcher, child, 1)
            except Refused:
                continue
    return sorted(pages, key=lambda entry: entry.published or 0, reverse=True)


def plan_site(fetcher: Fetcher, url: str) -> Plan:
    """How to follow a site without a feed: its news sitemap if it has one,
    otherwise the page given, read as a list of article links."""
    page = fetcher.get(url, fresh_for=config.settings().site_every_minutes * 60)
    html = page.body
    feeds = extract.feed_links(html, page.url)
    try:
        title = (lxml.html.fromstring(html).findtext(".//title") or "").strip()
    except (lxml.etree.ParserError, ValueError):
        title = ""
    parts = urllib.parse.urlsplit(page.url)
    root = f"{parts.scheme}://{parts.netloc}"
    candidates = []
    try:
        robots = fetcher.get(root + "/robots.txt", fresh_for=config.settings().robots_hours * 3600)
        candidates += [s for s in extract.robots_sitemaps(robots.text()) if "news" in s.lower()]
    except Refused:
        pass
    candidates += [root + path for path in NEWS_SITEMAP_PATHS]
    path_given = parts.path.strip("/")
    for candidate in dict.fromkeys(candidates):
        try:
            entries = recent_sitemap_entries(fetcher, candidate)
        except Refused:
            continue
        recent = [e for e in entries if e.published and time.time() - e.published < 3 * 86400]
        # A section page was given: keep to it if the sitemap has nothing under it.
        if path_given:
            under = [e for e in recent if urllib.parse.urlsplit(e.url).path.strip("/").startswith(path_given)]
            if not under:
                continue
        if recent:
            return Plan("sitemap", candidate, title, feeds, len(recent))
    links = extract.article_links(html, page.url)
    if len(links) < 3:
        hint = f" It announces a feed: {feeds[0]} (use add_feed)." if feeds else ""
        raise Refused(f"found no news sitemap and only {len(links)} article links on {page.url}.{hint} "
                      "Give the address of the page that lists the articles (a section or 'latest' page).")
    return Plan("section", page.url, title, feeds, len(links))


def local_feed(kind: str, row_id: int) -> str:
    return f"{kind}/{row_id}"


def refresh_site(db, fetcher: Fetcher, site) -> int:
    """Reads a site's listing (no more often than site_every_minutes) and the
    articles not read before, a few per run. Returns how many were added."""
    feed = local_feed("sites", site["id"])
    if site["kind"] == "sitemap":
        urls = [e.url for e in recent_sitemap_entries(fetcher, site["source"])[:60]]
    else:
        page = fetcher.get(site["source"], fresh_for=config.settings().site_every_minutes * 60)
        urls = extract.article_links(page.body, page.url)[:60]
    known = {row["url"] for row in db.execute("SELECT url FROM local_items WHERE feed = ?", (feed,))}
    added = 0
    for url in [u for u in urls if u not in known][:config.settings().site_articles_per_run]:
        try:
            page = fetcher.get(url)
        except Refused:
            continue
        article = extract.article(page.body, page.url)
        if article is None:
            # Remembered so it is not fetched again.
            db.execute("INSERT OR IGNORE INTO local_items (feed, url, title, added) VALUES (?, ?, NULL, ?)",
                       (feed, url, time.time()))
            continue
        db.execute("INSERT OR IGNORE INTO local_items (feed, url, title, summary, content, published, added) "
                   "VALUES (?, ?, ?, ?, ?, ?, ?)",
                   (feed, url, article.title, article.text[:400], article.text, article.published, time.time()))
        added += 1
    return added


def refresh_query(db, fetcher: Fetcher, query) -> int:
    """Asks GDELT and SearXNG for a standing query's news and keeps the new
    results in its local feed. Returns how many were added."""
    feed = local_feed("queries", query["id"])
    languages = store.loads(query["languages"])
    found, errors = [], []
    for search in (lambda: gdelt(fetcher, query["text"], 2, languages, 50),
                   lambda: searxng(query["text"], 2, languages, 30)):
        try:
            found += search()
        except Refused as err:
            errors.append(str(err))
    if errors and not found:
        raise Refused("; ".join(errors))
    added = 0
    for item in found:
        added += db.execute(
            "INSERT OR IGNORE INTO local_items (feed, url, title, summary, content, published, added) "
            "VALUES (?, ?, ?, ?, ?, ?, ?)",
            (feed, item.url, item.title, item.summary, item.summary, item.published, time.time())).rowcount
    return added
