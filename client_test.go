package magpie_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
)

const testArticleHTML = `<!doctype html>
<html>
<head><title>Widget Handbook</title></head>
<body>
<article>
<h1>Widget Handbook</h1>
<p>The Acme Widget costs $42.00 and ships worldwide with a five-year warranty. Contact support@example.com for bulk pricing and technical specifications.</p>
<p>Designed for reliable daily operation in industrial and laboratory environments, every unit is calibrated before dispatch.</p>
</article>
</body>
</html>`

type stubExtractor struct {
	rec     map[string]any
	onInput func(extract.ExtractInput)
}

func (s stubExtractor) Name() string { return "stub" }

func (s stubExtractor) Extract(_ context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	if s.onInput != nil {
		s.onInput(in)
	}
	cp := make(map[string]any, len(s.rec))
	for k, v := range s.rec {
		cp[k] = v
	}
	raw, err := json.Marshal(cp)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{
		Record:   cp,
		Raw:      raw,
		Provider: "stub",
		Model:    "stub-1",
		Attempts: 1,
	}, nil
}

var (
	wasmBuildOnce sync.Once
	wasmBuildDir  string
	wasmBuildPath string
	wasmBuildErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if wasmBuildDir != "" {
		_ = os.RemoveAll(wasmBuildDir) //nolint:errcheck // test teardown
	}
	os.Exit(code)
}

func closeClient(t *testing.T, c *magpie.Client) {
	t.Helper()
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
}

func buildTestWASMTransform(t *testing.T) string {
	t.Helper()
	wasmBuildOnce.Do(func() {
		src := `package main

import (
	"encoding/json"
	"unsafe"
)

//go:wasmimport magpie magpie_get_input
func magpieGetInput() uint64

//go:wasmimport magpie magpie_set_output
func magpieSetOutput(ptr, length uint32)

var allocs [][]byte

//go:wasmexport magpie_api_version
func magpieAPIVersion() uint32 { return 10000 }

//go:wasmexport magpie_alloc
func magpieAlloc(size uint32) uint32 {
	if size == 0 {
		return 0
	}
	b := make([]byte, size)
	allocs = append(allocs, b)
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

func unpack(v uint64) []byte {
	ptr, length := uint32(v>>32), uint32(v)
	if ptr == 0 || length == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
}

//go:wasmexport run
func run() uint32 {
	var rec map[string]any
	if err := json.Unmarshal(unpack(magpieGetInput()), &rec); err != nil {
		return 1
	}
	if _, ok := rec["email"]; ok {
		rec["email"] = "REDACTED"
	}
	out, _ := json.Marshal(rec)
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
`
		dir, err := os.MkdirTemp("", "magpie-test-wasm-*")
		if err != nil {
			wasmBuildErr = err
			return
		}
		wasmBuildDir = dir
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testwasm\n\ngo 1.24\n"), 0o600); err != nil {
			wasmBuildErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o600); err != nil {
			wasmBuildErr = err
			return
		}
		outPath := filepath.Join(dir, "redact.wasm")
		cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", outPath, ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if out, err := cmd.CombinedOutput(); err != nil {
			wasmBuildErr = errors.New("compile test wasm: " + err.Error() + "\n" + string(out))
			return
		}
		wasmBuildPath = outPath
	})
	if wasmBuildErr != nil {
		t.Fatal(wasmBuildErr)
	}
	return wasmBuildPath
}

