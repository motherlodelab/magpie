---
name: magpie-search
description: Search the live web via BYOK or keyless SERP providers and run instant offline full-text searches across Magpie's local SQLite FTS5 archive.
---

# magpie-search — Live web search & offline FTS5 archive search

## When to use

Use this skill when you need fresh web results via `duckduckgo` (no key), `brave`, `serper`, `serpapi`, `exa`, or self-hosted `searxng` — optionally scraping the top hits in one pass — or when you want to search pages, crawl records, and research reports already stored in Magpie's local SQLite archive offline with zero LLM cost.

## CLI

- `magpie search "<query>"` — search via DuckDuckGo (default, no key required).
- `magpie search "<query>" --provider brave --limit 15 --scrape-top 3` — query a BYOK engine and scrape the top 3 hits to clean Markdown.
- `magpie search "<q1>" "<q2>" --provider duckduckgo --provider brave --merge rrf` — multi-query, multi-engine search merged with Reciprocal Rank Fusion (`rrf`) or `interleave`.
- `magpie archive search "<query>" --limit 20` — instant offline FTS5 search across stored snapshots, crawl records, and research reports (zero network, zero LLM).
- `magpie archive stats` — inspect indexed vs pending document counts in the local archive.
- `magpie archive reindex --full` — rebuild the FTS5 index from stored records.

## MCP tools

| Tool | Key arguments | Notes |
| :-- | :-- | :-- |
| `search` | `query?`, `queries?`, `provider?`, `engines?`, `limit?`, `merge?`, `scrape_top?` | Keyless default is `duckduckgo`; BYOK keys come from `magpie serve` env/keyring |
| `archive_search` | `query`, `kind?` (`snapshot\|record\|report`), `run_id?`, `limit?` | Offline SQLite FTS5 search; zero network, zero LLM |

## Output shape

- `search` returns `{query, queries?, hits: [{title, url, snippet, source?, markdown?}], capped}`.
- `archive_search` returns `{query, total, hits: [{kind, run_id, url, title, snippet, created_at, score}]}`.

## Errors & exit codes

- Exit `1`: upstream SERP error or timeout.
- Exit `2`: empty query, unknown provider, or invalid `--merge` mode.
- Exit `7`: missing SERP API key (`MAGPIE_BRAVE_API_KEY`, `MAGPIE_SERPER_API_KEY`, `MAGPIE_SERPAPI_API_KEY`, `MAGPIE_EXA_API_KEY`, or `MAGPIE_SEARXNG_URL` for SearXNG).
- Exit `8`: top-hit scrape hit a bot challenge or quality gate (SERP hits themselves still return).

## Examples

```bash
# 1. Keyless search and scrape the top 3 hits (JSON on stdout)
magpie search "go trafilatura markdown" --limit 10 --scrape-top 3

# 2. Search your local offline archive for previously scraped pricing pages
magpie archive search "pricing tier" --kind snapshot --limit 10
```

## Related skills

- `magpie-research` (multi-step verified deep research built on search + scrape)
- `magpie-scrape` (deeply scrape a specific hit URL)
- `magpie-web-scraping` (umbrella & install)
