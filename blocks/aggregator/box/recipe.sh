# Recipe of the aggregator box. It runs as root in a fresh container,
# after the base setup that every box gets.
#
# What it sets up, each as a systemd service the supervisor can restart:
#   aggregator-postgres   PostgreSQL (Debian's) for Miniflux, its data in the state
#   miniflux              the feed reader, on 127.0.0.1:8080 only; no web view is offered
#   searxng               a metasearch engine of the box's own, on 127.0.0.1:8888
#   aggregator-feeds      sites and standing searches as local RSS feeds, on 127.0.0.1:8091
#   mcp-aggregator        the MCP server (our own, in src/), on port 8090
#   aggregator-score      the scorer (a timer every 5 minutes; it runs when the
#                         settings say a run is due); no model, only vectors
#   aggregator-config   restarts Miniflux when config.yaml changes
#
# Every number of the aggregator (timings, manners, thresholds, limits) is
# in one file in the state, config.yaml, the server's own: the
# build writes it with the defaults when it is missing and protects it, so
# only the owner changes it, and a change applies without a rebuild.
#
# Everything the box writes is in its state: the database, Miniflux's
# key, the settings, the scores. Everything it runs is installed here,
# pinned, and nothing is downloaded at run time: the embedding and
# transcription models come with the build.

readonly MINIFLUX_VERSION=2.3.6
readonly MINIFLUX_SHA256=20e948ec79518c5b965482eff4f94c6238780650f04c71a75e7e5184de898230
readonly MINIFLUX_URL="https://github.com/miniflux/v2/releases/download/${MINIFLUX_VERSION}/miniflux-linux-amd64"
# SearXNG has no releases; it is pinned to a commit of its main branch, the
# same as the web block's.
readonly SEARXNG_COMMIT=ac80ddb032691c723bdf0ecb4ab71848036a6cb7
# The models, each pinned to a revision of its repository and every file
# to its checksum. To move one: take the new revision's commit from
# https://huggingface.co/api/models/<repository>, download each file below
# from resolve/<commit>/<file> and put its sha256sum here.
readonly HF=https://huggingface.co
readonly EMBED_REPOSITORY=Qdrant/paraphrase-multilingual-MiniLM-L12-v2-onnx-Q
readonly EMBED_REVISION=faf4aa4225822f3bc6376869cb1164e8e3feedd0
readonly WHISPER_REPOSITORY=Systran/faster-whisper-small
readonly WHISPER_REVISION=536b0662742c02347bc0e980a01041f333bce120

readonly MCP_PORT=8090
readonly APP=/opt/aggregator
readonly AGENT="$(id --user --name "${CLAW_UID}")"
readonly PG_SOCKET=/run/aggregator-postgres

as_agent() { runuser --user "${AGENT}" -- "$@"; }

apt-get update
apt-get install --yes --no-install-recommends \
    ca-certificates curl git \
    postgresql \
    python3 python3-venv \
    nodejs

# PostgreSQL runs as the agent's user, with its data in the state: Debian's
# own cluster and service are not used.
pg_dropcluster --stop "$(ls /usr/lib/postgresql | sort --version-sort | tail -n 1)" main 2>/dev/null || true
systemctl disable --now postgresql.service
PG_BIN="/usr/lib/postgresql/$(ls /usr/lib/postgresql | sort --version-sort | tail -n 1)/bin"
readonly PG_BIN

# Miniflux, the release binary, pinned by version and checksum.
workdir=$(mktemp --directory)
curl --fail --silent --show-error --location --output "${workdir}/miniflux" "${MINIFLUX_URL}"
echo "${MINIFLUX_SHA256}  ${workdir}/miniflux" | sha256sum --check --quiet
install --mode 755 "${workdir}/miniflux" /usr/local/bin/miniflux
rm --recursive --force "${workdir}"
miniflux -version >/dev/null

