import tempfile
import unittest
from pathlib import Path

import httpx

from aggregator import config, polite
from aggregator.polite import Fetcher, Refused


def public(host, port):
    return [(None, None, None, None, ("93.184.215.14", 0))]


class Clock:
    def __init__(self):
        self.now = 1_000_000.0
        self.slept = []

    def __call__(self):
        return self.now

    def sleep(self, seconds):
        self.slept.append(round(seconds, 3))
        self.now += seconds


class Site:
    """A fake web: robots.txt and pages, recording every request."""

    def __init__(self, robots="User-agent: *\nDisallow: /private\n", robots_status=200):
        self.robots, self.robots_status = robots, robots_status
        self.requests = []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append((request.url.path, dict(request.headers)))
        if request.url.path == "/robots.txt":
            return httpx.Response(self.robots_status, text=self.robots)
        if request.url.path == "/moved":
            return httpx.Response(301, headers={"location": "/page"})
        if request.url.path == "/busy":
            return httpx.Response(429, headers={"retry-after": "120"})
        if request.headers.get("if-none-match") == '"v1"':
            return httpx.Response(304)
        return httpx.Response(200, text="<html><p>hello</p></html>",
                              headers={"content-type": "text/html; charset=utf-8", "etag": '"v1"'})


class PoliteTest(unittest.TestCase):
    def fetcher(self, site, clock):
        folder = tempfile.mkdtemp()
        self.addCleanup(lambda: __import__("shutil").rmtree(folder))
        client = httpx.Client(transport=httpx.MockTransport(site), headers={"User-Agent": config.USER_AGENT})
        return Fetcher(Path(folder) / "db", client=client, clock=clock, sleep=clock.sleep, resolve=public)

    def test_robots_txt_is_asked_once_and_obeyed(self):
        site, clock = Site(), Clock()
        fetcher = self.fetcher(site, clock)
        self.assertEqual(fetcher.get("https://example.com/page").text(), "<html><p>hello</p></html>")
        with self.assertRaisesRegex(Refused, "robots.txt does not allow"):
            fetcher.get("https://example.com/private/x")
        self.assertEqual([path for path, _ in site.requests].count("/robots.txt"), 1)

    def test_an_unreachable_robots_txt_means_not_now(self):
        site, clock = Site(robots_status=503), Clock()
        with self.assertRaisesRegex(Refused, "robots.txt does not allow"):
            self.fetcher(site, clock).get("https://example.com/page")

    def test_a_missing_robots_txt_allows_everything(self):
        site, clock = Site(robots_status=404), Clock()
        self.assertEqual(self.fetcher(site, clock).get("https://example.com/private/x").status, 200)

    def test_requests_to_one_site_are_paced(self):
        site, clock = Site(), Clock()
        fetcher = self.fetcher(site, clock)
        for _ in range(3):
            fetcher.get("https://example.com/page")
        # robots.txt, then three pages: each at least half a second after the one before.
        self.assertEqual(clock.slept, [0.5, 0.5, 0.5])

    def test_crawl_delay_slows_the_pace(self):
        site, clock = Site(robots="User-agent: *\nCrawl-delay: 3\n"), Clock()
        fetcher = self.fetcher(site, clock)
        fetcher.get("https://example.com/a")
        fetcher.get("https://example.com/b")
        self.assertEqual(clock.slept, [0.5, 3.0])

    def test_kept_listings_are_revalidated_or_served_fresh(self):
        site, clock = Site(), Clock()
        fetcher = self.fetcher(site, clock)
        fetcher.get("https://example.com/page", fresh_for=1800)
        clock.now += 60
        self.assertTrue(fetcher.get("https://example.com/page", fresh_for=1800).cached)
        self.assertEqual(len(site.requests), 2)
        clock.now += 3600
        page = fetcher.get("https://example.com/page", fresh_for=1800)
        self.assertTrue(page.cached)
        self.assertEqual(site.requests[-1][1].get("if-none-match"), '"v1"')

    def test_redirects_are_followed(self):
        site, clock = Site(), Clock()
        self.assertEqual(self.fetcher(site, clock).get("https://example.com/moved").url, "https://example.com/page")

    def test_a_site_that_asks_to_slow_down_is_left_alone(self):
        site, clock = Site(), Clock()
        fetcher = self.fetcher(site, clock)
        with self.assertRaisesRegex(Refused, "asked to slow down"):
            fetcher.get("https://example.com/busy")
        with self.assertRaisesRegex(Refused, "asked to be left alone"):
            fetcher.get("https://example.com/page")

    def test_private_addresses_are_refused(self):
        for address in ("127.0.0.1", "10.1.2.3", "192.168.1.1", "169.254.1.1", "::1", "fd00::1"):
            self.assertFalse(polite.is_public(address), address)
        self.assertTrue(polite.is_public("93.184.215.14"))
        with self.assertRaisesRegex(Refused, "private or local"):
            polite.check_public("x", resolve=lambda host, port: [(None, None, None, None, ("10.0.0.1", 0))])

    def test_the_pacing_rule(self):
        self.assertEqual(polite.reserve(10.0, 0.0, 0.5), (10.0, 10.5))
        self.assertEqual(polite.reserve(10.0, 12.0, 0.5), (12.0, 12.5))
        self.assertEqual(polite.interval_for("api.gdeltproject.org", None), 5.0)

    def test_retry_after_reads_seconds_and_dates(self):
        self.assertEqual(polite.retry_after("30", 0), 30.0)
        self.assertEqual(polite.retry_after(None, 0), 60.0)
        self.assertAlmostEqual(polite.retry_after("Thu, 01 Jan 1970 00:01:40 GMT", 0), 100.0)


if __name__ == "__main__":
    unittest.main()
