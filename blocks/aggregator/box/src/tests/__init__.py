"""The server's tests. They run at every build, where the box's own
settings file may hold the owner's values: every test starts from the
defaults instead, and a test of the settings points at a file of its own."""

from pathlib import Path

from aggregator import config

config.SETTINGS_FILE = Path("/nonexistent/aggregator-config.yaml")
