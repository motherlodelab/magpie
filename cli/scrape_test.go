package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

type fakeProvider struct {
	t      *testing.T
	mu     sync.Mutex
	script []string
	calls  int
	bodies []string
	// headers parallels bodies: one cloned header map per call.
	headers []http.Header
}

func newFakeProvider(t *testing.T, script ...string) (*httptest.Server, *fakeProvider) {
	t.Helper()
	// Hermetic by contract: ambient MAGPIE_* env (real endpoints/keys)
	// must never redirect the fake provider's adapter.
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_OPENAI_API_KEY", "")
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_OLLAMA_URL", "")
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")
	fp := &fakeProvider{t: t, script: script}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, rerr := io.ReadAll(r.Body)
		if rerr != nil {
			http.Error(w, rerr.Error(), http.StatusBadRequest)
			return
		}
		fp.mu.Lock()
		defer fp.mu.Unlock()
		fp.calls++
		fp.bodies = append(fp.bodies, string(body))
		fp.headers = append(fp.headers, r.Header.Clone())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		idx := min(fp.calls-1, len(fp.script)-1)
		if _, werr := io.WriteString(w, fp.script[idx]); werr != nil {
			fp.t.Errorf("write: %v", werr)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fp
}

func (f *fakeProvider) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func (f *fakeProvider) lastHeader(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.headers) == 0 {
		return ""
	}
	return f.headers[len(f.headers)-1].Get(key)
}

func openAIEnvelope(raw string) string {
	b, merr := json.Marshal(raw)
	if merr != nil {
		panic(merr) // marshaling a string cannot fail
	}
	return `{"choices":[{"message":{"content":` + string(b) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":10}}`
}

// openAIEnvelopeCost adds provider-computed usage.cost (the OpenRouter shape).
func openAIEnvelopeCost(raw string, cost float64) string {
	b, merr := json.Marshal(raw)
	if merr != nil {
		panic(merr) // marshaling a string cannot fail
	}
	cb, merr := json.Marshal(cost) // canonical float rendering
	if merr != nil {
		panic(merr) // marshaling a float cannot fail
	}
	return `{"choices":[{"message":{"content":` + string(b) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":10,"cost":` + string(cb) + `}}`
}

func anthropicEnvelope(raw string) string {
	b, merr := json.Marshal(raw)
	if merr != nil {
		panic(merr) // marshaling a string cannot fail
	}
	return `{"content":[{"type":"text","text":` + string(b) + `}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":10}}`
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustOpenDB(t *testing.T, path string) *store.DB {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return db
}

func mustCount(t *testing.T, db *store.DB, run string) int {
	t.Helper()
	n, err := db.LLMCallCount(run)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func testEnv(t *testing.T, dbName string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("APPDATA", "")
	db := filepath.Join(dir, dbName)
	t.Setenv("MAGPIE_CACHE_DB", db)
	return db
}

func codeOf(err error) int {
	if err == nil {
		return 0
	}
	return exitCode(err) // tests assert the same mapping the process edge uses
}

func TestScrapeNoSchema(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	out := filepath.Join(t.TempDir(), "out.json")
	err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "json", Out: out, Render: "static"})
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	raw := mustRead(t, out)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("stdout not JSON: %v", err)
	}
	if _, ok := doc["markdown"]; !ok {
		t.Error("missing markdown field")
	}
	db := mustOpenDB(t, dbPath)
	n := mustCount(t, db, "")
	if n != 0 {
		t.Errorf("llm_calls = %d, want 0", n)
	}
}

