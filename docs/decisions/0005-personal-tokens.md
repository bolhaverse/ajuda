# 0005. Personal tokens that write, made on /api-docs

- Status: Accepted
- Date: 2026-12-20

## Context

Decision 0004 gave the API service tokens only, made on the server. Guto approved (2026-12-20) a
standard API page for every app: the docs always visible, and a signed-in person makes and
revokes their own tokens there. goweb's `WebTokens` (decision 0014 there) makes such tokens
read-only unless the app sets `AllowWrite` and says why in a decision: this one.

## Decision

- `/api-docs` is public (it holds no data); the menu links to it only for the team. A signed-in
  member on the team list makes tokens of 1, 7 or 30 days there (`WebTokens`, `Min` = on the
  team), sees their live ones and revokes them. `/equipe/api` redirects to it.
- **A personal token acts as its member, never more**: the boxes their role on the team list
  sees (decision 0003), their FreeScout user, their account in the log. It holds `read` and
  `conversations:write`, the same notes, replies and status the panel gives everyone on the team;
  a reply takes the conversation when nobody holds it, as on the panel. No take, release or
  move through the API.
- **Why writing**: the team answers requests from scripts and agents in their own name (Guto's
  case: an agent that drafts and posts replies). A read-only token would push them to the
  service token, which acts as the system user and hides who did it.
- The role comes from the team list, refreshed from bolha.us every 30 minutes, with no cache in
  between (until 1.4.0 a 30-minute cache sat under the 30-minute job, so it could take up to an
  hour): a member who leaves or is demoted keeps their old reach for up to 30 minutes, then the
  token sees less. A member who leaves the list has their personal tokens deleted at that sync
  (a sweep after every good sync), so coming back doesn't revive them. The role must also be one
  `AJUDA_ROLES` lets sign in. Service tokens (decision 0004) stay as they were.
- **Staleness** (1.4.0): if no sync has worked for 2 hours (bolha.us or the lookup token down),
  personal tokens answer 503 until one works, and the team is alerted once. The panel does not
  stop: it caps the session's role by the same list, sessions last 4 hours, and locking the team
  out while bolha.us is down would hurt more than it protects. The time of the last good sync is
  kept in the database (`sync_state`), so a restart doesn't reset the clock; when it is unknown
  (first start, database down at start) personal tokens wait for the first good sync, which runs
  as the process starts.
- **Owners** (1.4.0): only a token without an owner is a service token. An owner that isn't a
  `mastodon:<acct>` of the bolha.us sign-in is refused (403), never taken for a service token;
  likewise the panel takes only sessions from that sign-in (provider id `mastodon`), so another
  provider's account with a member's name is not them.
- **Audit** (1.4.0): a change through the API is logged as the member (or `token:<name>`) with
  `via = api:<token id>`, so it is told apart from a click on the panel.

## Consequences

- A leaked personal token acts as its member until it ends or they revoke it: 30 days at most,
  and the page lists last use.
- Owners are `source:id` of the sign-in; the team list is keyed by the id.
