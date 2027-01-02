// Package api is the native REST surface of `magpie serve --api`: every
// route is one row of a typed table that the mux and the OpenAPI 3.1
// document both derive from, mounted behind serve's Bearer/Origin/Host
// guards. It owns its DTOs (never mcp's widened In types — those widen for
// stringy agent clients, a different intent), decodes strictly, maps every
// error through one table (scrape.ExitCode → HTTP status + slug), and
// never imports cli or mcp.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"

	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/loopback"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

	"github.com/google/jsonschema-go/jsonschema"
)

// Compat modes for Deps.Compat.
const (
	CompatNone      = ""
	CompatFirecrawl = "firecrawl"
)

// MaxBodyBytes caps every request body (readJSON); the cap is the D4
// "body > 4 MiB → 400" row.
const MaxBodyBytes = 4 << 20

// RuntimeDefaults are the per-request server defaults resolved dynamically
// when Deps.ResolveDefaults is set (e.g. from desktop live Settings).
type RuntimeDefaults struct {
	DefaultProvider string
	DefaultModel    string
	MaxCost         float64
	OCRCmd          string
	PDFRasterCmd    string
}

// Deps wires the server to storage, the pipeline and the registry;
// mirrors mcp.Deps. SchemaDir is config.SchemaDir() passed from cli.
type Deps struct {
	DB              *store.DB
	ScrapeDeps      scrape.Deps
	Jobs            *jobs.Registry
	DefaultProvider string
	DefaultModel    string
	MaxCost         float64
	// Compat: "" or "firecrawl" (mounts /v2/*). Validated by the caller.
	Compat string
	// Version fills info.version — the only thing /openapi.json discloses.
	Version string
	// BaseURL overrides OpenAPI servers[0].url (default "http://127.0.0.1:8080").
	BaseURL string
	// SchemaDir resolves schema_name through the shared schema library.
	SchemaDir string
	// OCRCmd and PDFRasterCmd forward configured external PDF OCR / raster
	// commands into scrape.Options.
	OCRCmd       string
	PDFRasterCmd string
	// ResolveDefaults, when non-nil, is called per request to read live
	// defaults instead of snapshotted Deps fields. Implementations must be
	// safe for concurrent use by multiple HTTP handler goroutines.
	ResolveDefaults func() RuntimeDefaults
	// ResolveProfile applies a request's `as` (a saved credential
	// profile) to its cookies/headers — cli's resolver, injected so api
	// never imports cli. nil = `as` is refused with 400.
	ResolveProfile func(name, cookies string, headers []string) (string, []string, error)
}

// Route is one row of the table. The mux registers Method+Path and the
// OpenAPI document describes it from the same row — an undocumented route
// cannot exist.
type Route struct {
	Method  string
	Path    string
	Summary string
	// Compat routes mount only under --compat firecrawl and stay out of the
	// native OpenAPI document (Firecrawl's own spec documents them).
	Compat bool
	// Bare routes skip the Bearer/Origin guard (surface-only: healthz and
	// openapi.json) and get the Host check alone.
	Bare bool
	// ContentType is the response type when it is not application/json
	// (text/plain, text/event-stream).
	ContentType string
	// responses are the declared success answers, one per status; the
	// first is the primary (what the operation summary describes).
	responses []respDecl
	// req is the request body schema; nil = none (GET/DELETE).
	req     func() (*jsonschema.Schema, error)
	reqName string
	Handle  func(http.ResponseWriter, *http.Request)
}

// respDecl is one declared success response.
type respDecl struct {
	status int
	name   string
	schema func() (*jsonschema.Schema, error)
}

// typedRoute declares the request schema and the primary success response
// (200 unless the Route's caller says otherwise through primaryStatus).
func typedRoute[Req, Resp any](r Route) Route {
	if rt := reflect.TypeFor[Req](); rt != reflect.TypeFor[NoBody]() {
		r.req, r.reqName = func() (*jsonschema.Schema, error) { return jsonschema.For[Req](nil) }, rt.Name()
	}
	return responds[Resp](r, http.StatusOK)
}

// responds adds a success response of type Alt for status.
func responds[Alt any](r Route, status int) Route {
	name := reflect.TypeFor[Alt]().Name()
	r.responses = append(r.responses, respDecl{status: status, name: name, schema: func() (*jsonschema.Schema, error) { return jsonschema.For[Alt](nil) }})
	return r
}

// primaryStatus moves the primary response to status (202 for async
// routes), keeping any secondary (the wait:true 200).
func primaryStatus(r Route, status int) Route {
	if len(r.responses) > 0 {
		r.responses[0].status = status
	}
	return r
}

