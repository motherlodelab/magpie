# api/testdata

## openapi.json

The golden for `GET /openapi.json` — magpie's own OpenAPI 3.1 document,
built from the route table. Regenerate with `go test ./api/ -update` and
hunk-review the diff: a golden change is a contract change.

## firecrawl-v2-shapes.json

What `--compat firecrawl` validates every `/v2/*` response against.

- **Upstream:** `github.com/firecrawl/firecrawl-docs`, `api-reference/v2-openapi.json`
  (the docs repo is the only upstream — `firecrawl/firecrawl` deleted its own
  `apps/api/*openapi*.json` on 2026-11-16).
- **Commit:** `fc04a1cc5d2a090bac4f603c25f7b5d2fb11bb51` (2026-12-23).
- **Fetched:** 2026-12-27.
- **Licence:** **none upstream** — `gh api repos/firecrawl/firecrawl-docs`
  reports `license: null`; there is no LICENSE file. **No licence file
  upstream; shapes transcribed from the published reference, not copied.**
  This file carries field names, types, required-ness, enum values and
  defaults only — the API's facts. Every `description`, `example` and
  `title` string was dropped; `$ref`s are resolved inline; cycles are cut.
  The single description string in it is magpie's own.
- **Drift:** upstream edits the file weekly. A change in the SDKs'
  behaviour is investigated by re-reading the pinned commit first; a
  re-pin is a deliberate commit that updates this README and the file
  together, hunk-reviewed like a golden.

Two transcription notes. `POST /scrape`'s 200 is upstream a `oneOf` of
`ScrapeResponse` and a provider-only `AlexandriaScrapeResponse` (a
third-party-data product magpie never serves); the artifact keeps the
`ScrapeResponse` branch only — the Alexandria tree also carried structures
that are not valid JSON Schema under 2020-12. Branches deeper than 24
levels are cut to `true` (accept anything) rather than transcribed.

Layout: `paths` holds each in-scope operation's declared response
schemas by status code (the structural form of the upstream file —
OpenAPI 3.0.0, server-relative paths; the `/v2` mount prefix is stripped
by the test resolver). `x-request-facts` is magpie's summary of the
request side the mapping relies on: the required keys, the fields the
compat layer maps, and the enum values it confirms.

Two facts the compat layer depends on, both confirmed against the pinned
commit:

- `DELETE /crawl/{id}` returns `{"status":"cancelled"}` (not a `success`
  object); its 404 and 500 carry `{error}` alone.
- `POST /map` returns `links` at the top level (not under `data`).

One fact the published schema does **not** carry, found by the operator
SDK smoke (criterion 9): **both official SDKs refuse `GET /crawl/{id}`
without `success:true`** — `firecrawl-py` 4.63.0
`v2/methods/crawl.py::_parse_crawl_status_response` does
`if not response_data.get("success"): raise FirecrawlError(...)`, and
`@mendable/firecrawl-js` 4.61.0 `getCrawlStatus` does
`if (res.status !== 200 || !res.data?.success) throwForBadResponse(...)`.
`CrawlStatusResponseObj` at `fc04a1c` lists no `success` and no
`additionalProperties: false`, so magpie emits `success:true` beside the
documented keys (additive; the response still validates). The SDKs are the
contract this mount exists for.

One drift recorded against the plan's "confirm" markers: at this commit
`ScrapeOptions.formats` lists only typed objects
(`{"type":"markdown", …}`, 22 variants) — the plain-string branch the
SDKs send (`"formats":["markdown"]`) is **not** in the published schema.
magpie accepts both (Postel: liberal in what we accept from SDKs we do
not control); the mapping test pins the string branch and the action
`type` enum (`wait`, `screenshot`, `click`, `write`, `press`, `scroll`,
`scrape`, `executeJavascript`, `pdf`) against `x-request-facts`.
