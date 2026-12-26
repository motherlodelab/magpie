# Phase LIST — Repeating-list extraction & pagination (`items`, `paginate`, `scroll-until-stable`)

Task-log path `plan/phase-LIST.md`; lives beside AA/BB/CC in newPlan/, the current planning round.

**Duration:** ~2 weeks (~10 working days; roadmap effort L — the two engine tasks carry the buffer)
**Depends on:** Nothing for the engine (`selector/`, `extract/`, `scrape/`, `fetch/`, `crawl/`, `core/` are additive). Crawl-level pagination composes with F-11's `crawl --actions` (`H1-T05`) — see the integration contract in D10.
**Blocks:** Nothing directly. Enables `F-22` (visual picker for lists), `F-23`/`F-24` (Desktop batch + dataset explorer over N records per page). `magpie shopify` (Phase AA) is this idea specialized to one JSON endpoint.
**Risk Level:** MEDIUM — the selector engine is the core differentiator. Every change is additive behind a schema-shape check: list schemas cache NOTHING today (pinned by test, D2), so single-record behavior stays byte-identical. Two refactors (`parseHints` items walk, `extractFieldValueIn`) are pinned by the existing suites before anything new lands.
**Stack:** go (per AGENTS.md — `run-phase` hard-blocks on this stack; execute manually via the Execution Prompt)

---

## Objective

Product grids, directories, search results, paginated catalogs — the #1 scraping
workload — are repeating lists. Today magpie extracts exactly ONE flat record per
page: `extract.SchemaFields` (`selector.SchemaFields`'s leaf twin since Wave 1.1) reads top-level
properties only, `truthNeedle` rejects
array truth (so `heuristicField` bails and a list schema is never cached), `Applier.Apply`
returns one `map`, the crawl sink writes one record per page, and the action DSL cannot
reach page 2.

**P1:** a list schema — an object with ONE `type: array` property of objects —
synthesizes a *container* selector plus per-item field selectors, emits N records per
page on warm cache with 0 LLM calls, and survives a redesign via container-first
relocation. **P2:** two action verbs, `paginate` and `scroll-until-stable`, so one
browser fetch yields several page snapshots that the same engine turns into
deduplicated items.

## What Success Looks Like

1. `go test ./selector/ ./extract/ ./crawl/ ./scrape/ ./fetch/ ./cli/ ./mcp/ ./core/ -race`
   green with the new tests; `go build ./... && go vet ./... && golangci-lint run ./... &&
   gofmt -l .` clean; full `go test ./...` inside the ≤ 2 min budget.
2. **Roadmap done-when, verbatim:** "Multi-item catalog fixture with 3 paginated pages
   extracts all N items deterministically on warm cache with 0 LLM calls and survives
   class-rename via relocate.go" — `TestCrawl_ListCatalogRelocationZeroLLM`: cold run on
   3 catalog-A pages → cache → catalog-B redesign for a **12-page** B phase
   (`FetchWorkers: 1`, like `TestCrawl_HealRelocationZeroLLM`: the healer's evidence floor is
   `window/5` = 10 observations per field, so a 3-page B phase could never fire a heal) →
   every B record correct, `synth` stays 0, `extract == 10` (trigger-fired guard: LLM fills
   stop at the page-10 trigger), the persisted `Item.Container` selects 24 nodes on B. The
   72-records-on-warm-cache half of the quote is US-1.
3. `testdata/selector/catalog-A.html` (24 cards) → `ApplyList` returns 24 records in DOM
   order with exact `{title, price, url}`; a warm crawl writes 24 jsonl lines per page.
4. A bare top-level `type: array` schema → exit 2 pre-I/O with the wrap-it message (D1) on
   `scrape`, `crawl` and MCP `crawl_site` alike (D2); two array-of-object properties → exit 2;
   a D1-shaped schema reaches the fetcher (vacuity).
5. Single-record regression: every existing selector/crawl/scrape test unchanged except the
   `EngineVersion` literal (2 → 3, listed in the tests doc); product-A/B/C `Apply` output
   and non-list `scrape.Run` envelopes byte-identical (pinned tests).
6. `paginate`/`scroll-until-stable` parse (`TestParseActions` table); `render=static` +
   either verb → exit 2 pre-I/O; browser-tagged e2e: 3-page httptest origin →
   `FetchResponse.Pages` has 3 snapshots, `HTML` is page 3; a run with neither verb has
   `Pages` nil and `HTML` unchanged (Phase-G/BB byte-identity discipline).
7. `magpie scrape <list-url> --schema catalog.yaml --format jsonl` prints one line per
   item; `--format json` prints `{url, final_url, title, records: [...], record_count}`;
   MCP `scrape_url` returns `records`; `crawl_site` `records` is the ITEM count on a fresh
   run (today it is `done`, i.e. pages — a latent lie, fixed); the `run_id` poll path keeps
   pages (D10).
8. README (list schemas + verbs), `--action` help text, `skill/SKILL.md` DSL line, and
   `spec.md` §4.4 (v3 block) updated.

**Good:** "catalog-A → 24 records, 0 LLM on warm cache; catalog-B after the rename → `RelocateItems` heals the container + 3 fields, `synth` stays 0; product-A/B/C outputs byte-identical"
**Bad:** "lists work"

---

## Architecture / Key Design Decisions

```
list schema (object, one array-of-object property; x-magpie.item_selector / dedup_key on it) ─validate──┐
                                                                                                        ▼
 cold: LLM (Purpose "synth") → {"items":[{…}]} ──retain (validRequired AND ≥1 item)──► Healer ──≥3──► Synthesize list path (D4)
                                                              container = hint | ancestor selectors with len(Find(cand)) == N on EVERY sample
                                                              item fields = emitForSel candidates evaluated SCOPED, per-item CanonicalJSON agreement
                                                                                                        ▼
                                                  SelectorDoc v3: Item{Container, ContainerFP, Fields, FieldFPs} ──PutSelectors (JSON, same TEXT column)
                                                                                                        ▼
 warm: Applier.ApplyList → N records + nulls (>50% of items) ──► Healer.Observe per item field ──► null-rate > 0.30 ──► RelocateItems (D7) | LLM re-synth
                                                                                                        ▼
 crawl sink (D8): PageResult.Records → write + OnRecord per item; PageDone/Progress once; dedup; Result.Records = items
                                                                                                        ▼
 pagination (D9): fetch paginate | scroll-until-stable → FetchResponse.Pages[] → scrape/batch Result.Records (D10)
                                                  └─ crawl: rides F-11 `crawl --actions` (integration contract, lands in H1-T05)
```

### Decisions (locked)

- **D1 — List schema shape: an object with exactly one array-of-object property.**
  `{"type":"object","required":["items"],"properties":{"items":{"type":"array","items":{"type":"object","properties":{…}},"x-magpie":{"item_selector":"li.product-card","dedup_key":"url"}}}}`.
  A bare top-level `type: array` schema is REJECTED pre-I/O at both edges (exit 2 — D2):
  `extract: a list schema must wrap the array in an object
  property, e.g. {"type":"object","properties":{"items":{"type":"array","items":{…}}}}`
  (`scrape` surfaces it with its usual `scrape: ` prefix).
  More than one array-of-object property → exit 2 (YAGNI). Reason (verified):
  `extract.ExtractResult.Record` is `map[string]any`, so the LLM path, `Schema.Validate`,
  and crawl's `validRequired` stay unchanged — the N-records projection happens at the sink.
  Item fields are CSS-only in v1: a `jsonld`-typed item field (or `x-magpie.jsonld_path` on
  one) is non-cacheable (per-page LLM, warn once). `required` on the item object binds the
  LLM validator only; the cache path treats every item field as optional.
- **D2 — Bug fix ships first: `parseHints` never walks `items`.** `extract.(*Schema).parseHints`
  descends only `obj["properties"]`, so `x-magpie` hints on item fields are silently dropped
  today. Fix: also descend `obj["items"]`; item-field hint keys become `<arrayprop>.<field>`
  (the `FieldHints` maps gain no new structure, only new keys). Two scalars are added,
  justified by D1's "exactly one" rule: `ItemSelector string` and `DedupKey string` (set when
  `parseHints` meets `item_selector` / `dedup_key` on the array property; `item_selector` on a
  non-array property is a parse error, same class as an unknown `coerce`).
  (`extract.SchemaFields` and the one-line `selector.SchemaFields` delegate already shipped
  in Wave 1.1 — `extract/schema.go:47`, `selector/validate.go:60` — nothing to do here.)
  New `selector.ListProperty(sch) (name string, ok bool)` and `selector.ItemFields(sch) []string`.
  `ok` is true iff the schema is D1-shaped. The exit-2 rejections live in ONE pure predicate,
  `extract.ValidateListShape(sch) error` — its own sentinel `extract.ErrListShape`, wrapped
  `%w` around the two D1 messages — called from BOTH `scrape.ValidateOptions` (returned as the
  usual `*scrape.OptionsError`) and `crawl.newCrawlContext` before `begin()` (the
  `ValidateCorpus` shared-edge pattern): `crawl` cannot import `scrape`, and without the
  second call site a bare-array schema on `crawl --schema` or MCP `crawl_site` would fail per
  page instead of exiting 2. `cli.exitCode` gains the `ErrListShape` → 2 arm and the README
  exit-2 row names it. Rejections never live in `selector`.
