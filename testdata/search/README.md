# Search Provider Fixtures & Pagination Parameters

Verified against current vendor API documentation on **2026-12-28**.
Existing single-page fixtures (`brave.json`, `serper.json`, `serpapi.json`,
`exa.json`, `searxng.json`, `duckduckgo.html`) are preserved untouched for
single-query regression tests; `*_page2.*` / `*_multi.*` / `*_capped.*`
fixtures document multi-page and capped responses.

| Provider | Method & Endpoint | Page Size | Pagination Parameter | Vendor Cap / Notes | Documentation URL |
| :-- | :-- | :-- | :-- | :-- | :-- |
| `brave` | `GET /res/v1/web/search` | 20 (`count` max 20; >20 is HTTP 422) | `offset` (0-based page index, `0..9`, default `0`) | Max 10 pages (200 hits). Single-page requests (`limit <= 20`) omit `offset`; multi-page requests pass `offset=0, 1, 2, ...` with `count <= 20`. | https://api-dashboard.search.brave.com/app/documentation/web-search/query |
| `serper` | `POST /search` (JSON) | 20 (`num`) | `page` (1-based page number, `1, 2, ...`, default `1`) | Single-page requests (`limit <= 20`) omit `page`; multi-page requests pass `num <= 20` and `page: 1, 2, ...`. | https://serper.dev |
| `serpapi` | `GET /search?engine=google` | 20 (`num`) | `start` (0-based result offset: `0, 20, 40, ...`) | Single-page requests (`limit <= 20`) omit `start`; multi-page requests pass `num <= 20` and `start` advancing by returned hit count. | https://serpapi.com/search-api |
| `searxng` | `GET /search?format=json` | server-defined (typically 10–20) | `pageno` (1-based page number, `1, 2, ...`, default `1`) | SearXNG has no per-page count parameter; multi-page requests advance `pageno=1, 2, ...` until `limit` is reached or a page yields no new hits. | https://docs.searxng.org/dev/search_api.html |
| `exa` | `POST /search` (JSON) | up to 100 (`numResults`) | none (single request up to 100 via `numResults`) | Covers the full `1..100` `SearchMulti` limit in one request; never pagination-capped for `limit <= 100`. | https://docs.exa.ai/reference/search |
| `duckduckgo` | `GET /html/` (HTML) | single page (~10–30) | none (stateless pagination unsupported; HTML next-page uses ephemeral form tokens) | Non-paginated backend. When `limit` exceeds a single page and fewer than `limit` hits return, `SearchMulti` returns the single page and reports the cell in `Capped`. | https://html.duckduckgo.com/html/ |
