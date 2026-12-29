#!/usr/bin/env bash
set -euo pipefail
export PG_DSN="${PG_DSN:-postgres://tareweave@postgres:5432/tareweave?sslmode=disable}"
psql "$PG_DSN" -v ON_ERROR_STOP=1 -q -f /pg-init/000_reset.sql
psql "$PG_DSN" -v ON_ERROR_STOP=1 -q -f /pg-init/001_schema.sql
psql "$PG_DSN" -v ON_ERROR_STOP=1 -q -f /pg-init/002_seed.sql
echo "DB_RESET_OK"
