#!/usr/bin/env bash
#
# vm-cloud-init.sh: tests tools/cloud-init/blockclaw.yaml as a VPS gets
# it, in throwaway Incus virtual machines from the Debian 13 cloud image.
#
# Usage, from your own account (in the incus group; no sudo):
#   make package PKG_VERSION=0.0.90       # a version of the form X.Y.Z
#   tools/test/vm-cloud-init.sh
#
# There is no published release to download, so it serves dist/'s .deb
# and a SHA256SUMS it writes, laid out as a release (v<version>/<file>),
# from a small HTTP server on your Incus bridge, and changes three things
# in a copy of the file, for the test only: the version, the address, and
# curl's --proto, to allow the plain HTTP of that server (the shipped file
# takes HTTPS only). Nothing else of the file changes.
#
#   1. A machine with the file as its cloud-init.user-data: cloud-init
#      must finish and say "blockclaw: done"; /etc/motd must hold the next
#      steps; claw version must be the served package's; claw doctor must
#      fail nothing but the secrets not set yet and the services not
#      started.
#   2. At the same time, a machine served a SHA256SUMS that does not match
#      the package: it must install nothing, and say so in /etc/motd.
#
# Both machines are deleted at the end, also when a step fails or you
# press Ctrl-C. What it prints is kept in
# logs/vm-cloud-init-<YYYY-MM-DD-HHMM>.log (tools/log.sh).

set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
[[ $EUID -ne 0 ]] || {
	echo "run it from your own account, without sudo: the machines are in your Incus project" >&2
	exit 1
}
deb=$(ls -t "$repo"/dist/*.deb 2>/dev/null | head -n 1)
[[ -n $deb ]] || {
	echo "no .deb in dist/; build one first: make package PKG_VERSION=0.0.90" >&2
	exit 1
}
version=$(basename "$deb" | sed -nE 's/^blockclaw_([0-9]+\.[0-9]+\.[0-9]+)-1_amd64\.deb$/\1/p')
[[ -n $version ]] || {
	echo "$(basename "$deb") has no release version X.Y.Z; build one: make package PKG_VERSION=0.0.90" >&2
	exit 1
}

# shellcheck source=../log.sh
source "$repo/tools/log.sh"
log_to "$repo" "vm-cloud-init"

bridge="incusbr-$(id -u)"
address=$(ip -4 -o addr show dev "$bridge" 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -n 1)
[[ -n $address ]] || {
	echo "your Incus bridge $bridge has no address; launch any instance once, then run this again" >&2
	exit 1
}
port=18080
stamp=$(date +%H%M%S)
good="vmtest-cloudinit-$stamp"
bad="vmtest-cloudinit-bad-$stamp"
work=$(mktemp -d)
server=""
results=()
failed=0

result() {
	results+=("$(printf '%-9s %s%s' "$1" "$2" "${3:+: $3}")")
	[[ $1 != FAIL ]] || failed=1
	printf '%-9s %s%s\n' "$1" "$2" "${3:+: $3}"
}
step() { printf '\n== %s\n' "$*"; }

cleanup() {
	step "Delete the machines and stop the server"
	incus delete --force "$good" >/dev/null 2>&1 && echo "deleted $good"
	incus delete --force "$bad" >/dev/null 2>&1 && echo "deleted $bad"
	[[ -z $server ]] || kill "$server" 2>/dev/null
	rm -rf "$work"
	printf '\n== Summary: cloud-init, Debian 13 cloud image, %s\n' "$(basename "$deb")"
	printf '%s\n' "${results[@]}"
	if ((failed)); then
		echo "vm-cloud-init: FAIL (see the lines above; the full log is in $repo/logs)"
	else
		echo "vm-cloud-init: PASS"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

step "Serve v$version on http://$address:$port"
mkdir -p "$work/serve/v$version" "$work/serve/bad/v$version"
cp "$deb" "$work/serve/v$version/"
cp "$deb" "$work/serve/bad/v$version/"
(cd "$work/serve/v$version" && sha256sum -- "$(basename "$deb")" >SHA256SUMS)
printf '%064d  %s\n' 0 "$(basename "$deb")" >"$work/serve/bad/v$version/SHA256SUMS"
python3 -m http.server --bind "$address" --directory "$work/serve" "$port" >"$work/server.log" 2>&1 &
server=$!
sleep 1
if curl --fail --silent --output /dev/null "http://$address:$port/v$version/SHA256SUMS"; then
	result PASS "server" "http://$address:$port"
else
	result FAIL "server" "nothing answers on http://$address:$port"
	exit 1
fi

# user_data <base address>: the copy of the file, with the test's three
# changes, each checked to be made.
user_data() {
	local file="$work/user-data-$RANDOM.yaml"
	sed -e "s|^      BLOCKCLAW_VERSION=X\.Y\.Z\$|      BLOCKCLAW_VERSION=$version|" \
		-e "s|^      BLOCKCLAW_RELEASES=https://github.com/OWNER/blockclaw/releases/download\$|      BLOCKCLAW_RELEASES=$1|" \
		-e "s|--proto '=https' --proto-redir '=https'|--proto '=http'|" \
		"$repo/tools/cloud-init/blockclaw.yaml" >"$file"
	grep -q "BLOCKCLAW_VERSION=$version\$" "$file" && grep -q "BLOCKCLAW_RELEASES=$1\$" "$file" && grep -q "proto '=http'" "$file" || return 1
	echo "$file"
}

launch() {
	local name=$1 data=$2 memory=$3
	# A first download of the image can stall; it is not left to hang.
	timeout 1800 incus init images:debian/13/cloud "$name" --vm -c limits.cpu=4 -c "limits.memory=$memory" -d root,size=30GiB \
		-c security.secureboot=false -c cloud-init.user-data="$(cat "$data")" >/dev/null &&
		incus start "$name"
}

# wait_cloud_init <machine>: waits up to 60 minutes for cloud-init to
# finish; prints its status.
wait_cloud_init() {
	local name=$1 i
	for i in $(seq 150); do
		incus exec "$name" -- true >/dev/null 2>&1 && break
		sleep 4
	done
	incus exec "$name" -- timeout 3600 cloud-init status --wait 2>&1 | tail -n 1 | sed "s/^\.*//"
}

