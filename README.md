# ajuda

The bolhaverse's help desk: [ajuda.bolha.us](https://ajuda.bolha.us) (pt) and
[help.bolha.us](https://help.bolha.us) (en). Anyone can ask for help in a form; the moderation team
answers in a panel, signed in with their bolha.us account. [FreeScout](https://freescout.net) is the
engine behind it (conversations, the `ajuda@` mailbox, history), never seen by anyone.

## Contents

- [What it does](#what-it-does)
- [Who sees what](#who-sees-what)
- [Notices](#notices)
- [API](#api)
- [Running it](#running-it)
- [Architecture](#architecture)
- [Testing and security](#testing-and-security)
- [License](#license)

## What it does

**The form** (`/`): topic, message and how to reach the person (e-mail required; Mastodon and
WhatsApp optional). Every request becomes a FreeScout conversation; the answer goes to the
person's e-mail, and also by DM from @ajuda when they gave a Mastodon handle. Replying to the e-mail
continues the same conversation. Topics: sign-up or invite, my account, report, problem or service
down, suggestion, complaint about the team, something else.

The form doesn't depend on FreeScout or the database: it writes each request to a spool on
local disk and delivers it (now, or every 30 seconds until it works). Anti-abuse without third
parties: a honeypot field, a signed time token, 5 requests per IP per hour (IPv6 by /64), a global
budget per hour (past it, requests are held until someone on the council releases them) and a
ceiling on the spool.

**The panel** (`/equipe`): the queue by box (open, mine, unassigned, closed), each conversation
with what the form collected (IP included) and its history, and the actions: take, take over
(council and founder), let go, internal note, answer (by e-mail, and by DM when the member ticks
it, unticked by default: the handle is the requester's, unverified), change state, move up to a more restricted box
(only the founder moves one down). Someone removed or demoted on bolha.us loses access with the
next team list (every 30 minutes). Each person chooses whether to get DMs (`/equipe/preferencias`).

**On its own**: a conversation waiting on the requester for 14 days is closed with a note; closed
conversations, and everything ajuda kept about them, are deleted after a year.

## Who sees what

| Box | Gets | Who sees it |
|---|---|---|
| General | every topic but complaints about the team | the whole team (the roles that review in aprova) |
| Council | complaints about someone on the moderation team | the council (Sábios) and the founder |
| Founder | complaints about someone on the council | the founder |

Decided by ajuda alone ([decision 0003](docs/decisions/0003-authorization-in-ajuda.md)): a
conversation in a box someone can't see answers 404, and no notice about it reaches them.

## Notices

| Who | When | How |
|---|---|---|
| The team (who can see the box) | new conversation; a reply when nobody holds it | e-mail (always) and DM (unless turned off) |
| Whoever holds the conversation | the requester replied; someone took it over | the same |
| Mattermost | new conversation in the general box | channel webhook |
| `AJUDA_ALERT_TO` | the spool is stuck for 15 minutes; requests are being held | e-mail and Mattermost, without request text |

## API

A JSON API for scripts and agents, on goweb's API standard
([decision 0004](docs/decisions/0004-api-tokens.md)); the contract is at
[`/api/v1/openapi.json`](openapi.yaml) and `/api-docs` documents it for people, always,
signed in or not. Tokens only, sent as `Authorization: Bearer`; no session reaches the API.

- **Personal** ([decision 0005](docs/decisions/0005-personal-tokens.md)): signed in on the
  team, make, list and revoke your own on `/api-docs` (1, 7 or 30 days; read, plus
  `conversations:write` if you tick it). It acts as you: your role's boxes, your name in
  FreeScout and in the log; leaving the team ends it.
- **Service**: made on the server, one per consumer, acting as the system user:

```sh
docker exec ajuda /ajuda token add claude --days 90 --scope read --scope conversations:write
docker exec ajuda /ajuda token list
docker exec ajuda /ajuda token revoke <id>
```

| Scope | Lets the token |
|---|---|
| `read` (the default) | read the general box: queue, conversations, form data, log |
| `boxes:all` | read and change the council and founder boxes too |
| `conversations:write` | add notes, reply (FreeScout e-mails it) and change the status |

| Route | What |
|---|---|
| `GET /api/v1/health` | database, FreeScout and spool |
| `GET /api/v1/me` | the token, its scopes and boxes |
| `GET /api/v1/conversations?box=&status=open\|closed&limit=&offset=` | one box's conversations |
| `GET /api/v1/conversations/{id}` | messages, the form's private part, the log |
| `POST /api/v1/conversations/{id}/notes` | `{"text"}` |
| `POST /api/v1/conversations/{id}/replies` | `{"text", "status", "dm"}` |
| `POST /api/v1/conversations/{id}/status` | `{"status"}` |

```sh
curl -s -H "Authorization: Bearer $TOKEN" "https://ajuda.bolha.us/api/v1/conversations?status=open"
```

A conversation in a box the token can't see answers 404. Changes show in FreeScout as the system
user and in the log as `token:<name>`.

## Running it

Everything comes from `AJUDA_*` variables; [`.env.example`](.env.example) lists them all. It
needs:

- PostgreSQL for its own tables (migrations run at start);
- FreeScout with the API & Webhooks module: a system API key, three mailboxes, a webhook to
  `http://<ajuda>/hooks/freescout` for `convo.created` and `convo.customer.reply.created`, and a database
  role allowed to `UPDATE users(role)` and `DELETE FROM subscriptions`;
- a Mastodon app (scope `profile`) for the team's sign-in, a token with `admin:read:accounts` to
  list the team and their e-mails, and a token with `write:statuses` for the @ajuda account;
- an SMTP account that is not the `ajuda@` mailbox, for team notices.

Optional: what is known about the requester from outside, on the conversation page while it is open (`AJUDA_IP_INFO`, `AJUDA_BREACHES`, `AJUDA_REPUTATION`, `AJUDA_DOMAINS` and the providers' keys): where the form's IP is, the e-mail in public breaches, the IP and e-mail in spam and abuse databases, and the e-mail's domain. It is goweb's `lookup` package, the same as aprova's; answers stay a day in memory and are never stored. The e-mail goes to the breach providers, its hash and the IP to the reputation ones and the domain to iptools and the domain's own site: say so in the privacy policy.

The image is `registry.gutocarvalho.net/images/ajuda:X.Y.Z-BUILD` (distroless, nonroot,
read-only); `/data` holds the spool. The bolhaverse's install on kuma is
`infra-config/ajuda/setup.sh`.

Coming from the 0.x form: `ajuda -import-v0 /data/requests.jsonl` (inside the container, with
the same variables) brings its requests in once, closed, with their dates, and FreeScout writes to
nobody. Running it again skips what is already there.

## Architecture

```
person ──form──▶ ajuda ──spool──▶ FreeScout API ──▶ mailbox ajuda@ (IMAP/SMTP)
team ──bolha.us sign-in──▶ ajuda ──API──▶ FreeScout
FreeScout ──signed webhook──▶ ajuda ──▶ e-mail / DM / Mattermost
ajuda ──▶ PostgreSQL (private part of requests, staff, audit)
```

Go, one binary, server-rendered pages without JavaScript, shared code from
[goweb](https://gitlab.gutocarvalho.net/open/gcn/goweb) (sign-in, PostgreSQL) and the look from
[open/gcn/ui](https://gitlab.gutocarvalho.net/open/gcn/ui). Why FreeScout and what ajuda keeps:
[decision 0002](docs/decisions/0002-freescout-hidden-engine.md).

## Testing and security

`go test` runs against a real PostgreSQL with a fake FreeScout and a fake Mastodon (see
[AGENTS.md](AGENTS.md)). CI also runs betterleaks, govulncheck, trivy and the linters. Strict CSP
with no inline code, CSRF on every form, signed webhooks, requester text defanged in every message.

## License

MIT.
