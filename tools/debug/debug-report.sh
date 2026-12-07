#!/usr/bin/env bash
#
# debug-report.sh: what Claw did in the last hours, to read or to show.
# It only reads (sqlite3 -readonly); it changes nothing. Arguments in the
# audit log are already redacted by Claw; no secret value is in it.
#
#   make debug               # the last 3 hours
#   make debug HOURS=8       # the last 8
#   sudo tools/debug/debug-report.sh [hours]
#
# It prints the report and keeps it in
# logs/debug-report-<YYYY-MM-DD-HHMM>.log, yours to read (tools/log.sh).

set -euo pipefail
hours=${1:-3}
[[ $hours =~ ^[0-9]+$ ]] || {
	echo "usage: sudo $0 [hours], a whole number of hours" >&2
	exit 2
}
[[ $EUID -eq 0 ]] || {
	echo "run it with sudo: the databases are the claw user's" >&2
	exit 1
}
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../log.sh
source "$repo/tools/log.sh"
log_to "$repo" debug-report

db=/var/lib/claw/db
since=$(($(date +%s) - hours * 3600))

q() { sqlite3 -readonly -header -column "$1" "$2"; }

echo "== claw status"
claw status || true

echo
echo "== tasks created in the last $hours h (continues: the earlier task a late reply continues)"
q "$db/core.db" "SELECT id, kind, job, continues, status, role, steps, round(cost_usd,3) AS usd,
       datetime(started,'unixepoch','localtime') AS started, substr(goal,1,100) AS goal
  FROM tasks WHERE created >= $since ORDER BY id;"

echo
echo "== what you wrote to those tasks (their own words), in order"
q "$db/core.db" "SELECT task_id, seq, substr(replace(text,char(10),' '),1,160) AS text
  FROM task_intent WHERE task_id IN (SELECT id FROM tasks WHERE created >= $since) ORDER BY task_id, seq;"

echo
echo "== messages waiting for a running task"
q "$db/core.db" "SELECT task_id, untrusted, substr(replace(text,char(10),' '),1,160) AS text FROM task_inbox ORDER BY id;"

echo
echo "== model calls by task and purpose, last $hours h (tokens; cache_read is billed at about a tenth)"
q "$db/core.db" "SELECT task_id AS task, purpose, role, model, count(*) AS calls,
       sum(input) AS input, sum(cache_read) AS cache_read, sum(cache_write) AS cache_write,
       sum(output) AS output, round(sum(usd),4) AS usd
  FROM usage WHERE ts >= $since GROUP BY task_id, purpose, role, model ORDER BY task_id, usd DESC;"

echo
echo "== each model call of the most expensive task, last $hours h"
q "$db/core.db" "SELECT datetime(ts,'unixepoch','localtime') AS time, purpose, role, input, cache_read, cache_write, output, round(usd,4) AS usd
  FROM usage WHERE ts >= $since AND task_id = (SELECT task_id FROM usage WHERE ts >= $since AND task_id != 0
    GROUP BY task_id ORDER BY sum(usd) DESC LIMIT 1) ORDER BY id;"

echo
echo "== every tool call and its check, last $hours h"
q "$db/audit.db" "SELECT id, datetime(ts,'unixepoch','localtime') AS time, task_id AS task, worker_id AS w, tool, effect,
       verdict, decided_by AS by, ok, duration_ms AS ms,
       substr(replace(reason,char(10),' '),1,90) AS reason,
       substr(replace(args,char(10),' '),1,140) AS args,
       substr(replace(error,char(10),' '),1,120) AS error
  FROM calls WHERE ts >= $since ORDER BY id;"

echo
echo "== the jobs' results, last $hours h (kind job; a job's check that started nothing has no task)"
q "$db/core.db" "SELECT t.id, t.job, s.name AS chat, t.status,
       datetime(t.created,'unixepoch','localtime') AS created,
       substr(replace(coalesce(nullif(t.error,''), t.result),char(10),' '),1,160) AS result
  FROM tasks t JOIN spaces s ON s.id = t.space_id
  WHERE t.kind = 'job' AND t.created >= $since ORDER BY t.id;"

# A job with a check keeps what it last read in its .output file, written
# only when that changed. Its last run against its last change says why a
# run started nothing: the same output (no model at all), or a change the
# fast model judged not worth telling (a watch call above, no task). A
# .broken file is a check that failed; it is retried after broken_retry.
echo
echo "== the jobs' checks: last run, last change of what the check read, broken since"
state=/var/lib/claw/modules/jobs/.state
for run in "$state"/*.last-run; do
	[[ -e $run ]] || continue
	base=${run%.last-run}
	name=$(basename "$base")
	name=${name%-*}
	changed=-
	[[ -e $base.output ]] && changed=$(date -r "$base.output" '+%F %T')
	broken=-
	[[ -e $base.broken ]] && broken=$(date -r "$base.broken" '+%F %T')
	printf '%-24s last run %-25s check changed %-19s broken %s\n' "$name" "$(cat "$run")" "$changed" "$broken"
done

echo
echo "== the jobs' notebooks: what their runs keep for the next one, and judge by"
for notebook in "$state"/*.notebook; do
	[[ -e $notebook ]] || continue
	name=$(basename "${notebook%.notebook}")
	echo "-- ${name%-*}"
	cat "$notebook"
	echo
done

echo
echo "== Claw's log, last $hours h"
journalctl -u claw --since "-${hours}h" --no-pager | tail -200