// Server serves the route table over a Deps. The OpenAPI document is built
// once here; a table whose types cannot be inferred is a programming error
// and panics at startup, like mcp's tool registration.
type Server struct {
	deps    Deps
	openapi []byte
	bus     *bus
}

func New(d Deps) *Server {
	s := &Server{deps: d, bus: newBus()}
	doc, err := buildOpenAPI(s.routes(), d.Version, d.BaseURL)
	if err != nil {
		panic(fmt.Sprintf("api: build openapi: %v", err))
	}
	s.openapi = doc
	if d.Jobs != nil {
		// The terminal frame is published from the row, after the store has
		// it: a client that sees done/error and polls reads the same status.
		d.Jobs.SetOnFinished(s.jobFinished)
	}
	return s
}

func (s *Server) runtimeDefaults() RuntimeDefaults {
	if s.deps.ResolveDefaults != nil {
		return s.deps.ResolveDefaults()
	}
	return RuntimeDefaults{
		DefaultProvider: s.deps.DefaultProvider,
		DefaultModel:    s.deps.DefaultModel,
		MaxCost:         s.deps.MaxCost,
		OCRCmd:          s.deps.OCRCmd,
		PDFRasterCmd:    s.deps.PDFRasterCmd,
	}
}

// tagRunSource marks a run_history row as originating from the REST API.
// Best-effort: ignores empty runIDs, nil DBs, or runs that failed before
// BeginRun (store.ErrUnknownRun), logging unexpected DB errors to stderr.
func (s *Server) tagRunSource(runID string) {
	if runID == "" || s.deps.DB == nil {
		return
	}
	if err := s.deps.DB.SetRunSource(runID, "api"); err != nil && !errors.Is(err, store.ErrUnknownRun) {
		fmt.Fprintf(os.Stderr, "warning: api: tag run source: %v\n", err) //nolint:errcheck // best-effort stderr warning
	}
}

// jobFinished publishes the terminal frame for a stored row (called by
// the registry once the row is terminal).
func (s *Server) jobFinished(j store.Job) {
	s.bus.publish(j.ID, terminalEvent(j))
}

// terminalEvent is a terminal row's frame: `error` with the verbatim
// message and exit code for a failed job, otherwise `done` with the
// crawl's counts when the result carries them.
func terminalEvent(j store.Job) event {
	if j.Status == store.JobFailed {
		ev := ErrorEvent{Message: j.Error, ExitCode: 1}
		var f failureResult
		if json.Unmarshal(j.Result, &f) == nil {
			ev.ExitCode = f.ExitCode
		}
		return event{evError, ev}
	}
	ev := DoneEvent{RunID: j.RunID}
	var cr crawlJobResult
	if json.Unmarshal(j.Result, &cr) == nil {
		ev.PagesOK, ev.PagesErr, ev.Records = cr.PagesOK, cr.PagesErr, cr.Records
	}
	return event{evDone, ev}
}

