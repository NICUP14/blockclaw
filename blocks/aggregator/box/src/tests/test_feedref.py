import unittest

from aggregator import feedref

FEEDS = [
    {"id": 23, "title": "Ars Technica", "feed_url": "https://feeds.arstechnica.com/arstechnica/index",
     "site_url": "https://arstechnica.com/"},
    {"id": 32, "title": "Hugging Face blog", "feed_url": "https://huggingface.co/blog/feed.xml",
     "site_url": "https://huggingface.co/blog"},
    {"id": 40, "title": "Woodshop Weekly", "feed_url": "http://localfeeds/sites/3.xml", "site_url": "https://woodshop.example.org/"},
    {"id": 41, "title": "cnc joinery", "feed_url": "http://localfeeds/queries/1.xml", "site_url": ""},
    {"id": 50, "title": "News", "feed_url": "https://a.example.com/rss", "site_url": "https://a.example.com/"},
    {"id": 51, "title": "News", "feed_url": "https://b.example.com/rss", "site_url": "https://b.example.com/"},
]
LOCAL = {40: "https://woodshop.example.org/", 41: None}


class FindTest(unittest.TestCase):
    def test_a_feed_is_found_by_its_address_title_or_number(self):
        for ref in ("https://huggingface.co/blog/feed.xml", "http://www.huggingface.co/blog/feed.xml/",
                    "https://huggingface.co/blog", "hugging face BLOG", 32, "32"):
            self.assertEqual(feedref.find(FEEDS, ref, LOCAL)["id"], 32, ref)

    def test_a_site_is_found_by_the_page_it_follows(self):
        self.assertEqual(feedref.find(FEEDS, "woodshop.example.org", LOCAL)["id"], 40)
        self.assertEqual(feedref.find(FEEDS, "cnc joinery", LOCAL)["id"], 41)

    def test_no_match_or_several_say_so(self):
        with self.assertRaisesRegex(ValueError, "no followed feed is 'https://example.org/feed'"):
            feedref.find(FEEDS, "https://example.org/feed", LOCAL)
        with self.assertRaisesRegex(ValueError, r"'News' names 2 feeds: News — https://a.example.com/rss \(feed 50\)"):
            feedref.find(FEEDS, "News", LOCAL)
        with self.assertRaises(ValueError):
            feedref.find(FEEDS, 99, LOCAL)


class DescribeTest(unittest.TestCase):
    def test_a_feed_is_named_by_title_and_address_with_its_number(self):
        self.assertEqual(feedref.describe(FEEDS[0], LOCAL), "Ars Technica — https://feeds.arstechnica.com/arstechnica/index (feed 23)")
        self.assertEqual(feedref.describe(FEEDS[2], LOCAL), "Woodshop Weekly — https://woodshop.example.org/ (feed 40)")
        self.assertEqual(feedref.describe(FEEDS[3], LOCAL), "cnc joinery — a standing search (feed 41)")


class OnHostTest(unittest.TestCase):
    def test_a_site_whose_host_is_followed_is_found(self):
        self.assertEqual(feedref.on_host(FEEDS, "https://huggingface.co/blog", LOCAL)["id"], 32)
        self.assertEqual(feedref.on_host(FEEDS, "https://www.arstechnica.com/science/", LOCAL)["id"], 23)
        self.assertEqual(feedref.on_host(FEEDS, "https://woodshop.example.org/news/", LOCAL)["id"], 40)
        self.assertIsNone(feedref.on_host(FEEDS, "https://openai.com/news/", LOCAL))


if __name__ == "__main__":
    unittest.main()
