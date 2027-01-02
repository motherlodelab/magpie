# Magpie Exec-Exporter Starter Kit

`magpie crawl --exporter-cmd "<script>"` splits the command with `strings.Fields` (no shell interpolation) and streams one JSON object per line to stdin (`plugin/exec/exporter.go`). Every starter exporter here is executable (`chmod +x`), reads configuration strictly from environment variables, exits `0` cleanly on empty stdin, and validates identifiers before touching external systems.

| Exporter | Destination | Requirements | Key env vars |
| :--- | :--- | :--- | :--- |
| [`postgres-copy.sh`](./postgres-copy.sh) | PostgreSQL `jsonb` column | `psql`, `awk` | `DATABASE_URL` (or `PGDATABASE`), `PG_TABLE`, `PG_COLUMN` (default `payload`) |
| [`supabase-rest.mjs`](./supabase-rest.mjs) | Supabase / PostgREST bulk upsert | Node.js >= 20 (zero deps) | `SUPABASE_URL`, `SUPABASE_KEY`, `SUPABASE_TABLE`, `SUPABASE_ON_CONFLICT` |
| [`duckdb-parquet.sh`](./duckdb-parquet.sh) | Local ZSTD Parquet file (atomic) | `duckdb`, `awk` | `DUCKDB_OUT` |
| [`s3-r2-sink.sh`](./s3-r2-sink.sh) | Amazon S3 / Cloudflare R2 / MinIO | `aws`, `gzip`, `awk` | `S3_BUCKET`, `S3_PREFIX` or `S3_KEY`, optional `S3_ENDPOINT_URL` |

> **Tip (S3 / R2):** If you want to push Magpie's full local archive or dataset files directly without an external CLI, use the built-in `magpie sync push --target s3` command. Use `s3-r2-sink.sh` when streaming crawl records directly into gzipped JSONL objects.

## Examples

### PostgreSQL (`jsonb` staging table)

```sql
CREATE TABLE IF NOT EXISTS scraped_items (
    id bigserial PRIMARY KEY,
    ingested_at timestamptz NOT NULL DEFAULT now(),
    payload jsonb NOT NULL
);
```

```bash
DATABASE_URL="postgres://user:pass@localhost:5432/app" \
PG_TABLE="public.scraped_items" \
  magpie crawl https://books.toscrape.com --max-pages 20 \
    --exporter-cmd "./examples/exporters/postgres-copy.sh"
```

### Supabase (PostgREST upsert)

`supabase-rest.mjs` normalizes each batch chunk to the union of keys (filling missing optional fields with `null`) so PostgREST never raises `PGRST102: All object keys must match`, and retries `429`/`5xx` with `Retry-After` backoff.

```bash
SUPABASE_URL="https://xxxx.supabase.co" \
SUPABASE_KEY="$SUPABASE_SERVICE_ROLE_KEY" \
SUPABASE_TABLE="scraped_products" \
SUPABASE_ON_CONFLICT="url" \
  magpie crawl https://books.toscrape.com --max-pages 20 \
    --exporter-cmd "./examples/exporters/supabase-rest.mjs"
```

### DuckDB → Parquet

```bash
DUCKDB_OUT="./out/books.parquet" \
  magpie crawl https://books.toscrape.com --max-pages 20 \
    --exporter-cmd "./examples/exporters/duckdb-parquet.sh"
```

### Cloudflare R2 / Amazon S3

```bash
S3_BUCKET="my-scrapes" \
S3_PREFIX="books" \
S3_ENDPOINT_URL="https://<account-id>.r2.cloudflarestorage.com" \
  magpie crawl https://books.toscrape.com --max-pages 20 \
    --exporter-cmd "./examples/exporters/s3-r2-sink.sh"
```
