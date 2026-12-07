"""The local feeds: each followed site and standing query as an RSS feed on
127.0.0.1, which Miniflux subscribes to like any other feed.

    python -m aggregator.localfeeds      serves http://127.0.0.1:8091/<kind>/<id>.xml
"""

import html
import re
import time
from email.utils import formatdate
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from xml.sax.saxutils import escape

from . import config, store

PATH = re.compile(r"^/(sites|queries)/(\d+)\.xml$")
NEWEST = 100


def paragraphs(text: str) -> str:
    """Plain or markdown text as simple HTML paragraphs."""
    return "".join(f"<p>{html.escape(p.strip())}</p>" for p in re.split(r"\n\s*\n", text or "") if p.strip())


def rss(title: str, link: str, items: list[dict]) -> bytes:
    """An RSS 2.0 document; each item has url, title, summary, content, published."""
    out = ['<?xml version="1.0" encoding="utf-8"?>',
           '<rss version="2.0" xmlns:content="http://purl.org/rss/1.0/modules/content/"><channel>',
           f"<title>{escape(title)}</title><link>{escape(link)}</link><description>{escape(title)}</description>"]
    for item in items:
        published = item.get("published") or item.get("added") or time.time()
        out.append(
            "<item>"
            f"<title>{escape(item.get('title') or item['url'])}</title>"
            f"<link>{escape(item['url'])}</link><guid isPermaLink=\"true\">{escape(item['url'])}</guid>"
            f"<pubDate>{formatdate(published, usegmt=True)}</pubDate>"
            f"<description>{escape(item.get('summary') or '')}</description>"
            f"<content:encoded>{escape(paragraphs(item.get('content') or ''))}</content:encoded>"
            "</item>")
    out.append("</channel></rss>")
    return "\n".join(out).encode("utf-8")


def feed_document(db, kind: str, row_id: int) -> bytes | None:
    table = "sites" if kind == "sites" else "queries"
    row = db.execute(f"SELECT * FROM {table} WHERE id = ?", (row_id,)).fetchone()
    if row is None:
        return None
    title = (row["title"] or row["url"]) if kind == "sites" else f"Search: {row['text']}"
    link = row["url"] if kind == "sites" else config.LOCAL_FEEDS_URL
    items = [dict(r) for r in db.execute(
        "SELECT url, title, summary, content, published, added FROM local_items "
        "WHERE feed = ? AND title IS NOT NULL ORDER BY COALESCE(published, added) DESC LIMIT ?",
        (f"{kind}/{row_id}", NEWEST))]
    return rss(title, link, items)


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        match = PATH.match(self.path.split("?")[0])
        body = None
        if match:
            db = store.connect()
            try:
                body = feed_document(db, match.group(1), int(match.group(2)))
            finally:
                db.close()
        if body is None:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/rss+xml; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


def main():
    ThreadingHTTPServer(("127.0.0.1", config.LOCAL_FEEDS_PORT), Handler).serve_forever()


if __name__ == "__main__":
    main()
