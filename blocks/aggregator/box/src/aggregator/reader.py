"""Miniflux, the feed reader inside the box, through its official
client. Miniflux keeps the feeds, fetches them on its own schedule (with
conditional requests) and keeps their entries; topics are its categories.
"""

import miniflux

from . import config


class ReaderError(Exception):
    """Miniflux refused or is not there; the message says what to do."""


DEFAULT_CATEGORY = "All"


class Reader:
    def __init__(self):
        try:
            key = config.MINIFLUX_KEY.read_text().strip()
        except OSError as err:
            raise ReaderError(f"the Miniflux key {config.MINIFLUX_KEY} cannot be read ({err.strerror}); the box was "
                              "not set up completely: the owner rebuilds it with `sudo claw abilities rebuild aggregator`") from err
        self.client = miniflux.Client(config.MINIFLUX_URL, api_key=key, timeout=60, user_agent="claw-aggregator")

    def _call(self, what: str, method, *args, **kwargs):
        try:
            return method(*args, **kwargs)
        except miniflux.AccessUnauthorized as err:
            raise ReaderError(f"Miniflux refused the key while {what}; the owner rebuilds the box "
                              "(`sudo claw abilities rebuild aggregator`), which sets the key up again") from err
        except miniflux.ResourceNotFound as err:
            raise ReaderError(f"not found while {what}: {err.get_error_reason()}") from err
        except miniflux.ClientError as err:
            raise ReaderError(f"Miniflux could not finish {what}: {err.get_error_reason()}") from err
        except OSError as err:  # requests' connection errors are OSErrors
            raise ReaderError(f"Miniflux does not answer ({type(err).__name__}) while {what}; it restarts by itself, "
                              "try again in a minute") from err

    # --- feeds ------------------------------------------------------------

    def feeds(self) -> list[dict]:
        return self._call("listing the feeds", self.client.get_feeds)

    def feed(self, feed_id: int) -> dict:
        return self._call(f"reading feed {feed_id}", self.client.get_feed, feed_id)

    def category_id(self, topic: str | None) -> int:
        """Miniflux's category for a topic, made if missing."""
        title = (topic or DEFAULT_CATEGORY).strip() or DEFAULT_CATEGORY
        for category in self._call("listing the categories", self.client.get_categories):
            if category["title"].casefold() == title.casefold():
                return category["id"]
        return self._call(f"making the category {title}", self.client.create_category, title)["id"]

    def discover(self, url: str) -> list[dict]:
        try:
            return self.client.discover(url)
        except miniflux.ClientError as err:
            if err.status_code in (400, 404):
                return []
            raise ReaderError(f"Miniflux could not look for feeds on {url}: {err.get_error_reason()}") from err
        except OSError as err:
            raise ReaderError(f"Miniflux does not answer ({type(err).__name__}); try again in a minute") from err

    def subscribe(self, feed_url: str, topic: str | None) -> int:
        return self._call(f"subscribing to {feed_url}", self.client.create_feed, feed_url,
                          category_id=self.category_id(topic))

    def unsubscribe(self, feed_id: int) -> None:
        self._call(f"removing feed {feed_id}", self.client.delete_feed, feed_id)

    def refresh(self, feed_id: int) -> None:
        self._call(f"refreshing feed {feed_id}", self.client.refresh_feed, feed_id)

    def import_opml(self, opml: str) -> str:
        return self._call("importing the OPML file", self.client.import_feeds, opml).get("message", "imported")

    # --- entries ----------------------------------------------------------

    def entries_after(self, entry_id: int, limit: int = 250) -> list[dict]:
        """Entries newer than entry_id, oldest first."""
        return self._call("reading new entries", self.client.get_entries, after_entry_id=entry_id,
                          order="id", direction="asc", limit=limit)["entries"]

    def search(self, text: str, limit: int, after: float | None = None) -> list[dict]:
        kwargs = {"search": text, "order": "published_at", "direction": "desc", "limit": limit}
        if after:
            kwargs["published_after"] = int(after)
        return self._call("searching the entries", self.client.get_entries, **kwargs)["entries"]

    def entry(self, entry_id: int) -> dict:
        return self._call(f"reading entry {entry_id}", self.client.get_entry, entry_id)

    def star(self, entry_id: int) -> None:
        if not self.entry(entry_id).get("starred"):
            self._call(f"starring entry {entry_id}", self.client.toggle_bookmark, entry_id)
