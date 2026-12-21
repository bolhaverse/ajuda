# 0006. Config only from the environment

- Status: Superseded by 0010
- Date: 2026-12-21

## Context

The template's rule 2 (goweb 0011) is YAML first: every setting in `<app>.yaml`, decoded
strictly and reloaded live, with the environment holding only listen, data dir, database,
config path and secrets. ajuda was built before that rule, with every setting in `AJUDA_*`
(`loadConfig` in main.go), and it runs on kuma from `private/gcn/infra-config/ajuda/setup.sh`,
which writes that environment.

## Decision

ajuda keeps its configuration in the environment, all of it validated at start (`loadConfig`
refuses a bad value and the process does not start; `TestConfig`, `TestFamily`). No YAML file,
no reload: a change is a restart, which the deploy does anyway.

## Why

- Moving is a breaking change for the one installation (every variable, `setup.sh`, the
  secrets) with nothing gained today: the settings are few, change rarely and are set by one
  person.
- Live reload matters for apps whose rules people tune often (monitora, rastreia); ajuda's
  settings are mailbox ids, roles and the instance, which change with a redeploy.

## Consequences

- AGENTS.md rule 9 stays "config only from env". A new setting is a new `AJUDA_*` variable,
  checked in `loadConfig`, in `ajuda.env.example` and the README.
- Revisit in the YAML-first wave of the standard (wave 3), or when a setting must change
  without a restart. Then: `ajuda.yaml` with the same names, the environment for secrets only,
  and one release that reads both.
