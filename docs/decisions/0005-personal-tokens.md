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
- The role comes from the team list, refreshed from bolha.us every 30 minutes: a member who
  leaves or is demoted keeps their old reach for up to that long, then the token answers 403 or
  sees less. Service tokens (decision 0004) stay as they were.

## Consequences

- A leaked personal token acts as its member until it ends or they revoke it: 30 days at most,
  and the page lists last use.
- Owners are `source:id` of the sign-in; the team list is keyed by the id.
