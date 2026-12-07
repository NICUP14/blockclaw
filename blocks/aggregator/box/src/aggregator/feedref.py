"""Feeds as the owner knows them: by address and title. A feed's number is
Miniflux's own; it is shown beside them, and accepted, but never the only
way to name a feed.

A feed here is Miniflux's dict (id, title, feed_url, site_url). local maps
the feed numbers of sites and standing searches to what they follow: a
site's address, or None for a search, which has no address of its own.
"""

import urllib.parse


def host(url: str | None) -> str:
    """The host of an address, lower case, without www."""
    if not url:
        return ""
    if "://" not in url:
        url = "https://" + url
    return (urllib.parse.urlsplit(url.strip()).hostname or "").lower().removeprefix("www.")


def same_address(a: str | None, b: str | None) -> bool:
    """Two addresses that differ only in scheme, www, case of the host or a
    final slash are the same."""
    def key(url):
        if not url:
            return None
        url = url.strip()
        if "://" not in url:
            url = "https://" + url
        parts = urllib.parse.urlsplit(url)
        path = parts.path.rstrip("/")
        return (host(url), path, parts.query)
    return key(a) is not None and key(a) == key(b)


def addresses(feed: dict, local: dict) -> list[str]:
    """The addresses a feed is known by: a site's page, or a feed's own
    address and its site's."""
    if feed["id"] in local:
        return [local[feed["id"]]] if local[feed["id"]] else []
    return [url for url in (feed.get("feed_url"), feed.get("site_url")) if url]


def describe(feed: dict, local: dict | None = None) -> str:
    """'Title — address (feed 12)': how a feed is named to the owner."""
    local = local or {}
    if feed["id"] in local and not local[feed["id"]]:
        where = "a standing search"
    else:
        where = (addresses(feed, local) or ["no address"])[0]
    return f"{feed.get('title') or where} — {where} (feed {feed['id']})"


def find(feeds: list[dict], ref, local: dict | None = None) -> dict:
    """The one feed ref names: its address (feed or site), its exact title
    (case aside), or its number. Raises ValueError when none or several
    match, saying which."""
    local = local or {}
    text = str(ref).strip()
    if not text:
        raise ValueError("name the feed by its address or its title, as feeds lists them")
    if text.isdigit():
        found = [feed for feed in feeds if feed["id"] == int(text)]
    elif "/" in text or "." in text and " " not in text:
        found = [feed for feed in feeds if any(same_address(text, url) for url in addresses(feed, local))]
        if not found:
            found = [feed for feed in feeds if (feed.get("title") or "").casefold() == text.casefold()]
    else:
        found = [feed for feed in feeds if (feed.get("title") or "").casefold() == text.casefold()]
    if len(found) == 1:
        return found[0]
    if not found:
        raise ValueError(f"no followed feed is {text!r}; feeds lists each by title and address")
    raise ValueError(f"{text!r} names {len(found)} feeds: " + "; ".join(describe(feed, local) for feed in found) +
                     ". Name one by its address")


def on_host(feeds: list[dict], url: str, local: dict | None = None) -> dict | None:
    """A followed feed of the same host as url, if there is one."""
    local = local or {}
    wanted = host(url)
    if not wanted:
        return None
    for feed in feeds:
        if any(host(address) == wanted for address in addresses(feed, local)):
            return feed
    return None
