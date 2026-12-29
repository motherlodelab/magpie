package scrape_test

// Package scrape_test (NOT the plan's `package scrape`): openScrapeDB/
// fakeDeps/fakeExtractor live in this external test package, and every
// CheckForChange surface it needs is exported — so the plan's helper-
// reuse intent wins over its package label (plan gap resolved in PR notes).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
)

// webhookSink records POST bodies; the answer status is atomically
// flippable (200 delivery rows, 500 failure rows).
type webhookSink struct {
	mu     sync.Mutex
	bodies []string
	srv    *httptest.Server
	status int32
}

func newWebhookSink(t *testing.T) *webhookSink {
	t.Helper()
	ws := &webhookSink{}
	ws.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) //nolint:errcheck // test sink
		ws.mu.Lock()
		ws.bodies = append(ws.bodies, string(b))
		ws.mu.Unlock()
		code := int(atomic.LoadInt32(&ws.status))
		if code == 0 {
			code = http.StatusOK
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(ws.srv.Close)
	return ws
}

func (ws *webhookSink) posts() []string {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return append([]string(nil), ws.bodies...)
}

// watchFetcher is a fake vertical.Fetcher for CheckForChange: a mutable
// body with a hit counter. Flip body between checks to drive the
// baseline → changed sequence without a second origin or any HTTP.
type watchFetcher struct {
	mu   sync.Mutex
	body string
	hits int
}

func (w *watchFetcher) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hits++
	return &fetch.FetchResponse{URL: req.URL, FinalURL: req.URL, StatusCode: 200,
		HTML: []byte(w.body), Headers: http.Header{}}, nil
}

func (w *watchFetcher) set(body string)                   { w.mu.Lock(); w.body = body; w.mu.Unlock() }
func (w *watchFetcher) CanHandle(fetch.FetchRequest) bool { return true }
func (w *watchFetcher) Close() error                      { return nil }

// pricePage builds a quality-gate-clean watch fixture whose ONLY delta
// is the price token — the diff stays tight.
func pricePage(price string) string {
	return "<html><head><title>Price Watch</title></head><body><p>The price is " + price +
		" dollars today. " + strings.Repeat("Honest filler prose keeps the gate satisfied. ", 8) + "</p></body></html>"
}

// TestWatch_TooLargeStillBaselines — QA W1: a change wider than the diff
// window is still a change. It used to error before PutSnapshot, so the
// old baseline stuck and every later check failed the same way.
func TestWatch_TooLargeStillBaselines(t *testing.T) {
	page := func(prefix string) string {
		words := make([]string, 2100)
		for i := range words {
			words[i] = fmt.Sprintf("%s%d", prefix, i)
		}
		return "<html><head><title>Big Watch</title></head><body><p>" + strings.Join(words, " ") + "</p></body></html>"
	}
	db := openScrapeDB(t)
	wf := &watchFetcher{body: page("a")}
	deps := scrape.Deps{DB: db, Fetcher: wf}
	url := "https://shop.example.com/big"
	check := func() scrape.WatchResult {
		t.Helper()
		res, err := scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static"})
		if err != nil {
			t.Fatalf("check: %v", err)
		}
		return res
	}
	check() // baseline
	wf.set(page("b"))
	if res := check(); !res.Changed || !strings.Contains(res.Diff, "too large") {
		t.Errorf("too-large change = changed %v, diff %q; want changed with a too-large note", res.Changed, res.Diff)
	}
	if n, err := db.TableCount("snapshots"); err != nil || n != 2 {
		t.Errorf("snapshot rows = %d (%v), want 2: the change must become the baseline", n, err)
	}
	if res := check(); res.Changed {
		t.Errorf("same body after a too-large change reported changed: the baseline did not move")
	}
}

