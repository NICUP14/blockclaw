#!/usr/bin/env bash
#
# vm-bootstrap.sh: installs a built package in a throwaway Incus virtual
# machine and sets BlockClaw up there, as an owner would.
#
# Usage, from your own account (in the incus group; no sudo):
#   make package
#   tools/test/vm-bootstrap.sh <debian|ubuntu|arch> [--tpm] [--no-kvm]
#                              [--upgrade-from <older package> | --from-checkout]
#
#   debian    images:debian/13      ubuntu    images:ubuntu/24.04
#   arch      images:archlinux
#   --tpm     gives the machine a virtual TPM (incus device vtpm, type tpm);
#             Incus emulates it with swtpm, which must be on the host.
#             Without it secrets are sealed with the host key
#   --no-kvm  takes KVM away inside the machine (its modules unloaded and
#             blacklisted), as on a VPS without nested virtualisation: the
#             boxes that are virtual machines then run as containers. Where
#             the host offers nested virtualisation the machine has KVM
#             unless this is given
#   --upgrade-from <file>
#             installs that older package first and, once it runs,
#             upgrades to the one in dist/; checks that the owner's
#             configuration and Claw's data survive and the services restart
#   --from-checkout
#             sets the machine up from a checkout first, as a host was
#             before the packages (bin/claw, from make build: its
#             bootstrap installs it in /usr/local/bin and the units in
#             /etc/systemd/system), starts Claw and waits for its boxes,
#             then installs the package over it: Claw must come up on the package's binary and units,
#             with the old copies gone and the owner's files and data
#             kept. With --tpm one secret is sealed as earlier versions
#             sealed it (to the TPM alone), which must still be read
#
# Steps, each reported PASS, FAIL or EXPECTED in a summary at the end:
#   1. Launches the machine in your Incus project: 4 CPUs, 8 GiB of memory
#      and a 40 GiB disk, what bootstrap and the gateway's build need with
#      room for the boxes. On Arch it turns AppArmor on at boot first (the
#      kernel parameter host-prep.sh sets with GRUB) and restarts it. It
#      says whether the machine has a TPM and KVM: what the secrets are
#      sealed to and what the boxes run as follow from them.
#   2. Installs the package with the distribution's package manager, which
#      installs the dependencies from the distribution; `claw install`
#      must list the blocks the package ships.
#   3. Runs `claw bootstrap` as the machine's root, then once more, which
#      must change nothing.
#   4. Seals invented secrets: a provider key for the gateway and a chat
#      bot token for the telegram channel. Neither works anywhere.
#   5. Starts Claw, waits for it and the gateway to answer, and for the
#      boxes to be built (up to 45 minutes; a box the kernel could not
#      build ends the wait, with the kernel's error in the summary).
#   6. Runs `claw doctor` and `claw doctor --deep`. Each FAIL line of theirs
#      and of bootstrap is a summary line: EXPECTED, with the reason, when
#      it comes from what this machine cannot have (the invented secrets:
#      the chat channel cannot connect), FAIL otherwise. Doctor's lines on
#      what secrets are sealed to and what the boxes run as are summary
#      lines too, and must match the machine's TPM and KVM.
#   7. With --upgrade-from: the upgrade and what must survive it.
#   8. Deletes the machine, also when a step failed or you press Ctrl-C.
#
# The machine runs inside your own Incus project; nothing else on the host
# is touched. What it prints is also kept in
# logs/vm-bootstrap-<distro>-<YYYY-MM-DD-HHMM>.log (tools/log.sh).
#
# Boxes that are virtual machines run as virtual machines where the
# machine has KVM (nested virtualisation), and as hardened containers
# where it has none: either way they must be built.

set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
usage="usage: tools/test/vm-bootstrap.sh <debian|ubuntu|arch> [--tpm] [--no-kvm] [--upgrade-from <older package> | --from-checkout]"

