# 0008. Background jobs in the web process, under a lock

- Status: Superseded by 0011
- Date: 2026-12-21

## Context

The template's rule 8 (goweb 0006) puts background work in `<app> worker`, its own container,
scheduled in the database by goweb's `jobs.Runner` with a lease. ajuda runs three loops in the
web process (main.go): delivery of the spooled form requests every 30 s, the FreeScout events,
and `jobsLoop` (jobs.go): the team list every 30 minutes, autoclose and retention every hour.

We checked what happens with two instances: a second replica, or the old and the new container
overlapping in a deploy (`docker compose` recreate; each runs `housekeeping` as it starts).

- **Autoclose** lists pending conversations and, for each, adds a note and closes it. Two runs
  at the same moment would both add the note: the requester's conversation gets it twice.
  Run one after the other it is safe (a closed conversation is no longer pending).
- **Retention** deletes in FreeScout, then ajuda's rows. A second delete is a 404, taken as
  done, and `forgetConversation` is a plain DELETE: safe to repeat, only wasted work.
- **Staff sync** upserts the team list and ends the sessions of who left: safe to repeat. Each
  instance keeps in memory when its list was last fresh (personal tokens pause when it is
  stale), so every instance must keep running it.

## Decision

The jobs stay in the web process for now. Autoclose and retention run inside a PostgreSQL
session advisory lock (`pg_try_advisory_lock`, `store.tryLock`, key `housekeepingLock`) held
on its own connection for the round: an instance that doesn't get it skips the round and tries
again in an hour. The lock goes with the connection, so a process that dies mid-run frees it.
The staff sync is not locked (see above). `TestHousekeepingRunsOnce` covers it.

## Why

- Moving to `ajuda worker` with goweb's jobs is a new container and a new deploy shape for a
  single-instance app; the advisory lock gives the one guarantee that mattered (no double
  autoclose) in a few lines, on the database ajuda already has (decision 0007).
- ajuda runs one instance; the lock is for the deploy overlap and for a mistake, not for
  scaling.

## Consequences

- A round holds one of the pool's four connections while it runs (seconds, at most 20 minutes).
- With ajuda's database down the round is skipped (before, autoclose ran without its audit).
- The spool is on the instance's data volume: two replicas on separate volumes each deliver
  their own requests. ajuda is not meant to run as two replicas.
- Revisit in the worker wave of the standard: `ajuda worker` with `jobs.Runner`, the web process
  only enqueueing, and this lock removed.