- **D3 — SelectorDoc v3.** `EngineVersion: 3` (bumped unconditionally — it names the engine,
  not the schema kind). New `Item *ItemSelector` (`json:"item,omitempty"`) with
  `ItemSelector{Container string; ContainerFP ElementFP; Fields map[string]FieldSelector;
  FieldFPs map[string]ElementFP}`. Existing v2 docs load unchanged (`Item` nil; a list schema
  has a different `schema_hash`, so there is no collision and no migration). Top-level scalar
  properties on a list schema still ride the existing single-record path and are not copied
  into item records in v1.
- **D4 — Container discovery in `Synthesize` (list path).** `item_selector` hint first,
  validated like `css_hint`. Else heuristic: candidates are the SELECTORS an `emitForDoc`-style
  enumeration produces for ancestors up to 4 levels above nodes containing item-field truth
  needles, deepest first. A candidate IS the container iff on EVERY sample
  `len(doc.Find(cand)) == len(truth[arrayprop])` (count agreement is the structural signal for
  repetition; `nth-of-type` candidates select one node and fail it). Item-field selectors come
  from `emitForSel`-style candidates evaluated SCOPED (`container.Find(expr).First()`,
  `Multiple` → all matches inside the container); agreement = per-item `CanonicalJSON` match on
  every sample where truth is non-null (both-null counts, as `FieldAgreement` does today),
  page-level `need(n)`. Truth for a sample is `Truth[arrayprop]` as `[]any` of objects; a
  sample whose truth is missing/empty/not an array is unusable for the list path (skipped; zero
  usable samples → every item field non-cacheable + one warning). LLM `propose` stays the last
  resort for item fields the scoped heuristic missed.
- **D5 — Scoped extraction refactor.** Generalize the body of `selector.ExtractFieldValue`
  into `extractFieldValueIn(scope *goquery.Selection, sidecar, field, sel, hints) (any, bool)`
  (`doc.Find` → `scope.Find`); `ExtractFieldValue(doc, …)` keeps its exported signature and
  delegates — zero behavior change, pinned by the existing selector tests before the refactor.
- **D6 — `Applier.ApplyList(html, sidecar) (records []map[string]any, nulls []string)`.**
  Containers = `doc.Find(Item.Container)` in document order; one record per container with item
  fields only. Zero containers → every item field reported null (heal trigger). A field is null
  for the page when it is missing in >50% of items. A doc with `Item == nil` →
  `(nil, ItemFields(sch))` so the caller heals exactly as for a missing field. `Apply` untouched.
- **D7 — Relocation is container-first.** `selector.RelocateItems(samples, old ItemSelector,
  sch) (ItemSelector, bool)`: (1) `ContainerFP` is INSTANCE-AGNOSTIC — `fingerprintNode` on the
  first container, then `ID` cleared and `Attrs` reduced to the attributes whose value is
  identical on EVERY container of that sample (shared structural attributes like `itemprop`
  survive; per-card `data-id`s drop — with an instance FP exactly one of N cards would clear
  the threshold). (2) Score every element with the existing
  `scoreNode(n, ContainerFP, "", hints)` — the field argument is deliberately EMPTY: a hinted
  item-field name would turn the `convertText` term into −1 and drop the container to 0.55;
  nodes ≥ `fpThreshold` (0.65) form the candidate set. The single-field ambiguity margin
  (`fpMargin`) does NOT apply to repeated containers — ties are the signal; ambiguity is
  caught by (3). (3) Emit a container selector via `emitForSel` on a candidate that selects
  exactly N nodes on EVERY fresh sample (≥2 fresh samples, as `Relocate` requires). (4) Relocate
  item fields scoped to the first container using `FieldFPs` (factor the candidate enumeration
  of `Relocate` into a callback so the item pass can pass `container.Find("*")`; `Relocate`
  keeps its signature). (5) Validate per-item agreement on every fresh sample; decline
  (`false`) on any ambiguity. Scoring arithmetic for the catalog fixtures (why they carry
  `itemprop`): a class-renamed `li` with parent+grandparent kept and no shared attribute =
 (2+0+0+1+2+1+2+1)/14.5 = 0.62 — below threshold; with the shared
  `itemprop="itemListElement"` every instance carries (+2 attrs, replacing the +1
  both-empty bonus) = 10/14.5 = 0.69 — only ~0.04 of headroom, and the +1 grandparent term is
  load-bearing (9/14.5 = 0.62 without it), so the fixtures pin `ul#products`'s own parent
  identical in A and B (LIST.5). A redesign that renames every class AND drops shared
  attributes AND changes the wrapper declines → LLM re-synthesis (fail-visible, the existing
  contract). Healer: `Observe(field, wasNull)` per item field; `FullResynth` unchanged. Crawl
  wiring: `tryRelocate` early-returns on empty top-level `Fingerprints` — the list branch
  (`st.doc.Item != nil`) runs BEFORE that guard.
- **D8 — Crawl: N records per page, deduped at the sink.** `core.PageResult` gains
  `Records []map[string]any` (additive; `Record` stays for single). Sink: when
  `len(Records) > 0`, `w.write` and `OnRecord` run once per item; `PageDone` and `Progress` once
  per page. Sink invariants — a per-item decrement would hang the pump (it exits on
  `outstanding == 0`): `outstanding.Add(-1)`, `doneCount++` and `MarkDone`/`MarkError` stay
  ONCE PER PAGE; only the `w.write`/`OnRecord` loop is per item (so the `--exporter-cmd` tee
  receives items). Writer envelope unchanged — one `{url, extracted}` per item (jsonl line / json
  element / csv row / sqlite row); `csvColumns` returns ITEM field columns (item `required`
  first, then sorted) for list schemas so the "flat schemas only" csv rule applies per item,
  never to the array. `crawl.Result.Records = w.count()` = items. Dedup:
  `crawl.Options.DedupKey string` ("" = the schema's `x-magpie.dedup_key` hint, else exact dupe
  on `CanonicalJSON`; a field name = key-field dedup), in-memory per run, capped at 1M keys
  (`ponytail:` persisted/cross-run dedup is F-31 territory); duplicates are dropped at the sink
  and counted in the new `Result.Duplicates int` — visible, never silent: `duplicates=%d` on
  the CLI summary line (`cli/crawl.go`) and `CrawlOut.Duplicates` (`omitempty`). List-aware
  helpers: `hasNonCacheable` returns
  true unless `doc.Item != nil` and every `ItemFields(sch)` is in `doc.Item.Fields`; a synth
  sample is retained only when `validRequired` AND `len(truth[arrayprop]) > 0`. Per-page LLM
  fill on a list page: the LLM's `items` array replaces the page's items (degraded but
  complete) and is retained under the same rule. BOTH LLM paths — the cold `synth` page and
  the `Item == nil` fill — project `Records = res.Record[arrayprop]`, so the sink and csv see
  items, never the array (csv would otherwise hit "flat schemas only").
- **D9 — Pagination verbs in the action DSL.** `fetch.ParseActions` gains
  `paginate <next-sel> [max-pages=10]` and `scroll-until-stable [max-scrolls=10]`. Positional
  args, NOT `--max-pages` — the DSL has no flag grammar (`wait <ms>`, `scroll <n>` precedent);
  the roadmap's H1-T06 wording is amended to this form, so the two agree. Both force the
  browser path; `render=static` + either verb is ALREADY rejected by the existing
  `ValidateOptions` actions arm (`scrape/options.go:181-184`, "actions require browser
  rendering") — no new arm, and US-8 asserts that exact message. `paginate`: loop { snapshot (URL + HTML); if
  `next-sel` absent or pages == max → stop; click `next-sel`; `actionSettle` }.
  `scroll-until-stable`: loop { scroll bottom; `actionSettle`; stop when HTML byte length AND
  element count are unchanged }. New `fetch.PageSnapshot{URL string; HTML []byte}` and
  `FetchResponse.Pages []PageSnapshot` (omitempty); the main `HTML` field keeps the FINAL page
  so non-paginated output is byte-identical (pin by test). `Action` reuses `Sel` and `Ms`.
  `ponytail:` fixed settle — a real-navigation next link may need a longer settle until F-12's
  `wait-idle` (`H1-T07`) replaces it.
