# Phase API — Local REST API daemon + OpenAPI 3.1 + Firecrawl v2 compat + Async Job Registry (F-16)

> Task-log path `plan/phase-API.md`; lives beside AA/BB/CC in newPlan/, the current planning round.

**Duration:** ~2 weeks (~60h; roadmap effort `L`)
**Depends on:** H1-T03 (`F-05` `scrape.Probe`), H1-T05 (`F-11` crawl/batch parity), H1-T07 (`F-12` `press` + warm browser in long-lived `serve`), H1-T02 (`F-09` `crawl.Options.Seeds`), H1-T04 (`F-06` `--schema <name>`) — all in Waves 1.1–1.2, before this phase. The roadmap keeps T09 behind T05 and T07, but only **H1-T05's `crawl.Options.Actions`** is a hard dependency (one field: `actions?[]` on `/api/v1/crawl`); H1-T07 is latency-only (`press` is a `warning` until it lands — D8 — and the warm browser is a latency property). T02/T03/T04 landed in Wave 1.1.
**Blocks:** H1-T11 (Core `v0.3.0`), H3 `F-18` SDKs, `F-30` GitHub Action, async MCP `crawl_site`.
**Risk Level:** MEDIUM — additive flag, but a second long-lived goroutine owner in `serve`, the exit-code switch moves (pinned by tests), and an external contract (Firecrawl v2) is pinned — vendored, never remembered.
**Stack:** go (per AGENTS.md — `run-phase` hard-blocks on this stack; execute manually via the Execution Prompt)

---

## Objective

`magpie serve` speaks MCP only; Python/TS apps, n8n, LangChain, Airflow and CI cannot call magpie over HTTP/JSON. Three gaps close here with **zero new Go dependencies**:

1. **Native REST** — `serve --api` mounts `/api/v1/*` beside `/mcp` on the same loopback listener under the H0 Bearer/Origin guards, with a generated OpenAPI 3.1 document at `/openapi.json`.
2. **Async jobs** — `/crawl` and `/research` run in a bounded, SQLite-persisted, restart-safe registry: poll at `/runs/{id}`, stream over SSE, fetch records afterwards. The same registry lifts MCP `crawl_site` (`async: true`).
3. **Firecrawl v2 drop-in** — `--compat firecrawl` mounts `/v2/scrape`, `/v2/crawl[/{id}]`, `/v2/map`, `/v2/search` with Firecrawl's v2 shapes: an existing SDK changes one URL and runs locally, no per-page billing.

## Verified ground truth & corrections (read before building)

Checked against core `master` @ `d6fd67e` (`v0.3.0-rc.1`, Wave 1.1 merged) or the named upstream source this session; **re-anchored at `795c6c8` (Wave 1.2 merged) — see the Wave 1.3 amendments A3 below.** Anything not listed: re-verify with `grep -n` before citing or coding against it.

