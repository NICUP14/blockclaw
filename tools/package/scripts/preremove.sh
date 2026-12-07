#!/bin/sh
# Before the package is removed: Claw's services are stopped and disabled,
# since their units go with the package. Nothing of the owner's is touched.
#
# Called as: deb prerm remove (or upgrade, failed-upgrade, deconfigure,
# where it does nothing: an upgrade is postinstall.sh's); Arch pre_remove
# <version>, which an upgrade never calls.

case "${1:-}" in
upgrade | failed-upgrade | deconfigure) ;;
*)
	if [ -d /run/systemd/system ]; then
		systemctl disable --now claw.service claw-litellm.service claw-offline-net.service || true
	fi
	;;
esac
