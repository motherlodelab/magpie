package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

// fakeExtractor returns one fixed record for any prompt (synthesis
// proposals fall through to direct extraction, as in scrape's own tests)
// and one fixed answer to schema-less prompts (extract.Prompter).
type fakeExtractor struct{ record map[string]any }

func (f *fakeExtractor) Name() string { return "fake" }
func (f *fakeExtractor) Extract(_ context.Context, _ extract.ExtractInput) (extract.ExtractResult, error) {
	raw, _ := json.Marshal(f.record) //nolint:errcheck // a map of strings always marshals
	return extract.ExtractResult{Record: f.record, Raw: raw, Provider: "fake", Model: "fake-1", Attempts: 1}, nil
}
func (f *fakeExtractor) PromptText(_ context.Context, _, _ string) (string, extract.TokenUsage, error) {
	return "A product page for a widget.", extract.TokenUsage{PromptTokens: 3, CompletionTokens: 5}, nil
}

// syncServer is a Server whose pipeline uses the fake extractor over a
// temp DB, with a schema library dir holding one named schema.
func syncServer(t *testing.T, compat string) (*Server, *store.DB, *fakeExtractor, string, *httptest.Server) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	fx := &fakeExtractor{record: map[string]any{"name": "Widget", "price": "12.99"}}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "product.json"), []byte(`{"type":"object","properties":{"name":{"type":"string"},"price":{"type":"string"}},"required":["name","price"],"additionalProperties":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Deps{DB: db, ScrapeDeps: scrape.Deps{
		DB:           db,
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) { return fx, nil },
		APIKeyFor:    func(string) string { return "" },
	}, SchemaDir: dir, Compat: compat, Version: "test"})
	mux := http.NewServeMux()
	s.Mount(mux, passGuard)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return s, db, fx, dir, ts
}

const priceSchemaJSON = `{"type":"object","properties":{"name":{"type":"string"},"price":{"type":"string"}},"required":["name","price"],"additionalProperties":false}`

func TestSync_Scrape_Markdown(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	code, body, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/scrape", code, []byte(body))
	var got struct {
		URL            string `json:"url"`
		Title          string `json:"title"`
		Markdown       string `json:"markdown"`
		StructuredData any    `json:"structured_data"`
		Extracted      any    `json:"extracted"`
		Usage          any    `json:"usage"`
		FromCache      bool   `json:"from_cache"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.URL != f.URL+"/" || got.Title != "Widget - Buy" || got.Markdown == "" {
		t.Errorf("scrape = url %q title %q markdown %d bytes", got.URL, got.Title, len(got.Markdown))
	}
	sd, _ := json.Marshal(got.StructuredData) //nolint:errcheck // marshalling a decoded value
	if got.StructuredData == nil || !strings.Contains(string(sd), "Product") {
		t.Errorf("structured_data = %s, want the fixture's JSON-LD (an `any` that is always nil would validate vacuously)", sd)
	}
	if got.Extracted != nil || got.Usage != nil || got.FromCache {
		t.Errorf("markdown-only run must not carry extracted/usage/from_cache: %s", body)
	}
}