// Routes is the table, in document order. Handlers are bound to s here.
func (s *Server) routes() []Route {
	return []Route{
		{Method: http.MethodGet, Path: "/healthz", Bare: true, ContentType: "text/plain", Summary: "Liveness probe", Handle: serveHealthz},
		{Method: http.MethodGet, Path: "/openapi.json", Bare: true, Summary: "This document (OpenAPI 3.1)", Handle: s.serveOpenAPI},
		typedRoute[ScrapeRequest, ScrapeResponse](Route{Method: http.MethodPost, Path: "/api/v1/scrape", Summary: "Fetch, clean and extract one URL", Handle: s.handleScrape}),
		typedRoute[BatchRequest, BatchResponse](Route{Method: http.MethodPost, Path: "/api/v1/batch", Summary: "Scrape up to 100 URLs with bounded concurrency (markdown, or records with a schema)", Handle: s.handleBatch}),
		typedRoute[MapRequest, MapResponse](Route{Method: http.MethodPost, Path: "/api/v1/map", Summary: "List sitemap-derived URLs for a site", Handle: s.handleMap}),
		typedRoute[ExtractRequest, ExtractResponse](Route{Method: http.MethodPost, Path: "/api/v1/extract", Summary: "Extract structured data (schema) or answer a prompt over inline HTML/markdown — no fetch", Handle: s.handleExtract}),
		typedRoute[DiffRequest, DiffResponse](Route{Method: http.MethodPost, Path: "/api/v1/diff", Summary: "Word-level diff of a URL against a previous markdown snapshot", Handle: s.handleDiff}),
		typedRoute[SearchRequest, SearchResponse](Route{Method: http.MethodPost, Path: "/api/v1/search", Summary: "Search the web via BYOK/no-key SERP providers, optionally scraping the top hits", Handle: s.handleSearch}),
		typedRoute[ProbeRequest, ProbeResponse](Route{Method: http.MethodPost, Path: "/api/v1/probe", Summary: "Pre-flight a URL: quality, challenge vendor, JS score, data islands, robots, sitemap, recommended strategy (zero LLM)", Handle: s.handleProbe}),
		responds[Job](primaryStatus(typedRoute[CrawlRequest, JobAccepted](Route{Method: http.MethodPost, Path: "/api/v1/crawl", Summary: "Crawl a site in the background (202: poll status_url, stream events_url, read records_url); wait:true runs it inline and answers 200 with the finished Job", Handle: s.handleCrawl}), http.StatusAccepted), http.StatusOK),
		primaryStatus(typedRoute[NoBody, Job](Route{Method: http.MethodDelete, Path: "/api/v1/runs/{id}", Summary: "Cancel a job: 202 with the Job as it stands (cancelled at once when queued; cancel_requested while running); 409 once terminal", Handle: s.handleRunCancel}), http.StatusAccepted),
		typedRoute[NoBody, Job](Route{Method: http.MethodGet, Path: "/api/v1/runs/{id}", Summary: "One job: status, cancel flag, live run stats, result or error", Handle: s.handleRunGet}),
		{Method: http.MethodGet, Path: "/api/v1/runs/{id}/events", ContentType: "text/event-stream", Summary: "Server-Sent Events for a job: progress, record, done|error frames; ': ping' every 15 s", Handle: s.handleRunEvents},
		responds[RecordsPage](Route{Method: http.MethodGet, Path: "/api/v1/runs/{id}/records", Summary: "A stable offset/limit page of a crawl job's records (limit ≤ 1000)", ContentType: "application/json", Handle: s.handleRunRecords}, http.StatusOK),
		primaryStatus(typedRoute[ResearchRequest, JobAccepted](Route{Method: http.MethodPost, Path: "/api/v1/research", Summary: "Deep research in the background: plan, search, read, verify every quote, write a cited report (capped by max_cost_usd); result is the report", Handle: s.handleResearch}), http.StatusAccepted),
		typedRoute[ArchiveSearchRequest, ArchiveSearchResponse](Route{Method: http.MethodPost, Path: "/api/v1/archive/search", Summary: "Search the local SQLite FTS5 archive across snapshots, records, and research facts", Handle: s.handleArchiveSearch}),
		typedRoute[NoBody, VerticalsResponse](Route{Method: http.MethodGet, Path: "/api/v1/verticals", Summary: "List all built-in zero-LLM vertical extractors", Handle: s.handleVerticals}),
		typedRoute[NoBody, VerticalSchemaResponse](Route{Method: http.MethodGet, Path: "/api/v1/verticals/{name}/schema", Summary: "Return the JSON Schema for one built-in vertical extractor", Handle: s.handleVerticalSchema}),
		typedRoute[BrandRequest, BrandResponse](Route{Method: http.MethodPost, Path: "/api/v1/brand", Summary: "Extract brand palette, fonts, logo, and favicon from a URL (zero LLM)", Handle: s.handleBrand}),
		typedRoute[SummarizeRequest, SummarizeResponse](Route{Method: http.MethodPost, Path: "/api/v1/summarize", Summary: "Fetch and summarize a URL in up to max_sentences sentences", Handle: s.handleSummarize}),
		typedRoute[NoBody, StatsResponse](Route{Method: http.MethodGet, Path: "/api/v1/stats", Summary: "Aggregate run history and LLM spend summary", Handle: s.handleStats}),
		responds[JobAccepted](typedRoute[RecipeRunRequest, RecipeRunResponse](Route{Method: http.MethodPost, Path: "/api/v1/recipes/run", Summary: "Validate or execute a YAML recipe (200 for dry_run, scrape, or batch; 202 JobAccepted for crawl or research)", Handle: s.handleRecipesRun}), http.StatusAccepted),
		// Firecrawl v2 compatibility (--compat firecrawl); documented by
		// Firecrawl's own shapes (testdata/firecrawl-v2-shapes.json).
		{Method: http.MethodPost, Path: "/v2/scrape", Compat: true, Summary: "Firecrawl v2 scrape", Handle: s.handleCompatScrape},
		{Method: http.MethodPost, Path: "/v2/crawl", Compat: true, Summary: "Firecrawl v2 crawl (start)", Handle: s.handleCompatCrawlStart},
		{Method: http.MethodGet, Path: "/v2/crawl/{id}", Compat: true, Summary: "Firecrawl v2 crawl (status)", Handle: s.handleCompatCrawlStatus},
		{Method: http.MethodDelete, Path: "/v2/crawl/{id}", Compat: true, Summary: "Firecrawl v2 crawl (cancel)", Handle: s.handleCompatCrawlCancel},
		{Method: http.MethodPost, Path: "/v2/map", Compat: true, Summary: "Firecrawl v2 map", Handle: s.handleCompatMap},
		{Method: http.MethodPost, Path: "/v2/search", Compat: true, Summary: "Firecrawl v2 search", Handle: s.handleCompatSearch},
	}
}

