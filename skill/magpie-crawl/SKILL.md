---
name: magpie-crawl
description: Crawl multi-page websites, collect RAG Markdown chunks, extract repeating lists with cached selectors, and replay portable .magpie.yaml recipes.
---

# magpie-crawl — Multi-page site crawling & portable recipes

## When to use

Use this skill when you need to traverse a whole documentation section, catalog, or multi-seed list of URLs under strict host/path/depth/page budgets, emit RAG chunks (`--corpus --chunk`), or replay a declarative `.magpie.yaml` recipe.

## CLI

- `magpie crawl <url> --corpus --max-pages 50 --max-depth 2` — BFS crawl to clean Markdown corpus (zero LLM).
- `magpie crawl <url> --corpus --chunk --chunk-tokens 512 --chunk-overlap 64` — heading-aware Markdown RAG chunks as JSONL.
- `magpie crawl --seeds-file seeds.txt --vertical auto --format csv --out items.csv` — multi-seed crawl with per-seed robots skip-not-abort.
- `magpie crawl <url> --schema product.json --max-pages 100 --max-cost 0.50` — extract structured records using learned CSS selectors (0 LLM on warm cache).
- `magpie run recipe.magpie.yaml --dry-run` — validate a portable `.magpie.yaml` recipe without fetching; omit `--dry-run` to execute (`--var KEY=val` substitutes variables).

## MCP tool

| Tool | Key arguments | Notes |
| :-- | :-- | :-- |
| `crawl_site` | `url`, `schema?`, `vertical?`, `max_pages?`, `max_depth?`, `same_host?`, `path_prefix?`, `include?`, `exclude?`, `allow_subdomains?`, `no_sitemap?`, `sitemap_only?`, `auto_throttle?`, `browser?`, `actions?`, `async?`, `run_id?` | Keep `max_pages` bounded; pass `async: true` under `magpie serve` to return `{run_id, status: "queued"}` immediately, then poll with `{run_id}` |

## Output shape

- Synchronous `crawl_site` returns `{run_id, status, pages_fetched, records_extracted, cost_usd, errors}`.
- Async `crawl_site` returns `{run_id, status: "queued"}`; polling `{run_id}` returns live counts and final status (`done`, `failed`, `cancelled`, `interrupted`).
- `--corpus --chunk` JSONL records carry `{url, title, heading_path, chunk_index, content, tokens, hash}`.
- CLI writers support `jsonl`, `json` (streaming O(1) RAM), `csv`, `sqlite`, `xlsx`, and `parquet`.

## Errors & exit codes

- Exit `2`: contradictory scope flags (`--no-sitemap` + `--sitemap-only`), invalid glob, or bad recipe.
- Exit `3`: `--sitemap-only` found zero matching URLs (empty data, not an error).
- Exit `5`: seed disallowed by `robots.txt`.
- Exit `6`: `--max-cost` ceiling reached; partial records already written are preserved.
- Exit `7`: missing LLM key for schema extraction.
- Exit `8`: challenge or quality gate on fetched pages.

## Examples

```bash
# 1. Crawl docs into heading-aware RAG chunks (zero LLM)
magpie crawl https://docs.example.com/ --path-prefix /guide/ --corpus --chunk --max-pages 40 --out chunks.jsonl

# 2. Validate and execute a portable recipe
magpie run ./catalog.magpie.yaml --var STORE=https://shop.example.com --dry-run
```

## Related skills

- `magpie-map` (preview sitemap URLs before committing a crawl budget)
- `magpie-scrape` (single-page preflight and selector inspection)
- `magpie-web-scraping` (umbrella & install)
