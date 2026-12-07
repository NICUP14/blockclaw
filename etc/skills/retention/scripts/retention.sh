#!/usr/bin/env bash
#
# Workspace retention for Claw. See ../SKILL.md.
#
# Deletes scratch files of finished tasks, archives very old task folders
# and clears old files out of the share folders. It runs in the home
# box, the one that may change the workspace. It only ever works
# below the workspace's tasks, archive, inbox, share and kernel leftover
# folders, never inside state or any out/ folder of a task it keeps, and
# never follows a symbolic link: a link is removed as scratch or left
# alone, never what it points to.

set -euo pipefail

readonly WORKSPACE="${CLAW_WORKSPACE:-/home/claw/.claw}"
readonly SCRATCH_DAYS="${SCRATCH_DAYS:-7}"
readonly SHARE_DAYS="${SHARE_DAYS:-30}"
readonly ARCHIVE_DAYS="${ARCHIVE_DAYS:-60}"
# Unset or empty: the archive is kept for good.
readonly PURGE_DAYS="${PURGE_DAYS:-}"
# Numbers of tasks that are not finished; they are never touched.
readonly KEEP_TASKS=" ${KEEP_TASKS:-} "
readonly TASKS="${WORKSPACE}/tasks"
readonly ARCHIVE="${WORKSPACE}/archive"

scratch_removed=0
tasks_archived=0
tasks_purged=0

# A task counts as old when nothing in it changed for the given number of days.
task_is_older_than() {
    local task=$1 days=$2
    [[ -z $(find "${task}" -newermt "-${days} days" -print -quit) ]]
}

clean_scratch() {
    local task=$1 entry
    for entry in "${task}"/* "${task}"/.[!.]*; do
        [[ -e ${entry} || -L ${entry} ]] || continue
        case "$(basename "${entry}")" in
        in | out) continue ;;
        esac
        # rm removes a link itself, not what it points to.
        rm -rf -- "${entry}"
        scratch_removed=$((scratch_removed + 1))
        echo "removed scratch: ${entry#"${WORKSPACE}/"}"
    done
}

archive_task() {
    local task=$1
    mkdir -p "${ARCHIVE}"
    mv -- "${task}" "${ARCHIVE}/$(basename "${task}")"
    tasks_archived=$((tasks_archived + 1))
    echo "archived: tasks/$(basename "${task}")"
}

if [[ -d ${TASKS} && ! -L ${TASKS} ]]; then
    for task in "${TASKS}"/*; do
        # Only real task folders: a link could lead out of the workspace.
        [[ -d ${task} && ! -L ${task} ]] || continue
        [[ ${KEEP_TASKS} == *" $(basename "${task}") "* ]] && continue
        if task_is_older_than "${task}" "${ARCHIVE_DAYS}"; then
            archive_task "${task}"
        elif task_is_older_than "${task}" "${SCRATCH_DAYS}"; then
            clean_scratch "${task}"
        fi
    done
fi

if [[ -n ${PURGE_DAYS} && -d ${ARCHIVE} && ! -L ${ARCHIVE} ]]; then
    for task in "${ARCHIVE}"/*; do
        [[ -d ${task} && ! -L ${task} ]] || continue
        if task_is_older_than "${task}" "${PURGE_DAYS}"; then
            rm -rf -- "${task}"
            tasks_purged=$((tasks_purged + 1))
            echo "deleted from the archive: archive/$(basename "${task}")"
        fi
    done
fi

# Leftovers of the kernel, received files and shared files. find does not
# follow links, so a linked folder is left alone.
# A box's own folder in share is where its instance mounts it, so the
# folders right below share stay even when empty.
for leftover in "${WORKSPACE}/.outbox:1:1" "${WORKSPACE}/inbox:${SCRATCH_DAYS}:1" "${WORKSPACE}/share:${SHARE_DAYS}:2"; do
    IFS=: read -r dir days depth <<<"${leftover}"
    [[ -d ${dir} && ! -L ${dir} ]] || continue
    find "${dir}" -mindepth 1 ! -type d -mtime "+${days}" -delete 2>/dev/null || true
    find "${dir}" -mindepth "${depth}" -type d -empty -mmin +60 -delete 2>/dev/null || true
done

echo "retention: ${scratch_removed} scratch entries removed, ${tasks_archived} task folders archived, ${tasks_purged} deleted from the archive"
