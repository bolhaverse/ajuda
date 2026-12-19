# 0003. Who sees what is decided by ajuda alone

- Status: Accepted
- Date: 2026-12-19

## Context

Complaints about the team must not reach the people they are about (requirements of
2026-12-19): about someone on the moderation team, only the council (Sábios) and the founder;
about someone on the council, only the founder. The FreeScout key sees every mailbox, and the
team's FreeScout users are administrators (so they can be assigned anywhere).

## Decision

- Three FreeScout mailboxes, three boxes in ajuda: general (whole team), council (council and
  founder), founder (founder only). `policy.go` holds the rule.
- Every route with a conversation id loads it, maps its mailbox to a box and checks the role
  before showing or changing anything. A conversation the member can't see answers 404, as if it
  did not exist. A mailbox ajuda doesn't manage is invisible to everyone.
- Notifications (e-mail, DM) for a conversation go only to members who can see its box;
  Mattermost (a channel) only gets the general box.
- Taking a conversation someone else holds is for the council and the founder. Anyone who can
  see a conversation may move it up, to a box at least as restricted, including one they can't
  see (a misfiled complaint goes up); from then on they don't see it. Only the founder moves one
  down. Moving frees the conversation, so moving one someone else holds is for the council and
  the founder too. A move never reaches Mattermost.
- The role a member acts with is the one from sign-in, capped by the current team list from
  bolha.us (refreshed every 30 minutes; `AJUDA_LOOKUP_TOKEN` is required): someone demoted or
  removed loses access then, not when their session ends. Every notice about a conversation
  (takeovers included) checks the receiver's current role against its box.
- The DM a reply sends to the requester goes to a handle the requester typed and nobody
  verified: the panel says so, and the member ticks it per reply (unticked by default, Guto's
  choice of 2026-12-19; a confirmation of the handle by DM is the next step).

## Consequences

- One place to read and test (`TestPanelHidesRestrictedBoxes`, `TestHookSignatureAndAudience`).
- FreeScout's own permissions are not a safety net: anyone with the API key or a FreeScout login
  sees everything. Keep FreeScout off the internet and the key only in ajuda.
