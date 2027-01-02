package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
)

type tripwireExtractor struct {
	calls atomic.Int64
}

func (e *tripwireExtractor) Name() string { return "tripwire" }

func (e *tripwireExtractor) Extract(_ context.Context, _ extract.ExtractInput) (extract.ExtractResult, error) {
	e.calls.Add(1)
	return extract.ExtractResult{}, errors.New("tripwire: LLM must not be called on imported selector cache")
}

// TestCacheExportImport_ZeroLLMCrawl — US-T06-1: export from temp DB A
// containing both a scalar SelectorDoc (with ElementFP) and an F-10 list
// SelectorDoc (EngineVersion 3 + ItemSelector + ContainerFP + FieldFPs),
// import into empty temp DB B, and crawl both httptest fixture sites with
// a tripwire Extractor/ExtractorFor: 100% cache hit, 0 LLM calls.
func TestCacheExportImport_ZeroLLMCrawl(t *testing.T) {
	t.Cleanup(resetGlobals)
	dir := t.TempDir()
	dbAPath := filepath.Join(dir, "dbA.db")
	dbBPath := filepath.Join(dir, "dbB.db")
	packPath := filepath.Join(dir, "selectors.json")

	// Start two httptest fixture sites: scalar product site + F-10 catalog list site.
	scalarMux := http.NewServeMux()
	scalarMux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n")) //nolint:errcheck // httptest local
	})
	scalarMux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(crawlPageHTML("/p1", "/p2"))) //nolint:errcheck // httptest local
	})
	scalarMux.HandleFunc("/p1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // httptest local
	})
	scalarMux.HandleFunc("/p2", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(crawlPageHTML())) //nolint:errcheck // httptest local
	})
	scalarURL := newTestServer(t, scalarMux)
	scalarHost := strings.TrimPrefix(scalarURL, "http://")

	catalogHTML := readFileT(t, "../testdata/selector/catalog-A.html")
	catalogMux := http.NewServeMux()
	catalogMux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n")) //nolint:errcheck // httptest local
	})
	catalogMux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(catalogHTML)) //nolint:errcheck // httptest local
	})
	catalogURL := newTestServer(t, catalogMux)
	catalogHost := strings.TrimPrefix(catalogURL, "http://")

	// Build real synthesized scalar + F-10 list SelectorDocs (EngineVersion 3 + ElementFPs).
	scalarSch, err := extract.LoadSchema(priceSchema(t))
	if err != nil {
		t.Fatalf("load price schema: %v", err)
	}
	scalarHTML := crawlPageHTML()
	scalarSamples := []selector.SynthSample{
		{URL: scalarURL + "/", HTML: scalarHTML, Truth: map[string]any{"name": "Widget", "price": 12.99}},
		{URL: scalarURL + "/p1", HTML: scalarHTML, Truth: map[string]any{"name": "Widget", "price": 12.99}},
		{URL: scalarURL + "/p2", HTML: scalarHTML, Truth: map[string]any{"name": "Widget", "price": 12.99}},
	}
	scalarDoc, err := selector.Synthesize(t.Context(), scalarSamples, scalarSch, nil, nil)
	if err != nil {
		t.Fatalf("synthesize scalar: %v", err)
	}
	scalarDoc.Domain = scalarHost
	if scalarDoc.EngineVersion != 4 || len(scalarDoc.Fingerprints) == 0 {
		t.Fatalf("scalar doc missing v4 or fingerprints: %+v", scalarDoc)
	}

	catalogSch := cacheListSchema(t)
	catalogDoc := cacheCatalogDoc(t)
	catalogDoc.Domain = catalogHost
	if catalogDoc.EngineVersion != 4 || catalogDoc.Item == nil || len(catalogDoc.Item.FieldFPs) == 0 {
		t.Fatalf("catalog doc missing v4/Item/FieldFPs: %+v", catalogDoc)
	}

	// Seed DB A with both docs.
	dbA := mustOpenDB(t, dbAPath)
	scalarRaw, err := json.Marshal(scalarDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbA.PutSelectors(scalarHost, selector.SchemaHash(scalarSch), string(scalarRaw), scalarDoc.SamplesUsed); err != nil {
		t.Fatalf("PutSelectors(scalar): %v", err)
	}
	catalogRaw, err := json.Marshal(catalogDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbA.PutSelectors(catalogHost, selector.SchemaHash(catalogSch), string(catalogRaw), catalogDoc.SamplesUsed); err != nil {
		t.Fatalf("PutSelectors(catalog): %v", err)
	}

	// Export from DB A to file via CLI.
	t.Setenv("MAGPIE_CONFIG", filepath.Join(dir, "config.yaml"))
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"--cache-db", dbAPath, "cache", "export", "-o", packPath})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("cache export -o failed: code=%d err=%v", code, err)
	}

	// Verify stdout export + --domain filter too.
	resetGlobals()
	root = rootCmd()
	var stdoutBuf bytes.Buffer
	root.SetOut(&stdoutBuf)
	root.SetArgs([]string{"--cache-db", dbAPath, "cache", "export", "--domain", catalogHost})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("cache export stdout failed: code=%d err=%v", code, err)
	}
	filteredPack, err := selector.ValidatePack(stdoutBuf.Bytes())
	if err != nil {
		t.Fatalf("filtered stdout pack invalid: %v", err)
	}
	if len(filteredPack.Entries) != 1 || filteredPack.Entries[0].Domain != catalogHost {
		t.Errorf("filtered export = %+v, want 1 entry for %s", filteredPack.Entries, catalogHost)
	}

	// Import pack into empty DB B via CLI.
	resetGlobals()
	root = rootCmd()
	var importOut bytes.Buffer
	root.SetOut(&importOut)
	root.SetArgs([]string{"--cache-db", dbBPath, "cache", "import", packPath})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("cache import failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(importOut.String(), "imported=2") {
		t.Errorf("import summary = %q, want imported=2", importOut.String())
	}

	// Verify DB B persisted exact Fingerprints + ItemSelector + EngineVersion 3.
	dbB := mustOpenDB(t, dbBPath)
	gotCatalogRaw, ok, err := dbB.GetSelectors(catalogHost, selector.SchemaHash(catalogSch))
	if err != nil || !ok {
		t.Fatalf("dbB GetSelectors(catalog): ok=%v err=%v", ok, err)
	}
	var gotCatalogDoc selector.SelectorDoc
	if err := json.Unmarshal([]byte(gotCatalogRaw), &gotCatalogDoc); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotCatalogDoc, catalogDoc) {
		t.Errorf("catalog doc round-trip mismatch:\n got: %+v\nwant: %+v", gotCatalogDoc, catalogDoc)
	}

	// Crawl scalar site against DB B with a tripwire Extractor + Propose.
	trip := &tripwireExtractor{}
	tripPropose := func(_ context.Context, _ []string, _ string) (map[string]string, error) {
		trip.calls.Add(1)
		return nil, errors.New("tripwire: Propose must not be called")
	}
	scalarOut := filepath.Join(dir, "scalar.jsonl")
	res1, err := crawl.Run(t.Context(), crawl.Options{
		DB:           dbB,
		SeedURL:      scalarURL + "/",
		Schema:       scalarSch,
		Extractor:    trip,
		Propose:      tripPropose,
		Format:       "jsonl",
		Out:          scalarOut,
		MaxPages:     5,
		MaxDepth:     2,
		FetchWorkers: 2,
		SameHost:     true,
		Rate:         1000,
		NoSitemap:    true,
	})
	if err != nil {
		t.Fatalf("scalar crawl on DB B: %v", err)
	}
	if res1.PagesOK != 3 || res1.PagesErr != 0 {
		t.Errorf("scalar crawl pages ok=%d err=%d, want 3/0", res1.PagesOK, res1.PagesErr)
	}

	// Crawl F-10 catalog list site against DB B with the same tripwire.
	catalogOut := filepath.Join(dir, "catalog.jsonl")
	res2, err := crawl.Run(t.Context(), crawl.Options{
		DB:           dbB,
		SeedURL:      catalogURL + "/",
		Schema:       catalogSch,
		Extractor:    trip,
		Propose:      tripPropose,
		Format:       "jsonl",
		Out:          catalogOut,
		MaxPages:     1,
		MaxDepth:     1,
		FetchWorkers: 1,
		SameHost:     true,
		Rate:         1000,
		NoSitemap:    true,
	})
	if err != nil {
		t.Fatalf("catalog crawl on DB B: %v", err)
	}
	if res2.PagesOK != 1 || res2.PagesErr != 0 || res2.Records != 24 {
		t.Errorf("catalog crawl ok=%d err=%d records=%d, want 1/0/24", res2.PagesOK, res2.PagesErr, res2.Records)
	}

	// Also prove scrape.Run with tripwire ExtractorFor hits cache with 0 LLM calls.
	sres, err := scrape.Run(t.Context(), scrape.Deps{
		DB: dbB,
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
			return trip, nil
		},
		APIKeyFor: func(string) string { return "test-key" },
	}, scalarURL+"/p1", scrape.Options{
		Schema:   scalarSch,
		UseCache: true,
		Render:   "static",
		Provider: "openai",
		Model:    "gpt-4o-mini",
	})
	if err != nil {
		t.Fatalf("scrape.Scrape on DB B: %v", err)
	}
	if !sres.FromCache {
		t.Error("scrape.Scrape did not hit imported cache")
	}

	if got := trip.calls.Load(); got != 0 {
		t.Errorf("tripwire LLM calls = %d, want 0", got)
	}
	if n, err := dbB.LLMCallCount(""); err != nil || n != 0 {
		t.Errorf("dbB LLMCallCount = %d (err=%v), want 0", n, err)
	}
}

