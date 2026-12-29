# Methodology

How `benchmarks/` measures the magpie extraction, sanitization, and selector-heal
pipelines, what each number means, and what these benchmarks explicitly are not.

## Corpus (8 categories, 28 fixtures)

Twenty-eight committed, anonymized fixtures under `testdata/`, run offline
through the real `clean.Clean` → `clean.ToLLMText` pipeline with per-row
`StatusCode` and `ContentType`, plus three 0-LLM selector-relocation pairs:

| Category | Fixtures | What it tests |
|---|---|---|
| `ecommerce` | 4 (`product`, `ecom-listing`, `ecom-regional-eu`, `ecom-regional-jp`) | Product detail pages, multi-item listings, regional VAT/EUR & JPY pricing, JSON-LD sidecars |
| `news` | 3 (`article`, `news-longform`, `news-briefing`) | Editorial articles and market briefings with nav/ad/newsletter/sidebar boilerplate |
| `docs` | 3 (`docs-api-ref`, `docs-cli-guide`, `docs-changelog`) | REST API references, CLI handbooks, release notes, code blocks, parameter tables |
| `spa` | 3 (`spa-shell`, `spa-nextjs-island`, `spa-nuxt-island`) | Thin client-rendered shells and `__NEXT_DATA__` / `window.__NUXT__` island rescue |
| `tables` | 3 (`tables-colspan-rowspan`, `tables-nested`, `tables-multi-grid`) | Complex HTML tables with `colspan`/`rowspan`, nested sub-tables, `thead`/`tbody`/`tfoot`, captions & `aria-label` |
| `documents` | 4 (`doc-report-pdf`, `doc-brief-docx`, `doc-pricing-xlsx`, `doc-inventory-csv`) | Native pure-Go document extraction (PDF, OOXML DOCX/XLSX, CSV) with zero external tools |
| `injection` | 3 (`injection`, `injection-prompt-override`, `injection-nested-traps`) | Prompt-injection carriers hidden via `display:none`, `visibility:hidden`, `font-size:0`, `opacity:0`, `[hidden]`, and HTML comments |
| `challenge_heal` | 5 (`challenge-akamai`, `login-wall`, `empty-shell`, `rich-with-marker`, `challenge-cloudflare`) + 3 heal pairs | Bot-wall / login-wall / empty-shell classification, rich-page-under-403 guard negative, and 0-LLM selector fingerprint relocation |

All 7 original baseline fixtures (`article`, `product`, `spa-shell`,
`challenge-akamai`, `login-wall`, `empty-shell`, `rich-with-marker`) remain
pinned with their original frozen word bands, curated facts, and quality
contracts.

## Fixture Rules

- **Anonymized and self-contained:** No real customer data, PII, credentials, or
  third-party copyrighted captures. Fictional merchants and publishers only.
- **Offline and hermetic:** Zero live network calls, zero browser launches, zero
  external binaries. Non-HTML documents (`doc-report.pdf`, `doc-brief.docx`,
  `doc-pricing.xlsx`, `doc-inventory.csv`) are minimal valid files committed
  under `testdata/benchmarks/`.
- **Golden-independent floors:** Quality bands and facts live in
  `benchmarks/harness_test.go`, never in `.md` goldens — regenerating goldens
  with `go test -update` cannot silently absorb a regression past these floors.

## Metrics Definitions

- **Words** — `clean.WordCount` on the extracted markdown (drops link targets
  and fence/marker noise).
- **Tokens** — `len(s)/4` chars-as-tokens proxy, matching `capTokens` in
  `clean/`. No external tokenizer dependency; treat as a consistent size proxy,
  not a model-specific token count.
- **Fact fidelity (`clean_fidelity_pct`)** — percentage of curated visible
  facts present in **both** `CleanedPage.Markdown` and `clean.ToLLMText` output.
  Matched case-insensitively with `regexp.QuoteMeta`; single tokens without
  spaces or hyphens add `\b` boundaries on word-character edges so `API` cannot
  match `apiece` while currency/percent tokens (`$2,480`, `99.95%`) still match.
- **Token reduction (`token_reduction_pct`)** — per fixture,
  `(1 - clean_bytes / raw_bytes) * 100` where `raw_bytes` is the input payload
  byte length and `clean_bytes` is `len(CleanedPage.Markdown)` (equivalent to
  the `len/4` token ratio). Summary and category values are the arithmetic mean
  across their fixtures. Honest reporting is preserved even when a compact CSV
  expands into a padded GFM markdown table.