func TestClient_Scrape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(testArticleHTML)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)

	t.Run("markdown", func(t *testing.T) {
		c, err := magpie.New(magpie.WithTempDB())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		closeClient(t, c)

		res, err := c.Scrape(context.Background(), srv.URL, magpie.WithRender("static"), magpie.WithPageFormat("text"))
		if err != nil {
			t.Fatalf("Scrape: %v", err)
		}
		if res.Title != "Widget Handbook" {
			t.Errorf("Title = %q, want %q", res.Title, "Widget Handbook")
		}
		if !strings.Contains(res.Markdown, "Acme Widget") {
			t.Errorf("Markdown missing expected content: %q", res.Markdown)
		}
		if !strings.Contains(res.Rendered, "Acme Widget") {
			t.Errorf("Rendered missing expected content: %q", res.Rendered)
		}
	})

	t.Run("schema_and_wasm", func(t *testing.T) {
		wasmPath := buildTestWASMTransform(t)
		sch, err := extract.ParseSchema([]byte(`{
			"type": "object",
			"properties": {
				"name": {"type": "string"},
				"email": {"type": "string"}
			},
			"required": ["name", "email"]
		}`))
		if err != nil {
			t.Fatalf("ParseSchema: %v", err)
		}

		c, err := magpie.New(
			magpie.WithTempDB(),
			magpie.WithWASM(wasmPath),
			magpie.WithExtractor(stubExtractor{rec: map[string]any{
				"name":  "Acme Widget",
				"email": "support@example.com",
			}}),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		closeClient(t, c)

		res, err := c.Scrape(context.Background(), srv.URL, magpie.WithSchema(sch), magpie.WithUseCache(false))
		if err != nil {
			t.Fatalf("Scrape(schema+wasm): %v", err)
		}
		if res.Record["name"] != "Acme Widget" {
			t.Errorf("Record[name] = %v, want %q", res.Record["name"], "Acme Widget")
		}
		if res.Record["email"] != "REDACTED" {
			t.Errorf("Record[email] = %v, want %q", res.Record["email"], "REDACTED")
		}

		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if _, err := c.Scrape(context.Background(), srv.URL); !errors.Is(err, magpie.ErrClosed) {
			t.Errorf("Scrape after Close err = %v, want ErrClosed", err)
		}
	})
}

func TestClient_Extract(t *testing.T) {
	sch, err := extract.ParseSchema([]byte(`{
		"type": "object",
		"properties": {
			"name": {"type": "string"},
			"email": {"type": "string"}
		},
		"required": ["name", "email"]
	}`))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}

	t.Run("html_default_and_wasm", func(t *testing.T) {
		wasmPath := buildTestWASMTransform(t)
		var gotInput extract.ExtractInput
		c, err := magpie.New(
			magpie.WithTempDB(),
			magpie.WithWASM(wasmPath),
			magpie.WithExtractor(stubExtractor{
				rec: map[string]any{"name": "Acme Widget", "email": "support@example.com"},
				onInput: func(in extract.ExtractInput) {
					gotInput = in
				},
			}),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		closeClient(t, c)

		res, err := c.Extract(context.Background(), testArticleHTML, sch)
		if err != nil {
			t.Fatalf("Extract(html): %v", err)
		}
		if strings.Contains(gotInput.Markdown, "<article>") || !strings.Contains(gotInput.Markdown, "Acme Widget") {
			t.Errorf("cleaned markdown unexpected: %q", gotInput.Markdown)
		}
		if res.Record["name"] != "Acme Widget" {
			t.Errorf("Record[name] = %v, want %q", res.Record["name"], "Acme Widget")
		}
		if res.Record["email"] != "REDACTED" {
			t.Errorf("Record[email] = %v, want %q", res.Record["email"], "REDACTED")
		}
		if !strings.Contains(string(res.Raw), `"REDACTED"`) {
			t.Errorf("Raw = %s, want REDACTED", string(res.Raw))
		}
	})

	t.Run("markdown_passthrough_and_validation", func(t *testing.T) {
		var gotInput extract.ExtractInput
		c, err := magpie.New(
			magpie.WithTempDB(),
			magpie.WithExtractor(stubExtractor{
				rec: map[string]any{"name": "Widget", "email": "hi@example.com"},
				onInput: func(in extract.ExtractInput) {
					gotInput = in
				},
			}),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		closeClient(t, c)

		md := "# Widget\n\nPrice: $42"
		res, err := c.Extract(context.Background(), md, sch, magpie.WithContentType("markdown"))
		if err != nil {
			t.Fatalf("Extract(markdown): %v", err)
		}
		if gotInput.Markdown != md {
			t.Errorf("Markdown = %q, want %q", gotInput.Markdown, md)
		}
		if res.Record["name"] != "Widget" {
			t.Errorf("Record[name] = %v, want %q", res.Record["name"], "Widget")
		}
		if _, err := c.Extract(context.Background(), md, nil); err == nil {
			t.Error("Extract(nil schema) = nil error, want error")
		}
		if _, err := c.Extract(context.Background(), md, sch, magpie.WithContentType("xml")); err == nil {
			t.Error("Extract(bad content_type) = nil error, want error")
		}
	})
}

func TestClient_Crawl(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n")) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Home</title></head><body><article><h1>Catalog Home</h1><p>Explore our industrial widget documentation and engineering guides in full detail below.</p><p>Read <a href="/page-1">Widget One</a> and <a href="/page-2">Widget Two</a> for complete technical manuals.</p></article></body></html>`)) //nolint:errcheck // httptest local
		case "/page-1":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Widget One</title></head><body><article><h1>Widget One</h1><p>Widget One is a precision mechanical assembly built for continuous laboratory operation with full calibration certificates included.</p></article></body></html>`)) //nolint:errcheck // httptest local
		case "/page-2":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Widget Two</title></head><body><article><h1>Widget Two</h1><p>Widget Two extends the platform with modular sensor ports and field-replaceable gaskets for long service life.</p></article></body></html>`)) //nolint:errcheck // httptest local
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	t.Run("corpus_default", func(t *testing.T) {
		c, err := magpie.New(magpie.WithTempDB())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		closeClient(t, c)

		var got []map[string]any
		res, err := c.Crawl(context.Background(), srv.URL+"/",
			magpie.WithMaxPages(5),
			magpie.WithMaxDepth(2),
			magpie.WithRate(100),
			magpie.WithNoSitemap(true),
			magpie.WithOnRecord(func(rec map[string]any) {
				got = append(got, rec)
			}),
		)
		if err != nil {
			t.Fatalf("Crawl(corpus): %v", err)
		}
		if res.PagesOK != 3 || res.PagesErr != 0 || res.Records != 3 {
			t.Fatalf("Crawl result = %+v, want PagesOK=3 PagesErr=0 Records=3", res)
		}
		if len(got) != 3 {
			t.Fatalf("OnRecord count = %d, want 3", len(got))
		}
	})

	t.Run("schema_with_extractor", func(t *testing.T) {
		sch, err := extract.ParseSchema([]byte(`{
			"type": "object",
			"properties": {"title": {"type": "string"}},
			"required": ["title"]
		}`))
		if err != nil {
			t.Fatalf("ParseSchema: %v", err)
		}
		c, err := magpie.New(
			magpie.WithTempDB(),
			magpie.WithExtractor(stubExtractor{rec: map[string]any{"title": "Catalog Item"}}),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		closeClient(t, c)

		var got []map[string]any
		res, err := c.Crawl(context.Background(), srv.URL+"/",
			magpie.WithCrawlSchema(sch),
			magpie.WithMaxPages(2),
			magpie.WithMaxDepth(1),
			magpie.WithRate(100),
			magpie.WithNoSitemap(true),
			magpie.WithOnRecord(func(rec map[string]any) {
				got = append(got, rec)
			}),
		)
		if err != nil {
			t.Fatalf("Crawl(schema): %v", err)
		}
		if res.PagesOK != 2 || res.Records != 2 {
			t.Fatalf("Crawl result = %+v, want PagesOK=2 Records=2", res)
		}
		if len(got) != 2 {
			t.Fatalf("OnRecord count = %d, want 2", len(got))
		}
		extracted, _ := got[0]["extracted"].(map[string]any)
		if extracted["title"] != "Catalog Item" {
			t.Fatalf("records = %+v, want extracted.title=Catalog Item", got)
		}
	})
}

