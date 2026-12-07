# Recipe of a box: recipe.sh in its folder. Claw runs it
# as root in a fresh instance, after the base setup every box gets,
# with `bash -euo pipefail`: the first failing command stops the build, and
# doctor shows which.
#
# What Claw hands it:
#   CLAW_BOX            the box's name
#   CLAW_UID            the agent's user and group; servers run as them
#   CLAW_GID
#   CLAW_WORKSPACE      the shared workspace, at the same path as on the host;
#                       the instance reads all of it
#   CLAW_STATE          the box's state: its whole work folder and the
#                       agent user's home (settings, profiles, logins,
#                       caches, downloads, exports); kept on rebuild
#   CLAW_SHARE          the box's share folder, for files it hands on
#   CLAW_CACHE_DIR      where applications keep caches (inside the state)
# Those two folders are all the instance may write in the workspace: a
# program's output folder, download folder or data folder goes in the state.
#
# Everything is pinned: packages from the distribution, anything else by
# version and checksum. Nothing is installed when a server starts.

readonly VERSION=1.4.2
readonly SHA256=0000000000000000000000000000000000000000000000000000000000000000
readonly PORT=8080

apt-get update
apt-get install --yes --no-install-recommends ca-certificates curl python3 python3-venv

# A pinned download, checked before it is used.
curl --fail --location --silent --show-error --output /tmp/example.tar.gz \
    "https://example.com/releases/example-server-${VERSION}.tar.gz"
echo "${SHA256}  /tmp/example.tar.gz" | sha256sum --check --strict
install --directory /opt/example
tar --extract --gzip --file /tmp/example.tar.gz --directory /opt/example
rm /tmp/example.tar.gz

# The recipe runs as root, but the state is the agent's: folders there are
# made as the agent's user, so no file in the workspace is root's.
runuser --user "$(id --user --name "${CLAW_UID}")" -- \
    mkdir --parents "${CLAW_STATE}/example"

# Settings that say where the server connects or logs in are protected:
# read-only to everything in the instance, changed only by Claw after the
# owner's yes in chat. Name each such file or folder, relative to the state.
# A path that does not exist yet is protected once it is written.
claw-protect example/config.json

# The MCP server as a systemd unit named mcp-<name>, so the supervisor can
# restart it. It runs as the agent's user and listens on the port the
# manifest's url names; only the host reaches the instance.
cat >/etc/systemd/system/mcp-example.service <<UNIT
[Unit]
Description=Example MCP server
# Restart forever: by default systemd gives up after five quick failures.
StartLimitIntervalSec=0
After=network-online.target

[Service]
User=${CLAW_UID}
EnvironmentFile=/etc/claw/env
WorkingDirectory=${CLAW_STATE}
ExecStart=/opt/example/bin/example-server --host 0.0.0.0 --port ${PORT} --data ${CLAW_STATE}/example
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT
systemctl enable mcp-example.service

apt-get clean
