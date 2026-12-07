"""Reading web pages: an article's text, a page's feeds, a listing's article
links, a sitemap's entries. Nothing here fetches; polite.Fetcher does."""

import re
import urllib.parse
from dataclasses import dataclass
from datetime import datetime

import lxml.etree
import lxml.html
import trafilatura


@dataclass
class Article:
    title: str
    text: str
    published: float | None
    site: str


def article(html: bytes | str, url: str) -> Article | None:
    """The main text of a page as markdown, with its title and date; None
    when the page has no main text (a listing, a login wall)."""
    doc = trafilatura.bare_extraction(html, url=url, include_comments=False, include_tables=True,
                                      with_metadata=True, output_format="python")
    if doc is None or not (doc.text or "").strip():
        return None
    text = trafilatura.extract(html, url=url, include_comments=False, include_tables=True,
                               output_format="markdown") or doc.text
    return Article(title=doc.title or "", text=text.strip(), published=parse_date(doc.date), site=doc.sitename or "")


def plain(html: str, limit: int = 0) -> str:
    """Text of an HTML fragment (a feed entry's content), whitespace folded."""
    if not html or not html.strip():
        return ""
    try:
        text = lxml.html.fromstring(html).text_content()
    except (lxml.etree.ParserError, ValueError):
        text = re.sub(r"<[^>]+>", " ", html)
    text = re.sub(r"\s+", " ", text).strip()
    return text[:limit] if limit else text


def parse_date(value: str | None) -> float | None:
    if not value:
        return None
    try:
        return datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()
    except ValueError:
        return None


FEED_TYPES = ("application/rss+xml", "application/atom+xml", "application/feed+json")


def feed_links(html: bytes | str, base: str) -> list[str]:
    """The feeds a page announces with <link rel="alternate">."""
    try:
        tree = lxml.html.fromstring(html)
    except (lxml.etree.ParserError, ValueError):
        return []
    found = []
    for link in tree.iter("link"):
        rel = (link.get("rel") or "").lower().split()
        if "alternate" in rel and (link.get("type") or "").lower() in FEED_TYPES and link.get("href"):
            url = urllib.parse.urljoin(base, link.get("href").strip())
            if url not in found:
                found.append(url)
    return found


# Path parts that mark a page as a listing, an account page or a file, not
# an article.
NOT_ARTICLES = {
    "tag", "tags", "category", "categories", "author", "authors", "autor", "page", "pages",
    "search", "login", "signin", "signup", "register", "account", "subscribe",
    "newsletter", "about", "contact", "privacy", "terms", "cookies", "cookie", "feed", "rss", "wp-admin",
    "wp-login.php", "cart", "shop", "jobs", "careers", "advertise", "topics", "sections",
}
FILE_TYPES = re.compile(r"\.(jpe?g|png|gif|webp|svg|pdf|zip|mp3|mp4|xml|json|css|js|ico)$", re.I)
DATED = re.compile(r"/(19|20)\d\d[/-](0?[1-9]|1[0-2])([/-]|$)|/(19|20)\d\d(0[1-9]|1[0-2])\d\d")
LONG_ID = re.compile(r"\d{5,}")


def same_site(a: str, b: str) -> bool:
    """Whether two hosts are the same site, www. or not."""
    strip = lambda host: (host or "").lower().removeprefix("www.")
    return strip(a) == strip(b)


def article_like(url: str) -> bool:
    """Whether an address looks like one article: a dated path, a long slug
    or a long numeric id, and nothing that marks a listing or a file."""
    parts = urllib.parse.urlsplit(url)
    path = parts.path
    segments = [s for s in path.split("/") if s]
    if not segments or FILE_TYPES.search(path):
        return False
    if any(s.lower() in NOT_ARTICLES for s in segments):
        return False
    last = re.sub(r"\.(html?|php|aspx?)$", "", segments[-1], flags=re.I)
    if DATED.search(path):
        return True
    if len([w for w in re.split(r"[-_]", last) if w]) >= 4:
        return True
    return bool(LONG_ID.search(last))


def article_links(html: bytes | str, base: str) -> list[str]:
    """Links on a listing page to articles of the same site, in page order,
    without fragments or repeats."""
    try:
        tree = lxml.html.fromstring(html)
    except (lxml.etree.ParserError, ValueError):
        return []
    host = urllib.parse.urlsplit(base).hostname
    found = []
    for anchor in tree.iter("a"):
        href = (anchor.get("href") or "").strip()
        if not href or href.startswith(("#", "mailto:", "javascript:", "tel:")):
            continue
        url = urllib.parse.urldefrag(urllib.parse.urljoin(base, href))[0]
        parts = urllib.parse.urlsplit(url)
        if parts.scheme not in ("http", "https") or not same_site(parts.hostname, host):
            continue
        if article_like(url) and url not in found:
            found.append(url)
    return found


@dataclass
class SitemapEntry:
    url: str
    published: float | None
    title: str


def sitemap(xml: bytes) -> tuple[list[SitemapEntry], list[str]]:
    """A sitemap's pages (with a news sitemap's date and title) and, for a
    sitemap index, the sitemaps it lists."""
    try:
        root = lxml.etree.fromstring(xml, parser=lxml.etree.XMLParser(resolve_entities=False, no_network=True,
                                                                     recover=True))
    except lxml.etree.XMLSyntaxError:
        return [], []
    if root is None:
        return [], []
    local = lambda element: lxml.etree.QName(element).localname if isinstance(element.tag, str) else ""
    pages, children = [], []
    for node in root:
        if local(node) not in ("url", "sitemap"):
            continue
        loc, published, title = "", None, ""
        for child in node.iter():
            name = local(child)
            if name == "loc" and child.text and not loc:
                loc = child.text.strip()
            elif name in ("publication_date", "lastmod") and child.text and published is None:
                published = parse_date(child.text.strip())
            elif name == "title" and child.text:
                title = child.text.strip()
        if not loc:
            continue
        if local(node) == "sitemap":
            children.append(loc)
        else:
            pages.append(SitemapEntry(loc, published, title))
    return pages, children


def robots_sitemaps(robots_text: str) -> list[str]:
    """The sitemaps a robots.txt names."""
    found = []
    for line in robots_text.splitlines():
        name, _, value = line.partition(":")
        if name.strip().lower() == "sitemap" and value.strip():
            found.append(value.strip())
    return found