func TestCacheImport_ConflictPolicies(t *testing.T) {
	t.Cleanup(resetGlobals)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	t.Setenv("MAGPIE_CONFIG", filepath.Join(dir, "config.yaml"))

	origDoc := selector.SelectorDoc{
		Domain:        "shop.example",
		SchemaHash:    "hash-1",
		EngineVersion: 2,
		SamplesUsed:   3,
		SynthesizedAt: "2026-01-01T00:00:00Z",
		Fields:        map[string]selector.FieldSelector{"title": {Type: "css", Expr: "h1.original"}},
	}
	db := mustOpenDB(t, dbPath)
	origRaw, _ := json.Marshal(origDoc) //nolint:errcheck // plain struct always marshals
	if err := db.PutSelectors(origDoc.Domain, origDoc.SchemaHash, string(origRaw), origDoc.SamplesUsed); err != nil {
		t.Fatal(err)
	}

	updatedDoc := origDoc
	updatedDoc.EngineVersion = 3
	updatedDoc.Fields = map[string]selector.FieldSelector{"title": {Type: "css", Expr: "h1.updated"}}
	newDoc := selector.SelectorDoc{
		Domain:        "other.example",
		SchemaHash:    "hash-2",
		EngineVersion: 3,
		SamplesUsed:   3,
		SynthesizedAt: "2026-12-29T00:00:00Z",
		Fields:        map[string]selector.FieldSelector{"name": {Type: "css", Expr: "h2.name"}},
	}
	packBytes, err := selector.MarshalPack([]selector.SelectorDoc{updatedDoc, newDoc}, "0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	packPath := filepath.Join(dir, "pack.json")
	if err := os.WriteFile(packPath, packBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Default policy (skip) via stdin ("-"): leaves existing untouched, adds newDoc.
	resetGlobals()
	root := rootCmd()
	var out bytes.Buffer
	root.SetIn(bytes.NewReader(packBytes))
	root.SetOut(&out)
	root.SetArgs([]string{"--cache-db", dbPath, "cache", "import", "-"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("cache import (skip stdin): code=%d err=%v", code, err)
	}
	if !strings.Contains(out.String(), "imported=1 skipped=1 overwritten=0") {
		t.Errorf("skip output = %q, want imported=1 skipped=1 overwritten=0", out.String())
	}
	raw, ok, err := db.GetSelectors(origDoc.Domain, origDoc.SchemaHash)
	if err != nil || !ok {
		t.Fatalf("GetSelectors after skip: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(raw, "h1.original") {
		t.Errorf("skip overwrote existing row: %s", raw)
	}

	// Overwrite policy via file: updates existing row.
	resetGlobals()
	root = rootCmd()
	out.Reset()
	root.SetOut(&out)
	root.SetArgs([]string{"--cache-db", dbPath, "cache", "import", packPath, "--on-conflict", "overwrite"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("cache import (overwrite): code=%d err=%v", code, err)
	}
	if !strings.Contains(out.String(), "imported=0 skipped=0 overwritten=2") {
		t.Errorf("overwrite output = %q, want imported=0 skipped=0 overwritten=2", out.String())
	}
	raw, ok, err = db.GetSelectors(origDoc.Domain, origDoc.SchemaHash)
	if err != nil || !ok {
		t.Fatalf("GetSelectors after overwrite: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(raw, "h1.updated") {
		t.Errorf("overwrite did not update row: %s", raw)
	}

	// Invalid --on-conflict exits with code 2.
	resetGlobals()
	root = rootCmd()
	root.SetArgs([]string{"--cache-db", dbPath, "cache", "import", packPath, "--on-conflict", "bogus"})
	code, err := executeFor(root)
	if err == nil || code != 2 {
		t.Errorf("invalid --on-conflict: code=%d err=%v, want code 2", code, err)
	}
}

func TestCacheImport_DryRunNoWrites(t *testing.T) {
	t.Cleanup(resetGlobals)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	t.Setenv("MAGPIE_CONFIG", filepath.Join(dir, "config.yaml"))

	docs := []selector.SelectorDoc{
		{
			Domain:        "a.example",
			SchemaHash:    "h1",
			EngineVersion: 3,
			SamplesUsed:   3,
			SynthesizedAt: "2026-12-29T00:00:00Z",
			Fields:        map[string]selector.FieldSelector{"title": {Type: "css", Expr: "h1"}},
		},
		{
			Domain:        "b.example",
			SchemaHash:    "h2",
			EngineVersion: 2,
			SamplesUsed:   3,
			SynthesizedAt: "2026-12-29T00:00:00Z",
			Fields:        map[string]selector.FieldSelector{"price": {Type: "css", Expr: ".price"}},
		},
	}
	packBytes, err := selector.MarshalPack(docs, "0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	packPath := filepath.Join(dir, "pack.json")
	if err := os.WriteFile(packPath, packBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	resetGlobals()
	root := rootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--cache-db", dbPath, "cache", "import", packPath, "--dry-run"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("dry-run import failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(out.String(), "imported=2 skipped=0 overwritten=0") {
		t.Errorf("dry-run output = %q, want imported=2 skipped=0 overwritten=0", out.String())
	}

	db := mustOpenDB(t, dbPath)
	if n, err := db.TableCount("selector_cache"); err != nil || n != 0 {
		t.Errorf("dry-run wrote rows: count=%d err=%v, want 0", n, err)
	}
}

func TestCacheImport_InvalidAtomic(t *testing.T) {
	validDoc := selector.SelectorDoc{
		Domain:        "good.example",
		SchemaHash:    "h-good",
		EngineVersion: 3,
		SamplesUsed:   3,
		SynthesizedAt: "2026-12-29T00:00:00Z",
		Fields:        map[string]selector.FieldSelector{"title": {Type: "css", Expr: "h1"}},
	}

	mustPack := func(t *testing.T, docs ...selector.SelectorDoc) []byte {
		t.Helper()
		b, err := selector.MarshalPack(docs, "0.4.0")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	badCSS := validDoc
	badCSS.Domain = "bad-css.example"
	badCSS.Fields = map[string]selector.FieldSelector{"title": {Type: "css", Expr: "div[unclosed"}}

	v0 := validDoc
	v0.Domain = "v0.example"
	v0.EngineVersion = 0

	v5 := validDoc
	v5.Domain = "v5.example"
	v5.EngineVersion = 5

	badRegex := validDoc
	badRegex.Domain = "bad-re.example"
	badRegex.Fields = map[string]selector.FieldSelector{"price": {Type: "css", Expr: ".price", Regex: "[unclosed"}}

	cases := []struct {
		name string
		data []byte
	}{
		{"invalid json", []byte(`{not-json`)},
		{"bad css after valid entry", mustPack(t, validDoc, badCSS)},
		{"engine_version 0 after valid entry", mustPack(t, validDoc, v0)},
		{"engine_version 5 after valid entry", mustPack(t, validDoc, v5)},
		{"bad regex after valid entry", mustPack(t, validDoc, badRegex)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(resetGlobals)
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "cache.db")
			t.Setenv("MAGPIE_CONFIG", filepath.Join(dir, "config.yaml"))

			// Pre-open DB so we can verify 0 rows written even when DB already exists.
			db := mustOpenDB(t, dbPath)
			packPath := filepath.Join(dir, "bad.json")
			if err := os.WriteFile(packPath, tc.data, 0o644); err != nil {
				t.Fatal(err)
			}

			resetGlobals()
			root := rootCmd()
			root.SetArgs([]string{"--cache-db", dbPath, "cache", "import", packPath})
			var code int
			var err error
			captureOutput(t, func() {
				code, err = executeFor(root)
			})
			if err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
			if code != 2 {
				t.Errorf("%s: exit code = %d, want 2 (err=%v)", tc.name, code, err)
			}
			if n, cerr := db.TableCount("selector_cache"); cerr != nil || n != 0 {
				t.Errorf("%s: selector_cache rows = %d (err=%v), want 0 (atomic rejection)", tc.name, n, cerr)
			}
		})
	}
}

func TestCacheExport_SchemaHashFilter(t *testing.T) {
	t.Cleanup(resetGlobals)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	t.Setenv("MAGPIE_CONFIG", filepath.Join(dir, "config.yaml"))

	db := mustOpenDB(t, dbPath)
	for _, tc := range []struct {
		domain, hash string
	}{
		{"a.example", "hash-a"},
		{"a.example", "hash-b"},
		{"b.example", "hash-a"},
	} {
		doc := selector.SelectorDoc{
			Domain:        tc.domain,
			SchemaHash:    tc.hash,
			EngineVersion: 3,
			SamplesUsed:   3,
			SynthesizedAt: "2026-12-29T00:00:00Z",
			Fields:        map[string]selector.FieldSelector{"title": {Type: "css", Expr: "h1"}},
		}
		raw, _ := json.Marshal(doc) //nolint:errcheck // plain struct always marshals
		if err := db.PutSelectors(tc.domain, tc.hash, string(raw), 3); err != nil {
			t.Fatal(err)
		}
	}

	resetGlobals()
	root := rootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--cache-db", dbPath, "cache", "export", "--schema-hash", "hash-b"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("cache export --schema-hash: code=%d err=%v", code, err)
	}
	pack, err := selector.ValidatePack(out.Bytes())
	if err != nil {
		t.Fatalf("ValidatePack: %v", err)
	}
	if len(pack.Entries) != 1 || pack.Entries[0].SchemaHash != "hash-b" {
		t.Errorf("entries = %+v, want 1 entry with schema_hash=hash-b", pack.Entries)
	}
}
