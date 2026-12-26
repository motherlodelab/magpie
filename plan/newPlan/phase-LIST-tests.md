# Phase LIST — Testing: repeating-list extraction & pagination

**Scope:** `extract/` (`parseHints` items walk, `ValidateListShape`/`ErrListShape`, `ItemSelector`/`DedupKey`
scalars), `selector/` (`ListProperty`, `ItemFields`, `extractFieldValueIn`, `Synthesize`
list path, `ApplyList`, `RelocateItems`, `SelectorDoc` v3 round-trip), `crawl/` (sink
per-item, `DedupKey`/`Duplicates`, `csvColumns`, `hasNonCacheable`, `tryRelocate` list
branch, sample retention, the `newCrawlContext` shape rejection), `core/` (`PageResult.Records`), `fetch/` (`paginate`,
`scroll-until-stable`, `PageSnapshot`/`Pages`), `scrape/` (`ValidateOptions` calling the shared
predicate, `Result.Records`/`Pages`, snapshot loop), `cli/` (jsonl/json/markdown list output,
`--action` help, `cache inspect|heal` item block, the `ErrListShape` exit-2 arm, `duplicates=%d`), `mcp/` (`ScrapeOut.records`,
`CrawlOut.Records` = items on a fresh run / pages on the poll path, the `crawl_site` shape rejection).
**Key Pattern:** fake the LLM through the existing seams — `selector`'s `cannedPropose`
(selector/selector_test.go:71, call count must stay 0 on the happy path) and the
`fakeExtractor` in `scrape/scrape_test.go:27` / `crawl/crawl_test.go:46` (`count(purpose)`)
returning `{"items":[…]}` truth generated from the SAME table the fixture HTML is
generated from; pages come from `httptest.Server` origins serving
`testdata/selector/catalog-{A,B}.html`; **hermetic** — no live network, no browser except
the `//go:build browser` pagination e2e.
**Dependencies:** stdlib `testing` + `net/http/httptest` + `goquery` (already a direct
require) only — no frameworks, no new deps.

---

## User Stories