- **D10 — Surfacing.** `scrape.Result` gains `Records []map[string]any` and `Pages int`
  (additive; both live in `scrape/options.go`). With a list schema, `scrape.Run` extracts
  EVERY snapshot (`page.Pages`, or the single `HTML` when nil) and concatenates; a non-list
  schema extracts only the final page. `scroll-until-stable` snapshots are CUMULATIVE (each
  holds everything so far), which makes the dedup below mandatory on that path, not an option.
  CLI: `--format jsonl` → one line per item `{url, extracted}`, ONLY when
  `len(res.Records) > 0` — a scalar schema keeps today's indented envelope byte-for-byte under
  `--format jsonl` too (the flag is accepted-but-ignored today; pinned) (crawl parity — no
  usage line; telemetry stays in `run_history`/`llm_calls`); `json` → `extractedOut` gains
  `records` + `record_count`; `markdownOut` gains the same two keys (a 24-item page →
  `records` (24) + `record_count: 24`).
  MCP: `ScrapeOut` gains `records` + `pages`; `CrawlOut.Records` becomes the ITEM count on a
  FRESH run, while the `run_id` poll path keeps `Records: done` (= pages: the run row stores
  no item count — a store change is out of scope) and the field's jsonschema text says so
  (pinned by test).
  Scrape/batch dedup = the schema's `dedup_key` hint, else exact-dupe (no new option).
  Crawl-level pagination composes with F-11's `crawl --actions` (`H1-T05`):
  `core.FetchedPage.Resp.Pages` → `extractPage` loops snapshots → items → sink dedup. Wave 1.2
  merges T06 BEFORE T05, so that loop lands inside T05 — it is the integration contract, not a
  T06 task.
- **D11 — Cache/storage.** `PutSelectors` stores the v3 doc as JSON in the existing `fields_json`
  TEXT column — no schema change (the `engine_version` column is a hardcoded `1` literal in the
  INSERT and never updated on conflict; the real version is `engine_version` inside the JSON —
  leave the column alone). `cache inspect` prints the item block (container, item fields, null
  rates — item-field rates do persist: `flushNullRates`, which today walks `st.doc.Fields`
  only, also writes `Item.Fields[f].NullRate`, LIST.8); `cache heal` re-synthesizes list docs
  under the D8 retention rule. `spec.md` §4.4
  gains the v3 block.
- **Non-goals (v1):** nested lists (arrays inside items), per-item JSON-LD, multiple array
  properties, attribute (`href`) extraction (v1 is text-only — `ExtractFieldValue` returns
  `.Text()`; the fixtures carry each URL as its anchor's text), cross-run persisted dedup,
  key-field dedup across `--resume`, `wait-idle` (F-12),
  copying top-level scalars into item records, batch-level list flags (batch inherits lists
  through `scrape.Run` once F-11 wires `--schema`).

### Data Model Rules (Go — house pattern: plain structs, no frameworks)

| Item | Type | Why |
|------|------|------|
| `extract.FieldHints.ItemSelector`, `.DedupKey` | `string` | one list property per schema (D1) ⇒ scalars, not maps; validated in `parseHints` |
| item-field hint keys | `"<arrayprop>.<field>"` in the existing maps | no new map structure; `convertText` looks up `items.price` for scoped fields |
| `extract.ValidateListShape(sch)` + `ErrListShape` | `func(*Schema) error` + sentinel | the ONE list-shape rejection; called by `scrape.ValidateOptions` AND `crawl.newCrawlContext` (D2) |
| `selector.ListProperty(sch)` / `ItemFields(sch)` | `func(*Schema) (string, bool)` / `func(*Schema) []string` | the ONLY list-detection home; item property names, sorted |
| `selector.ItemSelector` | `struct{Container string; ContainerFP ElementFP; Fields map[string]FieldSelector; FieldFPs map[string]ElementFP}` | persisted on `SelectorDoc.Item` (`json:"item,omitempty"`) |
| `core.PageResult.Records` | `[]map[string]any` | additive; `Record` stays for single-record pages |
| `crawl.Options.DedupKey` / `crawl.Result.Duplicates` | `string` / `int` | "" = schema hint then exact-dupe / sink-dropped duplicates (visible: CLI `duplicates=%d`, `CrawlOut.Duplicates` — never silent) |
| `fetch.PageSnapshot` / `FetchResponse.Pages` | `struct{URL string; HTML []byte}` / `[]PageSnapshot` (`json:"pages,omitempty"`) | nil unless a pagination verb ran |
| `scrape.Result.Records`, `.Pages` | `[]map[string]any` (`json:"records,omitempty"`), `int` (`json:"pages,omitempty"`) | nil/0 for every non-list run — pinned |
| `mcp.ScrapeOut.Records`, `.Pages` / `mcp.CrawlOut.Records`, `.Duplicates` | additive / semantics fix / additive `int` (`omitempty`) | `CrawlOut.Records` = items on a fresh run, pages on the `run_id` poll path (pinned) |

---

## Tasks

TDD throughout: each task's test file first, watch it fail, then implement. Test cases are
specified per user story in [`phase-LIST-tests.md`](./phase-LIST-tests.md) — each task names
the US-n it satisfies instead of restating them. Sanity checks are the exact commands.

### Task LIST.1 — `extract`: hints walk `items` (0.5h) — US-4
**RED: `extract/schema_test.go`** (new file). `parseHints` descends `obj["items"]` (array
property → its `items` → its `properties`) keying hints `<arrayprop>.<field>`; read
`item_selector` / `dedup_key` into the two scalars; misplaced `item_selector` errors with
`extract: x-magpie.item_selector must sit on the array property at <path>`.
(`extract.SchemaFields` needs nothing — it shipped in Wave 1.1.)
**Sanity:** `go test ./extract/ -run 'Hints' -race`

### Task LIST.2 — shared list-shape predicate + `selector` shape helpers (1h) — US-3
**RED: `extract/schema_test.go` (new file), `selector/list_internal_test.go`, `scrape/validate_test.go`,
`crawl/crawl_list_test.go`, `cli/exitfor_test.go`** (extend). `ListProperty`, `ItemFields`
(`selector/validate.go`; `selector.SchemaFields` already delegates — nothing to do).
`extract.ValidateListShape(sch) error` + `ErrListShape`: bare top-level array → the D1
wrap-it message; >1 array-of-object property → `extract: a list schema may declare one array
of objects (found N)`; a D1-shaped or scalar-only schema → nil. Called from BOTH
`scrape.ValidateOptions` (as `*scrape.OptionsError`) and `crawl.newCrawlContext` (before
`begin()`: no run row, 0 fetches, 0 LLM) — schema nil stays a no-op so crawl/batch's
partial-Options calls keep working. `cli.exitCode` arm `errors.Is(err, extract.ErrListShape)`
→ 2; the README exit-2 row names it.
**Sanity:** `go test ./extract/ ./selector/ ./scrape/ ./crawl/ ./cli/ -run 'List|Validate|ExitCode' -race`

### Task LIST.3 — scoped extraction refactor (1h) — US-5, US-7
**RED first: run the unmodified selector suite, then refactor.** `extractFieldValueIn(scope
*goquery.Selection, …)` holds the body; `ExtractFieldValue` delegates with `doc.Selection`.
Add the scoped rows to `selector/selector_test.go` (nested found, self excluded, `Multiple`
scoped). **Sanity:** `go test ./selector/ -race` (same count, all green)

### Task LIST.4 — `SelectorDoc.Item` + `EngineVersion 3` + literal updates (1h) — US-6
**RED: `selector/doc_v3_test.go`.** `Item *ItemSelector` (`json:"item,omitempty"`);
`EngineVersion: 3`. Flip the 2 → 3 assertions at `crawl/crawl_test.go:1729–1730, 1751–1752`
and `selector/relocate_test.go:60–61, 142–143`; leave the legacy-input literals
(`crawl/crawl_test.go:1822`, `mcp/server_test.go:226`) untouched.
**Sanity:** `go test ./selector/ ./crawl/ -race`

### Task LIST.5 — Fixtures (1.5h) — `TestCatalogFixtures`
1. `testdata/selector/catalog-schema.yaml` — D1 shape, `required: [items]`, item properties
   `title` (string), `price` (number, `x-magpie.coerce: float`), `url` (string) under an
   item-level `required: [title, url]` (binds the LLM validator, D1 — and orders the csv
   columns, US-15); NO `item_selector` (exercises the heuristic). `catalog-schema-hint.yaml`
   adds `item_selector: li.product-card` and `dedup_key: url`.
2. `catalog-A.html` — `ul#products` with 24 × `<li class="product-card" itemprop="itemListElement">`
   holding `<h3 class="product-title">Widget N</h3>`, `<span class="price">NN.99</span>`,
   `<a class="product-link" href="/products/widget-N">/products/widget-N</a>` — the URL is
   the anchor TEXT (v1 is text-only, D5; `href` is never read); prices distinct per card
   (`19.99 + N`); nav/header/footer noise like product-A.
3. `catalog-B.html` — the redesign: wrapper `ul#products` kept, `li.item-tile` (class renamed,
   `itemprop` kept), `h3.tile-name`, `span.cost`, `a.tile-link`; SAME 24 values (anchor text
   included). `ul#products`'s own parent is identical in A and B — the container score's +1
   grandparent term is load-bearing (D7).
4. One item table (N → title/price/url) renders every fixture page: `TestCatalogFixtures`
   regenerates `catalog-A.html` / `catalog-B.html` (cards 1–24) from it under `-update` and
   asserts byte-equality otherwise (testing.md golden discipline — the committed HTML and the
   generated truth cannot drift). Test helper `catalogSamples(t, n)` → n samples from A with
   `Truth: {"items": […×24]}` from that table; multi-page origins serve the committed files as
   page 1 and derive later pages from the same table.
**Sanity:** `go test ./selector/ -run CatalogFixtures`

### Task LIST.6 — `Synthesize` list path (8h) — US-1, US-2
**RED: `selector/synth_list_test.go`.** `synthesizeItems(samples, sch, propose)` per D4 and the
algorithm spec below: hint → validate; else `emitForDoc`-style ancestor candidates, deepest
first, first passing count + scoped per-item agreement wins; scoped item fields with
`need(n)`; misses → `propose` (fields as `items.<f>`, trimmed HTML scoped to the first
container); still missing → left out of `Item.Fields` (warned once). `FieldFPs` and
`ContainerFP` from the first container on the newest sample where the container hits. Put the
list path in `synth_list.go` if `synth.go` would pass ~500 lines.
**Sanity:** `go test ./selector/ -run 'Synth.*List|List.*Synth' -race`

### Task LIST.7 — `Applier.ApplyList` (2h) — US-1, US-7
**RED: `selector/cache_list_test.go`.** `ApplyList` per D6; `Item == nil` →
`(nil, ItemFields(sch))`. **Sanity:** `go test ./selector/ -run ApplyList -race`

### Task LIST.8 — `RelocateItems` + crawl wiring (8h) — US-2, US-17, US-18
**RED: `selector/relocate_list_test.go`, `crawl/crawl_list_test.go`.** `RelocateItems` per D7;
crawl: list branch first in `tryRelocate`; `hasNonCacheable` list-aware; retention rule
(`validRequired` AND ≥1 item); `healField` merges a relocated `Item` into `st.doc` and persists
via the existing `PutSelectors` path. A DECLINED list-doc heal never falls through to the
single-record `Synthesize(…, only)` (its item-field names would land in the top-level `Fields`
map): it runs `synthesizeItems` over ALL retained samples (`only` ignored), replaces
`st.doc.Item` — or clears it when nothing validates — and never touches `st.doc.Fields`; the
page that triggered paid exactly one heal `synth`, later pages run at 0 LLM.
`flushNullRates` also writes `Item.Fields[f].NullRate` (today it walks `st.doc.Fields` only).
**Sanity:**
`go test ./selector/ ./crawl/ -run 'RelocateItems|List|HasNonCacheable' -race`

### Task LIST.9 — Crawl sink: N records, dedup, csv columns (3h) — US-1, US-14, US-15
**RED: `crawl/crawl_list_test.go` (`TestCrawl_ListWarmZeroLLM`,
`TestCrawl_ListCatalogRelocationZeroLLM`, `TestCrawl_ListDedup*`), `crawl/writer_list_test.go`.**
`core.PageResult.Records`; `extractPage` list branch (`ApplyList` → `Records`, `Observe` per
null field, LLM fill per D8); sink per-item `w.write` + `OnRecord` with `PageDone`/`Progress`
once; dedup map (`DedupKey`, 1M cap, `ponytail:`) in `crawl/dedup.go`, the `DedupKey` /
`Duplicates` fields on `crawl/options.go`'s structs; `Result.Duplicates` (CLI:
`duplicates=%d` on the summary line, `cli/crawl.go`); `csvColumns` item columns. **Sanity:**
`go test ./crawl/ ./core/ -run 'List|Writer' -race`

