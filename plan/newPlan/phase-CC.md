# Phase CC — LLM providers: Gemini + DeepSeek + z.ai + Kimi

**Duration:** ~1 day (~6.5h) + operator live smoke
**Depends on:** the shipped `OpenAIAdapter` base-URL switch (openai/ollama/openrouter/zen cases),
`BuildExtractor`, `DefaultModel`, the `llmProviders` allowlist and its sync test
**Blocks:** nothing — additive. The site's "seven LLM providers" copy rides the parked release.
**Risk Level:** LOW — four additive registry rows on a proven adapter; the behavior-shaping
change is two guarded branches (json_object downgrade + schema-in-prompt when downgraded),
both behind `JSONObjectOnly`, neither set by any shipped provider.
**Stack:** go (per AGENTS.md)

---

## Objective

`--provider gemini|deepseek|zai|kimi` on every extract-capable surface (CLI, MCP, desktop
Settings), BYOK keys via env/keyring, provider-correct `llm_calls` rows. All four are
OpenAI-compatible chat-completions APIs, so they ride `OpenAIAdapter` — no new transport,
**no new dependency** (go.md dep policy intact).

Operator request, 2026-12-20: "add LLM providers like google, deepseek, z.ai, kimi."
Naming: provider ids are `[a-z-]` only — `keyEnvName` upper-cases and dash→underscore, and a
dot (`z.ai`) would corrupt env-var names. Proposed ids: `gemini`, `deepseek`, `zai`, `kimi`.

## What Success Looks Like

1. `magpie scrape <url> --schema <s> --provider deepseek --model deepseek-flash` returns
   valid records; the `llm_calls` row says `provider=deepseek` (never `openai`), costed from
   `priceTable`.
2. Same, once each, for `gemini`, `zai`, `kimi` with their defaults.
3. Keyless run exits 7 with a message naming `MAGPIE_DEEPSEEK_API_KEY` (etc.).
4. json_object-only providers (DeepSeek, zai) never put `response_format.type=json_schema`
   on the wire — and the schema doc rides their prompt, so call 1 carries shape information;
   `PromptText` never sends `response_format` at all.
5. `go test ./...` hermetic ≤ 2 min; `-race` clean on extract/config/cmd; golangci-lint clean.
6. Desktop built from the live core shows the four in Settings + Keys card with **zero
   desktop code change** (it iterates `extract.Providers()`).

## Policy box (read before building)

- **Google: the "plan" is not an API.** Gemini Advanced / Google One subscriptions have no
  API surface — same class as the banned Claude Pro/Max subscription reuse
  (plan/llm-providers.md §2). Only the AI Studio API-key path ships. Vertex AI
  (service-account auth) is a non-goal.
- **z.ai: pay-as-you-go default.** The GLM Coding Plan has a dedicated documented endpoint —
  ToS-clean, but a sibling provider for another day (non-goal here).
- **Kimi/Moonshot: intl base default** (`api.moonshot.ai`); the CN base is a non-goal.
- No subscription tokens anywhere. CGO-free. Stdlib + existing code only.

## Provider table (spike re-verified at build 2026-12-20 against the vendors' own docs; prices and model ids move)

| id | base URL | key env | default model | json mode | USD per 1M in/out (booked) | source |
|---|---|---|---|---|---|---|
| `gemini` | `https://generativelanguage.googleapis.com/v1beta/openai` | `MAGPIE_GEMINI_API_KEY` | `gemini-3.8-flash` (GA since Sept 2026, stable id — the family moved past 3.5) | json_schema (compat layer, real-time mode; Batch rejects it, we are real-time) | 1.50 / 7.50 (promo 0.75 / 3.75 ends Dec 31 2026 — the post-promo rate is booked) | aistudio.google.com/docs/openai, /docs/pricing, /docs/models/gemini-3.8-flash |
| `deepseek` | `https://api.deepseek.com` | `MAGPIE_DEEPSEEK_API_KEY` | `deepseek-flash` (served by V4.1-Flash-1214) | **json_object only** (documented); unparseable output comes back as blank `content` with `finish_reason: stop` — the validator + repair loop already retries that | 0.30 / 1.20 (peak; off-peak is half) | api-docs.deepseek.com — pricing + json-mode guides |
| `zai` | `https://api.z.ai/api/paas/v4` | `MAGPIE_ZAI_API_KEY` | `glm-5.4` | json_object only — response_format supported on GLM-5.4/5.3-Flash/5.3 (default is in the set) | 1.40 / 4.40 | docs.z.ai — pricing, chat-completion, HTTP intro |
| `kimi` | `https://api.moonshot.ai/v1` | `MAGPIE_KIMI_API_KEY` | `kimi-k3.1-pro` | json_schema + `strict: true` (documented on K3.1 Pro) — rides the default path, no downgrade | 2.00 / 10.00 (cache-write tokens bill at the input rate, so `prompt_tokens` × input is exact) | platform.kimi.ai — chat API, K3.1 Pro quickstart |

