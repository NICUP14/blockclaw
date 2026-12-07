# Recipe of the web box. It runs as root in a fresh virtual machine,
# after the base setup that every box gets.
#
# What it sets up, each as a systemd service so the supervisor can restart it:
#   xvfb          a virtual display (:99) for the browser
#   mcp-browser   the Playwright MCP server driving Chromium on that display
#   x11vnc/novnc  the remote view of that display, for captchas and logins
#   searxng       a local metasearch engine, as an extra search source

readonly DISPLAY_NUMBER=:99
readonly SCREEN=1440x900x24
readonly MCP_PORT=8931
readonly VIEW_PORT=6080
readonly SEARXNG_PORT=8888
# SearXNG has no releases; it is pinned to a commit of its main branch.
readonly SEARXNG_COMMIT=ac80ddb032691c723bdf0ecb4ab71848036a6cb7

# Everything the browser keeps or saves is in the box's state, the
# one folder of the workspace it writes besides its share folder: the
# profile, so logins survive a rebuild, and downloads, screenshots and
# PDFs. The agent copies what it wants to hand on into the share folder.
# The recipe itself runs as root with root's own home: nothing it installs
# may leave root-owned files in the workspace.
readonly PROFILE_DIR="${CLAW_STATE}/chromium-profile"
readonly DOWNLOAD_DIR="${CLAW_STATE}/downloads"

apt-get update
apt-get install --yes --no-install-recommends \
    ca-certificates curl git \
    chromium xvfb openbox x11vnc novnc websockify dbus-x11 \
    fonts-liberation fonts-noto-core fonts-noto-color-emoji \
    nodejs npm \
    python3 python3-venv

# The Playwright MCP server, pinned with every package's hash by the
# lockfile in src/playwright-mcp/, install scripts off (the browser is
# Debian's chromium). To move the pin: change the version in that
# package.json, run `npm install --package-lock-only --ignore-scripts` in
# that folder, and keep both files.
install --directory /opt/playwright-mcp
cp "${CLAW_SRC}/playwright-mcp/package.json" "${CLAW_SRC}/playwright-mcp/package-lock.json" /opt/playwright-mcp/
npm ci --prefix /opt/playwright-mcp --ignore-scripts --omit=dev --no-audit --no-fund

# Folders in the state are made by the agent's user: they are the agent's,
# and root inside the virtual machine cannot own files there.
runuser --user "$(id --user --name "${CLAW_UID}")" -- mkdir --parents "${PROFILE_DIR}" "${DOWNLOAD_DIR}"

# Downloads go to the downloads folder in the state without a dialog.
install --directory /etc/chromium/policies/managed
cat >/etc/chromium/policies/managed/claw.json <<JSON
{
  "DownloadDirectory": "${DOWNLOAD_DIR}",
  "PromptForDownloadLocation": false,
  "PasswordManagerEnabled": false,
  "BrowserSignin": 0
}
JSON

# Each service restarts forever, two seconds apart: without
# StartLimitIntervalSec=0 systemd gives up after five quick failures, and
# nothing in the instance would start it again.
cat >/etc/systemd/system/xvfb.service <<UNIT
[Unit]
Description=Virtual display for the browser
StartLimitIntervalSec=0

[Service]
User=${CLAW_UID}
ExecStart=/usr/bin/Xvfb ${DISPLAY_NUMBER} -screen 0 ${SCREEN} -nolisten tcp
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

cat >/etc/systemd/system/openbox.service <<UNIT
[Unit]
Description=Window manager on the virtual display
StartLimitIntervalSec=0
After=xvfb.service
Requires=xvfb.service

[Service]
User=${CLAW_UID}
EnvironmentFile=/etc/claw/env
Environment=DISPLAY=${DISPLAY_NUMBER}
ExecStart=/usr/bin/openbox
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

# The MCP server. It is headed (the default) so that sites see a normal
# desktop browser, and it keeps one browser context for every connection,
# so the logged-in profile is shared and each task works in its own tab.
# It listens on every address of the VM, which only the host can reach:
# the VM's network port is isolated from every other instance's.
cat >/etc/systemd/system/mcp-browser.service <<UNIT
[Unit]
Description=Playwright MCP server
StartLimitIntervalSec=0
After=openbox.service network-online.target
Requires=xvfb.service

