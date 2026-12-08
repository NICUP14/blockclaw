import shutil
import tempfile
import time
import unittest
from pathlib import Path

from aggregator import store


class NotableSinceTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, folder)
        self.db = store.connect(Path(folder) / "aggregator.db")
        self.now = time.time()

    def story(self, title, score=0.6, shown=0, seen=0, age=3600, changed=None, feeds=(), topic="t"):
        changed = age if changed is None else changed
        story = self.db.execute(
            "INSERT INTO stories (topic, score, title, first, last, shown, seen) VALUES (?, ?, ?, ?, ?, ?, ?)",
            (topic, score, title, self.now - age, self.now - changed, shown, seen)).lastrowid
        for feed in feeds:
            self.db.execute("INSERT INTO items (feed_id, story, added) VALUES (?, ?, ?)", (feed, story, self.now))
        return story

    def titles(self, start, topic=None):
        return [row["title"] for row in store.notable_since(self.db, start, topic)]

    def test_only_unseen_notable_stories_that_changed_after_start_count(self):
        self.story("seen", seen=1)
        self.story("below notable", score=0.2)
        self.story("before start", age=3 * 3600)
        self.story("new")
        self.assertEqual(self.titles(self.now - 2 * 3600), ["new"])

    def test_a_story_that_grew_after_start_comes_back(self):
        self.story("older, carried by more sources since", age=3 * 3600, changed=600)
        self.assertEqual(self.titles(self.now - 2 * 3600), ["older, carried by more sources since"])

    def test_what_a_digest_showed_makes_no_difference(self):
        self.story("shown by a digest", shown=1)
        self.assertEqual(self.titles(self.now - 2 * 3600), ["shown by a digest"])

    def test_one_topic_may_be_asked_for(self):
        self.story("roads", topic="roads")
        self.story("ai", topic="ai")
        self.assertEqual(self.titles(self.now - 2 * 3600, "roads"), ["roads"])

    def test_stories_come_changed_last_first_with_their_sources(self):
        self.story("first", score=0.9, changed=60, feeds=(1, 1, 2))
        self.story("second", score=0.5, changed=600)
        rows = store.notable_since(self.db, self.now - 2 * 3600)
        self.assertEqual([(row["title"], row["sources"]) for row in rows], [("first", 2), ("second", 0)])

    def test_a_lower_or_higher_score_may_be_asked_for(self):
        self.story("barely", score=0.36)
        self.story("strong", score=0.9, age=400 * 24 * 3600)
        self.assertEqual(self.titles(0.0), ["strong"])
        self.assertEqual(sorted(row["title"] for row in store.notable_since(self.db, 0.0, None, 0.35)), ["barely", "strong"])
        self.assertEqual([row["title"] for row in store.notable_since(self.db, 0.0, None, 0.8)], ["strong"])

    def test_the_newest_story_given_back_as_since_is_not_listed_again(self):
        self.story("listed")
        newest = max(row["last"] for row in store.notable_since(self.db, 0.0))
        self.assertEqual(self.titles(store.since_time(store.as_since(newest))), [])


class SinceTest(unittest.TestCase):
    def test_since_is_a_date_and_time_with_its_hour(self):
        self.assertEqual(store.since_time("2025-12-07T10:05:00+02:00"), 1_765_094_700.0)

    def test_without_since_everything_counts(self):
        self.assertEqual(store.since_time(""), 0.0)

    def test_a_moment_as_check_says_it_is_a_since(self):
        self.assertAlmostEqual(store.since_time(store.as_since(1_765_094_700.25)), 1_765_094_700.25, places=5)

    def test_a_since_without_its_utc_offset_is_refused(self):
        with self.assertRaisesRegex(ValueError, "has no UTC offset"):
            store.since_time("2025-12-07T10:05:00")

    def test_a_since_that_is_not_a_time_is_refused(self):
        with self.assertRaisesRegex(ValueError, "is not a date and time"):
            store.since_time("yesterday")


if __name__ == "__main__":
    unittest.main()
