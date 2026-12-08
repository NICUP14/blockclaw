"""Where everything is, and the settings that tune the aggregator.

Everything it writes is in the box's state (CLAW_STATE, the agent
user's home); what it runs is in /opt/aggregator, installed by the recipe.

Every number the owner may want to change (timings, manners on the web,
scoring thresholds, retention, limits) is a setting: its default is here,
and the file config.yaml in the state, the server's own, is read over
them. The build writes the file with the defaults when it is missing and
protects it (claw-protect), so only the owner changes it, through
Claw. settings() reads it again whenever it changed, so a change applies
without a rebuild or a restart; Miniflux, which reads its settings only at
its start, is restarted by a path unit when the file changes (recipe.sh).

    python -m aggregator.config defaults    writes config.yaml if missing
    python -m aggregator.config miniflux    starts Miniflux with its settings
"""

import math
import os
import sys
import threading
from dataclasses import dataclass
from pathlib import Path
from types import SimpleNamespace

import yaml

STATE = Path(os.environ.get("CLAW_STATE") or Path.home())
DATABASE = STATE / "aggregator" / "aggregator.db"
# Made by the recipe and protected: only the owner changes them.
MINIFLUX_KEY = STATE / "miniflux" / "api-key"
SETTINGS_FILE = STATE / "config.yaml"
MINIFLUX_URL = "http://127.0.0.1:8080"
MINIFLUX_PROGRAM = "/usr/local/bin/miniflux"
SEARXNG_URL = "http://127.0.0.1:8888"
LOCAL_FEEDS_PORT = 8091
LOCAL_FEEDS_URL = f"http://127.0.0.1:{LOCAL_FEEDS_PORT}"
MODELS = Path(os.environ.get("AGGREGATOR_MODELS", "/opt/aggregator/models"))
EMBED_MODEL = MODELS / "embed"
WHISPER_MODEL = MODELS / "whisper"
# The workspace, read-only here: the state is <workspace>/state/<box>.
WORKSPACE = STATE.parent.parent
AUDIO_DIR = STATE / ".cache" / "aggregator-audio"

# Manners. The user agent names the program and nothing about its owner.
USER_AGENT = "Mozilla/5.0 (compatible; claw-aggregator/1.0; personal news reader)"
ROBOTS_AGENT = "claw-aggregator"

# The scorer's timer starts it this often; settings() decides whether a
# run is due (pipeline.due). Keep in step with aggregator-score.timer.
TICK_MINUTES = 5
# The protected-configuration write takes at most this much text, so the
# file with its comments must stay under it.
WRITE_LIMIT = 3000


@dataclass(frozen=True)
class Setting:
    default: object
    low: float
    high: float
    note: str


# The settings in the file's order, by section. A float setting takes any
# number, an integer one only a whole number, a mapping one host -> number.
SECTIONS: dict[str, dict[str, Setting]] = {
    "When": {
        "score_every_minutes": Setting(30, 5, 1440, "the scorer runs (new items scored, sites read)"),
        "site_every_minutes": Setting(30, 5, 1440, "a site or standing search is read again"),
        "feeds_every_minutes": Setting(30, 5, 1440, "Miniflux reads each feed"),
        "feeds_per_site": Setting(1, 1, 10, "Miniflux's requests at once to one site"),
        "feeds_at_once": Setting(4, 1, 16, "feeds Miniflux reads at once"),
    },
    "Manners on the web": {
        "request_gap_seconds": Setting(0.5, 0.1, 60, "between two requests to one site"),
        "crawl_delay_max_seconds": Setting(30.0, 1, 3600, "longest robots.txt Crawl-delay honoured"),
        "slow_sites": Setting({"api.gdeltproject.org": 5.0}, 0, 3600, "seconds between requests, by host"),
        "retry_after_max_seconds": Setting(3600.0, 60, 86400, "longest Retry-After honoured"),
        "robots_hours": Setting(24.0, 1, 168, "robots.txt is read again after"),
        "page_max_mb": Setting(5.0, 0.5, 100, "largest page or feed read"),
        "request_timeout_seconds": Setting(20.0, 5, 120, "one request"),
    },
    "Scoring (closeness from 0 to 1)": {
        "candidate": Setting(0.35, 0, 1, "read in full and put in a story"),
        "notable": Setting(0.45, 0, 1, "counted by check, led with by digest"),
        "same_story": Setting(0.72, 0, 1, "items this similar are one story"),
        "story_hours": Setting(72.0, 1, 720, "a new item joins a story no older"),
        "duplicate_bits": Setting(4, 0, 16, "simhashes this close are one text"),
        "keyword_bonus": Setting(0.08, 0, 1, "per keyword an item mentions"),
        "keyword_bonus_max": Setting(0.2, 0, 1, "all keywords together"),
        "own_topic_bonus": Setting(0.05, 0, 1, "an item from a feed filed under the topic"),
        "sources_bonus": Setting(0.03, 0, 0.2, "a story, per log of its sources"),
        "retention_days": Setting(90, 7, 3650, "items kept; starred ones always"),
        "topic_examples": Setting(200, 1, math.inf, "a topic learns from its newest verdicts"),
    },
    "Work per scorer run": {
        "entries_per_run": Setting(3000, 100, 100000, "new entries scored"),
        "fulltext_per_run": Setting(40, 0, 1000, "articles fetched in full"),
        "site_articles_per_run": Setting(10, 1, 100, "new articles read from one site"),
    },
    "Transcription": {
        "audio_max_minutes": Setting(30, 1, 300, "longest video without captions"),
        "whisper_threads": Setting(2, 1, 8, "processor threads for Whisper"),
    },
}
SETTINGS = {key: setting for section in SECTIONS.values() for key, setting in section.items()}