Costing rule for the table: where a vendor has two rates (promo/peak), the **higher** one is
booked — a cap that over-estimates never lets a run overspend.

DeepSeek's JSON-mode guide is explicit: `response_format: {'type': 'json_object'}`, the word
"json" in the prompt, an example of the shape — no `json_schema` strict mode. z.ai is the
same (and only on GLM-5.4/5.3-Flash/5.3). Kimi verified the other way: json_schema strict
output on kimi-k3.1-pro/kimi-k3 — it rides the default path, no downgrade.

Spike observations for the operator live smoke (CC.8), not code:
- Gemini: whether the compat layer honours `strict: true` on `json_schema` (the forum thread
  only confirms the mode is accepted). A 400 there is a one-line fix in `strictOK`'s caller.
- Kimi: K3.1 Pro always thinks, `reasoning_effort` defaults to `max`, and reasoning tokens bill
  as output (`completion_tokens` includes them). Fine for correctness, dear for a 2-field
  extraction; a `reasoning_effort: low` BodyExtra is a follow-up if the smoke shows it matters.
  K3.1 Pro unlocks after a first top-up (min $1).

## Design

1. **Registry** — 4 rows `{Name, NeedsKey: true}` in `extract/providers.go`'s canonical list.
   The one home; every surface derives (help, key checks, Settings UI).
2. **BuildExtractor** — 4 cases: `NewOpenAI(baseURL, apiKey, model, sch)`, `a.Provider = id`,
   `a.JSONObjectOnly = true` where the table says. No `ExtraHeaders` (no Referer/X-Title
   equivalent) and no `BodyExtra` (no routing knob).
3. **The one code change, two guarded branches — `OpenAIAdapter.JSONObjectOnly bool`** (set
   for deepseek + zai only). When set and a schema doc is present:
   - `response_format` becomes `{"type":"json_object"}` — which carries no schema of its
     own — and
   - the schema doc is embedded in the prompt. `buildPrompt` (extract/extractor.go) ships
     only structured-data + markdown + PromptExtra; the schema travels exclusively inside
     `response_format.json_schema.schema` today, so without this branch the model gets zero
     shape information on call 1 and the repair loop must guess field names from validation
     errors. Both DeepSeek's and z.ai's json_object docs require the shape in the prompt.
   The validator + repair loop still enforce the final shape. `PromptText` (doc == nil) is
   untouched by both branches. NOT expressible via `BodyExtra` (the openrouter precedent):
   it merges unconditionally, so it would force `json_object` onto plain-text
   `PromptText` calls.
4. **config.go** — `DefaultModel` gains 4 cases; `llmProviders` allowlist gains 4 names
   (`TestLLMProvidersMatchExtract` enforces sync with `extract.ProviderNames()`).
5. **cost.go `priceTable`** — 4 rows, data-only, prices locked in S1 and operator-confirmed;
   a missing row already degrades to the warned fallback booking (QA R1), never blocking.
6. **Docs** — README Providers table +4; `spec.md` §3.2 structured-output table +4 rows
   (source of truth).
7. **Desktop** — zero code expected (`internal/service/provider.go`, `settings.go`,
   `keys.go` iterate the core registry). Verification pass only; any hand-copied provider
   list that surfaces is a broken window — fix to derive, on sight.

## Tasks

- **Task CC.1 — Spike, lock the table (0.5h).** ✅ Confirm per provider: default model (Gemini:
  flash family now at 3.5+, a bare gemini-3-flash may not resolve; also eyeball first-call
  json_schema fidelity — a 2025-10 forum thread reports the compat layer ignoring it on
  older flash models), `response_format` support, price per 1M in/out. Kimi is resolved
  (kimi-k3.1-pro, json_schema) — cheap re-confirm only. Edit this doc's table. No code.
  Done 2026-12-20: Gemini default is `gemini-3.8-flash` (not 3.5); all four base URLs, key
  paths, json modes and prices confirmed against the vendors' docs (sources in the table).
