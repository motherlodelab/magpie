#!/usr/bin/env sh
# Magpie exec-exporter: lossless JSONL → PostgreSQL jsonb via COPY (FORMAT csv).
# Usage:
#   DATABASE_URL="postgres://user:pass@host/db" PG_TABLE="public.scraped_items" \
#     magpie crawl https://example.com --exporter-cmd "./examples/exporters/postgres-copy.sh"
set -eu

PG_TABLE="${PG_TABLE:-}"
PG_COLUMN="${PG_COLUMN:-payload}"
PSQL_BIN="${PSQL_BIN:-psql}"

if [ -z "$PG_TABLE" ]; then
  echo "postgres-copy.sh: PG_TABLE is required (e.g. scraped_items or public.scraped_items)" >&2
  exit 2
fi

# Strictly validate SQL identifiers (prevents SQL injection).
case "$PG_TABLE" in
  *[!A-Za-z0-9_.]*|.*|*.|*..*|[0-9]*)
    echo "postgres-copy.sh: invalid PG_TABLE identifier: $PG_TABLE" >&2
    exit 2
    ;;
esac
if ! printf '%s\n' "$PG_TABLE" | grep -Eq '^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$'; then
  echo "postgres-copy.sh: invalid PG_TABLE identifier: $PG_TABLE" >&2
  exit 2
fi
if ! printf '%s\n' "$PG_COLUMN" | grep -Eq '^[A-Za-z_][A-Za-z0-9_]*$'; then
  echo "postgres-copy.sh: invalid PG_COLUMN identifier: $PG_COLUMN" >&2
  exit 2
fi

if [ -z "${DATABASE_URL:-}" ] && [ -z "${PGDATABASE:-}" ]; then
  echo "postgres-copy.sh: set DATABASE_URL or PGDATABASE" >&2
  exit 2
fi

tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT INT TERM

# Drop blank/whitespace-only lines before COPY so PostgreSQL never sees empty JSON rows.
awk 'NF { print }' > "$tmp"

if [ ! -s "$tmp" ]; then
  exit 0
fi

# Use CSV mode with control delimiters (0x02 / 0x01) because Go's encoding/json
# always escapes control characters < 0x20 as \u00XX. Default FORMAT text would
# corrupt JSON \n, \", \\, and \. sequences.
copy_sql="COPY ${PG_TABLE}(${PG_COLUMN}) FROM STDIN WITH (FORMAT csv, DELIMITER E'\\x02', QUOTE E'\\x01', ESCAPE E'\\x01')"

if [ -n "${DATABASE_URL:-}" ]; then
  "$PSQL_BIN" "$DATABASE_URL" -v ON_ERROR_STOP=1 -c "$copy_sql" < "$tmp"
else
  "$PSQL_BIN" -v ON_ERROR_STOP=1 -c "$copy_sql" < "$tmp"
fi
