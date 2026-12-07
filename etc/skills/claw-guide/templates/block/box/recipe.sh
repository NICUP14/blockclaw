# Recipe of the example box: installs the server and starts it as
# the unit mcp-example-convert. The full template, with the variables
# Claw hands over: ../../recipe.sh.

apt-get update
apt-get install --yes --no-install-recommends ca-certificates python3

cat >/etc/systemd/system/mcp-example-convert.service <<UNIT
[Unit]
Description=Example conversion MCP server
# Restart forever: by default systemd gives up after five quick failures.
StartLimitIntervalSec=0

[Service]
User=${CLAW_UID}
EnvironmentFile=/etc/claw/env
WorkingDirectory=${CLAW_STATE}
ExecStart=/usr/bin/python3 -m example_convert --port 8080
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT
systemctl enable mcp-example-convert.service

apt-get clean