func TestScrapeEndToEndFileURL(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	srv, fp := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	t.Setenv("MAGPIE_BASE_URL", srv.URL)
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
	abs := mustAbs(t, "../testdata/clean/article.html")
	schema := mustAbs(t, "../testdata/extract/price.yaml")
	out := filepath.Join(t.TempDir(), "out.json")
	err := runScrape(t.Context(), "file://"+abs, scrapeOptions{
		Schema: schema, Format: "json", Out: out, Render: "static",
		Provider: "openai", Model: "gpt-4o-mini",
	})
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	if fp.callCount() < 1 {
		t.Fatalf("provider calls = 0, want ≥1")
	}
	raw := mustRead(t, out)
	var doc struct {
		Extracted map[string]any `json:"extracted"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("stdout not JSON: %v", err)
	}
	if doc.Extracted["price"] != 12.99 {
		t.Errorf("price = %v, want 12.99", doc.Extracted["price"])
	}
	db := mustOpenDB(t, dbPath)
	n := mustCount(t, db, "")
	if n < 1 {
		t.Errorf("llm_calls = %d, want ≥1", n)
	}
}

func TestScrapeRenderStaticSPAShell(t *testing.T) {
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/spa-shell.html")
	out := filepath.Join(t.TempDir(), "out.json")
	// Static render must never touch the browser (no Chrome here).
	if err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "json", Out: out, Render: "static"}); err != nil {
		t.Fatalf("scrape spa-shell static: %v", err)
	}
}

func TestScrapeBadFormat(t *testing.T) {
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "csv", Render: "static"})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d (err=%v), want 2 for csv", codeOf(err), err)
	}
	// The format set is unchanged (json|jsonl); only the stale "Phase 1"
	// wording is gone (H1-T05).
	const want = `format "csv" must be json|jsonl`
	if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "Phase 1") {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestMaxCostAbortsBeforeCall(t *testing.T) {
	testEnv(t, "cache.db")
	srv, fp := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	t.Setenv("MAGPIE_BASE_URL", srv.URL)
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
	t.Setenv("MAGPIE_MAX_COST", "0.000001")
	abs := mustAbs(t, "../testdata/clean/article.html")
	schema := mustAbs(t, "../testdata/extract/price.yaml")
	err := runScrape(t.Context(), "file://"+abs, scrapeOptions{
		Schema: schema, Render: "static", Provider: "openai", Model: "gpt-4o-mini",
	})
	if codeOf(err) != 6 {
		t.Fatalf("exit = %d, want 6 (err=%v)", codeOf(err), err)
	}
	if fp.callCount() != 0 {
		t.Errorf("provider calls = %d, want 0", fp.callCount())
	}
}

func TestMissingKeyExit7(t *testing.T) {
	testEnv(t, "cache.db")
	t.Setenv("MAGPIE_OPENAI_API_KEY", "")
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")
	abs := mustAbs(t, "../testdata/clean/article.html")
	schema := mustAbs(t, "../testdata/extract/price.yaml")
	err := runScrape(t.Context(), "file://"+abs, scrapeOptions{
		Schema: schema, Render: "static", Provider: "openai", Model: "gpt-4o-mini",
	})
	if codeOf(err) != 7 {
		t.Fatalf("exit = %d, want 7 (err=%v)", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "magpie config set-key") {
		t.Errorf("error = %v, want set-key hint", err)
	}
}

func TestExtractCmdStdinHTML(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	srv, _ := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	t.Setenv("MAGPIE_BASE_URL", srv.URL)
	t.Setenv("MAGPIE_OPENAI_API_KEY", "test-key")
	html := mustRead(t, "../testdata/clean/article.html")
	// Simulate stdin via temp file (no fetch involved).
	in := filepath.Join(t.TempDir(), "in.html")
	if err := os.WriteFile(in, html, 0o644); err != nil {
		t.Fatal(err)
	}
	schema := mustAbs(t, "../testdata/extract/price.yaml")
	out := filepath.Join(t.TempDir(), "out.json")
	err := runExtract(t.Context(), extractOptions{
		Schema: schema, ContentType: "html", Provider: "openai",
		Model: "gpt-4o-mini", Out: out, File: in,
	})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	raw := mustRead(t, out)
	var doc struct {
		Extracted map[string]any `json:"extracted"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("stdout not JSON: %v", err)
	}
	if doc.Extracted["price"] != 12.99 {
		t.Errorf("price = %v", doc.Extracted["price"])
	}
	db := mustOpenDB(t, dbPath)
	n := mustCount(t, db, "")
	if n < 1 {
		t.Errorf("llm_calls = %d, want ≥1", n)
	}
}

func TestScrape_Exit8(t *testing.T) {
	testEnv(t, "cache.db")
	raw, err := os.ReadFile("../testdata/quality/challenge-akamai.html")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(raw) //nolint:errcheck // httptest local; short write unactionable
	}))
	t.Cleanup(srv.Close)
	err = runScrape(t.Context(), srv.URL, scrapeOptions{Format: "json", Render: "static"})
	if codeOf(err) != 8 {
		t.Fatalf("exit = %d, want 8 (err=%v)", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "quality blocked (access-denied)") {
		t.Errorf("error = %v, want typed issue", err)
	}
}

