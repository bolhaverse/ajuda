# bolha-ajuda

Help request form for the [bolhaverse](https://bolha.io) community:
**[ajuda.bolha.us](https://ajuda.bolha.us)** (Portuguese) and **[help.bolha.us](https://help.bolha.us)** (English).

Someone picks what is going on (*I found a problem*, *service is down*, *I need help*, *request an account or invite*, which makes the service field required; *suggest an improvement*, *suggest a new service*), describes it and
leaves a way to be reached (name and e-mail required; Mastodon and WhatsApp optional). The request is
sent at once, in parallel, to every configured channel:

- **e-mail** (SMTP + STARTTLS), with `Reply-To` set to the person, so answering the mail answers them;
- **Mattermost** (incoming webhook);
- **Mastodon** direct message from a bot account to the admin.

It counts as delivered when at least one channel works. Every request is also appended to
`requests.jsonl` in the data directory.

The bolhaverse menu ([bolha-bar](https://gitlab.gutocarvalho.net/bolhaverse/nginx-gcn/-/tree/main/html/bolha-bar))
links here with `?from=<page>`, which pre-fills the service field.

## Design

- One page, server-rendered, **no JavaScript**. Strict CSP. Light/dark from the system.
- Language: `help.*` hosts (`AJUDA_EN_HOSTS`) default to English, everything else to Portuguese;
  `?lang=pt|en` switches.
- Abuse protection without third parties: hidden honeypot field, signed form token (min 3 s to fill,
  expires after 6 h), 5 accepted requests per IP (IPv6 per /64) per hour, size limits.
  Past 60 requests/hour overall, requests are still accepted but only stored (not fanned out) and one
  "high volume" alert goes out instead.
- Storage: delivered requests go to `requests.jsonl` (rotated at 20 MB, 3 rotated files kept; they also
  live in the notification channels). Undelivered ones go to `deferred.jsonl`, never rotated or pruned;
  at 50 MB (or past 1000 stored per hour) only that overflow path answers 429.
- User text is defanged so it can't @mention anyone (Mastodon, Mattermost `@channel`) or inject Markdown.
- Run it somewhere independent from the services it helps with: it must be up when they are down.

## Configuration (environment)

| Variable | Default | |
|---|---|---|
| `AJUDA_LISTEN` | `127.0.0.1:8095` | behind a reverse proxy that sets `X-Real-IP` |
| `AJUDA_SECRET` | random | HMAC key for form tokens (set it, or tokens break on restart) |
| `AJUDA_DATA_DIR` | `/var/lib/bolha-ajuda` | `requests.jsonl` (mode 600) |
| `AJUDA_EN_HOSTS` | `help.bolha.us` | comma-separated hosts served in English |
| `AJUDA_SMTP_HOST`, `_PORT`, `_USER`, `_PASSWORD`, `_FROM`, `_TO` | port `587` | e-mail channel (on if `HOST` is set) |
| `AJUDA_MATTERMOST_WEBHOOK` | | Mattermost channel (on if set) |
| `AJUDA_MASTODON_INSTANCE`, `_TOKEN`, `_MENTION` | `https://bolha.us`, , `@gutocarvalho` | Mastodon DM (on if `TOKEN` is set; needs `write:statuses`) |

## Build and run

```sh
go test ./...
make build
```

`make build` stamps the version from the git tag. To see what a binary is: `bolha-ajuda -version`. The running version is also in the log at startup. Changes are in [CHANGELOG.md](CHANGELOG.md).

To release: add the section to `CHANGELOG.md`, tag `vX.Y.Z`, push the tag and build.

`contrib/bolha-ajuda.service` is a hardened systemd unit (`EnvironmentFile=/etc/bolha-ajuda/env`,
`StateDirectory=bolha-ajuda`). Templates and CSS are embedded in the binary.

## License

MIT
