# 0011. Housekeeping as goweb jobs, in the web process

- Status: Accepted
- Date: 2026-12-21
- Supersedes: 0008

## Context

1.4.x ran autoclose and retention on an hourly ticker in the web process, under a PostgreSQL
advisory lock (0008), and left the worker wave of the standard for later. The template's rule
(goweb 0006) is `<app> worker` in its own container with goweb's `jobs.Runner`: the schedule
and a queue with unique slot keys and leases in the database.

A worker container doesn't fit ajuda. What runs in the background mostly can't leave the web
process:

- **the spool** is on the web container's local disk, written by the form and delivered by the
  web process every 30 s (rule 1: the form works with FreeScout and the database down);
- **the FreeScout events** go through an in-memory channel from the webhook handler;
- **the staff sync** ends panel sessions and deletes personal tokens in `sessions.json` and
  `tokens.json`, files the web process owns and keeps in memory.

Only autoclose and retention could move, and a container for two FreeScout calls an hour is a
new deploy shape for nothing. ajuda stays one replica either way (the spool and the session
files are per instance).

## Decision

- Autoclose and retention are **one goweb job kind, `housekeeping`** (autoclose, then
  retention, retention even if autoclose failed), run by a `jobs.Runner` **started by the web
  process** (`s.runner()` in jobs.go, next to the other loops in main.go). One kind because the
  Runner schedules one periodic kind, the two always ran together in that order, and two kinds
  would take the lock twice for nothing.
- The schedule is in the database (`goweb-jobs-1`, appended after `goweb-confkit-1`): hourly at
  minute 0, America/Sao_Paulo, written on the first tick (`install` in `settings_log`). Ticks
  every minute; lease 1 h, well above the run's own 20 min timeout (`TestJobsFitTheLease`).
- A new database queues only the current hour's slot, which runs at once (as 1.4's run at start
  did), never the hours before it; cutoffs come from `jobs.autoclose_days` and
  `jobs.retention_days` at run time, exactly as before (`TestFirstTickNoCatchUp`).
- **The advisory lock stays**: the job takes `housekeepingLock` for each run. During the deploy
  from 1.4.x the old container's ticker takes the same key; a job that finds it busy ends `done`
  with `skipped: …` (that work is being done right now) and the next slot runs as usual, never
  a failure (`TestHousekeepingRunsOnce`).
- The staff sync stays a 30-minute ticker in the web process; the spool delivery and the event
  loop don't change.
- No "run now": ajuda has no admin page and the API no admin scope. If ever needed it is one
  `Enqueue(jobHousekeeping, jobs.ManualKey(jobHousekeeping), …)` behind a founder-only action,
  never run inline. Until then an operator can queue one in SQL (`INSERT INTO jobs (kind,
  unique_key, run_at, created_by, created_at) VALUES ('housekeeping', 'housekeeping@manual',
  now(), '<who>', now())`); the next tick runs it.

## Consequences

- Every run leaves a row in `jobs` with its counts (never error text: that goes to the log).
  About 24 rows a day; nothing prunes them yet.
- A shutdown cancels a running job; main waits up to 5 s for it to record how it ended. One
  killed before that stays `running` until its lease ends and the next start runs it again
  (both steps are safe to repeat).
- While ajuda's database is down the tick logs one line a minute and nothing runs.
- **The lock can go** once no 1.4.x can run against this database (after the 1.5.0 deploy, with
  no way back to 1.4.x planned): the queue's slot keys already keep a slot to one run.
- Revisit if ajuda ever needs more than one replica (then the spool and the session and token
  files must move first), or if background work appears that doesn't need the web process.