func TestScrape_PageFormatFlags(t *testing.T) {
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	out := filepath.Join(t.TempDir(), "out.txt")
	if err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "json", Render: "static", PageFormat: "llm", Out: out}); err != nil {
		t.Fatalf("llm: %v", err)
	}
	if body := string(mustRead(t, out)); !strings.Contains(body, "## Links") {
		t.Errorf("llm output lacks ## Links:\n%s", body)
	}
	if err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "json", Render: "static", PageFormat: "bogus"}); codeOf(err) != 2 {
		t.Errorf("bogus page-format exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
}

func TestScrape_PageFormatLeavesConfig(t *testing.T) {
	// --page-format llm must not trip crawl's Config.Format validation:
	// exit 0 proves the flag stayed out of cfg.Format.
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	out := filepath.Join(t.TempDir(), "out.txt")
	if err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "jsonl", Render: "static", PageFormat: "llm", Out: out}); err != nil {
		t.Fatalf("scrape: %v", err)
	}
}

func TestScrape_ScopeAndProfileFlags(t *testing.T) {
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	out := filepath.Join(t.TempDir(), "out.txt")
	if err := runScrape(t.Context(), "file://"+abs, scrapeOptions{
		Format: "json", Render: "static", Include: []string{"article"},
		HeaderProfile: "firefox", Cookies: "a=b", Out: out,
	}); err != nil {
		t.Fatalf("scrape: %v", err)
	}
}

func TestScrape_VerticalUnknown(t *testing.T) {
	testEnv(t, "cache.db")
	// Nonexistent file: a fetch attempt would exit 1, so exit 2 proves
	// unknown-name validation runs pre-I/O.
	err := runScrape(t.Context(), "file:///nonexistent-vertical-probe.html", scrapeOptions{Format: "json", Render: "static", Vertical: "tumblr"})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "tumblr") {
		t.Errorf("error = %v, want name", err)
	}
}

func TestScrape_VerticalMismatch(t *testing.T) {
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "json", Render: "static", Vertical: "reddit"})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "does not handle") {
		t.Errorf("error = %v, want 'does not handle'", err)
	}
}

func TestScrape_VerticalHelp(t *testing.T) {
	usage := newScrapeCmd().UsageString()
	if !strings.Contains(usage, "auto") {
		t.Errorf("scrape usage lacks 'auto':\n%s", usage)
	}
	if !strings.Contains(usage, "default off") {
		t.Errorf("scrape usage lacks default-off note:\n%s", usage)
	}
}

// TestScrape_ScreenshotDoc: without --out the screenshot must surface
// the base64 PNG in a JSON envelope (content field) — regression for
// the silent-drop bug where the base64 never reached any output.
func TestScrape_ScreenshotDoc(t *testing.T) {
	png := "iVBORw0KGgo" // PNG magic, base64-shaped; no capture needed
	doc, err := screenshotDoc(scrape.Result{URL: "https://x", FinalURL: "https://x", Rendered: png})
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]string
	if err := json.Unmarshal([]byte(doc), &env); err != nil {
		t.Fatalf("envelope not JSON: %v", doc)
	}
	if env["content"] != png {
		t.Errorf("content = %q, want the base64 PNG", env["content"])
	}
	if env["page_format"] != "screenshot" {
		t.Errorf("page_format = %q, want screenshot", env["page_format"])
	}
}

// TestScrape_PageFormatRawAndHTML: --page-format raw|html must print the
// rendered page content itself — the markdown envelope has no field for
// it, so falling through there silently dropped the requested content
// (same silent-drop class as the screenshot regression).
func TestScrape_PageFormatRawAndHTML(t *testing.T) {
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	want, err := os.ReadFile("../testdata/clean/article.html")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.txt")

	err = runScrape(t.Context(), "file://"+abs, scrapeOptions{PageFormat: "raw", Out: out, Render: "static"})
	if err != nil {
		t.Fatalf("raw: %v", err)
	}
	if got := mustRead(t, out); string(got) != string(want) {
		t.Errorf("raw output %d bytes, want byte-equal body (%d)", len(got), len(want))
	}

	err = runScrape(t.Context(), "file://"+abs, scrapeOptions{PageFormat: "html", Out: out, Render: "static"})
	if err != nil {
		t.Fatalf("html: %v", err)
	}
	htmlOut := mustRead(t, out)
	if len(htmlOut) == 0 || !strings.Contains(string(htmlOut), "<") {
		t.Errorf("html output empty or not markup (%d bytes)", len(htmlOut))
	}
}

