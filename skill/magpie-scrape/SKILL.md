---
name: magpie-scrape
description: Fetch, pre-flight, clean, batch-scrape, summarize, brand-inspect, or schema-extract single pages in Magpie using zero-LLM paths first.
---

# magpie-scrape — Single-page fetch, probe, extract & batch

## When to use

Use this skill when you need content or structured fields from one URL (or a fixed list of URLs), want to pre-flight an unknown page before spending browser time or tokens, or want to extract structured JSON from HTML/Markdown you already hold.

## CLI

- `magpie probe <url> --json` — zero-LLM, zero-browser pre-flight: HTTP status, matching verticals, JSON-LD/OG/`__NEXT_DATA__` islands, JS score, challenge vendor, `robots.txt`, sitemap count, cached selectors, and recommended scrape command.
- `magpie scrape <url>` — fetch → clean → Markdown (static first; `--render browser` escalates to Chrome; `--page-format markdown|text|html|json|llm|tables`; `--action '<dsl>'` for clicks/typing/scrolling; `--suggest-api` ranks hidden XHR JSON APIs).
- `magpie extract --schema <file|name>` — extract structured JSON from stdin or `--file` with no network fetch.
- `magpie batch --file urls.txt --format jsonl` — scrape a list of URLs with bounded concurrency.
- `magpie summarize <url>` — concise LLM summary of one URL.
- `magpie brand <url>` — extract colors, fonts, logo, and favicon (zero LLM).
- `magpie schema ls` — list saved schemas in the shared library that `--schema <name>` resolves.

## MCP tools

| Tool | Key arguments | Notes |
| :-- | :-- | :-- |
| `probe_url` | `url` | Always call first on unfamiliar domains; zero LLM, zero browser |
| `scrape_url` | `url`, `render?`, `page_format?`, `schema?`, `actions?`, `capture_xhr?`, `suggest_api?`, `use_cache?` | Supports actions DSL (except CLI-only `screenshot`) |
| `extract_structured` | `content`, `schema?`, `prompt?` | No network fetch; accepts HTML or Markdown |
| `get_cached_selectors` | `domain` | Inspects learned CSS/JSON-LD selectors stored in SQLite |
| `batch` | `urls[]` (≤100), `concurrency?` | Markdown only, zero LLM |
| `summarize` | `url`, `max_sentences?` | Uses configured BYOK LLM |
| `brand` | `url` | Zero LLM brand token extractor |

## Output shape

- `probe_url` returns `{url, status, strategy, command, alternatives, verticals, islands, js_score, challenge, robots, cached_selectors}`.
- `scrape_url` returns `{url, final_url, title, from_cache, markdown, extracted?, xhr?, suggested_api?, tables?}`.
- `extract_structured` returns `{extracted, usage?}`; `batch` returns per-URL markdown records; `brand` returns `{colors, fonts, logo, favicon}`.

## Errors & exit codes

- Exit `2`: bad flags, invalid schema, or private/loopback SSRF URL.
- Exit `5`: disallowed by `robots.txt`.
- Exit `6`: `--max-cost` budget reached.
- Exit `7`: missing LLM key (`MAGPIE_<PROVIDER>_API_KEY` or keyring).
- Exit `8`: bot challenge (`cloudflare`, `turnstile`, `datadome`, `awswaf`, `hcaptcha`) or empty/thin quality gate (`suggest_api: true` still returns discovered API candidates alongside the error).

## Examples

```bash
# 1. Pre-flight, then scrape clean Markdown with zero LLM
magpie probe https://example.com --json
magpie scrape https://example.com --page-format markdown

# 2. Discover JSON APIs behind a JS-rendered app
magpie scrape https://example.com/app --render browser --suggest-api
```

## Related skills

- `magpie-web-scraping` (umbrella & install)
- `magpie-verticals` (zero-LLM typed extractors for products, jobs, articles, GitHub, Reddit, …)
- `magpie-crawl` (multi-page crawling and list pagination)
