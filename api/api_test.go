package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"
)

// passGuard is the identity guard: the cli owns the real one and its
// matrix (TestServe_APIGuardMatrix); api tests exercise routing and
// handlers behind it.
func passGuard(next http.Handler) http.Handler { return next }

// newTestServer is a Server over a temp DB and a real registry.
func newTestServer(t *testing.T, compat string) (*Server, *store.DB, *jobs.Registry, *httptest.Server) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := jobs.Open(jobs.Options{DB: db, MaxConcurrent: 1, Base: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	s := New(Deps{DB: db, ScrapeDeps: scrape.Deps{DB: db}, Jobs: reg, Compat: compat, Version: "test", SchemaDir: t.TempDir()})
	mux := http.NewServeMux()
	s.Mount(mux, passGuard)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = reg.Close(ctx) //nolint:errcheck // test teardown
		_ = db.Close()     //nolint:errcheck // test teardown
	})
	return s, db, reg, ts
}

func post(t *testing.T, ts *httptest.Server, path, body string) (int, string, http.Header) {
	t.Helper()
	resp, err := ts.Client().Post(ts.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // read-only
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b), resp.Header
}

func get(t *testing.T, ts *httptest.Server, path string) (int, string, http.Header) {
	t.Helper()
	resp, err := ts.Client().Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // read-only
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b), resp.Header
}

// Every route in the table is mounted: a request to it never gets the
// mux's own "404 page not found" (a bogus {id} on a run route gets the
// API's 404 envelope instead, an empty POST body the handler's 400).
func TestMount_EveryRouteMounted(t *testing.T) {
	s, _, _, ts := newTestServer(t, CompatFirecrawl)
	for _, r := range s.routes() {
		if r.Compat {
			continue // compat routes land with API.10
		}
		path := strings.ReplaceAll(r.Path, "{id}", "no-such-job")
		req, err := http.NewRequest(r.Method, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.Method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		body, _ := io.ReadAll(resp.Body) //nolint:errcheck // read-only
		_ = resp.Body.Close()            //nolint:errcheck // read-only
		if resp.StatusCode == http.StatusNotFound && !strings.Contains(string(body), `"not_found"`) {
			t.Errorf("%s %s is in the table but answered the mux's own 404 — not mounted?", r.Method, r.Path)
		}
	}
}

func TestMount_UnknownAPIPathIsAPINotFound(t *testing.T) {
	_, _, _, ts := newTestServer(t, "")
	code, body, _ := get(t, ts, "/api/v1/nope")
	if code != http.StatusNotFound || !strings.Contains(body, `"not_found"`) || !strings.Contains(body, `"exit_code":2`) {
		t.Errorf("GET /api/v1/nope = %d %s, want 404 {not_found} exit 2", code, body)
	}
	// The wrong method on a mounted path is the mux's 405, with Allow.
	code, _, hdr := get(t, ts, "/api/v1/scrape")
	if code != http.StatusMethodNotAllowed || !strings.Contains(hdr.Get("Allow"), "POST") {
		t.Errorf("GET /api/v1/scrape = %d Allow=%q, want 405 with POST in Allow", code, hdr.Get("Allow"))
	}
}

func TestMount_CompatSubtreeOnlyWithCompat(t *testing.T) {
	_, _, _, ts := newTestServer(t, CompatFirecrawl)
	code, body, _ := post(t, ts, "/v2/nope", `{}`)
	if code != http.StatusNotFound || !strings.Contains(body, `"success":false`) {
		t.Errorf("POST /v2/nope with compat = %d %s, want Firecrawl's 404 failure object", code, body)
	}
	_, _, _, plain := newTestServer(t, CompatNone)
	code, body, _ = post(t, plain, "/v2/nope", `{}`)
	if code != http.StatusNotFound || strings.Contains(body, `"success"`) {
		t.Errorf("POST /v2/nope without compat = %d %s, want the mux's bare 404 (nothing mounted)", code, body)
	}
}

func TestMount_HealthzAndOpenAPIBare(t *testing.T) {
	_, _, _, ts := newTestServer(t, "")
	code, body, hdr := get(t, ts, "/healthz")
	if code != 200 || body != "ok" || !strings.HasPrefix(hdr.Get("Content-Type"), "text/plain") {
		t.Errorf("GET /healthz = %d %q %q", code, body, hdr.Get("Content-Type"))
	}
	code, body, hdr = get(t, ts, "/openapi.json")
	if code != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") || !strings.Contains(body, `"openapi": "3.1.0"`) {
		t.Errorf("GET /openapi.json = %d %q", code, body[:min(len(body), 80)])
	}
	// A loopback arrival naming a foreign Host is refused on the bare routes too.
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "evil.example:8080"
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close() //nolint:errcheck // read-only
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("GET /healthz Host=evil.example:8080 = %d, want 403", resp.StatusCode)
	}
}

func TestReadJSON_StrictNamesTheField(t *testing.T) {
	t.Parallel()
	var dst ScrapeRequest
	err := readJSON(nil, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"url":"https://x","nope":1}`)), true, &dst)
	if !errors.Is(err, ErrBadBody) || !strings.Contains(err.Error(), "nope") {
		t.Errorf("strict decode of an unknown field = %v, want ErrBadBody naming it", err)
	}
	if err := readJSON(nil, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"url":"https://x","nope":1}`)), false, &dst); err != nil || dst.URL != "https://x" {
		t.Errorf("lenient decode = %v, %q; want nil and url set", err, dst.URL)
	}
	for _, bad := range []string{``, `{`, `{"url":"a"} {"url":"b"}`, `null garbage`} {
		if err := readJSON(nil, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(bad)), true, &dst); !errors.Is(err, ErrBadBody) {
			t.Errorf("decode %q = %v, want ErrBadBody", bad, err)
		}
	}
}