# The models, pinned by revision and checksum.
fetch_model() { # folder repository revision then "sha256 file" lines on standard input
    local folder=$1 repository=$2 revision=$3 sum file
    install --directory "${folder}"
    while read -r sum file; do
        curl --fail --silent --show-error --location --output "${folder}/${file}" \
            "${HF}/${repository}/resolve/${revision}/${file}"
        echo "${sum}  ${folder}/${file}" | sha256sum --check --quiet
    done
}
fetch_model "${APP}/models/embed" "${EMBED_REPOSITORY}" "${EMBED_REVISION}" <<'SUMS'
c8ec081fdad2df991bf5abbf18418fec7a5cdaa421f60ffb060a30040b8c376f config.json
634d0f66c29dc934c8fa72b8a4fe91dd4d420a22f1d82a241058d4316e659a99 model_optimized.onnx
8c785abebea9ae3257b61681b4e6fd8365ceafde980c21970d001e834cf10835 special_tokens_map.json
0666eebf692422757e1dddf3c9fb1ded73ba3dc726c5828671fc89e45bf3609f tokenizer_config.json
fa685fc160bbdbab64058d4fc91b60e62d207e8dc60b9af5c002c5ab946ded00 tokenizer.json
SUMS
fetch_model "${APP}/models/whisper" "${WHISPER_REPOSITORY}" "${WHISPER_REVISION}" <<'SUMS'
b55496ac7940a7ae47d2c01eab40edfd8701feec1229d9cce3b40014383fb828 config.json
3e305921506d8872816023e4c273e75d2419fb89b24da97b4fe7bce14170d671 model.bin
fb7b63191e9bb045082c79fd742a3106a12c99513ab30df4a0d47fa6cb6fd0ab tokenizer.json
34ce3fe1c5041027b3f8d42912270993f986dbc4bb34cf27f951e34a1e453913 vocabulary.txt
SUMS

# The server's Python packages, pinned with their hashes and installed from
# binary wheels only. To move the pins: put the top-level packages
#   mcp miniflux trafilatura fastembed onnxruntime py3langid httpx
#   youtube-transcript-api yt-dlp yt-dlp-ejs faster-whisper 'av<18'
# (faster-whisper 1.2.1 passes PyAV an argument that PyAV 19 removed)
# in requirements.in and run
#   uv pip compile requirements.in --generate-hashes --python-version 3.13 \
#     --python-platform x86_64-manylinux_2_28 --only-binary :all: --no-header --no-annotate
# then keep, for each package, the hash of the wheel for CPython 3.13 on
# x86_64 Linux (or the py3-none-any one), and write the result to
# src/requirements.txt.
python3 -m venv "${APP}/venv"
"${APP}/venv/bin/python" -m pip install --quiet --no-input --no-cache-dir \
    --require-hashes --only-binary=:all: --no-deps --requirement "${CLAW_SRC}/requirements.txt"

# The MCP server and its scorer: our own code, one module per concern, in
# this block's src/ (Claw puts it at ${CLAW_SRC}, read-only).
install --directory "${APP}/lib"
cp --recursive "${CLAW_SRC}/aggregator" "${CLAW_SRC}/tests" "${APP}/lib/"

# The server's tests of its pure parts (scoring, copies, link finding,
# robots.txt and pacing) run here, so a build that breaks them fails.
(cd "${APP}/lib" && "${APP}/venv/bin/python" -W ignore -m unittest discover --quiet -s tests -t .)
chmod --recursive a+rX "${APP}"

# SearXNG, as in the web block: its repository at a pinned commit, run
# from the checkout, its Python packages pinned with their hashes in
# src/searxng/requirements.txt. To move the pin, see
# blocks/web/box/recipe.sh.
install --directory --owner="${CLAW_UID}" --group="${CLAW_GID}" /opt/searxng
cp "${CLAW_SRC}/searxng/requirements.txt" /opt/searxng/requirements.txt
runuser --user "${AGENT}" -- \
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
  port: 8888
  secret_key: "$(head --bytes 32 /dev/urandom | base64 | tr --delete '/+=')"
  limiter: false
search:
  formats: [html, json]
YAML
chown --recursive "${CLAW_UID}:${CLAW_GID}" /etc/searxng