// TestScrape_XHREnvelope — Phase J: the markdown envelope carries the
// xhr array only when captures exist (additive-omitempty: existing
// envelopes byte-identical). Constructed Result — the envelope function
// IS the output contract; no fetcher fake behind it (screenshotDoc
// precedent).
func TestScrape_XHREnvelope(t *testing.T) {
	canned := []fetch.XHRCapture{{
		URL: "https://x/api/data", Status: 200,
		MIMEType: "application/json", Body: `{"ok":true}`,
	}}
	doc, err := markdownDoc(scrape.Result{URL: "https://x", FinalURL: "https://x", Title: "t", XHR: canned})
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		URL string             `json:"url"`
		XHR []fetch.XHRCapture `json:"xhr"`
	}
	if err := json.Unmarshal([]byte(doc), &env); err != nil {
		t.Fatalf("envelope not JSON: %v", doc)
	}
	if len(env.XHR) != 1 || env.XHR[0].URL != "https://x/api/data" ||
		env.XHR[0].Status != 200 || env.XHR[0].MIMEType != "application/json" ||
		env.XHR[0].Body != `{"ok":true}` {
		t.Errorf("xhr = %+v, want the canned capture intact", env.XHR)
	}

	// nil XHR → no xhr key at all (additiveness: no envelope drift).
	doc, err = markdownDoc(scrape.Result{URL: "https://x", FinalURL: "https://x", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(doc), &raw); err != nil {
		t.Fatalf("envelope not JSON: %v", doc)
	}
	if _, present := raw["xhr"]; present {
		t.Error("nil XHR must omit the xhr key entirely")
	}

	// Phase BB byte-identity: with neither captures nor suggestions the
	// envelope is exactly the pre-BB shape — the five original keys, in
	// order, written out here as master printed them.
	const want = "{\n  \"url\": \"https://x\",\n  \"final_url\": \"https://x\",\n  \"title\": \"t\",\n  \"markdown\": \"\",\n  \"structured_data\": null\n}"
	if !bytes.Equal([]byte(doc), []byte(want)) {
		t.Errorf("no-flag markdown envelope drifted:\n got %s\nwant %s", doc, want)
	}

	// Suggestions without captures: a sibling `suggested_api` key, still
	// no `xhr` key, and nothing else changed.
	doc, err = markdownDoc(scrape.Result{URL: "https://x", FinalURL: "https://x", Title: "t", SuggestedEndpoints: suggestedFixture()})
	if err != nil {
		t.Fatal(err)
	}
	var keyed map[string]json.RawMessage
	if err := json.Unmarshal([]byte(doc), &keyed); err != nil {
		t.Fatalf("envelope not JSON: %v", doc)
	}
	wantKeys := []string{"final_url", "markdown", "structured_data", "suggested_api", "title", "url"}
	if got := mapKeys(keyed); !reflect.DeepEqual(got, wantKeys) {
		t.Fatalf("keys = %v, want %v (suggested_api added, xhr absent)", got, wantKeys)
	}
	if got, want := compact(t, keyed["suggested_api"]), compact(t, mustJSON(t, suggestedFixture())); !bytes.Equal(got, want) {
		t.Errorf("suggested_api = %s, want %s", got, want)
	}
}

