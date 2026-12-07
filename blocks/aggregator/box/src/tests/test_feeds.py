import unittest
import xml.etree.ElementTree as ElementTree

from aggregator import localfeeds, present, youtube


class LocalFeedTest(unittest.TestCase):
    def test_a_local_feed_is_valid_rss_with_the_text(self):
        document = localfeeds.rss("Example <News>", "https://example.com/", [
            {"url": "https://example.com/a?x=1&y=2", "title": "A & B", "summary": "s", "content": "one\n\ntwo",
             "published": 1_700_000_000}])
        channel = ElementTree.fromstring(document).find("channel")
        self.assertEqual(channel.findtext("title"), "Example <News>")
        item = channel.find("item")
        self.assertEqual(item.findtext("link"), "https://example.com/a?x=1&y=2")
        self.assertEqual(item.findtext("{http://purl.org/rss/1.0/modules/content/}encoded"), "<p>one</p><p>two</p>")


class YouTubeTest(unittest.TestCase):
    def test_video_ids_from_every_kind_of_address(self):
        for url in ("https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=10", "https://youtu.be/dQw4w9WgXcQ",
                    "https://m.youtube.com/shorts/dQw4w9WgXcQ", "https://www.youtube.com/embed/dQw4w9WgXcQ",
                    "dQw4w9WgXcQ"):
            self.assertEqual(youtube.video_id(url), "dQw4w9WgXcQ", url)
        self.assertIsNone(youtube.video_id("https://example.com/watch?v=dQw4w9WgXcQ"))

    def test_channels_and_playlists_have_feeds(self):
        self.assertEqual(youtube.feed_url("https://www.youtube.com/playlist?list=PLabc"),
                         "https://www.youtube.com/feeds/videos.xml?playlist_id=PLabc")
        self.assertEqual(youtube.feed_url("https://www.youtube.com/channel/UC" + "a" * 22 + "/videos"),
                         "https://www.youtube.com/feeds/videos.xml?channel_id=UC" + "a" * 22)
        self.assertIsNone(youtube.feed_url("https://www.youtube.com/@somebody"))

    def test_transcripts_are_paragraphs_with_time_marks(self):
        text = youtube.timed_paragraphs([(0, "hello"), (30.5, "there"), (61, "next  minute"), (125, "")])
        self.assertEqual(text, "[0:00] hello there\n\n[1:01] next minute")


class PresentTest(unittest.TestCase):
    def test_long_texts_come_in_parts(self):
        self.assertEqual(present.part("H", "abcdef", 0, 4), "H\n\nabcd\n\n[characters 0–4 of 6; call again with offset=4 for more]")
        self.assertEqual(present.part("H", "abcdef", 4, 4), "H\n\nef\n\n[characters 4–6 of 6; the end]")
        self.assertEqual(present.part("", "abc", 0, 10), "abc")

    def test_check_names_a_story_by_its_headline(self):
        row = {"id": 41, "title": "Edge banders  get AI calibration", "topic": "Woodworking", "score": 0.6234}
        self.assertEqual(present.headline(row, 3), "Edge banders get AI calibration — Woodworking, 0.62, 3 sources")
        self.assertEqual(present.headline(dict(row, topic=None), 1),
                         "Edge banders get AI calibration — no topic, 0.62, 1 source")

    def test_ages(self):
        self.assertEqual(present.ago(1000, 1000 + 7200), "2 h ago")
        self.assertEqual(present.ago(None), "never")


if __name__ == "__main__":
    unittest.main()