# The state: PostgreSQL's data, Miniflux's login, the aggregator's database.
# Made by the agent's user, so that every file there is the agent's.
as_agent mkdir --parents "${CLAW_STATE}/postgres" "${CLAW_STATE}/miniflux" "${CLAW_STATE}/aggregator"
as_agent chmod 700 "${CLAW_STATE}/postgres" "${CLAW_STATE}/miniflux"
if [[ ! -f "${CLAW_STATE}/postgres/PG_VERSION" ]]; then
    as_agent "${PG_BIN}/initdb" --pgdata="${CLAW_STATE}/postgres" --username="${AGENT}" \
        --auth-local=peer --auth-host=reject --encoding=UTF8 --locale=C.UTF-8 >/dev/null
fi
if [[ ! -s "${CLAW_STATE}/miniflux/admin-password" ]]; then
    as_agent bash -c "umask 077; head --bytes 24 /dev/urandom | base64 >'${CLAW_STATE}/miniflux/admin-password'"
fi
# The settings: written with the defaults when missing, an owner's file
# kept. They decide how often and how hard it reads the sites, so
# they are protected configuration: from now on only the owner changes them.
as_agent env HOME="${CLAW_STATE}" CLAW_STATE="${CLAW_STATE}" PYTHONPATH="${APP}/lib" \
    "${APP}/venv/bin/python" -W ignore -m aggregator.config defaults
claw-protect config.yaml

# Each service restarts forever, two seconds apart: without
# StartLimitIntervalSec=0 systemd gives up after five quick failures, and
# nothing in the instance would start it again.
cat >/etc/systemd/system/aggregator-postgres.service <<UNIT
[Unit]
Description=PostgreSQL for Miniflux
StartLimitIntervalSec=0

[Service]
Type=notify
User=${CLAW_UID}
RuntimeDirectory=aggregator-postgres
ExecStart=${PG_BIN}/postgres -D ${CLAW_STATE}/postgres -c listen_addresses= \\
    -c unix_socket_directories=${PG_SOCKET} -c shared_buffers=32MB -c max_connections=20
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

# Miniflux reads its settings only at its start, from its environment: a
# small wrapper (python -m aggregator.config miniflux) puts the polling
# settings from config.yaml there, every 30 minutes and one request at a
# time per site by default, and aggregator-config.path restarts it when
# the file changes. It may read the local feeds on 127.0.0.1 (feeds on
# private addresses are refused by add_feed, not by Miniflux). Its admin is
# made at its first start from the password file; the server uses an API key.
cat >/etc/systemd/system/miniflux.service <<UNIT
[Unit]
Description=Miniflux feed reader
StartLimitIntervalSec=0
After=aggregator-postgres.service network-online.target
Wants=aggregator-postgres.service

[Service]
User=${CLAW_UID}
EnvironmentFile=/etc/claw/env
Environment="DATABASE_URL=host=${PG_SOCKET} dbname=miniflux user=${AGENT} sslmode=disable"
Environment=LISTEN_ADDR=127.0.0.1:8080 BASE_URL=http://127.0.0.1:8080/
Environment=RUN_MIGRATIONS=1 CREATE_ADMIN=1 ADMIN_USERNAME=claw
Environment=ADMIN_PASSWORD_FILE=${CLAW_STATE}/miniflux/admin-password
Environment=FETCHER_ALLOW_PRIVATE_NETWORKS=1 DATABASE_MAX_CONNS=5
Environment="HTTP_CLIENT_USER_AGENT=Mozilla/5.0 (compatible; claw-aggregator/1.0; personal news reader)"
Environment=PYTHONPATH=${APP}/lib
ExecStart=${APP}/venv/bin/python -m aggregator.config miniflux
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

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

# The aggregator's own programs share one environment: the box's,
# the code's path, and no download of any model.
for unit in aggregator-feeds mcp-aggregator aggregator-score; do
    install --directory "/etc/systemd/system/${unit}.service.d"
    cat >"/etc/systemd/system/${unit}.service.d/environment.conf" <<UNIT
[Service]
User=${CLAW_UID}
EnvironmentFile=/etc/claw/env
Environment=PYTHONPATH=${APP}/lib HF_HUB_OFFLINE=1 AGGREGATOR_MODELS=${APP}/models
WorkingDirectory=${CLAW_STATE}
UNIT
done

