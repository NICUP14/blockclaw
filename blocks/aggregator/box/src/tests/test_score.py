import unittest

import numpy as np

from aggregator import score


def unit(*values):
    vector = np.array(values, dtype=np.float32)
    return vector / np.linalg.norm(vector)


class ScoreTest(unittest.TestCase):
    def test_keywords_match_whole_words_without_case_or_accents(self):
        text = "The Café opens a solar plant; grid prices fall"
        self.assertEqual(score.keyword_hits(text, ["cafe", "solar plant", "grid", "price", "plan"]),
                         ["cafe", "solar plant", "grid"])

    def test_the_best_topic_wins_and_says_why(self):
        topics = [score.Topic("energy", "energy", ["solar"], vector=unit(1, 0, 0)),
                  score.Topic("sport", "sport", [], vector=unit(0, 1, 0))]
        verdict = score.judge(unit(0.9, 0.1, 0), "A solar farm", "en", topics)
        self.assertEqual(verdict.topic, "energy")
        self.assertIn("mentions solar", verdict.why)
        self.assertGreater(verdict.score, 0.9)

    def test_a_topic_ignores_items_in_languages_it_does_not_take(self):
        topics = [score.Topic("energy", "energy", languages=["fr"], vector=unit(1, 0, 0))]
        self.assertIsNone(score.judge(unit(1, 0, 0), "", "en", topics).topic)
        self.assertEqual(score.judge(unit(1, 0, 0), "", "fr", topics).topic, "energy")

    def test_weights_scale_the_score_within_bounds(self):
        topic = score.Topic("t", "t", weight=2.0, vector=unit(1, 0, 0))
        self.assertEqual(score.judge(unit(1, 0, 0), "", None, [topic]).score, 1.0)
        low = score.judge(unit(1, 1, 0), "", None, [topic], source_weight=0.3)
        self.assertAlmostEqual(low.score, round(0.7071 * 2 * 0.3, 3), places=2)
        self.assertIn("source weight 0.30", low.why)

    def test_feedback_moves_a_topic_towards_relevant_items(self):
        base = score.topic_vector(unit(1, 0, 0), np.zeros((0, 3)), np.zeros((0, 3)), np.zeros((0, 3)))
        moved = score.topic_vector(unit(1, 0, 0), np.zeros((0, 3)), np.array([unit(0, 1, 0)]), np.array([unit(0, 0, 1)]))
        self.assertGreater(float(moved @ unit(0, 1, 0)), float(base @ unit(0, 1, 0)))
        self.assertLess(float(moved @ unit(0, 0, 1)), 0)
        self.assertAlmostEqual(float(np.linalg.norm(moved)), 1.0, places=5)

    def test_copies_are_found_by_simhash(self):
        text = "Parliament passes the budget after a long night of debate over spending and taxes"
        copy = score.simhash(text + ".")
        other = score.simhash("A football club signs a new striker from the second division")
        recent = [(1, other), (2, score.simhash(text))]
        self.assertEqual(score.duplicate_of(copy, recent, 4), 2)
        self.assertIsNone(score.duplicate_of(other ^ 0xFFFF, [(2, score.simhash(text))], 4))

    def test_items_join_the_nearest_story_if_close_enough(self):
        stories = [(1, unit(1, 0, 0)), (2, unit(0.8, 0.6, 0))]
        self.assertEqual(score.nearest_story(unit(0.79, 0.61, 0), stories, 0.72), 2)
        self.assertIsNone(score.nearest_story(unit(0, 0, 1), stories, 0.72))
        merged = score.merge(unit(1, 0, 0), 1, unit(0, 1, 0))
        self.assertAlmostEqual(float(merged @ unit(1, 1, 0)), 1.0, places=5)

    def test_more_sources_lift_a_story_a_little(self):
        self.assertEqual(score.story_score(0.5, 1), 0.5)
        self.assertGreater(score.story_score(0.5, 5), 0.5)
        self.assertLess(score.story_score(0.5, 5), 0.6)
        self.assertEqual(score.story_score(0.99, 100), 1.0)


if __name__ == "__main__":
    unittest.main()
