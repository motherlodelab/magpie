---
name: magpie-web-scraping
description: Drive the local-first Magpie web scraper over CLI or MCP — pick the right capability skill, install the binary, connect an agent client, and stay zero-LLM by default.
---

# magpie-web-scraping — Magpie umbrella skill

Magpie is a local-first Go web scraper: fetch (static HTTP first, browser escalation only when a page needs it) → clean (boilerplate removal) → extract (zero-LLM verticals, cached CSS selectors, or BYOK LLM). One static binary, no hosted account, no credits.

## When to use

Start here when installing Magpie, connecting an agent client, or picking which capability skill fits a task.

| Skill | Use it for | MCP tools |
| :-- | :-- | :-- |
| `magpie-scrape` | Single-page scrape, preflight probe, schema extract, batch, summarize, brand | `scrape_url`, `probe_url`, `extract_structured`, `get_cached_selectors`, `batch`, `summarize`, `brand` |
| `magpie-crawl` | Multi-page site crawl, RAG chunks, multi-seed walks, `.magpie.yaml` recipes | `crawl_site` |
| `magpie-map` | Fast sitemap-derived URL discovery before crawling | `map` |
| `magpie-search` | Live web search (SERP) and offline full-text archive search | `search`, `archive_search` |
| `magpie-watch` | Word-level page diffs and recurring change monitors | `diff` |
| `magpie-research` | Multi-source deep research with verified quotes and cost caps | `research` |
| `magpie-verticals` | Zero-LLM typed extractors, vertical JSON Schemas, and Shopify catalogs | `vertical_scrape`, `get_vertical_schema`, `list_extractors` |

## CLI

Install the standalone CLI binary:

```bash
# macOS / Linux
curl -fsSL https://magpiescraper.com/install.sh | sh

# Homebrew (macOS / Linux)
brew install motherlodelab/tap/magpie

# Scoop (Windows)
scoop bucket add motherlodelab https://github.com/motherlodelab/scoop-bucket
scoop install motherlodelab/magpie
```

Connect all detected MCP clients (10 supported: `claude-code`, `claude-desktop`, `cursor`, `windsurf`, `vscode`, `zed`, `cline`, `opencode`, `pi`, `codex`):

- `magpie init --all` configures every detected global client (merges safely with a one-time `.magpie.bak` backup).
- `magpie init --client <id> --dry-run` previews one client's stanza without touching disk.
- `magpie init --check` verifies configured files, the binary, and an in-process handshake (16 tools).
- `magpie doctor --json` inspects binary, config, SQLite cache, Chrome, keys, and MCP clients.
- `magpie <verb> --help` prints flags for any command.

## MCP tools

`magpie serve` exposes all **16** tools over stdio (default) or Streamable HTTP (`magpie serve --transport http --api` also mounts the `/api/v1/*` REST API and `/openapi.json`). Magpie Desktop serves the same 16 tools on `127.0.0.1:<port>/mcp` under server name `magpie-desktop`.

Prefer zero-LLM paths in order: `probe_url` → `vertical_scrape` → `extract_structured` with JSON Schema (cached selectors) → `scrape_url` markdown → `summarize` / `research` only when synthesis is the deliverable.

## Output shape

- CLI defaults to clean Markdown on stdout (`--json` or `--format jsonl` for machine-readable output).
- MCP tools return structured JSON or Markdown content blocks per tool schema (`tools/list`).
- Politeness: per-host crawl rate defaults to 1 req/s, `robots.txt` is respected, and `crawl_site` supports `async: true` under `magpie serve` so long runs do not block your tool call.

## Errors & exit codes

| Exit | Meaning | Action |
| :-- | :-- | :-- |
| `0` | Success | Consume output |
| `1` | Runtime / network / timeout error | Retry once or inspect stderr |
| `2` | Invalid flags, scope, or private/SSRF URL | Fix arguments before retrying |
| `3` | All-failed (batch/crawl), no catalog (`magpie shopify`), or empty `--sitemap-only` result | Treat as empty/all-failed; inspect stderr or scope |
| `4` | Partial success (some items succeeded, others failed) | Consume succeeded outputs and inspect reported failures |
| `5` | Blocked by `robots.txt` | Respect policy; do not bypass |
| `6` | Cost ceiling (`--max-cost`) reached | Raise cap only with operator approval |
| `7` | Missing API key, OAuth login, or saved session | Ask operator to configure credentials |
| `8` | Bot challenge or quality gate failure | Escalate to `--render browser` or inspect `probe_url` |

## Examples

```bash
# 1. Pre-flight an unfamiliar page before deciding how to scrape it
magpie probe https://example.com --json

# 2. Verify local installation and MCP handshake
magpie init --check
```

## Related skills

- `magpie-scrape` · `magpie-crawl` · `magpie-map` · `magpie-search` · `magpie-watch` · `magpie-research` · `magpie-verticals`
