package scrape

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

// Options.Timeout is the per-request fetch budget the REST API threads
// through (timeout_ms). Pre-I/O it is bounded (≤ 120 s — a runaway value
// is a usage error, not an hour-long request); at run time a sub-second
// budget ends a slow fetch with the context's deadline error, which the
// API maps to 504.
func TestOptions_Timeout_Validation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		d    time.Duration
		want int
	}{
		{0, 0}, {200 * time.Millisecond, 0}, {120 * time.Second, 0},
		{120*time.Second + 1, 2}, {-1, 2},
	} {
		err := ValidateOptions(Options{Timeout: tc.d})
		code := 0
		if err != nil {
			code = ExitCode(err)
		}
		if code != tc.want {
			t.Errorf("ValidateOptions(Timeout %v) exit = %d (err %v), want %d", tc.d, code, err, tc.want)
		}
	}
}

func TestOptions_Timeout_SlowFixtureDeadline(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck // test teardown
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		time.Sleep(600 * time.Millisecond)
		_, _ = w.Write([]byte(crawlPageHTMLLike())) //nolint:errcheck // fixture
	}))
	t.Cleanup(srv.Close)
	start := time.Now()
	_, err = Run(context.Background(), Deps{DB: db}, srv.URL, Options{Timeout: 200 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run with a 200 ms budget on a 600 ms page = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("the fetch ran %v; the budget did not bound it", elapsed)
	}
	if hits.Load() != 1 {
		t.Errorf("fixture hits = %d, want exactly 1 (no retry past the budget)", hits.Load())
	}
}

func crawlPageHTMLLike() string {
	return `<html><head><title>Widget - Buy</title></head><body><h1>Widget</h1><p>` +
		"Plenty of honest descriptive prose keeps the static renderer in charge without any browser escalation at all, and a second paragraph of harmless filler text pushes visible length safely past the two-hundred character threshold." +
		`</p></body></html>`
}
