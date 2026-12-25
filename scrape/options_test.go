package scrape

import (
	"os"
	"strings"
	"testing"
)

// TestScrapeSource_UnderHygieneBar pins AGENTS.md's ~500-line rule for this
// package, the way crawl's guard does: scrape.go sat at 599 lines until its
// Options/Result/validator block moved to options.go. This fails loudly if
// any non-test source file regrows past the bar.
func TestScrapeSource_UnderHygieneBar(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		if n := strings.Count(string(data), "\n"); n > 500 {
			t.Errorf("%s = %d lines, want ≤ 500 (split it at its topic seam)", name, n)
		}
	}
	if checked == 0 {
		t.Fatal("no source files checked — the guard would pass vacuously")
	}
}
