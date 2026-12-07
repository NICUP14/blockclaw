#!/usr/bin/env bash
#
# go-test.sh: runs go test for make test and make test-all, and keeps
# everything it prints in logs/<name>-<YYYY-MM-DD-HHMM>.log (tools/log.sh),
# so a run's output is never lost to a terminal's scrollback.
#
#   tools/test/go-test.sh test -race -short ./...
#   tools/test/go-test.sh test-all --brief -race -timeout 90m ./...
#
# With --brief the screen shows only one line per package as it finishes;
# the whole output, with every failing test's logs, is in the file. Either
# way the run ends with the failed tests and where the log is. The exit
# status is go test's.

set -uo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
# shellcheck source=../log.sh
source "$repo/tools/log.sh"

name=${1:?usage: go-test.sh <log name> [--brief] <go test arguments>...}
shift
brief=false
if [[ ${1:-} == --brief ]]; then
	brief=true
	shift
fi

# The terminal, before log_to sends standard output through the log.
exec 3>&1
log_to "$repo" "$name"
cd "$repo" || exit 1

if $brief && [[ -n $LOG_FILE ]]; then
	echo "Here one line per package; everything else is in the log."
	go test "$@" 2>&1 | tee -a "$LOG_FILE" | grep --line-buffered -E '^(ok|FAIL)[[:space:]]' >&3
	status=${PIPESTATUS[0]}
else
	go test "$@" 2>&1
	status=$?
fi

if [[ -n $LOG_FILE ]]; then
	failed=$(grep -E '^[[:space:]]*--- FAIL|^panic:' "$LOG_FILE")
	if [[ -n $failed ]]; then
		printf '\nFailed:\n%s\n' "$failed"
	fi
	printf 'logged in %s\n' "$LOG_FILE"
fi
exit "$status"
