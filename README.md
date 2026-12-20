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
- [Install](#install)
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

## Install

ajuda runs on any host with Docker. [`docker-compose.yml`](docker-compose.yml) brings
everything it needs: ajuda, PostgreSQL and [FreeScout](https://freescout.net), which holds the
conversations and the help mailboxes. Set aside an hour. Steps 2 and 3 happen in the Mastodon and
FreeScout web interfaces.

### 1. What you need

- **A Mastodon instance where you are an admin.** The team signs in with their accounts there,
  and their roles on it decide what each person sees.
- **FreeScout's [API & Webhooks](https://freescout.net/module/api-webhooks/) module.** ajuda talks
  to FreeScout only through it. It is a **paid** module, and each license works on **one** FreeScout
  install, bound to its address when you activate it.
- **E-mail:** three mailboxes FreeScout reads and sends from over IMAP/SMTP (general,
  council, founder; see [Who sees what](#who-sees-what)), plus a separate SMTP account
  for ajuda's notices to the team.
- **Two addresses behind HTTPS:** one for ajuda (e.g. `ajuda.example.social`) and one for
  FreeScout (e.g. `freescout.example.social`). Only an admin opens FreeScout, to set it up.

```sh
git clone https://gitlab.gutocarvalho.net/open/bolha/ajuda.git && cd ajuda
cp .env.example .env            # passwords and FreeScout's address: read by docker compose
cp ajuda.env.example ajuda.env  # ajuda's settings: filled in steps 2 and 3
```

Fill `.env`. Make each password with `openssl rand -hex 24`.

### 2. The Mastodon instance

All of this happens on the instance, signed in as an admin.

**a. The team's roles.** In *Administration → Roles*, the roles of the people who answer
(e.g. Moderator, Admin, Owner) are already there or you create them. For each role, write down
two things:
- its **name**, spelled exactly as the instance spells it;
- its **id**, the number in the address when you edit it: `/admin/roles/<id>/edit`.

In `ajuda.env`:
- `AJUDA_ROLES` lists the team's roles, e.g. `Owner=admin,Admin=admin,Moderator=editor`. Every
  role listed signs in and sees the general box; ajuda treats `admin` and `editor` the same.
- `AJUDA_COUNCIL_ROLES` and `AJUDA_FOUNDER_ROLES` say who also sees the council and founder
  boxes.
- `AJUDA_STAFF_ROLE_IDS` takes the ids of the team's roles: who gets notices.

The defaults are the bolhaverse's role names, so set all four.

**b. The sign-in app.** Register it once (the answer has `client_id` and `client_secret`):

```sh
curl -F client_name=ajuda -F scopes=profile \
  -F redirect_uris=https://ajuda.example.social/auth/callback \
  https://example.social/api/v1/apps
```

Put them in `AJUDA_CLIENT_ID` and `AJUDA_CLIENT_SECRET`, with `AJUDA_INSTANCE` and
`AJUDA_BASE_URL`.

**c. The @ajuda account.** It sends DMs to the team and to whoever asked, and it reads the team
list:
1. Create the account as usual.
2. In its *Preferences → Profile*, mark it as a bot.
3. Give it a role with the **Manage Users** permission (*Administration → Accounts → @ajuda →
   Change role*). Without that permission the admin API answers 403. Turn off "Display role
   badge" on that role if it shouldn't show on the profile.
4. Signed in as @ajuda, make two applications in *Preferences → Development → New application*,
   one per token, with only the scope each one needs:

| Application | Scope | Goes in | Required |
|---|---|---|---|
| ajuda-lookup | `admin:read:accounts` | `AJUDA_LOOKUP_TOKEN` | yes: the team list, and it caps each sign-in's role |
| ajuda-dm | `write:statuses` | `AJUDA_DM_TOKEN` | for DM notices |

5. Open each application and copy "Your access token".

**d. Test the tokens** before going on:

```sh
# 200 and a JSON list of the team (403: the role lacks Manage Users; 401: wrong token)
curl -s -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $AJUDA_LOOKUP_TOKEN" \
  "https://example.social/api/v2/admin/accounts?role_ids[]=<one of AJUDA_STAFF_ROLE_IDS>"
# 200 and the @ajuda account
curl -s -H "Authorization: Bearer $AJUDA_DM_TOKEN" https://example.social/api/v1/accounts/verify_credentials
```

### 3. FreeScout

```sh
docker compose up -d postgres freescout
docker compose logs -f freescout      # wait for the install to finish (a few minutes)
```

FreeScout answers only at its `FREESCOUT_URL`, so point your reverse proxy at `127.0.0.1:8094`
before going on. Then sign in with `FREESCOUT_ADMIN_EMAIL` and `FREESCOUT_ADMIN_PASSWORD`.

1. **Module:** in *Manage → Modules*, install API & Webhooks and activate it with your
   license key.
2. **API key:** in *Manage → API & Webhooks*, generate it and put it in
   `AJUDA_FREESCOUT_KEY`.
3. **Mailboxes:** in *Manage → Mailboxes → New mailbox*, make three (general, council, founder),
   each with its own address, plus its *Fetching* (IMAP) and *Sending* (SMTP) settings. Each id is
   the number in its address (`/mailbox/<id>`). They go in `AJUDA_MAILBOX_GENERAL`,
   `AJUDA_MAILBOX_COUNCIL` and `AJUDA_MAILBOX_FOUNDER`, all different.
4. **Webhook:** in *Manage → API & Webhooks*, add `http://ajuda:8080/hooks/freescout` with the
   events "Conversation created" and "Customer replied". `ajuda` is the container's name on
   compose's network.
5. **Webhook key**, which ajuda uses to check the webhook's signature:

```sh
K=$(docker compose exec -T freescout sh -c 'grep -h "^APP_KEY=" /data/config/.env /www/html/.env 2>/dev/null | head -1 | cut -d= -f2- | tr -d "\""')
printf '%s' "${K}webhook_key" | openssl dgst -md5 -r | cut -d' ' -f1   # → AJUDA_WEBHOOK_KEY
```

6. **ajuda's narrow grant** on FreeScout's database, now that its tables exist. It lets ajuda keep
   each member's FreeScout role in step with the team list:

```sh
docker compose exec -T postgres psql -U postgres -d freescout -f /freescout-grants.sql
```

Nobody on the team uses FreeScout. ajuda creates their FreeScout users itself, and they answer in
ajuda's panel.

### 4. ajuda

Fill in the rest of `ajuda.env` (`AJUDA_SECRET`, SMTP and `AJUDA_ALERT_TO`), then:

```sh
docker compose up -d
docker compose logs ajuda        # "ajuda X listening on :8080; ... freescout-db=true webhooks=true"
curl -s http://127.0.0.1:8080/healthz
```

Point your reverse proxy at `127.0.0.1:8080` for `AJUDA_BASE_URL`, and set
`AJUDA_TRUSTED_PROXIES` to its address. Then:
1. Open the form and send a test request: it should show up in the panel (`/equipe`) and in
   FreeScout's general box.
2. Sign in with a team account.
3. Make an API token on `/api-docs`.

### Upgrading

Change `AJUDA_IMAGE` in `.env` to the new release
(`registry.gutocarvalho.net/images/ajuda:X.Y.Z-BUILD`; see [CHANGELOG](CHANGELOG.md)) and run
`docker compose up -d`. ajuda migrates its own tables at start. Upgrade FreeScout the same way
with `FREESCOUT_IMAGE`, after reading its release notes.

### What else

Optional: what is known about the requester from outside, on the conversation page while it is
open (`AJUDA_IP_INFO`, `AJUDA_BREACHES`, `AJUDA_REPUTATION`, `AJUDA_DOMAINS` and the providers'
keys):
- where the form's IP is;
- whether the e-mail is in public breaches;
- whether the IP or the e-mail is in spam and abuse databases;
- the e-mail's domain.

It is goweb's `lookup` package, the same as aprova's. Answers stay a day in memory and are never
stored. The e-mail goes to the breach providers, its hash and the IP to the reputation ones, and
the domain to iptools and the domain's own site: say so in the privacy policy.

The image (`registry.gutocarvalho.net/images/ajuda`, public) is distroless, runs as nonroot and has
a read-only filesystem. `/data` holds the spool. The bolhaverse runs it from its own
infrastructure repo, with the same steps.

Coming from the 0.x form: run `ajuda -import-v0 /data/requests.jsonl` inside the container, with
the same variables. It brings the old requests in once, closed and with their dates, and FreeScout
e-mails nobody. Running it again skips what is already there.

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
