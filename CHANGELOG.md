# Changelog

All notable changes to ajuda. Versions follow [SemVer](https://semver.org/).

## 2.2.0 — 2026-12-22

### Added
- `/livez` and `/readyz`, for Kubernetes: the first says the process answers, the second that it
  can take requests (its database answers and it is not stopping). `/healthz` stays as it was.

### Fixed
- Stopping or updating the app no longer cuts the requests it was still answering.

## 2.1.0 — 2026-12-22

**The environment example is `panel.env.example`, and the compose reads `panel.env`** (go-app-template decision 0004: one name per app). Nothing in ajuda itself changes: no new setting, no new table, and an install that passes its environment some other way upgrades with no change.

### Changed

- `ajuda.env.example` is now `panel.env.example`; `docker-compose.yml` reads `env_file: panel.env`. The rest already followed 0004: `./config` mounted read-only at `/config`, `AJUDA_CONFIG=/config/ajuda.yaml`, the container `ajuda`. ajuda has no worker and no providers file, so there is no `worker.env.example` or `auth.example.yaml`.
- The README says where each file lives on a host: `/etc/ajuda/config/ajuda.yaml` at `/config`, `/etc/ajuda/panel.env`, `/var/lib/ajuda` at `/data`.

### Upgrading

- With this repository's compose: `mv ajuda.env panel.env` before `docker compose up -d`.

## 2.0.0 — 2026-12-21

**`AJUDA_CONFIG` is required, and settings are read only from `ajuda.yaml`** (decision 0012). An install with every setting in the file and none of the former setting variables left in its environment upgrades with no change. No new table.

### Breaking

- **Without `AJUDA_CONFIG` ajuda does not start.** The 1.4 start from the environment alone is gone.
- **Settings come only from the file.** A key the file leaves out takes its default, or is refused when it is required (the error names the key); the variable is never read.
- **A former setting variable refuses the start.** If any of `AJUDA_BASE_URL`, `AJUDA_LANG`, `AJUDA_EN_HOSTS`, `AJUDA_FAMILY`, `AJUDA_TRUSTED_PROXIES`, `AJUDA_INSTANCE`, `AJUDA_FREESCOUT_URL`, `AJUDA_MAILBOX_*`, `AJUDA_ROLES`, `AJUDA_COUNCIL_ROLES`, `AJUDA_FOUNDER_ROLES`, `AJUDA_STAFF_ROLE_IDS`, `AJUDA_ALERT_TO`, `AJUDA_SMTP_HOST`, `AJUDA_SMTP_PORT`, `AJUDA_SMTP_USER`, `AJUDA_SMTP_FROM`, `AJUDA_AUTOCLOSE_DAYS`, `AJUDA_RETENTION_DAYS`, `AJUDA_IP_INFO`, `AJUDA_BREACHES`, `AJUDA_REPUTATION` or `AJUDA_DOMAINS` is set, the start stops with a message naming each one and its key (`AJUDA_LANG (ajuda.yaml: lang)`), never the value.
- The environment holds only secrets and where ajuda runs: `AJUDA_SECRET`, `AJUDA_CLIENT_ID`, `AJUDA_CLIENT_SECRET`, `AJUDA_DB`, `AJUDA_FREESCOUT_DB`, the tokens and keys (or the variables a `*_env` key names), `AJUDA_LISTEN`, `AJUDA_DATA_DIR` and `AJUDA_CONFIG`. goweb's other sign-in variables (`AJUDA_SESSIONS_FILE`, ...) still work as before.
- `docker-compose.yml` mounts `./config` read-only at `/config` and sets `AJUDA_CONFIG=/config/ajuda.yaml`; `AJUDA_FREESCOUT_URL` left it for `freescout.url` in the file. `ajuda.env.example` lists secrets only.
- Decision 0010's 1.x fallback is superseded by 0012; the rest of 0010 (strict file, `*_env` rules, reload, last good copy) stands.

### Upgrading

- Run 1.5.0 first and read its start log: `config: <path> (<digest>), sets ...`. A `config: still from the environment, not in the file: ...` line lists the variables the file doesn't hold yet: write each in `ajuda.yaml` (the key is in `ajuda.env.example` of 1.5.0, `[ajuda.yaml: key]`), restart, and repeat until the line is gone.
- Then delete **every** former setting variable from the environment, also those the file already sets (1.5.0 doesn't list those, but 2.0 refuses them). With 1.5.0's `docker-compose.yml`, that includes its `AJUDA_FREESCOUT_URL` line: take the new compose, or move the value to `freescout.url`. Without the file yet: `config.example.yaml` has every key; set `AJUDA_CONFIG` and mount the file (a directory mount, readable by uid 65532).
- Then change the image to 2.0.0. If it refuses to start, the log names each variable left and its key.

## 1.5.0 — 2026-12-21

No setting to change: without `AJUDA_CONFIG` ajuda starts exactly as 1.4.3, from the environment. Five tables more in ajuda's database (`confkit_last_good`, and `settings`, `settings_log`, `jobs`, `jobs_meta` for the housekeeping job), migrated at start.

### Added

- **Settings in one file, `ajuda.yaml`** (decision 0010). `AJUDA_CONFIG` names it; `config.example.yaml` has every key, commented. Unknown keys are refused, and an error names the key, never the value. Secrets stay in the environment; a `*_env` key (such as `freescout.key_env`) can read one from another variable.
- **Reload.** ajuda reads the file again every 30 s. `lang` and `en_hosts` change at once; any other change waits for a restart, and the log says which keys. A file that doesn't load is refused, the log says why, and the last good one stays in use. Its copy is kept in the database, so a restart on a broken file starts on it.

### Changed

- With a file, a key it sets wins over its `AJUDA_*` variable, and the variables still fill in what it leaves out. The start log lists them (`config: still from the environment, ...`). **Reading settings from the environment goes away in the next major:** by then every setting marked `[ajuda.yaml: key]` in `ajuda.env.example` must be in the file.
- Decision 0006 (config only from the environment) is superseded by 0010.
- **Autoclose and retention are a scheduled job** (decision 0011, superseding 0008): goweb's jobs runner, still inside the web process (no new container). They run every hour at minute 0; the schedule and each run's result (counts only) are in ajuda's database, table `jobs`. The first start runs the current hour once, with the same cutoffs as before (`jobs.autoclose_days`, `jobs.retention_days`), and never catches up on missed hours. While a 1.4.x container still overlaps the deploy, a run that finds it working records `skipped` and leaves the hour to it. The team list sync, the spool delivery and the FreeScout events don't change.

### Adopting the file

- Write `ajuda.yaml` from `config.example.yaml` with your current values: one key for each variable marked `[ajuda.yaml: ...]` in `ajuda.env.example`. Leave the secrets out.
- Mount it read-only in the container (e.g. `/etc/ajuda/ajuda.yaml:/config/ajuda.yaml:ro`) and set `AJUDA_CONFIG=/config/ajuda.yaml`.
- Restart and read the log: `config: <path> (<digest>), sets ...`, and no `still from the environment` line once every setting is in the file.
- Then delete those variables from the env file, keeping `AJUDA_SECRET`, `AJUDA_CLIENT_ID`, `AJUDA_CLIENT_SECRET`, the DSNs, the tokens and keys, `AJUDA_LISTEN` and `AJUDA_DATA_DIR`.

## 1.4.3 — 2026-12-21

No new setting.

- **Panel forms have a size limit.** Every action on the panel refuses a form over 64 KiB before reading it; releasing the held requests in particular used to read up to 10 MB and, with a form it couldn't read, released them anyway. Now it answers 400 and keeps them held.
- **Autoclose and retention run in one instance at a time.** When two ajudas overlap (the old and the new container during an upgrade), the second skips the hourly round instead of adding the "closed automatically" note twice to the same conversation. While ajuda's database is down the round waits for the next hour.
- goweb v0.28.0 (it moved to `open/base/goweb`; no change in behaviour).
- **Installing outside the bolhaverse:** `docker-compose.yml` now brings everything (ajuda, PostgreSQL and FreeScout, with the spool on a volume and the databases and roles made on first boot), and the README has the steps: the Mastodon instance (roles, Manage Users, the sign-in app, the @ajuda account and its two tokens, how to test them), FreeScout (the paid API & Webhooks module, mailboxes, webhook, webhook key, ajuda's narrow grant), the first start and upgrades. The settings split in two: `.env` for compose (passwords, FreeScout's address) and `ajuda.env` for the app, with neutral example values.

## 1.4.2 — 2026-12-20

- **Status at a glance:** a pending conversation's tag is amber and a closed one's green, on the conversation and in the queue.
- **Internal notes stand out:** the note's block is tinted amber, with a stronger border, and its tag is filled, so it can't be mistaken for a reply.
- goweb v0.26.0: the API's token check is the Auth's own (`RequireBearer` method), which checks a local account's owner on every use; token events are logged with the sign-in events.

## 1.4.1 — 2026-12-20

goweb v0.25.0. No new required setting: `/data` was already writable.

- **Logging out ends the session on the server.** A copy of the cookie stops working at once, also after a restart: ended sessions are kept in `/data/sessions.json` (`AJUDA_SESSIONS_FILE` moves it). Cookies from before this version are only cleared by logout and end on their own within the session lifetime.
- **Leaving the team ends the panel sessions too.** When a sync with bolha.us finds a member no longer on the list, every session they hold ends with their personal tokens, so coming back later does not revive an old cookie.
- `ajuda token add` still needs `--days`, 1 to 365; goweb's `--days 0` (a token that never ends) stays refused. Fixed: a `--days` written right after `--by` or `--scope` (which goweb reads as their value) no longer passes for one, so `ajuda token add --by --days 30` can't make a token that never ends.
- The IP lookups skip more addresses that are not on the public internet (CGNAT, benchmarking, documentation and reserved ranges, NAT64, 6to4, Teredo): a requester behind 6to4 or Teredo gets no origin or reputation card; the e-mail checks still run.

## 1.4.0 — 2026-12-20

Security fixes from the review of 2026-12-20 (Strix and by hand). No new setting.

- **The form survives a flood from many addresses.** A form token already used is refused before it counts against an address, so one token replayed from thousands of addresses no longer fills the per-address table; a full table drops its oldest entry instead of refusing everyone new. Held requests (over the hourly budget) have their own ceiling of 300, apart from the 2000 waiting for delivery, so a held flood no longer makes the form answer 503 to everyone; reaching it alerts the team, at most once an hour.
- **Personal tokens can't become service tokens.** Only a token without an owner is a service token; an owner ajuda doesn't recognise is refused (403). The panel takes only the bolha.us sign-in.
- **The team list is fresh.** The 30-minute job asks bolha.us every time (a cache under it could make a removal take an hour). If no update works for 2 hours, personal tokens answer 503 until one does, and the team gets one alert; the panel keeps working (decision 0005). The time of the last good update is kept in the database, so a restart doesn't reset the clock; personal tokens wait for the first update after the upgrade (it runs at start).
- **Leaving the team deletes personal tokens**, so coming back doesn't revive them; a member moved to a role that can't sign in (`AJUDA_ROLES`) loses the panel and the API.
- **Service tokens always end:** `ajuda token add` needs `--days`, 1 to 365. Tokens made before keep their lifetime; check them with `ajuda token list`.
- The conversation's log tells a change through the API from a click on the panel: `via` holds `api:<token id>` (in the API and on the page).

## 1.3.2 — 2026-12-20

- **The lookup cards line up:** in the e-mail history and reputation tables, the source and each result now sit on the same line (the cells align on the text baseline, not on the top), and the column headers no longer carry a band that started at the text's edge.

## 1.3.1 — 2026-12-20

- **The API page reads better** (goweb v0.23.1, open/gcn/ui 0.5.0): the routes legend is its own card (methods and scope, with `public`), scopes and errors have color (each scope with a short name and a read or write tag, each error colored by family, the error body as a real example), the examples are syntax-highlighted on the server, and the errors card follows the page's language.

## 1.3.0 — 2026-12-20

- **Personal API tokens.** Signed in, a member of the team makes, lists and revokes their own tokens on `/api-docs` (1, 7 or 30 days). A personal token acts as them: the boxes their role sees, their name in FreeScout and in the conversation's log; it stops working when they leave the team list (decision 0005). Service tokens (`ajuda token add`) are as before.
- **The API page is `/api-docs`**, in the look every app shares, built from the same contract the tests check: the docs are always there, signed in or not. The menu shows it to the team; `/equipe/api` redirects to it.
- `GET /api/v1/me` says who the token acts as (`kind`, `acct`, `role`).

## 1.2.0 — 2026-12-20

- A JSON API at `/api/v1`, on the same standard as the other apps (contract at `/api/v1/openapi.json`): the queue, one conversation with its messages, form data and log, and notes, replies and status changes. It takes tokens only, no user and password: `ajuda token add <name>` on the server. A token reads the general box; the council and founder boxes need their own scope, and so do changes, which the log records under the token's name.
- The team's menu has an API page that explains how to use it.

## 1.1.2 — 2026-12-20

- `ajuda -import-v0 <requests.jsonl>` brings the requests of the 0.x form into FreeScout once, at cutover: each one closed, with its original date and its private part (IP, contacts, where it came from), marked imported so FreeScout writes to nobody. Running it again skips what is already there.
- A conversation that is created already closed tells nobody.

## 1.1.1 — 2026-12-20

- What is known from outside is one card per line instead of three columns. Each card says it in one line at the top (no breaches, 4 reports, registered 6 years ago, a parked domain), in green, yellow or red, with the details beside it; reputation is a table with the IP and the e-mail side by side.

## 1.1.0 — 2026-12-19

- **New, optional settings: `AJUDA_IP_INFO`, `AJUDA_BREACHES`, `AJUDA_REPUTATION`, `AJUDA_DOMAINS` and `AJUDA_HIBP_KEY`, `AJUDA_ABUSEIPDB_KEY`, `AJUDA_CLEANTALK_KEY`.**
- The conversation page shows the requester and the request in two colored boxes, and below them what is known from outside, the same as aprova: where the form's IP is, the e-mail in public breaches, spam and abuse reports about the IP and e-mail, and the e-mail's domain (registration, hosting, whether a site answers). Only while the conversation is open; nothing is stored.

## 1.0.2 — 2026-12-19

- The conversation tells who wrote what by color: the person who asked in blue on the left, the team in the accent color on the right, internal notes dashed, events plain.
- A reply by e-mail no longer repeats the quoted earlier messages, and one without a name shows the sender's e-mail.
- Fixed: the header of each message looked like a pill since 1.0.1.

## 1.0.1 — 2026-12-19

- The team's queue looks like the other bolha dashboards: the boxes as buttons, cards that count open requests, requests with you, unassigned ones and those closing by themselves within 3 days (each card filters the queue), and a table with the topic, the account the person typed and how long ago it last moved.
- The footer says ajuda is built on FreeScout.
- A team member's first sign-in no longer leaves an error in the help desk's log.

## 1.0.0 — 2026-12-19

**A new ajuda: requests become conversations the moderation team answers in a panel.** An install now needs PostgreSQL, a FreeScout with the API module, and a Mastodon app for the team's sign-in (see the README).

- The form has new topics: sign-up or invite, my account, report, problem or service down, suggestion, complaint about the team, something else. A complaint about the team goes to the council; about the council, only to the founder.
- Every request becomes a conversation. The answer goes to your e-mail, and by DM too if you give your Mastodon. Reply to the e-mail to keep talking.
- The team signs in with their bolha.us account and sees the queue by box, takes a request, writes internal notes, answers, changes the state and moves it to another box. Only the council and the founder take a request someone else holds.
- The team gets each new request and each reply by e-mail (always) and by DM (each person can turn DMs off).
- A request waiting on the person who asked for 14 days closes by itself. Closed requests, and everything kept about them, are deleted after a year.
- If the help desk's engine is down, the form still takes requests and delivers them when it is back.
- Who sees what is checked on every page, action and notice; a member removed or demoted on bolha.us loses access within 30 minutes. The council can release or discard requests held during a flood.

## 0.1.4 — 2026-11-08

- The look now comes from `open/gcn/ui` (`static/style.css`, a synced copy, and `VISUAL.md`); `static/app.css` keeps only what is the form's own. The header says "ajuda" (or "help"), the send button is a pill, and the footer follows the standard: "ajuda version · source code · part of bolha.io", then status and services.

## 0.1.3 — 2026-11-08

- The high-volume alert now names the data folder you configured (`AJUDA_DATA_DIR`) instead of a fixed path and server name.

## 0.1.2 — 2026-11-06

- Release notes page (`/release-notes`, linked in the footer as "novidades" / "release notes"), built from this file, and the same data as JSON at `/release-notes.json`.

## 0.1.1 — 2026-10-31

- Versions are now `X.Y.Z-BUILD`, from the `VERSION` file and the CI pipeline. CI keeps each binary as a job artifact.

## v0.1.0 — 2026-10-31

First tagged version: what has been running on ajuda.bolha.us and help.bolha.us, plus version reporting.

### Added
- Help form in Portuguese and English, with no JavaScript and a strict CSP.
- Delivery to e-mail, Mattermost and Mastodon DM, counted as delivered if one channel works.
- Categories: problem, service down, help, account or invite, improvement, new service.
- Protection without third parties: honeypot, signed form token, per-IP and global limits.
- `requests.jsonl` with rotation, and `deferred.jsonl` for undelivered requests.
- `-version` flag, version in the startup log, and `make build`.