func TestWatch_BaselineThenChange(t *testing.T) {
	db := openScrapeDB(t)
	wf := &watchFetcher{body: pricePage("10")}
	sink := newWebhookSink(t)
	deps := scrape.Deps{DB: db, Fetcher: wf}
	url := "https://shop.example.com/p/1"

	res, err := scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static", Webhook: sink.srv.URL})
	if err != nil {
		t.Fatalf("baseline check: %v", err)
	}
	if res.Changed || res.Diff != "" || res.OldHash != "" {
		t.Errorf("baseline = %+v, want changed=false, empty diff, no old hash", res)
	}
	if res.WebhookStatus != "" {
		t.Errorf("WebhookStatus = %q, want empty on baseline", res.WebhookStatus)
	}
	if n := len(sink.posts()); n != 0 {
		t.Fatalf("no-change check fired %d webhook POSTs, want 0", n)
	}
	if n, err := db.TableCount("snapshots"); err != nil || n != 1 {
		t.Errorf("snapshot rows = %d (%v), want 1 after baseline", n, err)
	}

	wf.set(pricePage("20")) // the reprice
	res, err = scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static", Webhook: sink.srv.URL})
	if err != nil {
		t.Fatalf("change check: %v", err)
	}
	if !res.Changed || res.Diff == "" || res.OldHash == "" || res.OldHash == res.NewHash {
		t.Fatalf("change not reported: %+v", res)
	}
	if !strings.Contains(res.Diff, "+ 20") {
		t.Errorf("diff missing the +20 token:\n%s", res.Diff)
	}
	posts := sink.posts()
	if len(posts) != 1 {
		t.Fatalf("want exactly 1 webhook POST, got %d", len(posts))
	}
	var payload struct {
		URL     string `json:"url"`
		Changed bool   `json:"changed"`
		OldHash string `json:"old_hash"`
		NewHash string `json:"new_hash"`
		Diff    string `json:"diff"`
	}
	if err := json.Unmarshal([]byte(posts[0]), &payload); err != nil {
		t.Fatalf("webhook payload not the contracted JSON: %v", err)
	}
	if payload.URL != url || !payload.Changed || payload.OldHash != res.OldHash ||
		payload.NewHash != res.NewHash || payload.Diff != res.Diff {
		t.Errorf("payload mismatch: %+v vs result %+v", payload, res)
	}
	if res.WebhookStatus != "sent" {
		t.Errorf("WebhookStatus = %q, want sent", res.WebhookStatus)
	}
	// CheckedAt is the stored key (PutSnapshot's return), not a second clock read.
	if latest, ok, err := db.LatestSnapshot(url); err != nil || !ok || !res.CheckedAt.Equal(latest.CheckedAt) {
		t.Errorf("CheckedAt = %v, want the stored checked_at %v (%v, %v)", res.CheckedAt, latest.CheckedAt, ok, err)
	}
	// Snapshot rows == check count (2), including same-second inserts.
	if n, err := db.TableCount("snapshots"); err != nil || n != 2 {
		t.Errorf("snapshot rows = %d (%v), want 2", n, err)
	}

	// QA §3 (K3): an edit that only re-spaces a <pre> hashes differently but
	// words-diffs to nothing — not a change (no empty-diff notification),
	// yet the new snapshot is still the baseline. The one-word reprice
	// above is the positive control.
	spaced := func(gap string) string {
		return strings.Replace(pricePage("20"), "</body>", "<pre>sku"+gap+"A-1</pre></body>", 1)
	}
	wf.set(spaced(" "))
	if res, err = scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static", Webhook: sink.srv.URL}); err != nil || !res.Changed {
		t.Fatalf("adding the <pre> = %+v (%v), want a change", res, err)
	}
	wf.set(spaced("      "))
	res, err = scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static", Webhook: sink.srv.URL})
	if err != nil {
		t.Fatalf("whitespace check: %v", err)
	}
	if res.OldHash == res.NewHash {
		t.Fatalf("vacuous: the spacing edit didn't reach the markdown (hash %s both times)", res.NewHash)
	}
	if res.Changed || res.Diff != "" || res.WebhookStatus != "" {
		t.Errorf("whitespace-only edit = changed %v, diff %q, webhook %q; want no change", res.Changed, res.Diff, res.WebhookStatus)
	}
	if n := len(sink.posts()); n != 2 {
		t.Errorf("webhook POSTs = %d, want 2 (the reprice and the <pre>, not the re-spacing)", n)
	}
	if latest, ok, err := db.LatestWatchSnapshot(url); err != nil || !ok || latest.ContentHash != res.NewHash {
		t.Errorf("latest snapshot hash = %s (%v, %v), want the re-spaced page %s as the baseline", latest.ContentHash, ok, err, res.NewHash)
	}
}

