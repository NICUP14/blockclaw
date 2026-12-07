import unittest
from datetime import datetime, timezone

from aggregator import extract

LISTING = """<html><head><title>Latest</title>
<link rel="alternate" type="application/rss+xml" href="/feed.xml">
<link rel="stylesheet" href="/s.css"></head><body>
<a href="/2026/11/30/city-council-approves-new-tram-line">tram</a>
<a href="https://www.example.com/news/local/library-reopens-after-two-years-of-works.html#comments">library</a>
<a href="/news/article-1234567">id</a>
<a href="/tag/politics">tag</a>
<a href="/author/jane-doe-the-reporter-here">author</a>
<a href="/about">about</a>
<a href="/news/local">section</a>
<a href="https://other.example.org/2026/11/30/elsewhere-story-on-other-site">other site</a>
<a href="/images/2026/11/photo-of-the-tram.jpg">photo</a>
<a href="/2026/11/30/city-council-approves-new-tram-line">repeat</a>
<a href="mailto:desk@example.com">mail</a>
</body></html>"""

SITEMAP = b"""<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:news="http://www.google.com/schemas/sitemap-news/0.9">
<url><loc>https://example.com/a</loc><news:news><news:publication_date>2026-11-30T10:00:00+00:00</news:publication_date>
<news:title>First</news:title></news:news></url>
<url><loc>https://example.com/b</loc><lastmod>2026-11-29</lastmod></url>
</urlset>"""

INDEX = b"""<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<sitemap><loc>https://example.com/s1.xml</loc></sitemap><sitemap><loc>https://example.com/s2.xml</loc></sitemap>
</sitemapindex>"""


class ExtractTest(unittest.TestCase):
    def test_article_links_keep_same_site_articles_in_order(self):
        self.assertEqual(extract.article_links(LISTING, "https://example.com/news/"), [
            "https://example.com/2026/11/30/city-council-approves-new-tram-line",
            "https://www.example.com/news/local/library-reopens-after-two-years-of-works.html",
            "https://example.com/news/article-1234567",
        ])

    def test_listings_and_files_are_not_articles(self):
        for url in ("https://example.com/", "https://example.com/news/local", "https://example.com/tag/x-y-z-w",
                    "https://example.com/2026/11/report.pdf", "https://example.com/search?q=a-b-c-d"):
            self.assertFalse(extract.article_like(url), url)

    def test_feed_links_are_found_on_a_page(self):
        self.assertEqual(extract.feed_links(LISTING, "https://example.com/news/"), ["https://example.com/feed.xml"])

    def test_a_news_sitemap_gives_pages_dates_and_titles(self):
        pages, children = extract.sitemap(SITEMAP)
        self.assertEqual([p.url for p in pages], ["https://example.com/a", "https://example.com/b"])
        self.assertEqual(pages[0].title, "First")
        self.assertEqual(pages[0].published, datetime(2026, 11, 30, 10, tzinfo=timezone.utc).timestamp())
        self.assertIsNotNone(pages[1].published)
        self.assertEqual(children, [])

    def test_a_sitemap_index_gives_its_sitemaps(self):
        self.assertEqual(extract.sitemap(INDEX), ([], ["https://example.com/s1.xml", "https://example.com/s2.xml"]))

    def test_broken_xml_gives_nothing(self):
        self.assertEqual(extract.sitemap(b"not xml at all"), ([], []))

    def test_robots_names_its_sitemaps(self):
        text = "User-agent: *\nDisallow: /private\nSitemap: https://example.com/news-sitemap.xml\nsitemap:https://example.com/s.xml"
        self.assertEqual(extract.robots_sitemaps(text), ["https://example.com/news-sitemap.xml", "https://example.com/s.xml"])

    def test_plain_text_of_a_fragment(self):
        self.assertEqual(extract.plain("<p>One <b>two</b></p>\n<p>three</p>", 9), "One two t")
        self.assertEqual(extract.plain("   "), "")


if __name__ == "__main__":
    unittest.main()
