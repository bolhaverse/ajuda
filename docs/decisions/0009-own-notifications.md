# 0009. Own notifications, not goweb notify

- Status: Accepted
- Date: 2026-12-21

## Context

The template's rule 9: an app that needs notifications uses goweb's `notify` (channels kept in
the database, set on the web, sent by the worker, each app formats its own text). ajuda sends
three kinds of message (notify.go, hooks.go): e-mail and Mastodon DMs to each team member,
Mastodon DMs to the person who asked, and a Mattermost post for the general box.

## Decision

ajuda keeps its own transports: SMTP (`AJUDA_SMTP_*`), Mastodon DM from @ajuda
(`AJUDA_DM_TOKEN`) and a Mattermost webhook (`AJUDA_MATTERMOST_WEBHOOK`), all configured from
the environment (decision 0006).

## Why

- **The receivers are people chosen per message, not channels.** Each notice goes to the
  members whose current role sees the box (`audience`, decision 0003), each by e-mail and, if
  they did not turn it off, by DM. `notify` sends to a configured channel; it has no "every
  member of this role, each in their own inbox" and no per-person opt-out.
- **Who may hear what is part of the authorization.** Restricted boxes must never reach a
  shared channel; Mattermost is only for the general box. Keeping that next to `audience`, and
  tested there (`TestHookSignatureAndAudience`), is safer than channel settings someone can
  change on a page.
- **Requester text is defanged** (no mention, no markup: `defang`, `mdEscape`, `qp`), and the
  team sender must never be the ajuda@ mailbox (`loadConfig`). Those rules live in notify.go.
- `notify` sends from the worker, which ajuda does not have yet (decision 0008).

## Consequences

- A new transport is code here, not a channel on a page.
- Revisit with the worker wave: `notify` could carry the transports (SMTP, Mastodon,
  Mattermost) while ajuda keeps choosing the receivers; the audience rules stay here.