// TestWatch_WebhookFailureNotFatal: a dead or 500ing sink never fails
// the check — the snapshot is already stored and cron re-runs are the retry.
func TestWatch_WebhookFailureNotFatal(t *testing.T) {
	// baseline first (no webhook on no-change), then the reprice fires
	// the webhook at a broken sink — the check must still succeed.
	runChecks := func(t *testing.T, sinkURL string, db *store.DB, wf *watchFetcher) scrape.WatchResult {
		t.Helper()
		deps := scrape.Deps{DB: db, Fetcher: wf}
		res, err := scrape.CheckForChange(context.Background(), deps, "https://shop.example.com/x", scrape.Options{Render: "static", Webhook: sinkURL})
		if err != nil || res.Changed {
			t.Fatalf("baseline = (%+v, %v), want clean no-change", res, err)
		}
		wf.set(pricePage("20"))
		res, err = scrape.CheckForChange(context.Background(), deps, "https://shop.example.com/x", scrape.Options{Render: "static", Webhook: sinkURL})
		if err != nil {
			t.Fatalf("check failed on broken sink: %v", err)
		}
		if !res.Changed {
			t.Fatalf("res = %+v, want changed", res)
		}
		return res
	}

	t.Run("sink 500", func(t *testing.T) {
		db := openScrapeDB(t)
		wf := &watchFetcher{body: pricePage("10")}
		sink := newWebhookSink(t)
		atomic.StoreInt32(&sink.status, 500)
		res := runChecks(t, sink.srv.URL, db, wf)
		if !strings.HasPrefix(res.WebhookStatus, "failed") {
			t.Errorf("WebhookStatus = %q, want failed prefix", res.WebhookStatus)
		}
		if n, err := db.TableCount("snapshots"); err != nil || n != 2 {
			t.Errorf("snapshot rows = %d (%v), want 2 (stored despite sink failure)", n, err)
		}
	})
	t.Run("sink down", func(t *testing.T) {
		db := openScrapeDB(t)
		wf := &watchFetcher{body: pricePage("10")}
		dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		url := dead.URL
		dead.Close() // closed port: connection refused, zero external dials
		res := runChecks(t, url, db, wf)
		if !strings.HasPrefix(res.WebhookStatus, "failed") {
			t.Errorf("WebhookStatus = %q, want failed prefix", res.WebhookStatus)
		}
	})
}

// TestWatch_ZeroLLM: CheckForChange clears a caller-supplied schema —
// markdown-only is enforced, not hoped for.
func TestWatch_ZeroLLM(t *testing.T) {
	db := openScrapeDB(t)
	fx := &fakeExtractor{script: map[string]any{"title": "x"}}
	deps := fakeDeps(db, fx, "test-key")
	deps.Fetcher = &watchFetcher{body: pricePage("10")}
	if _, err := scrape.CheckForChange(context.Background(), deps, "https://shop.example.com/z",
		scrape.Options{Render: "static", Schema: testSchema(t)}); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got := fx.total(); got != 0 {
		t.Errorf("extractor calls = %d, want 0 (schema cleared)", got)
	}
}

