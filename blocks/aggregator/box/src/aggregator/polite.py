"""Manners for every request to the outside web, in one place.

Every page, sitemap, article and search the aggregator itself fetches goes
through Fetcher.get, which:

  - asks robots.txt first (kept a day) and honours its Crawl-delay;
  - sends one request at a time to a site, at most two a second (more
    slowly where a site or its robots.txt asks), across every process;
  - makes conditional requests (ETag, Last-Modified) for what it keeps, and
    does not ask again for a listing read within the last half hour;
  - says who it is with a plain user agent, and does nothing to hide;
  - reaches only public addresses, and reads at most a few megabytes.

The numbers above are the defaults of the owner's settings (config.py).

Miniflux fetches the feeds themselves, with its own scheduler and its own
conditional requests; the services inside the box (Miniflux, SearXNG,
the local feeds) are spoken to directly.
"""

import email.utils
import ipaddress
import socket
import threading
import time
import urllib.parse
import urllib.robotparser
from dataclasses import dataclass

import httpx

from . import config, store


class Refused(Exception):
    """A request the site or the manners do not allow; the message says why
    and what to do instead."""


@dataclass
class Page:
    url: str
    status: int
    body: bytes
    content_type: str
    cached: bool = False

    def text(self) -> str:
        charset = "utf-8"
        for part in self.content_type.split(";")[1:]:
            name, _, value = part.strip().partition("=")
            if name.lower() == "charset" and value:
                charset = value.strip('"')
        try:
            return self.body.decode(charset, errors="replace")
        except LookupError:
            return self.body.decode("utf-8", errors="replace")


TEXT_TYPES = ("text/", "application/xml", "application/rss+xml", "application/atom+xml",
              "application/xhtml+xml", "application/json", "application/feed+json")


def is_public(address: str) -> bool:
    """Whether an IP address is on the public internet."""
    ip = ipaddress.ip_address(address)
    return ip.is_global and not ip.is_multicast


def check_public(host: str, resolve=socket.getaddrinfo) -> None:
    """Refuses a host that is, or resolves to, a private or local address."""
    try:
        addresses = {info[4][0] for info in resolve(host, None)}
    except (socket.gaierror, UnicodeError) as err:
        raise Refused(f"{host} does not resolve ({err}); check the address") from err
    private = sorted(a for a in addresses if not is_public(a))
    if not addresses or private:
        raise Refused(f"{host} is a private or local address ({', '.join(private)}); only public sites are fetched")


def reserve(now: float, next_at: float, interval: float) -> tuple[float, float]:
    """The pacing rule: a request starts at the host's next free moment, and
    the one after it no sooner than interval later. Returns (start, next)."""
    start = max(now, next_at)
    return start, start + interval


def robots_rules(text: str) -> urllib.robotparser.RobotFileParser:
    rules = urllib.robotparser.RobotFileParser()
    rules.parse(text.splitlines())
    return rules


def interval_for(host: str, rules: urllib.robotparser.RobotFileParser | None) -> float:
    """Seconds between two requests to host: the floor, what the host is
    known to ask for, or its Crawl-delay, whichever is longest (capped)."""
    current = config.settings()
    wanted = [current.request_gap_seconds, current.slow_sites.get(host, 0.0)]
    if rules is not None:
        delay = rules.crawl_delay(config.ROBOTS_AGENT)
        if delay:
            wanted.append(min(float(delay), current.crawl_delay_max_seconds))
    return max(wanted)


DISALLOW_ALL = "User-agent: *\nDisallow: /\n"
ALLOW_ALL = ""


def retry_after(value: str | None, now: float) -> float:
    """Seconds a Retry-After header asks for (a number or a date), 60 if unsaid."""
    if not value:
        return 60.0
    value = value.strip()
    if value.isdigit():
        return float(value)
    try:
        return max(0.0, email.utils.parsedate_to_datetime(value).timestamp() - now)
    except (TypeError, ValueError):
        return 60.0