[Service]
User=${CLAW_UID}
EnvironmentFile=/etc/claw/env
Environment=DISPLAY=${DISPLAY_NUMBER}
WorkingDirectory=${CLAW_STATE}
ExecStart=/opt/playwright-mcp/node_modules/.bin/playwright-mcp \\
    --host 0.0.0.0 --port ${MCP_PORT} --allowed-hosts * \\
    --executable-path /usr/bin/chromium \\
    --user-data-dir ${PROFILE_DIR} \\
    --shared-browser-context \\
    --output-dir ${DOWNLOAD_DIR} \\
    --viewport-size 1440x900 \\
    --caps vision,pdf \\
    --image-responses allow
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

# The remote view. VNC itself listens on localhost only; noVNC serves it
# on the VM's network address, which only the host reaches. box.yaml
# exposes its port on the host's 127.0.0.1, at the same number after every
# rebuild, from where the owner reaches it (through Tailscale, say).
cat >/etc/systemd/system/x11vnc.service <<UNIT
[Unit]
Description=VNC server on the virtual display
StartLimitIntervalSec=0
After=xvfb.service
Requires=xvfb.service

[Service]
User=${CLAW_UID}
ExecStart=/usr/bin/x11vnc -display ${DISPLAY_NUMBER} -forever -shared -nopw -localhost -quiet
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

cat >/etc/systemd/system/novnc.service <<UNIT
[Unit]
Description=Browser-based remote view
StartLimitIntervalSec=0
After=x11vnc.service
Requires=x11vnc.service

[Service]
User=${CLAW_UID}
ExecStart=/usr/bin/websockify --web /usr/share/novnc ${VIEW_PORT} localhost:5900
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

# SearXNG, from its repository at a pinned commit, run straight from the
# checkout. Its Python packages are pinned with their hashes and installed
# from binary wheels only, so nothing unpinned is fetched and nothing is
# compiled. To move the pin: take requirements.txt from SearXNG at the new
# commit and run
#   uv pip compile requirements.txt --generate-hashes --python-version 3.13 \
#     --python-platform x86_64-manylinux_2_28 --only-binary :all: --no-header --no-annotate
# (Debian 13's Python is 3.13), and put the result in src/searxng/requirements.txt.
install --directory --owner="${CLAW_UID}" --group="${CLAW_GID}" /opt/searxng
cp "${CLAW_SRC}/searxng/requirements.txt" /opt/searxng/requirements.txt
runuser --user "$(id --user --name "${CLAW_UID}")" -- \
    env HOME=/opt/searxng XDG_CACHE_HOME="${CLAW_CACHE_DIR}" bash -euo pipefail <<SEARXNG
git init --quiet /opt/searxng/src
git -C /opt/searxng/src fetch --quiet --depth 1 https://github.com/searxng/searxng.git ${SEARXNG_COMMIT}
git -C /opt/searxng/src checkout --quiet FETCH_HEAD
python3 -m venv /opt/searxng/venv
/opt/searxng/venv/bin/python -m pip install --quiet --no-input \
    --require-hashes --only-binary=:all: --no-deps --requirement /opt/searxng/requirements.txt
SEARXNG

install --directory /etc/searxng
cat >/etc/searxng/settings.yml <<YAML
use_default_settings: true
server:
  bind_address: 127.0.0.1
  port: ${SEARXNG_PORT}
  secret_key: "$(head --bytes 32 /dev/urandom | base64 | tr --delete '/+=')"
  limiter: false
search:
  formats: [html, json]
YAML
chown --recursive "${CLAW_UID}:${CLAW_GID}" /etc/searxng

cat >/etc/systemd/system/searxng.service <<UNIT
[Unit]
Description=SearXNG metasearch
StartLimitIntervalSec=0
After=network-online.target

[Service]
User=${CLAW_UID}
Environment=SEARXNG_SETTINGS_PATH=/etc/searxng/settings.yml
Environment=PYTHONPATH=/opt/searxng/src
ExecStart=/opt/searxng/venv/bin/python -m searx.webapp
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable --now xvfb.service openbox.service mcp-browser.service x11vnc.service novnc.service searxng.service

apt-get clean