// TestWatch_WebhookScope — H.7 gate test 1. Two proofs in one name:
// (a) the webhook client's AllowPrivate reaches a loopback sink;
// (b) the scrape path keeps the default guard even inside the SAME
// CheckForChange that carries the AllowPrivate webhook client.
//
// Under plain `go test` the default fetcher relaxes AllowPrivate
// (fetch/ssrf.go), so the rejection half MUST pin MAGPIE_STRICT_SSRF=1
// or it fails backwards — the loopback target would pass the guard and
// the test would "fail" for the opposite reason it expects. Serial: no
// t.Parallel anywhere in this file.
func TestWatch_WebhookScope(t *testing.T) {
	t.Run("webhook reaches loopback sink", func(t *testing.T) {
		db := openScrapeDB(t)
		wf := &watchFetcher{body: pricePage("10")}
		sink := newWebhookSink(t)
		deps := scrape.Deps{DB: db, Fetcher: wf}
		res, err := scrape.CheckForChange(context.Background(), deps,
			"https://shop.example.com/p/1", scrape.Options{Render: "static", Webhook: sink.srv.URL})
		if err != nil {
			t.Fatalf("baseline check: %v", err)
		}
		if res.Changed {
			t.Fatal("baseline must not report change")
		}
		if n := len(sink.posts()); n != 0 {
			t.Fatalf("no-change check must not fire the webhook, got %d POSTs", n)
		}

		wf.set(pricePage("20")) // the reprice
		res, err = scrape.CheckForChange(context.Background(), deps,
			"https://shop.example.com/p/1", scrape.Options{Render: "static", Webhook: sink.srv.URL})
		if err != nil {
			t.Fatalf("change check: %v", err)
		}
		if !res.Changed || res.Diff == "" || res.OldHash == res.NewHash {
			t.Fatalf("change not reported: changed=%v diff=%q", res.Changed, res.Diff)
		}
		posts := sink.posts()
		if len(posts) != 1 {
			t.Fatalf("want exactly 1 webhook POST, got %d", len(posts))
		}
		var payload struct {
			URL     string `json:"url"`
			Changed bool   `json:"changed"`
			OldHash string `json:"old_hash"`
			NewHash string `json:"new_hash"`
			Diff    string `json:"diff"`
		}
		if err := json.Unmarshal([]byte(posts[0]), &payload); err != nil {
			t.Fatalf("webhook payload not the contracted JSON: %v", err)
		}
		if payload.URL != res.URL || !payload.Changed ||
			payload.OldHash != res.OldHash || payload.NewHash != res.NewHash {
			t.Errorf("payload mismatch: %+v vs result %+v", payload, res)
		}
		if res.WebhookStatus != "sent" {
			t.Errorf("WebhookStatus = %q, want sent", res.WebhookStatus)
		}
	})

	t.Run("scrape path keeps default guard while webhook stays loopback-capable", func(t *testing.T) {
		t.Setenv("MAGPIE_STRICT_SSRF", "1") // serial test: no t.Parallel above
		db := openScrapeDB(t)
		sink := newWebhookSink(t)

		// The REAL fetcher — constructed AFTER Setenv so isTestBinary()
		// sees the strict pin. A watchFetcher here would bypass the
		// guard and make this subtest vacuous.
		static, err := fetch.NewStaticFetcher()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cerr := static.Close(); cerr != nil {
				t.Errorf("close: %v", cerr)
			}
		})
		deps := scrape.Deps{DB: db, Fetcher: static}
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<p>hi</p>")) //nolint:errcheck // test server
		}))
		defer origin.Close()

		_, err = scrape.CheckForChange(context.Background(), deps, origin.URL, scrape.Options{Render: "static", Webhook: sink.srv.URL})
		if err == nil {
			t.Fatal("loopback scrape target must be rejected under MAGPIE_STRICT_SSRF — AllowPrivate leaked into the scrape path")
		}
		if !errors.Is(err, fetch.ErrPrivateAddress) {
			t.Errorf("rejection should wrap fetch.ErrPrivateAddress, got: %v", err)
		}
		if n := len(sink.posts()); n != 0 {
			t.Errorf("failed scrape must not fire the webhook, got %d POSTs", n)
		}
	})
}

