# AGENTS.md — ajuda

Notes for coding agents (and people) changing ajuda. The README says what it does and how to run
it; this file says how to change it without breaking what the README promises. It follows the
standard of open/base/go-app-template; read the decisions in `docs/decisions/` before undoing
something that looks odd.

Before a merge request, run `scripts/pre-pr.sh` (the pipeline's gates, locally, in Docker) and follow
[CONTRIBUTING.md](CONTRIBUTING.md).

## Commands

```sh
gofmt -l .                  # must print nothing
go vet ./...
# the tests need PostgreSQL (harness_test.go):
docker run -d --name ajuda-testdb -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=ajuda_test -p 127.0.0.1:55432:5432 postgres:17-alpine
AJUDA_TEST_DB='postgres://postgres@127.0.0.1:55432/ajuda_test?sslmode=disable' go test -p 1 ./...
CGO_ENABLED=1 go test -p 1 -race -shuffle=on ./...   # what CI's go:race job runs (ci-templates go-test.yml)
go install golang.org/x/vuln/cmd/govulncheck@v1.11.0 && "$(go env GOPATH)/bin/govulncheck" ./...
scripts/pre-pr.sh           # every CI gate, locally (Docker only); --quick while iterating
docker build --build-arg BUILD=local -t ajuda:local .
```

## Map

| File | What it holds |
|---|---|
| `main.go` | the settings and their checks (`loadConfigFrom`, by variable name), `startConfig` (`AJUDA_CONFIG` required, former setting variables refused), `-healthcheck`, server, the loops (delivery, events, staff) and the jobs runner |
| `config_file.go`, `config.example.yaml` | `ajuda.yaml` (decisions 0010, 0012): `fileKeys` (key ↔ variable, secret, live), strict parse, settings from the file only (`over`), `settingVars`, reload, last good copy |
| `server.go` | the `server`, routes, security headers, panic recovery, `page`, rendering, `/healthz` |
| `form.go` | the public form: categories (stable keys, box of each), validation, honeypot, time token, limiter, client IP |
| `spool.go` | requests waiting on local disk (pending/held), delivery to FreeScout, alerts |
| `freescout.go` | the FreeScout API client (conversations, threads, users) |
| `policy.go` | boxes and roles: who sees, takes over and moves (decision 0003) |
| `panel.go` | the team's pages and actions; text/HTML conversion |
| `api.go`, `openapi.yaml` | the JSON API (decisions 0004, 0005): tokens only; service tokens by scope, personal ones as their member; `/api-docs` |
| `import.go` | `-import-v0`: the 0.x form's requests into FreeScout, once |
| `staff.go` | the team list from bolha.us (admin API), each member's FreeScout user, the narrow FreeScout DB grant |
| `hooks.go` | FreeScout webhooks (signature, audience) and team notices |
| `notify.go` | e-mail, Mastodon DM, Mattermost; `defang`, `qp` |
| `jobs.go`, `jobs_test.go` | staff refresh (30-min ticker); the `housekeeping` job (goweb `jobs.Runner` in the web process, decision 0011): 14-day autoclose, 1-year retention |
| `store.go` | ajuda's PostgreSQL: requests (private part), staff, audit; migrations (ajuda's, then goweb confkit and jobs); the housekeeping lock |
| `i18n.go` | every text in pt and en; language from `?lang=`, cookie, help.* host, Accept-Language |
| `templates/`, `assets/` | pages; `style.css` is a copy from open/base/ui (never edit), `app.css` is ours |
| `harness_test.go` | fake FreeScout, fake Mastodon, test database, signed-in clients |
| `ajuda_test.go`, `server_test.go` | behaviour and standard tests |
| `sec_test.go` | regressions of the 2026-12-20 security review (form flood, tokens, team list) |

## Rules a change must keep

1. **The form works with FreeScout and the database down.** A valid request is written to the
   spool (fsync, rename) before the answer; delivery retries every 30 s; a conversation is never
   created twice (`TestFormKeepsWhenFreeScoutDown`, `TestNoDuplicateAfterPartialDelivery`).
2. **Who sees what is decided here, for every route and every notice** (decision 0003). Every
   panel route is behind `onTeam` (on the current team list, with a role); a route with a
   conversation id goes through `loadConv`; a new action goes through `action`. Notices go
   through `audience` or check the receiver's current role. Moves only go up (the founder
   moves anywhere) and never reach Mattermost. Mattermost only for the general box
   (`TestPanelHidesRestrictedBoxes`, `TestHookSignatureAndAudience`, `TestMoveRules`,
   `TestDemotedLosesAccess`).
3. **Webhooks are signed**: HMAC-SHA1 of the raw body, compared in constant time; `/hooks/` is
   refused at the edge as well.
4. **No requester text can mention anyone or inject markup.** DMs and Mattermost go through
   `defang` (and `mdEscape`); e-mail bodies through `qp`, subjects Q-encoded; FreeScout HTML is
   reduced to text by `htmlToText` and escaped by the template.