func TestReadJSON_BodyCap(t *testing.T) {
	t.Parallel()
	var dst ScrapeRequest
	big := `{"url":"` + strings.Repeat("a", MaxBodyBytes) + `"}`
	err := readJSON(nil, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big)), true, &dst)
	if !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("4 MiB + 1 body = %v, want ErrBodyTooLarge", err)
	}
	if code, slug := httpFor(err); code != http.StatusBadRequest || slug != SlugBadRequest {
		t.Errorf("httpFor(body too large) = %d %s, want 400 bad_request", code, slug)
	}
	// Exactly at the cap passes the reader (then fails as a URL, not a size).
	err = readJSON(nil, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte(`{"url":"`+strings.Repeat("a", MaxBodyBytes-12)+`"}`))), true, &dst)
	if errors.Is(err, ErrBodyTooLarge) {
		t.Errorf("a body within the cap reported too large: %v", err)
	}
}

// D4: every sentinel → its HTTP status + slug, exit code verbatim.
func TestErrors_Table(t *testing.T) {
	t.Parallel()
	quality := &clean.QualityError{Issue: clean.IssueEmpty, URL: "http://x"}
	challenge := &fetch.ChallengeError{Vendor: "cloudflare", StatusCode: 403, URL: "https://x"}
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantSlug   string
		wantExit   int
	}{
		{"options", scrape.ValidateOptions(scrape.Options{Render: "x"}), 400, SlugValidation, 2},
		{"bad scope", fmt.Errorf("crawl: %w", crawl.ErrBadScope), 400, SlugValidation, 2},
		{"proxy config", fmt.Errorf("fetch: %w", fetch.ErrProxyConfig), 400, SlugValidation, 2},
		{"url mismatch", fmt.Errorf("scrape: %w", vertical.ErrURLMismatch), 400, SlugValidation, 2},
		{"private address", fmt.Errorf("fetch: %w", fetch.ErrPrivateAddress), 400, SlugValidation, 2},
		{"list shape", fmt.Errorf("crawl: %w", extract.ErrListShape), 400, SlugValidation, 2},
		{"bad body", fmt.Errorf("%w: unknown field \"nope\"", ErrBadBody), 400, SlugBadRequest, 2},
		{"body too large", ErrBodyTooLarge, 400, SlugBadRequest, 2},
		{"sitemap contradiction", validation(errors.New("crawl: contradictory")), 400, SlugValidation, 2},
		{"robots", fmt.Errorf("crawl: %w", crawl.ErrRobotsBlocked), 403, SlugRobotsBlocked, 5},
		{"cost ceiling", fmt.Errorf("scrape: %w", crawl.ErrCostCeiling), 402, SlugCostCeiling, 6},
		{"missing key", fmt.Errorf("scrape: %w", scrape.ErrMissingKey), 412, SlugMissingKey, 7},
		{"oauth", fmt.Errorf("cli: %w", extract.ErrOAuthNotConfigured), 412, SlugMissingKey, 7},
		{"challenge", fmt.Errorf("scrape: %w", challenge), 422, SlugChallenge, 8},
		{"quality", fmt.Errorf("scrape: %w", quality), 422, SlugQuality, 8},
		{"sitemap only empty", fmt.Errorf("crawl: %w", crawl.ErrSitemapOnlyEmpty), 200, "", 3},
		{"timeout ctx", fmt.Errorf("scrape: %w", context.DeadlineExceeded), 504, SlugTimeout, 1},
		{"unknown job", store.ErrNoJob, 404, SlugNotFound, 1},
		{"job finished", jobs.ErrFinished, 409, SlugConflict, 1},
		{"internal", errors.New("boom"), 500, SlugInternal, 1},
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, slug := httpFor(tc.err)
			if status != tc.wantStatus || slug != tc.wantSlug || exitCodeFor(tc.err) != tc.wantExit {
				t.Errorf("httpFor(%v) = %d %s exit %d, want %d %s exit %d", tc.err, status, slug, exitCodeFor(tc.err), tc.wantStatus, tc.wantSlug, tc.wantExit)
			}
		})
		seen[tc.wantSlug] = true
	}
	// Closed set: every slug constant is produced above, nothing else exists.
	for _, slug := range []string{SlugValidation, SlugBadRequest, SlugRobotsBlocked, SlugCostCeiling, SlugMissingKey, SlugChallenge, SlugQuality, SlugTimeout, SlugInternal, SlugNotFound, SlugConflict} {
		if !seen[slug] {
			t.Errorf("slug %q is declared but no error produces it (dead) or the table misses its error", slug)
		}
	}
}

func TestWriteError_Envelope(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeError(rec, httptest.NewRequest(http.MethodGet, "/", nil), fmt.Errorf("scrape: provider openai: %w", scrape.ErrMissingKey))
	want := `{"error":{"code":"missing_key","message":"scrape: provider openai: missing API key","exit_code":7}}` + "\n"
	if rec.Code != 412 {
		t.Errorf("status = %d, want 412", rec.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("envelope is not JSON: %v (%s)", err, rec.Body.String())
	}
	e := got["error"].(map[string]any)                                                                                                        //nolint:forcetypeassert // shape asserted below
	if e["code"] != "missing_key" || e["exit_code"] != float64(7) || !strings.HasPrefix(e["message"].(string), "scrape: provider openai: ") { //nolint:forcetypeassert // the envelope's shape is the contract under test
		t.Errorf("envelope = %s, want %s", rec.Body.String(), want)
	}
	if strings.Count(rec.Body.String(), `"error"`) != 1 {
		t.Errorf("envelope must have exactly one error object: %s", rec.Body.String())
	}
}