// TestWatch_ChangeMetrics pins the per-change metrics (desktop D10): zero
// on the baseline and on an unchanged re-check; on a change, the net word
// delta and the link targets gained/lost — sorted, so two of each are
// inserted out of order.
func TestWatch_ChangeMetrics(t *testing.T) {
	db := openScrapeDB(t)
	linkPage := func(extra string, links ...string) string { // pricePage owns the gate padding
		var a strings.Builder
		for _, l := range links {
			a.WriteString(` <a href="` + l + `">link</a>`)
		}
		return pricePage("10" + extra + a.String())
	}
	wf := &watchFetcher{body: linkPage("", "/keep", "/old", "/b-old")}
	deps := scrape.Deps{DB: db, Fetcher: wf}
	url := "https://shop.example.com/p/1"
	check := func() scrape.WatchResult {
		t.Helper()
		res, err := scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	zero := func(stage string, r scrape.WatchResult) {
		t.Helper()
		if r.WordsDelta != 0 || len(r.LinksAdded) != 0 || len(r.LinksRemoved) != 0 {
			t.Errorf("%s metrics = %d %q %q, want all zero", stage, r.WordsDelta, r.LinksAdded, r.LinksRemoved)
		}
	}

	zero("baseline", check())

	wf.set(linkPage(" Three more words.", "/keep", "/new", "/a-new"))
	res := check()
	if !res.Changed {
		t.Fatalf("change not reported: %+v", res)
	}
	if res.WordsDelta != 3 {
		t.Errorf("WordsDelta = %d, want 3", res.WordsDelta)
	}
	const base = "https://shop.example.com"
	if got, want := strings.Join(res.LinksAdded, " "), base+"/a-new "+base+"/new"; got != want {
		t.Errorf("LinksAdded = %q, want %q (sorted)", got, want)
	}
	if got, want := strings.Join(res.LinksRemoved, " "), base+"/b-old "+base+"/old"; got != want {
		t.Errorf("LinksRemoved = %q, want %q (sorted)", got, want)
	}

	zero("unchanged re-check", check())
}

// TestCheckForChange_IgnoresReads: a scrape or research read of a watched
// URL between two checks (RecordSnapshot) must not become watch's baseline —
// the next check still reports the change and diffs against its own last
// check (desktop DR1 correction 10).
func TestCheckForChange_IgnoresReads(t *testing.T) {
	db := openScrapeDB(t)
	wf := &watchFetcher{body: pricePage("10")}
	deps := scrape.Deps{DB: db, Fetcher: wf}
	url := "https://shop.example.com/p/read"
	if _, err := scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static"}); err != nil {
		t.Fatalf("baseline check: %v", err)
	}
	wf.set(pricePage("20"))
	read, err := scrape.Run(context.Background(), deps, url, scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if _, err := db.RecordSnapshot(url, read.Markdown); err != nil {
		t.Fatalf("RecordSnapshot: %v", err)
	}
	res, err := scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("check after read: %v", err)
	}
	if !res.Changed || !strings.Contains(res.Diff, "+ 20") {
		t.Errorf("check after a read = changed %v, diff %q; want the 10 → 20 change", res.Changed, res.Diff)
	}
}

