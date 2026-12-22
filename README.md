# ajuda

The bolhaverse's help desk: [ajuda.bolha.us](https://ajuda.bolha.us) (pt) and
[help.bolha.us](https://help.bolha.us) (en). Anyone can ask for help in a form; the moderation team
answers in a panel, signed in with their bolha.us account. [FreeScout](https://freescout.net) is the
engine behind it (conversations, the `ajuda@` mailbox, history), never seen by anyone.

## Contents

- [How it works](#how-it-works)
- [Who sees what](#who-sees-what)
- [Install](#install)
- [API](#api)
- [Notices](#notices)
- [Architecture](#architecture)
- [Testing and security](#testing-and-security)
- [Development](#development)
- [Versions](#versions)
- [License](#license)

## How it works

**The form** (`/`): topic, message and how to reach the person (e-mail required; Mastodon and
WhatsApp optional). Every request becomes a FreeScout conversation; the answer goes to the
person's e-mail, and also by DM from @ajuda when they gave a Mastodon handle. Replying to the e-mail
continues the same conversation. Topics: sign-up or invite, my account, report, problem or service
down, suggestion, complaint about the team, something else.

The form doesn't depend on FreeScout or the database: it writes each request to a spool on
local disk and delivers it (now, or every 30 seconds until it works). Anti-abuse without third
parties: a honeypot field, a signed time token, 5 requests per IP per hour (IPv6 by /64), a global
budget per hour (past it, requests are held until someone on the council releases them) and
ceilings on the spool: 2000 waiting for delivery and, apart, 300 held, so a flood of held requests
never stops the ones within the budget (reaching the held ceiling alerts the team). A form token
already used is refused before it counts against an address, and a full per-address table drops
its oldest entry instead of refusing newcomers.

**The panel** (`/equipe`): the queue by box (open, mine, unassigned, closed), each conversation
with what the form collected (IP included) and its history, and the actions: take, take over
(council and founder), let go, internal note, answer (by e-mail, and by DM when the member ticks
it, unticked by default: the handle is the requester's, unverified), change state, move up to a more restricted box
(only the founder moves one down). Only the bolha.us sign-in reaches it. Someone removed or
demoted on bolha.us, or moved to a role outside `team.roles`, loses access with the next team
list (asked of bolha.us every 30 minutes, without a cache in between). Each person chooses whether to get DMs (`/equipe/preferencias`).

**On its own**: a conversation waiting on the requester for 14 days is closed with a note; closed
conversations, and everything ajuda kept about them, are deleted after a year. Both run every hour,
at minute 0, as one job of the web process (goweb jobs: the schedule and each run's counts are in
ajuda's database, table `jobs`; decision 0011).

## Who sees what

| Box | Gets | Who sees it |
|---|---|---|
| General | every topic but complaints about the team | the whole team (the roles that review in aprova) |
| Council | complaints about someone on the moderation team | the council (Sábios) and the founder |
| Founder | complaints about someone on the council | the founder |

Decided by ajuda alone ([decision 0003](docs/decisions/0003-authorization-in-ajuda.md)): a
conversation in a box someone can't see answers 404, and no notice about it reaches them.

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
cp panel.env.example panel.env  # ajuda's secrets: filled in steps 2 and 3
mkdir -p config && cp config.example.yaml config/ajuda.yaml   # every other setting: steps 2 to 4
```

Fill `.env`. Make each password with `openssl rand -hex 24`. In `config/ajuda.yaml`, set
`freescout.url` to `http://` and the `FREESCOUT_HOST` of `.env` (FreeScout answers only to that
name). The file must be readable by the container's user (uid 65532): `chmod 644`.

### 2. The Mastodon instance

All of this happens on the instance, signed in as an admin.

**a. The team's roles.** In *Administration → Roles*, the roles of the people who answer
(e.g. Moderator, Admin, Owner) are already there or you create them. For each role, write down
two things:
- its **name**, spelled exactly as the instance spells it;
- its **id**, the number in the address when you edit it: `/admin/roles/<id>/edit`.

In `config/ajuda.yaml`, under `team`:
- `roles` lists the team's roles, e.g. `[Owner=admin, Admin=admin, Moderator=editor]`. Every
  role listed signs in and sees the general box; ajuda treats `admin` and `editor` the same.
- `council_roles` and `founder_roles` say who also sees the council and founder boxes.
- `staff_role_ids` takes the ids of the team's roles: who gets notices.

The defaults are the bolhaverse's role names, so set all four.

**b. The sign-in app.** Register it once (the answer has `client_id` and `client_secret`):

```sh
curl -F client_name=ajuda -F scopes=profile \
  -F redirect_uris=https://ajuda.example.social/auth/callback \
  https://example.social/api/v1/apps
```

Put them in `AJUDA_CLIENT_ID` and `AJUDA_CLIENT_SECRET` in `panel.env`, and the instance and
ajuda's address in `instance` and `base_url` in `config/ajuda.yaml`.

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
  "https://example.social/api/v2/admin/accounts?role_ids[]=<one of team.staff_role_ids>"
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
   the number in its address (`/mailbox/<id>`). They go in `freescout.mailboxes` (`general`,
   `council`, `founder`), all different.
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

Fill in the rest: `AJUDA_SECRET` and `AJUDA_SMTP_PASSWORD` in `panel.env`, `notices.smtp` and
`notices.alert_to` in `config/ajuda.yaml`. Then:

```sh
docker compose up -d
docker compose logs ajuda        # "ajuda X listening on :8080; ... freescout-db=true webhooks=true"
curl -s http://127.0.0.1:8080/healthz
curl -s http://127.0.0.1:8080/readyz     # "not ready" while the database is down
```

Point your reverse proxy at `127.0.0.1:8080` for `base_url`, and set `trusted_proxies` to its
address. Then:
1. Open the form and send a test request: it should show up in the panel (`/equipe`) and in
   FreeScout's general box.
2. Sign in with a team account.
3. Make an API token on `/api-docs`.

### Upgrading

The compose uses `registry.gutocarvalho.net/images/ajuda:latest` unless `AJUDA_IMAGE` in `.env`
says otherwise. In production, pin the immutable `X.Y.Z-BUILD` tag there, and to upgrade change it
to the new release (see [CHANGELOG](CHANGELOG.md)) and run `docker compose pull && docker compose up -d`. ajuda migrates its own tables at start. Upgrade FreeScout the same way
with `FREESCOUT_IMAGE`, after reading its release notes.

### Settings

Every setting that is not a secret is in one file, [`ajuda.yaml`](config.example.yaml)
(decisions [0010](docs/decisions/0010-config-yaml-first.md) and
[0012](docs/decisions/0012-settings-only-in-the-file.md)), named by `AJUDA_CONFIG`; the compose
mounts `./config` read-only at `/config` (a directory, so an edit that replaces the file is seen).
`config.example.yaml` has every key, commented.

Names and places follow the shared standard (go-app-template, decision 0004): in the repository
`config.example.yaml` and `panel.env.example`; on a host, `/etc/ajuda/config/ajuda.yaml` mounted
read-only at `/config` (`AJUDA_CONFIG=/config/ajuda.yaml`), the secrets in `/etc/ajuda/panel.env`,
the data dir `/var/lib/ajuda` at `/data`, and the container `ajuda`. ajuda has no worker process
and no providers file (sign-in is the Mastodon instance's OAuth).

- `AJUDA_CONFIG` is required: without it ajuda does not start.
- The environment holds only secrets and where ajuda runs: `AJUDA_SECRET`,
  `AJUDA_CLIENT_ID`/`AJUDA_CLIENT_SECRET`, both DSNs (`docker-compose.yml` builds them from `.env`),
  the tokens and keys ([`panel.env.example`](panel.env.example)), `AJUDA_LISTEN`,
  `AJUDA_DATA_DIR` and `AJUDA_CONFIG`. A `*_env` key (e.g. `freescout.key_env`) can read a secret
  from another variable, outside `AJUDA_*` and used by that key alone.
- A setting that used to be a variable (`AJUDA_LANG`, `AJUDA_ROLES`, ...) refuses the start while
  it is set, and the message names the key to use instead (never the value). Each key's former
  variable is in `fileKeys` (`config_file.go`), e.g. `AJUDA_MAILBOX_GENERAL` is
  `freescout.mailboxes.general`.
- A key left out takes its default, or is refused when it is required. Unknown keys are refused,
  and errors name the key, never the value.
- ajuda reads the file again every 30 s. `lang` and `en_hosts` change at once; any other change
  waits for a restart, and the log says which keys (`restart to apply ...`).
- A file that doesn't load is refused and the last good one stays, across restarts too: its copy
  is kept in ajuda's database.

Optional: what is known about the requester from outside, on the conversation page while it is
open (`lookups` in `ajuda.yaml`, and the providers' keys in the environment):
- where the form's IP is;
- whether the e-mail is in public breaches;
- whether the IP or the e-mail is in spam and abuse databases;
- the e-mail's domain.

It is goweb's `lookup` package, the same as aprova's. Answers stay a day in memory and are never
stored. The e-mail goes to the breach providers, its hash and the IP to the reputation ones, and
the domain to iptools and the domain's own site: say so in the privacy policy.

The image (`registry.gutocarvalho.net/images/ajuda`, public) is distroless, runs as nonroot and has
a read-only filesystem. `/data` (writable) holds the spool, the service tokens (`tokens.json`) and
the sessions ended by logout or by leaving the team (`sessions.json`, `AJUDA_SESSIONS_FILE` to move it). The bolhaverse runs it from its own
infrastructure repo, with the same steps.

Coming from the 0.x form: run `ajuda -import-v0 /data/requests.jsonl` inside the container, with
the same variables. It brings the old requests in once, closed and with their dates, and FreeScout
e-mails nobody. Running it again skips what is already there.

## API

Everything the panel does is in the JSON API, under `/api/v1` on ajuda's own address, on goweb's
API standard ([decision 0004](docs/decisions/0004-api-tokens.md)).

### Getting a token

Open **API** in the team's menu (`/api-docs`). The page documents every route from the contract,
always, signed in or not. Signed in on the team, the same page makes a token (`ajuda_...`, with a
name you pick), shows it once, and lists and revokes your own tokens. Send it as
`Authorization: Bearer ajuda_...`. Cookies never reach the API.

There are two kinds of token:
- **Personal** ([decision 0005](docs/decisions/0005-personal-tokens.md)): made on `/api-docs`,
  for 1, 7 or 30 days. It can read, plus `conversations:write` if you tick it. It acts as you: your
  role's boxes, and your name in FreeScout and in the log. Leaving the team list deletes it (coming
  back doesn't revive it). If the team list hasn't been refreshed from bolha.us for 2 hours,
  personal tokens answer 503 until it is (the team is alerted once; the panel keeps working).
- **Service**: made on the server, one per consumer, for 1 to 365 days (`--days` is required). It
  acts as the system user and shows in the log as `token:<name>`:

```sh
docker exec ajuda /ajuda token add backup --days 90 --scope read
docker exec ajuda /ajuda token list
docker exec ajuda /ajuda token revoke <id>
```

| Scope | Lets the token |
|---|---|
| `read` (every token) | read the boxes its owner sees (the general box for a service token): queue, conversations, form data, log |
| `boxes:all` | service tokens only: read and change the council and founder boxes too |
| `conversations:write` | add notes, reply (FreeScout e-mails it) and change the status |

### Endpoints

| | |
|---|---|
| `GET /api/v1/openapi.json` | The contract (OpenAPI 3.1), public; `/api-docs` shows it for people |
| `GET /api/v1/health` | Health in goweb's standard format (database, FreeScout, spool) |
| `GET /api/v1/me` | Who the token acts as (`kind`, `acct`, `role`), its scopes, boxes and expiry |
| `GET /api/v1/conversations?box=&status=open\|closed&limit=&offset=` | One box's conversations, newest first |
| `GET /api/v1/conversations/{id}` | Messages, the form's private part, the log |
| `POST /api/v1/conversations/{id}/notes` | Internal note: `{"text"}` |
| `POST /api/v1/conversations/{id}/replies` | Reply to the requester (FreeScout e-mails it): `{"text", "status", "dm"}` |
| `POST /api/v1/conversations/{id}/status` | `{"status"}`: `active`, `pending` or `closed` |

A conversation in a box the token can't see answers 404, as if it didn't exist. A personal token's
reply takes the conversation if nobody holds it.

### Errors

Errors come as `{"error": "code", "message": "..."}` (goweb's standard body; programs read
`error`, the message is for people). Every answer carries `version`. An unknown path under
`/api/` answers a JSON 404 (405 for a wrong method).

| Status | Code | |
|---|---|---|
| 400 | `bad_json`, `bad_parameter` | Body not JSON, or a query parameter out of range |
| 401 | `unauthorized` | No token, or it ended or was revoked |
| 403 | `forbidden` | Missing scope, or the token's owner left the team list |
| 404 | `not_found` | No such conversation, or in a box the token can't see |
| 422 | `invalid` | The body parsed but a field is wrong; `fields` says which |
| 429 | `too_many_attempts` | Too many bad tokens in a row |
| 503 | `unavailable` | FreeScout or the database didn't answer; try again |

### Examples

```sh
TOKEN=ajuda_...             # from /api-docs, kept in your vault
API=https://ajuda.example.social/api/v1

curl -s -H "Authorization: Bearer $TOKEN" $API/me
curl -s -H "Authorization: Bearer $TOKEN" "$API/conversations?status=open"
curl -s -H "Authorization: Bearer $TOKEN" $API/conversations/123

# internal note for the team
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"text": "Same person as #98."}' $API/conversations/123/notes

# reply to the requester and wait for their answer
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"text": "Thanks, we are looking into it.", "status": "pending"}' $API/conversations/123/replies
```

## Notices

| Who | When | How |
|---|---|---|
| The team (who can see the box) | new conversation; a reply when nobody holds it | e-mail (always) and DM (unless turned off) |
| Whoever holds the conversation | the requester replied; someone took it over | the same |
| Mattermost | new conversation in the general box | channel webhook |
| `notices.alert_to` | the spool is stuck for 15 minutes; requests are being held | e-mail and Mattermost, without request text |

## Architecture

```
person ──form──▶ ajuda ──spool──▶ FreeScout API ──▶ mailbox ajuda@ (IMAP/SMTP)
team ──bolha.us sign-in──▶ ajuda ──API──▶ FreeScout
FreeScout ──signed webhook──▶ ajuda ──▶ e-mail / DM / Mattermost
ajuda ──▶ PostgreSQL (private part of requests, staff, audit)
```

Go, one binary, server-rendered pages without JavaScript, shared code from
[goweb](https://gitlab.gutocarvalho.net/open/gcn/goweb) (sign-in, PostgreSQL) and the look from
[open/base/ui](https://gitlab.gutocarvalho.net/open/base/ui). Why FreeScout and what ajuda keeps:
[decision 0002](docs/decisions/0002-freescout-hidden-engine.md).

## Testing and security

`go test` runs against a real PostgreSQL with a fake FreeScout and a fake Mastodon (see
[AGENTS.md](AGENTS.md)). CI also runs betterleaks, govulncheck, trivy and the linters. Strict CSP
with no inline code, CSRF on every form, signed webhooks, requester text defanged in every message.

Please report vulnerabilities to contato@gutocarvalho.net, not in a public issue.

## Development

```sh
AJUDA_TEST_DB='postgres://postgres@127.0.0.1:5432/ajuda_test?sslmode=disable' go test -p 1 ./...
```

Tests that need PostgreSQL skip themselves without `AJUDA_TEST_DB`; they own that database, so
point it at a throwaway one. [`AGENTS.md`](AGENTS.md) is the guide for changing ajuda, by hand or
with a coding agent: the commands, a map of the code and the rules a change must keep, with the
tests that guard each one.

Before opening a merge request, run `scripts/pre-pr.sh`: it runs every check of the pipeline
locally, with only Docker and git. [CONTRIBUTING.md](CONTRIBUTING.md) has the rest.

## Versions

`X.Y.Z-BUILD`: `X.Y.Z` in `VERSION`, `BUILD` the pipeline number. The image is
`registry.gutocarvalho.net/images/ajuda:X.Y.Z-BUILD` (public); pin that tag in production. What
changed in each one: [CHANGELOG](CHANGELOG.md).

## License

MIT.

