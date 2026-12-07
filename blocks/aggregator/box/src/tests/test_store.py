import shutil
import tempfile
import time
import unittest
from pathlib import Path

from aggregator import store


class NotableNewTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, folder)
        self.db = store.connect(Path(folder) / "aggregator.db")
        self.now = time.time()

    def story(self, title, score=0.6, shown=0, seen=0, age=3600, feeds=()):
        story = self.db.execute(
            "INSERT INTO stories (topic, score, title, first, last, shown, seen) VALUES ('t', ?, ?, ?, ?, ?, ?)",
            (score, title, self.now - age, self.now - age, shown, seen)).lastrowid
        for feed in feeds:
            self.db.execute("INSERT INTO items (feed_id, story, added) VALUES (?, ?, ?)", (feed, story, self.now))
        return story

    def test_only_unshown_unseen_recent_notable_stories_count(self):
        self.story("shown", shown=1)
        self.story("seen", seen=1)
        self.story("below notable", score=0.2)
        self.story("too old", age=3 * 86400)
        self.story("new")
        self.assertEqual([row["title"] for row in store.notable_new(self.db, self.now)], ["new"])

    def test_stories_come_newest_first_with_their_sources(self):
        self.story("first", score=0.9, feeds=(1, 1, 2))
        self.story("second", score=0.5)
        rows = store.notable_new(self.db, self.now)
        self.assertEqual([(row["title"], row["sources"]) for row in rows], [("second", 0), ("first", 2)])


if __name__ == "__main__":
    unittest.main()
