#!/usr/bin/env bash
#
# stage.sh: lays out what the packages hold, for nfpm.yaml.
#
#   tools/package/stage.sh <binary> <folder>
#
# It also writes nfpm.yaml beside the folder, which the Makefile hands to
# nfpm.
#
# The folder gets the tree as it is installed: the binary in usr/bin,
# the units in usr/lib/systemd/system, the
# AppArmor profiles in etc/apparmor.d, and in usr/share/blockclaw what
# ships beside the binary: the defaults (etc/), Claw's boxes (boxes/),
# the blocks with their installer and uninstaller (blocks/), the
# documentation, tools/log.sh, which the installer sources, and
# tools/deploy/host-prep.sh, which turns AppArmor on at boot on Arch. Only files
# Git tracks are taken, as they are in the working tree; tests are left out.
#
# The units are tools/deploy's with the package's binary, /usr/bin/claw,
# in place of the one bootstrap installs from a checkout. The profiles name
# both and go as they are.

set -euo pipefail

binary=${1:?usage: $0 <binary> <folder>}
stage=$(realpath -m "${2:?usage: $0 <binary> <folder>}")
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

rm -rf "$stage"
install -d -m 755 "$stage/usr/bin" "$stage/usr/lib/systemd/system" "$stage/etc/apparmor.d" "$stage/usr/share/blockclaw"

install -m 755 "$binary" "$stage/usr/bin/claw"

for unit in "$repo"/tools/deploy/*.service; do
	sed -e 's|/usr/local/bin/claw|/usr/bin/claw|g' \
		-e 's|^# /etc/systemd/system/|# /usr/lib/systemd/system/|' \
		"$unit" >"$stage/usr/lib/systemd/system/$(basename "$unit")"
	chmod 644 "$stage/usr/lib/systemd/system/$(basename "$unit")"
done
for profile in "$repo"/tools/deploy/apparmor/*; do
	install -m 644 "$profile" "$stage/etc/apparmor.d/$(basename "$profile")"
done

share="$stage/usr/share/blockclaw"
git -C "$repo" ls-files -z -- etc boxes blocks docs README.md LICENSE tools/log.sh tools/deploy/host-prep.sh |
	while IFS= read -r -d '' file; do
		[[ "$file" != *_test.go && -f "$repo/$file" ]] || continue
		mode=644
		[[ -x "$repo/$file" ]] && mode=755
		install -D -m "$mode" "$repo/$file" "$share/$file"
	done
# Folders readable by all, whatever the umask of the one who builds.
find "$stage" -type d -exec chmod 755 {} +

# The packages' description: nfpm.yaml, then one entry for each file of
# /usr/share/blockclaw, in the order of its path (nfpm.yaml says why).
config="$(dirname "$stage")/nfpm.yaml"
cp "$repo/tools/package/nfpm.yaml" "$config"
(cd "$share" && find . -type f | LC_ALL=C sort) | while IFS= read -r file; do
	file=${file#./}
	mode=0644
	[[ -x "$share/$file" ]] && mode=0755
	printf '  - src: "%s"\n    dst: "/usr/share/blockclaw/%s"\n    file_info: {mode: %s}\n' "$share/$file" "$file" "$mode"
done >>"$config"
