# 0007. PostgreSQL only, no SQLite

- Status: Accepted
- Date: 2026-12-21

## Context

The template's rule 3 (goweb 0010) is both databases: `<APP>_DB` a DSN or a SQLite file, the
SQL written once for both, the tests run on both.

## Decision

ajuda runs on PostgreSQL only (`AJUDA_DB` is a DSN, `pgkit`), and so do its tests
(`AJUDA_TEST_DB`, a database whose name ends in `_test`; CI starts one).

## Why

- ajuda already depends on PostgreSQL by nature: FreeScout runs on it, and ajuda reads
  FreeScout's database through a narrow grant (`AJUDA_FREESCOUT_DB`, staff.go: users and
  subscriptions) to keep each member's FreeScout user in step. An install without PostgreSQL
  can't exist, so SQLite would only be a second path to test.
- ajuda's own data is small (the private part of requests, the team list, the audit, sync
  state), all under the 1-year retention. It needs nothing SQLite would make easier.
- The fake FreeScout of the tests uses the same database (`users`, `subscriptions` tables),
  which is the shape of production.

## Consequences

- Running the tests locally needs a throwaway PostgreSQL (AGENTS.md > Commands).
- PostgreSQL-only features are fine here (advisory locks for the housekeeping, decision 0008).
- Revisit only if ajuda ever runs without FreeScout's PostgreSQL beside it.
