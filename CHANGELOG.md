# Changelog

All notable changes to bolha-ajuda. Versions follow [SemVer](https://semver.org/).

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
