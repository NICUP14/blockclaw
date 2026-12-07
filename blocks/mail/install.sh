# The mail block's step in the protected box's recipe (the manifest's
# box). It runs as root in the box's instance, after the
# box's own recipe. blocks/install puts it in
# /etc/claw/boxes/protected/recipe.d/mail.sh and src/ beside it, which
# Claw copies into the instance at ${CLAW_SRC}, read-only.
#
# The server, imap-mcp-server, pinned with every package's hash by the
# lockfile in src/, install scripts off. To move the pin: copy
# src/package.json to an empty folder, change the version, run
# `npm install --package-lock-only --ignore-scripts` there and put both
# files back in src/.
#
# The server's settings are not made here: its account file is in its
# home, the box's state, and its password reaches it only as Claw
# starts it. The account file says where the server logs in, so it is
# protected configuration (the last line): the server and the agent's
# tool calls cannot change it, and the owner sets it through Claw,
# with a yes in chat.

apt-get update
apt-get install --yes --no-install-recommends nodejs npm

install --directory /opt/imap-mcp
install --mode 644 "${CLAW_SRC}/package.json" "${CLAW_SRC}/package-lock.json" /opt/imap-mcp/
npm ci --prefix /opt/imap-mcp --ignore-scripts --omit=dev --no-audit --no-fund

test -x /opt/imap-mcp/node_modules/.bin/imap-mcp-server

apt-get clean

# Only the file: the server writes its key, .imap-mcp/.key, beside it.
claw-protect .imap-mcp/accounts.json