class Fetcher:
    """Fetches public web pages politely. Safe to share between threads."""

    def __init__(self, db_path=None, client: httpx.Client | None = None, clock=time.time, sleep=time.sleep,
                 resolve=socket.getaddrinfo):
        self.db = store.connect(db_path)
        self.client = client or httpx.Client(follow_redirects=False,
                                             headers={"User-Agent": config.USER_AGENT})
        self.clock, self.sleep, self.resolve = clock, sleep, resolve
        self._db_lock = threading.Lock()
        self._host_locks: dict[str, threading.Lock] = {}

    def get(self, url: str, fresh_for: float = 0.0) -> Page:
        """Fetches url, following up to five redirects, each one checked.

        fresh_for: a copy fetched less than this many seconds ago is returned
        without asking the site; a kept copy is otherwise revalidated."""
        for _ in range(6):
            parts = urllib.parse.urlsplit(url)
            if parts.scheme not in ("http", "https") or not parts.hostname:
                raise Refused(f"{url} is not a web address (http or https)")
            host = parts.hostname.lower()
            check_public(host, self.resolve)
            cached = self._cached(url)
            if cached and fresh_for and self.clock() - cached[5] < fresh_for:
                return Page(url, 200, cached[4], cached[3] or "", cached=True)
            rules = self._robots(parts.scheme, host)
            if not rules.can_fetch(config.ROBOTS_AGENT, url):
                raise Refused(f"{host}'s robots.txt does not allow fetching {parts.path or '/'}; use another source")
            headers = {}
            if cached and cached[1]:
                headers["If-None-Match"] = cached[1]
            if cached and cached[2]:
                headers["If-Modified-Since"] = cached[2]
            status, response_headers, body = self._request(host, url, headers, interval_for(host, rules))
            if status in (301, 302, 303, 307, 308) and response_headers.get("location"):
                url = urllib.parse.urljoin(url, response_headers["location"])
                continue
            if status == 304 and cached:
                self._store(url, cached[1], cached[2], cached[3], cached[4])
                return Page(url, 200, cached[4], cached[3] or "", cached=True)
            if status in (429, 503):
                wait = min(retry_after(response_headers.get("retry-after"), self.clock()),
                           config.settings().retry_after_max_seconds)
                self._delay_host(host, wait)
                raise Refused(f"{host} asked to slow down (HTTP {status}); it is left alone for {int(wait)} s")
            if status >= 400:
                raise Refused(f"{url} answered HTTP {status}")
            content_type = response_headers.get("content-type", "")
            if not content_type.lower().startswith(TEXT_TYPES):
                raise Refused(f"{url} is {content_type or 'not text'}, not a web page or feed")
            if fresh_for or response_headers.get("etag") or response_headers.get("last-modified"):
                self._store(url, response_headers.get("etag"), response_headers.get("last-modified"), content_type, body)
            return Page(url, status, body, content_type)
        raise Refused(f"{url} redirects more than five times")

    # --- robots.txt -------------------------------------------------------

    def _robots(self, scheme: str, host: str) -> urllib.robotparser.RobotFileParser:
        with self._db_lock:
            row = self.db.execute("SELECT robots, robots_at FROM hosts WHERE host = ?", (host,)).fetchone()
        robots_ttl = config.settings().robots_hours * 3600
        if row and row["robots_at"] and self.clock() - row["robots_at"] < robots_ttl:
            return robots_rules(row["robots"] or "")
        text, ttl_left = ALLOW_ALL, robots_ttl
        try:
            url = f"{scheme}://{host}/robots.txt"
            for _ in range(5):
                status, headers, body = self._request(host, url, {}, interval_for(host, None), robots=True)
                if status not in (301, 302, 303, 307, 308) or not headers.get("location"):
                    break
                url = urllib.parse.urljoin(url, headers["location"])
                check_public(urllib.parse.urlsplit(url).hostname or "", self.resolve)
            if status == 200:
                text = body.decode("utf-8", errors="replace")
            elif status >= 500 or status == 429:
                # Unreachable robots.txt means: not now (RFC 9309), for an hour.
                text, ttl_left = DISALLOW_ALL, 3600
        except (httpx.HTTPError, Refused):
            text, ttl_left = DISALLOW_ALL, 3600
        with self._db_lock:
            self.db.execute(
                "INSERT INTO hosts (host, robots, robots_at) VALUES (?, ?, ?) "
                "ON CONFLICT (host) DO UPDATE SET robots = excluded.robots, robots_at = excluded.robots_at",
                (host, text, self.clock() - robots_ttl + ttl_left))
        return robots_rules(text)

    # --- pacing and the request itself ------------------------------------

    def _host_lock(self, host: str) -> threading.Lock:
        with self._db_lock:
            return self._host_locks.setdefault(host, threading.Lock())

    def _pace(self, host: str, interval: float) -> None:
        """Waits for the host's next free moment, reserving it across processes."""
        with self._db_lock:
            self.db.execute("BEGIN IMMEDIATE")
            try:
                row = self.db.execute("SELECT next_at FROM hosts WHERE host = ?", (host,)).fetchone()
                now = self.clock()
                start, following = reserve(now, row["next_at"] if row else 0.0, interval)
                if start - now > 60:
                    self.db.execute("ROLLBACK")
                    raise Refused(f"{host} asked to be left alone; try again in {int(start - now)} s")
                self.db.execute("INSERT INTO hosts (host, next_at) VALUES (?, ?) "
                                "ON CONFLICT (host) DO UPDATE SET next_at = excluded.next_at", (host, following))
                self.db.execute("COMMIT")
            except Refused:
                raise
            except BaseException:
                self.db.execute("ROLLBACK")
                raise
        if start > now:
            self.sleep(start - now)

    def _delay_host(self, host: str, seconds: float) -> None:
        with self._db_lock:
            self.db.execute("INSERT INTO hosts (host, next_at) VALUES (?, ?) "
                            "ON CONFLICT (host) DO UPDATE SET next_at = excluded.next_at", (host, self.clock() + seconds))

    def _request(self, host: str, url: str, headers: dict, interval: float, robots: bool = False):
        with self._host_lock(host):
            self._pace(host, interval)
            try:
                current = config.settings()
                limit = int(current.page_max_mb * 1_000_000)
                with self.client.stream("GET", url, headers=headers, timeout=current.request_timeout_seconds) as response:
                    body = bytearray()
                    if response.status_code == 200:
                        for chunk in response.iter_bytes():
                            body += chunk
                            if len(body) > limit:
                                raise Refused(f"{url} is larger than {current.page_max_mb:g} MB")
                    return response.status_code, {k.lower(): v for k, v in response.headers.items()}, bytes(body)
            except httpx.HTTPError as err:
                if robots:
                    raise
                raise Refused(f"{url} could not be fetched: {type(err).__name__} {err}".strip()) from err

    # --- the cache of listings --------------------------------------------

    def _cached(self, url: str):
        with self._db_lock:
            row = self.db.execute("SELECT url, etag, modified, type, body, fetched FROM http_cache WHERE url = ?",
                                  (url,)).fetchone()
        return tuple(row) if row else None

    def _store(self, url, etag, modified, content_type, body) -> None:
        with self._db_lock:
            self.db.execute("INSERT OR REPLACE INTO http_cache (url, etag, modified, type, body, fetched) "
                            "VALUES (?, ?, ?, ?, ?, ?)", (url, etag, modified, content_type, body, self.clock()))
