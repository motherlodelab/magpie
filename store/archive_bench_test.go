package store_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func BenchmarkSearchArchive_10k(b *testing.B) {
	db, err := store.Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Errorf("close: %v", err)
		}
	})

	// Seed 10,000 snapshots of ~2 KB each.
	filler := strings.Repeat("The quick brown fox jumps over the lazy dog while cataloging market inventory and pricing updates across regional storefronts. ", 16)
	topics := []string{"espresso grinder", "titanium bicycle", "solar inverter", "mechanical keyboard", "ceramic teapot"}

	// Batch insert into snapshots + backfill so benchmark setup finishes in ~1-2s.
	const nDocs = 10000
	for i := 0; i < nDocs; i++ {
		topic := topics[i%len(topics)]
		md := fmt.Sprintf("# Product %d %s\n\nPrice drop alert for %s model %d.\n\n%s", i, topic, topic, i, filler)
		if _, err := db.PutSnapshot(fmt.Sprintf("https://bench.example/item/%d", i), fmt.Sprintf("hash-%d", i), md, false); err != nil {
			b.Fatalf("seed %d: %v", i, err)
		}
	}

	queries := []string{
		"espresso grinder",
		"price drop titanium",
		"solar inverter",
		"mechanical keyboard",
		"ceramic teapot",
	}

	b.ResetTimer()
	start := time.Now()
	totalQueries := 0
	for i := 0; i < b.N; i++ {
		for _, q := range queries {
			hits, err := db.SearchArchive(q, store.ArchiveQuery{Limit: 25})
			if err != nil {
				b.Fatalf("SearchArchive(%q): %v", q, err)
			}
			if len(hits) == 0 {
				b.Fatalf("SearchArchive(%q) returned 0 hits", q)
			}
			totalQueries++
		}
	}
	elapsed := time.Since(start)
	b.StopTimer()
	if totalQueries > 0 {
		b.ReportMetric(float64(elapsed.Nanoseconds())/1e6/float64(totalQueries), "ms/query")
	}
}