// TestCheckForChange_RowIsWatch — QA ST8: a check records its run row as
// command "watch" (fetch telemetry stays), so no run list counts it; a
// scrape on the same deps is still a listed "scrape" run.
func TestCheckForChange_RowIsWatch(t *testing.T) {
	db := openScrapeDB(t)
	deps := scrape.Deps{DB: db, Fetcher: &watchFetcher{body: pricePage("10")}}
	url := "https://shop.example.com/p/kind"
	if _, err := scrape.CheckForChange(context.Background(), deps, url, scrape.Options{Render: "static"}); err != nil {
		t.Fatalf("check: %v", err)
	}
	if _, err := scrape.Run(context.Background(), deps, url, scrape.Options{Render: "static"}); err != nil {
		t.Fatalf("scrape: %v", err)
	}
	n, err := db.TableCount("run_history")
	if err != nil {
		t.Fatal(err)
	}
	listed, err := db.ListRuns(0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(listed) != 1 || listed[0].Command != "scrape" {
		t.Errorf("rows = %d, listed = %+v; want 2 rows, only the scrape listed", n, listed)
	}
}

// scopedWatchPage builds a quality-gate-clean page with churn regions
// outside #price-box (header .timestamp and #ad-banner) plus a stable
// #price-box whose price token can be flipped independently.
func scopedWatchPage(ts, banner, price string) string {
	return `<html><head><title>Scoped Watch</title></head><body>` +
		`<article>` +
		`<header><h2 class="timestamp">Updated ` + ts + `</h2></header>` +
		`<blockquote id="ad-banner"><p>Featured promotion: ` + banner + ` across every participating warehouse this week.</p></blockquote>` +
		`<section id="price-box"><h2>Pricing</h2><p>The price is ` + price + ` dollars today. ` +
		strings.Repeat("Honest filler prose keeps the gate satisfied. ", 8) +
		`</p></section>` +
		`</article></body></html>`
}

// TestWatch_ScopedCheckIgnoresOutsideScope — US-T18-1: two versions
// differing only in header .timestamp and #ad-banner trigger Changed==true
// when unscoped, but Changed==false under Scope{Include: ["#price-box"]}
// with baseline snapshots stored as source="watch". Vacuity guard: a
// change inside #price-box DOES report Changed==true.
func TestWatch_ScopedCheckIgnoresOutsideScope(t *testing.T) {
	v1 := scopedWatchPage("10:00 UTC", "Spring Sale Alpha", "10")
	v2 := scopedWatchPage("10:05 UTC", "Summer Sale Beta", "10")
	v3 := scopedWatchPage("10:10 UTC", "Autumn Sale Gamma", "20")

	// Unscoped: churn outside #price-box reports Changed == true.
	unscopedDB := openScrapeDB(t)
	unscopedWF := &watchFetcher{body: v1}
	unscopedDeps := scrape.Deps{DB: unscopedDB, Fetcher: unscopedWF}
	const targetURL = "https://shop.example.com/scoped"

	res, err := scrape.CheckForChange(context.Background(), unscopedDeps, targetURL, scrape.Options{Render: "static"})
	if err != nil || res.Changed {
		t.Fatalf("unscoped baseline = (%+v, %v), want changed=false", res, err)
	}
	unscopedWF.set(v2)
	res, err = scrape.CheckForChange(context.Background(), unscopedDeps, targetURL, scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("unscoped v2: %v", err)
	}
	if !res.Changed || !strings.Contains(res.Diff, "10:05") || !strings.Contains(res.Diff, "Summer") {
		t.Fatalf("unscoped check did not detect both header .timestamp and #ad-banner churn (vacuous fixture): changed=%v diff=%q", res.Changed, res.Diff)
	}

	// Scoped to #price-box: identical churn outside scope reports Changed == false,
	// storing baseline snapshots with source = "watch".
	scopedDB := openScrapeDB(t)
	scopedWF := &watchFetcher{body: v1}
	scopedDeps := scrape.Deps{DB: scopedDB, Fetcher: scopedWF}
	scopedOpts := scrape.Options{
		Render: "static",
		Scope:  clean.Scope{Include: []string{"#price-box"}},
	}

	baseRes, err := scrape.CheckForChange(context.Background(), scopedDeps, targetURL, scopedOpts)
	if err != nil || baseRes.Changed {
		t.Fatalf("scoped baseline = (%+v, %v), want changed=false", baseRes, err)
	}
	snap, ok, err := scopedDB.LatestWatchSnapshot(targetURL)
	if err != nil || !ok {
		t.Fatalf("LatestWatchSnapshot after baseline = (%+v, %v, %v), want stored row", snap, ok, err)
	}
	if snap.Source != "watch" {
		t.Errorf("baseline snapshot source = %q, want %q", snap.Source, "watch")
	}

	scopedWF.set(v2)
	res, err = scrape.CheckForChange(context.Background(), scopedDeps, targetURL, scopedOpts)
	if err != nil {
		t.Fatalf("scoped v2: %v", err)
	}
	if res.Changed {
		t.Errorf("scoped check reported change for outside-scope churn: diff=%q", res.Diff)
	}

	// Vacuity guard: a change inside #price-box MUST report Changed == true.
	scopedWF.set(v3)
	res, err = scrape.CheckForChange(context.Background(), scopedDeps, targetURL, scopedOpts)
	if err != nil {
		t.Fatalf("scoped v3: %v", err)
	}
	if !res.Changed || !strings.Contains(res.Diff, "+ 20") {
		t.Errorf("scoped change inside #price-box = changed %v diff %q, want changed=true with + 20", res.Changed, res.Diff)
	}
}

// TestWatch_ScopedFirstCheckAfterUnscopedIsChange — US-T18-1 (D-I):
// Pinned, documented contract from README.md:
// "The first scoped check on an existing watch reads as a change because
// the content hash now covers a narrower markdown snapshot."
func TestWatch_ScopedFirstCheckAfterUnscopedIsChange(t *testing.T) {
	db := openScrapeDB(t)
	page := scopedWatchPage("10:00 UTC", "Spring Sale Alpha", "10")
	wf := &watchFetcher{body: page}
	deps := scrape.Deps{DB: db, Fetcher: wf}
	const targetURL = "https://shop.example.com/scoped-transition"

	// Existing unscoped baseline.
	res, err := scrape.CheckForChange(context.Background(), deps, targetURL, scrape.Options{Render: "static"})
	if err != nil || res.Changed {
		t.Fatalf("unscoped baseline = (%+v, %v), want changed=false", res, err)
	}

	// First scoped check against the exact same HTML reads as a change.
	scopedOpts := scrape.Options{
		Render: "static",
		Scope:  clean.Scope{Include: []string{"#price-box"}},
	}
	res, err = scrape.CheckForChange(context.Background(), deps, targetURL, scopedOpts)
	if err != nil {
		t.Fatalf("first scoped check: %v", err)
	}
	if !res.Changed || res.OldHash == res.NewHash {
		t.Fatalf("first scoped check after unscoped baseline = changed %v old=%s new=%s, want changed=true with distinct hash", res.Changed, res.OldHash, res.NewHash)
	}

	// Subsequent scoped check on the same HTML is now silent.
	res, err = scrape.CheckForChange(context.Background(), deps, targetURL, scopedOpts)
	if err != nil {
		t.Fatalf("second scoped check: %v", err)
	}
	if res.Changed {
		t.Errorf("second scoped check on unchanged page reported changed=true: diff=%q", res.Diff)
	}
}

func TestWatch_OncePersistsDeliveryRow(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int32
		wantStatus string
		wantPrefix string
	}{
		{"delivered 200", 200, store.DeliveryDelivered, "sent"},
		{"retryable 500", 500, store.DeliveryPending, "failed:"},
		{"non-retryable 400", 400, store.DeliveryDead, "failed:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openScrapeDB(t)
			wf := &watchFetcher{body: pricePage("10")}
			sink := newWebhookSink(t)
			atomic.StoreInt32(&sink.status, tc.statusCode)
			deps := scrape.Deps{DB: db, Fetcher: wf}
			rawURL := "https://shop.example.com/persist"

			if _, err := scrape.CheckForChange(context.Background(), deps, rawURL, scrape.Options{Render: "static", Webhook: sink.srv.URL}); err != nil {
				t.Fatalf("baseline: %v", err)
			}
			wf.set(pricePage("20"))
			res, err := scrape.CheckForChange(context.Background(), deps, rawURL, scrape.Options{Render: "static", Webhook: sink.srv.URL})
			if err != nil {
				t.Fatalf("change: %v", err)
			}
			if !strings.HasPrefix(res.WebhookStatus, tc.wantPrefix) {
				t.Errorf("WebhookStatus = %q, want prefix %q", res.WebhookStatus, tc.wantPrefix)
			}

			rows, err := db.ListDeliveries("", "", 10)
			if err != nil {
				t.Fatalf("ListDeliveries: %v", err)
			}
			if len(rows) != 1 {
				t.Fatalf("webhook_deliveries rows = %d, want 1", len(rows))
			}
			row := rows[0]
			wantMsgID := "msg_" + res.NewHash[:24]
			if row.MsgID != wantMsgID {
				t.Errorf("msg_id = %q, want %q", row.MsgID, wantMsgID)
			}
			if row.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", row.Status, tc.wantStatus)
			}
			if row.Endpoint != sink.srv.URL || row.Event != "watch.changed" || row.Attempts != 1 || row.HTTPCode != int(tc.statusCode) {
				t.Errorf("row = %+v, want endpoint=%s event=watch.changed attempts=1 http_code=%d", row, sink.srv.URL, tc.statusCode)
			}
		})
	}
}

