package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/registry"
	"github.com/motherlodelab/magpie/selector"
)

type panicExtractor struct{}

func (panicExtractor) Name() string { return "panic-tripwire" }

func (panicExtractor) Extract(_ context.Context, _ extract.ExtractInput) (extract.ExtractResult, error) {
	panic("LLM must not be called when selector pack is cached")
}

func testSHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func enableInsecureRegistryForTest(t *testing.T) {
	t.Helper()
	prev := registryAllowInsecureHTTP
	registryAllowInsecureHTTP = true
	t.Cleanup(func() {
		registryAllowInsecureHTTP = prev
	})
}

func newTestPackRegistry(t *testing.T, domain string, packRaw []byte, expectedSHA string) string {
	t.Helper()
	if expectedSHA == "" {
		expectedSHA = testSHA256Hex(packRaw)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			idx := registry.Index{
				SchemaVersion: 1,
				GeneratedAt:   "2026-12-29T00:00:00Z",
				BaseURL:       srv.URL,
				Packs: []registry.PackEntry{
					{
						ID:               domain,
						Domain:           domain,
						Title:            "Shop Product Selectors",
						Description:      "Extracts name and price from product pages.",
						License:          "MIT",
						Author:           "motherlodelab",
						Tags:             []string{"ecommerce", "price"},
						Path:             "packs/shop.json",
						SHA256:           expectedSHA,
						SizeBytes:        int64(len(packRaw)),
						EngineVersion:    3,
						MagpieMinVersion: "0.6.0",
						UpdatedAt:        "2026-12-29T00:00:00Z",
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(idx) //nolint:errcheck // httptest local
		case "/packs/shop.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(packRaw) //nolint:errcheck // httptest local
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/index.json"
}

func samplePackBytes(t *testing.T, domain string) []byte {
	t.Helper()
	raw, err := selector.MarshalPack([]selector.SelectorDoc{
		{
			Domain:        domain,
			SchemaHash:    "deadbeef1234",
			EngineVersion: 3,
			SamplesUsed:   3,
			SynthesizedAt: "2026-12-29T00:00:00Z",
			Fields: map[string]selector.FieldSelector{
				"name":  {Type: "css", Expr: "h1"},
				"price": {Type: "css", Expr: ".price"},
			},
		},
	}, "0.7.0")
	if err != nil {
		t.Fatalf("MarshalPack: %v", err)
	}
	return raw
}

func TestPackCmd_SearchAndInstall(t *testing.T) {
	t.Cleanup(resetGlobals)
	enableInsecureRegistryForTest(t)

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", "")

	packRaw := samplePackBytes(t, "shop.example.com")
	indexURL := newTestPackRegistry(t, "shop.example.com", packRaw, "")

	// Search --json
	resetGlobals()
	root := rootCmd()
	var searchOut bytes.Buffer
	root.SetOut(&searchOut)
	root.SetArgs([]string{"pack", "search", "ecommerce", "--registry", indexURL, "--json"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("pack search failed: code=%d err=%v", code, err)
	}
	var found []registry.PackEntry
	if err := json.Unmarshal(searchOut.Bytes(), &found); err != nil {
		t.Fatalf("unmarshal pack search json: %v\nraw=%s", err, searchOut.String())
	}
	if len(found) != 1 || found[0].Domain != "shop.example.com" {
		t.Fatalf("pack search = %+v, want shop.example.com", found)
	}

	// Install --json
	resetGlobals()
	root = rootCmd()
	var installOut bytes.Buffer
	root.SetOut(&installOut)
	root.SetArgs([]string{"--cache-db", dbPath, "pack", "install", "shop.example.com", "--registry", indexURL, "--json"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("pack install failed: code=%d err=%v", code, err)
	}
	var rep struct {
		ID          string `json:"id"`
		Imported    int    `json:"imported"`
		Skipped     int    `json:"skipped"`
		Overwritten int    `json:"overwritten"`
		DryRun      bool   `json:"dry_run"`
	}
	if err := json.Unmarshal(installOut.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal install json: %v\nraw=%s", err, installOut.String())
	}
	if rep.ID != "shop.example.com" || rep.Imported != 1 || rep.DryRun {
		t.Errorf("install report = %+v, want imported=1 dry_run=false", rep)
	}

	db := mustOpenDB(t, dbPath)
	n, err := db.TableCount("selector_cache")
	if err != nil || n != 1 {
		t.Fatalf("selector_cache count = %d (err=%v), want 1", n, err)
	}

	// Re-install with default --on-conflict skip skips existing row.
	resetGlobals()
	root = rootCmd()
	var skipOut bytes.Buffer
	root.SetOut(&skipOut)
	root.SetArgs([]string{"--cache-db", dbPath, "pack", "install", "shop.example.com", "--registry", indexURL})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("second pack install failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(skipOut.String(), "skipped=1") {
		t.Errorf("second install out = %q, want skipped=1", skipOut.String())
	}

	// Re-install with --on-conflict overwrite overwrites existing row.
	resetGlobals()
	root = rootCmd()
	var overwriteOut bytes.Buffer
	root.SetOut(&overwriteOut)
	root.SetArgs([]string{"--cache-db", dbPath, "pack", "install", "shop.example.com", "--registry", indexURL, "--on-conflict", "overwrite"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("overwrite pack install failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(overwriteOut.String(), "overwritten=1") {
		t.Errorf("overwrite install out = %q, want overwritten=1", overwriteOut.String())
	}
}

func TestPackInstall_TamperedZeroWrites(t *testing.T) {
	t.Cleanup(resetGlobals)
	enableInsecureRegistryForTest(t)

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", "")

	// Open empty DB first so we can verify 0 rows written.
	db := mustOpenDB(t, dbPath)

	goodRaw := samplePackBytes(t, "tampered.example.com")
	tamperedRaw := append([]byte(nil), goodRaw...)
	tamperedRaw[len(tamperedRaw)-2] ^= 0x01 // 1-bit flip
	indexURL := newTestPackRegistry(t, "tampered.example.com", tamperedRaw, testSHA256Hex(goodRaw))

	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"--cache-db", dbPath, "pack", "install", "tampered.example.com", "--registry", indexURL})
	code, err := executeFor(root)
	if !errors.Is(err, registry.ErrDigestMismatch) {
		t.Fatalf("tampered pack install err = %v (code=%d), want ErrDigestMismatch", err, code)
	}
	if code == 0 {
		t.Fatal("tampered pack install exited 0, want non-zero")
	}

	n, err := db.TableCount("selector_cache")
	if err != nil || n != 0 {
		t.Fatalf("selector_cache count after tampered install = %d (err=%v), want 0", n, err)
	}
}

func TestPackInstall_DryRunZeroWrites(t *testing.T) {
	t.Cleanup(resetGlobals)
	enableInsecureRegistryForTest(t)

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", "")

	db := mustOpenDB(t, dbPath)

	packRaw := samplePackBytes(t, "dryrun.example.com")
	indexURL := newTestPackRegistry(t, "dryrun.example.com", packRaw, "")

	resetGlobals()
	root := rootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--cache-db", dbPath, "pack", "install", "dryrun.example.com", "--registry", indexURL, "--dry-run"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("pack install --dry-run failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(out.String(), "dry-run") || !strings.Contains(out.String(), "imported=1") {
		t.Errorf("dry-run output = %q, want dry-run and imported=1", out.String())
	}

	n, err := db.TableCount("selector_cache")
	if err != nil || n != 0 {
		t.Fatalf("selector_cache count after --dry-run = %d (err=%v), want 0", n, err)
	}
}

func TestPackInstall_ZeroLLMCrawl(t *testing.T) {
	t.Cleanup(resetGlobals)
	enableInsecureRegistryForTest(t)

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", "")

	// Local fixture site to crawl.
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n")) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(crawlPageHTML("/p1", "/p2"))) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/p1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/p2", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // httptest local
	})
	siteURL := newTestServer(t, mux)
	siteHost := strings.TrimPrefix(siteURL, "http://")

	// Build a genuine selector pack for the fixture site's host + schema.
	sch, err := extract.LoadSchema(priceSchema(t))
	if err != nil {
		t.Fatalf("LoadSchema: %v", err)
	}
	pageHTML := crawlPageHTML()
	doc, err := selector.Synthesize(t.Context(), []selector.SynthSample{
		{URL: siteURL + "/", HTML: pageHTML, Truth: map[string]any{"name": "Widget", "price": 12.99}},
		{URL: siteURL + "/p1", HTML: pageHTML, Truth: map[string]any{"name": "Widget", "price": 12.99}},
		{URL: siteURL + "/p2", HTML: pageHTML, Truth: map[string]any{"name": "Widget", "price": 12.99}},
	}, sch, nil, nil)
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	doc.Domain = siteHost
	packRaw, err := selector.MarshalPack([]selector.SelectorDoc{doc}, "0.7.0")
	if err != nil {
		t.Fatalf("MarshalPack: %v", err)
	}

	// Serve the pack from our hermetic registry and install via CLI.
	indexURL := newTestPackRegistry(t, siteHost, packRaw, "")
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"--cache-db", dbPath, "pack", "install", siteHost, "--registry", indexURL})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("pack install failed: code=%d err=%v", code, err)
	}

	// Crawl the fixture site against the installed cache with a panic-on-call fake Extractor.
	db := mustOpenDB(t, dbPath)
	outFile := filepath.Join(dir, "out.jsonl")
	res, err := crawl.Run(t.Context(), crawl.Options{
		DB:        db,
		SeedURL:   siteURL + "/",
		Schema:    sch,
		Extractor: panicExtractor{},
		Propose: func(_ context.Context, _ []string, _ string) (map[string]string, error) {
			panic("Propose must not be called")
		},
		Format:       "jsonl",
		Out:          outFile,
		MaxPages:     5,
		MaxDepth:     2,
		FetchWorkers: 2,
		SameHost:     true,
		Rate:         1000,
		NoSitemap:    true,
	})
	if err != nil {
		t.Fatalf("crawl with installed pack failed: %v", err)
	}
	if res.PagesOK != 3 || res.PagesErr != 0 || res.Records != 3 {
		t.Errorf("crawl result ok=%d err=%d records=%d, want 3/0/3", res.PagesOK, res.PagesErr, res.Records)
	}
	if calls, err := db.LLMCallCount(""); err != nil || calls != 0 {
		t.Errorf("LLMCallCount = %d (err=%v), want 0", calls, err)
	}
}