5. **Team notices never come from the ajuda@ mailbox** (`loadConfig` refuses it): a reply or a
   bounce would become a conversation.
6. **Anti-abuse stays**: honeypot, time token (a spent one is refused before the per-IP limiter),
   5 per IP per hour (IPv6 by /64; a full table drops its oldest entry, never refuses everyone),
   global budget with held requests, spool ceilings per folder (held apart and lower, alerting)
   (`TestValidationHoneypotAndRate`, `TestGlobalBudgetHolds`, `TestFloodReplayedTokenSkipsLimiter`,
   `TestFloodLimiterFullEvictsOldest`, `TestFloodHeldCeiling`).
7. **Security headers on every response, nothing inline** (`TestSecurityHeadersEverywhere`,
   `TestPagesHaveNothingInline`); no internal error text on a page.
8. **Both languages** for every text, e-mails and DMs included (`TestTextsInBothLanguages`).
9. **Settings only in `ajuda.yaml`, the environment only for secrets** (decisions 0010, 0012).
   `AJUDA_CONFIG` is required, and a former setting variable (any non-secret `fileKeys` entry)
   in the environment refuses the start, naming the variable and its key, never the value
   (`TestSettingVarsRefused`). Every setting goes through `loadConfigFrom(get)`, which never
   reads the environment itself; `fileSettings.over` gives it a setting from the file only and
   the secrets, DSNs, `AJUDA_LISTEN` and `AJUDA_DATA_DIR` from the environment (`TestFileOnly`).
   Production's 17 variables with a file of its shape must start (`TestStartConfig`). Secrets
   never in the file (only `*_env` variable names), the repository, the image, an error or the
   logs. A new setting: a `fileKeys` entry and a `fileConfig` field, checked in
   `loadConfigFrom`, in `config.example.yaml` (`TestConfigFile` requires every key), never in
   `panel.env.example` or `docker-compose.yml` (`TestExamplesHoldNoSettingVar`); live only if
   nothing built at start holds it (`TestReload`). Migrations only append (`schema` in
   `store.go`).
10. **The API and its contract change together** (`TestAPISpecMatchesRoutes`); every API route
    is behind a token (`RequireBearer` or `RequireScope`), every route with an id goes through
    `apiLoad` (boxes by the token's actor, 404 otherwise) and every write through `apiWrite`
    (audited as the member, or `token:<name>`, with `via = api:<token id>`). Only a token without
    an owner is a service token. A personal token acts as its owner on the team list, never
    beyond their role (decision 0005), pauses while the list is stale and is deleted when they
    leave it; the panel and the API take only the bolha.us sign-in and roles `team.roles` lets
    in. No session ever reaches the API (`TestAPIAccessAndWrites`, `TestPersonalTokens`,
    `TestTokenOwnerMustBeKnown`, `TestPanelNeedsTeamSignIn`, `TestStaleTeamListRefusesPersonalTokens`,
    `TestStaleSyncSurvivesRestart`, `TestRemovedMemberLosesTokens`, `TestAuditRecordsVia`).
    Leaving the team list also ends the member's panel sessions (`RevokeSessions` on the change
    and with each deleted token), and logout ends the session on the server; both are kept in
    `<data dir>/sessions.json` (`TestRemovedMemberLosesSessions`, `TestLogoutEndsTheSession`).
11. **Retention**: whatever ajuda stores about a request goes when the conversation goes
    (`forgetConversation`); a new table must join that.
12. **Background work stays in the web process** (decision 0011): no worker container. The
    spool delivery, the FreeScout events and the staff sync are loops in the web process (they
    touch its disk, its memory and its session and token files); autoclose and retention are the
    `housekeeping` job of a goweb `jobs.Runner` it starts, scheduled in the database. The job
    takes `housekeepingLock` while a 1.4.x may still overlap a deploy, skipping (not failing)
    when it is busy; a run stays well inside the lease, which is never renewed; a new database
    runs the current slot only, never the missed ones (`TestHousekeepingRunsOnce`,
    `TestFirstTickNoCatchUp`, `TestJobsFitTheLease`, `TestUpgradeFrom143`).

## Releasing

- `VERSION` holds `X.Y.Z`; CI adds the build number. Every version needs its `CHANGELOG.md`
  entry (it is the public `/release-notes` page). A new setting an install must make is a minor,
  with that line in bold at the top of the entry.
- Images go to `registry.gutocarvalho.net/images/ajuda`; pin `X.Y.Z-BUILD`. Since the cutover (2026-12-20) `main` is the only line; `v1` was merged into it.
- Install and upgrade on kuma: `private/gcn/infra-config/ajuda/setup.sh`.
- Code, comments, commits and the README in English; pages in pt and en.

## Security checks

CI runs the shared security stage (betterleaks, govulncheck and trivy block), then vet, gofmt,
the tests (with PostgreSQL) and govulncheck. Before a release that touches sign-in, permissions,
webhooks, outbound messages or user content, also review it by hand (`bolha-sec` modes 1+2):
scanners don't see authorization.