### Task LIST.10 — `fetch`: `paginate`, `scroll-until-stable`, `Pages` (6h) — US-8–US-11
**RED: `fetch/actions_test.go` (table), `fetch/actions_paginate_browser_test.go`
(`//go:build browser`).** `ParseActions`: both verbs, positional validation (`max-pages` and
`max-scrolls` 1–100, else line-numbered error), unknown-verb message lists them;
`FetchWithActions`: the two loops per D9; `PageSnapshot`; `Pages` in order; `HTML`/`URL` = last
snapshot (pin `HTML == Pages[last].HTML`); `Pages` nil when neither verb ran. Static + verb
needs NO new `ValidateOptions` arm — the existing actions arm (`scrape/options.go:181-184`)
already rejects it and US-8 asserts that exact message. The loops + `PageSnapshot` live in
`fetch/paginate.go` (`fetch/actions.go` is at 490 lines; the ~500-line guard is
directory-wide). The `Pages == nil` / `HTML` unchanged pin is browser-tagged only.
**Sanity:** `go test ./fetch/ -race && go test -tags browser ./fetch/ -run 'Paginate|ScrollStable|NoVerb'`

### Task LIST.11 — `scrape`, CLI, MCP surfacing (4h) — US-3, US-7, US-12, US-13
**RED: `scrape/scrape_list_test.go`, `cli/scrape_list_test.go`, `mcp/server_test.go`.**
`scrape.Result.Records/Pages`; `run`: list schema → iterate snapshots → `selectorApply` list
path (cache hit) or LLM `items` → concat → schema-hint dedup; CLI `--action` help gains the
verbs (no existing test asserts that help string — add the first), `extractedOut`/`markdownOut`
gain `records`/`record_count`, jsonl per-item lines (only when `len(res.Records) > 0` — a
scalar schema under `--format jsonl` keeps today's envelope, pinned); MCP `ScrapeOut.records/pages`,
`CrawlOut.Records = res.Records` on a fresh run and `Records: done` on the poll path (its
jsonschema text says both), `CrawlOut.Duplicates` (`omitempty`); `cli/crawl.go` summary gains
`duplicates=%d`. **Sanity:** `go test ./scrape/ ./cli/ ./mcp/ -run 'List|Records|Duplicates' -race`

### Task LIST.12 — `cache inspect|heal`, docs, full gates (1.5h) — US-16
`cli/cache_cmd.go`: inspect prints `item: container=<sel> fields=[…]` per list doc; heal keeps
the D8 retention rule (`validRequiredLocal` + ≥1 item). README "List schemas" (shape, hints,
dedup, limits, non-goals incl. text-only item fields) + the verbs in the actions table + the
exit-2 row naming the list-shape error; `skill/SKILL.md` DSL line;
`spec.md` §4.4 v3 block. **Sanity:** the gate lines below, outputs pasted in the PR description.

---

## Deliverables

```
magpie/
├── extract/schema.go, schema_test.go (NEW)       # items walk; ItemSelector/DedupKey; ValidateListShape + ErrListShape
├── selector/
│   ├── validate.go          # extractFieldValueIn; ListProperty; ItemFields (SchemaFields already delegates)
│   ├── synth.go (+ synth_list.go if size demands)   # synthesizeItems (D4); EngineVersion 3
│   ├── cache.go             # ApplyList (D6)
│   ├── relocate.go          # RelocateItems (D7); enumeration factored out of Relocate
│   ├── list_internal_test.go, doc_v3_test.go, synth_list_test.go, cache_list_test.go, relocate_list_test.go   # NEW
│   └── selector_test.go (+scoped rows), relocate_test.go (EngineVersion literal)   # updated
├── crawl/
│   ├── stages.go            # extractPage list branch (ApplyList, LLM fill)
│   ├── heal.go              # tryRelocate list branch; hasNonCacheable; retention; declined-heal synthesizeItems; item null rates
│   ├── options.go           # DedupKey; Result.Duplicates (struct fields)
│   ├── dedup.go             # NEW: dedup map + 1M cap
│   ├── crawl.go             # sink per-item loop only; newCrawlContext calls extract.ValidateListShape
│   ├── writer.go            # csvColumns item columns
│   ├── crawl_list_test.go, writer_list_test.go   # NEW
│   └── crawl_test.go        # EngineVersion literals
├── core/pipeline.go         # PageResult.Records
├── fetch/
│   ├── actions.go           # ParseActions rows for the two verbs only
│   ├── paginate.go          # NEW: paginate + scroll-until-stable loops; PageSnapshot
│   ├── fetcher.go           # FetchResponse.Pages
│   ├── actions_test.go      # parse table rows
│   └── actions_paginate_browser_test.go   # -tags browser e2e (incl. the no-verb Pages nil / HTML unchanged pin)
├── scrape/options.go        # ValidateOptions calls extract.ValidateListShape; Result.Records/Pages
├── scrape/scrape.go         # snapshot loop
├── scrape/scrape_list_test.go, scrape_test.go (+rows), validate_test.go (+rows)
├── cli/scrape.go            # --action help; records/record_count; jsonl per item (list runs only)
├── cli/shared.go            # extractedOut/markdownOut fields
├── cli/crawl.go             # duplicates=%d on the summary line
├── cli/root.go, exitfor_test.go   # ErrListShape → 2 arm + row
├── cli/cache_cmd.go         # item block (incl. item null rates) in inspect/heal
├── cli/scrape_list_test.go  # NEW (incl. the first --action help assertion); cli/cmd_test.go (+ crawl list-shape exit-2 row)
├── mcp/tools.go             # ScrapeOut.records/pages; CrawlOut.Records = items (fresh run) / pages (poll, documented); CrawlOut.Duplicates
├── mcp/server_test.go       # TestScrapeURL_List; TestCrawlSite_RecordsAreItems; TestCrawlSite_PollRecordsArePages; TestCrawlSite_ListShapeRejected
├── testdata/selector/catalog-schema.yaml, catalog-schema-hint.yaml, catalog-A.html, catalog-B.html   # NEW (HTML = regenerable goldens of the item table)
├── spec.md                  # §4.4 v3 block
├── skill/SKILL.md           # DSL verb line
└── README.md                # list schemas + verbs + exit-2 row
```

---

## Exit Criteria

- [ ] `extract/schema.go` — US-4: nested `items.properties` hints land under `<arrayprop>.<field>`; misplaced `item_selector` errors (`extract/schema_test.go`)
- [ ] `extract/schema.go`, `crawl/crawl.go`, `cli/root.go` — US-3: `ValidateListShape` bare-array / >1-arrays / D1-shaped / scalar-only rows; `crawl.Run` rejects before `begin()` (0 run row, 0 fetches, 0 LLM), CLI `crawl --schema` → exit 2 with the message, MCP `crawl_site` → tool error, 0 LLM calls; `cli.exitCode` arm (`extract/schema_test.go`, `crawl/crawl_list_test.go`, `cli/cmd_test.go`, `mcp/server_test.go`, `cli/exitfor_test.go`)
- [ ] `selector/validate.go` — US-3/US-5: `ListProperty`/`ItemFields` D1 detection; scoped extraction rows green with the pre-refactor suite count unchanged (`selector/list_internal_test.go`, `selector/selector_test.go`)
- [ ] `scrape/options.go` — US-3/US-8: bare top-level array → exact D1 message; >1 arrays → exit 2 (both as `*scrape.OptionsError`, 0 fetches); static + pagination verb → exit 2 on the existing "actions require browser rendering" message; partial-Options calls unaffected (`scrape/validate_test.go`)
- [ ] `selector/synth.go` — US-6: `Item` round-trips; v2 JSON loads with `Item == nil`; non-list docs differ from v2 only in `engine_version` (`selector/doc_v3_test.go`)
- [ ] `testdata/selector/catalog-*` — `TestCatalogFixtures`: catalog-A parses 24 cards; catalog-B values equal A's; both HTML files regenerate byte-identical from the item table under `-update`
- [ ] `selector/synth.go` list path — US-1/US-2: heuristic container by count agreement, hint wins, empty-items skipped, all-empty → nil + warning, bad hint falls through, `propose` 0 on the happy path (`selector/synth_list_test.go`)
- [ ] `selector/cache.go` — US-1/US-7: 24 ordered records; zero containers → all null; >50% rule; `Item == nil` path (`selector/cache_list_test.go`)
- [ ] `selector/relocate.go`, `crawl/heal.go` — US-2/US-17/US-18: A-doc relocates onto B (container + 3 fields, per-item equal); declines on 1 sample / ambiguity / below-threshold; `tryRelocate` list branch; `hasNonCacheable` list-aware; empty-items sample not retained; a declined heal runs `synthesizeItems` over all samples and never merges item-field names into `Fields` (`selector/relocate_list_test.go`, `crawl/crawl_list_test.go`)
- [ ] `crawl/crawl.go`, `crawl/options.go`, `crawl/dedup.go`, `crawl/stages.go`, `crawl/writer.go`, `core/pipeline.go` — US-1/US-2/US-14/US-15: 72 items over 3 pages, second run 0 LLM, redesign healed on a 12-page B phase (`FetchWorkers: 1`) with `synth` 0 and `extract == 10`, dedup 48 unique with `Duplicates == 24` (+ `duplicates=24` on the CLI line, `duplicates: 24` over MCP), key-field variant, csv item columns (`title,url,price`), scalar schema → `Records` nil (`crawl/crawl_list_test.go`, `crawl/writer_list_test.go`)
- [ ] `fetch/actions.go`, `fetch/paginate.go`, `fetch/fetcher.go` — US-8–US-11: parse table incl. bad positional args and the updated unknown-verb message (`fetch/actions_test.go`); 3 snapshots with `HTML` = page 3 = `Pages[2].HTML`, capped run = 2, scroll-until-stable stops, and the no-verb run `Pages` nil + `HTML` byte-equal (`fetch/actions_paginate_browser_test.go`, `-tags browser` — the only honest home: any action bypasses `Deps.Fetcher` through an unexported `scrape` var)
- [ ] `scrape/options.go`, `scrape/scrape.go` — US-7: cache-hit list page → 24 records 0 LLM; 3 snapshots → 72; 3 cumulative scroll snapshots (10/20/30 rows) → 30 after dedup; non-list → `Records` nil, `Pages` 0, envelope bytes unchanged (`scrape/scrape_list_test.go`)
- [ ] `cli/scrape.go`, `cli/shared.go` — US-12: jsonl one line per item (24 on a single page); json `records` (24) + `record_count: 24`; `markdownOut` carries `records` (24) + `record_count: 24`; scalar schema under `--format jsonl` → today's envelope byte-identical; `--action` help names both verbs (`cli/scrape_list_test.go`)
- [ ] `mcp/tools.go` — US-13: `TestScrapeURL_List` → `records` 24 + `pages` 1; `TestCrawlSite_RecordsAreItems` → `records == 72`, `pages_crawled == 3`; `TestCrawlSite_PollRecordsArePages` → the `run_id` poll keeps `records == pages_ok` (`mcp/server_test.go`)
- [ ] `cli/cache_cmd.go` — US-16: inspect prints the item block incl. item-field null rates; heal keeps the retention rule (`cli/cmd_test.go` cache rows)
- [ ] README list-schema section + verbs + exit-2 row; `skill/SKILL.md` DSL line; `spec.md` §4.4 v3 block present
- [ ] `go build ./... && go vet ./... && golangci-lint run ./...` clean; `gofmt -l .` prints nothing; `go test ./...` within ≤ 2 min; touched packages `-race` clean; `go test -tags browser ./fetch/ ./scrape/` green with Chrome

---

## Execution Prompt

Copy everything between the `---` lines into a new pi session (run from `~/Projects/project-magpie/magpie`):

---
You are building Phase LIST of magpie — repeating-list extraction (`items`) and the
`paginate` / `scroll-until-stable` action verbs.

### What This Project Is
magpie (`~/Projects/project-magpie/magpie`, module `github.com/motherlodelab/magpie`, Go 1.26+)
is a Go CLI web scraper: fetch → clean → extract, with a self-healing selector cache.
Read `AGENTS.md`, `.pi/rules/go.md`, and `.pi/rules/testing.md` first — they are binding.
Lazy senior-dev standard: smallest diff that works, no new deps (stdlib + go.mod only —
this phase needs NOTHING new), errors = package-prefixed and wrapped with `%w`, exit codes
decided ONLY in `cli.exitCode`, tests hermetic (httptest, no live network; browser tests gated
`//go:build browser`), touched packages pass `-race`, files under ~500 lines (split the list
path into `synth_list.go` if `synth.go` would grow past that). Mark deliberate shortcuts with a
`ponytail:` comment. No TODO/FIXME.

### Established Facts (verified against core `d6fd67e` — do not re-derive; Wave 1.1 moved the
`scrape`/`crawl` option types into `options.go` files and grew MCP to 15 tools)
- `selector/validate.go`: `SynthSample` :19 (`Truth map[string]any`), `FieldSelector` :27
  (`Type css|jsonld`, `Expr`, `Regex`, `Coerce`, `NullRate`), `SelectorDoc` :36, `SchemaHash`
  :48, `SchemaFields` :60 (a one-line delegate to `extract.SchemaFields` — top-level
  `properties` only), `ExtractFieldValue` :75 (`doc.Find(sel.Expr).First()`; returns `.Text()`;
  `hints.Multiple[field]` → all matches → `[]any`),
  `CanonicalJSON` :135, `FieldAgreement` :145 (both-null counts as a hit).
