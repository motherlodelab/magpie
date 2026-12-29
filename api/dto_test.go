package api

import (
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/scrape"
)

// snake turns a Go field name into its json tag form (MaxPages →
// max_pages, CDP → cdp, URL → url).
func snake(name string) string {
	var b strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 && (unicode.IsLower(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// jsonKeys is the set of a struct's json key names.
func jsonKeys(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out[name] = true
	}
	return out
}

// uncoveredCrawlOptions lists crawl.Options fields that are neither a key
// of req nor in the exclusion list.
func uncoveredCrawlOptions(req map[string]bool) []string {
	opts := reflect.TypeFor[crawl.Options]()
	var missing []string
	for i := 0; i < opts.NumField(); i++ {
		f := opts.Field(i)
		if !f.IsExported() {
			continue
		}
		key, renamed := crawlOptionsRenamed[f.Name]
		if !renamed {
			key = snake(f.Name)
		}
		if req[key] {
			continue
		}
		if _, listed := crawlOptionsNotOnRequest[f.Name]; listed {
			continue
		}
		missing = append(missing, f.Name+"→"+key)
	}
	return missing
}

// crawlOptionsNotOnRequest is the written decision list for crawl.Options
// fields the API does not carry. Every entry is deliberate; a new
// crawl.Options field that is neither mapped nor listed here fails the
// parity test, so it cannot silently miss the REST surface.
var crawlOptionsNotOnRequest = map[string]string{
	"Corpus":         "derived: a request with no schema (and no vertical) is a corpus crawl",
	"Format":         "the D5 persistence rule owns the format (sqlite / jsonl→devnull)",
	"Out":            "records are read through /runs/{id}/records, never a file",
	"RunID":          "the registry mints it",
	"Resume":         "resume is `crawl --resume <run_id>` (the user's path after an interrupted job)",
	"ResumeID":       "as Resume",
	"Provider":       "the server's default provider (the crawl route has no provider field)",
	"Model":          "the server's default model",
	"MaxCost":        "the server's --max-cost",
	"Proxy":          "the server's egress (MAGPIE_PROXY / --proxy-file); per-request proxy on crawl is a follow-up",
	"Chunk":          "RAG chunking is not on the API (follow-up)",
	"ChunkTokens":    "as Chunk",
	"ChunkOverlap":   "as Chunk",
	"DedupKey":       "as Chunk",
	"DB":             "wiring",
	"Extractor":      "wiring",
	"Propose":        "wiring",
	"Progress":       "the SSE stream",
	"PageDone":       "the SSE stream",
	"OnRecord":       "the records table",
	"WASMTransforms": "CLI/config-only (HTTP API never accepts arbitrary server-side .wasm filesystem paths)",
	"WASMChain":      "wiring (caller-owned precompiled WASM chain reused across library calls)",
}

// crawlOptionsRenamed maps crawl.Options fields whose request key is not
// the snake_case of the name.
var crawlOptionsRenamed = map[string]string{
	"SeedURL":      "url",
	"Seeds":        "seeds",
	"Schema":       "schema", // and schema_name
	"CDP":          "cdp_url",
	"FetchWorkers": "concurrency",
}

// TestCrawlRequest_CoversCrawlOptions: every exported crawl.Options field
// is a CrawlRequest key or a listed exclusion (plan amendment A4, the mcp
// TestIn_ShadowDecodesEveryField pattern), with a vacuity guard proving a
// missing field is caught.
func TestCrawlRequest_CoversCrawlOptions(t *testing.T) {
	t.Parallel()
	req := jsonKeys(reflect.TypeFor[CrawlRequest]())
	if missing := uncoveredCrawlOptions(req); len(missing) > 0 {
		t.Errorf("crawl.Options fields with no CrawlRequest key and no exclusion: %v", missing)
	}
	for name, reason := range crawlOptionsNotOnRequest {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("exclusion %s has no reason", name)
		}
	}
	// Vacuity guard: drop one mapped key and the helper must name it.
	stripped := map[string]bool{}
	for k := range req {
		stripped[k] = true
	}
	delete(stripped, "max_pages")
	if got := uncoveredCrawlOptions(stripped); len(got) != 1 || got[0] != "MaxPages→max_pages" {
		t.Errorf("vacuity guard: uncoveredCrawlOptions without max_pages = %v, want [MaxPages→max_pages]", got)
	}
}

// TestCrawlRequest_NoStrayKeys: every CrawlRequest key comes from a
// crawl.Options field or is a declared route-only key (wait, schema_name).
func TestCrawlRequest_NoStrayKeys(t *testing.T) {
	t.Parallel()
	routeOnly := map[string]bool{"wait": true, "schema_name": true}
	opts := reflect.TypeFor[crawl.Options]()
	known := map[string]bool{}
	for i := 0; i < opts.NumField(); i++ {
		f := opts.Field(i)
		if !f.IsExported() {
			continue
		}
		key, renamed := crawlOptionsRenamed[f.Name]
		if !renamed {
			key = snake(f.Name)
		}
		known[key] = true
	}
	for name := range jsonKeys(reflect.TypeFor[CrawlRequest]()) {
		if !known[name] && !routeOnly[name] {
			t.Errorf("CrawlRequest.%s matches no crawl.Options field", name)
		}
	}
}

// uncoveredSearchMultiOptions lists scrape.SearchMultiOptions fields missing
// from req (by snake_case json key).
func uncoveredSearchMultiOptions(req map[string]bool) []string {
	opts := reflect.TypeFor[scrape.SearchMultiOptions]()
	var missing []string
	for i := 0; i < opts.NumField(); i++ {
		f := opts.Field(i)
		if !f.IsExported() {
			continue
		}
		key := snake(f.Name)
		if !req[key] {
			missing = append(missing, f.Name+"→"+key)
		}
	}
	return missing
}

// TestSearchRequest_CoversMulti mirrors TestCrawlRequest_CoversCrawlOptions:
// every SearchMultiOptions field plus the singular/plural query & provider
// pairs must exist on SearchRequest, with a vacuity guard proving a missing
// key is caught.
func TestSearchRequest_CoversMulti(t *testing.T) {
	t.Parallel()
	req := jsonKeys(reflect.TypeFor[SearchRequest]())
	if missing := uncoveredSearchMultiOptions(req); len(missing) > 0 {
		t.Errorf("scrape.SearchMultiOptions fields missing from SearchRequest: %v", missing)
	}
	for _, want := range []string{"query", "queries", "provider", "engines", "limit", "merge", "scrape_top"} {
		if !req[want] {
			t.Errorf("SearchRequest missing json key %q", want)
		}
	}
	// Vacuity guard: drop merge and verify the helper names it.
	stripped := map[string]bool{}
	for k := range req {
		stripped[k] = true
	}
	delete(stripped, "merge")
	if got := uncoveredSearchMultiOptions(stripped); len(got) != 1 || got[0] != "Merge→merge" {
		t.Errorf("vacuity guard: uncoveredSearchMultiOptions without merge = %v, want [Merge→merge]", got)
	}
}