// jsonKeySet is the set of a struct type's json key names.
func jsonKeySet[T any]() map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeFor[T]()
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		out[name] = true
	}
	return out
}

// Mount attaches every table route to mux — the ONLY attach site. Guarded
// routes get guard (cli's Bearer → Origin → Host chain), bare routes the
// Host check alone. The /api/v1/ (and /v2/) subtree fallback answers the
// API's own 404 envelope so an unlisted path never reaches the / MCP alias.
func (s *Server) Mount(mux *http.ServeMux, guard func(http.Handler) http.Handler) {
	compat := s.deps.Compat == CompatFirecrawl
	for _, r := range s.routes() {
		if r.Compat && !compat {
			continue
		}
		var h http.Handler = http.HandlerFunc(r.Handle)
		if r.Bare {
			h = loopback.HostGuard(h)
		} else {
			h = guard(h)
		}
		mux.Handle(r.Method+" "+r.Path, h)
	}
	mux.Handle("/api/v1/", guard(http.HandlerFunc(s.apiNotFound)))
	if compat {
		mux.Handle("/v2/", guard(http.HandlerFunc(s.compatNotFound)))
	}
}

func serveHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok")) //nolint:errcheck // best-effort health probe response
}

func (s *Server) serveOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(s.openapi) //nolint:errcheck // static document; write failure unreportable
}

// apiNotFound answers the native envelope for any unlisted /api/v1 path.
// A path that exists under another method is a 405 with Allow (the
// subtree fallback outranks the method-specific pattern in Go's mux, so
// the mux's own 405 never fires here).
func (s *Server) apiNotFound(w http.ResponseWriter, r *http.Request) {
	if methods := s.methodsFor(r.URL.Path); len(methods) > 0 {
		w.Header().Set("Allow", strings.Join(methods, ", "))
		writeJSON(w, r, http.StatusMethodNotAllowed, ErrorBody{Error: ErrorDetail{
			Code: SlugBadRequest, Message: fmt.Sprintf("api: %s is not allowed on %s (allowed: %s)", r.Method, r.URL.Path, strings.Join(methods, ", ")), ExitCode: 2,
		}})
		return
	}
	writeError(w, r, fmt.Errorf("%w: no route for %s %s", errNotFound, r.Method, r.URL.Path))
}

// methodsFor lists the table's methods for a native path.
func (s *Server) methodsFor(path string) []string {
	var out []string
	for _, r := range s.routes() {
		if r.Compat && s.deps.Compat != CompatFirecrawl {
			continue
		}
		if r.Path == path {
			out = append(out, r.Method)
		}
	}
	return out
}

// compatNotFound answers Firecrawl's failure object for unlisted /v2 paths.
func (s *Server) compatNotFound(w http.ResponseWriter, r *http.Request) {
	writeCompatError(w, r, fmt.Errorf("no Firecrawl v2 route for %s %s (magpie serves /scrape, /crawl, /crawl/{id}, /map, /search under /v2)", r.Method, r.URL.Path), http.StatusNotFound)
}

// readJSON decodes the whole body (capped at MaxBodyBytes) into dst. With
// strict, an unknown field is an error naming it — /api/v1 is strict, /v2
// lenient (Postel: liberal in what we accept from SDKs we don't control).
// Trailing data after the first JSON value is refused.
func readJSON(w http.ResponseWriter, r *http.Request, strict bool, dst any) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return fmt.Errorf("%w (%d bytes read)", ErrBodyTooLarge, mbe.Limit)
		}
		return fmt.Errorf("%w: %v", ErrBadBody, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", ErrBadBody, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: trailing data after the JSON value", ErrBadBody)
	}
	return nil
}

// writeJSON sends v as application/json. A value that cannot be marshalled
// is a 500, not a truncated 200.
func writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeError(w, r, fmt.Errorf("api: marshal response: %w", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n')) //nolint:errcheck // status sent; a client that hung up is unreportable
}