- `selector/synth.go`: `Synthesize` :24 (css_hint → heuristic → LLM propose; `only
  []string`), `EngineVersion: 2` at :40, `truthNeedle` :180 returns ok=false for non-scalar
  truth so `heuristicField` :204 yields nothing for an array truth — a list schema caches
  NOTHING today (pin with a RED test before touching anything), `need(n)` :195 = n-1 for n≥3
  else n, `emitForDoc` :256 (ancestors up to 4 levels, deepest first), `emitForSel` :283 (id,
  classes minus `layoutClassRe`, `name|itemprop|data-testid|data-test|data-id` attrs,
  `:nth-of-type`), `trimmedHTML` :338.
- `selector/relocate.go`: `ElementFP` :16, `nodeSig` :38, `fingerprintSel` :71,
  `fingerprintNode` :79, weights `fpMaxScore 14.5 / fpThreshold 0.65 / fpMargin 0.08` at
  :109–111, `scoreNode` :134, `Relocate` :199 (declines with <2 fresh samples :238;
  best/second margin; `doc.Find("*")` enumeration).
- `selector/heal.go`: `Healer` :12 (window 50, threshold 0.30, maxRetain 3), `Observe` :38
  (evidence floor `minEvidence = window/5` :52 — a trigger needs 10 observations per field;
  fires at :56), `FullResynth` :67 (≥50% broken — false for a pure list doc, whose `Fields`
  is empty), `Retain` :72, `Samples` :82.