| # | User Story | Validation Check | Pass Condition |
|---|-----------|-----------------|----------------|
| US-1 | As an operator crawling a catalog with a list schema, I want every item on every page as its own record on warm cache, so a 3-page catalog is 72 records for zero LLM spend | `TestCrawl_ListWarmZeroLLM` (`crawl/crawl_list_test.go`): httptest origin serves 3 catalog-A pages, `fakeExtractor` returns the page's 24 truth items; run twice | run 1: 72 jsonl lines, `Result.Records == 72`, `synth == 3`; run 2: `synth == 0`, `extract == 0`, records byte-equal to run 1 |
| US-2 | As an operator, I want a class-renamed redesign healed without an LLM call (roadmap done-when: "Multi-item catalog fixture with 3 paginated pages extracts all N items deterministically on warm cache with 0 LLM calls and survives class-rename via relocate.go") | `TestCrawl_ListCatalogRelocationZeroLLM` (mirrors `TestCrawl_HealRelocationZeroLLM`, crawl/crawl_test.go:1719): warm on A (3 pages), switch the origin to catalog-B for a **12-page** phase — `FetchWorkers: 1`, as `runRelocateCrawl` (the trigger fires at exactly page 10: `minEvidence = window/5`; a 3-page B phase could never fire it) | every B record correct; B phase: `synth == 0` after the trigger and `extract == 10` (trigger-fired guard — LLM fills stop at the trigger, as the precedent asserts); persisted `Item.Container` selects 24 nodes on B; `Item.Fields` and `Item.FieldFPs` keys are identical sets (map-sync invariant) |
| US-3 | As a user, I want a mis-shaped list schema refused before any I/O with a message I can act on | `TestValidateListShape` (`extract/schema_test.go`: bare array, two arrays, D1 shape, scalar-only); `TestValidate_ListShape` (`scrape/validate_test.go`): bare top-level `type: array`; two array-of-object properties; vacuity guard: a D1-shaped schema passes and reaches a fake fetcher; `TestCrawl_ListShapeRejected` (`crawl/crawl_list_test.go`): `crawl.Run` with a bare-array schema; CLI `crawl --schema` row (`cli/cmd_test.go`); `TestCrawlSite_ListShapeRejected` (`mcp/server_test.go`); a `TestExitCode` row (`cli/exitfor_test.go`) | exact D1 wrap-it message and the "found N" message — `errors.Is(err, extract.ErrListShape)` on the `crawl` edge, `errors.As` a `*scrape.OptionsError` on the `scrape` edge (its usual wrap) — all exit 2 via `exitCode`; fetcher saw 0 requests, 0 LLM calls, no run row begun (`crawl.Run` rejects before `begin()`); D1 shape → fetcher saw 1 |
| US-4 | As a user, I want `x-magpie` hints on item fields to reach the engine (today they are silently dropped — `parseHints` never walks `items`) | `TestParseHints_ItemsWalk` (`extract/schema_test.go`): schema with `items.properties.price` carrying `coerce: float`; `item_selector` on a string property | `Hints.Coerce["items.price"] == "float"`; top-level hints unchanged (regression row); misplaced `item_selector` → error naming the path |
| US-5 | As the engine, I need scoped extraction so an item field resolves inside its container, not anywhere on the page | `TestExtractFieldValueIn_Scoped` (`selector/selector_test.go` rows) | inside `li.product-card`: `h3` found; `li` itself NOT found (Find excludes self); `Multiple` returns only in-scope matches; `ExtractFieldValue(doc,…)` delegates with identical output on product-A/B/C |
| US-6 | As an operator resuming yesterday's crawl, I want my existing v2 selector docs to keep loading unchanged while list docs persist their item block | `TestSelectorDoc_V3RoundTrip`, `TestSelectorDoc_V2LoadsUnchanged` (`selector/doc_v3_test.go`) | v3 `Item` survives JSON with every key; a v2 JSON literal (no `item`) → `Item == nil`, `EngineVersion == 2`; non-list `Synthesize` output differs from its v2 bytes only in `engine_version` |
| US-7 | As a user of single-record schemas, I want byte-identical output after the refactor | `TestApply_ScalarByteIdentical` (`selector/selector_test.go`): `Apply` on product-A/B/C against a synthesized doc; `TestRun_NonListEnvelopeUnchanged` (`scrape/scrape_list_test.go`); `TestScrape_ScalarJSONLUnchanged` (`cli/scrape_list_test.go`): scalar schema + `--format jsonl` | `CanonicalJSON(record)` equal to the pre-change literals for all three fixtures; `scrape.Run` with a scalar schema → `Records == nil`, `Pages == 0`, marshaled envelope bytes unchanged; the CLI prints today's indented envelope byte-for-byte under `--format jsonl` too (the flag is accepted-but-ignored today and stays so for scalar schemas — D10) |
| US-8 | As a user, I want `paginate` and `scroll-until-stable` accepted by the action DSL and refused with `render=static` | `TestParseActions` rows (`fetch/actions_test.go`); `TestScrape_PaginateStaticRejected` (`scrape/validate_test.go`) | defaults (`10`) applied; `paginate` without a selector, `max-pages 0` / `101`, `max-scrolls -1` → line-numbered errors; unknown-verb message names both verbs; static + either verb → `OptionsError` whose message is exactly the existing `scrape: actions require browser rendering (render auto\|browser, not static)` — no new arm: the generic actions arm (`scrape/options.go:181-184`) already rejects it, and asserting the message is what keeps this row from passing vacuously on it; 0 fetches |
| US-9 | As a user, I want one browser fetch to return every page behind a "next" control | `TestRod_PaginateThreePages` (`fetch/actions_paginate_browser_test.go`, `//go:build browser`): httptest origin whose `button.next` re-renders 24 cards via JS and is absent on page 3 | `len(Pages) == 3`; `Pages[0].HTML` contains `Widget 1`, `HTML` contains `Widget 49` and is byte-equal to `Pages[2].HTML` (page 3 is the final page — the `HTML` = last-snapshot pin); `paginate button.next 2` → 2 snapshots |
| US-10 | As a user, I want infinite-scroll lists captured once they stop growing | `TestRod_ScrollUntilStable` (browser tag): `loadMoreOrigin`-style origin that appends 10 rows per scroll, stops at 30; `TestScrape_ScrollSnapshotsDeduped` (`scrape/scrape_list_test.go`): a fake fetcher hands back 3 cumulative snapshots (10/20/30 rows) | stops at ≤ max scrolls with the grown list in `HTML`; `scroll-until-stable 1` → exactly one scroll; scrape: `Pages == 3`, `Records` = the 30 unique items (snapshots are cumulative, so dedup is mandatory on this path — D10) |
| US-11 | As a user, I want runs without a pagination verb byte-identical to today | `TestRod_NoVerbHTMLUnchanged` (browser tag, `fetch/actions_paginate_browser_test.go`) — the only honest home: any action bypasses `Deps.Fetcher` (`fetchURL` → the unexported `fetchBrowserChecked` var), so no hermetic test outside `scrape` can reach `FetchWithActions`, and inside `scrape` it would only assert the stub | a `click`-only run: `Pages == nil`; `HTML` byte-equal to the no-actions capture (sits beside the 3-snapshot run — vacuity guard) |
| US-12 | As a CLI user, I want list output in the format I asked for | `TestScrape_ListJSONL`, `TestScrape_ListJSON`, `TestScrape_ListMarkdownRecords` (`cli/scrape_list_test.go`, `newTestServer` + `fakeLLM`) | jsonl: 24 lines (one page), each `{url, extracted}`, no usage line; json: `records` length 24 + `record_count: 24`; `markdownOut` carries `records` (24) + `record_count: 24`; `--action` help names both verbs |
| US-13 | As an MCP client, I want `records` from `scrape_url` and an honest `records` count from `crawl_site` (today it reports pages) | `TestScrapeURL_List`, `TestCrawlSite_RecordsAreItems`, `TestCrawlSite_PollRecordsArePages` (`mcp/server_test.go`, `callTool`) | `scrape_url` → `records` (24) + `pages` (1); `crawl_site` over 3 pages → `records == 72`, `pages_crawled == 3`; polling that `run_id` → `records == pages_ok` (3): the poll path keeps pages by decision (D10), and the `records` jsonschema text names both semantics |
| US-14 | As an operator, I want repeated items across pages deduplicated and the drop count visible, never silent | `TestCrawl_ListDedup`, `TestCrawl_ListDedupKeyField` (`crawl/crawl_list_test.go`): page 2 repeats page 1; `dedup_key: url` variant with a changed price; the drop count asserted once in the CLI crawl test (`cli/cmd_test.go`) and once in `mcp/server_test.go` | exact-dupe: 48 unique lines (72 − 24), `Duplicates == 24`; key-field: first occurrence kept, `Duplicates` counts the rest; the CLI summary line prints `duplicates=24` and MCP `crawl_site` returns `duplicates: 24` (`omitempty` — absent when 0) |
| US-15 | As an analyst exporting csv, I want one row per item with item-field columns | `TestWriter_ListCSVColumns` (`crawl/writer_list_test.go`) | header = item `required` first then sorted (`title,url,price` for the catalog schema — its item-level `required: [title, url]`, LIST.5), 72 rows, no "flat schemas only" error on the array |
| US-16 | As an operator, I want `cache inspect` to show the item block and `cache heal` to respect list sample retention | `TestCacheInspect_ItemBlock`, `TestCacheHeal_ListRetention` (`cli/cmd_test.go` cache rows; temp DB pre-seeded via `PutSelectors`) | inspect prints `item: container=<sel> fields=[price title url]` incl. persisted item-field null rates (D11); heal retains a sample with 24 items and discards one with `items: []` |
| US-17 | As a warm crawl, I want list pages to skip trafilatura when the item block covers every item field | `TestHasNonCacheable_List` (`crawl/crawl_list_test.go`, or the heal test file) | full item block → `false` (no clean, no LLM); one item field missing from `Item.Fields` → `true` |
| US-18 | As a maintainer, I want the relocation ceiling pinned so a weight change is a conscious decision | `TestRelocateItems_Declines_BelowThreshold` (`selector/relocate_list_test.go`): a B-variant that renames every class, drops `itemprop` AND renames the wrapper; `TestCrawl_ListRelocationDeclineResynthesizes` (`crawl/crawl_list_test.go`): the same variant over a 12-page phase | declines (`false`), `synth` would be paid — the fail-visible contract; vacuity guard: the real catalog-B (wrapper + `itemprop` kept) relocates; crawl: the declined heal costs exactly one `synth` (the heal sample), `extract == 10`, then `Item` is re-synthesized from the B samples and pages 11–12 run at 0 LLM; no item-field name ever appears in `doc.Fields` |