- **Task CC.2 — Registry + adapters + config (1h).** ✅ providers.go rows, BuildExtractor
  cases, `DefaultModel`, `llmProviders`. Update `TestProviders_CanonicalSet`,
  `TestBuildExtractor_ConstructsPerProvider`, `TestLLMProvidersMatchExtract` to the
  11-provider set. Rows appended (order is an observable surface).
- **Task CC.3 — json_object downgrade + schema-in-prompt (1.5h).** ✅ `JSONObjectOnly` field,
  both branches (wire format downgrade + schema doc embedded in the prompt), and tests
  asserting the wire shape *and* the prompt content (US-5, US-5b — the scripted fake alone
  cannot see prompt blind spots). `extract/json_object_test.go`.
- **Task CC.4 — priceTable rows + cost tests (0.5h).** ✅
- **Task CC.5 — docs (0.5h).** ✅ README provider table, spec.md §3.2 rows.
- **Task CC.6 — gates (0.5h).** ✅ `go test ./...` 42 s (≤ 2 min), `go test -race` clean on
  extract/config/cli (+ plugin/exec), `golangci-lint` clean on every touched package,
  `go vet`, `gofmt -l` blank.
- **Task CC.7 — desktop verification (0.5h).** ✅ `magpie-status` → `go build` + `go vet` +
  `go test -race ./internal/service/` green against the live 11-provider core; the
  Settings picker, Keys card, `ApplyDefaults` and `CostPreview` (metered, table-priced,
  over-cap flag) verified through the service layer for all four ids. Desktop code diff:
  none (a `ponytail` comment marks the deferred delegation — execution note 2).
- **Task CC.8 — operator live smoke, once each (~cents).** ⏳ NOT RUN — needs real keys and
  spends money. For each of gemini/deepseek/zai/kimi:
  `MAGPIE_<P>_API_KEY=… magpie scrape <url> --schema <s> --provider <p>` (defaults) →
  hand-check `magpie cache` `llm_calls`: `provider=<p>`, cost from the table. Watch the two
  spike observations above (Gemini `strict:true`; Kimi reasoning tokens).

## Deliverables

Core-only diff in `magpie/`: `extract/providers.go`, `extract/openai.go`, `extract/cost.go`,
`config/config.go` (+ their `_test.go`), `README.md`, `spec.md` §3.2, these two plan docs.
Plus what US-4 and the gate runs required (see Execution notes): `cli/shared.go` + its five
`keyHint` call sites, `cli/search.go`, new test files `extract/json_object_test.go`,
`cli/providers_cc_test.go`, `cli/main_test.go`, and `plugin/exec/exporter.go`.
Desktop: no code diff (expected; the `apiKeyEnv` delegation rides the pin-bump commit).
Site: provider-count copy rides the parked release.

## Exit Criteria

- 11 providers on every surface, canonical order, derived from the one registry.
- No `json_schema` on the wire to json_object-only providers, and their prompts carry the
  schema doc; `PromptText` never sends `response_format`.
- Hermetic suite green within budget; race + lint clean.
- `llm_calls` identity + cost verified twice: fake-server tests, operator live smoke.

## Non-goals

Vertex AI, the z.ai Coding-Plan endpoint, Kimi's CN base, per-provider model-listing
endpoints, streaming, subscription reuse of any kind, pricing automation, new Go deps,
any desktop code.

## Execution notes (2026-12-20)

What the build found beyond the plan's deliverables list — each reversible, each verified:

1. **US-4 needed a CLI change the plan didn't list.** The exit-7 hint was generic
   (`MAGPIE_* env`); naming the exact variable needed the derivation exported from
   `config` (`KeyEnvVar`, the one home `APIKey` and `set-key` now share) and
   `cli.keyHint(err, provider)` taking the resolved provider. Known ids get the exact
   variable + `set-key <id>`; ""/`auto`/a typo keep the historical generic text.
2. **The desktop's deferred line.** Exporting `KeyEnvVar` made `keys.go`'s hand-copied
   derivation a duplicate — but it cannot be swapped now: desktop CI and `release.yml` run
   `build/tagged-core.sh`, which drops the `replace` and compiles against the `go.mod` pin
   (`v0.1.33`), where `KeyEnvVar` does not exist. The delegation lands **in the pin-bump
   commit** (`.pi/prompts/release-core.md` step 4), together with a `zai →
   MAGPIE_ZAI_API_KEY` row in `settings_test.go`'s env-name loop. Until then a `ponytail`
   comment in `keys.go` names the trigger. No provider logic changed there — the four ids
   reached Settings/Keys with zero other desktop code, as the plan expected.
