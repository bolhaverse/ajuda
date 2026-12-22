# 0012. Settings only in ajuda.yaml, the environment only for secrets

- Status: Accepted
- Date: 2026-12-21
- Supersedes: the 1.x fallback of [0010](0010-config-yaml-first.md) (the rest of 0010 stands)

## Context

0010 put the settings in `ajuda.yaml` and kept the `AJUDA_*` variables filling what the file
leaves out, for 1.x only. Production has run with every setting in the file since 1.5.0; its
environment holds only `AJUDA_LISTEN`, `AJUDA_DATA_DIR`, `AJUDA_CONFIG`, the two DSNs,
`AJUDA_SECRET`, the sign-in app and the secret values. The owner decided the environment holds
only secrets. Two sources for one setting make "where does this value come from?" a question.

## Decision

- **2.0 reads every setting that is not a secret only from the file.** `fileSettings.over` hands
  `loadConfigFrom` the file's value for a setting key, or nothing (then its default, or the
  "required" error, said with the key); never the variable.
- **`AJUDA_CONFIG` is required.** Without it ajuda refuses to start, saying what the file is.
- **A former setting variable refuses the start.** Any non-secret key of `fileKeys` whose
  variable is set (not empty after trimming) stops `startConfig` before anything opens, with one
  message naming every such variable and its key (`AJUDA_LANG (ajuda.yaml: lang)`), never a value.
  Ignoring them silently would let an install run on defaults it didn't choose.
- **The environment keeps**: the secrets (by their own names, or the names a `*_env` key
  chooses, under 0010's rules), `AJUDA_DB`, `AJUDA_FREESCOUT_DB`, `AJUDA_SECRET`,
  `AJUDA_CLIENT_ID`, `AJUDA_CLIENT_SECRET`, `AJUDA_LISTEN`, `AJUDA_DATA_DIR` and `AJUDA_CONFIG`.
- goweb's other sign-in variables (`AJUDA_SESSIONS_FILE`, `AJUDA_SESSION_TTL`, `AJUDA_AUTH`, ...)
  have no key in the file; they still pass through to goweb as in 0010 (sign-in is unchanged,
  0003). Production sets none. Moving or refusing them is a later decision.
- Unchanged from 0010: strict decode, errors that name the key, the `*_env` alias rules, the
  last good copy in the database and the 30 s reload.

## Consequences

- An install with any 1.x setting variable left does not start on 2.0 until it is removed, even
  one the file also sets (1.5's `still from the environment, not in the file` line lists only the
  ones the file lacks); the message names each and its key.
- One place for each setting: a change is a commit to the file.
- `docker-compose.yml` mounts `./config` (a directory, so the reload sees a replaced file) and
  sets `AJUDA_CONFIG`; `ajuda.env.example` holds secrets only, and a test keeps both free of
  setting variables.
- A new setting: a `fileKeys` entry and a `fileConfig` field, checked in `loadConfigFrom`, in
  `config.example.yaml`; never in `ajuda.env.example`.
