package crawl

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

func buildTestWASMTransform(t *testing.T, mainGo string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testtransform\n\ngo 1.24\n"), 0o600); err != nil {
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

type titleFromMarkdownExtractor struct{}

func (titleFromMarkdownExtractor) Name() string { return "fake" }

func (titleFromMarkdownExtractor) Extract(ctx context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	if err := ctx.Err(); err != nil {
		return extract.ExtractResult{}, err
	}
	title := "Item"
	if strings.Contains(in.Markdown, "DROPME") {
		title = "DROPME"
	}
	rec := map[string]any{"price": 19.99, "title": title, "ean": "123"}
	raw, err := json.Marshal(rec)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{Record: rec, Raw: raw, Provider: "fake", Model: "fake", Attempts: 1}, nil
}

func TestCrawl_WASMTransformRace(t *testing.T) {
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
	if title, _ := rec["title"].(string); strings.Contains(title, "DROPME") {
		out := []byte("null")
		magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
		return 0
	}
	rec["title"] = "TRANSFORMED"
	out, err := json.Marshal(rec)
	if err != nil {
		return 2
	}
	magpieSetOutput(uint32(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)))
	return 0
}

func main() {}
`
	wasmPath := buildTestWASMTransform(t, wasmSrc)

	pages := map[string]string{}
	var links strings.Builder
	for i := 1; i <= 12; i++ {
		p := fmt.Sprintf("/p%d", i)
		fmt.Fprintf(&links, `<a href="%s">p%d</a> `, p, i)
		marker := fmt.Sprintf("Page %d content with enough prose to pass the quality gate cleanly.", i)
		if i%4 == 0 {
			marker = "DROPME " + marker
		}
		pages[p] = fmt.Sprintf(`<!doctype html><html><head><title>P%d</title></head><body><main><article><h1>P%d</h1><p>%s</p></article></main></body></html>`, i, i, marker)
	}
	pages["/"] = fmt.Sprintf(`<!doctype html><html><head><title>Index</title></head><body><main><article><h1>Index</h1><p>Landing page with enough prose to pass the quality gate cleanly. %s</p></article></main></body></html>`, links.String())

	orig := newSiteOrigin(t, pages, "User-agent: *\nAllow: /\n")
	db := openCrawlDB(t)
	outPath := filepath.Join(t.TempDir(), "out.jsonl")

	var mu sync.Mutex
	var got []map[string]any
	res, err := Run(context.Background(), Options{
		SeedURL:        orig.srv.URL + "/",
		Schema:         mustTestSchema(t),
		MaxPages:       20,
		MaxDepth:       2,
		SameHost:       true,
		FetchWorkers:   8,
		Rate:           1000,
		Format:         "jsonl",
		Out:            outPath,
		NoSitemap:      true,
		DB:             db,
		Extractor:      titleFromMarkdownExtractor{},
		WASMTransforms: []string{wasmPath},
		OnRecord: func(r map[string]any) {
			mu.Lock()
			got = append(got, r)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("crawl.Run: %v", err)
	}
	// 13 total pages (index + 12 pages); 3 pages (p4, p8, p12) dropped -> 10 records written.
	if res.PagesOK != 13 {
		t.Errorf("PagesOK = %d, want 13", res.PagesOK)
	}
	if res.Records != 10 {
		t.Errorf("Records = %d, want 10 (3 DROPME records dropped)", res.Records)
	}
	if len(got) != 10 {
		t.Errorf("OnRecord count = %d, want 10", len(got))
	}
	for i, env := range got {
		ext, _ := env["extracted"].(map[string]any)
		if ext["title"] != "TRANSFORMED" {
			t.Errorf("record %d title = %v, want TRANSFORMED", i, ext["title"])
		}
	}
}