// TestScrape_XHRJSONEnvelope — the page-format json path re-marshals the
// page's own JSON to inject the xhr array; UseNumber must keep the
// original number literals verbatim (plain Unmarshal rounds through
// float64, silently corrupting IDs above 2^53).
func TestScrape_XHRJSONEnvelope(t *testing.T) {
	rendered := `{"id":9007199254740993,"ok":true,"ts":1735689600000}`
	canned := []fetch.XHRCapture{{URL: "https://x/api", Status: 200}}
	doc, err := xhrJSONEnvelope(rendered, canned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc, "9007199254740993") {
		t.Errorf("big int corrupted by float64 round-trip:\n%s", doc)
	}
	if !strings.Contains(doc, `"xhr"`) {
		t.Error("xhr key missing from envelope")
	}
	// Phase BB byte-identity: the xhr-only envelope is exactly the pre-BB
	// shape — the fixture re-marshalled with xhr and nothing else.
	if want := remarshal(t, rendered, map[string]any{"xhr": canned}); !bytes.Equal([]byte(doc), want) {
		t.Errorf("xhr-only envelope drifted:\n got %s\nwant %s", doc, want)
	}

	// Suggest-only: suggested_api injected, xhr ABSENT (never null).
	doc, err = xhrJSONEnvelope(rendered, nil, suggestedFixture())
	if err != nil {
		t.Fatal(err)
	}
	if want := remarshal(t, rendered, map[string]any{"suggested_api": suggestedFixture()}); !bytes.Equal([]byte(doc), want) {
		t.Errorf("suggest-only envelope:\n got %s\nwant %s", doc, want)
	}
	if strings.Contains(doc, `"xhr"`) {
		t.Errorf("suggest-only envelope carries an xhr key (a null would be a contract change):\n%s", doc)
	}

	// Both empty: the page JSON re-marshalled, no injected key at all.
	doc, err = xhrJSONEnvelope(rendered, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := remarshal(t, rendered, nil); !bytes.Equal([]byte(doc), want) {
		t.Errorf("empty envelope drifted:\n got %s\nwant %s", doc, want)
	}
	if strings.Contains(doc, "xhr") || strings.Contains(doc, "suggested_api") {
		t.Errorf("empty envelope injected a key:\n%s", doc)
	}
}

// TestScrape_BadCDPExit2 — --cdp-url with a bad scheme is rejected
// pre-I/O (exit 2): the target is a nonexistent file, so any fetch would
// exit differently — exit 2 proves validation ran first.
func TestScrape_BadCDPExit2(t *testing.T) {
	testEnv(t, "cache.db")
	err := runScrape(t.Context(), "file:///nonexistent-cdp-probe.html", scrapeOptions{Format: "json", CDP: "ftp://b:9222"})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
	if strings.Contains(err.Error(), "user:pass") {
		t.Errorf("error leaks credentials: %v", err)
	}
}

// TestScrape_BadCaptureXHRExit2 — an invalid capture regexp is a usage
// error before any I/O.
func TestScrape_BadCaptureXHRExit2(t *testing.T) {
	testEnv(t, "cache.db")
	err := runScrape(t.Context(), "file:///nonexistent-xhr-probe.html", scrapeOptions{Format: "json", CaptureXHR: []string{"[bad"}})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
}

// TestXHREnvelope_Injection — page-format json + captures: same envelope
// keys plus xhr; the rendered JSON shape is untouched otherwise.
func TestXHREnvelope_Injection(t *testing.T) {
	rendered := `{
  "url": "https://x",
  "markdown": "md"
}`
	canned := []fetch.XHRCapture{{URL: "https://x/api", Status: 200, Body: "1"}}
	doc, err := xhrJSONEnvelope(rendered, canned, nil)
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(doc), &env); err != nil {
		t.Fatalf("not JSON: %v", doc)
	}
	if env["url"] != "https://x" || env["markdown"] != "md" {
		t.Errorf("original keys lost: %v", env)
	}
	xhrs, ok := env["xhr"].([]any)
	if !ok || len(xhrs) != 1 {
		t.Fatalf("xhr = %#v, want one capture", env["xhr"])
	}
	if first := xhrs[0].(map[string]any); first["url"] != "https://x/api" || first["status"] != float64(200) {
		t.Errorf("capture = %v, want the canned capture", first)
	}
}

// --- Phase BB: --suggest-api ---

