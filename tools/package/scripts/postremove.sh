#!/bin/sh
# After the package is removed: systemd forgets its units, and the owner
# is told what stays. Nothing of the owner's is deleted: configuration,
# data, secrets, the model gateway and the claw user stay, so installing
# the package again picks up where it left off (docs/operations.md,
# Removing BlockClaw).
#
# Called as: deb postrm remove or purge (or upgrade and the like, where it
# does nothing); Arch post_remove <version>.

case "${1:-}" in
upgrade | failed-upgrade | abort-install | abort-upgrade | disappear) ;;
*)
	[ ! -d /run/systemd/system ] || systemctl daemon-reload
	echo "BlockClaw is removed. Kept: /etc/claw, /var/lib/claw, /home/claw, the secrets in /etc/credstore.encrypted, the gateway in /usr/local/lib/claw and the claw user (docs/operations.md, Removing BlockClaw)."
	;;
esac