func TestSync_Scrape_Schema(t *testing.T) {
	s, _, fx, _, ts := syncServer(t, "")
	f := newFixture(t)
	code, body, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/","schema":`+priceSchemaJSON+`}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/scrape", code, []byte(body))
	var got ScrapeResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Extracted["name"] != "Widget" || got.Usage == nil || got.Usage.Provider != "fake" || got.FromCache {
		t.Errorf("extraction run = extracted %v usage %+v from_cache %v", got.Extracted, got.Usage, got.FromCache)
	}
	if got.Markdown != "" {
		t.Errorf("extraction run carries markdown: %q", got.Markdown)
	}
	// schema_name resolves through the library; both set is a usage error.
	code, body, _ = post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/","schema_name":"product"}`)
	if code != http.StatusOK || !strings.Contains(body, `"extracted":{"name":"Widget"`) {
		t.Errorf("schema_name = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/scrape", code, []byte(body))
	code, body, _ = post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/","schema":`+priceSchemaJSON+`,"schema_name":"product"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "mutually exclusive") {
		t.Errorf("schema + schema_name = %d %s, want 400 naming the conflict", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/scrape", code, []byte(body))
	code, body, _ = post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/","schema_name":"nope"}`)
	if code != http.StatusBadRequest {
		t.Errorf("unknown schema_name = %d %s, want 400", code, body)
	}
	_ = fx
}

func TestSync_Scrape_Errors(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	cases := []struct {
		name, body string
		wantStatus int
		wantSlug   string
		wantExit   int
		wantText   string
	}{
		{"bad render", `{"url":"` + f.URL + `/","render":"bogus"}`, 400, SlugValidation, 2, `render "bogus"`},
		{"timeout", `{"url":"` + f.URL + `/slow","timeout_ms":200}`, 504, SlugTimeout, 1, "deadline exceeded"},
		{"timeout above cap", `{"url":"` + f.URL + `/","timeout_ms":120001}`, 400, SlugValidation, 2, "timeout"},
		// render=static pins the typed challenge: under auto a typed challenge
		// gets one real-browser escalation (fetchURL's G.2 rule), which would
		// launch Chrome where it is installed and differ on CI.
		{"challenge", `{"url":"` + f.URL + `/challenge","render":"static"}`, 422, SlugChallenge, 8, "cloudflare"},
		{"unknown field", `{"url":"` + f.URL + `/","nope":1}`, 400, SlugBadRequest, 2, "nope"},
		{"bad json", `{`, 400, SlugBadRequest, 2, ""},
		{"bad schema", `{"url":"` + f.URL + `/","schema":{"type":"nope"}}`, 400, SlugBadRequest, 2, "schema"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := post(t, ts, "/api/v1/scrape", tc.body)
			var env ErrorBody
			if err := json.Unmarshal([]byte(body), &env); err != nil {
				t.Fatalf("%d %s is not the envelope", code, body)
			}
			if code != tc.wantStatus || env.Error.Code != tc.wantSlug || env.Error.ExitCode != tc.wantExit {
				t.Errorf("= %d %s, want %d %s exit %d", code, body, tc.wantStatus, tc.wantSlug, tc.wantExit)
			}
			if tc.wantText != "" && !strings.Contains(env.Error.Message, tc.wantText) {
				t.Errorf("message %q must contain %q", env.Error.Message, tc.wantText)
			}
			assertResponse(t, s, http.MethodPost, "/api/v1/scrape", code, []byte(body))
		})
	}
}

