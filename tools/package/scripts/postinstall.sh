#!/bin/sh
# After the package is installed or upgraded.
#
# Called as: deb postinst configure [<version upgraded from>] (or abort-*,
# where it does nothing); Arch post_install <version>, and post_upgrade
# <version> <version upgraded from> (nfpm.yaml names this file for both).
#
# A fresh install starts nothing: it says to run bootstrap. An upgrade of
# a host bootstrap has set up (/var/lib/claw exists) brings it up to the
# new version, as tools/deploy/host-update.sh does from a checkout; so does
# a first install on a host set up before, from a checkout (bootstrap then
# removes the checkout's binary and units, which would hide the package's)
# or by this package, removed and installed again: Claw
# is stopped while bootstrap --update installs the shipped files that
# changed (never the ones the owner edits), then what was running is
# started again. A failed bootstrap does not fail the package: it says
# what to run.

blockclaw_upgrade() {
	if [ ! -d /var/lib/claw ]; then
		echo "BlockClaw upgraded. It is not set up yet: sudo claw bootstrap"
		return 0
	fi
	if [ ! -d /run/systemd/system ]; then
		echo "BlockClaw upgraded. systemd is not running here; on the host run: sudo claw bootstrap --update"
		return 0
	fi
	systemctl daemon-reload
	running=""
	if systemctl --quiet is-active claw.service; then
		running=1
		systemctl stop claw.service
	fi
	if ! /usr/bin/claw bootstrap --update; then
		echo "BlockClaw upgraded, but bootstrap reported a FAIL above. Fix it, then: sudo claw bootstrap --update"
	fi
	systemctl try-restart claw-offline-net.service claw-litellm.service || true
	if [ -n "$running" ]; then
		systemctl start claw.service || echo "Claw did not start; see: journalctl -u claw -n 30"
	fi
}

# An upgrade, on both: deb "configure <old version>", Arch post_upgrade
# "<new> <old>". A fresh install has no second argument; one on a host
# set up before is brought up to date all the same.
case "${1:-}" in
abort-*) ;;
*)
	if [ -n "${2:-}" ] || [ -d /var/lib/claw ]; then
		blockclaw_upgrade
	else
		[ ! -d /run/systemd/system ] || systemctl daemon-reload
		echo "BlockClaw is installed. Next: sudo claw bootstrap (see /usr/share/blockclaw/docs/install.md)"
	fi
	;;
esac
