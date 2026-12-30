---
name: magpie-map
description: Discover URLs on a website from its sitemaps and robots.txt before crawling, with zero LLM and zero browser cost.
---

# magpie-map — Fast sitemap URL discovery

## When to use

Use this skill before a crawl or batch scrape when you want to see what URLs a site advertises in `robots.txt` and XML sitemaps (including nested sitemap indexes), measure scope size, or pick a `--path-prefix` / `--include` filter without fetching page bodies.

## CLI

- `magpie map <site>` — print robots-declared sitemap URLs for `<site>`, one per line (default `--format lines`).
- `magpie map <site> --format json` — emit `{site, urls, truncated}` JSON.

## MCP tool

| Tool | Key arguments | Notes |
| :-- | :-- | :-- |
| `map` | `site` | Zero LLM, zero browser; reads `robots.txt` sitemap hints and `/sitemap.xml` |

## Output shape

- CLI default (`--format lines`) prints one absolute URL per line.
- CLI `--format json` and MCP `map` return `{site, urls: string[], truncated: boolean}` (`truncated: true` when sitemap caps are reached).

## Errors & exit codes

- Exit `1`: network error, timeout, or malformed XML sitemap.
- Exit `2`: invalid `--format` (must be `lines` or `json`), non-http(s) origin, or private/SSRF address.
- Exit `5`: sitemap fetch blocked by `robots.txt` policy.

## Examples

```bash
# 1. Print all sitemap URLs as JSON
magpie map https://example.com --format json

# 2. Pipe the first 25 discovered URLs into a zero-LLM batch scrape
magpie map https://example.com | head -n 25 | magpie batch --file - --format jsonl
```

## Related skills

- `magpie-crawl` (full site traversal once scope is confirmed)
- `magpie-scrape` (scrape or batch-scrape selected URLs)
- `magpie-web-scraping` (umbrella & install)