- **Injection block rate (`injection_block_pct`)** — percentage of hidden
  prompt-injection payload markers stripped before reaching `Markdown` and
  `ToLLMText` across all `injection` fixtures, alongside assertions that
  `HiddenStripped > 0` and visible prose/facts survive intact.
- **0-LLM selector heal recovery (`heal_recovery_pct`)** — exercises
  `selector.Synthesize` + `selector.Relocate` / `selector.RelocateItems` on
  mutated HTML redesign pairs (`product-A→B`, `catalog-A→B`, `heal-listing-A→B`)
  with a hard 0-LLM proposal counter. A case counts as recovered only when
  relocation succeeds with 0 LLM calls and extracts truth-exact values on the
  redesigned HTML.
- **Latency (`clean_us`, `median_clean_us`)** — warm steady-state `clean.Clean`
  duration per fixture in microseconds after one untimed warmup call (which
  absorbs one-time trafilatura/regex init). A 1s wall ceiling for
  `Clean + ToLLMText` guards against pathological quadratic/browser regressions.
- **Memory (`alloc_bytes_per_op`)** — average heap bytes allocated per
  `clean.Clean` call across the full corpus (`runtime.MemStats.TotalAlloc`
  delta divided by fixture count). Full allocation profiles also print in
  `BenchmarkClean -benchmem`.

## Band Freezing

1. Probe-run the corpus and record `clean.WordCount(markdown)` per content row.
2. Freeze a band of roughly ±25–30% around the measured value in `corpus`
   (`benchmarks/harness_test.go`); blocked/thin rows assert `<50` words.
3. If a band fails after a *clean-side* change, treat it as a regression. If a
   deliberate extraction improvement shifts word counts, re-probe and re-freeze
   the band in the same PR with the measured before/after counts in the commit
   message.

## Report Schema (`BenchmarkReport` v2)

Running with `-write-results=<path>` emits a schema v2 JSON artifact containing:

- Top-level metadata: `schema_version` (`2`), `tag` (`-bench-tag` /
  `MAGPIE_BENCH_TAG` / `"dev"`), `commit` (`-bench-commit` /
  `MAGPIE_BENCH_COMMIT` / `vcs.revision` / `"unknown"`), `go_version`,
  `generated_at` (RFC3339 UTC).
- `summary`: `fixtures`, `clean_fidelity_pct`, `token_reduction_pct`,
  `injection_block_pct`, `heal_recovery_pct`, `median_clean_us`,
  `alloc_bytes_per_op`.
- `categories[]`: per-category `name`, `fixtures`, `clean_fidelity_pct`,
  `token_reduction_pct`, `median_clean_us`.
- `fixtures[]`: per-fixture `id`, `category`, `path`, `passed`, `clean_us`,
  `raw_bytes`, `clean_bytes`, `token_reduction_pct`.

Release workflows (`.github/workflows/release.yml`) run the suite on every tag
and publish `benchmarks-<tag>.json` as a workflow artifact and GitHub Release
asset.

## Reproduce

```bash
# Run all corpus quality, injection-blocking, and 0-LLM heal gates
go test -v ./benchmarks/ -run TestCorpus

# Generate a schema v2 BenchmarkReport JSON artifact (relative paths resolve from repo root)
go test -v ./benchmarks/ -run TestCorpus \
  -write-results="benchmarks-local.json" \
  -bench-tag="dev" \
  -bench-commit="$(git rev-parse --short HEAD)"

# Inspect summary metrics
jq '.summary' benchmarks-local.json

# Run Go microbenchmarks with allocation stats across all 8 categories
go test ./benchmarks/ -bench BenchmarkClean -benchmem -run ^$
go test ./benchmarks/ -bench BenchmarkLLM -benchmem -run ^$
```

## Limitations

- **Offline and self-curated.** Twenty-eight anonymized fixtures written for
  reproducible regression testing. They span 8 common document/web genres but
  are not a statistical sample of the live web.
- **Not a competitor claim.** This suite pins reproducible, verifiable numbers
  for magpie across releases rather than claiming comparative wins over other
  tools.
