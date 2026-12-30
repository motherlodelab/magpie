---
name: magpie-watch
description: Detect word-level changes on a web page against a prior snapshot or run a recurring monitor with optional CSS scoping and webhooks.
---

# magpie-watch — Change detection, diffs & recurring monitors

## When to use

Use this skill when you need to check whether a pricing page, changelog, policy document, or status page changed since a previous snapshot (`diff`), or run a scheduled CLI watcher (`watch`) that stores snapshots and posts alerts when content changes.

## CLI

- `magpie diff <url> --against prev.md` — fetch `<url>`, clean to Markdown, and print a word-level diff against `prev.md` (or omit `--against` to diff against the latest stored snapshot in `cache.db`).
- `magpie watch <url> --every 60m` — poll `<url>` on an interval, store snapshots, and report changes (zero LLM).
- `magpie watch <url> --every 30m --include '#pricing' --exclude '.banner' --webhook "$MAGPIE_WEBHOOK_URL"` — scope change detection to specific CSS selectors and deliver a JSON webhook when a change occurs.

## MCP tool

| Tool | Key arguments | Notes |
| :-- | :-- | :-- |
| `diff` | `url`, `render?`, `include?`, `exclude?` | Word-level diff against the most recent stored snapshot for `url`; MCP has no background `watch` tool — invoke `diff` on your own schedule |

## Output shape

- `diff` returns `{url, changed, added_words, removed_words, diff, previous_at, checked_at}`.
- When no prior snapshot exists yet, `diff` stores the baseline snapshot and reports `changed: false`.
- `watch` emits one JSON/text event per check and posts an unsigned v1 webhook payload when `--webhook` is configured.

## Errors & exit codes

- Exit `1`: fetch failure, timeout, or webhook delivery failure.
- Exit `2`: missing/invalid `--every` duration, bad CSS selector, or private/SSRF URL.
- Exit `5`: page disallowed by `robots.txt`.
- Exit `8`: bot challenge or quality gate prevented a reliable snapshot (prevents false change alerts).

## Examples

```bash
# 1. Diff a page against its last stored snapshot
magpie diff https://example.com/pricing

# 2. Watch a scoped pricing container every hour
magpie watch https://example.com/pricing --every 1h --include '#plans'
```

## Related skills

- `magpie-scrape` (inspect a page and test CSS `--include`/`--exclude` selectors first)
- `magpie-search` (search stored snapshots offline via `archive_search`)
- `magpie-web-scraping` (umbrella & install)
