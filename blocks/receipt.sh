# shellcheck shell=bash
#
# receipt.sh: sourced by blocks/install and blocks/uninstall, the two
# scripts that read and write a block's receipt.
#
# A receipt, /var/lib/claw/blocks/<name>.installed, is what blocks/install
# put on the host for one block, one entry per line, its fields separated
# by a tab:
#
#   <what>  <path, or a secret's name>  [<sha256 of the file as installed>]
#
# <what> is one of:
#
#   box, step, step-files,  the block's own: blocks/install wrote them, or
#   box-part, skill, job,   found them identical to what it would write.
#   ability                 blocks/uninstall removes them. A job and an
#                           ability carry their checksum, so that one the
#                           owner changed since is kept.
#   kept-job, kept-ability  the owner's: in place, but different from the
#                           block's (edited, or a job switched off), so
#                           blocks/install kept it. Never removed.
#   secret                  a secret the block's ability names, or its
#                           secrets.yaml asks for. Never removed: it may
#                           serve something else too. Its request, while
#                           it waits, is.
#
# Only root reads and writes receipts: the folder is root's, 700, each
# file 600. The kernel's user owns /var/lib/claw around it, so a receipt is
# trusted only when it and its folder are still root's (receipt_trusted),
# and each path only where blocks/install writes (receipt_place).

receipts=/var/lib/claw/blocks

# receipt_trusted <file>: true when the receipt and its folder are root's
# and no one else may write them.
receipt_trusted() {
	local file=$1
	[[ -f "$file" && ! -L "$file" && -d "$receipts" && ! -L "$receipts" ]] || return 1
	[[ "$(stat -c '%u %a' "$receipts")" == "0 700" ]] || return 1
	local owner mode
	read -r owner mode < <(stat -c '%u %a' "$file")
	[[ "$owner" == 0 ]] && (((8#$mode & 8#022) == 0))
}

# receipt_place <what> <path>: true when the path is one blocks/install
# writes for that kind of entry, in /etc/claw, with no "." or ".." in it.
receipt_place() {
	local what=$1 path=$2 part='[a-z0-9][a-zA-Z0-9_.-]*'
	case "/$path/" in
	*/./* | */../*) return 1 ;;
	esac
	case "$what" in
	box) [[ "$path" =~ ^/etc/claw/boxes/$part$ ]] ;;
	step) [[ "$path" =~ ^/etc/claw/boxes/$part/recipe\.d/$part\.sh$ ]] ;;
	step-files) [[ "$path" =~ ^/etc/claw/boxes/$part/recipe\.d/$part$ ]] ;;
	box-part) [[ "$path" =~ ^/etc/claw/boxes/$part/box\.d/$part\.yaml$ ]] ;;
	skill) [[ "$path" =~ ^/etc/claw/skills/$part$ ]] ;;
	job | kept-job) [[ "$path" =~ ^/etc/claw/jobs/$part\.yaml$ ]] ;;
	ability | kept-ability) [[ "$path" =~ ^/etc/claw/abilities/$part\.yaml$ ]] ;;
	*) return 1 ;;
	esac
}

# receipt_entries <file>: prints the receipt's entries, without its
# comments, and fails at the first one that is not a valid entry, before
# anything is removed.
receipt_entries() {
	local file=$1 what path sum
	while IFS=$'\t' read -r what path sum; do
		[[ -z "$what" || "$what" == \#* ]] && continue
		if [[ "$what" == secret ]]; then
			[[ "$path" =~ ^[a-z][a-z0-9_]*$ ]] || {
				echo "$file: \"$path\" is not a secret's name" >&2
				return 1
			}
		elif ! receipt_place "$what" "$path"; then
			echo "$file: \"$what $path\" is not something blocks/install writes" >&2
			return 1
		fi
		printf '%s\t%s\t%s\n' "$what" "$path" "$sum"
	done <"$file"
}

# receipt_sum <file>: the checksum a receipt keeps of a job or an ability.
receipt_sum() { sha256sum <"$1" | cut -d ' ' -f 1; }

# receipt_changed <path> <sum>: true when the file is no longer the one
# blocks/install recorded: the owner edited it, switched it off or put a
# link there.
receipt_changed() {
	[[ -L "$1" || ! -f "$1" ]] && return 0
	[[ "$(receipt_sum "$1")" != "$2" ]]
}

# receipt_drop <what> <path> <sum> [dry]: removes one of the block's own
# entries, or keeps a job or an ability the owner changed since it was
# installed, as blocks/install keeps it. With dry it only says what it
# would do. The caller defines say.
receipt_drop() {
	local what=$1 path=$2 sum=$3 dry=${4:-}
	if [[ ! -e "$path" && ! -L "$path" ]]; then
		say gone "$what $path: no longer there"
	elif [[ -n "$sum" ]] && receipt_changed "$path" "$sum"; then
		say kept "$what $path: yours differs from what blocks/install put there; to remove it too: sudo rm $path"
	elif [[ -n "$dry" ]]; then
		say would "remove $what $path"
	else
		rm -rf -- "$path"
		say removed "$what $path"
	fi
}