func suggestedFixture() []scrape.EndpointSuggestion {
	return []scrape.EndpointSuggestion{
		{URL: "https://x/api/items", Score: 6, Items: 12, Keys: []string{"id", "name"}, Reasons: []string{"array of 12 objects", "same host"}},
		{URL: "https://x/api/stock", Score: 4, Items: 3, Keys: []string{"id"}, Reasons: []string{"array of 3 objects", "path hint /api"}},
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// compact re-marshals a raw JSON value without whitespace, so two
// serializations of the same value compare byte for byte.
func compact(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("raw value not JSON: %v (%s)", err, raw)
	}
	return mustJSON(t, v)
}

func mapKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// remarshal is the page-json envelope's UseNumber re-marshal, written out
// here so the byte-identity assertions compare against something other
// than the function under test. extra keys are injected after the decode.
func remarshal(t *testing.T, rendered string, extra map[string]any) []byte {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(rendered))
	dec.UseNumber()
	var env map[string]any
	if err := dec.Decode(&env); err != nil {
		t.Fatalf("fixture not JSON: %v", err)
	}
	for k, v := range extra {
		env[k] = v
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestScrape_SuggestAPIEnvelope — the page-format json envelope carries
// the ranked candidates under suggested_api (two entries, fields intact)
// and NO xhr key: a suggest-only run has no captures, and a null would be
// a contract change.
func TestScrape_SuggestAPIEnvelope(t *testing.T) {
	doc, err := xhrJSONEnvelope(`{"url":"https://x","markdown":"md"}`, nil, suggestedFixture())
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(doc), &env); err != nil {
		t.Fatalf("not JSON: %v", doc)
	}
	if env["url"] != "https://x" || env["markdown"] != "md" {
		t.Errorf("original keys lost: %v", env)
	}
	if _, has := env["xhr"]; has {
		t.Fatalf("xhr key present (%v) on a suggest-only envelope; want it absent, never null", env["xhr"])
	}
	if got, want := compact(t, mustJSON(t, env["suggested_api"])), compact(t, mustJSON(t, suggestedFixture())); !bytes.Equal(got, want) {
		t.Errorf("suggested_api = %s, want %s", got, want)
	}
}

// TestScrape_SuggestMarkdownEnvelope — the markdown envelope carries the
// candidates the same way (a sibling of xhr in markdownOut). The
// "only when non-empty" half is TestScrape_XHREnvelope's literal pin.
func TestScrape_SuggestMarkdownEnvelope(t *testing.T) {
	doc, err := markdownDoc(scrape.Result{URL: "https://x", FinalURL: "https://x", Title: "t", SuggestedEndpoints: suggestedFixture()})
	if err != nil {
		t.Fatal(err)
	}
	var keyed map[string]json.RawMessage
	if err := json.Unmarshal([]byte(doc), &keyed); err != nil {
		t.Fatalf("not JSON: %v", doc)
	}
	if got, want := compact(t, keyed["suggested_api"]), compact(t, mustJSON(t, suggestedFixture())); !bytes.Equal(got, want) {
		t.Errorf("suggested_api = %s, want %s", got, want)
	}
}

// TestScrape_PageJSONDoc — the page-format json dispatch. Neither captures
// nor suggestions → the rendered page verbatim (the no-flag path,
// byte-identical by construction). Suggestions alone → the envelope: the
// guard that would have dropped suggested_api on every suggest-only run
// (plan §0.2). Each key appears exactly when its input is non-empty —
// absent, never null.
func TestScrape_PageJSONDoc(t *testing.T) {
	const rendered = `{"url":"https://x","markdown":"md"}`
	canned := []fetch.XHRCapture{{URL: "https://x/api", Status: 200}}
	for name, r := range map[string]scrape.Result{
		"no flag":        {Rendered: rendered},
		"flag, no ranks": {Rendered: rendered, SuggestedEndpoints: []scrape.EndpointSuggestion{}},
		"empty captures": {Rendered: rendered, XHR: []fetch.XHRCapture{}},
	} {
		doc, err := pageJSONDoc(r)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if doc != rendered {
			t.Errorf("%s: output = %q, want the rendered page verbatim", name, doc)
		}
	}
	for name, r := range map[string]scrape.Result{
		"suggest-only": {Rendered: rendered, SuggestedEndpoints: suggestedFixture()},
		"xhr-only":     {Rendered: rendered, XHR: canned},
		"both":         {Rendered: rendered, XHR: canned, SuggestedEndpoints: suggestedFixture()},
	} {
		doc, err := pageJSONDoc(r)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		extra := map[string]any{}
		if len(r.XHR) > 0 {
			extra["xhr"] = r.XHR
		}
		if len(r.SuggestedEndpoints) > 0 {
			extra["suggested_api"] = r.SuggestedEndpoints
		}
		if want := remarshal(t, rendered, extra); !bytes.Equal([]byte(doc), want) {
			t.Errorf("%s:\n got %s\nwant %s", name, doc, want)
		}
	}
}

// TestScrape_SuggestStaticExit2PreIO — --render static --suggest-api is a
// usage error before any I/O: exit 2, the house message, zero requests on
// an origin that would answer — through runScrape and through the cobra
// command (the flag reaches scrape's boundary).
func TestScrape_SuggestStaticExit2PreIO(t *testing.T) {
	testEnv(t, "cache.db")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("<html><body><p>ok</p></body></html>")) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)
	const want = "scrape: suggest-api requires browser rendering (render auto|browser, not static)"

	err := runScrape(t.Context(), srv.URL, scrapeOptions{Format: "json", Render: "static", SuggestAPI: true})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d (err=%v), want 2", codeOf(err), err)
	}
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}

	resetGlobals()
	root := rootCmd()
	captureOutput(t, func() {
		root.SetArgs([]string{"scrape", srv.URL, "--render", "static", "--suggest-api"})
		err = root.Execute()
	})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), want) {
		t.Errorf("cobra: exit = %d err=%v, want 2 with the house message", codeOf(err), err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("server hit %d times; the rejection must be pre-I/O", n)
	}
}

