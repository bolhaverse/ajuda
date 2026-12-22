# Decisions

One short file per decision that would be expensive to change later: the data model, how
sign-in works, which grants the app needs, what is stored where and for how long, an
external service it depends on. Small choices that the code and its tests already explain
don't need one.

- Name: `NNNN-short-title.md`, numbered in order (`0002-...`, `0003-...`). Never renumber.
- Copy [`0000-template.md`](0000-template.md). Keep it to one screen.
- A decision is never edited to say something else: write a new one that supersedes it and
  set the old one's status to `Superseded by NNNN`.
- Write it in the same commit as the change it explains, or before it.

Small apps may never have more than [0001](0001-record-decisions.md). That is fine.

## Index

- [0001](0001-record-decisions.md) Record expensive decisions here
- [0002](0002-freescout-hidden-engine.md) FreeScout as the hidden engine
- [0003](0003-authorization-in-ajuda.md) Who sees what is decided by ajuda alone
- [0004](0004-api-tokens.md) A JSON API with machine tokens only
- [0005](0005-personal-tokens.md) Personal tokens that write, made on /api-docs
- [0006](0006-config-from-env.md) Config only from the environment (superseded by 0010)
- [0007](0007-postgresql-only.md) PostgreSQL only, no SQLite
- [0008](0008-jobs-in-the-web-process.md) Background jobs in the web process, under a lock (superseded by 0011)
- [0009](0009-own-notifications.md) Own notifications, not goweb notify
- [0010](0010-config-yaml-first.md) Settings in ajuda.yaml, over the environment for 1.x (fallback superseded by 0012)
- [0011](0011-housekeeping-as-jobs.md) Housekeeping as goweb jobs, in the web process
- [0012](0012-settings-only-in-the-file.md) Settings only in ajuda.yaml, the environment only for secrets
