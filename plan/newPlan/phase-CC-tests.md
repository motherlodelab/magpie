# Phase CC — Testing: Gemini + DeepSeek + z.ai + Kimi

**Scope:** `extract/` (registry rows, BuildExtractor cases, `JSONObjectOnly` +
schema-in-prompt, `priceTable`), `config/` (`DefaultModel`, `llmProviders`), `cli`/`cmd`
(help text, SetKey messages, exit-7 key gate, `--max-cost`), desktop (derive-verification
only — no code, no new frontend tests). No `mcp/` change: provider errors pass through
verbatim from BuildExtractor (no existing LLM-provider test there —
`TestMCP_SearchUnknownProvider` is search providers).
**Key Pattern:** fake every new provider endpoint with a header-**and-body-recording**
`httptest.Server` behind `MAGPIE_BASE_URL` (the existing `fakeProvider` pattern, extended);
pure table tests for registry/config/cost. No network, no keys, no subprocess, no goldens
touched.
**Dependencies:** stdlib `testing` + `net/http/httptest` only — no frameworks, no new deps.

---

## User Stories

| # | User Story | Validation Check | Pass Condition |
|---|-----------|-----------------|----------------|
| US-1 | As an operator, I want all four providers on every surface, so that CLI, MCP and Settings never disagree | `TestProviderHelp_ListsAll` (every `--provider` flag, all commands), `TestProviders_CanonicalSet` (11 rows, order), `TestLLMProvidersMatchExtract` | all 11 ids, canonical order, on every surface |
| US-2 | As an operator, I want each provider dialed at its own base URL, so page text never lands on the wrong API | `TestBuildExtractor_ConstructsPerProvider` extended: assert `BaseURL` per new case; fake server asserts `POST {base}/chat/completions` | base URLs byte-exact per the phase-CC table |
| US-3 | As an operator, I want accounting to attribute spend to the real provider, so invoices reconcile | fake + temp SQLite (`llm_calls`), existing `Log`-closure pattern | `provider` column == `gemini`/`deepseek`/`zai`/`kimi`, never `openai` |
| US-4 | As a user, I want a keyless run to fail loudly with the exact env var, so setup is self-explanatory | CLI exit-7 path per new provider + `SetKey` messages | message contains `MAGPIE_GEMINI_API_KEY`, `MAGPIE_DEEPSEEK_API_KEY`, `MAGPIE_ZAI_API_KEY`, `MAGPIE_KIMI_API_KEY` (keyEnvName derivation, dots impossible) |
| US-5 | As a user on a json_object-only provider (deepseek, zai), I want extraction to still be schema-valid, so I never see a 400 | wire-shape test: decoded body `response_format.type == "json_object"` when `JSONObjectOnly`; `json_schema` + `strictOK` preserved for strict-capable providers (gemini, kimi) | never `type: json_schema` on downgrade providers; strict path unchanged for the rest |
| US-5b | As a json_object provider's model, I need the shape in my prompt, so call 1 can produce the right fields — the scripted fake can't catch this (it returns the right shape regardless of prompt) | assert the recorded request's message content contains the schema doc (field names) when `JSONObjectOnly`; absent on the strict path (schema rides `response_format`, prompt stays lean) | schema present in deepseek/zai prompts; not duplicated on gemini/kimi/openai prompts |
| US-6 | As a text-path caller, I want plain prompts unaffected by the downgrade flag, so summaries never come back as forced JSON | `PromptText` with `JSONObjectOnly=true` against the recording fake | no `response_format` key on the wire at all |
| US-7 | As a user, I want drifted json_object output repaired, not fatal | fake returns schema-drifting JSON first, valid second (US-5b covers the prompt-content blind spot this fake cannot see) | repair loop converges: ≥ 2 calls, final record validates |
| US-8 | As an operator, I want default models costed from the table, so budgets meter real spend | `EstimateCost` table test per new default model + one unknown-model case | exact USD math from `priceTable` rows; unknown model warns + books fallback (QA R1 preserved — cap never bypassed) |
| US-9 | As an operator, I want `--max-cost` to meter the new providers, so ceilings hold | tiny-ceiling CLI test per new provider | aborts pre-call, 0 provider hits, exit 6 (they are metered — no flat-rate exemption) |
| US-10 | As a user, I want a typo'd provider to name the valid set, so mistakes self-correct | unknown-provider error assertion | exact `strings.Join(ProviderNames(), "|")` — 11 ids |
| US-11 | As a user, I want my provider/model choice to survive config round-trips | `DefaultModel` table + save/load round-trip of `extract_provider` per new id | defaults stable, round-trip byte-stable |
| US-12 | Operator, once each: live key smoke | one schema extract per provider; hand-check `llm_calls` | valid record, provider + cost row correct |

