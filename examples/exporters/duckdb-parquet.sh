#!/usr/bin/env sh
# Magpie exec-exporter: JSONL → ZSTD-compressed Parquet via DuckDB with atomic rename.
# Usage:
#   DUCKDB_OUT="/data/catalog.parquet" \
#     magpie crawl https://example.com --exporter-cmd "./examples/exporters/duckdb-parquet.sh"
set -eu

DUCKDB_OUT="${DUCKDB_OUT:-}"
DUCKDB_BIN="${DUCKDB_BIN:-duckdb}"

if [ -z "$DUCKDB_OUT" ]; then
  echo "duckdb-parquet.sh: DUCKDB_OUT is required (e.g. /tmp/out.parquet)" >&2
  exit 2
fi

out_dir="$(dirname "$DUCKDB_OUT")"
mkdir -p "$out_dir"

tmp_in="$(mktemp)"
tmp_out="$(mktemp "${out_dir}/.magpie-parquet.XXXXXX")"
trap 'rm -f "$tmp_in" "$tmp_out"' EXIT INT TERM

awk 'NF { print }' > "$tmp_in"

if [ ! -s "$tmp_in" ]; then
  exit 0
fi

# Escape single quotes for DuckDB SQL string literals.
esc_in="$(printf '%s' "$tmp_in" | sed "s/'/''/g")"
esc_out="$(printf '%s' "$tmp_out" | sed "s/'/''/g")"

"$DUCKDB_BIN" -c "COPY (SELECT * FROM read_json_auto('${esc_in}', format='newline_delimited')) TO '${esc_out}' (FORMAT PARQUET, COMPRESSION ZSTD);"
mv "$tmp_out" "$DUCKDB_OUT"