step "1. Launch $good (the release) and $bad (a SHA256SUMS that does not match)"
data=$(user_data "http://$address:$port") || {
	result FAIL "user data" "the test's changes did not apply to the copy"
	exit 1
}
baddata=$(user_data "http://$address:$port/bad") || {
	result FAIL "user data" "the test's changes did not apply to the copy"
	exit 1
}
launch "$good" "$data" 4GiB || {
	result FAIL "launch" "$good"
	exit 1
}
launch "$bad" "$baddata" 1GiB || {
	result FAIL "launch" "$bad"
	exit 1
}
result PASS "launch" "images:debian/13/cloud, two machines"

step "2. A checksum that does not match: nothing installed"
status=$(wait_cloud_init "$bad")
echo "cloud-init: $status"
motd=$(incus exec "$bad" -- cat /etc/motd 2>&1)
if grep -q "BlockClaw was NOT installed: the checksum of $(basename "$deb") does not match" <<<"$motd" &&
	! incus exec "$bad" -- sh -c 'command -v claw' >/dev/null 2>&1; then
	result PASS "a wrong checksum stops it" "nothing installed; /etc/motd says why"
else
	echo "$motd"
	result FAIL "a wrong checksum stops it" "cloud-init: $status"
fi
incus delete --force "$bad" >/dev/null 2>&1

step "3. The release: installed and bootstrapped on the first boot"
status=$(wait_cloud_init "$good")
echo "cloud-init: $status"
log=$(incus exec "$good" -- cat /var/log/cloud-init-output.log 2>&1)
echo "$log" | tail -n 60
if grep -q '^blockclaw: done' <<<"$log"; then
	result PASS "cloud-init" "blockclaw: done ($status)"
else
	result FAIL "cloud-init" "no 'blockclaw: done' in /var/log/cloud-init-output.log ($status)"
fi
installed=$(incus exec "$good" -- claw version 2>&1)
[[ $installed == *"$version"* ]] && result PASS "claw version" "$installed" || result FAIL "claw version" "$installed"
motd=$(incus exec "$good" -- cat /etc/motd 2>&1)
if grep -q "Checked $(basename "$deb") against SHA256SUMS" <<<"$motd" && grep -q 'sudo claw bootstrap: done' <<<"$motd" &&
	grep -q 'sudo claw secret set' <<<"$motd" && grep -q 'What can you do' <<<"$motd"; then
	result PASS "/etc/motd" "the check, the bootstrap and the next steps"
else
	echo "$motd"
	result FAIL "/etc/motd" "lacks the check, the bootstrap or the next steps"
fi
doctor=$(incus exec "$good" -- claw doctor 2>&1) || [[ $doctor == *"FAIL"* ]] || doctor="FAIL  claw doctor did not run: $doctor"
echo "$doctor"
unexpected=$(grep '^FAIL' <<<"$doctor" | grep -vE 'secret [a-z_]+: not set|service: claw(-litellm)?\.service is enabled but not running|the kernel does not answer|chat channel' || true)
if [[ -z $unexpected ]]; then
	result PASS "claw doctor" "no FAIL but the secrets not set and the services not started"
else
	while IFS= read -r line; do result FAIL "claw doctor" "$line"; done <<<"$unexpected"
fi
for line in secrets boxes; do
	found=$(grep -E "^(ok|warn) +$line: " <<<"$doctor" | head -n 1)
	[[ -n $found ]] && result PASS "doctor's $line line" "$(sed -E 's/^[a-z]+ +//' <<<"$found")" || result FAIL "doctor's $line line" "missing"
done

((failed == 0))
