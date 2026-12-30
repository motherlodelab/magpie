---
name: magpie-research
description: Run multi-step deep research in Magpie with verified verbatim quotes pinned to stored snapshots, domain policies, and a hard USD cost cap.
---

# magpie-research — Auditable deep research with verified quotes

## When to use

Use this skill when a question requires searching multiple sources, reading full pages, extracting claims backed by exact quotes verified in Go against stored snapshots, cross-checking pivotal claims for counter-evidence, and producing a footnoted Markdown report under a strict `--max-cost` ceiling.

## CLI

- `magpie research "<question>" --yes --max-cost 0.50` — plan, search, read, verify quotes, and write a cited report without pausing for interactive plan review.
- `magpie research "<question>" --effort quick|standard|deep --allow-domain gov.uk --deny-domain x.com --prefer-domain nature.com` — tune depth and source policy.
- `magpie research "<question>" --from 2025-01-01 --to 2026-12-31 --search-provider brave` — restrict source dates and choose SERP providers.
- `magpie research "<question>" --corpus-dir ./papers --from-run <crawl-run-id> --yes` — ground research in local documents or a prior crawl run.

## MCP tool

| Tool | Key arguments | Notes |
| :-- | :-- | :-- |
| `research` | `question`, `effort?` (`quick\|standard\|deep`), `max_cost_usd?`, `provider?`, `model?`, `judge_provider?`, `judge_model?`, `allow_domains?`, `deny_domains?`, `prefer_domains?`, `search_providers?`, `from?`, `to?`, `corpus_dirs?`, `from_run?`, `run_id?` | Spends LLM tokens; `max_cost_usd` is capped by the server's `--max-cost` (default `$1.00`); poll long runs with `{run_id}` until status is `done` |

## Output shape

- Starting a run returns `{run_id, status}` (poll with `{run_id}` until `status == "done"`).
- Completed reports include a Markdown body with numbered footnotes pinned to `(url, checked_at)` snapshots in `cache.db`, a structured facts/verdicts table (`supported`, `contested`, single-source), unreadable URLs (e.g. `robots`), and total USD spend.
- Every quote is verified in Go against the stored snapshot before the judge runs; unverified quotes are dropped.

## Errors & exit codes

- Exit `1`: runtime error or search/provider outage.
- Exit `2`: invalid `--effort`, bad date (`YYYY-MM-DD`), or invalid domain filter.
- Exit `5`: all candidate sources blocked by `robots.txt` (individual disallowed URLs are recorded as unreadable `robots` without aborting the run).
- Exit `6`: `--max-cost` / `max_cost_usd` ceiling reached.
- Exit `7`: missing LLM or SERP provider key (`MAGPIE_<PROVIDER>_API_KEY`).

## Examples

```bash
# 1. Quick cost-capped research run without interactive prompt
magpie research "Compare SQLite FTS5 and Tantivy memory footprint" --effort quick --max-cost 0.25 --yes

# 2. Domain-restricted research with date window
magpie research "Recent Go garbage collector changes" --prefer-domain go.dev --from 2025-01-01 --max-cost 0.40 --yes
```

## Related skills

- `magpie-search` (single-step SERP search and offline archive lookup)
- `magpie-crawl` (build a local crawl corpus to feed `--from-run`)
- `magpie-web-scraping` (umbrella & install)
