"""Gives the server its Miniflux key: run by the recipe, as the agent user,
once Miniflux is up (python -m aggregator.bootstrap).

Miniflux makes its admin at start from the password file the recipe wrote.
This keeps the key file if Miniflux still takes its key, and otherwise
makes a new key with the admin's password and writes it. The recipe then
protects both files, so only the owner changes them.
"""

import sys
import time
import urllib.request

import miniflux

from . import config

ADMIN = "claw"


def key_works(key: str) -> bool:
    try:
        miniflux.Client(config.MINIFLUX_URL, api_key=key, timeout=10).me()
        return True
    except miniflux.AccessUnauthorized:
        return False


def main() -> int:
    for _ in range(60):
        try:
            with urllib.request.urlopen(config.MINIFLUX_URL + "/healthcheck", timeout=5) as answer:
                if answer.read().strip() == b"OK":
                    break
        except OSError:
            pass
        time.sleep(1)
    else:
        print("Miniflux did not start within a minute", file=sys.stderr)
        return 1
    key_file = config.MINIFLUX_KEY
    if key_file.exists() and key_works(key_file.read_text().strip()):
        print("the Miniflux key works")
        return 0
    password = (key_file.parent / "admin-password").read_text().strip()
    admin = miniflux.Client(config.MINIFLUX_URL, username=ADMIN, password=password, timeout=10)
    key = admin.create_api_key(f"Claw aggregator {time.strftime('%Y-%m-%d %H:%M:%S')}")["token"]
    key_file.write_text(key + "\n")
    key_file.chmod(0o600)
    print("made a new Miniflux key")
    return 0


if __name__ == "__main__":
    sys.exit(main())
