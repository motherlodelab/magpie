#!/usr/bin/env sh
# Magpie exec-exporter: gzipped JSONL → Amazon S3 / Cloudflare R2 / MinIO via AWS CLI.
# Note: for syncing full local archives/snapshots, prefer native `magpie sync push --target s3`.
# Usage:
#   S3_BUCKET="my-scrapes" S3_PREFIX="catalog" S3_ENDPOINT_URL="https://<acct>.r2.cloudflarestorage.com" \
#     magpie crawl https://example.com --exporter-cmd "./examples/exporters/s3-r2-sink.sh"
set -eu

S3_BUCKET="${S3_BUCKET:-}"
S3_KEY="${S3_KEY:-}"
S3_PREFIX="${S3_PREFIX:-magpie}"
S3_ENDPOINT_URL="${S3_ENDPOINT_URL:-}"
AWS_BIN="${AWS_BIN:-aws}"

if [ -z "$S3_BUCKET" ]; then
  echo "s3-r2-sink.sh: S3_BUCKET is required" >&2
  exit 2
fi
if ! printf '%s\n' "$S3_BUCKET" | grep -Eq '^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$'; then
  echo "s3-r2-sink.sh: invalid S3_BUCKET name: $S3_BUCKET" >&2
  exit 2
fi

tmp_in="$(mktemp)"
tmp_gz="$(mktemp)"
trap 'rm -f "$tmp_in" "$tmp_gz"' EXIT INT TERM

awk 'NF { print }' > "$tmp_in"

if [ ! -s "$tmp_in" ]; then
  exit 0
fi

gzip -c "$tmp_in" > "$tmp_gz"

if [ -z "$S3_KEY" ]; then
  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  prefix="${S3_PREFIX#/}"
  prefix="${prefix%/}"
  if [ -n "$prefix" ]; then
    S3_KEY="${prefix}/export-${ts}.jsonl.gz"
  else
    S3_KEY="export-${ts}.jsonl.gz"
  fi
else
  S3_KEY="${S3_KEY#/}"
fi

dest="s3://${S3_BUCKET}/${S3_KEY}"

if [ -n "$S3_ENDPOINT_URL" ]; then
  "$AWS_BIN" --endpoint-url "$S3_ENDPOINT_URL" s3 cp "$tmp_gz" "$dest" --content-type "application/x-ndjson" --content-encoding "gzip"
else
  "$AWS_BIN" s3 cp "$tmp_gz" "$dest" --content-type "application/x-ndjson" --content-encoding "gzip"
fi
