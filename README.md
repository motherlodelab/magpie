# magpie

[![Go 1.26+](https://img.shields.io/badge/go-1.26+-blue.svg)](go.mod)
[![CGO-free](https://img.shields.io/badge/CGO-free-green.svg)](spec.md)
[![License: AGPL v3 or commercial](https://img.shields.io/badge/license-AGPL--v3%20OR%20commercial-blue.svg)](#license)

A fast, single-binary web scraper for humans and agents: fetch a page,
strip the boilerplate, and get clean Markdown — plus optional structured
extraction through any LLM provider. Pure Go, zero CGO, no runtime
dependencies.

```
fetch (static → challenge detect → optional real browser)
  → clean (boilerplate removal → GFM markdown + JSON-LD sidecar)
    → extract (schema-driven, provider-agnostic, cost-capped)
```

**Highlights:** SSRF-guarded fetching · TLS impersonation · proxy pool
with failover · bot-challenge detection · PDF support · sitemap mapping ·
scoped crawling · zero-LLM verticals · schema library · 16-tool MCP server · WASM plugins.

## Table of Contents

- [Prerequisites](#prerequisites)
- [Installation](#installation)
- [Quick start](#quick-start)
- [Usage](#usage)
  - [Command reference](#command-reference)
  - [Global flags](#global-flags)
  - [Environment variables](#environment-variables)
  - [Exit codes](#exit-codes)
  - [Providers](#providers)
  - [Page formats, PDF & screenshots](#page-formats-pdf--screenshots)
  - [Network & security](#network--security)
  - [TLS impersonation](#tls-impersonation)
  - [Search](#search)
  - [Deep research](#deep-research)
  - [Vertical credentials](#vertical-credentials)
  - [Bot challenges](#bot-challenges)
- [MCP server](#mcp-server)
- [Custom builds & WASM plugins](#custom-builds--wasm-plugins)
- [Development](#development)
- [Project layout](#project-layout)
- [Contributing](#contributing)
- [Credits](#credits)
- [License](#license)

## Prerequisites

- **None for prebuilt binaries** (single static binary, no CGO, no runtime
  dependencies); **Go 1.26+** if installing via `go install` or building
  from source
- **Chrome/Chromium** — only for `--render browser`, screenshots, and
  the `browser` test tag; everything else is pure Go. An installed
  Chrome, Chromium or Edge is used first (a snap Chromium is skipped: its
  confinement can't read the temp profile); with none installed, rod
  downloads a pinned Chromium (~150 MB) into `~/.cache/rod` on first use
- **API key** — only for LLM extraction or BYOK search providers;
  cleaning, mapping, crawling, verticals, and brand detection need none

## Installation

### Shell script (Linux / macOS)

Downloads the matching release archive, verifies its SHA-256 against
`SHA256SUMS`, and installs `magpie` to `~/.local/bin` (override with
`MAGPIE_INSTALL_DIR` or pin a version with `MAGPIE_VERSION`):

```bash
curl -fsSL https://magpiescraper.com/install.sh | sh
```

### Homebrew (macOS / Linux)

```bash
brew install motherlodelab/tap/magpie
```

### Scoop (Windows)

```powershell
scoop bucket add motherlodelab https://github.com/motherlodelab/scoop-bucket
scoop install motherlodelab/magpie
```

### Debian / Ubuntu (`.deb`) and Fedora / RHEL (`.rpm`)

Download the package for your architecture (`amd64` or `arm64`) and
`SHA256SUMS` from [GitHub Releases](https://github.com/motherlodelab/magpie/releases):

```bash
sha256sum -c SHA256SUMS --ignore-missing
sudo dpkg -i magpie_*_linux_amd64.deb     # Debian / Ubuntu
# or:
sudo rpm -i magpie_*_linux_amd64.rpm      # Fedora / RHEL
```

Both packages install `/usr/bin/magpie` alongside bash, zsh, and fish
shell completions.

### Docker / Podman

```bash
# Minimal image (Alpine, static binary, non-root)
docker run --rm ghcr.io/motherlodelab/magpie:latest scrape https://example.com --render static

# Browser image (Debian + Chromium + MAGPIE_CHROME_NO_SANDBOX=1, non-root)
docker run --rm ghcr.io/motherlodelab/magpie:browser scrape https://example.com --render browser
```

Versioned tags (`:vX.Y.Z`, `:vX.Y.Z-browser`) are published for every
release alongside multi-arch manifests (`linux/amd64`, `linux/arm64`).

### Go (`go install`)

```bash
go install github.com/motherlodelab/magpie/cmd/magpie@latest
```

### From source

1. Clone the repository:

   ```bash
   git clone https://github.com/motherlodelab/magpie.git
   cd magpie
   ```

2. Build:

   ```bash
   go build -o magpie ./cmd/magpie
   ```

3. (Optional) Verify the hermetic test suite passes with no network,
   browser, or keys:

   ```bash
   go test ./...
   ```

Verify any installation with `magpie version` and `magpie doctor`.
Cross-compile static binaries (Windows / Linux / macOS) with
`CGO_ENABLED=0` — see [Development](#development).

## Quick start

```bash
# Cleaned markdown only (no LLM call)
./magpie scrape https://example.com/article --render static

# Structured extraction
./magpie scrape https://example.com/product --schema testdata/extract/price.yaml \
  --provider openai --model gpt-4o-mini

# From stdin, no fetch
echo "$HTML" | ./magpie extract --schema testdata/extract/price.yaml --content-type html

# Config (keys redacted)
MAGPIE_EXTRACT_PROVIDER=ollama ./magpie config show
./magpie config set-key anthropic
```

API keys resolve as: `--api-key` flag > `MAGPIE_<PROVIDER>_API_KEY` env >
`MAGPIE_API_KEY` > OS keyring > config file. The flag and `MAGPIE_API_KEY`
are LLM keys: they apply to LLM providers only and never reach a search
engine, which needs its own `MAGPIE_<ENGINE>_API_KEY` or keyring entry.
(Dashes become underscores: `opencode-go` → `MAGPIE_OPENCODE_GO_API_KEY`.)

**Common use-cases:**

- `scrape` a news article to Markdown for archiving or summarising
- `scrape --schema` a product page to typed JSON for a price tracker
- `batch` 100 URLs to JSONL overnight with bounded concurrency
- `crawl` your docs site into an LLM-ready corpus (`--exporter-cmd`)
- `crawl --seeds-file` thousands of stores in one run — one resume id, one page budget
- `shopify` a store's whole catalog to JSONL in a handful of requests, zero LLM
- `serve` the whole pipeline to an AI agent over MCP

## Usage

### Command reference

Every command prints to stdout by default; pass `--out file` to write
to a file instead. Run `magpie [command] --help` for the authoritative
flag list.

#### `magpie scrape <url>` — fetch → clean → extract one URL

```bash
magpie scrape https://example.com/article --render static
magpie scrape https://example.com/product --schema price.yaml --provider openai --model gpt-4o-mini
magpie scrape https://example.com/page --page-format screenshot --viewport 1280x800 --out shot.png
magpie scrape https://example.com/docs --include '.main,.content' --exclude 'nav,footer'
magpie scrape https://example.com/app --suggest-api --page-format json   # list the JSON API behind the page, then scrape that URL
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--schema` | file path or library name | Extract structured data with this JSON Schema (yaml/json file, or a name from the schema library — see [`magpie schema`](#magpie-schema)) |
| `--render` | `auto\|static\|browser` | Fetch mode (`browser` launches real Chrome) |
| `--page-format` | `markdown\|llm\|text\|json\|html\|raw\|screenshot\|tables` | Page output shape (default markdown) |
| `--browser` | `chrome\|firefox\|safari\|edge\|ios\|chrome_android\|random` | TLS-impersonating fingerprint (static fetch only) |
| `--header-profile` | `default\|chrome\|firefox\|safari\|edge\|ios\|chrome_android` | Request header bundle (overrides the fingerprint's headers) |
| `--cookies` | `"a=b; c=d"` | Raw Cookie header value |
| `--include` / `--exclude` | CSS selectors (repeatable/comma-separated) | Scrape only matching subtrees / drop matching nodes |
| `--only-main-content` | flag | Main-content only (trafilatura already does this) |
| `--vertical` | `auto` or a name (`magpie vertical --list`) | Zero-LLM typed extractor instead of LLM/generic path |
| `--viewport` | `WxH`, e.g. `1280x800` | Screenshot page size (page-format screenshot only) |
| `--action` | DSL line (repeatable, see [Actions DSL](#actions-dsl)) | Browser interaction executed by rod before capture |
| `--actions` | path | Action file: one action per line, `#` comments (file lines run first) |
| `--capture-xhr` | Go regexp (repeatable) | Capture XHR/fetch response bodies the page loads into the `xhr` envelope array (caps: 50 × 64 KiB, truncated past cap; browser rendering only) |
| `--suggest-api` | flag | Rank the XHR/fetch JSON responses the page loads and list the top 5 API endpoint candidates in the `suggested_api` envelope key (same 50 × 64 KiB capture caps — a JSON API response over the 64 KiB capture cap is scored on its parsed prefix and tagged `truncated`; browser rendering only; when the page itself fails the quality gate (exit 8) the suggestions are still printed, to stderr) |
| `--cdp-url` | `ws://`, `wss://`, `http(s)://` endpoint | Drive a remote/already-running browser over CDP instead of launching one (no local download; overrides `MAGPIE_CDP_URL`; userinfo is redacted from errors) |
| `--block-assets` | flag | Refuse image/font/media requests on the browser path — faster, lighter renders (browser rendering only; `--render static` rejected) |
| `--full-page` | flag | The `screenshot` action verb captures the whole scrollable page instead of the viewport (`--page-format screenshot` is always full-page) |
| `--lang` | e.g. `fr-CA,fr;q=0.9` | Accept-Language header value (overrides the profile bundle; no control characters) |
| `--provider` / `--model` | see [Providers](#providers) | LLM provider + model for `--schema` extraction |
| `--format` | `json\|jsonl` (default json) | Envelope format |
| `--no-cache` | flag | Bypass the learned selector cache |
| `--out` | path (default stdout) | Write output to a file |

With `--suggest-api`, each `suggested_api` entry carries the endpoint `url`,
a `score`, the `items` count, the first object's `keys` and the `reasons` it
scored — so the next run is `magpie scrape <endpoint-url>`, extracting
stable JSON instead of a brittle DOM. Suggestions are observations only:
magpie never fetches a suggested endpoint for you; a re-run against one
goes through the normal fetch path and its SSRF guard like any URL.
`suggested_api` appears in the page-format `json` and markdown envelopes
only — a `--schema` or `--vertical` run is not a discovery run, so those
envelopes never carry it. Without the flag, every output is unchanged.

#### `magpie extract` — structured extraction from stdin/file, no fetch

```bash
echo "$HTML" | magpie extract --schema price.yaml --content-type html
cat page.md | magpie extract --schema price.yaml --content-type markdown
magpie extract --prompt "list every price mentioned" < page.md
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--schema` | file path or library name | JSON Schema to fill (mutually exclusive with `--prompt`; a library name — see `magpie schema` — works too) |
| `--prompt` | free text | Plain-text instruction; returns text, no schema |
| `--content-type` | `html\|markdown` (default html) | Input markup flavour |
| `--provider` / `--model` | `…\|auto` | LLM provider + model (`auto` tries the keyed providers in its ladder, then the local ones) |
| `--out` | path (default stdout) | Write output to a file |

#### `magpie schema` — vertical schemas + the schema library

Every built-in vertical has a formal JSON Schema (draft 2020-12,
`additionalProperties: false`): the exact record shape `magpie vertical`
returns for it, pinned by a contract test against each vertical's
fixtures. Print one, save it as a starting point, and manage the
**schema library** — plain `.json`/`.yaml` files in `<config dir>/schemas`
(next to `config.yaml`; `~/.config/magpie/schemas` on Linux/macOS,
`%APPDATA%\magpie\schemas` on Windows) that `--schema <name>` resolves on `scrape`,
`extract`, `crawl` and `cache heal`, and that the desktop app reads too. Names
are 1–64 lowercase letters, digits, `-` or `_`; each file is capped at 256 KiB.

```bash
magpie schema arxiv                               # print the schema (pretty JSON)
magpie schema arxiv --save arxiv-base             # ...and save it into the library to customise
magpie schema ls                                  # NAME / FIELDS / ERR per entry
magpie schema new product                         # starter schema with x-magpie hints to edit
magpie schema new paper --from arxiv              # a vertical's schema under your own name
magpie schema validate product                    # ok: N fields (M cacheable)
magpie schema validate product --record r.json    # also check a record; exit 1 + the validator's message
magpie schema draft "book title and price" --sample page.md --save   # LLM-drafted (needs a key)
```

| Form | Action | Exit |
| :-- | :-- | :-- |
| `<vertical>` | Print that vertical's JSON Schema; `--save <name>` also writes it into the library | 0; 2 unknown name (lists the valid ones) |
| `ls [--json]` | List the library — name, fields, error; a broken entry shows its error instead of hiding the rest. `--json` prints `[{name,path,text,fields,err}]` | 0 |
| `new <name> [--from <vertical>] [--replace]` | Save a starter object schema (or a vertical's) into the library | 0; 2 bad name, or the name exists without `--replace` |
| `validate <file\|name> [--record <file.json>]` | Compile a schema and report `ok: N fields (M cacheable)` (a field is cacheable when it is scalar-typed or carries a `jsonld_path` hint); with `--record`, validate the record and print the `jsonschema` error verbatim | 0 ok; 1 invalid |
| `draft "<description>" [--sample <file>] [--save] [--provider --model]` | Ask the LLM for a JSON Schema (`--max-cost` applies); `--save` stores it under a name derived from the schema's title | as `extract`: 7 missing key, 6 cost ceiling |

Library names are 1–64 lowercase letters, digits, `-` or `_`. The
`--schema` resolution rule, on every command that takes it: a value with a
path separator, a `.json`/`.yaml`/`.yml` extension, or one that names an
existing file loads from disk exactly as before; anything else is a
library name. A name that is neither a file nor a library entry is a
usage error (exit 2) that names the library.

#### `magpie batch [urls...]` — scrape many URLs, streaming

One record per URL as it finishes (completion order), with **no URL cap**
on the CLI — the MCP `batch` tool stays bounded at 100. Two modes:

- **Markdown** (no `--schema`/`--vertical`, zero LLM): each record is
  `{url,ok,title,markdown}`; a bad URL yields `{"ok":false,"error":…}` —
  never a whole-batch failure. `--format jsonl|json`.
- **Records** (`--schema` or `--vertical`): every page's extracted records
  stream as `{url, extracted}` in crawl's formats — `jsonl|json|csv|sqlite`
  — through the same writer (csv defuses formulas; `--out` is created on
  the first record). Per-URL errors go to stderr with a tally line.

```bash
magpie batch https://a.com https://b.com --format jsonl --out pages.jsonl
magpie batch --file urls.txt --concurrency 4
cat urls.txt | magpie batch --file - --render static
magpie batch --file urls.txt --schema product --vertical auto --format csv --out data.csv
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--file` | path (`-` = stdin) | URL list file, one per line; no line-count cap |
| `--concurrency` | int (default 8) | Max parallel scrapes |
| `--out` | path (default stdout) | Output path |
| `--format` | `jsonl\|json` (default jsonl), or `jsonl\|json\|csv\|sqlite` with `--schema`/`--vertical` | Output shape (csv/sqlite need records) |
| `--schema` | file path or library name | Extract records instead of markdown (see `magpie schema`) |
| `--vertical` | `auto` or a name | Zero-LLM typed extractor instead of the LLM (explicit ignores `--schema`) |
| `--render` | `auto\|static\|browser` | Fetch mode for all URLs |
| `--browser` | fingerprint (see scrape) | TLS-impersonating fingerprint |
| `--profile` | `default\|chrome\|firefox\|safari\|edge\|ios\|chrome_android` | Request header bundle (same set as scrape's `--header-profile`) |
| `--cookies` | `"a=b; c=d"` | Raw Cookie header value |
| `--header` | `"Name: value"` (repeatable) | Raw request header; wins over profile defaults |
| `--as` | profile name | Saved credential profile; explicit `--cookies`/`--header` win field-by-field |
| `--lang` | e.g. `fr-CA,fr;q=0.9` | Accept-Language header value |
| `--cdp-url` | `ws://`, `wss://`, `http(s)://` endpoint | Remote browser over CDP |
| `--provider` / `--model` | see [Providers](#providers) | LLM provider + model for `--schema` |
| `--include` / `--exclude` | CSS selectors | Scope every page the same way |
| `--only-main-content` | flag | Main-content only |

#### `magpie map <site>` — list sitemap-derived URLs, zero LLM

```bash
magpie map https://example.com            # one URL per line
magpie map https://example.com --format json  # {site, urls, truncated}
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--format` | `lines\|json` (default lines) | Output shape; over-cap listings set `truncated: true` |

BFS to depth 5, gzip + entity aware; partial results on dead children
or a 25 s budget, flagged `truncated`.

#### `magpie summarize <url>` — summarize one URL in ≤N sentences

```bash
magpie summarize https://example.com/article
magpie summarize https://example.com/article --max-sentences 1 --provider openai
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--max-sentences` | 1–20 (default 3) | Hard cap, enforced even when the model rambles |
| `--provider` / `--model` | `…\|auto` | LLM provider + model |
| `--out` | path (default stdout) | Write output to a file |

#### `magpie diff <url> --against <file>` — word-level page diff, zero LLM

```bash
magpie scrape https://example.com --out snapshot.md
magpie diff https://example.com --against snapshot.md   # -old +new word pairs
cat snapshot.md | magpie diff https://example.com --against -
```

Identical input prints nothing and exits 0. `--against` is required;
`-` reads the snapshot from stdin.

#### `magpie watch <url>` — monitor a page for changes, zero LLM

```bash
magpie watch https://example.com/pricing --every 1h                 # loop, Ctrl-C exits 0
magpie watch https://example.com/pricing --once                     # single check (cron mode)
magpie watch https://example.com/pricing --every 5m --webhook https://hooks.local/magpie
magpie watch https://example.com/pricing --every 1h --include '#price-box' --exclude '#ad-banner'
```

Every check stores a snapshot in the cache DB; on change the word-diff
prints (`changed=true old=… new=…`) and `--webhook` receives one inline
`POST {url, changed, old_hash, new_hash, diff}` (unsigned, with `webhook-id`
— stable per change — and `webhook-timestamp` headers) and persists the
delivery attempt in SQLite (`webhook_deliveries`). Silence on no-change,
exit 0 on change or not. `--once` is the cron/systemd-timer mode; loop mode
drains due pending deliveries between checks.
The first scoped check on an existing watch reads as a change because the
content hash now covers a narrower markdown snapshot.

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--every` | duration, e.g. `5m`, `1h` (**required**, floor 30s) | Check interval |
| `--once` | flag | Run one check and exit (loop skipped) |
| `--webhook` | URL | POSTed the JSON change payload (operator-chosen endpoint) |
| `--render` | `auto\|static\|browser` | Fetch mode |
| `--lang` | e.g. `fr-CA,fr;q=0.9` | Accept-Language override |
| `--include` / `--exclude` | CSS selectors (repeatable/comma-separated) | Watch only matching subtrees / drop matching nodes (exclude wins) |

#### `magpie webhook` — inspect, replay, and flush durable webhook deliveries

```bash
magpie webhook deliveries [--endpoint id] [--status pending|delivering|delivered|dead] [--limit 20] [--json]
magpie webhook replay <id>
magpie webhook flush [--wait 30s]
```

Every durable webhook delivery is recorded write-ahead in the SQLite cache
DB (`webhook_deliveries`) with a stable `msg_id` (`webhook-id` header) and
no stored signing secrets. `deliveries` lists rows newest-first; `replay`
requeues a delivery with the exact same `webhook-id` and attempts it
immediately; `flush` drains due deliveries up to `--wait` (printing
`nothing due` when the queue is empty). Target payload formatters are
available in the `webhook` library (`generic`, `slack`, `discord`, `teams`,
`pagerduty`).

#### List schemas — many records per page, zero LLM on warm cache

A product grid, a directory, a search-results page — one page, many
records. Wrap the repeating items in ONE array-of-objects property:

```yaml
type: object
required: [items]
properties:
  items:
    type: array
    x-magpie:
      item_selector: li.product-card   # optional: the repeating container
      dedup_key: url                   # optional: drop repeats by this field
    items:
      type: object
      required: [title, url]
      properties:
        title: {type: string}
        price: {type: number, x-magpie: {coerce: float}}
        url:   {type: string}
```

Cold, the first three pages pay for synthesis as usual and the engine
learns the **container** (`item_selector`, else the first repeating
ancestor whose count matches the item count on every sample) plus each
item field **scoped inside it** — then every later page yields all its
items with 0 LLM calls, one record per item: `crawl` writes one jsonl/csv/
sqlite/xlsx/parquet row per item (`records=` on the summary line is the
item count; repeated items are dropped at the sink and counted in
`duplicates=`), `scrape --format jsonl` prints one `{url, extracted}` line
per item, `--format json` adds `records` + `record_count`, and MCP
`scrape_url` returns `records`. A class-renamed redesign is healed without
an LLM call by relocating the container first (`cache inspect` shows the
`item:` block); a redesign that keeps nothing in common re-synthesizes —
fail-visible, as for single records.

Reach page 2 with the pagination verbs: `--action 'paginate button.next'`
follows a next control (one snapshot per page), `--action
'scroll-until-stable'` drains an infinite-scroll list (cumulative
snapshots); every snapshot is extracted and the items concatenated and
deduplicated (`dedup_key`, else exact match).

Limits (v1): a bare top-level `array` schema is rejected (exit 2 — wrap it
in an object property), one list per schema, item fields are CSS text only
(no `href`, no per-item JSON-LD), nested lists are not supported, and
top-level scalar fields on a list schema are not copied into item records.

#### Actions DSL — drive the browser before capture

`--action`/`--actions` (scrape) run rod interactions in order inside the
fetch session, then capture the final DOM. Actions force browser
rendering — `--render static` is rejected. One action per line; `type`,
`screenshot`, and `eval-js` take the rest of the line (spaces need no
quoting); `#` comments and blank lines are skipped; a single `wait` caps
at 30000 ms (use repeated `wait` lines). Malformed lines exit 2 naming
the verb and line number, before any I/O.

| Verb | Example | Action |
| :-- | :-- | :-- |
| `click` | `click #consent-accept` | Click the first matching element |
| `type` | `type #search unicode scraper` | Select-all + type text (replace semantics) |
| `scroll` | `scroll bottom` / `scroll 500` | To top/bottom, or by N pixels |
| `wait` | `wait 1200` | Fixed pause (≤ 30000 ms) |
| `wait-idle` | `wait-idle 5000` / `wait-idle` | Wait for network quiet (no request in flight for 500 ms), bounded by the budget — default 2000 ms, cap 30000 |
| `wait-for` | `wait-for .row:nth-of-type(30)` | Auto-wait until the selector exists (bounded by the fetch budget) |
| `screenshot` | `screenshot /tmp/shot.png` | PNG mid-flow — viewport, or the whole page with `--full-page` (**CLI-only** — rejected on MCP `scrape_url`) |
| `eval-js` | `eval-js () => { window.scrollTo(0, document.body.scrollHeight) }` | Run arbitrary JS, result discarded. The text must be a **function expression** — rod calls it via `.apply`, so a bare statement (`window.scrollTo(0, 500)`) fails with a TypeError |
| `select` | `select #country DE` | Choose an `<option>` by value, then by visible label; raises `input`+`change` (Puppeteer semantics) |
| `press` | `press Enter` | Press a key on the focused element — a named key (`Enter`, `Tab`, `Escape`, `ArrowDown`…) or a single character |
| `hover` | `hover .menu-item` | Move the mouse over the element (reveals hover menus) |
| `paginate` | `paginate button.next 10` | Snapshot the page, click the next control, repeat until it is absent or `[max-pages]` (default 10, 1–100) snapshots were taken — every snapshot is extracted, items concatenated and deduplicated |
| `scroll-until-stable` | `scroll-until-stable 10` | Scroll to the bottom, snapshot after each scroll (cumulative), stop when the page's HTML length and element count stop changing or after `[max-scrolls]` (default 10, 1–100) |

```bash
magpie scrape https://example.com/list --action 'click .load-more' \
  --action 'wait-for .row:nth-of-type(30)'
magpie scrape https://example.com/form --actions flow.txt --page-format screenshot --viewport 1280x800
```

Slow pages: after load the fetch waits for **network quiet** — no request
in flight for 500 ms — capped at 2 s (the old fixed settle, now the
ceiling), so a static page returns in ~0.5 s and a hydrating one gets the
time it needs; a long-polling page still returns at the cap. Add an
explicit `wait-idle <ms>` (or `wait`/`wait-for`) line for more. Actions
need the browser: rod launches Chrome on first use and keeps it **warm**
for the process — every browser read (scrape, batch, crawl escalation,
screenshots) runs in a fresh **incognito context** on that pool, so
cookies and storage never cross requests.

#### `magpie brand <url>` — brand surface as JSON, zero LLM

```bash
magpie brand https://example.com --out brand.json
```

Returns colors, fonts, logo, and favicon. Blocked pages fail loudly,
never empty. Only flag is `--out`.

#### `magpie probe <url>` — pre-flight a URL, zero LLM

```bash
magpie probe https://quotes.toscrape.com/            # eleven signals + the command to run next
magpie probe https://quotes.toscrape.com/ --json     # the full report as JSON
```

Three probe requests in the usual case — the page, its `robots.txt`, one
sitemap document; redirects and the fetcher's own challenge warm-up/retry
can add GETs, and a `file://` URL or an unreachable host makes one — never
a browser, never an LLM — and the report says
what the URL is and how to scrape it: status, content type, quality (`empty`,
`access-denied`, `login-required`, `unavailable`), bot-challenge vendor,
JS score, embedded data islands (JSON-LD, `__NEXT_DATA__`, `__NUXT__`),
`og:*` metadata, matching zero-LLM verticals, robots.txt, sitemap (its URLs —
at most 10 000, `"truncated": true` beyond that),
selectors cached for the domain, then the recommendation and a
copy-pasteable `command:`. Strategies: `vertical` (a typed extractor
handles the URL — and wins even over a bot challenge or a blocked page,
which then ride along as `alternatives`), `api` (the URL already returns JSON), `static`
(server-rendered HTML, or the content sits in an embedded data island —
`--render static` skips a needless browser launch), `browser` (bot
challenge, blocked or empty page, or a JS-rendered shell), `schema`
(cached selectors on this domain mean a 0-LLM `--schema` run; the probe
cannot know the schema file's path, so `command:` is the base run and the
`--schema <file>` to add rides in `alternatives`), `unreachable` (the fetch
itself failed).

Blocked, challenged and robots-disallowed pages are findings, not
failures: the probe exits `0` and prints them. Exit `1` only when the URL
could not be fetched at all (after printing the report); exit `2` for a
bad URL or a wrong argument count. The same report is the MCP `probe_url`
tool's output. Only flag is `--json`.

#### `magpie vertical` — zero-LLM typed extraction

```bash
magpie vertical --list                                   # all 29 extractors
magpie vertical https://arxiv.org/abs/1706.03762         # strict auto-dispatch
magpie vertical https://shop.myshop.com/products/hoodie --name shopify_product
magpie vertical https://example.com/anything --name og   # generic OG/meta, explicit only
```

| Flag | Action |
| :-- | :-- |
| `--list` | Print all registered extractors as JSON |
| `--name` | Extractor name (default `auto` = strict dispatch, no guessing) |

Built-in extractors: `arxiv`, `shopify_product`, `ecommerce_product`,
`github_repo`, `pypi`, `npm`, `crates_io`, `reddit` (permalink comment
trees via .json, depth 10 / 200 comments), `hackernews`, `youtube`,
`stackoverflow` (Stack Overflow + `*.stackexchange.com`, `superuser.com`,
`serverfault.com`, `askubuntu.com`, `mathoverflow.net`), `trustpilot`,
`dockerhub`, `huggingface`, `og`, `upwork_job`, `job_posting`, `event`,
`local_business`, `article`, `rss` (RSS 2.0 + Atom, cap 50), `etsy_listing`,
`woocommerce_product`, `substack_post` (via the same-origin posts API,
custom domains included), `dev_to_article`, `ebay_item`, `amazon_product`
(buy-box DOM on `.com`, `.co.uk`, `.de`, `.co.jp`), `wikipedia` (article
summary + infobox) and `pubmed` (NCBI E-utilities XML).

`og` — the permissive standards extractors `job_posting`, `event`,
`local_business`, `article` and `rss` — and `woocommerce_product` (any
shop with a `/product/` permalink) — are **OptIn**: they match every
(or every feed-shaped) URL, so they only fire with an explicit
`--name` — auto-dispatch never selects them, keeping the default scrape
output shape stable. The Phase W marketplace extractors
(`etsy_listing`, `ebay_item`, `amazon_product`) and the platform
extractors (`substack_post`, `dev_to_article`) are host-bound and
auto-dispatch.

#### `magpie shopify <store-url>` — stream a Shopify catalog, zero LLM

```bash
magpie shopify https://shop.example.com                      # one product per line, JSONL
magpie shopify https://shop.example.com --format json --out catalog.json
magpie shopify https://shop.example.com --max-pages 10         # first 10 pages only
```

Walks the storefront `/products.json` endpoint and prints the
`shopify_product` record for every product — `{title,vendor,price,type,images,url}`
(currency is omitted, never guessed) — with zero per-product fetches and
zero LLM calls. Keyless: no schema, provider or API key. Static fetch
only; no browser rendering.

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--limit` | int (default 250) | Products per page, 1..250 (Shopify's per-page ceiling) |
| `--max-pages` | int (default 50) | Page cap per store; a walk stopped here says so on stderr |
| `--format` | `jsonl\|json` (default jsonl) | One record per line, or one array |
| `--out` | path (default stdout) | Write records to a file |
| `--browser` | fingerprint (see scrape) | TLS impersonation for every request |
| `--lang` | e.g. `fr-CA,fr;q=0.9` | Accept-Language header value |

One small JSON request per 250 products; the walk ends on the first
short or empty page, or at `--max-pages` (a catalog that is an exact
multiple of `--limit` costs one extra, empty request). The summary line
goes to stderr — `shopify: N products, P pages, store HOST`, where `P`
is the requests actually made, followed by `shopify: --max-pages N
reached; the catalog may have more pages — raise --max-pages to continue`
when the cap ended the walk. JSONL streams, so a run that fails
part-way keeps the records it already wrote. A store with no catalog
(`/products.json` is a 404, or the site is not a Shopify store) exits 3.

#### `magpie crawl <url>` — BFS crawl + extract a site

```bash
magpie crawl https://example.com --schema page.yaml --out pages.jsonl
magpie crawl https://example.com/docs --schema page.yaml --path-prefix /docs \
  --include '**/docs/**' --exclude '**/api/**' --max-pages 50 --max-depth 3
magpie crawl https://example.com --schema page.yaml --exporter-cmd ./embed.sh
magpie crawl https://example.com --schema page.yaml --resume <run_id>
magpie crawl https://docs.example.com --corpus --max-pages 500 --out corpus.jsonl
magpie crawl --status <run_id>
# Many stores, one run: one run_id, one resume, one --max-pages budget
magpie crawl --seeds-file stores.txt --corpus --max-pages 20000 --out stores.jsonl
cat stores.txt | magpie crawl --seeds-file - --corpus --max-pages 20000
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--schema` | file path or library name (**required unless `--corpus`**) | Schema applied to every page (see `magpie schema`) |
| `--corpus` | flag | Schema-less corpus mode: one `{url,title,depth,markdown}` JSONL record per page with cleaned main-content text; zero LLM calls, no API key (jsonl only; mutually exclusive with `--schema`) |
| `--chunk` | flag (corpus only) | Split each page's cleaned markdown into RAG chunks — one `{url,title,heading_path,chunk_index,content,tokens,hash}` JSONL record per chunk. Sections split at ATX headings (fenced code excluded); `heading_path` is the heading chain to the section; a section past the budget becomes several chunks that share a tail overlap; sections are never merged. `hash` is the chunk content's sha256 |
| `--chunk-tokens` | int (default 512) | `--chunk`: per-chunk budget in tokens (chars ÷ 4, the package's token estimate), must be > 0 |
| `--chunk-overlap` | int (default 0) | `--chunk`: tokens the next chunk re-includes from this one's tail, ≥ 0 |
| `--seeds-file` | path (`-` = stdin) | Multi-store run: one absolute http(s) URL per line, replacing `<url>` (mutually exclusive with it and with `--status`); no line-count cap. On `--resume`, read only so the multi-seed budget warning stays active (seeds are never re-fetched) |
| `--format` | `jsonl\|json\|csv\|sqlite\|xlsx\|parquet` (default jsonl) | Output shape: jsonl/json stream (json is a single array, `[` on the first record); csv/xlsx/parquet are flat schemas only (columns = schema `required` then sorted; nested values error); xlsx is one sheet with inline strings; parquet takes column types from the schema (`integer`/`number`/`boolean`/string, all nullable) |
| `--out` | path (default stdout) | Write records to a file (jsonl/csv/xlsx/parquet are created on the first record, so an empty run leaves an existing file untouched; json still writes `[]`) |
| `--max-pages` | int (default 100) | Max pages to claim/fetch — the **global** budget across every `--seeds-file` seed; in the default mode seeds are claimed before sitemap expansions (in `--sitemap-only` the seed itself is never enqueued), expansions are interleaved round-robin across stores, and a multi-seed run cut short says so on stderr (`--resume` continues the pending rows; pass the same `--seeds-file` so the warning stays active) |
| `--max-depth` | int (default 3) | Max link depth from the seed |
| `--concurrency` | int (default 8) | Fetch workers |
| `--rate` | float (default 1) | Per-host requests/sec |
| `--same-host` | bool (default true) | Follow only same-host links |
| `--allow-subdomains` | flag | Also follow subdomains of the seed host |
| `--path-prefix` | e.g. `/docs` | Only follow links under this prefix |
| `--include` / `--exclude` | URL globs (`**` crosses `/`, `*` stays in one segment) | Scope filter; exclude wins |
| `--no-sitemap` | flag | Skip sitemap seed expansion |
| `--sitemap-only` | flag | Frontier = sitemap URLs only: no seed enqueue, no link-following; zero in-scope URLs exits 3; contradicts `--no-sitemap` (exit 2). With two or more seeds in `--seeds-file`, a store whose sitemap errors is skipped with a warning (the run fails with exit 3 only when every store comes up empty; a one-line file keeps the single-seed fatal error) |
| `--auto-throttle` | flag | Adaptive per-host pacing: delay ×2 on 429/5xx (cap 60s, `Retry-After` wins up to 5m), decay ×¾ on success toward the configured rate / crawl-delay floor (static fetch path only) |
| `--ignore-robots` | flag | Fetch despite robots.txt (prints a warning) |
| `--browser` | fingerprint (see scrape) | TLS impersonation for all fetches |
| `--lang` | e.g. `fr-CA,fr;q=0.9` | Accept-Language header value for all fetches |
| `--vertical` | `auto` or a name | Zero-LLM typed extractor for every page (replaces the selector path; an explicit vertical that does not match the seed exits 2 before any fetch; keyless) |
| `--render` | `auto\|static\|browser` | Page fetch mode: `browser` forces the browser for every page, `static` forbids escalation |
| `--cookies` / `--header` / `--as` | see scrape | Credentials riding every page fetch (static and browser), with the saved-profile precedence |
| `--cdp-url` | `ws://`, `wss://`, `http(s)://` endpoint | Remote browser for the browser path |
| `--action` / `--actions` | DSL line / file (see [Actions DSL](#actions-dsl--drive-the-browser-before-capture)) | Browser actions for every page — forces the browser path; `paginate`/`scroll-until-stable` snapshots feed the list extraction |
| `--status` | `run_id` | Print a run's status row + `pending/inflight/done/errors` counts instead of crawling (unknown id exits 4) |
| `--provider` / `--model` | see [Providers](#providers) | LLM provider + model |
| `--exporter-cmd` | program | Pipe each record as JSONL to its stdin, in addition to `--out` |
| `--resume` | `run_id` | Resume a checkpointed run |

Binary assets (pdf/images/video/fonts/archives) never enqueue; sitemap
expansion is scope-filtered and best-effort.

In a `--seeds-file` run every seed is handled on its own: each is
robots-checked, and a store whose `robots.txt` refuses is **skipped with
a stderr warning** while the rest of the run proceeds (exit 5 only when
*every* seed is blocked). Sitemap expansion is scoped against each seed
— under the default `--same-host`, one store's sitemap cannot pull in
another host — and `--max-pages` is the single page budget for the whole
run, so raise it to the total you want across all stores. In the default
mode seeds are enqueued before their sitemap expansions, so every store's
front page is **claimed** before any store's sitemap is walked, and the
expansions are interleaved round-robin across stores, so a run cut short
by `--max-pages` spreads its budget evenly (in `--sitemap-only` the seed
itself is never enqueued); when `--max-pages` cuts a multi-seed run short,
magpie says so on stderr and `--resume <run_id>` continues the pending
rows — pass the same `--seeds-file` on resume so the warning stays active
(a single-URL `--resume` is a one-seed run and stays silent by design).
Repeated lines and overlapping sitemaps are deduped.

#### `magpie search <query>...` — SERP search, optional scrape-through

```bash
magpie search "vector databases"                                              # duckduckgo, zero-key
magpie search "pricing" --provider brave --limit 5
magpie search "q1" "q2" --provider brave --provider exa --limit 50 --merge rrf # multi-query/engine fan-out
magpie search "launch" --scrape-top 3 --out results.jsonl                     # scrape first 3 hits
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--provider` | `brave\|serper\|serpapi\|searxng\|exa\|duckduckgo` (repeatable; default duckduckgo) | SERP backend(s) |
| `--limit` | int `1..100` (default 10) | Max hits per query and provider (paginates supported backends past one page) |
| `--merge` | `rrf\|interleave` (default `rrf`) | Merge strategy for multi-query/multi-provider search |
| `--scrape-top` | int (default 0) | Scrape the first N hits through the normal pipeline (page records embedded) |
| `--out` | path (default stdout) | Write hits to a file |

BYOK keys: `MAGPIE_BRAVE_API_KEY`, `MAGPIE_SERPER_API_KEY`,
`MAGPIE_SERPAPI_API_KEY`, `MAGPIE_EXA_API_KEY` (or `magpie config set-key
<engine>`); `--api-key` and `MAGPIE_API_KEY` never reach a search engine.
searxng needs only `MAGPIE_SEARXNG_URL`. Missing keys exit 7 with the
engine's own key hint.

#### `magpie research "<question>"` — deep research with verified citations

```bash
magpie research "When was Go 1.26 released and what changed?"          # plan prompt, then run
magpie research --yes --effort quick --max-cost 0.10 "…" > report.md   # no prompt, 10¢ cap
magpie research --yes --json --from 2025-01-01 --prefer-domain go.dev "…"
```

Plans the question into angles, searches, reads the top hits, extracts
facts (a claim plus an exact quote), and writes a report. Every quote is
checked by a Go substring match against the stored page before any model
judges it; the writer may cite only fact ids, which Go resolves into
footnotes pointing at the stored snapshot `(url, checked_at)`. URLs the
writer types are stripped. See [Deep research](#deep-research).

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--effort` | `quick\|standard\|deep` (default standard) | 1, 3 or 5 sub-researchers; 10, 45 or 100 tool calls |
| `--provider` / `--model` | provider list (default config) | Writer + extractor model; an empty `--model` is the provider's default |
| `--judge-provider` / `--judge-model` | default: the writer's | The verifier's judge (falls back to the writer with a warning if it fails) |
| `--allow-domain` / `--deny-domain` / `--prefer-domain` | domains (repeatable) | Read only / never read / rank up these domains and their subdomains |
| `--search-provider` | search backends (repeatable) | Default: the keyless ones (duckduckgo, plus searxng when `MAGPIE_SEARXNG_URL` is set). Keyed backends run only when named, so a generic `--api-key` never reaches a SERP vendor |
| `--from` / `--to` | `YYYY-MM-DD` | Drop facts whose page-stated date falls outside |
| `--yes` | bool | Run the drafted plan without the `Run this plan? [y/N]` prompt (required when stdin is not a terminal) |
| `--json` | bool | Print the whole report (plan, every fact with its verdict, unreadable pages, spend) |

The cap is the global `--max-cost` (default **$1.00** when unset): research
stops at 85% of it so the report still gets written. An estimate prints to
stderr before any spend. Ctrl-C before the plan is approved means "not
run"; once the run is under way, **Ctrl-C once** writes from what's
verified and **twice** stops (exit 1, facts kept in the run). Exit codes:
2 bad flags, 6 the write itself would pass the cap, 7 missing key.

#### `magpie run <recipe.yaml>` — recipes: a saved run, replayable

A **recipe** is a small, versioned YAML file that names one of the five
commands (`kind:`) and one value per flag, so the run you already know can
live in a repo and run identically in CI. Keys are the flag names in
snake_case (`max_pages` is `--max-pages`; the repeatable `--action` and
`--header` lines become the `actions` and `headers` lists). `magpie run`
calls the very command the flags would — nothing downstream is re-mapped,
so output is byte-identical and every exit code is the command's own.

```yaml
# .magpie.yaml
version: 1
kind: crawl
name: docs-corpus
description: ${SITE} docs as RAG chunks
url: ${SITE:-https://example.com}
corpus: true
chunk: true
max_pages: ${PAGES:-50}
format: jsonl
out: docs.jsonl
```

```bash
magpie run .magpie.yaml                       # same bytes as the equivalent flags
magpie run .magpie.yaml --var SITE=https://other.test --var PAGES=200
magpie run .magpie.yaml --dry-run            # {"kind","vars","options"} — no fetch, no cache DB
```

**Variables.** A scalar value may reference `${NAME}` or `${NAME:-default}`.
Overrides come from `--var NAME=value` (repeatable); a `vars:` block declares
defaults (`vars: {PAGES: "50"}` — defaults are literal values, not templates).
An undefined name and an `--var` the recipe neither references nor declares
are both refused (`recipe: undefined variable "PAGES" …`, `recipe: --var
PAGS is not used by this recipe`) — a typo in either direction stops the run.
Substitution happens on scalar values only, after the document is parsed, so a
variable can never add keys. A value is re-read as if written plain:
`max_pages: "${N}"` is an integer.

**Paths.** Input files resolve against the recipe file's directory — a
path-like `schema` (`../schemas/p.yaml`) and `seeds_file` — so the recipe
works from any cwd, like a Makefile; `out` resolves against the cwd you run
from, like a compiler's output. A library-name `schema` (`schema: product`,
see [`magpie schema`](#magpie-schema)) is never joined onto anything.

**Validation.** Everything the command checks before any fetch or file is
created runs first, with the command's own message and exit code: an unknown
key is `recipe: <kind>: unknown field "max_pages"` (exit 2), `version: 2` is
`recipe: unsupported version 2 (this binary supports 1)`, and a bad `format`
or a `watch` `every` below 30 s prints exactly what the flags would. Pipeline
failures keep their codes (robots 5, cost 6, key 7, quality 8). `--dry-run`
runs the same checks and prints the mapped options as one JSON object.

**Common keys** (every kind): `version` (**1**, required), `kind`
(`scrape`|`crawl`|`batch`|`watch`|`research`, required), `name`,
`description`, `vars`. The root globals stay global — `--config`,
`--cache-db`, `--max-cost`, `--api-key`, `--proxy-file` are flags, never recipe
keys (keys and machine-local paths don't belong in a committed file).

| Kind | Keys (· = required) |
| :-- | :-- |
| `scrape` | `url`·, `schema`, `vertical`, `render`, `page_format`, `format` (`json`\|`jsonl`), `out`, `no_cache`, `include[]`, `exclude[]`, `only_main_content`, `header_profile`, `as`, `cookies`, `browser`, `viewport`, `lang`, `actions[]`, `capture_xhr[]`, `suggest_api`, `cdp_url`, `headers[]`, `block_assets`, `full_page`, `provider`, `model` |
| `crawl` | `url` or `seeds_file` (exactly one), `schema` or `corpus`, `chunk`, `chunk_tokens`, `chunk_overlap`, `format` (`jsonl`\|`json`\|`csv`\|`sqlite`\|`xlsx`\|`parquet`), `out`, `max_pages`, `max_depth`, `concurrency`, `same_host`, `rate`, `ignore_robots`, `exporter_cmd`, `path_prefix`, `include[]`, `exclude[]`, `allow_subdomains`, `no_sitemap`, `sitemap_only`, `auto_throttle`, `browser`, `lang`, `vertical`, `cookies`, `headers[]`, `as`, `cdp_url`, `render`, `actions[]`, `provider`, `model` |
| `batch` | `urls[]`·, `format` (`jsonl`\|`json`\|`csv`\|`sqlite`), `concurrency`, `out`, `render`, `profile`, `browser`, `cookies`, `lang`, `include[]`, `exclude[]`, `only_main_content`, `schema`, `vertical`, `headers[]`, `as`, `cdp_url`, `provider`, `model` |
| `watch` | `url`·, `every`· (a duration ≥ 30 s), `webhook`, `once`, `render`, `lang` |
| `research` | `question`·, `effort` (`quick`\|`standard`\|`deep`), `provider`, `model`, `judge_provider`, `judge_model`, `allow_domain[]`, `deny_domain[]`, `prefer_domain[]`, `search_provider[]`, `from`, `to`, `json` |

A key the kind does not own is an error, never a silent ignore. Deliberately
**not** recipe keys: scrape/crawl `--actions` (file) — a recipe inlines
`actions`; crawl `--resume` and `--status` (operational, not a description of
the run); batch `--file` (the recipe *is* the URL list); watch `--include`
and `--exclude` (recipe v1 is frozen); research `--yes`
(implied — a recipe never prompts for its plan). Without `once`, a `watch`
recipe loops until Ctrl-C like the CLI; scheduling is cron/systemd/GitHub
Actions driving `once: true` (`every` is the loop interval, not a cron
expression). `header_profile` and `as` are different flags (request header
bundle vs saved credential profile) and keep their own names.

#### `magpie archive` — search and manage the local full-text archive

Every snapshot, crawl record, and finished research report is indexed into a
local SQLite FTS5 archive (`unicode61` diacritics folding, offline, zero LLM).

```bash
magpie archive search "price drop" --kind snapshot --limit 25 --json
magpie archive reindex --full
magpie archive stats
```

| Subcommand | Flags | Action |
| :-- | :-- | :-- |
| `search <q>` | `--kind snapshot\|record\|report`, `--run <id>`, `--limit N`, `--json` | BM25-ranked full-text search; `--json` emits one `{kind,url,run_id,checked_at,title,snippet,rank}` object per line |
| `reindex` | `--full` | Backfill pending documents to completion (`--full` rebuilds from scratch) |
| `stats` | — | Print `docs indexed`, `pending`, and `db bytes` |

#### `magpie serve` — serve the pipeline over MCP

```bash
magpie serve                                                  # stdio (Claude Desktop)
magpie serve --transport http                                 # loopback 127.0.0.1:8080
MAGPIE_SERVE_TOKEN=... magpie serve --transport http --addr 0.0.0.0:8089
magpie serve --transport http --addr 0.0.0.0:8089 --token-file /run/secrets/magpie.tok
```

| Flag | Values / default | Action |
| :-- | :-- | :-- |
| `--transport` | `stdio\|http` (default stdio) | MCP transport (HTTP = stateless Streamable HTTP) |
| `--addr` | addr (default `127.0.0.1:8080`) | HTTP listen address; non-loopback binds fail closed (exit 2) without a bearer token |
| `--token-file` | path | Read Bearer token from file (overrides `MAGPIE_SERVE_TOKEN`; warns if readable by group/others; no bare `--token` flag) |
| `--allow-origin` | origin URL (repeatable) | Allow additional `Origin` headers beyond loopback origins (foreign `Origin` headers return `403`) |
| `--api` | flag | Mount the REST API (`/api/v1/*`, `/openapi.json`) beside `/mcp` — HTTP transport only (exit 2 with stdio) |
| `--compat` | `firecrawl` | Add Firecrawl's v2 request/response shapes under `/v2/*` so the Firecrawl SDKs run against this server (requires `--api`) |
| `--max-jobs` | int (default 2) | Background jobs (async crawl/research, MCP `async: true`) that run at once; the rest queue |

HTTP mode exposes unauthenticated `GET /healthz` (`200 ok`) alongside `/mcp`
(and `/` alias) guarded by `Origin` validation and optional Bearer auth.
`crawl_site` runs synchronously to completion by default: keep MaxPages
bounded or use HTTP mode with generous client timeouts. Under `serve`,
`async: true` starts the crawl in the background registry (`--max-jobs`
at once) and returns `{run_id, status: "queued"}` at once — poll that
`run_id`. `--api` mounts the REST API beside `/mcp` (see
[REST API](#rest-api-serve---api)); `--compat firecrawl` adds Firecrawl's
v2 shapes under `/v2/*`. See [MCP server](#mcp-server) for the 16-tool list.

#### REST API (`serve --api`)

`magpie serve --transport http --api` mounts a JSON REST API beside `/mcp`
on the same loopback listener, behind the same Bearer/Origin guards (and
the same DNS-rebinding `Host` check — a loopback arrival naming a foreign
`Host` is `403` on every API path). `GET /openapi.json` is the OpenAPI 3.1
document, generated from the route table the server mounts, and
`GET /healthz` answers `ok`; both are unauthenticated (surface only: no
data, no secret). Requests are strict (an unknown field is a `400` naming
it) and capped at 4 MiB.

| Method | Path | Body → answer |
| :-- | :-- | :-- |
| POST | `/api/v1/scrape` | `url`, `schema`/`schema_name`, `render`, `page_format`, `vertical`, `actions[]`, `lang`, `headers[]`, `cookies`, `browser`, `profile`, `capture_xhr[]`, `suggest_api`, `cdp_url`, `proxy`, `timeout_ms` → the page record (markdown + `structured_data`, or `extracted` + `usage`, or `records` for a list schema) |
| POST | `/api/v1/crawl` | `url` xor `seeds[]`, `max_pages` (50), `max_depth`, scope globs, sitemap flags, `schema`/`schema_name` (none = corpus crawl), `vertical`, `render`, `actions[]`, `cookies`, `headers[]`, `cdp_url`, `lang`, `rate`, `concurrency`, `ignore_robots`, `wait` → `202 {id, run_id, status, status_url, events_url, records_url}` (+ `Location`); `wait:true` runs inline and answers `200` with the finished job |
| GET / DELETE | `/api/v1/runs/{id}` | the job (status, cancel flag, live `run` stats, `result` or `error` + `exit_code`) / cancel it (`202`; `409` once terminal; `404` unknown) |
| GET | `/api/v1/runs/{id}/events` | Server-Sent Events: `progress {done}`, `record {url, record}`, `done {run_id, pages_ok, pages_err, records}` or `error {message, exit_code}`; `: ping` every 15 s; ends at the terminal frame |
| GET | `/api/v1/runs/{id}/records` | `?offset&limit` (≤ 1000) → `{run_id, offset, limit, total, records:[{url, record, ts}]}` — a stable page of every extracted item |
| POST | `/api/v1/batch` | `urls[]` (≤ 100) + the scrape options, `schema`/`schema_name`, `vertical`, `as`, `provider`, `model` → `{results:[{url, ok, title, markdown, error?, extracted?, records?}]}` in input order |
| POST | `/api/v1/map` | `site` → `{site, urls[], truncated}` (sitemap-derived) |
| POST | `/api/v1/probe` | `url` → the pre-flight report (quality, challenge vendor, JS score, data islands, robots, sitemap, recommended strategy; zero LLM) |
| POST | `/api/v1/search` | `query`, `provider`, `limit`, `scrape_top` → `{query, hits:[{position, title, url, snippet?, page?}]}` |
| POST | `/api/v1/extract` | `content`, `content_type: html\|markdown`, `schema`/`schema_name` or `prompt`, `provider`, `model` → `{extracted or answer, usage, provider, model}` — no fetch |
| POST | `/api/v1/diff` | `url`, `previous_snapshot` → `{url, diff, changed}` |
| POST | `/api/v1/research` | `question`, `options` (provider, model, `max_cost_usd`, effort, sources, search) → `202` as above; the result is the cited report (a `run_id` summary if it exceeds 4 MiB) |

`/api/v1/crawl` has no `block_assets` (scrape-only today; a follow-up).

**Errors.** Every non-2xx native body is `{error:{code, message, exit_code}}`:
`message` is the pipeline error verbatim, `exit_code` the code the CLI
would exit with, and the HTTP status follows it — `400 validation`
(exit 2), `403 robots_blocked` (5), `402 cost_ceiling` (6), `412
missing_key` (7), `422 challenge`/`quality` (8), `504 timeout`, `404
not_found`, `409 conflict`, `500 internal`. A bad body is `400
bad_request`.

**Async flow.**

```bash
curl -s -X POST localhost:8080/api/v1/crawl -H 'content-type: application/json' \
  -d '{"url":"https://example.com/docs","max_pages":200,"schema_name":"product"}'
# {"id":"3f9c…","run_id":"a1b2…","status":"queued","status_url":"/api/v1/runs/3f9c…", …}
curl -s localhost:8080/api/v1/runs/3f9c…            # queued → running → completed, with live run stats
curl -sN localhost:8080/api/v1/runs/3f9c…/events    # SSE: progress… record… done
curl -s 'localhost:8080/api/v1/runs/3f9c…/records?offset=0&limit=1000'
curl -s -X DELETE localhost:8080/api/v1/runs/3f9c…  # cancel (queued: at once; running: cancel_requested → cancelled)
```

`--max-jobs` bounds the jobs that run at once (the rest queue). Jobs are
persisted in `cache.db`: a job left `queued`/`running` by a killed `serve`
reads `interrupted` after the restart, and `crawl --resume <run_id>` is the
way to finish it. A slow or absent SSE reader never slows a crawl — events
are dropped and the next delivered frame says how many.

**Firecrawl compatibility (`--compat firecrawl`).** Adds
`/v2/scrape`, `/v2/crawl`, `/v2/crawl/{id}`, `/v2/map`, `/v2/search` with
Firecrawl's v2 shapes, so a Firecrawl SDK runs against this server by
changing its base URL: Python `FirecrawlApp(api_url="http://127.0.0.1:8080")`,
JS `new FirecrawlApp({apiUrl: "http://127.0.0.1:8080"})` (with
`--token-file`, pass that token as the API key). Every option magpie
cannot honour is named in the response's `warning` — never silently
ignored. `/v1/*` is not mounted.

The request guards live in the `loopback` package so magpie-desktop's
in-app MCP server can apply the same Origin and Host checks.

#### `magpie build` — compile a custom binary with extra modules

```bash
magpie build --with example.com/rodfetcher@v1.2.0 --output magpie-custom
```

| Flag | Action |
| :-- | :-- |
| `--with` | Extra `module@version` (repeatable; bare paths rejected — they'd resolve to `latest`) |
| `--output` | Output binary path (**required**) |

Remote modules need network; the build is otherwise hermetic.

#### `magpie cache` — inspect and manage learned selectors

```bash
magpie cache inspect --domain example.com
magpie cache clear --domain example.com
magpie cache heal --domain example.com --schema page.yaml --seed-url https://example.com
```

| Subcommand | Flags | Action |
| :-- | :-- | :-- |
| `inspect` | `--domain`, `--schema-hash` | Show cached selectors + null rates |
| `clear` | `--domain` (default all), `--schema-hash` | Evict cached selectors |
| `heal` | `--domain` + `--schema` + `--seed-url` (all required), `--provider`, `--model` | Force re-synthesis for a domain |

#### `magpie config` — manage configuration and API keys

```bash
magpie config set-key anthropic                # masked TTY prompt, stores in OS keyring
printf '%s\n' "$KEY" | magpie config set-key anthropic --stdin
magpie config set max_cost 2.5                 # persist allowlisted setting in config.yaml
magpie config show                             # resolved config, keys redacted
```

| Subcommand | Action |
| :-- | :-- |
| `set-key <provider> [--stdin]` | Prompt (masked on TTY) or read stdin and store the provider key in the OS keyring |
| `set <key> <value>` | Persist an allowlisted setting (`extract_provider`, `model`, `render`, `format`, `cache_db`, `max_cost`, `no_cache`, `serve_transport`, `serve_addr`, `exporter_cmd`, `ollama_host`) in `config.yaml` while preserving comments (refuses `api_key` and unknown keys) |
| `show` | Print resolved config (keys redacted) |

#### `magpie version` — print version and build metadata

```bash
magpie version       # magpie <version> (<commit>, <os>/<arch>)
magpie --version     # magpie version <version>
```

### Global flags

Available on **every** command:

| Flag | Action |
| :-- | :-- |
| `--api-key` | LLM provider API key (overrides env/keyring; never sent to a search engine) |
| `--max-cost` | USD cost ceiling — abort before exceeding (flat-rate `codex`, `opencode-go`, `zai-coding`, `google-ai-ultra` exempt) |
| `--proxy-file` | Proxy pool file (sugar over `MAGPIE_PROXY_FILE`; overrides `MAGPIE_PROXY`) |
| `--config` | Config file path |
| `--cache-db` | SQLite cache DB path (default below) |

Shell completion: `magpie completion bash|zsh|fish|powershell`.

**Where data lives.** History, snapshots, research runs and `records/` sit in
one store, `cache.db`. New installs put it in the OS's data dir:
`$XDG_DATA_HOME/magpie` (default `~/.local/share/magpie`) on Linux,
`~/Library/Application Support/magpie` on macOS, `%LOCALAPPDATA%\magpie` on
Windows. An existing store under `~/.cache/magpie` (pre-v0.1.30) keeps
working where it is — it is never moved. `cache_db` in `config.yaml`,
`MAGPIE_CACHE_DB` or `--cache-db` choose another path.

### Environment variables

| Variable | Action |
| :-- | :-- |
| `MAGPIE_<PROVIDER>_API_KEY` | Key per provider, e.g. `MAGPIE_OPENAI_API_KEY`, `MAGPIE_ANTHROPIC_API_KEY`, `MAGPIE_OPENROUTER_API_KEY`, `MAGPIE_GEMINI_API_KEY`, `MAGPIE_DEEPSEEK_API_KEY`, `MAGPIE_ZAI_API_KEY`, `MAGPIE_KIMI_API_KEY`, `MAGPIE_ZAI_CODING_API_KEY`, `MAGPIE_BRAVE_API_KEY`, `MAGPIE_SERPER_API_KEY`, `MAGPIE_SERPAPI_API_KEY`, `MAGPIE_EXA_API_KEY`, `MAGPIE_OPENCODE_GO_API_KEY`, `MAGPIE_OPENCODE_ZEN_API_KEY` (dashes → underscores; provider ids never contain dots, hence `zai`) |
| `MAGPIE_API_KEY` | Fallback key for LLM providers only — search engines need `MAGPIE_<ENGINE>_API_KEY` |
| `MAGPIE_EXTRACT_PROVIDER` / `MAGPIE_PROVIDER` | Default LLM provider |
| `MAGPIE_MODEL` | Default model |
| `MAGPIE_MAX_COST` | Default USD cost ceiling |
| `MAGPIE_SCHEMA` / `MAGPIE_RENDER` / `MAGPIE_FORMAT` / `MAGPIE_OUT` | Defaults for the matching flags |
| `MAGPIE_CACHE_DB` | Default SQLite cache path |
| `MAGPIE_SERVE_TRANSPORT` / `MAGPIE_SERVE_ADDR` | Defaults for `serve` (`serve_addr` defaults to `127.0.0.1:8080`) |
| `MAGPIE_SERVE_TOKEN` | Bearer token for `serve --transport http` (overridden by `--token-file`; required for non-loopback binds) |
| `MAGPIE_EXPORTER_CMD` | Default for crawl `--exporter-cmd` |
| `MAGPIE_GOOGLE_ULTRA_CLIENT_ID` / `MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET` | Optional Google Desktop OAuth client credentials for `google-ai-ultra` (env overrides build-time `-ldflags`; requires a Google-allowlisted Desktop app client for `generative-language.peruserquota`) |
| `MAGPIE_OLLAMA_HOST` / `OLLAMA_HOST` | Remote Ollama host URL (e.g. `http://gpu-box:11434`; `/v1` appended automatically; precedence: `ollama_host` in `config.yaml` > `MAGPIE_OLLAMA_HOST` > `OLLAMA_HOST` > `MAGPIE_BASE_URL` > `http://127.0.0.1:11434/v1`) |
| `MAGPIE_BASE_URL` | Global override for provider base URL (fallback for `ollama` only when no Ollama host is configured) |
| `MAGPIE_PROXY` | Single proxy `http(s)://host:port` (becomes a 1-entry pool) |
| `MAGPIE_PROXY_FILE` | Proxy pool file (wins over `MAGPIE_PROXY`) |
| `MAGPIE_PROXY_STRATEGY` | `round-robin` (default) or `sticky-host` |
| `MAGPIE_SEARXNG_URL` | Self-hosted SearXNG instance (localhost/LAN allowed) |
| `MAGPIE_CDP_URL` | Remote browser CDP endpoint (`ws://`, `wss://`, `http(s)://`); `--cdp-url` wins when both are set |
| `MAGPIE_ALLOW_FILE=1` | Allow `file://` URLs (otherwise exit 2) |
| `MAGPIE_ALLOW_SESSIONS=1` | Opt-in for headless MCP (`scrape_url`, `crawl_site`, `batch`) and REST API (`POST /api/v1/scrape`, `/crawl`, `/batch`) requests carrying `session` (refused by default) |
| `MAGPIE_STRICT_SSRF` | Stricter SSRF posture when set |
| Standard `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` | Honored unless the MAGPIE proxy settings override/bypass |

API keys resolve as: `--api-key` flag (LLM providers) >
`MAGPIE_<PROVIDER>_API_KEY` env > `MAGPIE_API_KEY` (LLM providers) > OS
keyring > config file.

### Exit codes

| Code | Meaning |
| :-- | :-- |
| 0 | ok |
| 1 | runtime error |
| 2 | usage error — incl. non-public/SSRF-rejected URLs, proxy-pool config errors, a `--schema <name>` that is neither a file nor a library entry, an empty `archive search` query, an invalid embedding provider (`archive index`/`search`), an invalid selector pack (`cache import`), an invalid alert rule (`diff`), community registry rejections (insecure URL, invalid index, SHA256 mismatch, size exceeded, or missing entry), workspace sync safety rejections (secret refused, embedded Git credentials, or invalid bundle), a mis-shaped list schema (a bare top-level `array`, or nested arrays deeper than depth 2 — the message says to wrap the array in an object property), and `--vision` on a provider that does not support multimodal images (`extract.ErrVisionUnsupported`) |
| 3 | all-failed (batch/crawl) — incl. a store with no catalog (`magpie shopify`) and `cache heal` with fewer than 2 usable samples |
| 4 | partial success — incl. `crawl --status` with an unknown run_id |
| 5 | robots-blocked — aborts a single-seed crawl; in a `--seeds-file` run only when **every** seed is blocked (blocked seeds are otherwise skipped with a warning) |
| 6 | cost ceiling reached |
| 7 | credentials missing (`MAGPIE_*_API_KEY` incl. BYOK verticals such as `fec`, or S3 sync credentials `MAGPIE_SYNC_S3_ACCESS_KEY`/`MAGPIE_SYNC_S3_SECRET_KEY`), `cache heal` without an LLM extractor when deterministic relocation declines, OAuth sign-in required/unconfigured, or missing saved session (`session.ErrNoSession` — API-key hint, `magpie auth login google-ai-ultra`, or `magpie session ls`) |
| 8 | quality-blocked or format mismatch — incl. a bot challenge that survives the warmup retry + browser escalation (`fetch: bot challenge (cloudflare) on … [status 403]`) and a non-JSON response in `watch --jq` / `--json-diff` (`scrape.ErrNotJSON`) |

### Providers

`--provider` takes
`anthropic|openai|ollama|openrouter|codex|opencode-go|opencode-zen|gemini|google-ai-ultra|deepseek|zai|zai-coding|kimi`
(the list is derived from the one registry in `extract/providers.go`, so the
CLI, MCP and desktop Settings never disagree).

| Provider | Auth | Billing | Notes |
| :-- | :-- | :-- | :-- |
| `anthropic`, `openai` | API key | Metered, price table | Native structured output |
| `ollama` | none (local) | Free | The OpenAI adapter pointed at the local daemon (`http://127.0.0.1:11434/v1`); point at a remote daemon with `ollama_host` (`magpie config set ollama_host <url>`), `MAGPIE_OLLAMA_HOST`, or `OLLAMA_HOST` (`/v1` appended; falls back to `MAGPIE_BASE_URL`) |
| `openrouter` | `MAGPIE_OPENROUTER_API_KEY` | Metered, costed from `usage.cost` | Sends `provider.require_parameters` + Referer/Title so the schema is enforced, not a hint |
| `codex` | none — uses your logged-in Codex CLI | Your subscription | Shells out to `codex exec` (`--output-schema --ephemeral --ignore-user-config`); needs a current CLI, no API key, exempt from `--max-cost` |
| `opencode-go` | `MAGPIE_OPENCODE_GO_API_KEY` | Flat plan, exempt from `--max-cost` | Flat-plan traffic is monitored for abuse — extraction is tiny, but if in doubt use Zen |
| `opencode-zen` | `MAGPIE_OPENCODE_ZEN_API_KEY` | Pay-as-you-go credits (metered) | Same endpoints under `/zen/v1`; model prefix picks `/chat/completions` vs `/messages`; calls carry `x-opencode-session` + magpie UA |
| `gemini` | `MAGPIE_GEMINI_API_KEY` (AI Studio) | Metered, price table (`gemini-3.8-flash`) | Google's OpenAI compatibility layer; `json_schema` structured output. Ultra subscribers can use their monthly included Gemini API credits here today |
| `google-ai-ultra` | Google OAuth (`magpie auth login google-ai-ultra`) | Flat: Google AI Ultra third-party allowance, exempt from `--max-cost` | Pure-Go OAuth 2.0 + PKCE + RFC 9449 DPoP (`ES256`) over Google's Interactions API (`:createPerUserQuota`). Models: `gemini-3.5-flash-lite` (default), `gemini-4-hydrogen`, `gemini-4-neon`, `gemini-4-carbon`. Requires a Google-allowlisted Desktop app OAuth client; personal `@gmail.com` Ultra accounts only; requests follow Google's [Unpaid Services terms](https://ai.google.dev/gemini-api/terms#unpaid-services). Manage with `magpie auth login\|logout\|status` |
| `deepseek` | `MAGPIE_DEEPSEEK_API_KEY` | Metered, price table (`deepseek-flash`) | JSON mode is `json_object`-only, so the schema travels in the prompt and the validator + repair loop enforce the shape |
| `zai` | `MAGPIE_ZAI_API_KEY` | Metered, price table (`glm-5.4`) | Pay-as-you-go endpoint (`api.z.ai`, not the GLM Coding Plan one); `json_object`-only like DeepSeek |
| `zai-coding` | `MAGPIE_ZAI_CODING_API_KEY` | Flat: the GLM Coding Plan subscription, exempt from `--max-cost` | The Pi / Claude Code tier of z.ai on its documented endpoint (`api.z.ai/api/coding/paas/v4`); same GLM-5.x models and `json_object`-only wire shape as `zai`, $0 booked per call. **z.ai limits the plan to its listed tools and magpie is not on that list** — opt-in, at your own risk (account restriction is theirs to decide); the pay-as-you-go `zai` row is the ToS-clean default |
| `kimi` | `MAGPIE_KIMI_API_KEY` | Metered, price table (`kimi-k3.1-pro`) | Moonshot's international endpoint (`api.moonshot.ai`); `json_schema` strict output. K3.1 Pro always reasons and unlocks after a first top-up |

Claude models are reached via API key, OpenRouter, or Zen only — reusing
a Claude Pro/Max subscription token outside Claude Code is banned by
Anthropic. Zen `/responses`-only models are unsupported (different API
shape).

### Page formats, PDF & screenshots

`--page-format html|raw|screenshot`:

- `html` emits the cleaned, scope-applied document (PDFs: their markdown
  in a minimal `<article>` wrapper).
- `raw` emits the decoded response body untouched — the quality gate
  still runs, so a challenge page is a typed error, not raw garbage.
- `screenshot` captures a full-page PNG through a real browser
  (`--viewport WxH` sets the page size, `--out f.png` writes the file,
  otherwise base64 rides in `content`).

The quality gate, `Clean`, and `Render` never change for
`raw`/`screenshot` — the gate classifies before anything is emitted.

**PDF extraction:** `magpie scrape` on an `application/pdf` URL (or
`%PDF-` magic) returns one `## Page N` markdown section per page, titled
from the URL path stem, flowing through the same quality gate as HTML —
a text-less scan PDF is a typed `empty` quality error (exit 8), an
encrypted PDF is a loud error (never empty markdown). Crawl does not
follow `.pdf` links.

### Network & security

Every fetch (static, robots, crawl) goes through one guarded transport:

- **SSRF guard (default-deny):** only public `http(s)` hosts; loopback,
  private, link-local (cloud metadata), and multicast addresses are
  rejected before dialing — including on every redirect hop and again on
  the connected peer IP (DNS-rebind safe). Rejections wrap a typed
  sentinel and exit 2. `file://` URLs are gated behind
  `MAGPIE_ALLOW_FILE=1`.
- **Proxy pool — `MAGPIE_PROXY_FILE`** (wins over
  `MAGPIE_PROXY=http(s)://host:port`, which becomes a 1-entry pool; both
  win over the standard `HTTP_PROXY`/`HTTPS_PROXY` env, honored
  otherwise). One entry per line: `http(s)://`, `socks5://`/`socks5h://`
  (Tor on loopback works), or vendor-paste `host:port:user:pass`. `#`
  comments, blank lines skipped. Strategies via
  `MAGPIE_PROXY_STRATEGY=round-robin` (default) or `sticky-host`;
  `{{session}}` inside an entry resolves to a stable 8-hex token per
  target host (rotating-gateway sticky sessions). A dead entry (dial/CONNECT
  failure — never an HTTP 4xx/5xx, which is a page outcome) is skipped for
  60 s and the fetch fails over to the next; all entries dead is a loud
  error. `run_history.proxy` records the redacted `host:port` that served
  — credentials never appear in any error, log, or record. `--proxy-file`
  is a root flag sugar over the env. Tor caveat: the privacy path, not an
  unblocking path — Tor exits are widely blocked by CDNs. NO_PROXY
  bypasses the pool exactly like the single proxy.
- **Body cap:** 50 MB on the decoded stream, so gzip bombs are truncated,
  not downloaded.
- **Run telemetry:** `run_history` rows accumulate `fetch_pages`,
  `fetch_bytes`, and `fetch_ms` next to LLM tokens/cost; databases created
  before Phase D gain the columns automatically on open.
  A `watch` check records its row as `command='watch'`: a check is not a
  run, so run listings and activity skip it (rows from before v0.1.29
  stay `scrape`).
- **Prompt-injection stripping (default-on):** hidden text — inline styles
  `display:none` / `visibility:hidden` / `font-size:0` / `opacity:0`, the
  `hidden` attribute, and HTML comments — is stripped from every cleaned
  page before any consumer (LLM extraction, markdown, MCP) sees it. Invisible
  text is the classic LLM-agent injection vector; a page cannot hijack your
  agent through markup you never saw. `aria-hidden` and computed styles are
  deliberately out (precision); the only escape hatch is `--page-format raw`.
- **Remote browser (`--cdp-url` / `MAGPIE_CDP_URL`):** point scrape (browser
  fetches and screenshots) at a running Chrome/Chromium via CDP instead of
  launching one — farms and containers never pay the local download. Scheme
  must be `ws`/`wss`/`http(s)` (validated pre-I/O); endpoint credentials
  never appear in errors. A per-run proxy (`scrape.Options.Proxy`) is
  refused over CDP (the remote browser owns its egress), and the browser
  path refuses a proxy with credentials (`user:pass`) — Chromium's
  `--proxy-server` can't sign in; use an IP-allowlisted proxy for browser
  renders, or render static. Against CDP every request still gets its own
  incognito context, but what the remote browser owns outside a context —
  its profile, extensions, policies, other clients — is **shared** by all
  of them.

### TLS impersonation

**`--browser chrome|firefox|safari|edge|ios|chrome_android|random`**
(scrape, batch, crawl, MCP) swaps the stock TLS stack for a byte-exact
browser fingerprint: browser TLS ClientHello (JA3/JA4) *plus* matching
HTTP/2 framing (SETTINGS, WINDOW_UPDATE, pseudo-header order) and header
set. Sites that block the stock Go handshake pass. Notes:

- `random` picks uniformly among all six profiles once per process.
- Profiles govern the static fetch + header escalation only; browser
  rendering (`--render browser`) always launches real Chrome — a browser
  render is not a fingerprint profile.
- Headers come from the fingerprint profile, not `--header-profile` —
  a stale UA next to a fresh hello is itself a fingerprint tell. Set
  `--header-profile` explicitly to override; cleartext `http://` targets
  always use our header profiles (the impersonation transport only speaks
  TLS).
- Every security property holds: pre-dial SSRF check, redirect
  re-validation, peer-IP check, proxy policy (`MAGPIE_PROXY` tunnels
  browser connections via CONNECT; `NO_PROXY` bypasses), 50 MB cap.

### Search

`brave` (`MAGPIE_BRAVE_API_KEY`), `serper` (`MAGPIE_SERPER_API_KEY`),
`serpapi` (`MAGPIE_SERPAPI_API_KEY`), `exa` (`MAGPIE_EXA_API_KEY`) are
BYOK; `searxng` needs only `MAGPIE_SEARXNG_URL` (your self-hosted
instance, JSON format); `duckduckgo` (the default) needs nothing. Search
rides the same guarded transport — SSRF guard and proxy pool included,
with localhost/LAN endpoints allowed for the provider itself (it is
operator-configured; `MAGPIE_SEARXNG_URL` on 127.0.0.1 is the canonical
setup). SERP hit URLs always scrape through the strict pipeline. Missing
keys exit 7 with the set-key hint.

### Deep research

`magpie research` (and the MCP `research` tool) is research you can audit.
A **fact** is a claim plus an exact quote, pinned to the stored snapshot
`(url, checked_at)` it was read from. The verifier runs inline, per page:
a quote not found in the pinned page (case, whitespace, curly quotes,
dashes and markdown markers folded on both sides) or dated outside
`--from`/`--to` is dropped in Go, before any model sees it (a match must
sit at word and number boundaries: "supported" never matches inside
"unsupported", nor "Go 1.1" inside "Go 1.18"); the survivors
get one batched judge call (supported, softened to a narrower wording, or
dropped). A claim the extractor marks pivotal is searched for counter-
evidence and stands only with support from a second registrable domain
(contradicted ⇒ contested, both sides shown; single-source ⇒ "Per
<domain>: …"). The run's reads, facts and verdicts are stored in the
cache DB (`research_runs`, `facts`, `snapshots`), and History shows one row
per run. Research reads respect robots.txt: a disallowed page (or a host
whose robots.txt is unreachable) is listed as unreadable `robots`, and no
tool call is spent on it.

### Sessions

The `session/` package provides sealed login-session storage (OS keyring
primary with an AES-GCM `0600` `sessions.json` fallback) and RFC 6265
host-scoped cookie attachment. Interactive login capture stays in Magpie
Desktop; the CLI reads the same shared store via `magpie session ls` (metadata
only — cookie values never print), `magpie session rm <domain>`, and
`--session <domain>` on `scrape`, `crawl`, and `batch` (missing sessions exit 7
with `session.ErrNoSession`). Cookies are strictly host-scoped and re-evaluated
on redirect hops so a session for `example.com` never leaks to `other.com` or
unmatched subdomains. Headless MCP (`scrape_url`, `crawl_site`, `batch`) and
REST API routes refuse `session` by default unless `MAGPIE_ALLOW_SESSIONS=1` is
set in the server environment. Research login reads (`sources.sessions` +
`Job.Session`) remain a library surface.

### Vertical credentials

Two verticals accept optional credentials via env vars (absent vars = tokenless behavior, unchanged):

- **GitHub** — `MAGPIE_GITHUB_TOKEN` (a PAT): adds a bearer header to `api.github.com` calls, raising the rate limit 60 → 5,000 req/h. Create at github.com/settings/tokens.
- **Reddit** — `MAGPIE_REDDIT_CLIENT_ID`, `MAGPIE_REDDIT_CLIENT_SECRET`, `MAGPIE_REDDIT_UA` (all three required; partial config fails loudly naming the missing vars): app-only OAuth against `oauth.reddit.com` `.json`, the reliable path from datacenter IPs where anonymous requests are blocked. Create an app ("script" type) at reddit.com/prefs/apps; the UA must be namespaced: `<platform>:<app-id>:<version> (by /u/<name>)`.

Any other site whose login reduces to a static session header is covered by saved profiles: `magpie profile save <name> --cookies "a=b" --header "X-Token: …"`, then `magpie scrape <url> --as <name>` (explicit flags win field-by-field; `profile ls` masks secrets; the store is `<config-dir>/profiles.json`, 0600). LinkedIn is not supported and will not be: anonymous pages sit behind a login wall, its self-serve OAuth grants only your own identity, and its API terms forbid storing content.

### Bot challenges

Challenge-classified responses warm the cookie jar (homepage GET) and
retry once; a vendor-verified challenge that survives fails as a typed
`ChallengeError` naming `cloudflare`, `turnstile`, `datadome`, `awswaf`,
or `hcaptcha` (exit 8 under `--render auto` after one browser-escalation
attempt). Rich articles that merely mention "Just a moment" still clean
normally — detection is size-gated.

## MCP server

`magpie serve` exposes the pipeline to agents over the Model Context
Protocol: stdio for local clients, stateless Streamable HTTP for remote
ones. `crawl_site` runs synchronously to completion by default, returns a
`run_id`, and re-invoking it with that `run_id` reports stored status
without touching the extractor. Under `serve`, `async: true` starts the
crawl in the background Job Registry (`--max-jobs` run at once; stale
jobs from a killed process read `interrupted`) and returns
`{run_id, status: "queued"}` at once — the same `run_id` poll works, and
the crawl's records are kept (`GET /api/v1/runs/<job>/records` with
`--api`).

**Agent integrations:** `magpie init --client <claude-code|claude-desktop|cursor|windsurf|vscode|zed|cline|opencode|pi|codex>`
writes this config for you — it merges the `magpie` stanza into the client's
existing MCP config (other servers, keys, and TOML comments survive; existing
files are backed up once to `<path>.magpie.bak`; idempotent on re-run; no env
block, ever). Use `magpie init --all` to configure all detected installed
global clients (`--dry-run` previews without writing), `magpie init --check`
to verify configured files, binary, and MCP handshake, or `--client generic` to
print the generic stanza:

```json
{ "mcpServers": { "magpie": { "command": "/abs/path/to/magpie", "args": ["serve"] } } }
```

OpenCode uses the V2 `mcp.servers` nested object (`{"mcp":{"servers":{"magpie":{"type":"local","command":["/abs/path/to/magpie","serve"]}}}}`); legacy V1 `mcp.<name>` entries are still recognized by `magpie init --check` and `magpie doctor`. UI callers that inspect remote/HTTP entries use `clients.RemoteURL`.

Ready-made agent skills live in [`skill/`](skill/) — start with the umbrella
[`skill/magpie-web-scraping/SKILL.md`](skill/magpie-web-scraping/SKILL.md) plus
seven per-capability skills (`magpie-scrape`, `magpie-crawl`, `magpie-map`,
`magpie-search`, `magpie-watch`, `magpie-research`, `magpie-verticals`) covering
CLI verbs, the 16 tools below, and zero-LLM-first guidance for skill-compatible
runners (Claude Code, Cursor, Pi, …).

| Tool | Action |
| :-- | :-- |
| `scrape_url` | Fetch → clean → extract one URL (schema optional; `actions` DSL lines and `lang` accepted — the `screenshot` action verb is CLI-only) |
| `crawl_site` | Crawl a site, or poll a previous run via `run_id` (with progress) |
| `extract_structured` | Extract from HTML/markdown, no fetch (schema) or plain text (prompt) |
| `get_cached_selectors` | List cached selectors for a domain |
| `batch` | Scrape ≤100 URLs with bounded concurrency (markdown only, zero LLM) |
| `map` | List sitemap-derived URLs for a site |
| `summarize` | Summarize one URL in ≤N sentences |
| `diff` | Word-level diff of a URL vs a previous snapshot |
| `brand` | Brand colors, fonts, logo, favicon (zero LLM) |
| `list_extractors` | List zero-LLM vertical extractors |
| `vertical_scrape` | Extract one URL with a named vertical (zero LLM) |
| `get_vertical_schema` | JSON Schema (draft 2020-12) of a vertical's record — the exact shape `vertical_scrape` returns (zero LLM) |
| `search` | Search the web via BYOK/no-key SERP providers, optionally scrape the top hits |
| `research` | Deep research: plan, search, read, verify every quote against a stored snapshot, write a cited report (`max_cost_usd` cap, at most the server's `--max-cost`, default $1; poll with `run_id` alone — the first progress message carries it) |
| `probe_url` | Pre-flight a URL before `scrape_url`: quality, bot-challenge vendor, JS score, data islands, matching verticals, robots.txt, sitemap, cached selectors + the recommended strategy and `magpie scrape` command (zero LLM, zero browser; a fetch failure comes back as `strategy: "unreachable"`, never a tool error) |
| `archive_search` | Full-text search stored snapshots, crawl records, and research reports in the local SQLite FTS5 archive (offline, zero LLM; optional `kind`, `run_id`, `limit`) |

On a page that fails the quality gate, `scrape_url` with `suggest_api: true` still returns an error result (`isError`), carrying the endpoints as `suggested_api` (structured content) and as `suggested_api:` lines in the error text.

HTTP mode: `magpie serve --transport http --addr 127.0.0.1:8089`.
Details: `magpie serve --help`.

**Self-hosted server & automation templates:**
- Headless server guide (systemd, launchd, WinSW/NSSM, Docker Compose + Prometheus `/metrics`, Caddy/nginx TLS): [`docs/server.md`](docs/server.md) and [`deploy/`](deploy/).
- Production DB exec-exporters (PostgreSQL `COPY`, Supabase PostgREST, DuckDB Parquet, S3/R2): [`examples/exporters/`](examples/exporters/README.md).
- Automation & AI workflow templates (n8n, Dify OpenAPI 3.0.3, LangFlow): [`examples/integrations/`](examples/integrations/README.md).

## Custom builds & WASM plugins

Compile-time modules register via `core.RegisterModule` in `init()` and
ship inside custom static binaries:

```bash
magpie build --with example.com/rodfetcher@v1.2.0 --output magpie-custom
```

`--with` must be `module@version` (bare paths are rejected — they would
silently resolve to `latest`). Remote modules need network; the build is
otherwise hermetic.

Untrusted `.wasm` transforms run in a wazero sandbox: exactly four host
functions (`magpie_log`, `magpie_get_input`, `magpie_set_output`,
`magpie_config_get`), WASI with zero preopened dirs (no filesystem,
sockets, or env), version-gated against `core.CoreAPIVersion`. Guests
export `magpie_api_version` and `run`. Full ABI contract:
`plugin/wasm/host.go`. TinyGo and Rust guests work (both import
`wasi_snapshot_preview1`, which is linked but capability-free).

## Development

```bash
go test ./...                                  # hermetic: no network, browser, or keys
go test -tags browser ./fetch/ -run 'TestRodSmoke|TestUTLS'  # needs Chrome + network; skips otherwise
go test ./clean/ -update                       # regenerate markdown goldens
go test ./vertical/ -update                    # regenerate the 29 vertical schema goldens
go test ./cli/ -run TestProbe_HumanGolden -update   # regenerate the probe human-output golden
golangci-lint run ./... && go vet ./... && test -z "$(gofmt -l .)"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...  # + linux/amd64, darwin/arm64
```

Conventions: `AGENTS.md`. Source of truth: `spec.md`.

## Project layout

`cmd/magpie/` CLI · `fetch/` static + detect + rod (rod lives only here)
· `clean/` trafilatura→markdown · `extract/` schema + providers + repair
loop + coerce + cost · `config/` file/env/flag/keyring · `store/` SQLite ·
`testdata/` goldens · `plan/` phase plans.

## Contributing

No formal contributing guide yet — issues and pull requests are welcome.
Please keep the default suite hermetic (no network, browser, or keys;
gate browser tests with `//go:build browser`), keep CGO out, and run
`go test ./...`, `go vet ./...`, `golangci-lint run ./...`, and
`gofmt -l .` (must print nothing) before opening a PR.

## Credits

Thanks to the following open-source projects:

- [`North-web-dev/impersonate-http`](https://github.com/North-web-dev/impersonate-http)
  (MIT, wrapping `refraction-networking/utls`) — browser TLS
  fingerprinting, verified against tls.peet.ws; imported only inside
  `fetch/`
- [`ledongthuc/pdf`](https://github.com/ledongthuc/pdf) (BSD-3,
  stdlib-only) — PDF text extraction; imported only inside `clean/`

See `go.mod` / `go.sum` for the full dependency list and their licenses.

## License

Dual-licensed — [AGPL-3.0-or-later, or a commercial license](LICENSE) —
© 2026 Dominique Degottex. The AGPL is the default; the commercial side
covers closed-source or embedded use the copyleft would otherwise require
to be opened (it is what lets the Magpie desktop app stay closed).
Contributions are welcome under the same terms — see
[CONTRIBUTING.md](CONTRIBUTING.md).

## Last Updated

This README was last updated on 2026-10-08.
