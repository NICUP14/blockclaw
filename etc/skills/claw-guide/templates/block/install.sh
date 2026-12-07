# The block's step in the recipe of Claw's protected box, where
# its protected ability's server runs (ability.yaml's box:). It
# runs as root in that box's instance, after the box's own
# recipe; it installs the server and nothing else. blocks/install puts
# it in /etc/claw/boxes/protected/recipe.d/example.sh and src/ beside
# it; Claw copies src/ into the instance before this runs, read-only, at
# ${CLAW_SRC}.
#
# Pinned: here by an npm lockfile in src/, install scripts off. To make
# the lockfile: run `npm install --package-lock-only --ignore-scripts` in
# a copy of src/ and put package-lock.json back beside package.json.

apt-get update
apt-get install --yes --no-install-recommends nodejs npm

install --directory /opt/example-mcp
install --mode 644 "${CLAW_SRC}/package.json" "${CLAW_SRC}/package-lock.json" /opt/example-mcp/
npm ci --prefix /opt/example-mcp --ignore-scripts --omit=dev --no-audit --no-fund
test -x /opt/example-mcp/node_modules/.bin/example-mcp

apt-get clean
