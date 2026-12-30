---
name: magpie-verticals
description: Extract typed JSON records from known page types (products, articles, jobs, GitHub, Reddit, Shopify catalogs, and more) with zero LLM cost.
---

# magpie-verticals — Zero-LLM vertical extractors & Shopify catalogs

## When to use

Use this skill whenever a target page matches one of Magpie's built-in vertical extractors (products, articles, jobs, events, recipes, GitHub repos/issues, Reddit threads, HN, Wikipedia, academic papers, RSS/Atom feeds, and more) or is a Shopify storefront. Verticals return typed JSON with zero LLM calls and zero token spend.

## CLI

- `magpie vertical --list` — list all built-in zero-LLM vertical extractors and their URL matchers.
- `magpie vertical <url> --name <vertical>` — extract one URL with a specific vertical (or `--name auto` to pick by URL/page metadata).
- `magpie schema <vertical>` — print the exact JSON Schema (draft 2020-12) that a vertical emits.
- `magpie shopify <store> --format jsonl --out products.jsonl` — stream a Shopify store's `/products.json` catalog (250 items/page, `--max-pages` default 50 = 12,500 products, zero LLM).

## MCP tools

| Tool | Key arguments | Notes |
| :-- | :-- | :-- |
| `list_extractors` | _(none)_ | Lists every available zero-LLM vertical extractor and its description |
| `get_vertical_schema` | `vertical` | Returns the exact JSON Schema (draft 2020-12) of that vertical's record |
| `vertical_scrape` | `url`, `vertical` | Extracts one URL with the named vertical (zero LLM) |

## Output shape

- `list_extractors` returns `{extractors: [{name, description, domains?}]}`.
- `get_vertical_schema` returns a valid JSON Schema 2020-12 object describing every output property.
- `vertical_scrape` returns `{url, vertical, record}` conforming to `get_vertical_schema(vertical)`.
- `magpie shopify` streams one product record per line matching the commerce/product schema.

## Errors & exit codes

- Exit `2`: unknown vertical name (error lists valid names) or URL mismatch for a host-specific vertical.
- Exit `3`: `magpie shopify` target exposes no `/products.json` catalog.
- Exit `5`: disallowed by `robots.txt`.
- Exit `7`: missing optional vertical credentials (partial Reddit credentials `MAGPIE_REDDIT_*` fail loudly; GitHub works anonymously or with `MAGPIE_GITHUB_TOKEN`).
- Exit `8`: bot challenge or empty page.

## Examples

```bash
# 1. Inspect available verticals and print the product JSON Schema
magpie vertical --list
magpie schema product

# 2. Stream a Shopify catalog to JSONL with zero LLM
magpie shopify https://store.example.com --max-pages 5 --format jsonl --out catalog.jsonl
```

## Related skills

- `magpie-scrape` (`probe_url` detects matching verticals automatically before scraping)
- `magpie-crawl` (apply `--vertical auto` across a whole site crawl)
- `magpie-web-scraping` (umbrella & install)
