# Prepares a fresh box instance. It runs as root before the box's
# own recipe, in every box, so that each one has:
#
#   - an "agent" user with the same numeric uid and gid as the kernel's user
#     on the host, which makes files written to the shared workspace usable
#     on both sides;
#   - that user's home in the box's state, the one folder of the
#     workspace the instance writes besides its share folder, so settings,
#     logins, caches and temporary files all survive a rebuild;
#   - /etc/claw/env, the environment the kernel gives every command it
#     runs here, for the services a recipe starts;
#   - claw-protect, which a recipe uses to protect configuration in the
#     state from the programs that read it.
#
# The kernel passes: CLAW_UID, CLAW_GID, CLAW_BOX,
# CLAW_WORKSPACE, CLAW_STATE, CLAW_SHARE, CLAW_CACHE_DIR and
# CLAW_ENV (the environment, one NAME=value per line).

if ! getent group "${CLAW_GID}" >/dev/null; then
    groupadd --gid "${CLAW_GID}" agent
fi
if ! getent passwd "${CLAW_UID}" >/dev/null; then
    useradd --uid "${CLAW_UID}" --gid "${CLAW_GID}" \
        --home-dir "${CLAW_STATE}" --no-create-home --shell /bin/bash agent
fi

# Services started by a recipe (MCP servers) read the same environment that
# the kernel passes to every command it runs here.
install --directory /etc/claw
printf '%s' "${CLAW_ENV}" >/etc/claw/env

# Protected configuration (protect.sh): a recipe protects a path of the
# state with `claw-protect <path>`; it is locked at every start, before
# the services of the recipe, and only Claw changes it, with the
# owner's yes. The kernel puts protect.sh in place of the line below.
printf 'state=%q\nuid=%q\ngid=%q\n' "${CLAW_STATE}" "${CLAW_UID}" "${CLAW_GID}" >/etc/claw/protect.conf
install -m 644 /dev/null /etc/claw/protected
cat >/usr/local/sbin/claw-protect <<'CLAW_PROTECT'
# protect.sh
CLAW_PROTECT
chmod 755 /usr/local/sbin/claw-protect
cat >/etc/systemd/system/claw-protect.service <<'UNIT'
[Unit]
Description=Lock Claw's protected configuration
After=local-fs.target incus-agent.service
Before=multi-user.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/claw-protect lock

[Install]
WantedBy=multi-user.target
UNIT
systemctl enable claw-protect.service