## Component Mock Strategy

Phase type: **Engine** (pure DOM logic + orchestration). Mock strategy in one sentence:
**fake the LLM only — `cannedPropose` in `selector`, `fakeExtractor` elsewhere — with
truth generated from one table per fixture; serve pages from `httptest.Server`; keep the
browser behind `//go:build browser`; never mock `goquery`, `CanonicalJSON`, the store, or
the writer.**

| Component | Mock Strategy | What to Assert | User Story |
|-----------|--------------|----------------|------------|
| `extract.parseHints` / `ValidateListShape` | No mock — pure table tests on inline schema YAML | nested hint keys, scalar placement error; the four shape rows (bare array, two arrays, D1 shape, scalar-only) and the `ErrListShape` wrap | US-3, US-4 |
| `selector.ListProperty` / `ItemFields` | No mock — inline schemas | D1 shape → `(name, true)`; scalar-only → `("", false)`; `ItemFields` sorted | US-3, US-6 |
| `Synthesize` list path | `catalogSamples(t, n)` helper: reads `catalog-A.html` and derives its `{"items":[…]}` truth from the one item table the file is rendered from (LIST.5); `cannedPropose` with a call counter | container selects 24 on every sample; 3 item fields cached; `propose` calls 0; hint variant wins; empty-items sample skipped; all-empty → `Item == nil` + one `warning:` line (`captureStderr`) | US-1, US-2 |
| `ApplyList` | No mock — goquery over the fixtures | 24 ordered records with exact values; zero containers → all item fields in `nulls`; >50% rule at 12/24 vs 13/24; `Item == nil` → `(nil, ItemFields)` | US-1, US-7 |
| `RelocateItems` | `catalogABSamples(t)` (the `aabbSamples` pattern): A-doc + 2 B-samples with truth | container + 3 fields relocated, per-item values equal truth; declines on 1 fresh sample, on two exactly-24 selectors that validate differently, and on the below-threshold variant | US-2, US-18 |
| Crawl engine (`extractPage`, sink, dedup) | httptest origin serving 3 A pages (`?page=N`) with a switch to B for a 12-page phase (`FetchWorkers: 1`, as `runRelocateCrawl` — the trigger fires at exactly page 10); `fakeExtractor` scripted by URL (returns that page's truth items, Purpose `synth`/`extract` counted); `openCrawlDB`; a `runListCrawl` harness modeled on `runRelocateCrawl`; `crawl.Run` fed a bare-array schema for the rejection row | jsonl line count, `Result.Records`, `Duplicates`, `fakeExtractor` counts per purpose (B phase: `synth` 0, `extract` 10; the declined variant: `synth` 1, then 0-LLM pages), `GetSelectors` round-trip (`Item.Container` selects 24 on B), `OnRecord` calls == items while `PageDone` calls == pages, the run finishes (a per-item `outstanding` decrement would hang the pump), rejection row: error before `begin()`, 0 fetches, 0 LLM | US-1, US-2, US-3, US-14, US-17, US-18 |
| Writer | Temp file for jsonl/json/csv; temp SQLite (`crawl/writer_test.go` pattern) for sqlite | csv header/rows; json array length == items; sqlite `records` rows == items | US-15 |
| `fetch.ParseActions` | No mock — table | both verbs, defaults, bad positional args, unknown-verb message | US-8 |
| `fetch` pagination loops | `//go:build browser` httptest origin with JS re-render (copy `loadMoreOrigin`'s harness; `button.next` absent on page 3). No hermetic negative exists: any action bypasses `Deps.Fetcher` through an unexported `scrape` var | `len(Pages)`, per-snapshot content, final `HTML == Pages[last].HTML`; click-only action → `Pages == nil`, `HTML` unchanged | US-9, US-10, US-11 |
| `scrape.ValidateOptions` / `run` (the predicate is `extract.ValidateListShape`) | `fakeDeps(db, fx, key)` (scrape/scrape_test.go:97); a `Deps.Fetcher` fake with a request counter (the `fakeGatedFetcher` pattern, scrape_test.go:486) proves "0 fetches" — `ValidateOptions` rejects before `fetchURL`, so `autoBrowser` (stubbed only in `scrape/autobrowser_internal_test.go`) is irrelevant to these rows; the same fake hands back `FetchResponse.Pages` | exit-2 class errors with 0 fetcher requests; cache-hit list page → `Records` 24 with 0 LLM; 3 snapshots → 72; 3 cumulative scroll snapshots → 30 (dedup); scalar schema → `Records` nil / `Pages` 0 / bytes unchanged | US-3, US-7, US-8, US-10 |
| CLI (`scrape`, `crawl`, `cache`) | `newTestServer(t, h)` + `fakeLLM` (cli/cmd_test.go) behind the existing `root.SetArgs` harness, exit codes via `executeFor` (`root.Execute()` alone prints nothing under `SilenceErrors`); temp DB + `PutSelectors` for cache rows | stdout shape per format (incl. the scalar-schema `--format jsonl` byte-identity pin); `--action` help; `crawl --schema <bare array>` → exit 2 with the message, `fakeLLM` saw 0 calls; `duplicates=%d` on the crawl summary line; inspect/heal output | US-3, US-12, US-14, US-16 |
| MCP | In-process server + `callTool(t, cs, name, args, progressToken)` (mcp/server_test.go:106) against the same httptest origins | `records` / `pages` on `scrape_url`; `records == 72`, `pages_crawled == 3` on a fresh `crawl_site`; the `run_id` poll keeps `records == pages_ok`; `duplicates` present when > 0; a bare-array inline `schema` → tool error naming the D1 message, extractor saw 0 calls | US-3, US-13, US-14 |

## Serial / parallel + gates

- Pure table tests (parse hints, shape helpers, `ParseActions`, `csvColumns`, v3 JSON
  round-trip) take `t.Parallel()` per testing.md; every `httptest`/`t.Setenv`/temp-DB
  suite stays **serial** (the stdlib panics on Setenv+Parallel).
- `-race` on every touched package: `go test -race ./selector/ ./extract/ ./crawl/
  ./scrape/ ./fetch/ ./cli/ ./mcp/ ./core/`. The crawl list tests spawn the real
  worker pool + sink goroutine — the per-item `OnRecord`/`write` loop and the dedup map
  are exactly where a race would ship to users. Dedup map must be touched only on the
  sink goroutine (assert by design: no mutex, sink-owned — a `-race` failure here means
  the ownership rule was broken, not that a lock is missing).
- Budget: the hermetic additions are sub-second each; the crawl list tests (3-page runs,
  72 records; the relocation runs add a 12-page B phase; fake extractor, in-memory pages)
  should stay under ~3 s combined —
  measure with `go test ./crawl/ -run List -count=1` and keep the default suite ≤ 2 min.
  The browser e2e lives in the separate `-tags browser` CI job, never in the default suite.
- Golden files: none touched. The four new `testdata/selector/catalog-*` files are
  INPUT fixtures; the two HTML files are regenerable from the one item table
  (`TestCatalogFixtures` under `-update`, byte-equality otherwise — LIST.5), and the
  expected records come from that same table in-test.
- Flakes are bugs: fixed or deleted the same day; no retry wrappers. The browser
  pagination test depends on the fixed 500 ms settle — if it flakes, the settle is the
  bug to fix (F-12's `wait-idle` is the planned cure), not the test.
- Every negative ships with a vacuity guard: bare-array rejection sits beside the
  D1-shaped schema passing (at both edges); the static+verb row asserts the exact
  message; below-threshold decline sits beside the real catalog-B relocating, and the
  relocation test guards its own trigger with `extract == 10`; `Pages == nil` sits beside
  the 3-snapshot run.

## Update list (existing tests that must change)

- `crawl/crawl_test.go:1729–1730` and `:1751–1752` (`TestCrawl_HealRelocationZeroLLM`)
  — `EngineVersion` 2 → 3. `:1822` (`TestCrawl_HealRelocationDeclinesOldDoc`,
  `EngineVersion: 2` literal) is a legacy-input test: **unchanged** (the loader must
  never branch on the number; add a v3 twin only if it ever does).
- `selector/relocate_test.go:60–61` (`TestRelocate_RenamesIDKeepsStructure`) and
  `:142–143` (`TestFingerprint_SynthesizeWritesParity`) — `EngineVersion` 2 → 3.
- `fetch/actions_test.go` `TestParseActions` — the unknown-verb expected message gains
  `paginate|scroll-until-stable`; add the rows from US-8.
- `cli/actions_flags_test.go` — **unchanged**: it drives parsing through `--action`
  and `--actions` (lines 38, 59), not the help string. No existing test asserts the
  `--action` help text at all; the new `cli/scrape_list_test.go` row (US-12) is the first.
- `mcp/server_test.go` — **unchanged**: the only `records` reference is the
  key-presence loop at `:247` (`run_id, pages_crawled, records, status`); no value
  assertion exists, so the `CrawlOut.Records` semantic change breaks nothing and is
  covered solely by the new `TestCrawlSite_RecordsAreItems` (plus
  `TestCrawlSite_PollRecordsArePages` and `TestCrawlSite_ListShapeRejected`, same file).
  `:226`'s `engine_version: 1` literal stays.
- `cli/exitfor_test.go` — add the `extract.ErrListShape` → 2 row; no existing row changes.
- `cli/cmd_test.go` — add the `crawl --schema <bare array>` exit-2 row and the
  `duplicates=%d` summary assertion; existing crawl rows unchanged.
- `scrape/validate_test.go` — add the US-3 and US-8 rows; no existing row changes.
- `selector/selector_test.go` — add the US-5 scoped rows; `TestSynth_*`, `TestValidate_*`,
  `TestHeal_*` unchanged (they are the single-record regression set).
- `cli/scrape_test.go` Phase-G/BB byte-identical envelope tests — **unchanged**: they are
  the proof that non-list output did not move; extend the same pattern for `Records`/`Pages`
  absence (US-7) rather than editing them.
- Docs, not code: README (list schemas + verbs + the exit-2 row), `skill/SKILL.md` DSL line, `spec.md` §4.4.