cat >/etc/systemd/system/aggregator-feeds.service <<UNIT
[Unit]
Description=Sites and standing searches as local feeds
StartLimitIntervalSec=0

[Service]
ExecStart=${APP}/venv/bin/python -m aggregator.localfeeds
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

# The MCP server listens on every address of the container, which only the
# host reaches: each instance's network port is isolated.
cat >/etc/systemd/system/mcp-aggregator.service <<UNIT
[Unit]
Description=Aggregator MCP server
StartLimitIntervalSec=0
After=miniflux.service aggregator-feeds.service searxng.service

[Service]
ExecStart=${APP}/venv/bin/python -m aggregator.server
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

cat >/etc/systemd/system/aggregator-score.service <<UNIT
[Unit]
Description=Aggregator scorer: new entries scored against the topics
After=miniflux.service

[Service]
Type=oneshot
Nice=10
ExecStart=${APP}/venv/bin/python -m aggregator.pipeline
UNIT

# A short fixed tick: the scorer itself decides from the settings
# (score_every_minutes) whether a run is due, so changing how often it runs
# needs no rebuild. Keep the tick in step with TICK_MINUTES in config.py.
cat >/etc/systemd/system/aggregator-score.timer <<UNIT
[Unit]
Description=Aggregator scorer, started every 5 minutes; it runs when one is due

[Timer]
OnCalendar=*:00/5
AccuracySec=1s

[Install]
WantedBy=timers.target
UNIT

# The aggregator's own programs read the settings again whenever the file
# changes; Miniflux, which reads them only at its start, is restarted. The
# owner's write rewrites the file in place, which the path unit sees.
cat >/etc/systemd/system/aggregator-config.path <<UNIT
[Unit]
Description=Aggregator settings, watched for changes

[Path]
PathChanged=${CLAW_STATE}/config.yaml

[Install]
WantedBy=multi-user.target
UNIT

cat >/etc/systemd/system/aggregator-config.service <<UNIT
[Unit]
Description=Aggregator settings changed: Miniflux restarted to read them

[Service]
Type=oneshot
ExecStart=/usr/bin/systemctl try-restart miniflux.service
UNIT

systemctl daemon-reload
systemctl enable --now aggregator-postgres.service
for _ in $(seq 60); do
    [[ -S "${PG_SOCKET}/.s.PGSQL.5432" ]] && break
    sleep 1
done
if ! as_agent "${PG_BIN}/psql" --host="${PG_SOCKET}" --dbname=postgres --tuples-only --no-align \
    --command="SELECT 1 FROM pg_database WHERE datname = 'miniflux'" | grep --quiet 1; then
    as_agent "${PG_BIN}/createdb" --host="${PG_SOCKET}" miniflux
fi
systemctl enable --now miniflux.service searxng.service aggregator-feeds.service

# The server's key to Miniflux: kept if Miniflux still takes it, made
# otherwise. It and the admin's password say how the server logs in, so
# they are protected configuration: from now on only the owner changes them.
as_agent env HOME="${CLAW_STATE}" CLAW_STATE="${CLAW_STATE}" PYTHONPATH="${APP}/lib" \
    "${APP}/venv/bin/python" -W ignore -m aggregator.bootstrap
claw-protect miniflux/api-key miniflux/admin-password

systemctl enable --now mcp-aggregator.service aggregator-score.timer aggregator-config.path

# Prove it works: Miniflux answers, and so does the MCP server (an empty
# request, which it refuses with 400).
mcp_answers() {
    [[ "$(curl --silent --max-time 5 --output /dev/null --write-out '%{http_code}' --request POST \
        --header 'Content-Type: application/json' --data '{}' "http://127.0.0.1:${MCP_PORT}/mcp")" == 400 ]]
}
for _ in $(seq 60); do
    mcp_answers && break
    sleep 1
done
mcp_answers
curl --fail --silent --max-time 5 http://127.0.0.1:8080/healthcheck | grep --quiet OK

apt-get clean
