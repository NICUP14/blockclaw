---
name: retention
description: Clean up the workspace on a schedule - delete scratch files of finished tasks, archive old task folders and clear old shared files, never touching results or a box's state
---

# Workspace retention

Run by the scheduled retention job. Results in a task's `out/` folder stay; everything else a finished task left behind is scratch.

## Steps

1. Load this skill; it tells you where its script is.
2. Find the tasks that are not finished: `system.tasks` with `since_hours` 1440 and `limit` 200, and note the numbers of those queued, running or waiting.
3. Run the script with the `shell` tool in the `home` box (`box` `home`), the one box that may change the workspace, giving it those numbers. The skill's folder is read-only, so copy the script into the work folder the command starts in and run the copy:

       cp <skill folder>/scripts/retention.sh . && KEEP_TASKS="<numbers, separated by spaces>" bash retention.sh

   It takes these settings from the environment:
   - `KEEP_TASKS`: tasks it never touches, the unfinished ones.
   - `SCRATCH_DAYS` (default 7): a task folder where nothing changed for that long counts as finished, and its scratch files are deleted.
   - `ARCHIVE_DAYS` (default 60): after that long the whole task folder moves to `/home/claw/.claw/archive`.
   - `PURGE_DAYS` (default: never): after that long a folder in the archive is deleted, results and all. Give it only when the owner asked for it.
   - `SHARE_DAYS` (default 30): files in the share folders not changed for that long are deleted.
4. The script prints what it did. If it printed nothing but its summary line of zeros, end the job with `report` kind `nothing`. It counts what it did, never how much space that freed: when any count is above 0, or it reported an error, report what changed, in its counts.

## What the script touches

All of it below the workspace `/home/claw/.claw`:

- In each task folder not modified for `SCRATCH_DAYS`: everything except `in/` and `out/`.
- Task folders not modified for `ARCHIVE_DAYS`: moved, whole, to `archive/`.
- With `PURGE_DAYS`: folders in the archive not modified for that long, deleted.
- Files in `share/` older than `SHARE_DAYS`, and empty folders below a box's share folder (never the box's folder itself).
- Leftovers of the kernel: `.outbox` older than a day; received files in `inbox` older than `SCRATCH_DAYS`.

It never touches the tasks in `KEEP_TASKS`, `state` (each box's own files, which the home box cannot see anyway), `modules` (read-only there), or the `out/` folder of a task it keeps. It never follows a symbolic link: a link in a task's scratch is removed as a link, and a task folder that is a link is left alone. A box's own work folders in its state are the kernel's to clear: it removes one nobody touched for two weeks.