def _number(value: object) -> str:
    return str(value) if isinstance(value, int) else f"{value:g}"


def _render(value: object) -> str:
    if isinstance(value, dict):
        return "{" + ", ".join(f"{key}: {_number(number)}" for key, number in value.items()) + "}"
    return _number(value)


def default_text() -> str:
    """The file the build writes: every setting at its default, each with
    its comment."""
    lines = [
        "# The aggregator's settings. Only the owner changes this file: ask",
        "# Claw, which quotes the change for your yes. A setting left out or",
        "# out of range keeps its default; aggregator.config shows what is in",
        f"# force. Changes apply within {TICK_MINUTES} minutes, without a rebuild.",
    ]
    for title, section in SECTIONS.items():
        lines += ["", f"# {title}"]
        for key, setting in section.items():
            lines.append(f"{key}: {_render(setting.default)}".ljust(37) + f" # {setting.note}")
    return "\n".join(lines) + "\n"


def _check(key: str, value: object) -> tuple[object, str | None]:
    """The value to use for key, and what was wrong with the file's, if
    anything."""
    setting = SETTINGS[key]
    span = (f"of at least {_number(setting.low)}" if setting.high == math.inf
            else f"from {_number(setting.low)} to {_number(setting.high)}")

    def number(found: object, integer: bool) -> object | None:
        if isinstance(found, bool) or not isinstance(found, (int, float)) or (integer and not isinstance(found, int)):
            return None
        return found if setting.low <= found <= setting.high else None

    if isinstance(setting.default, dict):
        if not isinstance(value, dict):
            return setting.default, f"{key} should be a list of host: seconds, as {_render(setting.default)}"
        kept = {}
        for host, seconds in value.items():
            if not isinstance(host, str) or number(seconds, False) is None:
                return setting.default, f"{key}: {host}: {seconds!r} should be seconds {span}"
            kept[host.lower()] = float(seconds)
        return kept, None
    integer = isinstance(setting.default, int)
    if number(value, integer) is None:
        kind = "a whole number" if integer else "a number"
        return setting.default, f"{key}: {value!r} should be {kind} {span}"
    return (value if integer else float(value)), None


def parse(text: str | None) -> SimpleNamespace:
    """The settings in force for the file's text (None: no file): the
    defaults, with the file's good values over them. Its problems, each a
    line for the owner, are in .problems; a bad value keeps the default."""
    values = {key: setting.default for key, setting in SETTINGS.items()}
    problems: list[str] = []
    found = {}
    if text is not None:
        try:
            found = yaml.safe_load(text)
        except yaml.YAMLError as err:
            found = {}
            problems.append(f"the file is not valid YAML, so every default is in force: {' '.join(str(err).split())}")
        if found is None:
            found = {}
        if not isinstance(found, dict):
            problems.append("the file should be a list of setting: value lines, so every default is in force")
            found = {}
    for key, value in found.items():
        if key not in SETTINGS:
            problems.append(f"{key} is not a setting; it is ignored")
            continue
        values[key], problem = _check(key, value)
        if problem:
            problems.append(problem + "; the default is in force")
    return SimpleNamespace(**values, problems=problems, written=set(found) & set(SETTINGS))


_lock = threading.Lock()
_loaded: dict = {"stamp": object(), "settings": None}


def settings() -> SimpleNamespace:
    """The settings in force, read again whenever the file changed. Its
    problems are written to the log once per change."""
    try:
        status = SETTINGS_FILE.stat()
        stamp = (status.st_mtime_ns, status.st_size, status.st_ino)
    except OSError:
        stamp = None
    with _lock:
        if _loaded["settings"] is None or stamp != _loaded["stamp"]:
            try:
                text = SETTINGS_FILE.read_text(encoding="utf-8") if stamp else None
            except (OSError, UnicodeError) as err:
                text = None
                current = parse(None)
                current.problems.append(f"{SETTINGS_FILE} cannot be read ({err}); every default is in force")
            else:
                current = parse(text)
            for problem in current.problems:
                print(f"settings: {problem}", file=sys.stderr, flush=True)
            _loaded.update(stamp=stamp, settings=current)
        return _loaded["settings"]


def write_defaults() -> bool:
    """Writes the settings file with the defaults if there is none. The
    recipe runs it before it protects the file."""
    if SETTINGS_FILE.exists():
        return False
    SETTINGS_FILE.write_text(default_text(), encoding="utf-8")
    return True


def miniflux_environment(current: SimpleNamespace) -> dict[str, str]:
    """Miniflux's own settings, from ours: it reads them from its
    environment, once, at its start."""
    every = str(current.feeds_every_minutes)
    return {"POLLING_FREQUENCY": every, "SCHEDULER_ROUND_ROBIN_MIN_INTERVAL": every,
            "POLLING_LIMIT_PER_HOST": str(current.feeds_per_site), "WORKER_POOL_SIZE": str(current.feeds_at_once)}


def main(argv: list[str]) -> int:
    if argv == ["defaults"]:
        print(f"{SETTINGS_FILE}: " + ("written with the defaults" if write_defaults() else "kept"))
        return 0
    if argv == ["miniflux"]:
        environment = dict(os.environ, **miniflux_environment(settings()))
        os.execve(MINIFLUX_PROGRAM, [MINIFLUX_PROGRAM], environment)
    print("usage: python -m aggregator.config defaults | miniflux", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
