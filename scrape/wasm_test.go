package scrape_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
)

func buildScrapeTestWASM(t *testing.T, mainGo string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module scrapewasm\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainGo), 0o600); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "transform.wasm")
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", outPath, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile wasip1 transform: %v\n%s", err, out)
	}
	return outPath
}

type fixedScrapeExtractor struct {
	rec map[string]any
}

func (f fixedScrapeExtractor) Name() string { return "fake" }

func (f fixedScrapeExtractor) Extract(_ context.Context, _ extract.ExtractInput) (extract.ExtractResult, error) {
	cp := make(map[string]any, len(f.rec))
	for k, v := range f.rec {
		cp[k] = v
	}
	raw, err := json.Marshal(cp)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{Record: cp, Raw: raw, Provider: "fake", Model: "fake", Attempts: 1}, nil
}

func TestScrape_WASMTransforms(t *testing.T) {
	wasmSrc := `package main

import (
	"encoding/json"
	"strings"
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
	if s, _ := rec["email"].(string); strings.Contains(s, "drop@") {
		out := []byte("null")
		magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
		return 0
	}
	rec["email"] = "REDACTED"
	out, _ := json.Marshal(rec)
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
`
	wasmPath := buildScrapeTestWASM(t, wasmSrc)
	origin := scrapeOrigin(t, scrapeHTML)
	db := openScrapeDB(t)
	sch, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"email":{"type":"string"}},"required":["email"]}`))
	if err != nil {
		t.Fatal(err)
	}

	deps := scrape.Deps{
		DB: db,
		ExtractorFor: func(provider, key, model string, s *extract.Schema, runID string) (extract.Extractor, error) {
			return fixedScrapeExtractor{rec: map[string]any{"email": "alice@example.com"}}, nil
		},
		APIKeyFor: func(string) string { return "test-key" },
	}
	res, err := scrape.Run(context.Background(), deps, origin+"/a", scrape.Options{
		Schema:         sch,
		Provider:       "openai",
		Model:          "gpt-4o-mini",
		WASMTransforms: []string{wasmPath},
	})
	if err != nil {
		t.Fatalf("scrape.Run: %v", err)
	}
	if res.Record["email"] != "REDACTED" {
		t.Errorf("Record[email] = %v, want REDACTED", res.Record["email"])
	}

	// Drop returning null clears res.Record.
	dropDeps := scrape.Deps{
		DB: db,
		ExtractorFor: func(provider, key, model string, s *extract.Schema, runID string) (extract.Extractor, error) {
			return fixedScrapeExtractor{rec: map[string]any{"email": "drop@example.com"}}, nil
		},
		APIKeyFor: func(string) string { return "test-key" },
	}
	dropped, err := scrape.Run(context.Background(), dropDeps, origin+"/b", scrape.Options{
		Schema:         sch,
		Provider:       "openai",
		Model:          "gpt-4o-mini",
		WASMTransforms: []string{wasmPath},
	})
	if err != nil {
		t.Fatalf("scrape.Run(drop): %v", err)
	}
	if dropped.Record != nil {
		t.Errorf("dropped.Record = %v, want nil", dropped.Record)
	}

	// Batch compiles chain once and transforms concurrently across URLs.
	items, err := scrape.Batch(context.Background(), deps, []string{origin + "/1", origin + "/2", origin + "/3"}, scrape.BatchOptions{
		Concurrency:    3,
		Schema:         sch,
		Provider:       "openai",
		Model:          "gpt-4o-mini",
		WASMTransforms: []string{wasmPath},
	})
	if err != nil {
		t.Fatalf("scrape.Batch: %v", err)
	}
	for i, it := range items {
		if !it.OK || it.Extracted["email"] != "REDACTED" {
			t.Errorf("batch item %d = %+v, want OK with email=REDACTED", i, it)
		}
	}
}
