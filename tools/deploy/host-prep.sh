#!/usr/bin/env bash
#
# host-prep.sh: one-time host preparation for Claw, mostly for Arch-based
# hosts such as CachyOS.
#
# It does the part that needs a reboot before Claw can be installed:
#
#   1. Turns AppArmor on at boot (kernel parameter in GRUB), unless it is
#      on already (Debian has it on by default), and makes the LTS kernel
#      the default boot entry where one is installed. Both are optional:
#      without GRUB (another bootloader, or a VPS whose bootloader is not
#      yours) this step says what it would do and leaves the bootloader
#      alone. Claw runs without AppArmor (doctor warns) and on any kernel;
#      the LTS kernel is a recommendation.
#   2. Enables the AppArmor service and installs a tiny self-test profile.
#
# `claw bootstrap` deliberately never edits the bootloader, so this lives
# here. Everything else, Incus's first set-up and the firewall included, is
# bootstrap's, after the reboot.
#
# Usage:
#   sudo tools/deploy/host-prep.sh            prepare the host, then reboot
#   sudo tools/deploy/host-prep.sh --cleanup  remove the self-test profile again
#
# Every step checks the current state first, so running it twice is safe.

set -euo pipefail

readonly LSM_PARAM='lsm=landlock,lockdown,yama,integrity,apparmor,bpf'
readonly LTS_KERNEL='/boot/vmlinuz-linux-cachyos-lts'
readonly GRUB_DEFAULTS='/etc/default/grub'
readonly GRUB_CFG='/boot/grub/grub.cfg'
readonly BACKUP_SUFFIX='.pre-claw'
readonly SELFTEST_PROFILE='/etc/apparmor.d/claw-preflight'
readonly LSM_FILE='/sys/kernel/security/lsm'

