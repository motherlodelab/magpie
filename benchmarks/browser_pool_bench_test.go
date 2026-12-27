//go:build browser

// Package benchmarks' browser tier: the pool gate for H1-T07 (F-12). Ten
// browser-rendered URLs over one httptest origin, sequential. Three rows
// so the PR can attribute the win honestly — the ≥3× is a RECORDED ratio
// (read the numbers, never encode them as a CI assertion):
//
//   - Fresh       = TODAY: a browser per request (launch, fetch, kill with
//     rod's 1 s guard) under the old fixed 2 s post-load settle. The settle
//     is reproduced as `wait 1500` + the new 500 ms quiet window = 2 s after
//     load, exactly the pause the old code took.
//   - FreshSettle = the same throwaway browser under the NEW network-quiet
//     settle: the pool's contribution alone.
//   - Pooled      = the warm pool under the new settle: T07 as a whole.
package benchmarks

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
)

func batchOrigin(tb testing.TB) string {
	tb.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>bench</title></head><body><p>body text for the batch page.</p></body></html>`)) //nolint:errcheck // test server
	}))
	tb.Cleanup(srv.Close)
	return srv.URL
}

// skipNoBrowser skips on an environment without a launchable Chrome.
func skipNoBrowser(tb testing.TB, err error) {
	tb.Helper()
	if err != nil && (strings.Contains(err.Error(), "launch browser") || strings.Contains(err.Error(), "connect browser")) {
		tb.Skipf("no browser available: %v", err)
	}
}

// benchBrowserBatch10 runs 10 sequential browser fetches with the given
// session constructor. Sequential on purpose: the gate is per-request
// overhead (launch + kill), which concurrency would hide behind tabs.
// acts rides every fetch (the Fresh row's fixed-settle stand-in).
func benchBrowserBatch10(b *testing.B, newSession func() *fetch.RodFetcher, acts []fetch.Action) {
	origin := batchOrigin(b)
	var firstErr error
	b.ResetTimer()
	for b.Loop() {
		for i := 0; i < 10; i++ {
			s := newSession()
			_, err := s.FetchWithActions(b.Context(), fetch.FetchRequest{URL: origin}, acts)
			if cerr := s.Close(); firstErr == nil && cerr != nil {
				firstErr = cerr
			}
			if err != nil {
				b.StopTimer()
				skipNoBrowser(b, err)
				b.Fatal(err)
			}
		}
	}
	if firstErr != nil {
		b.Fatal(firstErr)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/10/1e6, "ms/url")
}

// BenchmarkBrowserBatch10_Fresh — TODAY: a browser per request under the
// old fixed 2 s settle.
func BenchmarkBrowserBatch10_Fresh(b *testing.B) {
	acts, err := fetch.ParseActions([]string{"wait 1500"})
	if err != nil {
		b.Fatal(err)
	}
	benchBrowserBatch10(b, func() *fetch.RodFetcher { return fetch.NewRodFetcher() }, acts)
}

// BenchmarkBrowserBatch10_FreshSettle — a browser per request under the
// new settle: the pool's isolated contribution.
func BenchmarkBrowserBatch10_FreshSettle(b *testing.B) {
	benchBrowserBatch10(b, func() *fetch.RodFetcher { return fetch.NewRodFetcher() }, nil)
}

// BenchmarkBrowserBatch10_Pooled — the warm pool under the new settle.
func BenchmarkBrowserBatch10_Pooled(b *testing.B) {
	p := fetch.NewPool(fetch.PoolOptions{Size: 1})
	b.Cleanup(func() { _ = p.Close() })
	benchBrowserBatch10(b, p.Fetcher, nil)
}