distro="${1:-}"
shift || true
tpm=""
old=""
nokvm=""
checkout=""
while (($#)); do
	case "$1" in
	--tpm) tpm=1 ;;
	--no-kvm) nokvm=1 ;;
	--from-checkout) checkout=1 ;;
	--upgrade-from)
		old="${2:-}"
		[[ -f "$old" ]] || {
			echo "--upgrade-from needs an older package file; $usage" >&2
			exit 2
		}
		shift
		;;
	*)
		echo "$usage" >&2
		exit 2
		;;
	esac
	shift
done
case "$distro" in
debian) image=images:debian/13 kind=deb ;;
ubuntu) image=images:ubuntu/24.04 kind=deb ;;
arch) image=images:archlinux kind=arch ;;
*)
	echo "$usage" >&2
	exit 2
	;;
esac
[[ $EUID -ne 0 ]] || {
	echo "run it from your own account, without sudo: the machine is in your Incus project" >&2
	exit 1
}

if [[ $kind == deb ]]; then
	package=$(ls -t "$repo"/dist/*.deb 2>/dev/null | head -n 1)
else
	package=$(ls -t "$repo"/dist/*.pkg.tar.zst 2>/dev/null | head -n 1)
fi
[[ -n "$package" ]] || {
	echo "no package in dist/; build one first: make package" >&2
	exit 1
}
[[ -z $old || -z $checkout ]] || {
	echo "--upgrade-from and --from-checkout are two different starts; give one; $usage" >&2
	exit 2
}
if [[ -n $checkout ]]; then
	[[ $distro == arch ]] || {
		echo "--from-checkout is for Arch: a checkout's bootstrap installs with pacman" >&2
		exit 2
	}
	[[ -x "$repo/bin/claw" ]] || {
		echo "no bin/claw for --from-checkout; build it first: make build" >&2
		exit 1
	}
fi

# shellcheck source=../log.sh
source "$repo/tools/log.sh"
log_to "$repo" "vm-bootstrap-$distro${tpm:+-tpm}${nokvm:+-nokvm}${old:+-upgrade}${checkout:+-from-checkout}"

vm="vmtest-$distro-$(date +%H%M%S)"
param='lsm=landlock,lockdown,yama,integrity,apparmor,bpf'
results=()
failed=0

# result <PASS|FAIL|EXPECTED> <step> [detail]
result() {
	results+=("$(printf '%-9s %s%s' "$1" "$2" "${3:+: $3}")")
	[[ $1 != FAIL ]] || failed=1
	printf '%-9s %s%s\n' "$1" "$2" "${3:+: $3}"
}
step() { printf '\n== %s\n' "$*"; }
in_vm() { incus exec "$vm" -- "$@"; }

cleanup() {
	step "Delete $vm"
	incus delete --force "$vm" >/dev/null 2>&1 && echo "deleted" || echo "nothing to delete"
	printf '\n== Summary: %s, %s%s%s%s%s\n' "$distro" "$(basename "$package")" "${tpm:+, virtual TPM}" "${nokvm:+, KVM taken away}" \
		"${old:+, upgraded from $(basename "$old")}" "${checkout:+, from a checkout first}"
	printf '%s\n' "${results[@]}"
	if ((failed)); then
		echo "vm-bootstrap: FAIL (see the lines above; the full log is in $repo/logs)"
	else
		echo "vm-bootstrap: PASS"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# wait_agent waits for the machine's agent, then for systemd to finish
# starting it.
wait_agent() {
	local i
	for i in $(seq 150); do
		in_vm true >/dev/null 2>&1 && break
		sleep 2
	done
	in_vm true >/dev/null 2>&1 || return 1
	in_vm systemctl is-system-running --wait >/dev/null 2>&1
	return 0
}

# install_package <file>: pushes it and installs it with the distribution's
# package manager.
install_package() {
	local file=$1 name
	name=$(basename "$file")
	incus file push "$file" "$vm/root/$name" || return 1
	if [[ $kind == deb ]]; then
		in_vm env DEBIAN_FRONTEND=noninteractive apt-get install --yes "/root/$name"
	else
		in_vm pacman -U --noconfirm "/root/$name"
	fi
}

# Whether the machine has a TPM and KVM, set in step 1. Without a TPM
# secrets are sealed with the host key; without KVM the boxes that are
# virtual machines run as containers. Neither is a failure.
has_tpm=""
has_kvm=""

# why_expected <FAIL line> prints why the line is expected here, or
# nothing when it is a real failure.
why_expected() {
	local line=$1
	if [[ $line =~ chat\ channel|telegram|api\ key|401|Unauthorized|authentication ]]; then
		echo "invented secret"
	fi
}

# modes <doctor output>: the doctor's lines on what secrets are sealed to
# and what the boxes run as, each checked against the machine.
modes() {
	local output=$1 secrets boxes
	secrets=$(grep -E '^(ok|warn|FAIL) +secrets: ' <<<"$output" | head -n 1)
	boxes=$(grep -E '^(ok|warn|FAIL) +boxes: ' <<<"$output" | head -n 1)
	if [[ -n $has_tpm && $secrets == *"sealed to the TPM"* ]] || [[ -z $has_tpm && $secrets == *"sealed with the host key"* ]]; then
		result PASS "secrets mode" "$(sed -E 's/^[a-zA-Z]+ +//' <<<"$secrets")"
	else
		result FAIL "secrets mode" "TPM in the machine: ${has_tpm:-no}; doctor: ${secrets:-no line}"
	fi
	if [[ -n $has_kvm && $boxes == *"virtual machines"* ]] || [[ -z $has_kvm && $boxes == *"containers (no KVM)"* ]]; then
		result PASS "boxes mode" "$(sed -E 's/^[a-zA-Z]+ +//' <<<"$boxes")"
	else
		result FAIL "boxes mode" "KVM in the machine: ${has_kvm:-no}; doctor: ${boxes:-no line}"
	fi
}

# sort_fails <step> <output>: one summary line per FAIL line of the output,
# EXPECTED with its reason or FAIL; PASS when there is none but expected
# ones.
sort_fails() {
	local label=$1 output=$2 line why unexpected=0
	while IFS= read -r line; do
		[[ $line == FAIL* ]] || continue
		line=$(sed -E 's/^FAIL +//' <<<"$line")
		why=$(why_expected "$line")
		if [[ -n $why ]]; then
			result EXPECTED "$label" "$line ($why)"
		else
			result FAIL "$label" "$line"
			unexpected=1
		fi
	done <<<"$output"
	((unexpected)) || result PASS "$label" "no FAIL but expected ones"
}

# doctor_report <flags>: runs doctor and sorts its FAIL lines.
doctor_report() {
	local output
	output=$(in_vm claw doctor ${1:+"$1"} 2>&1)
	echo "$output"
	sort_fails "claw doctor${1:+ $1}" "$output"
	doctor_output=$output
}
doctor_output=""

# wait_boxes waits, up to 45 minutes, until the running kernel reports
# every box built: one "shared folder in <box>" line for each of the
# boxes doctor counts, and none being built or waiting to be. Boxes are
# built one after another. It stops early when none is being built and
# the kernel has logged a box it could not build: box_errors then has
# its log lines.
box_errors=""
wait_boxes() {
	local i report boxes built
	for i in $(seq 90); do
		sleep 30
		report=$(in_vm claw doctor 2>&1)
		boxes=$(grep -oE '[0-9]+ boxes' <<<"$report" | grep -oE '[0-9]+' | head -n 1)
		built=$(grep -cE '^(ok|FAIL) +shared folder in ' <<<"$report")
		if [[ -n $boxes ]] && ((built >= boxes)) && ! grep -qE 'box is being built|box is not built yet' <<<"$report"; then
			return 0
		fi
		box_errors=$(in_vm journalctl -u claw -o cat --no-pager 2>/dev/null | grep 'box could not be built' | sort -u)
		if [[ -n $box_errors ]] && ! grep -q 'box is being built' <<<"$report"; then
			return 1
		fi
	done
	return 1
}

# Incus emulates the TPM with swtpm, which must be installed on the host.
if [[ -n $tpm ]] && ! command -v swtpm >/dev/null; then
	result FAIL "virtual TPM" "swtpm is not installed on this host, and Incus needs it for --tpm: sudo pacman -S swtpm (Arch), sudo apt install swtpm (Debian, Ubuntu)"
	exit 1
fi

step "1. Launch $vm ($image${tpm:+, virtual TPM})"
if ! incus init "$image" "$vm" --vm -c limits.cpu=4 -c limits.memory=8GiB -d root,size=40GiB -c security.secureboot=false; then
	result FAIL "launch" "incus init $image"
	exit 1
fi
if [[ -n $tpm ]] && ! incus config device add "$vm" vtpm tpm; then
	result FAIL "launch" "adding the virtual TPM"
	exit 1
fi
if ! output=$(incus start "$vm" 2>&1); then
	echo "$output"
	result FAIL "launch" "$(head -n 1 <<<"$output")"
	exit 1
fi
wait_agent || {
	result FAIL "launch" "the machine's agent did not answer"
	exit 1
}
result PASS "launch" "$(in_vm uname -r)"

if [[ -n $nokvm ]]; then
	step "   Take KVM away inside the machine, as on a VPS without nested virtualisation"
	in_vm sh -c 'printf "blacklist kvm_intel\nblacklist kvm_amd\nblacklist kvm\ninstall kvm_intel /bin/false\ninstall kvm_amd /bin/false\ninstall kvm /bin/false\n" >/etc/modprobe.d/no-kvm.conf
		modprobe -r kvm_intel kvm_amd kvm 2>/dev/null; true'
fi

if ! in_vm grep -qw apparmor /sys/kernel/security/lsm; then
	if [[ $distro == arch ]]; then
		step "   Turn AppArmor on at boot (as host-prep.sh does) and restart"
		in_vm sh -c "
			if [ -f /etc/default/grub ] && command -v grub-mkconfig >/dev/null; then
				sed -i 's/^GRUB_CMDLINE_LINUX_DEFAULT=\"/&$param /' /etc/default/grub && grub-mkconfig -o /boot/grub/grub.cfg
			elif ls /boot/loader/entries/*.conf >/dev/null 2>&1; then
				sed -i '/^options /s/\$/ $param/' /boot/loader/entries/*.conf
			else
				echo 'no GRUB and no systemd-boot entries found' >&2; exit 1
			fi"
		incus restart "$vm" && wait_agent
	fi
	if in_vm grep -qw apparmor /sys/kernel/security/lsm; then
		result PASS "AppArmor active" "after adding $param"
	else
		result FAIL "AppArmor active" "$(in_vm cat /sys/kernel/security/lsm)"
	fi
else
	result PASS "AppArmor active"
fi
if in_vm test -e /dev/tpmrm0; then
	has_tpm=1
	result PASS "TPM" "/dev/tpmrm0 present: secrets are sealed to it and the host key"
else
	result "$([[ -n $tpm ]] && echo FAIL || echo PASS)" "TPM" "none in the machine: secrets are sealed with the host key"
fi
if in_vm test -e /dev/kvm; then
	has_kvm=1
	result "$([[ -n $nokvm ]] && echo FAIL || echo PASS)" "KVM in the machine" "/dev/kvm present: boxes that are virtual machines run as such"
else
	result PASS "KVM in the machine" "none: boxes that are virtual machines run as containers"
fi

step "2. Install $(basename "${old:-$package}")${checkout:+, over a set-up from a checkout}"
if [[ $kind == deb ]]; then
	in_vm apt-get update -q >/dev/null
else
	# The worldwide mirror first: the image's first mirror can be slow
	# enough for pacman to give up.
	in_vm sed -i '1i Server = https://geo.mirror.pkgbuild.com/$repo/os/$arch' /etc/pacman.d/mirrorlist
	in_vm pacman -Syu --noconfirm >/dev/null
fi

# sealed_to is what `claw secret set` says it sealed to: "Sealed <name>
# to this machine's TPM (" or "Sealed <name> with this machine's host key".
sealed_to='Sealed [a-z_]+ [^(]+'
seal() {
	local name=$1 target=$2 value=$3 output why
	if output=$(printf '%s\n' "$value" | incus exec "$vm" -- claw secret set "$name" --target "$target" 2>&1); then
		result PASS "secret $name" "$(grep -oE "$sealed_to" <<<"$output")"
	else
		echo "$output"
		why=$(why_expected "secret: $output")
		result "$([[ -n $why ]] && echo EXPECTED || echo FAIL)" "secret $name" "$(head -n 1 <<<"$output")${why:+ ($why)}"
	fi
}

# claw_answers waits up to two minutes for the kernel to answer.
claw_answers() {
	local i
	for i in $(seq 60); do
		in_vm claw status >/dev/null 2>&1 && return 0
		sleep 2
	done
	return 1
}

if [[ -n $checkout ]]; then
	step "   Set up from a checkout first: bin/claw bootstrap"
	incus file push --create-dirs --mode 0755 "$repo/bin/claw" "$vm/root/checkout/bin/claw"
	output=$(in_vm /root/checkout/bin/claw bootstrap 2>&1)
	echo "$output"
	sort_fails "checkout's bootstrap" "$(sed '/^Checking the result:/,$d' <<<"$output")"
	seal anthropic_api_key gateway 'sk-invented-for-a-test-0000'
	if [[ -n $has_tpm ]]; then
		# Sealed to the TPM alone, as versions before --with-key=auto
		# sealed every secret: it must still be read.
		in_vm sh -c 'f=/etc/credstore.encrypted/claw.anthropic_api_key
			systemd-creds decrypt --name=claw.anthropic_api_key "$f" - | systemd-creds encrypt --with-key=tpm2 --name=claw.anthropic_api_key - "$f.tpm2" && mv "$f.tpm2" "$f"' &&
			result PASS "a secret sealed as before" "anthropic_api_key, to the TPM alone" ||
			result FAIL "a secret sealed as before" "systemd-creds encrypt --with-key=tpm2 failed"
	fi
	in_vm systemctl start claw-litellm.service claw.service
	if claw_answers; then
		result PASS "Claw answers, from the checkout" "$(in_vm systemctl show --property ExecStart --value claw.service | grep -oE 'path=[^ ;]+')"
	else
		result FAIL "Claw answers, from the checkout" "$(in_vm journalctl -u claw -n 5 --no-pager 2>&1 | tail -n 5 | tr '\n' ' ')"
	fi
	# As on a host that ran from a checkout: its boxes built before the
	# package comes.
	step "   Wait for the checkout's boxes to be built"
	if wait_boxes; then
		result PASS "boxes built, from the checkout" "every box the kernel has"
	else
		result FAIL "boxes built, from the checkout" "${box_errors:-still building after 45 minutes}"
	fi
	in_vm sh -c 'echo "# vm-bootstrap: an owner edit that must survive" >>/etc/claw/config.yaml'
	before_data=$(in_vm sh -c 'find /var/lib/claw /home/claw -type f | sort')
	step "   Install the package over it"
	if output=$(install_package "$package" 2>&1); then
		echo "$output"
		result PASS "install over a checkout" "$(in_vm claw version 2>&1)"
	else
		echo "$output"
		result FAIL "install over a checkout" "the package manager failed (above)"
		exit 1
	fi
	for gone in /usr/local/bin/claw /etc/systemd/system/claw.service /etc/systemd/system/claw-litellm.service /etc/systemd/system/claw-offline-net.service; do
		if in_vm test -e "$gone"; then
			result FAIL "checkout's copy removed" "$gone is still there"
		elif grep -q "removed $gone" <<<"$output"; then
			result PASS "checkout's copy removed" "$gone, and said so"
		else
			result FAIL "checkout's copy removed" "$gone is gone, but bootstrap did not say so"
		fi
	done
	fragment=$(in_vm systemctl show --property FragmentPath --value claw.service)
	running=$(in_vm sh -c 'readlink /proc/$(systemctl show --property MainPID --value claw.service)/exe' 2>/dev/null)
	if in_vm systemctl --quiet is-active claw.service && [[ $fragment == /usr/lib/systemd/system/claw.service && $running == /usr/bin/claw ]]; then
		result PASS "Claw runs on the package" "$running, from $fragment"
	else
		result FAIL "Claw runs on the package" "active: $(in_vm systemctl is-active claw.service), unit $fragment, binary ${running:-none}"
	fi
	in_vm systemctl --quiet is-enabled claw.service && result PASS "the package's units enabled" ||
		result FAIL "the package's units enabled" "claw.service is $(in_vm systemctl is-enabled claw.service 2>&1)"
	in_vm grep -q 'an owner edit that must survive' /etc/claw/config.yaml &&
		result PASS "owner's config.yaml kept" || result FAIL "owner's config.yaml kept" "the edit is gone"
	after_data=$(in_vm sh -c 'find /var/lib/claw /home/claw -type f | sort')
	lost=$(comm -23 <(echo "$before_data") <(echo "$after_data"))
	[[ -z $lost ]] && result PASS "Claw's data kept" || result FAIL "Claw's data kept" "gone: $(echo "$lost" | head -n 5 | tr '\n' ' ')"
	if output=$(in_vm claw secret list 2>&1) && grep -q '^anthropic_api_key' <<<"$output" && ! grep -q 'cannot be read' <<<"$output"; then
		result PASS "secrets sealed before still read" "$(grep '^anthropic_api_key' <<<"$output")"
	else
		result FAIL "secrets sealed before still read" "$(head -n 3 <<<"$output" | tr '\n' ' ')"
	fi
	in_vm test -e /etc/apparmor.d/claw && result PASS "AppArmor profiles kept" "$(in_vm sh -c 'ls /etc/apparmor.d/claw*' | tr '\n' ' ')" ||
		result FAIL "AppArmor profiles kept" "/etc/apparmor.d/claw is gone"
elif install_package "${old:-$package}"; then
	result PASS "install" "$(in_vm claw version 2>&1)"
else
	result FAIL "install" "the package manager failed (above)"
	exit 1
fi
if [[ -n $checkout ]]; then
	: # Claw runs already: the checkout's set-up started it
elif in_vm systemctl --quiet is-active claw.service; then
	result FAIL "nothing runs before bootstrap" "claw.service is active"
else
	result PASS "nothing runs before bootstrap"
fi
if output=$(in_vm claw install 2>&1) && grep -q '^Blocks in /usr/share/blockclaw/blocks:' <<<"$output"; then
	result PASS "claw install lists the packaged blocks" "$(grep -c '^  ' <<<"$output") blocks"
else
	echo "$output"
	result FAIL "claw install lists the packaged blocks" "$(head -n 1 <<<"$output")"
fi

step "3. claw bootstrap"
output=$(in_vm claw bootstrap 2>&1)
echo "$output"
# Its own steps' FAIL lines: those before the doctor report it ends with.
sort_fails "bootstrap" "$(sed '/^Checking the result:/,$d' <<<"$output")"
step "   claw bootstrap, a second time: every step ok"
output=$(in_vm claw bootstrap 2>&1)
echo "$output"
changed=$(sed '/^Checking the result:/,$d' <<<"$output" | grep -E '^changed' | tr -s ' ' | tr '\n' ';')
[[ -z $changed ]] && result PASS "bootstrap again changes nothing" || result FAIL "bootstrap again changes nothing" "$changed"

step "4. Invented secrets"
# From a checkout, the key sealed then stays as it was sealed: doctor
# reads it below.
[[ -n $checkout ]] || seal anthropic_api_key gateway 'sk-invented-for-a-test-0000'
seal telegram_bot_token channel:telegram '000000000:invented-token-for-a-test'

step "5. Start Claw"
in_vm systemctl start claw-litellm.service claw.service
if claw_answers; then
	result PASS "Claw answers" "claw status"
else
	result FAIL "Claw answers" "$(in_vm journalctl -u claw -n 5 --no-pager 2>&1 | tail -n 5 | tr '\n' ' ')"
fi
gateway_answers() {
	local i
	for i in $(seq 30); do
		in_vm python3 -c 'import urllib.request; urllib.request.urlopen("http://127.0.0.1:4000/health/liveliness", timeout=5)' >/dev/null 2>&1 && return 0
		sleep 3
	done
	return 1
}
if gateway_answers; then
	result PASS "model gateway answers"
else
	why=$(why_expected "model gateway")
	result "$([[ -n $why ]] && echo EXPECTED || echo FAIL)" "model gateway answers" "$(in_vm journalctl -u claw-litellm -n 3 --no-pager 2>&1 | tail -n 3 | tr '\n' ' ')${why:+ ($why)}"
fi
step "   Wait for the boxes to be built"
if wait_boxes; then
	result PASS "boxes built" "every box the kernel has"
elif [[ -n $box_errors ]]; then
	echo "$box_errors"
	while IFS= read -r line; do
		result FAIL "boxes built" "$(sed -E 's/^level=ERROR msg="box could not be built" //' <<<"$line")"
	done <<<"$box_errors"
else
	result FAIL "boxes built" "still building after 45 minutes"
fi

step "6. Doctor"
doctor_report ""
modes "$doctor_output"
step "   Doctor --deep"
doctor_report --deep

if [[ -n $old ]]; then
	step "7. Upgrade to $(basename "$package")"
	in_vm sh -c 'echo "# vm-bootstrap: an owner edit that must survive" >>/etc/claw/config.yaml'
	before_data=$(in_vm sh -c 'find /var/lib/claw /home/claw -type f | sort')
	before_run=$(in_vm systemctl show --property InvocationID --value claw.service)
	if install_package "$package"; then
		result PASS "upgrade" "$(in_vm claw version 2>&1)"
	else
		result FAIL "upgrade" "the package manager failed (above)"
	fi
	in_vm grep -q 'an owner edit that must survive' /etc/claw/config.yaml &&
		result PASS "owner's config.yaml kept" || result FAIL "owner's config.yaml kept" "the edit is gone"
	after_data=$(in_vm sh -c 'find /var/lib/claw /home/claw -type f | sort')
	lost=$(comm -23 <(echo "$before_data") <(echo "$after_data"))
	[[ -z $lost ]] && result PASS "Claw's data kept" || result FAIL "Claw's data kept" "gone: $(echo "$lost" | head -n 5 | tr '\n' ' ')"
	after_run=$(in_vm systemctl show --property InvocationID --value claw.service)
	if in_vm systemctl --quiet is-active claw.service && [[ $after_run != "$before_run" ]]; then
		result PASS "Claw restarted"
	else
		result FAIL "Claw restarted" "active: $(in_vm systemctl is-active claw.service), same run: $([[ $after_run == "$before_run" ]] && echo yes || echo no)"
	fi
	if in_vm systemctl --quiet is-active claw-litellm.service; then
		result PASS "model gateway runs after the upgrade"
	else
		why=$(why_expected "model gateway")
		result "$([[ -n $why ]] && echo EXPECTED || echo FAIL)" "model gateway runs after the upgrade" "${why}"
	fi
	step "   Doctor after the upgrade"
	doctor_report ""
fi

((failed == 0))
