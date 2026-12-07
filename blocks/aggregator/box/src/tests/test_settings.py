import tempfile
import unittest
from pathlib import Path
from unittest import mock

from aggregator import config, pipeline


class SettingsTest(unittest.TestCase):
    def test_the_default_file_holds_every_setting_at_its_default(self):
        current = config.parse(config.default_text())
        self.assertEqual(current.problems, [])
        self.assertEqual(current.written, set(config.SETTINGS))
        for key, setting in config.SETTINGS.items():
            self.assertEqual(getattr(current, key), setting.default, key)

    def test_the_default_file_fits_in_one_protected_write(self):
        self.assertLess(len(config.default_text()), config.WRITE_LIMIT)

    def test_every_default_is_within_its_own_range(self):
        for key, setting in config.SETTINGS.items():
            values = setting.default.values() if isinstance(setting.default, dict) else [setting.default]
            for value in values:
                self.assertTrue(setting.low <= value <= setting.high, key)

    def test_the_file_is_read_over_the_defaults(self):
        current = config.parse("score_every_minutes: 60\nnotable: 0.5\nslow_sites: {Example.com: 10}\n")
        self.assertEqual(current.problems, [])
        self.assertEqual(current.score_every_minutes, 60)
        self.assertEqual(current.notable, 0.5)
        self.assertEqual(current.slow_sites, {"example.com": 10.0})
        self.assertEqual(current.candidate, 0.35)

    def test_a_whole_number_is_taken_where_a_number_is_wanted(self):
        current = config.parse("request_gap_seconds: 2\n")
        self.assertEqual(current.request_gap_seconds, 2.0)
        self.assertIsInstance(current.request_gap_seconds, float)

    def test_a_bad_value_keeps_its_default_and_says_why(self):
        current = config.parse("score_every_minutes: 1\nretention_days: 30.5\nnotable: yes\n"
                               "slow_sites: [example.com]\nfeeds_at_once: '4'\n")
        self.assertEqual(current.score_every_minutes, 30)
        self.assertEqual(current.retention_days, 90)
        self.assertEqual(current.notable, 0.45)
        self.assertEqual(current.slow_sites, {"api.gdeltproject.org": 5.0})
        self.assertEqual(current.feeds_at_once, 4)
        self.assertEqual(len(current.problems), 5)
        self.assertIn("score_every_minutes: 1 should be a whole number from 5 to 1440; the default is in force",
                      current.problems)

    def test_an_unknown_setting_is_ignored_and_reported(self):
        current = config.parse("score_evry_minutes: 60\n")
        self.assertEqual(current.score_every_minutes, 30)
        self.assertEqual(current.problems, ["score_evry_minutes is not a setting; it is ignored"])

    def test_a_broken_file_leaves_every_default_in_force(self):
        for text in ("score_every_minutes: [60\n", "- 60\n"):
            current = config.parse(text)
            self.assertEqual(current.score_every_minutes, 30)
            self.assertEqual(len(current.problems), 1, text)
        self.assertEqual(config.parse(None).problems, [])
        self.assertEqual(config.parse("").problems, [])

    def test_a_changed_file_is_read_again(self):
        folder = Path(tempfile.mkdtemp())
        self.addCleanup(lambda: __import__("shutil").rmtree(folder))
        file = folder / "config.yaml"
        with mock.patch.object(config, "SETTINGS_FILE", file), mock.patch("sys.stderr"):
            self.assertTrue(config.write_defaults())
            self.assertFalse(config.write_defaults())
            self.assertEqual(config.settings().notable, 0.45)
            file.write_text("notable: 0.6\nsurprise: 1\n")
            self.assertEqual(config.settings().notable, 0.6)
            self.assertEqual(config.settings().problems, ["surprise is not a setting; it is ignored"])
            file.unlink()
            self.assertEqual(config.settings().notable, 0.45)

    def test_miniflux_gets_its_settings_from_ours(self):
        current = config.parse("feeds_every_minutes: 60\nfeeds_per_site: 2\n")
        self.assertEqual(config.miniflux_environment(current), {
            "POLLING_FREQUENCY": "60", "SCHEDULER_ROUND_ROBIN_MIN_INTERVAL": "60",
            "POLLING_LIMIT_PER_HOST": "2", "WORKER_POOL_SIZE": "4"})


class DueTest(unittest.TestCase):
    HALF_HOUR = 30 * 60

    def test_a_run_is_due_once_in_each_period(self):
        start = 1000 * self.HALF_HOUR
        self.assertFalse(pipeline.due(start, start + 5 * 60, 30))
        self.assertFalse(pipeline.due(start, start + 25 * 60, 30))
        self.assertTrue(pipeline.due(start, start + self.HALF_HOUR, 30))

    def test_the_timer_jitter_does_not_skip_a_run(self):
        start = 1000 * self.HALF_HOUR
        self.assertTrue(pipeline.due(start + 2, start + self.HALF_HOUR, 30))
        self.assertTrue(pipeline.due(start, start + self.HALF_HOUR - 1, 30))

    def test_runs_fall_on_the_clock_whenever_the_first_was(self):
        start = 1000 * self.HALF_HOUR
        self.assertTrue(pipeline.due(start + 15 * 60, start + self.HALF_HOUR, 30))

    def test_a_missed_run_is_made_at_the_next_tick(self):
        self.assertTrue(pipeline.due(0, 1_000_000, 30))

    def test_a_longer_interval_skips_ticks(self):
        ticks = range(0, 3 * 3600 + 1, config.TICK_MINUTES * 60)
        last, runs = -10 ** 9, []
        for now in ticks:
            if pipeline.due(last, now, 60):
                last = now
                runs.append(now)
        self.assertEqual(runs, [0, 3600, 7200, 10800])