- `selector/cache.go`: `Applier` :14, `Apply` :25 → `(map[string]any, []string)`.
- `extract/schema.go`: `SchemaFields` :47 (the leaf twin), `FieldHints` :18 (`Coerce, CSSHint,
  Regex, JSONLDPath, Trim, Multiple`
  maps keyed by top-level property name — no attribute hint exists), `Schema` :28 (`Raw`, `Validator`, `Hints`),
  `ParseSchema` :79 (refuses external `$ref`), `knownCoerce` :134, `parseHints` :139 (walks
  only `obj["properties"]` :168; key = `TrimPrefix(path, "/properties/")` :145), `Validate` :181.
- `extract/extractor.go`: `ExtractResult` :24 with `Record map[string]any` :25; the repair loop
  validates with `in.Schema.Validate` (:76, :99).
- `crawl/stages.go`: `extractPage` :164 — `selector.NewHealer(50, 0.30, 3)` :184; hasDoc → `selector.NewApplier(st.doc,
  c.opts.Schema).Apply(html, cl.Sidecar)` :215–216 → `st.healer.Observe(f, true)` per null
  :223, `Observe(f, false)` :229 → per-page LLM fill (Purpose "extract") → `healField` on
  triggers; cold domain → `extractOne` Purpose "synth" →
  `st.healer.Retain(selector.SynthSample{…, Truth: res.Record})` :272 →
  `selector.Synthesize(ctx, st.healer.Samples(), c.opts.Schema, c.opts.Propose, nil)` at ≥3
  samples :274 → `c.db.PutSelectors(domain, c.schemaHash, string(raw), doc.SamplesUsed)` :278.
- `crawl/heal.go`: `tryRelocate` :28 (returns early when `len(st.doc.Fingerprints) == 0`;
  calls `selector.Relocate(samples, f, sel, fp, c.opts.Schema)`), `healField` :67,
  `flushNullRates` :129 (walks `st.doc.Fields` only), `hasNonCacheable` :141 (iterates `selector.SchemaFields`),
  `requiredFields` :154, `validRequired` :172.
- `crawl/options.go`: `Options` :27, `OnRecord func(map[string]any)` :80, `Result` :89
  (`Records int`), `ValidateCorpus` :99 (the shared-edge precedent: the CLI edge exits 2,
  `newCrawlContext` returns the same error).
- `crawl/crawl.go`: `Run` :79 → `newCrawlContext` :122 (the pre-I/O validator — nil DB/schema/
  extractor, `ValidateCorpus` :132, proxy, scope — runs before `begin()` opens the run row),
  the sink calls `c.opts.OnRecord(w.record(r))` at :312 after `MarkDone` :309 (writer errors →
  `MarkError` + `cancel()`), `outstanding.Add(-1)` :315 and `doneCount++` :316 once per page
  (the pump exits on `outstanding == 0` :266), `Result{… Records: w.count()}` :361.
- `crawl/writer.go`: json buffers (`ponytail` :22), `newWriter` :109 (creates the `records`
  table for the sqlite format :127), `csvColumns` :152
  (top-level `required` then sorted), `record` :184 (`{url, extracted}` / corpus
  `{url,title,depth,markdown}`), `write` :191 (csv rejects nested maps/slices "flat schemas
  only" :226/:229; sqlite → `db.InsertRecord(run_id, url, json)` :244), `count` :278.
- `core/pipeline.go`: `FetchedPage` :23, `PageResult` :39 (`Record map[string]any`).
- `fetch/actions.go`: `Action{Verb, Sel, Text, Ms}` :21–26, `ActionWaitCap 30000` :30,
  `actionSettle = 500ms` :34, `ParseActions` :44 (verbs click|type|scroll|wait|wait-for|
  screenshot|eval-js; 1-based line numbers in errors), `FetchWithActions` :128,
  `resp.XHR = caps.drain(page)` :162 before `page.Close`. The file is 490 lines; the
  ~500-line hygiene guards are directory-wide (`scrape/options_test.go:13`,
  `crawl/crawl_test.go:1847`).
- `fetch/fetcher.go`: `FetchResponse{URL, FinalURL, StatusCode, HTML, Headers, Proxy, XHR}`.
- `scrape/options.go` (Wave 1.1 moved it out of `scrape.go`): `Options` :24, `Result` :84,
  `OptionsError` :121, `ValidateOptions` :133 (each option adds an arm; the `capture-xhr`
  static rejection is :150; the actions arm :181-184 ALREADY rejects `render=static` for any
  action with "actions require browser rendering"; partial-Options calls from crawl/batch must
  keep working). `scrape/scrape.go`: `fetchURL` :303 forces the browser when
  `render=="browser" || len(Actions)>0 || len(CaptureXHR)>0 || o.SuggestAPI` (:307 — any action
  bypasses `Deps.Fetcher` through the unexported `fetchBrowserChecked` var,
  `scrape/browser.go:56`), `selectorApply` :366, the cache-hit path in `run`
  (`d.DB.GetSelectors` → `selectorApply` → 0 LLM when `len(nulls)==0`). `scrape` imports `crawl`
  (`scrape/scrape.go:18`): `crawl` can never import `scrape`.
- `cli/crawl.go`: the CLI crawl pre-flight passes only `{Browser, Lang}` to
  `scrape.ValidateOptions` (:316), so no schema check reaches crawl from there; `crawl.Run(…)`
  :363; the `--exporter-cmd` tee :357-373; the summary line
  `crawl: run_id=%s pages_ok=%d pages_err=%d records=%d` :389.
- `mcp/tools.go`: `ScrapeOut` :50, `CrawlOut` :155 (`Records` jsonschema :158 says "records
  extracted (pages_ok)"; the `run_id` poll path sets `Records: done` :186, the fresh path
  `Records: res.Records` :245), `handleCrawl` :173 calls `crawl.Run` directly with
  `crawl.Options{SeedURL: in.URL …}` :225; `mcp/server.go` `NewServer` :31 registers 15 tools
  (:33-47; pinned by `TestMCPServer_ToolCount`, `mcp/agent_test.go:188`).
- `cli/root.go`: `exitCode` :110 (`*scrape.OptionsError` → 2 :118; `vertical.ErrNoCatalog` → 3
  :139-142); tests drive it via `executeFor` :39 — cobra prints nothing under
  `SilenceUsage`/`SilenceErrors` (:64-65), `exitFor` :155 prints once.
- `store/sqlite.go`: `selector_cache` table :22 (`engine_version INTEGER NOT NULL DEFAULT 1`
  :27), `GetSelectors` :541, `PutSelectors` :554 (the INSERT hardcodes the column to `1` at
  :557; ON CONFLICT updates only `fields_json`, `samples_used`, `updated_at`).
- Tests to reuse: `selector/selector_test.go` (`cannedPropose` :71, `loadSelectorFixture` :124,
  `mustParseTestSchema` :133, `threeSamples` :142, `captureStderr` :152),
  `selector/relocate_test.go` (`aabbSamples` :24, `synthADoc` :36), `crawl/crawl_test.go`
  (`fakeExtractor` :46 with `count(purpose)`, `mustTestSchema` :106, `openCrawlDB` :115,
  `fixtureHTML` :1607, `relocateSamples` :1618, `runRelocateCrawl` :1662,
  `TestCrawl_HealRelocationZeroLLM` :1719 — the precedent for the relocation test),
  `scrape/scrape_test.go` (`fakeExtractor` :27, `fakeDeps(db, fx, key)` :97,
  `TestRun_CacheHitZeroCalls` :240, `fakeGatedFetcher` :486), `scrape/autobrowser_internal_test.go`
  (where `autoBrowser` is stubbed), `fetch/actions_test.go` (`TestParseActions` :11),
  `fetch/actions_browser_test.go` (browser-tagged rod harness) and `scrape/actions_browser_test.go`
  (`loadMoreOrigin` :21 — a
  `//go:build browser` httptest origin whose button appends rows via JS),
  `mcp/server_test.go` (`callTool(t, cs, name, args, progressToken)` :106),
  `cli/cmd_test.go` (`newTestServer`, `fakeLLM`, `priceSchema`; no test anywhere asserts the
  `--action` help string today).
- EngineVersion assertions that must flip 2 → 3: `crawl/crawl_test.go:1729–1730, 1751–1752`;
  `selector/relocate_test.go:60–61, 142–143`. Leave `crawl/crawl_test.go:1822`
  (`EngineVersion: 2` literal) and `mcp/server_test.go:226` (`engine_version: 1`) untouched —
  they are legacy-input tests; the loader must never branch on the number.
- spec.md §4.4 is at spec.md:276; `cli.exitCode` (cli/root.go:110) is the only exit-code site.

### Your Goal
Implement Tasks LIST.1–LIST.12 from `plan/newPlan/phase-LIST.md` (read it first — the locked
decisions D1–D11 and the fixture plan are there) with the test cases in
`plan/newPlan/phase-LIST-tests.md`. TDD: each task's test file first, watch it fail, then
implement. Do not add dependencies. Do not change single-record behavior (every existing test
stays green except the EngineVersion literals). Do not implement crawl-level `--actions` — that
is F-11's `H1-T05`; leave the seam (`core.FetchedPage.Resp.Pages` → `extractPage` loops
snapshots) as a one-line comment at `extractPage`'s entry.