func TestClient_Batch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/a":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Page Alpha</title></head><body><article><h1>Page Alpha</h1><p>Alpha article content describing calibration methods and test tolerances for industrial instruments.</p></article></body></html>`)) //nolint:errcheck // httptest local
		case "/b":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Page Beta</title></head><body><article><h1>Page Beta</h1><p>Beta article content describing electrical safety checks and enclosure ratings for field units.</p></article></body></html>`)) //nolint:errcheck // httptest local
		case "/c":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Page Gamma</title></head><body><article><h1>Page Gamma</h1><p>Gamma article content describing preventive maintenance schedules and spare parts inventory.</p></article></body></html>`)) //nolint:errcheck // httptest local
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	c, err := magpie.New(magpie.WithTempDB())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	closeClient(t, c)

	urls := []string{srv.URL + "/a", srv.URL + "/b", srv.URL + "/c"}
	items, err := c.Batch(context.Background(), urls, magpie.WithBatchConcurrency(2), magpie.WithBatchRender("static"))
	if err != nil {
		t.Fatalf("Batch: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("len(items) = %d, want 3", len(items))
	}
	wantTitles := []string{"Page Alpha", "Page Beta", "Page Gamma"}
	for i, want := range wantTitles {
		if !items[i].OK {
			t.Errorf("items[%d] not OK: %+v", i, items[i])
		}
		if items[i].URL != urls[i] {
			t.Errorf("items[%d].URL = %q, want %q", i, items[i].URL, urls[i])
		}
		if items[i].Title != want {
			t.Errorf("items[%d].Title = %q, want %q", i, items[i].Title, want)
		}
	}
}