| # | Claim | Verified truth | Impact |
| :-- | :-- | :-- | :-- |
| **V16** | `--compat firecrawl` mounts `/v1/scrape\|crawl\|map\|search` | Firecrawl docs (`api-reference/introduction.mdx`, `authentication.mdx`): v1 and `/extract` deprecated; legacy `/v1/scrape` and `/v1/search` removed for keyless/free plans 2026-12-10 and **permanently removed 2026-12-17 15:00 UTC**. Live API is v2: `POST /v2/scrape`; `POST /v2/crawl` → `{success:true, id, url:"/v2/crawl/<id>"}`; `GET /v2/crawl/{id}` (`status` ∈ scraping\|completed\|failed\|cancelled; `total`, `completed`, `creditsUsed`, `createdAt`, `completedAt`, `duration`, `expiresAt`, `next`, `data[]`); `POST /v2/map` (`{url, search?, limit?=100, sitemap?: include\|skip\|only, includeSubdomains?=true}`); `POST /v2/search` (`{success, data:{web:[{url,title,markdown?}], images?, news?}, id?, creditsUsed?}`). Auth `Authorization: Bearer <key>`; empty `Bearer` → 401. | Target is **v2**; `/v1/*` is NOT mounted (D8). Every field not named here: "confirm against the vendored `v2-openapi.json`". |
| **V17** | MCP `crawl_site` is synchronous-only | `handleCrawl` (`mcp/tools.go:219`): `RunID != ""` → `GetRun`+`CrawlStats` poll (`:223`); fresh crawl blocks with `Format:"jsonl", Out: os.DevNull` (`:289`) — records discarded; `CrawlOut.Records` = pages. | Async = start-and-return; poll path byte-identical. API `records` = honest item count (D5). (After H1-T06 the fresh path's `CrawlOut.Records` is the ITEM count while the poll path keeps pages — phase-LIST D10; the API's `RunStats.records` is always the `OnRecord` count.) |
| **V18** | Exit codes decided in `cli.exitCode` | True (`cli/root.go:113`; the switch runs to `:154` and gained `vertical.ErrNoCatalog` → 3 at `:142`), but cannot move to `core/`: `core` imports only `clean`+`fetch`, `crawl` imports `core` (cycle). `scrape` already imports `crawl`, `extract`, `fetch`, `clean`, `store`, `vertical`. | Home = `scrape/exitcode.go`; `cli.exitCode` keeps CLI-only arms (`*cmdError`, `config.ErrInvalid` — `scrape` must not import `config` (go-keyring closure); config errors never cross HTTP) and delegates. |
| **V19** | OpenAPI generation needs a schema library | Direct requires already cover it: `jsonschema.For[T](*ForOptions)` (`google/jsonschema-go v0.4.3`, `jsonschema/infer.go:83`; `mcp/coerce.go:231` drives `ForType`); `santhosh-tekuri/jsonschema/v6 v6.0.3` embeds every metaschema (`loader.go:78`, `metaschemas/draft/2020-12/`) and resolves the 2020-12 URL in-process (`draft.go:150`). **But** `extract.ParseSchema`'s `noExternalRefs` refuses every `$ref`, and a compiler given an HTTP `URLLoader` via `UseLoader` would dial out for unknown URLs. A bare `jsonschema.NewCompiler()` sets no `URLLoader` (`compiler.go:21`; only `UseLoader` `:137` does): metaschema URLs resolve from the embedded FS (`loader.go:115`), any other `$ref` fails `no URLLoader set` (`loader.go:155`) — never a dial. | Contract test (c) uses a bare `jsonschema.NewCompiler()` and first asserts zero `$ref` outside `#/` (readable failure; the compile would refuse it anyway). |
| **V20** | Crawl records are retrievable | `records` DDL lives lazily in `crawl/writer.go:150` (sqlite format only); `store` exposes only `InsertRecord` (`store/sqlite.go:758`). `crawl.ValidateCorpus` (`crawl/options.go:134`) forces `jsonl` for corpus crawls; `crawl.Run` requires `Schema` or `Corpus` (`crawl/crawl.go:134`). | DDL moves into the store init + `ListRecords`/`CountRecords`. Corpus crawls (no schema — Firecrawl's default) persist through `OnRecord`, not the writer (D5). |
| **V21** | Mount REST beside `/mcp` | `newServeHTTPHandler` (`cli/serve.go:264`): `GET /healthz` (`:285`), `/mcp` (`:290`), `/` alias (`:291`); MCP wrapped by Bearer (`:278`) + `originGuard` (`:282`). | Go 1.22 patterns: `/api/v1/`, `/v2/` win over `/`; `/` registered last. One `guard(next)` (D2). |
| **V22** | Unknown job id → 404 | `GetRun` on unknown id returns a plain `fmt.Errorf` (`store/sqlite.go:393-399`), no sentinel. | `store.ErrNoJob`; `GetJob` wraps `sql.ErrNoRows`. |
| **V23** | Research rides the registry | `research.Run(ctx, scrape.Deps, Job)` (`research/run.go:198`); `research.Options` has json tags (`research/research.go:24`); `research.Event` none (`run.go:114`). | Request embeds `research.Options`; SSE events via an API DTO. |
| **V24** | Firecrawl `metadata.title` · `timeout` | `clean.Metadata` (`clean/metadata.go:13`) has no title (it is `CleanedPage.Title`). `scrape.Options` has no `Timeout`. | Compat metadata = `CleanedPage.Metadata` + `title`; `timeout` needs additive `scrape.Options.Timeout` (API.5). |

## What Success Looks Like

1. `go test -race ./api/ ./jobs/ ./store/ ./cli/ ./mcp/` green with the new tests; `go build ./... && go vet ./... && golangci-lint run ./... && gofmt -l .` clean; `CGO_ENABLED=0 go build ./...` clean; full `go test ./...` within the ≤ 2 min budget; no test touches the network.
2. `go test ./api/ -run OpenAPI` — (a) `openapi == "3.1.0"`, (b) route table ⇔ `paths` both directions, (c) every `components.schemas.*` validates against the embedded 2020-12 metaschema offline, (d) every route's live response validates against its declared schema.
3. `go test ./api/ -run Compat` — every compat response validates against the vendored Firecrawl v2 spec; `POST /v1/scrape` is never served by the API — the `/` MCP alias answers it (405/415/400), never the API envelope.
4. Async on `httptest`: `POST /api/v1/crawl` → `202 {id, run_id, status:"queued", status_url, events_url, records_url}` in < 100 ms; `GET /runs/{id}` walks `queued → running → completed`; `/records` pages every item; `DELETE` on running → cancelled, terminal → `409`, unknown → `404`.
5. SSE: a subscriber that never reads cannot slow the crawl (bounded duration, `dropped ≥ 1` on its next event); `done`/`error` replay for finished jobs; `: ping` every 15 s.
6. Restart safety: a `running` row from a killed process reads `interrupted` after `jobs.Open`; `crawl --resume <run_id>` still completes.
7. No `--api`: `cli/serve_test.go` unchanged, and paths outside the API mounts keep the H0 behaviour — `/api/v1/scrape` is answered by the `/` MCP alias (405/415/400), never the API envelope. With `--api`: the 401/200/403 matrix holds on `/api/v1/*` and `/v2/*`; a non-loopback `Host` → 403 on every API path (DNS-rebinding guard); `/healthz` and `/openapi.json` answer without a token.
8. MCP: `crawl_site {async:true}` returns `{run_id, status:"queued"}` at once; polling that `run_id` unchanged; `tools/list` still **15**; nil registry → clear error.
9. Operator live smoke (PR): Firecrawl **Python** and **JS** SDKs pointed at `http://127.0.0.1:8080` complete scrape, crawl (+status), map, search — SDK versions and the `api_url` option names recorded, confirmed against each SDK's docs at build time.
10. README gains a "REST API" section; `spec.md` "Local HTTP API"; `skill/SKILL.md:74,:111` and `README.md:727,:1024` (at `795c6c8`) stop saying `crawl_site` is synchronous-only.

**Good:** "`POST /api/v1/crawl {url, max_pages:200, schema_name:\"product\"}` → 202; `/runs/{id}/events` yields `progress`… then `done {pages_ok:200, records:4310}`; `/records?limit=1000` pages 4 310 rows; Python `FirecrawlApp(api_url=\"http://127.0.0.1:8080\").crawl(url)` polls `GET /v2/crawl/{id}` to `completed`"
**Bad:** "the REST API works"

---

## Architecture / Key Design Decisions

```
cli/serve.go — one listener, one http.Server (ReadHeaderTimeout 10s, graceful Shutdown)
  --transport http ─► mux ├─ GET /healthz        (no auth, Host-checked, "ok")      ← existing
  --api                ├─ GET /openapi.json    (no auth, Host-checked; built at init from the route table)
  --compat firecrawl   ├─ /mcp, /            ─┐
  --max-jobs N         ├─ /api/v1/*  (api)    ├─ guard(next): Bearer (constant-time, AllowMissingExpiration) + originGuard + Host check
                       └─ /v2/*      (compat)  ┘   ← one refactor of newServeHTTPHandler
jobs.Registry ◄── api (async crawl/research), mcp (crawl_site async) ──► store/jobs.go, store/records.go
   errgroup + semaphore(maxConcurrent) + cancels[]               run_history/crawl_state unchanged; records
```

### Decisions (locked)

- **D1 — layout** (surfaces import inward; nothing imports `mcp`). New `api/` = REST surface, imported only by `cli/serve.go`. New `jobs/` = Job Registry (orchestration owning goroutines; imports `store`; imported by **both** `api` and `mcp`). New `store/jobs.go` = additive `CREATE TABLE IF NOT EXISTS jobs(id TEXT PRIMARY KEY, kind TEXT NOT NULL, status TEXT NOT NULL CHECK(status IN ('queued','running','completed','failed','cancelled','interrupted')), request_json TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', result_json TEXT, error TEXT, cancel_requested INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL, started_at TEXT, finished_at TEXT)` + `idx_jobs_status` in the existing schema init. `api` owns its **own** DTOs (plain, json + `jsonschema:"…"` tags); decoding strict (`DisallowUnknownFields`) on `/api/v1`, lenient on `/v2` (Postel). Reusing `mcp`'s `*In` types is **forbidden** — their `FlexInt`/`FlexBool`/`StringList` agent-widening has a different intent.
- **D2 — flags and guard.** `--api` mounts `/api/v1/*` and requires the HTTP transport: with `--transport stdio` (the default resolves to stdio) it is `fail(2, "serve: --api requires --transport http")`, pre-I/O. `--compat <string>` (`""|firecrawl`, else exit 2 pre-I/O; requires `--api`, else exit 2 pre-I/O) adds `/v2/*`; `--max-jobs` (default 2). Refactor `newServeHTTPHandler` into `newGuard(token, allowOrigins) func(http.Handler) http.Handler` (`auth.RequireBearerToken`, `subtle.ConstantTimeCompare`, `AllowMissingExpiration: true` + `originGuard`) wrapping `/mcp`, `/`, `/api/v1/`, `/v2/`. **Host check:** the SDK's DNS-rebinding protection (a loopback listener refuses a non-loopback `Host`, 403) lives inside the `/mcp` handler only — `cli/serve.go` never inspects `r.Host` — and `originGuard` fires only when `Origin` is present, which a rebinding page's tokenless GETs do not carry. So `newGuard` applies the same rule (`isLoopbackHost`, `cli/serve.go:202`) to `/api/v1/*` and `/v2/*`, and the bare `/healthz` + `GET /openapi.json` handlers get the same Host check. Exactly like the SDK it fires only for connections whose local address is loopback (`http.LocalAddrContextKey`), so a token-protected non-loopback bind keeps serving its LAN `Host`s; the port is stripped first (`isLoopbackHost("127.0.0.1:8080")` is false — `cli/serve.go:202-213`). Those two stay unauthenticated — accepted, also on a token-required bind: surface-only disclosure (route and schema shapes, no data, no secret). The `/` MCP alias stays (MCP clients POST to `/`): paths outside the API mounts keep the H0 behaviour, i.e. the alias answers 405/415/400 — never the API envelope. The registry opens in `runServe` after `store.Open` (`cli/serve.go:121`) for both transports, and `runServe` calls `reg.Close(ctx)` on every return path, after the server returns and before the deferred `db.Close()` (`cli/serve.go:125`) — no job goroutine outlives the store.
- **D3 — native routes** (under `/api/v1`): `POST /scrape` (sync) · `POST /crawl` (async → 202; `"wait":true` → 200) · `GET /runs/{id}` · `DELETE /runs/{id}` · `GET /runs/{id}/events` (SSE) · `GET /runs/{id}/records?offset&limit` · `POST /batch` · `POST /map` · `POST /probe` (H1-T03) · `POST /search` · `POST /extract` (no fetch) · `POST /diff` · `POST /research` (async); plus `GET /openapi.json`, `GET /healthz`.
- **D4 — one error envelope, one exit-code home.** Non-2xx bodies: `{ "error": { "code": "<slug>", "message": "<verbatim pipeline error>", "exit_code": N } }`, `exit_code` = what `cli.exitCode` returns. The switch moves to `scrape/exitcode.go` `ExitCode(err) int`; `cli.exitCode` keeps `*cmdError` → its code and `config.ErrInvalid` → 2, then delegates. Duplicating the table in `api` is **forbidden**. Slugs are a closed set, pinned by test. HTTP by class:

| Source | HTTP | slug |
| :-- | :-- | :-- |
| 2 (`OptionsError`, `ErrBadScope`, `ErrProxyConfig`, `ErrURLMismatch`, `ErrPrivateAddress`, `extract.ErrListShape` — the last arrives with H1-T06) · decode failure · body > 4 MiB | 400 | `validation` · `bad_request` |
| 5 `ErrRobotsBlocked` · 6 `ErrCostCeiling` · 7 `ErrMissingKey`/OAuth · 8 `ChallengeError`/`ErrQuality` | 403 · 402 · 412 · 422 | `robots_blocked` · `cost_ceiling` · `missing_key` · `challenge`/`quality` |
| 3 `ErrSitemapOnlyEmpty` · `vertical.ErrNoCatalog` (the latter is `shopify`-only — unreachable over HTTP, listed because `scrape.ExitCode` carries it) | 200 | — (an empty crawl is data) |
| `context.DeadlineExceeded` / `net.Error.Timeout()` | 504 | `timeout` (exit 1) |
| anything else · unknown id · cancel of terminal job · guard | 500 · 404 · 409 · 401/403 | `internal` · `not_found` · `conflict` · — |

- **D5 — registry.** `jobs.Registry{db, maxConcurrent, sem chan struct{}, mu, cancels map[string]context.CancelFunc, g *errgroup.Group}`. `Open(db, max)` marks stale `queued|running` rows `interrupted` (resume via `crawl --resume` is the user's path). `Submit(ctx, kind, request any, run func(ctx, jobID) (any, error)) (jobs.Job, error)`: inserts `queued` on the request ctx, then runs under the registry's base context (from serve's signal ctx — a returned 202 must not cancel the job): slot → `running`+`started_at` → `run` → `completed`(+`result_json`) or `failed`(+`error` verbatim); `cancelled` only when `run` returned a ctx error after a cancel request. The goroutine handed to `g.Go` ALWAYS returns nil — job errors are persisted (`failed` + `error`), never returned to the `errgroup`, whose shared context the first failing job would otherwise cancel, killing every sibling. `Get`, `List(limit)`, `Cancel` (queued → `cancelled` at once, skipped at the slot; running → cancel fn; terminal → `ErrFinished` → 409), `Close(ctx)` cancels all and waits. `max <= 0` → 2. **Persistence:** schema crawl → `crawl.Run` with `Format:"sqlite"` (writer → `records`); corpus crawl → `Corpus:true, Format:"jsonl", Out:os.DevNull` (`ValidateCorpus`, V20) + persist each `{url,title,depth,markdown}` through `OnRecord` → `store.InsertRecord`. `OnRecord` increments an `atomic.Int64` (honest item count); `Progress` feeds SSE.
- **D6 — SSE.** `text/event-stream`, `Cache-Control: no-cache`, `X-Accel-Buffering: no`. Events: `progress {done}` (no total — the MCP rule), `record {url, extracted}`, `done {run_id, pages_ok, pages_err, records}`, `error {message, exit_code}`, `research_event {stage, detail, url, issue, session, spent_usd, cap_usd, facts, usable}`. Per-job ring of 256; each subscriber owns a 256-buffered channel — a full channel is a non-blocking skip incrementing `dropped`, reported on the next delivered event. The crawl is **never** blocked by a reader. `: ping` every 15 s (ticker owned by the handler goroutine, selected against ctx). Ends on terminal status; a late subscriber gets the persisted `done`/`error` then EOF; `record` is best-effort after reconnect (clients re-fetch `/records`).
- **D7 — OpenAPI 3.1.** Built at init from the typed route table the mux mounts from: each route carries `typed[Req, Resp]`; `buildOpenAPI(table)` → `jsonschema.For[T](&jsonschema.ForOptions{})` → `components.schemas.<GoTypeName>` + `paths[path][method]` (2020-12 `$ref`s, error envelope component); `servers: [{url:"http://127.0.0.1:8080"}]`; `info.version` via `Deps` (never import `cli`). Golden `api/testdata/openapi.json` (`go test ./api/ -update`, hunk-reviewed — a golden change is a contract change). Contract tests: (a) `3.1.0`; (b) route table ⇔ `paths` both ways; (c) zero `$ref` outside `#/`, then every `components.schemas.*` validates against the 2020-12 metaschema via a fresh `jsonschema.NewCompiler()`; (d) each route's live `httptest` response validates against its declared schema, each request schema accepts the handler's own example — the `/api/v1/scrape` fixture page carries JSON-LD so `structured_data` is non-empty (an `any` that is always nil would validate vacuously). The mux is assembled in **one** function from the table — an undocumented route cannot exist.
- **D8 — Firecrawl v2 compat.** Mounts `POST /v2/scrape`, `POST /v2/crawl`, `GET /v2/crawl/{id}`, `DELETE /v2/crawl/{id}` (cancel — **confirm verb/path against the vendored spec**), `POST /v2/map`, `POST /v2/search`. Mapping below; unsupported options are **never silent** — `warning` lists every ignored key. Vendor the published spec as `api/testdata/firecrawl-v2-openapi.json` (source `github.com/firecrawl/firecrawl-docs` `api-reference/v2-openapi.json`, commit SHA + license in `testdata/README.md`); compat tests validate every response against it. `/v1/*` NOT mounted.
- **D9 — MCP async.** `CrawlIn.Async *FlexBool` → `jobs.Submit`, return `{run_id, status:"queued", note}`; the `run_id` poll path unchanged. `mcp.Deps.Jobs *jobs.Registry` (nil → async rejected with a clear error). One helper, `runCrawlSite`, serves sync and async; its two branches differ only in persistence — the async branch follows the D5 rule (schema crawl → `Format:"sqlite"`, so `/runs/{id}/records` is populated for MCP-started jobs too), the sync branch keeps today's `Format:"jsonl", Out: os.DevNull`. `mcp` cannot import `api`, so `api`'s `runCrawlJob` and `mcp`'s async branch are the two `crawl.Options` builders, bound to the one rule by a test each. Docs: `mcp/server.go`'s `crawl_site` description (`:34`; the "fifteen tools" comment at `:27` is unchanged), `skill/SKILL.md:74`, `:111`, `README.md:727` and `:1024` (at `795c6c8`).

### Route table

| Method | Path | Request (json) | Response |
| :-- | :-- | :-- | :-- |
| POST | `/api/v1/scrape` | `url`, `schema?` (inline) or `schema_name?` (H1-T04), `render?`, `page_format?`, `vertical?`, `actions?[]`, `lang?`, `headers?[]`, `cookies?`, `browser?`, `profile?`, `capture_xhr?[]`, `suggest_api?` (H1-T01), `cdp_url?`, `proxy?`, `timeout_ms?` | `ScrapeResponse` — the api-owned DTO mirroring `scrape.Result`'s json tags, with `structured_data any` (`json.RawMessage` infers as a nullable array of 0–255 integers) and `from_cache`/`usage` omitempty (present exactly when the CLI prints them) |
| POST | `/api/v1/crawl` | `url` xor `seeds[]` (H1-T02), `max_pages?` (50), `max_depth?`, `same_host?`, `path_prefix?`, `include?[]`, `exclude?[]`, `allow_subdomains?`, `no_sitemap?`, `sitemap_only?`, `auto_throttle?`, `browser?`, `schema?`/`schema_name?`, `actions?[]` (H1-T05), `wait?` | `202 JobAccepted {id, run_id, status, status_url, events_url, records_url}`; `wait:true` → `200 Job`; no schema → corpus crawl |
| GET | `/api/v1/runs/{id}` | — | `Job {id, kind, status, cancel_requested, created_at, started_at, finished_at, run_id, run?: RunStats, result?, error?}`; `RunStats = {pages_ok, pages_err, pending, inflight, records, status, usage}` |
| DELETE | `/api/v1/runs/{id}` | — | `202 Job` (409 terminal · 404 unknown) |
| GET | `/api/v1/runs/{id}/events` | — | SSE (D6) |
| GET | `/api/v1/runs/{id}/records?offset&limit` | — | `{run_id, offset, limit, total, records:[{url, record, ts}]}` (`limit` ≤ 1000) |
| POST | `/api/v1/batch` | `urls[]`, `concurrency?`, `render?`, `profile?`, `browser?`, `cookies?`, `lang?`, `include?[]`, `exclude?[]` | `{results: scrape.BatchItem[]}` — bounded by `MaxBatchURLs` (100, `scrape/batch.go:15`) |
| POST | `/api/v1/map` | `site` | `{site, urls[], truncated}` |
| POST | `/api/v1/probe` | `url` | `scrape.ProbeReport` (H1-T03) |
| POST | `/api/v1/search` | `query`, `provider?`, `limit?`, `scrape_top?` | `{hits: scrape.SearchRecord[]}` |
| POST | `/api/v1/extract` | `content`, `content_type: html\|markdown`, `schema?`/`prompt?`, `provider?`, `model?` | `{extracted or answer, usage, provider, model}` — no fetch, mirrors `cli/extract.go`, body cap 4 MiB |
| POST | `/api/v1/diff` | `url`, `previous_snapshot` | `{url, diff, changed}` |
| POST | `/api/v1/research` | `question`, `options: research.Options` | `202 JobAccepted`; result = `research.Report` (≤ 4 MiB in `result_json`, `ponytail:` larger → `run_id` only) |
| GET | `/openapi.json` · `/healthz` | — | OpenAPI 3.1 · `ok` (unauthenticated) |

### Firecrawl v2 compat mapping

Request (unmarked = **confirm against the vendored `v2-openapi.json`**):

| v2 field | magpie mapping |
| :-- | :-- |
| `url` | target URL |
| `formats[]` (verified): `markdown` · `html` · `rawHtml` · `screenshot` · `json` · `links`/`summary`/`audio`/`video`/`changeTracking` | `Result.Markdown` · `clean.Render(cleaned,"html")` · page-format `raw` · screenshot (base64) · schema extraction into `data.json` (`jsonOptions.prompt` → `warning`) · unsupported → `warning` |
| `onlyMainContent` (verified, default `true`) | cannot be honored (CLI `--only-main-content` is a documented no-op: trafilatura is main-content-only): `false` → `warning` |
| `onlyCleanContent` (verified, beta LLM pass) | unsupported → `warning` |
| `includeTags` / `excludeTags` (verified; CSS on the original DOM) | `clean.Scope.Include` / `Exclude` |
| `waitFor` · `timeout` | prepended `wait <ms>` · `scrape.Options.Timeout` (≤ 120 s) |
| `actions[]` (field names **confirm**): `click{selector}` · `wait{milliseconds}` · `scroll{direction}` · `write{selector,text}` · `screenshot` · `executeJavascript{script}` · `press` | `click <sel>` · `wait <ms>` · `scroll top\|bottom` · `type <sel> <text>` · `screenshot <tmpfile>` → `data.actions.screenshots` · `eval-js <script>` · unsupported until H1-T07 → `warning` |
| `maxAge`, `location`, `proxy`, `skipTlsVerification`, `mobile`, `pageIndex`, `fullPage`, `parsers`, `pdfOptions`, unknown keys | unsupported → `warning` names each |

Response (verified shapes):

| v2 response | emitted as |
| :-- | :-- |
| `POST /v2/scrape` → `{success:true, data:{markdown?, html?, rawHtml?, screenshot?, json?, metadata:{title, description, language, keywords?, ogTitle?, ogUrl?, sourceURL, statusCode, contentType}, warning?}}` | `metadata` = `CleanedPage.Metadata` + `title` (V24), `sourceURL`=`final_url`, `statusCode`/`contentType` from the fetch |
| `POST /v2/crawl` → `{success:true, id, url:"/v2/crawl/<id>"}` | `jobs.Submit("firecrawl_crawl")`; `url` relative (confirm SDKs build the status URL from `id` + `api_url`) |
| `GET /v2/crawl/{id}` → `{status, total, completed, creditsUsed, createdAt, completedAt?, duration?, expiresAt?, next?, data[]}` | `queued\|running`→`scraping`, `completed`, `failed`, `cancelled\|interrupted`→`cancelled`; `total`=ok+err+pending+inflight; `completed`=`pages_ok`; `creditsUsed`=`pages_ok` (local, nothing billed — **confirm required**); `expiresAt` far-future, `next` omitted (**confirm**); `data[]` = schema crawl `{metadata:{sourceURL}, json:<record>}`, corpus crawl `{markdown, metadata:{sourceURL, title}}` (**confirm element shape**) |
| `DELETE /v2/crawl/{id}` (**confirm verb/path**) | cancel; `{success:true}`; 409 → `{success:false, error}` |
| `POST /v2/map` → `{success:true, …links…}` (**confirm `links` vs `data.links`**) | `crawl.ListSitemapURLs`; `search` → substring filter; `limit` (100); `sitemap: only\|skip` → `SitemapOnly`/`NoSitemap`; `includeSubdomains` → `AllowSubdomains` |
| `POST /v2/search` → `{success:true, data:{web:[{url, title, description?, markdown?}]}}` | `scrape.Search`; formats on results → `scrape_top` |
| any failure | `{success:false, error:"<verbatim>"}` with the D4 status |

### Data Model Rules (Go — plain structs, no frameworks)

| Item | Type | Why |
|------|------|------|
| `scrape.ExitCode(err) int` | pure func, `scrape/exitcode.go` | the one pipeline exit-code table; `cli.exitCode` delegates |
| `store.Job` + `ErrNoJob` · `jobs.ErrFinished` | struct with json tags mirroring the columns; sentinels | one shape crosses store → registry → API → MCP; `errors.Is` at the edge (404 / 409) |
| `jobs.Registry` | struct; `ctx` first on every method | goroutines owned by one `errgroup`; `Close(ctx)` waits |
| `api.Deps` | `{DB, ScrapeDeps, Jobs, DefaultProvider, DefaultModel, MaxCost, Compat, Version, SchemaDir}` | mirrors `mcp.Deps`; `api` never imports `cli`/`mcp`; `SchemaDir` is passed from `cli` as `config.SchemaDir()` — `schema_name` resolves through `extract.ResolveSchema(dir, name)` (`extract/library.go:79`) |
| `api.RouteTable` + `typed[Req, Resp]` | the single registration list | mux and OpenAPI both derive from it |
| `api.ScrapeResponse` | DTO mirroring `scrape.Result`'s json tags (`structured_data any`; `usage`, `from_cache` omitempty) | `jsonschema.For` cannot describe `json.RawMessage` honestly, and required-ness must match what the CLI prints (D7) |
| `store.ListRecords(runID, offset, limit)`, `CountRecords(runID)` | `store/records.go` | only read path for `/records`; clamped in the store |
| `scrape.Options.Timeout` | additive `time.Duration` (0 = today's 20 s) | threaded into both `FetchRequest` sites; ≤ 120 s validated pre-I/O |

---

## Tasks

### Task API.1 — `scrape/exitcode.go` (1h)
**TDD: extend `cli/exitfor_test.go` with one `%w`-wrapped case per arm first (the table is already wrapped today — add only arms that lack a row); it must stay green throughout.**
1. `ExitCode(err) int` = the switch from `cli/root.go:113-154` verbatim (2/7/8/6/8/5/3/3/2/1 — the second 3 is `vertical.ErrNoCatalog`, unreachable over HTTP but part of the table). No `config` import (V18).
2. `cli.exitCode` = `*cmdError` → its code; `config.ErrInvalid` → 2; else `scrape.ExitCode`. 3. `scrape/exitcode_test.go`: every sentinel, bare and wrapped.
**Sanity:** `go test ./cli/ -run TestExitCode && go test ./scrape/ -run ExitCode -race`

### Task API.2 — `store/jobs.go` + `store/records.go` (2h)
**TDD: `store/jobs_test.go` first (RED).**
1. Additive DDL (D1) in the schema init (`store/sqlite.go`); move the `records` DDL from `crawl/writer.go:150` into the same block verbatim.
2. `Job`, `ErrNoJob`; `InsertJob`, `GetJob`, `ListJobs(limit, status)`, `SetJobRunning(id, runID)`, `SetJobFinished(id, status, resultJSON, errMsg)`, `RequestJobCancel(id) (bool, error)`, `InterruptStaleJobs() (int, error)`; `ListRecords` (ordered `ts, url`), `CountRecords` (limit ≤ 1000).
3. Tests on `t.TempDir()` DBs: round-trip, status CHECK, `ErrNoJob`, stale-interrupt only `queued|running`, paging stable across equal `ts`, count.
**Sanity:** `go test ./store/ -run 'Job|Records' -race`

### Task API.3 — `jobs/registry.go` (4h)
**TDD: `jobs/registry_test.go` first (RED).**
1. `Open`: `InterruptStaleJobs`; `sem := make(chan struct{}, max)`; `g, base := errgroup.WithContext(base)`.
2. `Submit`: marshal request, `InsertJob` on the request ctx, `g.Go(…)` — slot → `SetJobRunning` → `run(jobCtx)` → status per D5; cancel fn registered/removed around `run`; the goroutine returns nil (D5). 3. `Cancel` per D5; `Close(ctx)` cancels base and `g.Wait()`s under ctx.
4. Tests: `max=1`, 3 jobs → exactly one `running` at every observation (start order is scheduler-dependent under `sem` + `g.Go` — NOT asserted); cancel queued (never runs) / running (`cancelled`) / terminal (`ErrFinished`); failing `run` → `failed` verbatim AND its concurrent sibling keeps running to `completed` (the goroutine returned nil); stale `running` row → `interrupted` on `Open`; `Submit` after `Close` → error; `-race`.
**Sanity:** `go test ./jobs/ -race`

### Task API.4 — `api/` skeleton, guard refactor, route table (4h)
**TDD: `cli/serve_test.go` gains `--api` mounted / unmounted / `/openapi.json` unauthenticated cases first (RED).**
1. `cli/serve.go`: `--api` (requires `--transport http`, else `fail(2, …)` — D2), `--compat` (pre-I/O validation), `--max-jobs`; `jobs.Open` after `store.Open`, `reg.Close(ctx)` on every return path before the deferred `db.Close()`; `Jobs` into `magpiemcp.Deps`; HTTP mode `api.New(api.Deps{…, SchemaDir: cfg.SchemaDir()}).Mount(mux, guard)` when `--api`.
2. `newGuard` replaces the inline Bearer+origin wrapping and adds the Host check (D2); applied to `/mcp`, `/`, `/api/v1/`, `/v2/`; `/healthz` and `GET /openapi.json` bare but Host-checked; `/` last.
3. `api/api.go` (`Deps`, `RouteTable`, `Mount` = the ONLY attach site, `readJSON(strict, 4 MiB via http.MaxBytesReader)`, `writeJSON`), `api/errors.go`, `api/dto.go`.
4. Tests: every table route non-404; `/api/v1/nope` → 404 from the API's own subtree handler (`/api/v1/` wins over `/`); strict decode names the unknown field; 4 MiB+1 → 400; D4 table (every sentinel → status + slug, closed set); guard matrix on `/api/v1/scrape` mirrors `/mcp`'s, plus the DNS-rebinding case (`Host: evil.example:8080` → 403 on `/api/v1/scrape`, `/v2/scrape`, `/healthz` and `/openapi.json`; loopback `Host` → 200; a non-loopback arrival with a matching `Host` is not refused — the check fires only on loopback connections — vacuity guard).
**Sanity:** `go test ./api/ ./cli/ -run 'Mount|Guard|Errors' -race`

### Task API.5 — sync handlers + `scrape.Options.Timeout` (4h)
**TDD: `api/handlers_sync_test.go` first (RED) — fixture site, fake `Extractor`, temp DB, `keyring.MockInit()` where a key is read.**
1. `scrape.Options.Timeout` (additive, on `scrape/options.go`; `ValidateOptions` rejects > 120 s; threaded into `fetchURL`'s static `FetchRequest` (`scrape/scrape.go:369`) and `fetchBrowser`'s (`scrape/browser.go:94`)); one test proves a sub-second timeout on a slow fixture returns `context.DeadlineExceeded`.
2. `api/handlers_sync.go`: `scrape`, `batch`, `map`, `extract`, `diff`, `search`, `probe` (H1-T03 — wired only once `scrape.Probe` is on `master`; until then absent from the table and the OpenAPI doc, never a nil handler). `schema` and `schema_name` resolve through one `resolveSchema(ref)` — `schema_name` via `extract.ResolveSchema(d.SchemaDir, name)`.
3. Handler shape: decode → `scrape.ValidateOptions` where it applies → run → `writeJSON`; errors only through `errors.go`.
4. Tests per route: body validates against the declared schema (feeds D7-d); `OptionsError` → 400; robots → 403; challenge → 422; timeout → 504; zero network.
**Sanity:** `go test ./api/ -run Sync -race`

### Task API.6 — async crawl, runs, records, cancel (4h)
**TDD: `api/handlers_jobs_test.go` first (RED).**
1. `api/handlers_jobs.go`: `POST /crawl` (`url` xor `seeds`; `wait:true` inline on the request ctx), `GET /runs/{id}`, `DELETE`, `GET …/records`. `runCrawlJob` is the `api`-side builder of `crawl.Options` under the D5 persistence rule (`mcp`'s async branch is the other builder — D9); `Progress` → bus; `Extractor` from `Deps.ScrapeDeps.ExtractorFor`.
2. Tests: 202 shape + `Location` within 100 ms (handler returned before the fixture's 2nd page); status walk; records math (`total`, clamp 1000); cancel 202/202/409/404; robots crawl → `failed` with `exit_code: 5`; `wait:true` returns the same `Job`.
**Sanity:** `go test ./api/ -run Jobs -race`

### Task API.7 — SSE (3h)
**TDD: `api/sse_test.go` first (RED).**
1. `api/sse.go`: per-job `bus` (ring 256, mutex, `Subscribe() (sub, replay)`), non-blocking publish + `dropped`, `http.NewResponseController` flush, 15 s `: ping` (package var in tests), close on terminal/ctx.
2. Tests: `progress… record… done`; a subscriber that never reads → crawl within 2× of the unobserved run and `dropped ≥ 1`; late subscriber on a finished job → `done` then EOF; failed job → `error {message, exit_code}`; ping at 50 ms; `-race`.
**Sanity:** `go test ./api/ -run SSE -race`

### Task API.8 — research async (2h)
**TDD: extend `handlers_jobs_test.go` (RED).**
1. `POST /research` → `jobs.Submit("research", …)` with `research.Job{Question, Options, OnEvent: bus.publish(ResearchEvent)}`; result = `research.Report` (cap 4 MiB, else `run_id`).
2. Tests with the existing `research` fakes: 202 → `completed` + report; `max_cost_usd <= 0` → 400; `research_event` frames.
**Sanity:** `go test ./api/ -run Research -race`

### Task API.9 — OpenAPI 3.1 (4h)
**TDD: `api/openapi_test.go` first (RED).**
1. `api/openapi.go` `buildOpenAPI(table)` per D7; golden `api/testdata/openapi.json` via `var update = flag.Bool("update", false, …)` (the `clean/clean_test.go:13` pattern).
2. Contract tests (a)–(d); (c) = zero-external-`$ref` assertion → bare `jsonschema.NewCompiler()` (no `UseLoader`) `.Compile("https://json-schema.org/draft/2020-12/schema")` → validate every component.
**Sanity:** `go test ./api/ -run OpenAPI -v`

### Task API.10 — Firecrawl v2 compat (5h)
**TDD: vendor the spec first, then `api/compat_test.go` (RED).**
1. `api/testdata/firecrawl-v2-openapi.json` + `README.md` (URL, SHA, license); tests resolve each compat route's schema from its `paths` entry.
2. `api/compat_firecrawl.go` (+ `compat_crawl.go` if the file would exceed ~500 lines): routes per D8; lenient decode; `ignoredKeys` → `warning`; action-mapping table (unit-tested row by row); crawl start/status/cancel over the registry (`kind:"firecrawl_crawl"`, `data[]` per mode); `map`, `search`.
3. Tests: every response validates against the vendored schema; `POST /v1/scrape` is never served by the API — the `/` MCP alias answers it (405/415/400), never the API envelope; `formats:["markdown","html"]` → both; `onlyMainContent:false` → `warning` names it; unknown key → `warning` names it; `actions` → `fetch.ParseActions` lines; empty `Bearer` with a token configured → 401; `{success:false, error}` + D4 status.
**Sanity:** `go test ./api/ -run Compat -race`

### Task API.11 — MCP async + docs (2h)
**TDD: `mcp/server_test.go` gains the async case first (RED).**
1. `CrawlIn.Async`; `runCrawlSite(ctx, d, in, runID, progress)` shared by sync and async; nil registry → `mcp: crawl_site: async requires a job registry (start via magpie serve)`.
2. `mcp.Deps.Jobs`; `cli/serve.go` passes it; `--compat` enum completion beside `--transport` (`cli/completions.go`).
3. Docs: `mcp/server.go`'s `crawl_site` description (`:34`), `skill/SKILL.md:74`+`:111`, `README.md:727`+`:1024`, and the `serve` `Long:` text at `cli/serve.go:47–52` ("crawl_site runs synchronously to completion (no background jobs)"). 4. Tests: async returns before page 2; the started job persists its records (the D5 rule via D9 — `/runs/{id}/records` is non-empty for an MCP-started job); poll reports stored status; `tools/list` = 15 (the unchanged `TestMCPServer_ToolCount`, `mcp/agent_test.go:188`, stays the one assertion — no second count test); nil-registry error text.
**Sanity:** `go test ./mcp/ -race`

### Task API.12 — README/spec + gates + operator SDK smoke (3h)
- README "REST API (`serve --api`)" (routes, envelope, exit-code → HTTP, async flow with `curl`, SSE, `/records`, compat + SDK `api_url`, `--max-jobs`); `spec.md` "Local HTTP API" → this plan; `skill/SKILL.md` one line on `/api/v1/*`.
- Gates: `go build ./... && go vet ./... && golangci-lint run ./... && gofmt -l .` + `CGO_ENABLED=0 go build ./...` + `go test -race ./api/ ./jobs/ ./store/ ./cli/ ./mcp/ ./scrape/` + full `go test ./...` in budget.
- Operator smoke (criterion 9): `magpie serve --transport http --api --compat firecrawl`; Python `firecrawl` and JS `@mendable/firecrawl-js` with `api_url`/`apiUrl` → `127.0.0.1:8080`; record versions, the override option names as each SDK documents them, and the four transcripts in the PR. Loopback without a token needs no key; with `--token-file` pass that token as `api_key`.
**Sanity:** `curl -s localhost:8080/openapi.json | head -c 400; curl -s -X POST localhost:8080/api/v1/scrape -d '{"url":"https://quotes.toscrape.com"}' | head -c 400`

---

## Deliverables

```
magpie/
├── scrape/exitcode.go, exitcode_test.go            # API.1 (+ Options.Timeout in scrape/options.go, threaded at scrape.go:369 + browser.go:94; one test)
├── store/jobs.go, records.go, jobs_test.go         # API.2
├── jobs/registry.go, registry_test.go              # API.3
├── api/
│   ├── api.go (Deps, RouteTable, Mount) · errors.go · dto.go          # API.4
│   ├── handlers_sync.go · handlers_jobs.go · sse.go                   # API.5–8
│   ├── openapi.go · compat_firecrawl.go · compat_crawl.go             # API.9–10
│   ├── api_test.go · errors_test.go · handlers_sync_test.go · handlers_jobs_test.go
│   ├── sse_test.go · openapi_test.go · compat_test.go
│   └── testdata/openapi.json · firecrawl-v2-openapi.json · README.md
├── cli/serve.go (+serve_test.go) · root.go · completions.go            # API.4, API.11
├── mcp/tools.go · server.go (+server_test.go)                          # API.11
├── README.md · spec.md · skill/SKILL.md                                # API.12
└── plan/newPlan/phase-API.md · phase-API-tests.md
```

---

## Exit Criteria

- [ ] `go test ./cli/ -run TestExitCode` + `./scrape/ -run ExitCode -race` — every mapping pinned; `cli.exitCode` delegates; zero behavior change
- [ ] `go test ./store/ -run 'Job|Records' -race` — CRUD, status CHECK, `ErrNoJob`, stale-interrupt, stable paging, count
- [ ] `go test ./jobs/ -race` — bounded concurrency (one `running` per slot), a failed job never cancels its siblings, queued/running cancel, failed verbatim, `interrupted` on reopen, `Close` waits
- [ ] `go test ./api/ ./cli/ -run 'Mount|Guard|Errors' -race` — every route mounted, unlisted `/api/v1/*` → 404 from the API, paths outside the mounts keep the H0 `/`-alias behaviour, strict decode, body cap, D4 table, guard matrix on `/api/v1/*` incl. the DNS-rebinding 403; `--api` with stdio → exit 2
- [ ] `go test ./api/ -run Sync -race` — bodies validate; typed errors → envelope; `Options.Timeout` → 504
- [ ] `go test ./api/ -run Jobs -race` — 202 < 100 ms, status walk, records paging, cancel 202/202/409/404, `exit_code` on failure
- [ ] `go test ./api/ -run 'SSE|Research' -race` — ordering, never-blocking (`dropped`), late `done`, `error`, ping; async research completes, cost validation → 400
- [ ] `go test ./api/ -run OpenAPI` — (a)–(d); golden hunk-reviewed
- [ ] `go test ./api/ -run Compat -race` — validates against the vendored v2 spec; `/v1/*` never served by the API (the `/` alias answers 405/415/400); warnings name every ignored key
- [ ] `go test ./mcp/ -race` — `async:true` queued with records persisted, poll unchanged, 15 tools, nil-registry error
- [ ] `CGO_ENABLED=0 go build ./...`; build/vet/lint/gofmt clean; full `go test ./...` within ≤ 2 min
- [ ] Operator: Firecrawl Python + JS SDKs complete scrape/crawl/map/search against `127.0.0.1:8080`; versions + `api_url` names in the PR
- [ ] README (REST API), `spec.md` (Local HTTP API), `skill/SKILL.md:74,:111`, `README.md:727,:1024`, `cli/serve.go:47–52` no longer say `crawl_site` is synchronous-only

---

## Non-goals

- Per-client API keys, per-token rate limits, TLS termination (reverse-proxy territory), `/runs` pagination beyond `limit`, multi-tenancy.
- Firecrawl `/extract`, `/agent`, `/batch/scrape`, `/parse`, `/v1/*`, `next` (10 MB) paging, billing semantics for `creditsUsed`.
- Unbounded `/api/v1/batch` (stays at `MaxBatchURLs`; streaming is F-11/F-20). Saved-profile auth (`as`) on `/scrape` — lands with F-39's `config/profiles.go`.
- Replacing MCP: `serve` keeps `/mcp`; REST is additive.

---

## Execution Prompt

Copy everything between the `---` lines into a new pi session (run from `~/Projects/project-magpie/magpie`):

---
You are building Phase API of magpie — `serve --api` (REST), OpenAPI 3.1, Firecrawl v2 compat, and the async Job Registry (F-16).

### What This Project Is
magpie (`~/Projects/project-magpie/magpie`, module `github.com/motherlodelab/magpie`, Go 1.26+): fetch → clean → extract, served over CLI and MCP. Read `AGENTS.md`, `.pi/rules/go.md`, `.pi/rules/testing.md`, then `plan/newPlan/phase-API.md` (decisions D1–D9, ground-truth table V16–V24 with every file:line anchor you need, route table, Firecrawl mapping) and `plan/newPlan/phase-API-tests.md` first — all binding. Smallest diff that works, NO new dependencies, errors = package-prefixed sentinels wrapped `%w`, exit codes decided in ONE place, tests hermetic (`httptest` on `127.0.0.1:0`, no live network), touched packages pass `-race`, `ponytail:` for ceilings.

### Established Facts (re-verified at `795c6c8`; anchors are in the plan's V16–V24 table — do not re-derive)
- `cli/serve.go` guard pieces: `validateServeBind` :216, `originGuard` :231, `newServeHTTPHandler` :264 (Bearer :278, origin :282, `/healthz` :285, `/mcp` :290, `/` :291), `isLoopbackHost` :202. The SDK's DNS-rebinding Host check sits inside the `/mcp` handler only; `cli/serve.go` never reads `r.Host`. `store.Open` :121 in `runServe`. Usage errors are `fail(2, …)` (`:99`) — cobra prints nothing under `SilenceErrors`/`SilenceUsage` (`cli/root.go:67-68`); tests use `executeFor` (`:42`) or `runServe` + `codeOf`.
- `mcp/server.go:31` `NewServer` registers 15 tools via `widenedTool[T]` → `jsonschema.ForType` (`mcp/coerce.go:231`); `TestMCPServer_ToolCount` (`mcp/agent_test.go:188`) is the one count assertion. `handleCrawl` `mcp/tools.go:219`: poll path :223, sync `crawl.Run` with `Format:"jsonl", Out: os.DevNull` :289.
- `cli/root.go:113` `exitCode` (to :154; `vertical.ErrNoCatalog` → 3 at :142) — the only exit-code site today. `core` imports only `clean`+`fetch`; `crawl` imports `core`: nothing needing `crawl`/`scrape` may live in `core`.
- `crawl.ValidateCorpus` (`crawl/options.go:134`) forces jsonl for corpus; `crawl.Run` needs `Schema` or `Corpus` (`crawl/crawl.go:134`). `records` DDL: `crawl/writer.go:150`. `store`: `GetRun` :393 (unknown → plain error), `CrawlStats` :666, `InsertRecord` :758.
- `scrape.Options` (`scrape/options.go:24`) has no `Timeout` today; `research.Run(ctx, scrape.Deps, Job)` at `research/run.go:198`.
- Libraries already direct: `jsonschema.For[T]` (`google/jsonschema-go v0.4.3`, `jsonschema/infer.go:83`); `santhosh-tekuri/jsonschema/v6 v6.0.3` embeds the metaschemas (a bare `NewCompiler()` has no `URLLoader` — `compiler.go:21` — so metaschema URLs resolve offline and any other `$ref` fails `no URLLoader set`, never a dial); `golang.org/x/sync` errgroup. `extract.ParseSchema`'s `noExternalRefs` refuses every `$ref` — the OpenAPI contract test uses a bare compiler and asserts zero external `$ref` first.
- Firecrawl v2: the plan's V16 row + mapping tables. **Confirm every "confirm" marker against the vendored `api/testdata/firecrawl-v2-openapi.json` before coding it — never invent a Firecrawl field name.**

### Data Model Rules
Plain structs with json + `jsonschema:"…"` tags; no frameworks, no single-implementation interfaces. `api` never imports `cli`/`mcp`; `jobs` imports only `store` (+ stdlib); `mcp` may import `jobs`; nothing imports `mcp`. The route table is the single source for mux and OpenAPI. Sentinels `store.ErrNoJob`, `jobs.ErrFinished`; one `scrape.ExitCode` → HTTP table in `api/errors.go`. `/api/v1/scrape` responds with `api.ScrapeResponse`, never `scrape.Result` itself (`json.RawMessage` infers as an integer array).

### Per-File Guidance
- `scrape/exitcode.go` — switch verbatim; `cli.exitCode` keeps `*cmdError` + `config.ErrInvalid`, delegates. `scrape.Options.Timeout` additive, ≤ 120 s, both `FetchRequest` sites.
- `store/jobs.go`, `records.go` — additive DDL in the existing init; `ErrNoJob`; clamped, deterministic paging.
- `jobs/registry.go` — errgroup-owned goroutines, semaphore, job ctx from the registry's base context (never the request's), verbatim errors persisted — the goroutine itself returns nil (D5), `Close(ctx)` waits. Start order is neither guaranteed nor asserted.
- `api/api.go` · `errors.go` · `dto.go` — `Deps` (incl. `SchemaDir`), `RouteTable` + `typed[Req, Resp]`, `Mount(mux, guard)` as the only attach site, `readJSON(strict)` with a 4 MiB `http.MaxBytesReader`, envelope + status table + closed slugs, the `ScrapeResponse` DTO (`structured_data any`).
- `api/handlers_sync.go` · `handlers_jobs.go` · `sse.go` — sync routes; async crawl per D5 (schema → sqlite; corpus → jsonl + `OnRecord` persistence); bus (ring 256, non-blocking, `dropped`, ping, close on terminal).
- `api/openapi.go` + `testdata/openapi.json` — `jsonschema.For[T]` per route; golden with `-update`.
- `api/compat_firecrawl.go` · `compat_crawl.go` — lenient decode, `warning` for every ignored key, mapping tables from the plan, responses validated against the vendored spec.
- `cli/serve.go` — `--api` (requires `--transport http`, else `fail(2, …)`), `--compat` (pre-I/O), `--max-jobs`; `jobs.Open` after `store.Open`, `reg.Close(ctx)` on every return path before the deferred `db.Close()`; `newGuard` for every subtree, with the Host check (`isLoopbackHost`) on every API path incl. the bare `/healthz` + `GET /openapi.json`; `/` last (the MCP alias stays).
- `mcp/tools.go` + `server.go` — `CrawlIn.Async`, shared `runCrawlSite` (the async branch persists records per D5/D9), `Deps.Jobs`, the `crawl_site` description (`server.go:34`) and the `serve` `Long:` (`cli/serve.go:47–52`); `skill/SKILL.md:74,:111`; `README.md:727,:1024`.

### Hard Requirements (Exit Criteria)
1. All tests in the plan pass (`-race`); the four OpenAPI contract checks and the compat contract checks pass.
2. Without `--api`, `cli/serve_test.go`'s existing matrix is unchanged and nothing outside the mounts changes: `/api/v1/*` and `/v2/*` are answered by the H0 `/` MCP alias (405/415/400), never by the API.
3. The exit-code table exists once (`scrape.ExitCode`); `cli/exitfor_test.go` stays green.
4. A slow or absent SSE reader never blocks a crawl; `dropped` is reported.
5. Stale `running` jobs read `interrupted` after restart; `crawl --resume <run_id>` still completes.
6. `/v1/*` is never mounted; every ignored Firecrawl option appears in `warning`.
7. Gates clean (build/vet/lint/gofmt, `CGO_ENABLED=0`, full hermetic suite in budget).
8. Operator SDK smoke (Python + JS) recorded in the PR with versions and the `api_url` option names.

---

## Readiness Check

- [PASS] All inputs from prior phases are listed — `cli/serve.go` guard pieces, `store` init + run API, `crawl.Run` options (incl. `ValidateCorpus`), `scrape`/`research` entry points, `mcp` registration and the `jsonschema.ForType` mechanism re-verified at `d6fd67e` with anchors; Wave 1.1 landed `Seeds` (H1-T02), `scrape.Probe` (H1-T03) and the schema library (H1-T04) — only crawl `Actions` (H1-T05) is still a hard dependency (header).
- [PASS] Every sub-task has a testable completion condition — TDD with a named RED test and a sanity check; Exit Criteria map to observable behavior.
- [PASS] Execution prompt is self-contained — anchors, no new libraries (both schema libraries' symbols and offline behavior checked in the module cache), Data Model Rules, per-file guidance, hard requirements.
- [PASS] Exit criteria map 1:1 to deliverables — every file has an asserting criterion (OpenAPI golden ↔ contract test, vendored spec ↔ compat test, registry ↔ jobs tests, guard ↔ serve matrix).
- [PASS] Heavy external dependency strategy — no new Go dependency; the one external contract (Firecrawl v2) is vendored with SHA + license and every "confirm" names where it is confirmed; the SDK smoke is an operator step with recorded evidence.

## Acceptance amendments (2026-12-26)

Applied after the G2 spec-acceptance review against tree `d6fd67e`. Numbers cite the review's notes.

1. **DNS-rebinding Host check added** to `newGuard` and to the bare `/healthz` + `/openapi.json` handlers (the SDK's protection covers `/mcp` only, and `originGuard` never fires without an `Origin` header) — note 1.
2. **"Unmounted → 404" corrected**: `/` aliases the MCP handler, so paths outside the API mounts keep the H0 behaviour (405/415/400 from the alias, never the API envelope) — operator decision: keep the `/` alias (MCP clients POST to `/`); note 2.
3. **Tool count 13 → 15** everywhere; the proposed second `TestMCP_ToolCount` dropped, the existing `TestMCPServer_ToolCount` cited as the one assertion — note 3.
4. **`-run ExitFor` (matched zero tests) → `-run TestExitCode`** — note 4.
5. **A failing job no longer cancels its siblings**: the `errgroup` goroutine always returns nil and errors are persisted; a sibling-survives test added — note 5.
6. **"Start order == submission order" dropped** — `sem` + `g.Go` does not guarantee it; only "one `running` per slot" is asserted (a structural `pending` queue would restore FIFO if ever wanted) — note 6.
7. **`/api/v1/scrape` returns an api-owned `ScrapeResponse` DTO** (`structured_data any`; `from_cache`/`usage` omitempty), not `scrape.Result` — `jsonschema.For` infers `json.RawMessage` as an integer array; the contract-test fixture carries JSON-LD — note 7.
8. **`api.Deps.SchemaDir` added** (passed from `cli` as `config.SchemaDir()`): `schema_name` needs `extract.ResolveSchema(dir, name)` — note 8.
9. **MCP-started jobs follow the D5 persistence rule** (async branch `Format:"sqlite"`; the sync branch keeps `jsonl → os.DevNull`) so `/runs/{id}/records` is never silently empty — note 9.
10. **`ErrNoCatalog` → 3 added to D4** (unreachable over HTTP) and to API.1's verbatim code list — note 10.
11. **File anchors corrected** for the Wave 1.1 moves: `scrape/options.go`, `crawl/options.go` (`ValidateCorpus`), `crawl/crawl.go:126`, `crawl/writer.go:127`, `store/sqlite.go:666/:758`, `cli/root.go:110-151`, `mcp/server.go` (15 tools), `mcp/tools.go:173/:231`, `skill/SKILL.md:71,:106`, `README.md:639,:933`, `loader.go:155`; the Deliverables line now puts `Options.Timeout` in `scrape/options.go` — note 11.

## Wave 1.3 execution amendments (2026-12-27, anchored at `795c6c8`)

Applied by Lane 1.3-A (`roadmap/horizon-1C-plan.md` §0–§4.1) before API.1. They bind exactly like the 2026-12-26 list; where they correct D8 or the task text, this section wins.

A1. **Guard home.** New package `loopback/` (plan decision D-C): `IsLoopbackHost` + `OriginGuard` moved **verbatim** from `cli/serve.go:202/:231` (behaviour pinned by the existing `cli/serve_test.go` matrix — byte-identical responses), plus `HostGuard(next http.Handler) http.Handler` implementing D2's rule: on a loopback connection (`http.LocalAddrContextKey`) a non-loopback `Host` (port stripped via `IsLoopbackHost` semantics) → 403; it never fires on non-loopback arrivals. `cli/serve.go` keeps `validateServeBind` (`:216`, it `fail(2, …)`s) and composes `newGuard(token, allowOrigins)` = SDK Bearer → `loopback.OriginGuard` → `loopback.HostGuard`. The package doc states the desktop reuse (task-log H1-T20 item 1 — the task-log's "move `cli.originGuard` to exported `auth.OriginGuard`" is impossible, `auth` being the go-sdk's package; `loopback` is its replacement). Tests: `loopback/loopback_test.go` (table: origins × hosts × local addr; a test that `go list -deps ./loopback` imports no `magpie/` package) and the `cli/serve_test.go` matrix from API.4.

A2. **Compat response shapes** (source: `firecrawl/firecrawl-docs` `api-reference/v2-openapi.json` at `fc04a1cc5d2a090bac4f603c25f7b5d2fb11bb51`, 2026-12-23). The file is OpenAPI **3.0.0** with `servers: [{url: "https://api.firecrawl.dev/v2"}]` and server-relative paths — compat tests resolve `paths["/scrape"]`, not `/v2/scrape`, and follow `$ref`s into `components.schemas`. `DELETE /crawl/{id}` exists and returns **`{status: "cancelled"}`** (corrects D8's `{success:true}`); a 409 on the `/v2` mount is `{success:false, error}` + 409 (the SDKs expect a failure object). `POST /map` → `{success, links[], warning?}` — **`links` is top-level**, not `data.links` (D8's marker resolved). `/search` 200 = `{success, data:{web:[{title, description, url, markdown?, html?, rawHtml?, links?…}]}}`. `/scrape` 200 is an inline schema (resolve `properties.data.properties.metadata.properties` for the metadata key set); `warning` sits on `data`. `CrawlStatusResponseObj.status` names `scraping|completed|failed` only — the mapping stays as D8 wrote it. `press` maps to the `press` verb (H1-T07 landed `press`/`select`/`hover`/`wait-for`): D8's "unsupported until H1-T07 → `warning`" row is dropped. Drift risk: `ScrapeOptions.formats` is now a `oneOf` of typed objects *and* plain strings, and `actions` items are `oneOf` variants — the string-branch `formats` mapping stays (that is what the SDKs send); the action `type` enum is confirmed against the pinned SHA before the mapping table is coded.

A3. **Anchors re-pointed to `795c6c8`** (Wave 1.1/1.2 moved them; every value verified by `sed -n`): `cli/root.go` `exitCode` `:113-154` (`*cmdError` :114, `ErrNoCatalog` :142, `ErrListShape` :150, `ErrInvalid` :151), `executeFor` :42, `SilenceUsage/Errors` :67-68 · `mcp/tools.go` `handleCrawl` :219, poll :223, sync `Format:"jsonl"` :289 · `crawl/writer.go` `records` DDL :150 · `crawl/options.go` `ValidateCorpus` :134 · `crawl/crawl.go` schema-or-corpus :134 · `scrape/scrape.go:369`, `scrape/browser.go:94` · `scrape/batch.go` `MaxBatchURLs` :15 · `extract/library.go` `ResolveSchema` :79 · `README.md:727,:1024` · `skill/SKILL.md:74,:111`. Unchanged: every `cli/serve.go` anchor, `mcp/server.go:27,:31,:34`, `mcp/agent_test.go:188`, `store/sqlite.go` `GetRun` :393 / `CrawlStats` :666 / `InsertRecord` :758, `research/run.go:198`, the library anchors. One anchor the spec never listed: `cli/serve.go:47–52` — the `serve` `Long:` says at :52 "crawl_site runs synchronously to completion (no background jobs)"; it joins API.11's doc list. (Amendment 11 above stays as the dated record of the Wave 1.1 re-anchoring.)

A4. **Native route parity (plan decision D-B, accepted).** `/api/v1/crawl` gains `vertical`, `render`, `cookies`, `headers[]`, `cdp_url`, `lang`, `rate`, `concurrency`, `ignore_robots`; `/api/v1/batch` gains `schema`, `schema_name`, `vertical`, `as`, `headers[]`, `cdp_url`, `provider`, `model`. Each maps 1:1 onto the named `crawl.Options` / `scrape.BatchOptions` field in `runCrawlJob` / the batch handler; the OpenAPI golden is written once with them. `api/dto_test.go` `TestCrawlRequest_CoversCrawlOptions` pins DTO field ⇔ `crawl.Options` field by reflection (the `mcp` `TestIn_ShadowDecodesEveryField` pattern), so a later `crawl.Options` addition the API lacks fails loudly; same for `batchOptions` ↔ `/api/v1/batch`.

A5. **Firecrawl spec handling — gate H1-G4 decided: option C** (no vendoring; `firecrawl/firecrawl-docs` reports `license: null`). `api/testdata/firecrawl-v2-shapes.json` is hand-written from the published reference's field names, types, required-ness and enum values for the six in-scope paths (`POST /scrape`, `POST /crawl`, `GET /crawl/{id}`, `DELETE /crawl/{id}`, `POST /map`, `POST /search`); `api/testdata/README.md` records the URL, SHA `fc04a1cc5d2a090bac4f603c25f7b5d2fb11bb51`, fetch date 2026-12-27, "no licence file upstream; shapes transcribed from the published reference, not copied", and that upstream edits the file weekly. API.10's TDD step 1 is that file in place of `firecrawl-v2-openapi.json`; every other API.10 line stands. (`firecrawl/firecrawl` deleted its own `apps/api/*openapi*.json` on 2026-11-16 — the docs repo is the only upstream.)

A6. **The `records` DDL move is the only `crawl/` touch** (`crawl/writer.go:150` → `store`'s init, verbatim; `crawl/writer_test.go`'s sqlite case stays green). `crawl.Options` has no `BlockAssets` (scrape-only by plan): `/api/v1/crawl` carries no `block_assets` and the README says so under the route; the flag itself is a follow-up core PR.

A7. **Desktop reuse is documented, not wired**: the `loopback` package doc + one README "REST API" sentence; the desktop mux wrap is H1-T20 item (1) after the `v0.3.0` pin.

A8. **Budget check at lane end**: `time go test -count=1 ./...` stays ≤ 120 s (baseline 46.9 s at `795c6c8`); the `-race` run on `api/ jobs/ store/ cli/ mcp/ scrape/ loopback/` is reported in the PR with its number.

A9. **`GET /v2/crawl/{id}` carries `success:true`** (operator SDK smoke, criterion 9 — found at PR time): both official SDKs refuse the status body without it (`firecrawl-py` 4.63.0 `_parse_crawl_status_response`: `if not response_data.get("success"): raise FirecrawlError`; `@mendable/firecrawl-js` 4.61.0 `getCrawlStatus`: `!res.data?.success → throwForBadResponse`). The published `CrawlStatusResponseObj` at `fc04a1c` lists no `success` and no `additionalProperties: false`, so D8's status row gains the key additively; the response still validates against the transcribed shape; pinned by `TestCompat_CrawlStartStatusCancel` and recorded in `api/testdata/README.md`. The SDKs are the contract.
12. **`--api` with `--transport stdio` → exit 2** (`--api` requires the HTTP transport) — operator decision (review note 17).
13. **Tokenless `/openapi.json` on a token-required bind is accepted** — surface-only disclosure, stated in D2 — operator decision.
14. **Scheduling recorded**: T09 stays behind T05 and T07 as the roadmap has it; only T05's `crawl.Options.Actions` is a hard dependency (T07 is latency-only) — operator decision.
15. **CI runs the full suite with `-race`** (`ci.yml`, per testing.md) — the test spec's gates line says so — operator decision (review note 16).
16. **The stale V16 "operator words needed" line removed** — the v2 target is already recorded at `roadmap/features.md:123` and `roadmap/task-log.md:141` — operator decision.
17. **Mirrors of phase-LIST** (H1-T06 merges first): D4's exit-2 row and the verbatim switch gain `extract.ErrListShape` (phase-LIST D2's shared list-shape predicate), and V17 notes that `CrawlOut.Records` becomes the ITEM count on the fresh MCP path while the poll path keeps pages (phase-LIST D10).