func TestWatch_SEC10KFilterFiresWebhookOnlyOnMatch(t *testing.T) {
	db := openScrapeDB(t)
	sink := newWebhookSink(t)

	var tick atomic.Int32
	payloads := []string{
		// Tick 1: baseline with 10-K 2025
		`{"cik":"0000320193","filings":{"recent":{"form":["10-K"],"filingDate":["2025-11-01"]}}}`,
		// Tick 2: adds an 8-K only (must NOT trigger 10-K filter or webhook)
		`{"cik":"0000320193","filings":{"recent":{"form":["10-K","8-K"],"filingDate":["2025-11-01","2026-01-15"]}}}`,
		// Tick 3: adds a 10-K 2026 (MUST trigger semantic diff + exactly 1 webhook)
		`{"cik":"0000320193","filings":{"recent":{"form":["10-K","8-K","10-K"],"filingDate":["2025-11-01","2026-01-15","2026-11-01"]}}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		idx := int(tick.Load())
		if idx >= len(payloads) {
			idx = len(payloads) - 1
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payloads[idx])) //nolint:errcheck // test server
	}))
	t.Cleanup(srv.Close)

	deps := scrape.Deps{DB: db}
	opts := scrape.Options{
		JQ:      `.filings.recent | rows | select(.form == "10-K")`,
		Webhook: sink.srv.URL,
	}

	// Tick 1: baseline
	tick.Store(0)
	r1, err := scrape.CheckForChange(t.Context(), deps, srv.URL, opts)
	if err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if r1.Changed {
		t.Errorf("tick 1 Changed = true, want false (baseline)")
	}
	if n := len(sink.posts()); n != 0 {
		t.Fatalf("tick 1 webhooks = %d, want 0", n)
	}

	// Tick 2: non-matching 8-K mutation -> 0 webhooks
	tick.Store(1)
	r2, err := scrape.CheckForChange(t.Context(), deps, srv.URL, opts)
	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if r2.Changed {
		t.Errorf("tick 2 Changed = true on 8-K only, want false (diff=%q)", r2.Diff)
	}
	if n := len(sink.posts()); n != 0 {
		t.Fatalf("tick 2 webhooks = %d, want 0", n)
	}

	// Tick 3: matching 10-K 2026 -> Changed=true, semantic diff names new 10-K, 1 webhook
	tick.Store(2)
	r3, err := scrape.CheckForChange(t.Context(), deps, srv.URL, opts)
	if err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	if !r3.Changed || r3.JSONDiff == nil || len(r3.JSONDiff.ArrayGrew) != 1 {
		t.Fatalf("tick 3 = %+v, want Changed=true with ArrayGrew", r3)
	}
	if !strings.Contains(r3.Diff, "2026-11-01") {
		t.Errorf("tick 3 diff = %q, want 2026-11-01", r3.Diff)
	}
	if n := len(sink.posts()); n != 1 {
		t.Fatalf("tick 3 webhooks = %d, want 1", n)
	}
}

func TestWatch_UnfilteredJSONUnchanged(t *testing.T) {
	db := openScrapeDB(t)
	wf := &watchFetcher{body: `{"title":"Alpha Report","summary":"The quarterly sales rose by twelve percent across all regions in the latest fiscal period."}`}
	deps := scrape.Deps{DB: db, Fetcher: wf}
	rawURL := "https://api.example.com/report.json"

	r1, err := scrape.CheckForChange(t.Context(), deps, rawURL, scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if r1.Changed || r1.JSONDiff != nil {
		t.Errorf("baseline = %+v, want Changed=false JSONDiff=nil", r1)
	}
	wf.set(`{"title":"Alpha Report","summary":"The quarterly sales rose by nineteen percent across all regions in the latest fiscal period."}`)
	r2, err := scrape.CheckForChange(t.Context(), deps, rawURL, scrape.Options{Render: "static"})
	if err != nil {
		t.Fatalf("change: %v", err)
	}
	if !r2.Changed || r2.JSONDiff != nil {
		t.Errorf("unfiltered watch must keep DiffWords path (JSONDiff=nil): %+v", r2)
	}
	if !strings.Contains(r2.Diff, "nineteen") {
		t.Errorf("unfiltered word diff = %q, want 'nineteen'", r2.Diff)
	}
}
