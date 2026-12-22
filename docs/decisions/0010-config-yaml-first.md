# 0010. Settings in ajuda.yaml, over the environment for 1.x

- Status: Accepted; its 1.x fallback to the environment superseded by [0012](0012-settings-only-in-the-file.md)
- Date: 2026-12-21
- Supersedes: [0006](0006-config-from-env.md)

## Context

The template's rule 2 (goweb 0011) is YAML first: the settings in one file the pipeline writes,
decoded strictly and read again while the app runs, the environment holding only where the app
runs and its secrets. 0006 kept ajuda on `AJUDA_*` alone until this wave. Production runs from
`/etc/ajuda/ajuda.env` and must start unchanged after the upgrade. registra made the same move
in its decision 0007: the file goes in front of the variables.

## Decision

- `AJUDA_CONFIG` names `ajuda.yaml`. Each key stands for one `AJUDA_*` variable and goes
  through the checks it always did (`loadConfigFrom`, the file in front of `getenv`). Unknown
  keys are refused; errors name the key and never echo a value.
- **1.x reads both.** Without `AJUDA_CONFIG` nothing changes. With it, a key the file sets wins
  over its variable and the environment fills what the file leaves out; the start log lists
  the settings still read from the environment. The next major reads settings only from the
  file.
- **Secrets stay in variables.** Fixed: `AJUDA_SECRET`, `AJUDA_CLIENT_ID`, `AJUDA_CLIENT_SECRET`,
  both DSNs (`AJUDA_DB` can't be named by the file: the file's last good copy lives in that
  database). The others (FreeScout key, webhook key, the two Mastodon tokens, the SMTP password,
  the Mattermost webhook, the lookup providers' keys) keep their variable, and a `*_env` key may
  name another: one outside `AJUDA_*` (so a key can't send a DSN, `AJUDA_SECRET` or another
  key's secret where its own goes), not named by a second key, and set. Also only in the environment: `AJUDA_LISTEN`
  (the healthcheck reads it), `AJUDA_DATA_DIR` (`ajuda token` needs nothing else) and goweb's
  other sign-in variables (`AJUDA_AUTH`, `AJUDA_SESSION_TTL`, ...): sign-in is unchanged (0003).
- **Reload every 30 s.** `lang` and `en_hosts` change at once. Everything else is built at start
  (the boxes and roles, FreeScout, notices, the jobs' days, the lookups) and waits for a
  restart; the log names those keys. A file is accepted only when it passes every check with
  the environment; a broken one is refused, the reason logged, and the last good one stays.
- **Last good copy in ajuda's database** (goweb confkit, step `goweb-confkit-1` appended after
  `ajuda-3`): a restart on a broken file starts on it and says so. The copy holds no secret.

## Consequences

- A setting is changed by a commit to the file, not by editing the env file and redeploying.
- The jobs' days stay restart-only on purpose: a typo in `retention_days` applied live would
  delete conversations. Making more keys live means touching the code that holds them (0008).
- A new setting: a key in `fileKeys` and `fileConfig`, checked in `loadConfigFrom`, in
  `config.example.yaml` (`TestConfigFile` requires every key there) and in `ajuda.env.example`.
- At the next major: drop the variables the file replaces and refuse a start without the file.