func TestClient_Map(t *testing.T) {
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\nSitemap: " + srv.URL + "/sitemap.xml\n")) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		xmlBody := `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>` + srv.URL + `/docs/intro</loc></url>
  <url><loc>` + srv.URL + `/docs/install</loc></url>
  <url><loc>` + srv.URL + `/docs/api</loc></url>
</urlset>`
		_, _ = w.Write([]byte(xmlBody)) //nolint:errcheck // httptest local
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c, err := magpie.New(magpie.WithTempDB())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	closeClient(t, c)

	urls, err := c.Map(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Map: %v", err)
	}
	if len(urls) != 3 {
		t.Fatalf("Map len = %d (%v), want 3", len(urls), urls)
	}

	limited, err := c.Map(context.Background(), srv.URL, magpie.WithMapLimit(2))
	if err != nil {
		t.Fatalf("Map(limit=2): %v", err)
	}
	if len(limited) != 2 {
		t.Fatalf("Map(limit=2) len = %d (%v), want 2", len(limited), limited)
	}

	if _, err := c.Map(context.Background(), "not-a-url"); err == nil {
		t.Error("Map(invalid URL) = nil error, want error")
	}
}

func TestClient_CloseIdempotent(t *testing.T) {
	tmpBase := t.TempDir()
	t.Setenv("TMPDIR", tmpBase)
	cfgDir := filepath.Join(t.TempDir(), "unused-config")
	t.Setenv("XDG_CONFIG_HOME", cfgDir)

	c, err := magpie.New(magpie.WithTempDB())
	if err != nil {
		t.Fatalf("New(WithTempDB): %v", err)
	}

	entries, err := os.ReadDir(tmpBase)
	if err != nil {
		t.Fatalf("ReadDir(tmpBase): %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 temp dir under TMPDIR, got %d", len(entries))
	}

	if err := c.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	entries, err = os.ReadDir(tmpBase)
	if err != nil {
		t.Fatalf("ReadDir(tmpBase) after Close: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected temp dir cleaned up after Close, still found %d entries", len(entries))
	}

	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("expected XDG_CONFIG_HOME %s to remain untouched, stat err=%v", cfgDir, err)
	}
}

func TestClient_Options(t *testing.T) {
	t.Run("config_path_and_db_path", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		dbPath := filepath.Join(dir, "custom.db")
		if err := os.WriteFile(cfgPath, []byte("extract_provider: openai\nmodel: gpt-4o-mini\nrender: static\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := magpie.New(
			magpie.WithConfigPath(cfgPath),
			magpie.WithDBPath(dbPath),
			magpie.WithProvider("openai", "gpt-4o-mini", "sk-test"),
			magpie.WithMaxCost(0.50),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if _, err := os.Stat(dbPath); err != nil {
			t.Fatalf("expected db file at %s: %v", dbPath, err)
		}
	})

	t.Run("with_config_and_validation_errors", func(t *testing.T) {
		c, err := magpie.New(
			magpie.WithConfig(config.Config{Render: "static"}),
			magpie.WithTempDB(),
		)
		if err != nil {
			t.Fatalf("New(WithConfig): %v", err)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		if _, err := magpie.New(magpie.WithTempDB(), magpie.WithMaxCost(-1)); err == nil {
			t.Error("New(negative max cost) = nil error, want error")
		}
		if _, err := magpie.New(magpie.WithTempDB(), magpie.WithWASM(filepath.Join(t.TempDir(), "missing.wasm"))); err == nil {
			t.Error("New(missing wasm) = nil error, want error")
		}
	})

	t.Run("proxy_file_valid_and_invalid", func(t *testing.T) {
		dir := t.TempDir()
		validProxy := filepath.Join(dir, "proxies.txt")
		if err := os.WriteFile(validProxy, []byte("# comment\nhttp://127.0.0.1:8888\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := magpie.New(magpie.WithTempDB(), magpie.WithProxyFile(validProxy))
		if err != nil {
			t.Fatalf("New(WithProxyFile valid): %v", err)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		badProxy := filepath.Join(dir, "bad-proxies.txt")
		if err := os.WriteFile(badProxy, []byte("not-a-valid-proxy\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := magpie.New(magpie.WithTempDB(), magpie.WithProxyFile(badProxy)); !errors.Is(err, fetch.ErrProxyConfig) {
			t.Errorf("New(WithProxyFile invalid) err = %v, want fetch.ErrProxyConfig", err)
		}
	})
}

func TestClient_ReusesPrecompiledWASMChain(t *testing.T) {
	srcWasm := buildTestWASMTransform(t)
	rawWasm, err := os.ReadFile(srcWasm)
	if err != nil {
		t.Fatal(err)
	}
	ephemeralWasm := filepath.Join(t.TempDir(), "ephemeral.wasm")
	if err := os.WriteFile(ephemeralWasm, rawWasm, 0o600); err != nil {
		t.Fatal(err)
	}

	sch, err := extract.ParseSchema([]byte(`{
		"type": "object",
		"properties": {
			"name": {"type": "string"},
			"email": {"type": "string"}
		},
		"required": ["name", "email"]
	}`))
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			_, _ = w.Write([]byte("User-agent: *\nAllow: /\n")) //nolint:errcheck // httptest local
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(testArticleHTML)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)

	c, err := magpie.New(
		magpie.WithTempDB(),
		magpie.WithWASM(ephemeralWasm),
		magpie.WithExtractor(stubExtractor{rec: map[string]any{
			"name":  "Acme Widget",
			"email": "support@example.com",
		}}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	closeClient(t, c)

	// Remove the .wasm file from disk after New() compiled it. Scrape, Crawl,
	// and Batch must reuse the precompiled chain without re-reading disk.
	if err := os.Remove(ephemeralWasm); err != nil {
		t.Fatalf("remove ephemeral wasm: %v", err)
	}

	sres, err := c.Scrape(context.Background(), srv.URL, magpie.WithSchema(sch), magpie.WithUseCache(false))
	if err != nil {
		t.Fatalf("Scrape after wasm removed: %v", err)
	}
	if sres.Record["email"] != "REDACTED" {
		t.Errorf("Scrape email = %v, want REDACTED", sres.Record["email"])
	}

	items, err := c.Batch(context.Background(), []string{srv.URL}, magpie.WithBatchSchema(sch), magpie.WithBatchRender("static"))
	if err != nil {
		t.Fatalf("Batch after wasm removed: %v", err)
	}
	if len(items) != 1 || !items[0].OK || items[0].Extracted["email"] != "REDACTED" {
		t.Errorf("Batch items = %+v, want OK with email=REDACTED", items)
	}

	var crawlRecs []map[string]any
	if _, err := c.Crawl(context.Background(), srv.URL+"/",
		magpie.WithCrawlSchema(sch),
		magpie.WithMaxPages(1),
		magpie.WithRate(100),
		magpie.WithNoSitemap(true),
		magpie.WithOnRecord(func(rec map[string]any) {
			crawlRecs = append(crawlRecs, rec)
		}),
	); err != nil {
		t.Fatalf("Crawl after wasm removed: %v", err)
	}
	if len(crawlRecs) != 1 {
		t.Fatalf("Crawl recs = %d, want 1", len(crawlRecs))
	}
	extracted, _ := crawlRecs[0]["extracted"].(map[string]any)
	if extracted["email"] != "REDACTED" {
		t.Errorf("Crawl email = %v, want REDACTED", extracted["email"])
	}
}

func TestClient_ConcurrentOpsWithClose(t *testing.T) {
	wasmPath := buildTestWASMTransform(t)
	sch, err := extract.ParseSchema([]byte(`{
		"type": "object",
		"properties": {
			"name": {"type": "string"},
			"email": {"type": "string"}
		},
		"required": ["name", "email"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(testArticleHTML)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)

	c, err := magpie.New(
		magpie.WithTempDB(),
		magpie.WithWASM(wasmPath),
		magpie.WithExtractor(stubExtractor{rec: map[string]any{
			"name":  "Acme Widget",
			"email": "support@example.com",
		}}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, err := c.Scrape(context.Background(), srv.URL, magpie.WithSchema(sch), magpie.WithUseCache(false))
			if err != nil && !errors.Is(err, magpie.ErrClosed) {
				t.Errorf("Scrape concurrent with Close: unexpected err = %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			_, err := c.Extract(context.Background(), testArticleHTML, sch)
			if err != nil && !errors.Is(err, magpie.ErrClosed) {
				t.Errorf("Extract concurrent with Close: unexpected err = %v", err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	close(start)
	wg.Wait()
}