// TestScrape_SuggestHintOnQualityGate — a --suggest-api run whose page
// fails the quality gate (exit 8) still surfaces its suggestions: one
// stderr line each, stdout untouched (the page-json envelope is
// success-only). Guards: a non-quality error, and a quality error with no
// suggestions, print nothing.
func TestScrape_SuggestHintOnQualityGate(t *testing.T) {
	qe := &clean.QualityError{Issue: clean.IssueEmpty, URL: "https://x"}
	stdout, stderr := captureOutput(t, func() { printSuggestHints(scrape.Result{SuggestedEndpoints: suggestedFixture()}, qe) })
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on the error path", stdout)
	}
	want := "suggested_api: https://x/api/items  (score 6, items 12, keys: id,name)\n" +
		"suggested_api: https://x/api/stock  (score 4, items 3, keys: id)\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	// A capture cut at the 64 KiB cap: items is a lower bound, and the line says so.
	_, stderr = captureOutput(t, func() {
		printSuggestHints(scrape.Result{SuggestedEndpoints: []scrape.EndpointSuggestion{{URL: "https://x/api/big", Score: 7, Items: 40, Keys: []string{"id"}, Truncated: true}}}, qe)
	})
	if want := "suggested_api: https://x/api/big  (score 7, items ≥40 truncated, keys: id)\n"; stderr != want {
		t.Errorf("truncated stderr = %q, want %q", stderr, want)
	}
	if code := exitCode(qe); code != 8 {
		t.Errorf("exitCode(QualityError) = %d, want 8", code)
	}
	for _, tc := range []struct {
		name string
		res  scrape.Result
		err  error
	}{
		{"plain error", scrape.Result{SuggestedEndpoints: suggestedFixture()}, errors.New("boom")},
		{"quality error without suggestions", scrape.Result{}, qe},
	} {
		_, stderr := captureOutput(t, func() { printSuggestHints(tc.res, tc.err) })
		if stderr != "" {
			t.Errorf("%s: stderr = %q, want nothing", tc.name, stderr)
		}
	}
}

// TestScrape_SuggestAPIFlag — a bool flag on scrape, help names the
// browser-only constraint.
func TestScrape_SuggestAPIFlag(t *testing.T) {
	f := newScrapeCmd().Flags().Lookup("suggest-api")
	if f == nil {
		t.Fatal("--suggest-api not registered on scrape")
	}
	if f.Value.Type() != "bool" || f.DefValue != "false" {
		t.Errorf("type/default = %s/%s, want bool/false", f.Value.Type(), f.DefValue)
	}
	for _, want := range []string{"suggest", "browser rendering only"} {
		if !strings.Contains(f.Usage, want) {
			t.Errorf("usage %q missing %q", f.Usage, want)
		}
	}
}

