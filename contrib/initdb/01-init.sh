#!/bin/sh
# Runs once, as the Postgres superuser, on an empty data dir (docker-entrypoint-initdb.d).
#   monitora  owns the database monitora. `monitora run` creates its tables on the first run;
#             `monitora serve` reads them with the same role, through a read-only pool.
set -e
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" <<SQL
CREATE ROLE monitora LOGIN PASSWORD '${MONITORA_DB_PASSWORD}';
CREATE DATABASE monitora OWNER monitora;
SQL