## Component Mock Strategy

Phase type: **Integration** (thin adapters over external APIs). Mock strategy in one
sentence: **fake every new provider endpoint with a header-and-body-recording
`httptest.Server` behind `MAGPIE_BASE_URL`, assert wire shape (path, Authorization Bearer,
`response_format` mode, body model) plus DB-side `llm_calls` rows — never a live key,
network call, or subprocess.**

| Component | Mock Strategy | What to Assert | User Story |
|-----------|--------------|----------------|------------|
| Registry / help / allowlist | No mock — pure table tests | 11 ids, canonical order, on every surface | US-1, US-10 |
| `BuildExtractor` cases | Constructor assertion (no dial — adapters are lazy) | `*OpenAIAdapter` with the phase-CC base URL, `Provider` id, `Log` attached | US-2, US-3 |
| json_object downgrade + schema-in-prompt | Recording fake; decode request body + messages | `response_format.type` per provider; `json_schema` absent on downgrade; prompt carries the schema doc; PromptText has none | US-5, US-5b, US-6 |
| Repair loop | Fake scripted: drift-then-valid JSON | ≥ 2 calls, final record validates | US-7 |
| Cost | Pure `EstimateCost` + fake returning no `usage.cost` | table-rate math; fallback warning path | US-8 |
| Key gate / SetKey | CLI-level tests, no server | exit 7 + exact env names in messages | US-4 |
| `--max-cost` | Fake + tiny ceiling | 0 hits, exit 6 | US-9 |
| Config | Pure round-trip on `t.TempDir()` | defaults + `extract_provider` stability | US-11 |

## Serial / parallel + gates

- `httptest` + `t.Setenv` suites stay **serial** (the stdlib panics on Setenv+Parallel);
  pure table tests *may* take `t.Parallel()` per testing.md — none of `extract/`, `config/`,
  `cli/` parallelize today (package convention), so the new ones follow suit rather than
  being the only parallel tests in a serial file.
- `-race` on `extract`/`config`/`cli`-touched packages; CI already runs full `-race`.
- Budget: added tests are sub-second — the ≤ 2 min suite budget is untouched.
- Flakes are bugs: fixed or deleted the same day, no retry wrappers.
- No golden files touched (no clean/extract format change).

## Update list (existing tests that must change)

- `extract/providers_test.go` — `TestProviders_CanonicalSet` (7 → 11 + order),
  `TestBuildExtractor_ConstructsPerProvider` (4 new cases + base URLs).
- `config/config_test.go` — `TestLLMProvidersMatchExtract` (auto via the literal),
  `DefaultModel` expectations.
- `cli/cmd_test.go` — `TestProviderHelp_ListsAll` (11 ids, canonical order, `summarize`
  included), `TestProvider_DefaultModels` (+4), `TestProvider_UnknownErrors` (exact 11-id
  set), `TestSetKey_DashMessage` (rewritten against the mocked keyring: write+read path and
  the failure message for every keyed provider). New: `cli/providers_cc_test.go` (US-3, 4,
  9 at the CLI seam), `cli/main_test.go` (`TestMain` mocking the OS keyring for the binary).
- `config/config_test.go` also gains `TestMain` (same mock: `Redacted()` → `APIKey` reads
  the real keyring otherwise), `TestKeyEnvVar`, `TestDefaultModels_Priced`,
  `TestSaveExtractProvider_RoundTrip`.
- No `mcp/` update — `agent_test.go`'s provider test is search-providers only
  (`TestMCP_SearchUnknownProvider`); the existing unknown-LLM-provider assertion is the
  `unknown` subtest in `TestBuildExtractor_ConstructsPerProvider` (extract/providers_test.go).
  An MCP-level LLM-provider error test would be **new** — add one only if the MCP seam ever
  re-maps errors (it passes BuildExtractor's through verbatim today).
- Docs, not code: README Providers table, spec.md §3.2 (4 new rows).
