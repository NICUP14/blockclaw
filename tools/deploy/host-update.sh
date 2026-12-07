#!/usr/bin/env bash
#
# host-update.sh: brings this host up to the Claw in this repository.
#
# Usage, from your own account (not a root shell):
#   sudo tools/deploy/host-update.sh           build, bootstrap --update, blocks, restart
#   sudo tools/deploy/host-update.sh --force   the same with bootstrap --force: every shipped
#                                              file replaced, yours kept as <name>.before-force;
#                                              your owner_ids are put back in config.yaml
#
# Steps:
#   1. Builds bin/claw as you, so the Go cache stays yours, then stops
#      Claw, so it never reads newer files while they are replaced.
#   2. Runs bootstrap (--update, or --force).
#   3. Restarts claw-offline-net, which loads the offline firewall table.
#   4. Installs again every block that has a receipt. A block installed
#      before receipts existed (its box, protected ability or step is on
#      the host) is installed once, which writes its receipt.
#   5. Restarts the gateway and Claw, and waits for Claw to answer.
#   6. Runs doctor.
#
# What it prints is also kept in logs/host-update-<YYYY-MM-DD-HHMM>.log,
# yours to read (tools/log.sh).

set -euo pipefail

step() { printf '\n== %s\n' "$*"; }
die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

force=""
case "${1:-}" in
"") ;;
--force) force=1 ;;
*) die "usage: sudo $0 [--force]" ;;
esac

[[ $EUID -eq 0 ]] || die "run it with sudo: sudo $0 $*"
[[ -n "${SUDO_USER:-}" && "$SUDO_USER" != root ]] ||
	die "run it with sudo from your own account, not from a root shell: the build runs as you"

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
claw="$repo/bin/claw"
config=/etc/claw/config.yaml
cd "$repo"
# shellcheck source=../log.sh
source "$repo/tools/log.sh"
log_to "$repo" host-update

# ownerIDs prints the first owner_ids list of a config file, such as [42],
# or nothing when it has none or only the shipped placeholder.
ownerIDs() {
	local ids placeholder
	ids=$(grep -m1 -E '^[[:space:]]*owner_ids:[[:space:]]*\[' "$1" 2>/dev/null |
		sed -E 's/^[[:space:]]*owner_ids:[[:space:]]*(\[[^]]*\]).*/\1/') || true
	placeholder=$(grep -m1 -E '^[[:space:]]*owner_ids:[[:space:]]*\[' etc/config.yaml |
		sed -E 's/^[[:space:]]*owner_ids:[[:space:]]*(\[[^]]*\]).*/\1/') || true
	[[ "$ids" == "$placeholder" ]] || printf '%s' "$ids"
}

failed=()

step "1. Build bin/claw as $SUDO_USER"
runuser -u "$SUDO_USER" -- make -C "$repo" build

# The running kernel watches /etc/claw: stopped first, so it never reads
# files of a newer version it does not understand. Step 5 starts it again.
step "   Stop Claw while its files are replaced"
systemctl stop claw
# If a step below fails, Claw is started again on the way out, not
# left stopped.
trap 'systemctl is-active --quiet claw || systemctl start claw' EXIT

if [[ -z "$force" ]]; then
	step "2. Bootstrap --update: binary, prompts, skills, recipes, units; your config.yaml, rules.yaml, litellm.yaml, module settings and jobs stay"
	"$claw" bootstrap --update || die "bootstrap reported a FAIL above. Fix it and run this script again."
else
	step "2. Bootstrap --force: every shipped file replaced, yours kept as <name>.before-force"
	# The shipped config.yaml has a placeholder for owner_ids: keep yours,
	# or Claw no longer hears you. An earlier --force may have left yours
	# only in config.yaml.before-force.
	owner_ids=$(ownerIDs "$config")
	[[ -n "$owner_ids" ]] || owner_ids=$(ownerIDs "$config.before-force")
	echo "   your owner_ids: ${owner_ids:-none found}"
	bootstrap_ok=1
	"$claw" bootstrap --force || bootstrap_ok=0
	if [[ -n "$owner_ids" ]]; then
		sed -i -E "0,/^([[:space:]]*owner_ids:[[:space:]]*)\[[^]]*\]/s//\1${owner_ids}/" "$config"
		echo "   owner_ids put back: $(grep -m1 -E '^[[:space:]]*owner_ids:' "$config" | sed -E 's/^[[:space:]]*//')"
	else
		echo "   no owner_ids of yours found: put your id under owner_ids in $config, then restart Claw"
	fi
	[[ $bootstrap_ok -eq 1 ]] ||
		die "bootstrap reported a FAIL above (your owner_ids are back in place). Fix it and run this script again."
fi

step "3. Load the offline firewall table"
systemctl restart claw-offline-net

step "4. Install again the blocks that are installed"
found=""
for dir in blocks/*/; do
	name=$(basename "$dir")
	steps=(/etc/claw/boxes/*/recipe.d/"$name".sh)
	# A receipt (blocks/receipt.sh) says a block is installed. A block
	# installed before receipts existed is found once by what it put on
	# the host: its box, its step, or its protected ability as the block
	# ships it; its install writes the receipt, which decides from then on.
	# Only an identical manifest counts: one blocks/uninstall kept because
	# it was yours is no sign the block is installed.
	if [[ -e /var/lib/claw/blocks/$name.installed ]]; then
		echo "-- $name"
	elif [[ -e /etc/claw/boxes/$name || -e "${steps[0]}" ]] ||
		cmp --quiet "blocks/$name/ability.yaml" "/etc/claw/abilities/$name.yaml" 2>/dev/null; then
		echo "-- $name: no receipt yet: installed once to write one"
	else
		continue
	fi
	blocks/install "$name" || failed+=("blocks/install $name")
	found=1
done
# A receipt (blocks/receipt.sh) of a block whose folder is gone from the
# repository: nothing to install it from, so it is only reported.
for receipt in /var/lib/claw/blocks/*.installed; do
	[[ -e "$receipt" ]] || continue
	name=$(basename "$receipt" .installed)
	if [[ ! -d blocks/$name ]]; then
		echo "-- $name: installed, but no longer in blocks/, so not installed again; to remove it: sudo bin/claw uninstall $name"
		found=1
	fi
done
[[ -n "$found" ]] || echo "   none installed"

step "5. Restart the gateway and Claw"
systemctl restart claw-litellm claw
answered=""
for _ in $(seq 60); do
	if "$claw" status >/dev/null 2>&1; then
		answered=1
		break
	fi
	sleep 1
done
[[ -n "$answered" ]] || echo "   Claw does not answer yet; see: journalctl -u claw -n 30"

step "6. Doctor"
"$claw" doctor || failed+=("doctor")

step "Done"
echo "Updated to $("$claw" version)."
echo "Compare your config.yaml, rules.yaml and litellm.yaml with the shipped ones: docs/operations.md, Updating."
echo "For a full check of isolation: sudo claw doctor --deep"
[[ -z "$force" ]] || echo "Copy what you want back from the .before-force files beside them, then: sudo systemctl restart claw"
# One last line, as doctor ends, so a failure cannot scroll by unseen.
if ((${#failed[@]} > 0)); then
	echo "FAIL     host-update: done, but these failed: ${failed[*]}; see FAIL above and the logs in $repo/logs"
	exit 1
fi
echo "host-update: done, every step ok"