func TestSync_Batch(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	code, body, _ := post(t, ts, "/api/v1/batch", `{"urls":["`+f.URL+`/page1","`+f.URL+`/page2"]}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/batch", code, []byte(body))
	var got struct {
		Results []scrape.BatchItem `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Results) != 2 || got.Results[0].URL != f.URL+"/page1" || !got.Results[0].OK || got.Results[0].Markdown == "" || got.Results[1].Title != "Page Two" {
		t.Errorf("batch = %+v, want both pages ok in input order", got.Results)
	}
	// Extraction mode: every page's record rides `extracted`.
	code, body, _ = post(t, ts, "/api/v1/batch", `{"urls":["`+f.URL+`/page1"],"schema":`+priceSchemaJSON+`}`)
	if code != http.StatusOK || !strings.Contains(body, `"extracted":{"name":"Widget"`) {
		t.Errorf("batch with schema = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/batch", code, []byte(body))
	// Over the cap, empty list, bad render: 400 validation, nothing fetched.
	before := f.hits.Load()
	tooMany := `{"urls":[` + strings.Repeat(`"`+f.URL+`/page1",`, scrape.MaxBatchURLs) + `"` + f.URL + `/page1"]}`
	for _, tc := range []struct{ body, text string }{
		{tooMany, "100"},
		{`{"urls":[]}`, "at least one"},
		{`{"urls":["` + f.URL + `/page1"],"render":"bogus"}`, "render"},
	} {
		code, body, _ = post(t, ts, "/api/v1/batch", tc.body)
		if code != http.StatusBadRequest || !strings.Contains(body, tc.text) {
			t.Errorf("batch %s = %d %s, want 400 naming %q", tc.text, code, body, tc.text)
		}
		assertResponse(t, s, http.MethodPost, "/api/v1/batch", code, []byte(body))
	}
	if f.hits.Load() != before {
		t.Errorf("invalid batch requests fetched %d pages", f.hits.Load()-before)
	}
}

func TestSync_Map(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	code, body, _ := post(t, ts, "/api/v1/map", `{"site":"`+f.URL+`"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/map", code, []byte(body))
	var got struct {
		Site      string   `json:"site"`
		URLs      []string `json:"urls"`
		Truncated bool     `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Site != f.URL || len(got.URLs) != 3 || got.Truncated {
		t.Errorf("map = %+v, want the three sitemap URLs", got)
	}
	// An unreachable site is an error (500 internal, exit 1), never a crash.
	code, body, _ = post(t, ts, "/api/v1/map", `{"site":"http://127.0.0.1:1"}`)
	if code != http.StatusInternalServerError {
		t.Errorf("map unreachable = %d %s, want 500", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/map", code, []byte(body))
}

func TestSync_Extract(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	html := pageHTML("Widget - Buy")
	esc, _ := json.Marshal(html) //nolint:errcheck // string
	code, body, _ := post(t, ts, "/api/v1/extract", `{"content":`+string(esc)+`,"content_type":"html","schema":`+priceSchemaJSON+`}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/extract", code, []byte(body))
	var got struct {
		Extracted map[string]any `json:"extracted"`
		Answer    string         `json:"answer"`
		Provider  string         `json:"provider"`
		Model     string         `json:"model"`
		Usage     *UsageOut      `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Extracted["name"] != "Widget" || got.Provider != "fake" || got.Model != "fake-1" || got.Usage == nil || got.Answer != "" {
		t.Errorf("extract = %s", body)
	}
	// Prompt mode: plain text, no validator.
	code, body, _ = post(t, ts, "/api/v1/extract", `{"content":"# Hi\n\nsome text","content_type":"markdown","prompt":"What is this?"}`)
	if code != http.StatusOK || !strings.Contains(body, `"answer":"`) || strings.Contains(body, `"extracted"`) {
		t.Errorf("extract prompt = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/extract", code, []byte(body))
	for _, tc := range []struct{ body, text string }{
		{`{"content":"x","content_type":"xml","schema":{}}`, "content_type"},
		{`{"content":"x","content_type":"html","schema":{},"prompt":"y"}`, "mutually exclusive"},
		{`{"content":"x","content_type":"html"}`, "required"},
	} {
		code, body, _ = post(t, ts, "/api/v1/extract", tc.body)
		if code != http.StatusBadRequest || !strings.Contains(body, tc.text) {
			t.Errorf("extract %s = %d %s, want 400 naming %q", tc.text, code, body, tc.text)
		}
		assertResponse(t, s, http.MethodPost, "/api/v1/extract", code, []byte(body))
	}
	_ = f
}

func TestSync_Diff(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	_, cur, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/"}`)
	var page ScrapeResponse
	if err := json.Unmarshal([]byte(cur), &page); err != nil {
		t.Fatal(err)
	}
	code, body, _ := post(t, ts, "/api/v1/diff", `{"url":"`+f.URL+`/","previous_snapshot":""}`)
	if code != http.StatusOK || !strings.Contains(body, `"changed":true`) || !strings.Contains(body, `"diff":"`) {
		t.Errorf("diff vs empty = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/diff", code, []byte(body))
	esc, _ := json.Marshal(page.Markdown) //nolint:errcheck // string
	code, body, _ = post(t, ts, "/api/v1/diff", `{"url":"`+f.URL+`/","previous_snapshot":`+string(esc)+`}`)
	if code != http.StatusOK || !strings.Contains(body, `"changed":false`) || !strings.Contains(body, `"diff":""`) {
		t.Errorf("diff vs itself = %d %s, want changed:false", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/diff", code, []byte(body))
}

func TestSync_Search(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	// Hermetic backend: the real searxng client pointed at a fixture.
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("q") != "widget" || r.URL.Query().Get("format") != "json" {
			t.Errorf("unexpected searx request %s", r.URL.String())
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"Widget","url":"` + f.URL + `/","content":"snip"}]}`)) //nolint:errcheck // fixture
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	code, body, _ := post(t, ts, "/api/v1/search", `{"query":"widget","provider":"searxng"}`)
	if code != http.StatusOK || !strings.Contains(body, `"hits":[{"position":1,"title":"Widget","url":"`+f.URL+`/"`) {
		t.Fatalf("search = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/search", code, []byte(body))
	// scrape_top reads the hit through the pipeline.
	code, body, _ = post(t, ts, "/api/v1/search", `{"query":"widget","provider":"searxng","scrape_top":1}`)
	if code != http.StatusOK || !strings.Contains(body, `"page":{"url":"`+f.URL+`/"`) {
		t.Errorf("search scrape_top = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/search", code, []byte(body))
	code, body, _ = post(t, ts, "/api/v1/search", `{"query":"widget","provider":"bogus"}`)
	if code != http.StatusBadRequest {
		t.Errorf("unknown provider = %d %s, want 400", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/search", code, []byte(body))
}

func TestSync_SearchMulti(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "q1":
			_, _ = w.Write([]byte(`{"results":[{"title":"Only Q1","url":"https://example.com/q1","content":"c1"},{"title":"Shared","url":"https://example.com/shared?utm_source=x","content":"cs"}]}`)) //nolint:errcheck // fixture
		case "q2":
			_, _ = w.Write([]byte(`{"results":[{"title":"Shared","url":"https://example.com/shared","content":"cs"},{"title":"Only Q2","url":"https://example.com/q2","content":"c2"}]}`)) //nolint:errcheck // fixture
		default:
			_, _ = w.Write([]byte(`{"results":[]}`)) //nolint:errcheck // fixture
		}
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)

	reqBody := `{"queries":["q1","q2"],"engines":["searxng"],"merge":"rrf","limit":10}`
	validateJSON(t, requestSchema(t, s, http.MethodPost, "/api/v1/search"), "/api/v1/search multi request", []byte(reqBody))
	code, body, _ := post(t, ts, "/api/v1/search", reqBody)
	if code != http.StatusOK {
		t.Fatalf("multi search = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/search", code, []byte(body))
	var resp SearchResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Hits) != 3 {
		t.Fatalf("hits = %d (%+v), want 3", len(resp.Hits), resp.Hits)
	}
	if resp.Hits[0].URL != "https://example.com/shared" || resp.Hits[0].Engine != "searxng" || resp.Hits[0].Query == "" {
		t.Errorf("hit[0] = %+v, want shared URL tagged with engine & query", resp.Hits[0])
	}

	// Validation refusals return 400.
	for _, tc := range []struct {
		name, body string
	}{
		{"neither query nor queries", `{"provider":"searxng"}`},
		{"both query and queries", `{"query":"q1","queries":["q2"]}`},
		{"both provider and engines", `{"query":"q1","provider":"searxng","engines":["duckduckgo"]}`},
		{"limit over 100", `{"queries":["q1"],"engines":["searxng"],"limit":101}`},
		{"unknown merge", `{"queries":["q1"],"engines":["searxng"],"merge":"zip"}`},
	} {
		code, body, _ := post(t, ts, "/api/v1/search", tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", tc.name, code, body)
		}
		assertResponse(t, s, http.MethodPost, "/api/v1/search", code, []byte(body))
	}
}

func TestSync_Probe(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	f := newFixture(t)
	code, body, _ := post(t, ts, "/api/v1/probe", `{"url":"`+f.URL+`/"}`)
	if code != http.StatusOK || !strings.Contains(body, `"recommendation"`) || !strings.Contains(body, `"strategy"`) {
		t.Fatalf("probe = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/probe", code, []byte(body))
	// An unreachable URL is a report (strategy "unreachable"), never an error.
	code, body, _ = post(t, ts, "/api/v1/probe", `{"url":"http://127.0.0.1:1/"}`)
	if code != http.StatusOK || !strings.Contains(body, "unreachable") {
		t.Errorf("probe unreachable = %d %s", code, body[:min(len(body), 300)])
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/probe", code, []byte(body))
}

func TestSync_Scrape_PageFormatTables(t *testing.T) {
	s, _, _, _, ts := syncServer(t, "")
	tableSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Prices</title></head><body><article><p>` + //nolint:errcheck // fixture
			strings.Repeat("Enough prose around the table for clean classification. ", 15) +
			`</p><table><thead><tr><th>SKU</th><th>Price</th></tr></thead><tbody><tr><td>A1</td><td>9.99</td></tr></tbody></table></article></body></html>`))
	}))
	t.Cleanup(tableSrv.Close)

	code, body, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+tableSrv.URL+`/","render":"static","page_format":"tables"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	assertResponse(t, s, http.MethodPost, "/api/v1/scrape", code, []byte(body))
	var got struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Content, `"SKU"`) || !strings.Contains(got.Content, `"9.99"`) {
		t.Errorf("content = %q, want JSON tables array", got.Content)
	}
}