### Data Model Rules
- Plain structs only; explicit json tags on anything persisted or serialized.
- A list schema is an object with exactly one `type: array` property of objects; a bare
  top-level array is rejected pre-I/O at BOTH edges — `scrape.ValidateOptions` and
  `crawl.newCrawlContext` — by the one predicate `extract.ValidateListShape` (sentinel
  `extract.ErrListShape`, `cli.exitCode` → 2). Item records are item fields only.
- `SelectorDoc.Item *ItemSelector` (`json:"item,omitempty"`); `EngineVersion: 3`.
- `core.PageResult.Records []map[string]any`; `crawl.Options.DedupKey string`;
  `crawl.Result.Duplicates int`.
- `fetch.PageSnapshot{URL string; HTML []byte}`; `FetchResponse.Pages []PageSnapshot`
  (`json:"pages,omitempty"`) — nil unless a pagination verb ran.
- `scrape.Result.Records []map[string]any` (`json:"records,omitempty"`), `Pages int`
  (`json:"pages,omitempty"`) — nil/0 for every non-list run.
- Hint keys for item fields: `<arrayprop>.<field>`; `FieldHints.ItemSelector` / `.DedupKey` scalars.

### Algorithm spec (implement exactly; one-line comments in the file)
parseHints: after walking `properties`, if `obj["type"] == "array"` and `obj["items"]` is an
object, walk it with path `<path>/items`; record `x-magpie.item_selector` / `dedup_key`
strings; `item_selector` on a non-array node → error `extract: x-magpie.item_selector must
sit on the array property at <path>`.
ListProperty: exactly one property with `type == "array"` whose `items` is an object with
`properties` → (name, true); the bare-array and >1 rejections are NOT here.
ValidateListShape (`extract`): top-level `type: array` → the D1 wrap-it message; >1
array-of-object property → `extract: a list schema may declare one array of objects (found
N)`; otherwise nil (scalar-only and D1-shaped alike); every error wraps `ErrListShape`.
`scrape.ValidateOptions` calls it when `o.Schema != nil` and returns `&OptionsError{…}`;
`crawl.newCrawlContext` calls it right after the nil-schema check and returns the error as-is (a corpus crawl carries a nil schema: `ValidateListShape(nil)` returns nil).
synthesizeItems: usable samples = `Truth[name]` is a non-empty `[]any` of `map[string]any`.
Container candidates: hint first; else for each usable sample, for each item-field truth
needle, enumerate ancestor selectors exactly as `emitForDoc` does (≤4 levels up, deepest
first), dedup keeping first occurrence. A candidate passes iff for EVERY usable sample
`len(doc.Find(cand)) == len(items)` AND every item field that will be cached agrees per item.
Pick the first passing candidate. Item fields: candidates from `emitForSel` over the nodes
inside the FIRST container that contain the first item's truth needle; scoped extraction =
`extractFieldValueIn(containers.Eq(i),…)`; field agreement on a sample = for every item i
with non-null truth, `CanonicalJSON(got) == CanonicalJSON(truth[i][f])`; cache when agreeing
samples ≥ need(n). Misses → `propose(ctx, ["items.<f>"…], trimmedHTML scoped to the first
container)`. FieldFPs and ContainerFP from the first container on the newest sample where the
container hits.
ApplyList: containers in document order; one record each; nulls = fields missing in >50% of
items; zero containers → all item fields null; Item nil → (nil, ItemFields).
RelocateItems: ContainerFP = fingerprintNode(first container) with ID="" and Attrs reduced
to the attributes whose value is identical on every container of that sample; fresh
samples = those where the old container selects 0 nodes or a count != truth count; candidate
nodes = scoreNode(n, ContainerFP, "", hints) ≥ 0.65 (no margin — and with an EMPTY field
name, since a hinted one fails the `convertText` term); candidate selectors = emitForSel over candidate nodes,
deduped; a selector survives iff it selects exactly len(truth) nodes on EVERY fresh sample
(≥2); then relocate each item field scoped to the first container (same scoring, threshold
and margin as Relocate, enumeration = container.Find("*")); validate per-item agreement on
every fresh sample; first fully-validating selector wins; otherwise (false).
healField list branch: relocation succeeded → replace `st.doc.Item`, persist, return (no
`synth`). Declined → one `extractOne(…, "synth")` for the heal sample, then
`synthesizeItems(all retained samples, sch, propose)` — `only` is ignored; replace
`st.doc.Item` with the result, or clear it when nothing validates; never write item-field
names into `st.doc.Fields`. `flushNullRates` also sets `Item.Fields[f].NullRate`.
paginate loop: snapshot; if next-sel absent or snapshots == max → stop; click; settle.
scroll-until-stable loop: scroll bottom; settle; stop when len(HTML) and element count are
unchanged. Snapshots always include the page the loop started on; `HTML`/`URL` = last
snapshot; no verb ran → `Pages` nil.

### Per-File Guidance
- `extract/schema.go` — items walk; two scalars; `ValidateListShape` + `ErrListShape`. Nothing else.
- `selector/validate.go` — `extractFieldValueIn` (body moved), `ExtractFieldValue` delegates,
  `ListProperty`, `ItemFields`, the `ItemSelector` type (or put the
  type in synth_list.go). `synth.go`/`synth_list.go` — `EngineVersion: 3`; `synthesizeItems`;
  `propose` field names as `items.<f>`. `cache.go` — `ApplyList`. `relocate.go` — factor the
  `doc.Find("*")` enumeration into a callback shared with `Relocate`; `RelocateItems`.
- `crawl/heal.go` — list branch first in `tryRelocate`; `hasNonCacheable` list-aware;
  retention rule; `healField` merges `Item` (declined → `synthesizeItems`, never `Fields`);
  `flushNullRates` covers item fields. `stages.go` — `extractPage` list branch; LLM fill
  uses `res.Record[name]`; both LLM paths project `Records = res.Record[name]`.
  `crawl.go` — the `ValidateListShape` call in `newCrawlContext`; the sink loop (the
  per-page invariants untouched). `options.go` — `DedupKey`; `Duplicates`. `dedup.go` —
  dedup map + cap. `writer.go` — `csvColumns` item columns. `core/pipeline.go` — `Records`.
- `fetch/actions.go` — the two `ParseActions` verbs only; `fetch/paginate.go` — the loops,
  `PageSnapshot`; `fetch/fetcher.go` — `Pages`.