3. **A pre-existing test-hermeticity hole, widened then closed.** `config.APIKey` falls
   back to the OS keyring, and `TestSetKey_DashMessage` wrote `"bogus"` into the real
   Secret Service on a desktop session (then the keyless tests found it and dialed the
   real vendors; the next run's `TestAutoProviders_Order` saw `opencode-go` as keyed).
   `cli/main_test.go` now installs go-keyring's in-memory mock for the whole cli test
   binary (`scrape/search_internal_test.go` already did this for its own tests); the
   polluted slots were removed. Lesson for every package that resolves keys: mock the
   keyring, don't rely on the operator's being empty.
4. **Two gate failures that predate this phase**, both reproduced on a pristine `HEAD`
   export: `build/TestBuild_FixtureMarker` (cold module cache — fixed by `go mod download
   all`, the step CI runs and the bootstrap doc omitted; doc fixed) and
   `plugin/exec/TestExport_FailureAttribution` (a real bug: the broken-pipe error path
   dropped the child's stderr, so the test only passed when the child lost a race; the
   path now quotes stderr like the nonzero-exit path).
5. **`golangci-lint` was absent** from this fresh machine and from the bootstrap doc.
   Installed the CI-pinned v2.13.2 (`~/.local/bin`); doc fixed. Note: v2.13.2 cannot
   typecheck this machine's custom toolchain's stdlib export data (v5) — it exits 0 with
   typecheck noise; v2.16.0 loads it and is clean on every touched package. One
   pre-existing finding under v2.16 only (`core/pipeline_test.go:108`, errcheck on
   `case <-done:`) is left for the day CI bumps the linter — fixing it wants a decision
   on what `Run` returns on cancel.
6. **`AutoProviderOrder` (scrape/prompt.go) is deliberately unchanged** — it is a curated
   fallback preference for `--provider auto`, not a registry copy; the four new vendors
   are opt-in until someone wants them in the auto ladder.
7. **priceTable re-confirmed and completed (2026-12-20, operator request).** The table had 9
   rows; every vendor's current per-token catalogue was re-read from its own pricing page
   (sources in `extract/prices.go`) and the table now holds ~98 ids: OpenAI 24 (+ the Zen-served
   codex ids), Anthropic 14, Google 12, DeepSeek 3, z.ai 9, Kimi 3, OpenRouter's default, and
   Zen's own 18. Booking rules are stated once in the file header (higher list rate across
   promo/peak and providers; standard prompt-size tier; no speed tiers; retired/limited models
   omitted). Notable before/after: `gpt-5.2` (the codex default, $1.75/$14 direct) and Zen's
   `claude-sonnet-4-6` default took the $2/$10 fallback — the former under-counted output by 40%.
   `TestDefaultModels_Priced` is now registry-wide: every metered provider's default has a row.
8. **`extract.ProviderPricing(provider)` — the per-provider view for tooltips.** The data is
   ordered per-vendor groups (flagship first); `priceTable` is derived from them (same id in two
   groups → higher rate per component, the rule above expressed as data). The API returns
   `{Billing metered|usage|flat|local, Note, Models}` for every registry provider; Zen lists
   only its exclusive ids and points to the vendor providers for the shared families (its
   catalogue overlaps them at list price; duplicating 40 rows would drift). The desktop shows it
   as each provider chip's / the footer select's tooltip (`ProviderDTO.pricing`, desktop branch
   `pricing-tooltip`) — that desktop change needs the core tag + pin bump first, like the
   `apiKeyEnv` delegation.
9. **`zai-coding` — the GLM Coding Plan as a flat-rate provider (operator decision 2026-12-20,
   "should be both").** The plan's non-goal is lifted: a twelfth registry row rides
   `https://api.z.ai/api/coding/paas/v4` (the Pi / Claude Code tier pi itself uses), same GLM-5.x
   models and `json_object` wire shape as `zai`, `IsFlatRateProvider` → $0 booked, cost caps
   don't apply (the `opencode-go` class). Separate id, never a silent route, because z.ai's
   terms limit the plan "to use within officially supported tools" and magpie is not on that
   list — README and spec say so; use is the user's call. Keys are product-bound at z.ai
   (plan keys and pay-as-you-go keys "are not interchangeable"), so `MAGPIE_ZAI_CODING_API_KEY`.
