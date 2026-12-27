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
	// SchemaDir resolves schema_name through the shared schema library.
	SchemaDir string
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
	// Accepted: the route also answers 202 with the response schema (async
	// crawl and research).
	Accepted bool
	Handle   func(http.ResponseWriter, *http.Request)

	// Typed schemas for the document; nil = untyped (described as `true`).
	req, resp         func() (*jsonschema.Schema, error)
	reqName, respName string
}

// typedRoute attaches the request/response schemas inferred from Req and Resp.
func typedRoute[Req, Resp any](r Route) Route {
	r.req, r.reqName = func() (*jsonschema.Schema, error) { return jsonschema.For[Req](nil) }, reflect.TypeFor[Req]().Name()
	r.resp, r.respName = func() (*jsonschema.Schema, error) { return jsonschema.For[Resp](nil) }, reflect.TypeFor[Resp]().Name()
	return r
}

// Server serves the route table over a Deps. The OpenAPI document is built
// once here; a table whose types cannot be inferred is a programming error
// and panics at startup, like mcp's tool registration.
type Server struct {
	deps    Deps
	openapi []byte
}

func New(d Deps) *Server {
	s := &Server{deps: d}
	doc, err := buildOpenAPI(s.routes(), d.Version)
	if err != nil {
		panic(fmt.Sprintf("api: build openapi: %v", err))
	}
	s.openapi = doc
	return s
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
	}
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

// Body errors: both are 400 bad_request (D4).
var (
	ErrBadBody      = errors.New("api: bad request body")
	ErrBodyTooLarge = errors.New("api: request body exceeds 4 MiB")
)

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
