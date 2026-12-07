# shellcheck shell=bash
#
# log.sh: sourced by the scripts that change or look at the host, so what
# they print is also kept in logs/ at the root of the repository:
#
#   source "$repo/tools/log.sh"
#   log_to "$repo" host-update
#
# From then on everything the script prints, to standard output and to
# standard error, still reaches the screen and is appended to
# logs/<name>-<YYYY-MM-DD-HHMM>.log (local time). The folder and the file
# belong to the account that ran sudo (or the one running the script
# without it), mode 700 and 600: they hold task texts. Nothing in logs/ is
# ever deleted by a script. LOG_FILE is set to the file, for a script
# that also writes to it directly (tools/test/go-test.sh); it stays empty
# when the run cannot be logged.

# log_to <repo> <name>
log_to() {
	local repo=$1 name=$2 owner group dir file
	LOG_FILE=""
	owner=${SUDO_USER:-}
	[[ -n $owner ]] || owner=$(id -un)
	group=$(id -gn "$owner" 2>/dev/null) || group=""
	# A link is followed: where the files are installed read-only, logs is
	# a link to a folder of its own (the package's, /var/log/blockclaw).
	dir=$(readlink -m "$repo/logs")
	file="$dir/$name-$(date +%Y-%m-%d-%H%M).log"

	(
		umask 077
		mkdir -p "$dir"
		touch "$file"
	) || {
		printf 'warning: cannot write %s; this run is not logged\n' "$file" >&2
		return 0
	}
	chmod 700 "$dir"
	chmod 600 "$file"
	if [[ $EUID -eq 0 && $owner != root ]]; then
		chown "$owner${group:+:$group}" "$dir" "$file" 2>/dev/null ||
			printf 'warning: cannot give %s to %s; it stays root'"'"'s\n' "$file" "$owner" >&2
	fi

	LOG_FILE=$file
	exec > >(tee -a "$file") 2>&1
	printf '(this run is logged in %s)\n' "$file"
}
