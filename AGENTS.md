# AGENTS.md

Notes for coding agents (and people) changing bolha-ajuda. The README says what the form does and
how to install it; this file says how to change it without breaking what the README promises.

## What it is

One Go binary, no database, no JavaScript. It serves one form (`GET /`, `POST /`) and fans each
valid request out, in parallel, to every configured channel (e-mail, Mattermost webhook, Mastodon
DM). It counts as delivered when at least one channel worked, and every request is also written to a
JSONL file in `AJUDA_DATA_DIR`. It must stay small and independent: it is what people use when the
other services are down.

## Commands

```sh
gofmt -l .            # must print nothing
go vet ./...
go test ./...         # no database or network needed; channels are faked
```

To look at the page, run it on a free port with a throwaway data dir (no channel configured, so a
submit ends on the "fail" page with 502; that is expected):

```sh
mkdir -p /tmp/ajuda-data && AJUDA_LISTEN=127.0.0.1:55661 AJUDA_DATA_DIR=/tmp/ajuda-data go run .
# http://127.0.0.1:55661/  ·  /?lang=en  ·  /?from=https://example.org/x&c=down  ·  /release-notes
```

The form refuses a submit sent less than 3 seconds after the page was rendered. `go run .` shows the
version as `X.Y.Z-dev`; `bolha-ajuda -version` prints it.

## Map

| File | What |
|---|---|
| `main.go` | config from env (`loadConfig`), routes, `secure` (CSP and headers), `submit` (validation, limits, dispatch), JSONL logs and rotation, form token, `limiter` |
| `notify.go` | `Request`, the `Notifier` interface, `EmailNotifier`, `MattermostNotifier`, `MastodonNotifier`; `defang`, `mdEscape`, `contactLines`, `qp` |
| `i18n.go` | `categories` (stable keys) and every text in `pt` and `en`; `pickLang` |
| `templates/page.html` | the only page (states `form`, `ok`, `fail`, `notes`) |
| `static/app.css` | all styling (embedded with the template) |
| `version.go`, `internal/relnotes/` | `VERSION` + `CHANGELOG.md` embedded; `/release-notes` and `/release-notes.json` |
| `contrib/bolha-ajuda.service` | hardened systemd unit (keep its sandboxing when adding features) |
| `Makefile` | `make build` (static linux/amd64 binary, shows `-dev`); `make deploy` installs the latest CI artifact over ssh on `HOST` |

Tests: `main_test.go` (helpers `testApp` with `fakeNotifier`, `validForm`, `post`; `TestSubmitFansOut`,
`TestAllChannelsDown`, `TestValidation`, `TestHoneypotAndTiming`, `TestRateLimit`, `TestLanguage`,
`TestDefang`, `TestFormPrefill`, `TestHeaderAndBodySafety`, `TestLimiterKeysAndEviction`,
`TestGlobalOverflowStillAccepts`, `TestOverflowCeiling`, `TestLogRotation`,
`TestDeferredNeverPrunedAndBounded`, `TestAccountNeedsService`, `TestIdeaCategories`),
`rules_test.go` (`TestTextsInBothLanguages`, `TestStrictCSP`), `changelog_test.go`.

## Rules that must hold

1. **Delivered if one channel works.** `dispatch` tries every notifier, with one 25s context; the
   answer is 200 if any succeeded, 502 if none. A failing channel never blocks the others.
   (`TestSubmitFansOut`, `TestAllChannelsDown`)
2. **Nothing is lost, the disk stays bounded.** Delivered requests go to `requests.jsonl`, rotated
   at `maxLogBytes` keeping `keepLogs` files. Requests over the global budget go to
   `deferred.jsonl`, never rotated or truncated; at `maxDeferredBytes` or past the `stored` limiter
   only that overflow path answers 429. Files are created `0600`, the data dir `0700`.
   (`TestLogRotation`, `TestDeferredNeverPrunedAndBounded`, `TestOverflowCeiling`)
3. **Abuse limits without third parties.** Honeypot field `website` (looks successful, sends
   nothing), signed token from `token`/`checkToken` (`minFill` 3s, `maxAge` 6h, HMAC with
   `AJUDA_SECRET`), 5 accepted requests per IP per hour (IPv6 grouped by /64 in `limitKey`), 60 per
   hour overall before overflow with one high-volume alert per hour, a hard cap of `maxKeys` in each
   limiter, 32 KiB body, field lengths capped in `submit`. `X-Real-IP` is trusted only from a
   loopback peer (`clientIP`). (`TestHoneypotAndTiming`, `TestRateLimit`,
   `TestLimiterKeysAndEviction`, `TestGlobalOverflowStillAccepts`)
