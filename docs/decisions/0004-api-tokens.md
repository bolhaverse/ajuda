# 0004. A JSON API with machine tokens only

- Status: Accepted
- Date: 2026-12-20

## Context

Guto asked (2026-12-20) for ajuda and aprova to be managed through an API with tokens, without a
user and password, following goweb's API standard (`docs/api-standard.md`) like the vigia apps.
The panel signs people in through bolha.us; a script or an agent has no such account.

## Decision

- `/api/v1` on `api.NewRouter`, the contract in `openapi.yaml` (embedded, served at
  `/api/v1/openapi.json`, checked against the routes by `TestAPISpecMatchesRoutes`), the standard
  health, errors and paging.
- **Tokens only** (`auth.RequireBearer` for reads, `RequireScope` for writes): no session reads
  the API, so the API needs no CSRF and its rules don't depend on the panel's sign-in. Tokens are
  made with `ajuda token add` on the server and kept hashed in `AJUDA_DATA_DIR/tokens.json`.
  Since 1.4.0 `--days` is required, 1 to 365: every service token ends (tokens made before keep
  their lifetime, which may be none; list them with `ajuda token list`).
- **Boxes stay closed by default**: a token reads the general box; `boxes:all` opens the council
  and founder boxes (complaints about the team), for a consumer of the council's only. A
  conversation in a box the token can't see answers 404, as in the panel (decision 0003).
- **Writes** (`conversations:write`): notes, replies and status. No take, release or move: those
  are about which person holds a request and stay in the panel. Changes run in FreeScout as the
  system user (`sistema-ajuda`) and go to the audit log as `token:<name>`.

## Consequences

- A leaked read token shows the general box with requesters' IPs and contacts: one token per
  consumer, the shortest lifetime that works, revoked with `ajuda token revoke`.
- The panel has an "API" page for the team that documents all this; it makes no tokens.
