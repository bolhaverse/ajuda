#!/bin/sh
# Runs once, as the Postgres superuser, on an empty data dir (docker-entrypoint-initdb.d).
#   ajuda     owns the database ajuda (ajuda runs its own migrations at start)
#   freescout owns the database freescout (FreeScout installs its tables on first boot)
#   ajuda_fs  a narrow login on FreeScout's database: ajuda only sets a member's FreeScout role
#             and drops their e-mail subscriptions. Its grants need FreeScout's tables, so they
#             come later: contrib/freescout-grants.sql (README > Install, step 3).
set -e
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" <<SQL
CREATE ROLE ajuda LOGIN PASSWORD '${AJUDA_DB_PASSWORD}';
CREATE DATABASE ajuda OWNER ajuda;
CREATE ROLE freescout LOGIN PASSWORD '${FREESCOUT_DB_PASSWORD}';
CREATE DATABASE freescout OWNER freescout;
CREATE ROLE ajuda_fs LOGIN PASSWORD '${AJUDA_FS_DB_PASSWORD}';
GRANT CONNECT ON DATABASE freescout TO ajuda_fs;
SQL