// TestScrape_SuggestAbsentFromExtractedAndVerticalDocs — a schema run or
// a vertical run is not a discovery run: neither envelope carries
// suggested_api even when the result has candidates (documented
// non-surfacing, pinned).
func TestScrape_SuggestAbsentFromExtractedAndVerticalDocs(t *testing.T) {
	edoc, err := extractedDoc(scrape.Result{URL: "https://x", FinalURL: "https://x", Title: "t",
		Record: map[string]any{"title": "t"}, SuggestedEndpoints: suggestedFixture()})
	if err != nil {
		t.Fatal(err)
	}
	vdoc, err := verticalDoc(scrape.Result{URL: "https://x", FinalURL: "https://x", Title: "t",
		Vertical: "reddit", Record: map[string]any{"title": "t"}, SuggestedEndpoints: suggestedFixture()})
	if err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{"extracted": edoc, "vertical": vdoc} {
		if strings.Contains(doc, "suggested_api") {
			t.Errorf("%s envelope carries suggested_api:\n%s", name, doc)
		}
	}
	// Vacuity guard: the same candidates DO surface in the discovery envelopes.
	if !strings.Contains(mustPageJSON(t), "suggested_api") {
		t.Error("page-json envelope lost suggested_api; the absence above proves nothing")
	}
}

func mustPageJSON(t *testing.T) string {
	t.Helper()
	doc, err := xhrJSONEnvelope(`{}`, nil, suggestedFixture())
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// TestScrape_NoSuggestFlagByteIdentical — without --suggest-api, the
// page-json and markdown outputs are byte-identical to what master
// printed before the flag existed. The goldens were captured from the
// tree at b10fd6d (the commit before Phase BB) with this exact run; the
// absolute fixture path is the only machine-specific byte, normalized.
func TestScrape_NoSuggestFlagByteIdentical(t *testing.T) {
	testEnv(t, "cache.db")
	abs := mustAbs(t, "../testdata/clean/article.html")
	for _, tc := range []struct{ name, pageFormat, golden string }{
		{"page json", "json", "scrape-no-flag-page.json"},
		{"markdown", "", "scrape-no-flag-markdown.json"},
	} {
		out := filepath.Join(t.TempDir(), "out.json")
		if err := runScrape(t.Context(), "file://"+abs, scrapeOptions{Format: "json", Out: out, Render: "static", PageFormat: tc.pageFormat}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := bytes.ReplaceAll(mustRead(t, out), []byte(abs), []byte("<FIXTURE>"))
		if want := mustRead(t, "../testdata/cli/"+tc.golden); !bytes.Equal(got, want) {
			t.Errorf("%s output drifted from the pre-BB golden:\n got %s\nwant %s", tc.name, got, want)
		}
	}
}

// TestScrape_BlockAssetsStaticExit2PreIO — F-12: --render static
// --block-assets is a usage error before any I/O (exit 2, the house
// message, zero requests), through runScrape and the cobra command; the
// --full-page flag parses and rides the run (it only affects the browser
// path's screenshot verb, so a static page with it is fine).
func TestScrape_BlockAssetsStaticExit2PreIO(t *testing.T) {
	testEnv(t, "cache.db")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("<html><body><p>ok</p></body></html>")) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)
	const want = "scrape: block-assets requires browser rendering (render auto|browser, not static)"

	err := runScrape(t.Context(), srv.URL, scrapeOptions{Format: "json", Render: "static", BlockAssets: true})
	if codeOf(err) != 2 {
		t.Fatalf("exit = %d (err=%v), want 2", codeOf(err), err)
	}
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}

	resetGlobals()
	root := rootCmd()
	captureOutput(t, func() {
		root.SetArgs([]string{"scrape", srv.URL, "--render", "static", "--block-assets"})
		err = root.Execute()
	})
	if codeOf(err) != 2 || !strings.Contains(err.Error(), want) {
		t.Errorf("cobra: exit = %d err=%v, want 2 with the house message", codeOf(err), err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("server hit %d times; the rejection must be pre-I/O", n)
	}

	// --full-page parses and rides a static run untouched (the page is
	// fetched normally; the flag has no browser to act on).
	resetGlobals()
	root = rootCmd()
	captureOutput(t, func() {
		root.SetArgs([]string{"scrape", srv.URL, "--render", "static", "--full-page", "--format", "json"})
		err = root.Execute()
	})
	if err != nil {
		t.Errorf("--full-page on a static run: %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("server hit %d times, want 1", n)
	}
}