4. **User text can't mention anyone or inject markup.** Free text (message, name, service; `from` on Mattermost)
   goes through `defang` on Mastodon and Mattermost, `mdEscape` on Mattermost, and the message sits
   in a fenced block there. E-mail and Mastodon handle are validated by regex in `submit` and shown
   as code or without the leading `@`. E-mail headers: only `Reply-To` carries user data, built by
   `mail.Address`; the body is quoted-printable with CRLF only (`qp`). (`TestDefang`,
   `TestHeaderAndBodySafety`, `TestValidation`)
5. **No JavaScript, no inline style.** `secure` sets `default-src 'none'; script-src 'self';
   style-src 'self'` (the `'self'` script source only exists so an edge-injected same-origin bar can
   load). CSS goes in `static/app.css`. The template's `raw` func is for texts from `i18n.go` only:
   never pass anything a user typed through it. Pages are `Cache-Control: no-store` (they carry a
   token). (`TestStrictCSP`)
6. **Both languages.** Every key in `i18n` exists in `pt` and in `en`; notifications are always in
   Portuguese (`categoryLabel`). `help.*` hosts from `AJUDA_EN_HOSTS` default to English, `?lang=`
   wins. (`TestTextsInBothLanguages`, `TestLanguage`)
7. **Secrets don't leak.** `postJSON` errors never include the URL (the Mattermost webhook is a
   secret); tokens and passwords come only from the environment.

## Adding a category or a field (the usual change)

0. **Check it is not there already.** Read `categories` in `i18n.go` and the form in
   `templates/page.html`; there are six categories (problem, down, help, account, idea, newservice)
   and the fields service, message, name, e-mail, Mastodon, WhatsApp.
1. Category: append to `categories` with a new stable key (keys go into logs and notifications,
   never rename one), add `cat.<key>` and `cat.<key>.d` in both languages. If the category makes a
   field required (like `account` does for service), you need both the check in `submit` and the
   `:has(input[name=category][value=<key>]:checked)` rules in `static/app.css` that show the hint
   and swap "optional" for "required" (`.account-hint`, `.req-account`, `.opt-service`): there is no
   JavaScript. Field: add it to `Form` and `Request`, read and cap it in `submit` (`oneLine` or
   `clean`), validate it, render it in the template with `maxlength`.
   gofmt trap: the `i18n` maps are aligned to the longest key (16 characters); a longer key
   realigns the whole file, so keep keys at 16 characters or fewer.
2. A new category needs no notifier change (`categoryLabel` picks it up). A new field goes through
   all three notifiers; free text through `defang` (and `mdEscape` for Mattermost).
3. A test in `main_test.go` on the `testApp`/`post` helpers, including the refused case (like
   `TestAccountNeedsService`).
4. `gofmt -l .`, `go vet ./...`, `go test ./...`, then look at the page as above in both languages.

## Releasing

- `VERSION` holds `X.Y.Z`; CI links the pipeline number as `main.build` (`X.Y.Z-BUILD`). Which part to bump:
  fix or small visual change = patch; new feature, option or category = minor; something an install
  must do (new setting) = minor, with that line **in bold** at the top of the entry; breaking change
  = major; docs, tests or CI only = no bump.
- Work not released yet goes under `## Unreleased` at the top of `CHANGELOG.md` (`internal/relnotes`
  skips that section); rename it to the version when you bump.
- Every version needs its `CHANGELOG.md` entry (`TestChangelogHasVersion`); it is also the
  `/release-notes` page, so write it for the people who use the form.
- Code, comments, commits and the README in English. Keep commits small with a message that says why.

## Security checks

CI (`.gitlab-ci.yml`) runs the shared security stage (gitleaks, govulncheck and trivy gate the
pipeline; gosec, semgrep and yamllint only report), then `go vet`, gofmt, `go test -p 1` and
govulncheck; on the default branch the `build` job keeps the binary that `make deploy` installs
(keep that job name: it is in the Makefile's artifact URL). When touching validation, notifiers or
headers, review the change for injection into the three channels (mentions, Markdown, e-mail
headers): scanners do not see that part.
