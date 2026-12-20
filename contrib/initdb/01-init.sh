#!/bin/sh
# Runs once, as the Postgres superuser, on an empty data dir (docker-entrypoint-initdb.d).
#   monitora  owns the database monitora. `monitora run` creates its tables on the first run;
#             `monitora serve` reads them with the same role, through a read-only pool.
# The password goes in as a psql variable (:'pw' quotes it as a literal), never pasted into
# the SQL, so a quote or a dollar sign in it can't change the statement.
set -e
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" \
  -v pw="$MONITORA_DB_PASSWORD" <<'SQL'
CREATE ROLE monitora LOGIN PASSWORD :'pw';
CREATE DATABASE monitora OWNER monitora;
SQL