step() { printf '\n==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

require_root() {
    [[ ${EUID} -eq 0 ]] || die "run this with sudo"
    [[ -n ${SUDO_USER:-} && ${SUDO_USER} != root ]] ||
        die "run this with sudo from your own account, not from a root shell"
}

require_commands() {
    local cmd
    for cmd in apparmor_parser systemctl; do
        command -v "${cmd}" >/dev/null || die "missing command: ${cmd}"
    done
}

# Keeps the first backup only, so a second run never overwrites the original.
backup_once() {
    local file=$1
    if [[ ! -e ${file}${BACKUP_SUFFIX} ]]; then
        cp --archive "${file}" "${file}${BACKUP_SUFFIX}"
        info "backup: ${file}${BACKUP_SUFFIX}"
    fi
}

# Prints the value of one variable from /etc/default/grub.
grub_value() {
    local name=$1
    # shellcheck disable=SC1090
    (source "${GRUB_DEFAULTS}" && printf '%s' "${!name:-}")
}

add_lsm_parameter() {
    local cmdline
    cmdline=$(grub_value GRUB_CMDLINE_LINUX_DEFAULT)

    if [[ " ${cmdline} " == *" ${LSM_PARAM} "* ]]; then
        info "kernel parameter already present"
        return
    fi
    if [[ ${cmdline} == *lsm=* ]]; then
        die "GRUB_CMDLINE_LINUX_DEFAULT already has a different lsm= entry; add apparmor to it by hand"
    fi

    # Append inside the existing quotes, whichever quote character is used.
    sed --in-place --regexp-extended \
        "s|^(GRUB_CMDLINE_LINUX_DEFAULT=)(['\"])(.*)\2[[:space:]]*\$|\1\2\3 ${LSM_PARAM}\2|" \
        "${GRUB_DEFAULTS}"

    cmdline=$(grub_value GRUB_CMDLINE_LINUX_DEFAULT)
    [[ " ${cmdline} " == *" ${LSM_PARAM} "* ]] ||
        die "could not add ${LSM_PARAM} to ${GRUB_DEFAULTS}; restore ${GRUB_DEFAULTS}${BACKUP_SUFFIX} and edit it by hand"
    info "added: ${LSM_PARAM}"
}

make_lts_default() {
    if [[ $(grub_value GRUB_TOP_LEVEL) == "${LTS_KERNEL}" ]]; then
        info "LTS kernel is already the default entry"
        return
    fi

    if grep --quiet '^GRUB_TOP_LEVEL=' "${GRUB_DEFAULTS}"; then
        sed --in-place "s|^GRUB_TOP_LEVEL=.*|GRUB_TOP_LEVEL='${LTS_KERNEL}'|" "${GRUB_DEFAULTS}"
    else
        printf "GRUB_TOP_LEVEL='%s'\n" "${LTS_KERNEL}" >>"${GRUB_DEFAULTS}"
    fi

    [[ $(grub_value GRUB_TOP_LEVEL) == "${LTS_KERNEL}" ]] ||
        die "could not set GRUB_TOP_LEVEL in ${GRUB_DEFAULTS}"
    info "default boot entry: ${LTS_KERNEL}"
}

apparmor_active() {
    grep --quiet --word-regexp apparmor "${LSM_FILE}" 2>/dev/null
}

configure_bootloader() {
    step "Bootloader: AppArmor kernel parameter and LTS kernel as default (both optional)"
    local want_lsm="" want_lts=""
    if apparmor_active; then
        info "AppArmor is on already: no kernel parameter needed"
    else
        want_lsm=1
    fi
    if [[ -e ${LTS_KERNEL} ]]; then
        want_lts=1
    else
        info "${LTS_KERNEL} is not installed: the default kernel stays (the LTS kernel is recommended, not required)"
    fi
    [[ -n ${want_lsm}${want_lts} ]] || return 0
    if [[ ! -f ${GRUB_DEFAULTS} ]] || ! command -v grub-mkconfig >/dev/null; then
        info "no GRUB here: the bootloader is left alone"
        [[ -z ${want_lsm} ]] ||
            info "AppArmor stays off until ${LSM_PARAM} is on the kernel's command line; add it to your bootloader if it is yours to change (docs/install.md). Claw runs without it; doctor warns"
        return 0
    fi

    backup_once "${GRUB_DEFAULTS}"
    backup_once "${GRUB_CFG}"
    [[ -z ${want_lsm} ]] || add_lsm_parameter
    [[ -z ${want_lts} ]] || make_lts_default

    # grub-mkconfig validates the new file itself before replacing the old one.
    grub-mkconfig --output="${GRUB_CFG}" ||
        die "grub-mkconfig failed; ${GRUB_CFG} was left unchanged"
    [[ -z ${want_lsm} ]] || grep --quiet --fixed-strings "${LSM_PARAM}" "${GRUB_CFG}" ||
        die "${GRUB_CFG} was regenerated but does not contain ${LSM_PARAM}"
    info "regenerated ${GRUB_CFG}"
}

enable_apparmor() {
    step "AppArmor: service and self-test profile"
    systemctl --quiet enable apparmor.service
    info "apparmor.service enabled (it starts on the next boot)"

    cat >"${SELFTEST_PROFILE}" <<'EOF'
# Self-test profile installed by Claw's host-prep.sh.
# It confines nothing by itself: a process only enters it through
#   aa-exec -p claw-preflight -- <command>
# which lets an unprivileged user prove that AppArmor really enforces.
abi <abi/4.0>,
include <tunables/global>

profile claw-preflight {
  include <abstractions/base>

  /usr/bin/cat mr,
  /usr/lib/os-release r,
  /etc/os-release r,
  # /etc/hostname is deliberately not listed, so reading it must be denied.
}
EOF
    # Compile only (no kernel load): catches syntax errors before the reboot.
    # The parser's output is shown only on failure, because with AppArmor still
    # off it always prints a harmless warning about the missing kernel interface.
    local parser_output
    parser_output=$(apparmor_parser --skip-kernel-load --skip-cache "${SELFTEST_PROFILE}" 2>&1) ||
        die "the self-test profile does not compile: ${parser_output}"
    info "installed ${SELFTEST_PROFILE}"
}

cleanup_selftest() {
    step "Removing the AppArmor self-test profile"
    if [[ -e ${SELFTEST_PROFILE} ]]; then
        apparmor_parser --remove "${SELFTEST_PROFILE}" 2>/dev/null || true
        rm --force "${SELFTEST_PROFILE}"
        info "removed ${SELFTEST_PROFILE}"
    else
        info "nothing to remove"
    fi
}

print_next_steps() {
    cat <<EOF

Host preparation finished. Next:

  1. Reboot. If the machine has a TPM 2.0, enable it in the firmware setup
     (on a ThinkPad: F1, Security -> Security Chip -> Enabled, TPM 2.0).
     Without one, secrets are sealed with the host key (docs/security.md).
  2. After logging in, check:
       cat /sys/kernel/security/lsm       # lists apparmor, unless the bootloader was left alone
       aa-enabled                         # Yes, likewise
       ls /dev/tpmrm0                     # there, where the machine has a TPM
  3. Install BlockClaw and run: sudo claw bootstrap
     (docs/install.md goes on from there).

To undo the bootloader change, restore ${GRUB_DEFAULTS}${BACKUP_SUFFIX}
and run: grub-mkconfig -o ${GRUB_CFG}
EOF
}

main() {
    require_root
    require_commands

    if [[ ${1:-} == --cleanup ]]; then
        cleanup_selftest
        return
    fi
    [[ $# -eq 0 ]] || die "unknown argument: $1 (the only option is --cleanup)"

    configure_bootloader
    enable_apparmor
    print_next_steps
}

main "$@"
