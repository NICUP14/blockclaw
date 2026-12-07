#!/bin/bash
# claw-protect: configuration in a box's state that only root
# changes (docs/security.md, "Protected configuration"). The base setup
# installs it as /usr/local/sbin/claw-protect in every instance.
#
#   claw-protect PATH...        protect paths of the state; for recipes
#   claw-protect lock           lock every protected path that exists
#   claw-protect list           print the protected paths, one per line
#   claw-protect write PATH     replace PATH, a protected path or a file
#                               inside one, with standard input; Claw
#                               runs it after the owner said yes
#
# A path is relative to the state, the agent user's home. The lock is a
# read-only bind mount of the path onto itself, and a plain bind mount of
# each folder on the way to it, made by root: the agent user cannot write
# through the first, cannot move or delete a mount point, and cannot undo
# a mount. Ownership stays the agent user's, so the folder looks the same
# on the host, and a virtual machine's shared folder, which refuses
# root's writes, works the same way.
set -euo pipefail

# state, uid and gid, written by the base setup.
# shellcheck source=/dev/null
. /etc/claw/protect.conf
list=/etc/claw/protected

fail() {
    echo "claw-protect: $*" >&2
    exit 1
}

# valid PATH: relative, with no empty, "." or ".." part.
valid() {
    local part
    local -a parts
    case "$1" in '' | /* | */ | *$'\n'* | *$'\r'*) return 1 ;; esac
    IFS=/ read -ra parts <<<"$1"
    for part in "${parts[@]}"; do
        case "$part" in '' | . | ..) return 1 ;; esac
    done
}

# entries prints the list, which must be root's and written by root alone.
entries() {
    [ -f "$list" ] && [ ! -L "$list" ] || return 0
    [ "$(stat -c %u "$list")" = 0 ] || fail "$list is not root's"
    case "$(stat -c %A "$list")" in ?????w???? | ????????w?) fail "$list is writable by others than root" ;; esac
    local rel
    while IFS= read -r rel; do
        if valid "$rel"; then printf '%s\n' "$rel"; fi
    done <"$list"
}

# no_links PATH: no part of PATH that exists is a symbolic link, so root
# follows nothing the agent user planted.
no_links() {
    local walk=$state part
    local -a parts
    IFS=/ read -ra parts <<<"$1"
    for part in "${parts[@]}"; do
        walk=$walk/$part
        [ ! -L "$walk" ] || return 1
        [ -e "$walk" ] || return 0
    done
}

# lock_one PATH pins each folder on the way and mounts PATH read-only. A
# path that does not exist yet is left for the owner's first write.
lock_one() {
    local rel=$1 walk=$state part
    local -a parts
    if ! no_links "$rel"; then
        echo "claw-protect: $rel leads through a symbolic link; not locked" >&2
        return 0
    fi
    [ -e "$state/$rel" ] || return 0
    IFS=/ read -ra parts <<<"$rel"
    for part in "${parts[@]:0:${#parts[@]}-1}"; do
        walk=$walk/$part
        if ! mountpoint -q "$walk"; then
            mount --bind "$walk" "$walk"
            # The state is usually a shared mount, and a bind of a folder
            # in it joins its peers: a lock made on top would be copied,
            # writable, to the state below. Private, it is not.
            mount --make-private "$walk"
        fi
    done
    # Asked of the mount table, not access(2): in a virtual machine the
    # shared folder refuses root, so -w is false for a path never locked.
    if ! locked "$state/$rel"; then
        mount --bind "$state/$rel" "$state/$rel"
        mount --make-private "$state/$rel"
        mount -o remount,bind,ro "$state/$rel"
    fi
}

# locked PATH: the topmost mount at PATH itself is read-only.
locked() {
    findmnt -rn -o OPTIONS --mountpoint "$1" | tail -n 1 | tr , '\n' | grep -qx ro
}

lock() {
    # At boot a virtual machine's shared folders come a moment after
    # systemd starts this.
    local tries=0 rel
    until mountpoint -q "$state"; do
        tries=$((tries + 1))
        [ "$tries" -le 120 ] || fail "$state is not mounted"
        sleep 0.5
    done
    while IFS= read -r rel; do lock_one "$rel"; done < <(entries | sort)
}

# write PATH: the new content is written by the agent user, with its own
# rights, in a mount namespace of the write's own where the locks are
# lifted; the instance never sees the path unlocked. A protected file is
# rewritten in place, so it never stands unlocked; anything else is
# written to a temporary name and renamed.
write() {
    local rel=$1 entry how=""
    valid "$rel" || fail "$rel is not a path inside the state"
    while IFS= read -r entry; do
        if [ "$rel" = "$entry" ]; then
            how=in-place
        elif [ -z "$how" ] && [[ "$rel" == "$entry"/* ]]; then
            how=rename
        fi
    done < <(entries)
    [ -n "$how" ] || fail "$rel is not protected"
    no_links "$rel" || fail "$rel leads through a symbolic link"
    [ ! -d "$state/$rel" ] || fail "$rel is a folder; write a file inside it"
    unshare --mount --propagation private -- "$0" unlocked-write "$rel" "$how"
    lock
}

# unlocked_write PATH HOW runs inside write's mount namespace.
unlocked_write() {
    local target round
    # A mount can stand under another at the same place (one the kernel
    # propagated), so this goes round until none is left.
    for round in 1 2 3 4 5 6 7 8; do
        mapfile -t targets < <(findmnt -rn -o TARGET | awk -v s="$state/" 'index($0, s) == 1' | sort -r)
        [ "${#targets[@]}" -gt 0 ] || break
        for target in "${targets[@]}"; do umount "$(printf '%b' "$target")" 2>/dev/null || true; done
    done
    [ "${#targets[@]}" = 0 ] || fail "could not lift the locks for the write (round $round)"
    cd "$state"
    exec setpriv --reuid "$uid" --regid "$gid" --clear-groups -- "$0" agent-write "$1" "$2"
}

# agent_write PATH HOW runs as the agent user.
agent_write() {
    local rel=$1 tmp
    umask 077
    mkdir -p -- "$(dirname -- "$rel")"
    if [ "$2" = in-place ] && [ -f "$rel" ]; then
        cat >"$rel"
        return
    fi
    tmp=$(mktemp -- "$rel.XXXXXX")
    cat >"$tmp"
    if [ -e "$rel" ]; then chmod --reference="$rel" -- "$tmp"; fi
    mv -fT -- "$tmp" "$rel"
}

usage="usage: claw-protect PATH... | lock | list | write PATH"
case "${1:-}" in
lock) lock ;;
list) entries ;;
write)
    [ $# = 2 ] || fail "$usage"
    write "$2"
    ;;
unlocked-write)
    # Only in write's own mount namespace, never the instance's.
    [ "$(id -u)" = 0 ] && [ $# = 3 ] || fail "$usage"
    [ "$(readlink /proc/self/ns/mnt)" != "$(readlink /proc/1/ns/mnt)" ] || fail "$usage"
    unlocked_write "$2" "$3"
    ;;
agent-write)
    [ "$(id -u)" = "$uid" ] && [ $# = 3 ] || fail "$usage"
    agent_write "$2" "$3"
    ;;
'' | -*) fail "$usage" ;;
*)
    for rel in "$@"; do
        valid "$rel" || fail "$rel is not a path inside the state"
        grep -qxF -- "$rel" "$list" || printf '%s\n' "$rel" >>"$list"
    done
    lock
    ;;
esac
