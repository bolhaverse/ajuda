# 0002. FreeScout as the hidden engine

- Status: Accepted
- Date: 2026-12-19

## Context

The 0.x form sent each request by e-mail, Mattermost and DM, and nobody could see who was
answering what. A help desk needs states, an assignee, internal notes, history and e-mail
replies threaded into the same request. Writing that is a lot of code that already exists, mature,
in FreeScout (AGPL, PHP). The team must not get a second account and a second interface, and the
form has to keep working when everything else is down (it is what people use then).

## Decision

- FreeScout keeps the conversations, the `ajuda@` mailbox (IMAP/SMTP), the history, the status and
  the assignee. It is never exposed: only ajuda reaches it, on the docker network, with one
  system API key.
- ajuda is everything people see: the public form and the team's panel (sign-in with bolha.us).
- Each team member acts through a FreeScout user of their own (no password, an address under the
  reserved `.invalid` domain, administrator role), so FreeScout's history names who did what.
  The API cannot set the role nor drop the default notification subscriptions, so ajuda has a
  narrow grant on FreeScout's database for exactly that (UPDATE of `users.role`, DELETE on
  `subscriptions`).
- ajuda keeps in its own PostgreSQL only what FreeScout has no place for: the form's private
  part (IP, Mastodon, WhatsApp, origin), the team list with DM preferences, and the panel's audit.
- The form writes to a spool on local disk first, then delivers; a crash between "created in
  FreeScout" and "saved" writes the conversation id into the spool file, so nothing is created
  twice.

## Consequences

- No ticket code of our own; FreeScout upgrades bring fixes.
- Two things depend on FreeScout's internals: the webhook signature
  (`md5(APP_KEY + "webhook_key")`) and the two tables of the grant. A FreeScout upgrade that
  changes either breaks sign-in of new members or webhooks; the tests describe what ajuda expects.
- FreeScout on PHP 8.5 answers 500 to POST /users after creating the user; ajuda looks the user
  up by e-mail instead of trusting the answer.