- `scrape/options.go` — `ValidateOptions` calls `extract.ValidateListShape`; `Result.Records/Pages`.
  `scrape/scrape.go` — the snapshot loop in `run` and in `selectorApply`'s list path;
  schema-hint dedup (mandatory for cumulative scroll snapshots).
- `cli/scrape.go` — `--action` help; jsonl per item (list runs only). `cli/shared.go` — two
  fields on each out struct. `cli/crawl.go` — `duplicates=%d`. `cli/root.go` — the
  `ErrListShape` arm. `cli/cache_cmd.go` — item block incl. item null rates. `mcp/tools.go` —
  `ScrapeOut.records/pages`; `CrawlOut.Records = res.Records` (fresh run) / `done` (poll path,
  jsonschema says so); `CrawlOut.Duplicates`. `spec.md` §4.4, README (incl. the exit-2 row),
  `skill/SKILL.md` — docs.

### Hard Requirements (Exit Criteria)
1. Roadmap done-when: 3-page catalog fixture, all N items on warm cache, 0 LLM calls,
   survives the class-rename redesign via `RelocateItems` — asserted by test (warm phase:
   3 pages; relocation phase: 12 B pages at `FetchWorkers: 1`, `synth` 0, `extract == 10`).
2. Every existing test green except the listed EngineVersion literals; product-A/B/C `Apply`
   outputs byte-identical; non-list `scrape.Run` envelopes byte-identical.
3. Bare top-level array schema and >1 array properties → exit 2 pre-I/O at BOTH edges
   (`scrape` AND `crawl`/MCP `crawl_site`), 0 LLM calls.
4. `paginate`/`scroll-until-stable` → `render=static` exit 2; browser e2e proves 3 snapshots;
   no-verb runs leave `Pages` nil and `HTML` unchanged.
5. `CrawlOut.Records` = items on a fresh run (pages on the `run_id` poll path — documented
   and pinned); `Result.Duplicates` visible (CLI line + MCP field).
6. Gates clean: build/vet/lint/gofmt + full hermetic `go test ./...` in budget + `-race` on
   touched packages + `-tags browser` suite with Chrome.

---

## Readiness Check

- [PASS] All inputs from prior phases are listed and available — the selector engine (`Synthesize`/`Relocate`/`Healer`/`Applier`), crawl stages/sink/writer, `core.PageResult`, `fetch.ParseActions`/`FetchWithActions`, `scrape.ValidateOptions`/`fetchURL`, MCP `ScrapeOut`/`CrawlOut`, and the store's `PutSelectors` were re-verified in-tree at `d6fd67e` with line anchors (Wave 1.1 moves accounted for: `scrape/options.go`, `crawl/options.go`, `extract.SchemaFields`, 15 MCP tools, `executeFor`).
- [PASS] Every sub-task has a clear, testable completion condition — each task is TDD, names the user stories it satisfies in `phase-LIST-tests.md`, and ends in a sanity-check command; Exit Criteria map 1:1 to deliverable files.
- [PASS] Execution prompt is self-contained — (a) established facts with anchors, (b) no new libraries (stdlib + existing goquery), (c) Data Model Rules + an exact algorithm spec including the container-scoring arithmetic, (d) per-file guidance, (e) hard requirements restated.
- [PASS] Heavy external dependency strategy — none: no new deps; the only optional external is Chrome for the `-tags browser` suite (existing gated-suite convention).
- [PASS] Known ceilings stated, not hidden — a redesign that renames every class, drops shared attributes and changes the wrapper declines relocation (0.62 < 0.65) and pays for LLM re-synthesis, fail-visible; the healer's evidence floor (`window/5` = 10 pages) means the relocation proof needs a 12-page B phase — a 3-page one can never fire a heal; fixed 500 ms settle inside the pagination loop until F-12's `wait-idle`.
- [note] Operator decisions (a)–(e) from the acceptance review are made and recorded under *Acceptance amendments* below; nothing blocks building (branch + commit are local, the public PR/merge/tag follows the standard cross-repo path). Crawl-level pagination lands in `H1-T05` (F-11) under the D10 integration contract.

## Acceptance amendments (2026-12-26)

Applied after the G1 spec-acceptance review against tree `d6fd67e`. Numbers cite the review's notes; letters are the operator's decisions.

1. **Relocation proof runs a 12-page B phase** (`FetchWorkers: 1`, like `TestCrawl_HealRelocationZeroLLM`): the healer's evidence floor is `window/5` = 10 observations per field, so a 3-page B phase could never fire a heal and `synth == 0` was vacuous — decision (b), note 1. Pass condition gains the `extract == 10` trigger-fired guard; 72 records / 3 pages stays with US-1.
2. **v1 stays text-only**: the fixtures carry each URL as the anchor's text and attribute (`href`) extraction is a Non-goal — decision (a), note 2.
3. **List-shape rejection reaches crawl**: one predicate, `extract.ValidateListShape` + `ErrListShape`, called from BOTH `scrape.ValidateOptions` and `crawl.newCrawlContext` (a leaf in `extract`, because `crawl` cannot import `scrape`), plus the `cli.exitCode` arm, the README exit-2 row and CLI/MCP rejection rows with a 0-LLM guard — decision (d), note 3. D1's message is therefore `extract:`-prefixed (`scrape` adds its usual prefix); "never in `selector`" still holds.
4. **A declined list-doc heal is specified**: `synthesizeItems` over all retained samples, `Item` replaced or cleared, item-field names never merged into `Fields`; one heal `synth`, then 0 LLM — note 4.
5. **Stale anchors refreshed at `d6fd67e`**: `scrape/options.go` and `crawl/options.go` carry the option types (Deliverables, Exit Criteria, Per-File Guidance, Established Facts); the `SchemaFields` items struck from LIST.1/LIST.2 (shipped in Wave 1.1); 15 MCP tools; `cli.exitCode` at `cli/root.go:110`, tests drive `executeFor` under `SilenceErrors`; `fetchURL` also forces the browser on `SuggestAPI` — note 5. Cosmetic line anchors refreshed from the review's Q1 table (`core/pipeline.go`'s were already exact).
6. **US-11's "hermetic" `TestFetch_NoPaginationPagesNil` deleted**: any action bypasses `Deps.Fetcher` via an unexported `scrape` var, so the test cannot exist outside `scrape` and would be vacuous inside it; `TestRod_NoVerbHTMLUnchanged` (browser tag) carries both assertions — note 6.
7. **US-12 numbers and the non-existent "Records (N)" literal fixed**: a single-URL scrape is 24 records; `markdownOut` carries `records` (24) + `record_count: 24`; jsonl is 24 lines — note 7.
8. **US-14 arithmetic fixed**: 72 items with page 2 repeating page 1 = 48 unique lines, `Duplicates == 24` — note 8.
9. **US-15's `title,url,price` header made reachable**: the catalog schema gains an item-level `required: [title, url]` — note 9.
10. **D9/LIST.10 "new `ValidateOptions` arms" replaced with "none needed"**: `scrape/options.go:181-184` already rejects `render=static` for any action; US-8 now asserts that exact message (it passed vacuously on the unknown-verb error) — note 10.
11. **D8 sink invariants stated** (`outstanding.Add(-1)`, `doneCount++`, `MarkDone`/`MarkError` once per page; both LLM paths project `Records = res.Record[arrayprop]`; the exporter tee receives items) — note 11.
12. **`Duplicates` made visible**: `duplicates=%d` on the CLI summary line, `CrawlOut.Duplicates` (`omitempty`) — note 12.
13. **MCP `run_id` poll path keeps `records` = pages** — decision (e), note 13: one D10 sentence, the jsonschema text fixed, `TestCrawlSite_PollRecordsArePages` pins it. No store change.
14. **jsonl scoped to `len(res.Records) > 0`** with a CLI byte-identity pin for scalar schemas (`--format jsonl` is accepted-but-ignored today) — note 14.
15. **Hygiene headroom**: Deliverables name `fetch/paginate.go` and `crawl/dedup.go`; the ~500-line guards are directory-wide — note 15.
16. **Item-field null rates persist**: `flushNullRates` also writes `Item.Fields[f].NullRate` (LIST.8, D11) — note 16.
17. **One source of truth for the fixtures**: `TestCatalogFixtures` regenerates the HTML under `-update` and asserts byte-equality otherwise; multi-page origins serve the committed files — note 17.
18. **D7 scoring precision**: the container is scored with an EMPTY field name; the fixtures pin `ul#products`'s parent identical in A and B — note 18.
19. **Cumulative `scroll-until-stable` snapshots**: D10 makes dedup mandatory on that path; a scrape-level scroll row and the `HTML == Pages[last].HTML` pin added — note 19.
20. **D9's positional `[max-pages]` is the contract**: the roadmap's H1-T06 wording is amended to match (decision (c)), so the spec no longer calls itself a deviation.
