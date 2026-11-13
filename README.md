# bolha-ajuda

A help form for a fediverse community: **ajuda.bolha.us** in Portuguese and **help.bolha.us** in English.

A person picks what is going on, describes it and leaves a way to be reached. The request goes at once to every channel you configured: e-mail, Mattermost and a Mastodon direct message to the admin. Answering the e-mail answers the person. It counts as delivered when at least one channel works, and every request is also saved to a file.

The categories are: I found a problem, a service is down, I need help, request an account or invite, suggest an improvement and suggest a new service. It's a small server with no database, so run it somewhere independent from the services it helps with: it has to be up when they are down.

## Contents

- [Testing and security](#testing-and-security)
- [Architecture](#architecture)
- [Install](#install)
- [How it works](#how-it-works)
- [Development](#development)

## Testing and security

What is done today (2026-11-08):

**Every pipeline.** GitLab CI ([`.gitlab-ci.yml`](.gitlab-ci.yml), plus the shared security stage from `open/gcn/ci-templates`, file `security.yml`). The test job runs on every push; the security stage runs on every merge request and every push to `main`; the binary is built and kept as a job artifact only from `main`.

- Blocking (the pipeline fails):
  - `go vet`, a `gofmt` check, and the test suite. No services are needed: the channels are replaced by fakes in the tests;
  - `govulncheck`: known vulnerabilities in Go code paths this app actually reaches (in the test job and in the security stage);
  - `gitleaks`: secrets committed to the repository;
  - `trivy`: critical vulnerabilities that have a fix, secrets and misconfigurations in the repository.
- Informative (reported, not blocking): `semgrep`, `gosec`, `yamllint` and `poutine` (security of the CI pipeline itself).

**The test suite.** 19 tests. Most post the real form handler with fake channels:

- delivery: every channel is tried, one working channel is enough, all channels down answers 502;
- abuse limits: hidden field, form token timing and age, 5 requests per IP per hour (IPv6 per /64), the global budget that stores without notifying and sends one alert, the hard ceilings on stored requests and on limiter keys;
- disk: `requests.jsonl` rotation, `deferred.jsonl` never pruned and capped;
- injection into the channels: mentions defanged, Markdown escaped, e-mail headers and body (only `Reply-To` carries user data, CRLF only), field validation;
- the strict CSP (no inline script or style), both languages complete, language choice, form prefill from `?from=`, required fields per category, the changelog entry for the current version.

**Reviews.** The hardening listed in the commit history (safe `Reply-To`, quoted-printable body, limiter eviction, mention defanging, bounded disk) came from the project's own review while building it. There has been no outside review and no penetration test.

**Reporting a vulnerability.** Write to contato@gutocarvalho.net. Please don't open a public issue for it.

## Architecture

**Why it exists.** When a bolha service breaks, people need a way to tell the admins that doesn't depend on the broken service. This form is that way: small, with no database, running apart from the services it reports on.

**In plain words.**

1. A person opens the page (Portuguese or English), picks a category, writes what happened and leaves a way to be reached.
2. The server checks the hidden field, the signed form token and the limits, then validates and cleans each field.
3. It sends the request to every configured channel at the same time: e-mail (answering it answers the person), a Mattermost webhook and a Mastodon direct message to the admin.
4. If at least one channel worked, the person sees "sent"; otherwise an error page (502). Either way the request is written to a file.
5. Past 60 requests per hour overall, requests are only stored, and one high-volume alert goes out.

**Components.**

```
   browser
      |
   reverse proxy (sets X-Real-IP)
      |
   bolha-ajuda  (one Go binary, systemd)
      |  in memory: per-IP, global and alert limiters
      |  on disk (AJUDA_DATA_DIR):
      |    requests.jsonl   delivered requests, rotated at 20 MB, 3 old files kept
      |    deferred.jsonl   requests stored without notifying, never rotated, capped at 50 MB
      |
      +--> SMTP server         (e-mail to AJUDA_SMTP_TO, Reply-To = the person)
      +--> Mattermost          (incoming webhook)
      +--> Mastodon instance   (direct message from a bot account)
```

- There is no database and no session. The form token is signed with `AJUDA_SECRET`; the limits live in memory and reset on restart.
- The page, CSS and release notes are inside the binary. It runs as an unprivileged systemd service with the sandboxing in `contrib/bolha-ajuda.service`.

## Install

You need Go and a Linux server with systemd. There is no prebuilt image yet.

1. Build it:

   ```sh
   git clone https://gitlab.gutocarvalho.net/open/bolha/ajuda.git
   cd ajuda
   make build
   ```

2. Install the binary and the service:

   ```sh
   sudo useradd --system --no-create-home bolha-ajuda
   sudo install -m 755 bolha-ajuda /usr/local/bin/
   sudo install -m 644 contrib/bolha-ajuda.service /etc/systemd/system/
   ```

3. Create `/etc/bolha-ajuda/env`, readable only by root:

   ```ini
   AJUDA_SECRET=the output of: openssl rand -hex 32
   AJUDA_SMTP_HOST=smtp.example.social
   AJUDA_SMTP_USER=help@example.social
   AJUDA_SMTP_PASSWORD=change-me
   AJUDA_SMTP_FROM=help@example.social
   AJUDA_SMTP_TO=admin@example.social
   ```

4. Start it: `sudo systemctl daemon-reload && sudo systemctl enable --now bolha-ajuda`.

5. Point your reverse proxy at `127.0.0.1:8095`. It must set `X-Real-IP`, because the limits are per IP.

To update: build again, install the binary and run `sudo systemctl restart bolha-ajuda`. To see what you are running: `bolha-ajuda -version`. Changes are in [CHANGELOG.md](CHANGELOG.md).

### Versions

Versions look like `X.Y.Z-BUILD`. `X.Y.Z` is in the `VERSION` file and follows SemVer, and `BUILD` is the GitLab pipeline number. A local build shows `X.Y.Z-dev`. The page footer and `bolha-ajuda -version` show the version.

CI keeps each binary as a job artifact, and `make deploy` installs the latest one on the host. If GitLab is down, `make build` and copy the binary by hand: it shows `-dev` until the next CI build.

### Settings

| Variable | Required | Default | What it is |
|---|---|---|---|
| `AJUDA_SECRET` | yes | random | Signs the form tokens. Without it, tokens break on restart. |
| `AJUDA_LISTEN` | no | `127.0.0.1:8095` | Address to listen on. |
| `AJUDA_DATA_DIR` | no | `/var/lib/bolha-ajuda` | Where requests are saved. |
| `AJUDA_EN_HOSTS` | no | `help.bolha.us` | Hosts served in English, comma-separated. Others default to Portuguese. |
| `AJUDA_SMTP_HOST` | no |  | Turns on e-mail. |
| `AJUDA_SMTP_PORT` | no | `587` | SMTP with STARTTLS. |
| `AJUDA_SMTP_USER`, `AJUDA_SMTP_PASSWORD` | no |  | SMTP login. |
| `AJUDA_SMTP_FROM`, `AJUDA_SMTP_TO` | no |  | Sender and recipient. |
| `AJUDA_MATTERMOST_WEBHOOK` | no |  | Turns on Mattermost, with an incoming webhook. |
| `AJUDA_MASTODON_TOKEN` | no |  | Turns on the Mastodon DM. Needs `write:statuses`. |
| `AJUDA_MASTODON_INSTANCE` | no | `https://bolha.us` | Instance of the bot account. |
| `AJUDA_MASTODON_MENTION` | no | `@gutocarvalho` | Who gets the DM. |

## How it works

- One page rendered by the server, with no JavaScript and a strict CSP. Light or dark follows the system. Templates and CSS are inside the binary.
- `help.*` hosts default to English, `?lang=pt` and `?lang=en` switch. A menu can link here with `?from=<page>` to fill in the service field.
- Abuse protection needs no third party: a hidden field, a signed form token (at least 3 seconds to fill, valid for 6 hours), 5 requests per IP per hour (IPv6 per /64) and size limits.
- Past 60 requests per hour overall, requests are still accepted, but only stored, and one high-volume alert goes out.
- Delivered requests go to `requests.jsonl`, rotated at 20 MB with 3 old files kept. Undelivered ones go to `deferred.jsonl`, which is never rotated. Past 50 MB, or 1000 stored per hour, only that overflow path answers 429.
- User text is defanged so it can't mention anyone or inject Markdown.
- `contrib/bolha-ajuda.service` is a hardened systemd unit.

## Development

    go test ./...

Changing the code, by hand or with a coding agent: read [AGENTS.md](AGENTS.md) first. It has the commands, a map of the files and tests, and the rules a change must keep (delivery, limits, no mentions or markup from user text, strict CSP, both languages).

To release: add the section to `CHANGELOG.md`, tag `vX.Y.Z`, push the tag and build.

MIT, see `LICENSE`.
