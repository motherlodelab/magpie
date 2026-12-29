package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/crawl"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

type healFakeExtractor struct {
	mu      sync.Mutex
	calls   int
	extract func(call int, in extract.ExtractInput) (map[string]any, error)
}

func (f *healFakeExtractor) Name() string { return "fake" }

func (f *healFakeExtractor) Extract(ctx context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	if err := ctx.Err(); err != nil {
		return extract.ExtractResult{}, err
	}
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.mu.Unlock()
	rec, err := f.extract(n, in)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{Record: rec, Raw: raw, Provider: "openai", Model: "gpt-4o-mini", Attempts: 1}, nil
}

func (f *healFakeExtractor) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func openHealDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "heal.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck // test cleanup
	return db
}

func healPriceSchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(`{
		"type":"object",
		"properties":{"name":{"type":"string"},"price":{"type":"number"}},
		"required":["name","price"]
	}`))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	return sch
}

func healTwoPageSite(t *testing.T) (srvURL, host string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		links := ""
		if r.URL.Path == "/seed" {
			links = `<a href="/second">x</a>`
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><h1>Widget</h1><span class="price">12.99</span>` + links + `</body></html>`)) //nolint:errcheck // httptest local
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, strings.TrimPrefix(srv.URL, "http://")
}

func TestHeal_TwoSamples(t *testing.T) {
	db := openHealDB(t)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	srvURL, host := healTwoPageSite(t)
	sch := healPriceSchema(t)
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			return map[string]any{"name": "Widget", "price": 12.99}, nil
		},
	}
	sf, err := fetch.NewStaticFetcher()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sf.Close() }() //nolint:errcheck // test cleanup

	res, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srvURL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    sch,
		Extractor: fx,
		Fetcher:   sf,
	})
	if err != nil {
		t.Fatalf("Heal: %v", err)
	}
	if res.Samples != 2 {
		t.Errorf("Samples = %d, want 2", res.Samples)
	}
	if res.Fields == 0 {
		t.Error("Fields = 0, want > 0")
	}
	entries, err := db.ListSelectors(host)
	if err != nil {
		t.Fatalf("ListSelectors: %v", err)
	}
	wantHash := selector.SchemaHash(sch)
	found := false
	for _, e := range entries {
		if e.SchemaHash == wantHash {
			found = true
		}
	}
	if !found {
		t.Errorf("PutSelectors did not persist hash %s for %s (got %d entries)", wantHash, host, len(entries))
	}
}

func TestHeal_TooFew_IsErrHealTooFew(t *testing.T) {
	db := openHealDB(t)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><h1>Widget</h1><span class="price">12.99</span></body></html>`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			return map[string]any{"name": "Widget", "price": 12.99}, nil
		},
	}
	_, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srv.URL + "/only",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    healPriceSchema(t),
		Extractor: fx,
	})
	if err == nil {
		t.Fatal("Heal with 1 sample returned nil error")
	}
	if !errors.Is(err, ErrHealTooFew) {
		t.Errorf("err = %v, want errors.Is(_, ErrHealTooFew)", err)
	}
	if !strings.Contains(err.Error(), "only 1 usable sample(s)") {
		t.Errorf("err = %q, want 'only 1 usable sample(s)'", err.Error())
	}
	if code := ExitCode(err); code != 3 {
		t.Errorf("ExitCode(err) = %d, want 3", code)
	}
}

func TestHeal_CostCeiling(t *testing.T) {
	db := openHealDB(t)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	srvURL, host := healTwoPageSite(t)
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			// Record spend matching the ceiling on the first extract so the
			// second page's pre-call CheckCostCeiling trips before extract #2.
			if err := db.LogLLMCall(runID, store.LLMCall{
				Provider:         "openai",
				Model:            "gpt-4o-mini",
				Purpose:          "synth",
				PromptTokens:     100,
				CompletionTokens: 50,
				USDEstimate:      0.0001,
			}); err != nil {
				return nil, err
			}
			return map[string]any{"name": "Widget", "price": 12.99}, nil
		},
	}
	_, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srvURL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    healPriceSchema(t),
		Extractor: fx,
		MaxCost:   0.0001,
	})
	if err == nil {
		t.Fatal("expected cost ceiling error")
	}
	if !errors.Is(err, crawl.ErrCostCeiling) {
		t.Errorf("err = %v, want crawl.ErrCostCeiling", err)
	}
	if code := ExitCode(err); code != 6 {
		t.Errorf("ExitCode(err) = %d, want 6", code)
	}
	if got := fx.total(); got != 1 {
		t.Errorf("extractor calls = %d, want 1 (stopped before second extract)", got)
	}
}

// TestHeal_ListRetention verifies the heal sample-retention rule (moved from
// cli/cache_list_test.go) and end-to-end list-schema healing: empty items are
// discarded, non-empty samples are retained, and HealResult.Fields counts item fields.
func TestHeal_ListRetention(t *testing.T) {
	rawSchema, err := os.ReadFile("../testdata/selector/catalog-schema.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sch, err := extract.ParseSchema(rawSchema)
	if err != nil {
		t.Fatal(err)
	}

	// Unit check on healRetains (the D8 rule).
	full := map[string]any{"items": make([]any, 24)}
	for i := range full["items"].([]any) { //nolint:forcetypeassert // fixture shape
		full["items"].([]any)[i] = map[string]any{"title": "t", "url": "u"} //nolint:forcetypeassert // fixture shape
	}
	if !healRetains(full, sch) {
		t.Error("a 24-item record with required satisfied was not retained")
	}
	if healRetains(map[string]any{"items": []any{}}, sch) {
		t.Error("an empty-items record was retained")
	}
	if healRetains(map[string]any{}, sch) {
		t.Error("a record without the list property was retained")
	}
	scalar, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !healRetains(map[string]any{"title": "x"}, scalar) || healRetains(map[string]any{}, scalar) {
		t.Error("scalar retention should follow required only")
	}

	catalogBytes, err := os.ReadFile("../testdata/selector/catalog-A.html")
	if err != nil {
		t.Fatal(err)
	}
	catalogHTML := string(catalogBytes)
	items := make([]any, 0, 24)
	for i := 1; i <= 24; i++ {
		p, _ := strconv.ParseFloat(fmt.Sprintf("%.2f", float64(i)+19.99), 64) //nolint:errcheck // fixture: "%.2f" always parses
		items = append(items, map[string]any{"title": "Widget " + strconv.Itoa(i), "url": "/products/widget-" + strconv.Itoa(i), "price": p})
	}
	truth := map[string]any{"items": items}

	// End-to-end list-schema Heal: catalog-A.html links first to /home and /cart.
	// /home returns empty items (discarded), /cart returns the full catalog (retained).
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(catalogHTML)) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/home", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><h1>Empty</h1><p>No items listed on this page today.</p></body></html>`)) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/cart", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(catalogHTML)) //nolint:errcheck // httptest local
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	db := openHealDB(t)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	fx := &healFakeExtractor{
		extract: func(call int, _ extract.ExtractInput) (map[string]any, error) {
			if call == 2 { // /home
				return map[string]any{"items": []any{}}, nil
			}
			return truth, nil
		},
	}
	res, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srv.URL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    sch,
		Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Heal(list): %v", err)
	}
	if fx.total() != 3 {
		t.Errorf("extractor calls = %d, want 3 (/seed, /home, /cart)", fx.total())
	}
	if res.Samples != 2 {
		t.Errorf("Samples = %d, want 2 (empty-items page discarded)", res.Samples)
	}
	if res.Fields == 0 {
		t.Errorf("Fields = %d, want > 0 (must count doc.Item.Fields)", res.Fields)
	}
}

func TestHeal_NilFetcherUsesStatic(t *testing.T) {
	db := openHealDB(t)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	srvURL, host := healTwoPageSite(t)
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			return map[string]any{"name": "Widget", "price": 12.99}, nil
		},
	}
	res, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srvURL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    healPriceSchema(t),
		Extractor: fx,
		Fetcher:   nil, // explicitly nil: must fall back to fetch.NewStaticFetcher()
	})
	if err != nil {
		t.Fatalf("Heal(nil Fetcher): %v", err)
	}
	if res.Samples != 2 || res.Fields == 0 {
		t.Errorf("HealResult = %+v, want Samples=2 and Fields>0", res)
	}
}

func TestHeal_ExtractorCostCeilingAborts(t *testing.T) {
	db := openHealDB(t)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	srvURL, host := healTwoPageSite(t)
	budgetErr := fmt.Errorf("monthly budget $5.00 reached: %w", crawl.ErrCostCeiling)
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			return nil, budgetErr
		},
	}
	_, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srvURL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    healPriceSchema(t),
		Extractor: fx,
	})
	if err == nil {
		t.Fatal("expected wrapped crawl.ErrCostCeiling error")
	}
	if !errors.Is(err, crawl.ErrCostCeiling) {
		t.Errorf("err = %v, want crawl.ErrCostCeiling (must not be swallowed into ErrHealTooFew)", err)
	}
	if !strings.Contains(err.Error(), "monthly budget $5.00 reached") {
		t.Errorf("err = %q, want original budget wording preserved", err.Error())
	}
	if code := ExitCode(err); code != 6 {
		t.Errorf("ExitCode(err) = %d, want 6", code)
	}
	if got := fx.total(); got != 1 {
		t.Errorf("extractor calls = %d, want 1 (aborted on first budget refusal)", got)
	}
}

func TestHeal_ContextCanceledReturnsCtxErr(t *testing.T) {
	db := openHealDB(t)
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	srvURL, host := healTwoPageSite(t)
	ctx, cancel := context.WithCancel(t.Context())
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			cancel()
			return nil, context.Canceled
		},
	}
	_, err := Heal(ctx, db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srvURL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    healPriceSchema(t),
		Extractor: fx,
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled (must not misreport as ErrHealTooFew)", err)
	}
	if errors.Is(err, ErrHealTooFew) {
		t.Error("canceled Heal must not wrap ErrHealTooFew")
	}
}

type nilRespFetcher struct{}

func (nilRespFetcher) Fetch(context.Context, fetch.FetchRequest) (*fetch.FetchResponse, error) {
	return nil, nil
}
func (nilRespFetcher) CanHandle(fetch.FetchRequest) bool { return true }
func (nilRespFetcher) Close() error                      { return nil }

func TestHeal_BoundaryValidation(t *testing.T) {
	db := openHealDB(t)
	sch := healPriceSchema(t)
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			return map[string]any{"name": "x", "price": 1.0}, nil
		},
	}
	cases := []struct {
		name string
		db   *store.DB
		opts HealOptions
	}{
		{"nil db", nil, HealOptions{Domain: "a.test", SeedURL: "https://a.test", Schema: sch, Extractor: fx}},
		{"blank domain", db, HealOptions{Domain: "  ", SeedURL: "https://a.test", Schema: sch, Extractor: fx}},
		{"blank seed", db, HealOptions{Domain: "a.test", SeedURL: "", Schema: sch, Extractor: fx}},
		{"nil schema", db, HealOptions{Domain: "a.test", SeedURL: "https://a.test", Schema: nil, Extractor: fx}},
		{"nil extractor", db, HealOptions{Domain: "a.test", SeedURL: "https://a.test", Schema: sch, Extractor: nil}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Heal(t.Context(), tc.db, "run-1", tc.opts); err == nil {
				t.Fatalf("Heal(%s) = nil, want error", tc.name)
			}
		})
	}
	// Custom fetcher returning (nil, nil) must not panic.
	_, err := Heal(t.Context(), db, "run-2", HealOptions{
		Domain:    "a.test",
		SeedURL:   "https://a.test",
		Schema:    sch,
		Extractor: fx,
		Fetcher:   nilRespFetcher{},
	})
	if !errors.Is(err, ErrHealTooFew) {
		t.Errorf("nil response fetcher err = %v, want ErrHealTooFew (no panic)", err)
	}
}

func TestScrapeHeal_DeterministicZeroLLM(t *testing.T) {
	db := openHealDB(t)
	sch, err := extract.ParseSchema([]byte(`$schema: "https://json-schema.org/draft/2020-12/schema"
type: object
additionalProperties: false
required: [price, title]
properties:
  price:
    type: number
    x-magpie: { coerce: "eur_decimal" }
  title:
    type: string
    x-magpie: { trim: true }
  ean:
    type: string
`))
	if err != nil {
		t.Fatal(err)
	}
	prodA, err := os.ReadFile("../testdata/selector/product-A.html")
	if err != nil {
		t.Fatal(err)
	}
	prodB, err := os.ReadFile("../testdata/selector/product-B.html")
	if err != nil {
		t.Fatal(err)
	}
	truth := map[string]any{
		"title": "Widget",
		"price": 12.99,
		"ean":   "4001234567890",
	}
	// Pre-seed cache.db with product-A SelectorDoc (containing ElementFPs).
	baseDoc, err := selector.Synthesize(t.Context(), []selector.SynthSample{
		{URL: "http://ex.test/p1", HTML: string(prodA), Truth: truth},
		{URL: "http://ex.test/p2", HTML: string(prodA), Truth: truth},
	}, sch, nil, nil)
	if err != nil {
		t.Fatalf("Synthesize(product-A): %v", err)
	}
	rawBase, err := json.Marshal(baseDoc)
	if err != nil {
		t.Fatal(err)
	}

	// Serve product-B (renamed price class) with a link from /seed to /second.
	bWithLink := strings.Replace(string(prodB), "</body>", `<a href="/second">next</a></body>`, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(bWithLink)) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/second", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(prodB) //nolint:errcheck // httptest local
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	if err := db.PutSelectors(host, selector.SchemaHash(sch), string(rawBase), baseDoc.SamplesUsed); err != nil {
		t.Fatal(err)
	}

	var llmCalls atomic.Int32
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			llmCalls.Add(1)
			return truth, nil
		},
	}

	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	res, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srv.URL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    sch,
		Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Heal(deterministic): %v", err)
	}
	if res.Method != "deterministic" {
		t.Errorf("Method = %q, want deterministic", res.Method)
	}
	if got := llmCalls.Load(); got != 0 {
		t.Errorf("llmCalls = %d, want 0", got)
	}

	// Vacuity guard: verify the healed selector actually extracts product-B values.
	rawHealed, ok, err := db.GetSelectors(host, selector.SchemaHash(sch))
	if err != nil || !ok {
		t.Fatalf("GetSelectors after heal: ok=%v err=%v", ok, err)
	}
	var healedDoc selector.SelectorDoc
	if err := json.Unmarshal([]byte(rawHealed), &healedDoc); err != nil {
		t.Fatal(err)
	}
	rec, missing := selector.NewApplier(healedDoc, sch).Apply(string(prodB), nil)
	if len(missing) > 0 {
		t.Fatalf("Apply healed selectors on product-B missing fields: %v (rec=%v)", missing, rec)
	}
	if rec["price"] != 12.99 || rec["title"] != "Widget" {
		t.Errorf("healed extraction = %v, want price=12.99 title=Widget", rec)
	}

	// Also verify o.Extractor == nil succeeds on deterministic heal!
	if err := db.PutSelectors(host, selector.SchemaHash(sch), string(rawBase), baseDoc.SamplesUsed); err != nil {
		t.Fatal(err)
	}
	resNil, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:  host,
		SeedURL: srv.URL + "/seed",
		Schema:  sch,
	})
	if err != nil || resNil.Method != "deterministic" {
		t.Errorf("Heal(nil Extractor, deterministic) = (%+v, %v), want deterministic nil err", resNil, err)
	}
}

func TestScrapeHeal_FallsBackToLLMBelowThreshold(t *testing.T) {
	db := openHealDB(t)
	sch := healPriceSchema(t)

	// Pre-seed cache.db with a doc whose structure is completely different from the redesigned page.
	oldHTML := `<html><body><section class="legacy"><header><h1>Old</h1></header><div class="tag"><span id="old-price">9.99</span></div></section></body></html>`
	baseDoc, err := selector.Synthesize(t.Context(), []selector.SynthSample{
		{URL: "http://ex.test/1", HTML: oldHTML, Truth: map[string]any{"name": "Old", "price": 9.99}},
		{URL: "http://ex.test/2", HTML: oldHTML, Truth: map[string]any{"name": "Old", "price": 9.99}},
	}, sch, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rawBase, err := json.Marshal(baseDoc)
	if err != nil {
		t.Fatal(err)
	}

	var fetchCounts sync.Map
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		v, _ := fetchCounts.LoadOrStore(r.URL.Path, &atomic.Int32{})
		v.(*atomic.Int32).Add(1) //nolint:forcetypeassert // test counter
		links := ""
		if r.URL.Path == "/seed" {
			links = `<a href="/second">x</a>`
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p class="new-title">Redesigned Widget</p><em data-cost="49.50">49.50</em></article>` + links + `</body></html>`)) //nolint:errcheck // httptest local
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	if err := db.PutSelectors(host, selector.SchemaHash(sch), string(rawBase), baseDoc.SamplesUsed); err != nil {
		t.Fatal(err)
	}

	var llmCalls atomic.Int32
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			llmCalls.Add(1)
			return map[string]any{"name": "Redesigned Widget", "price": 49.50}, nil
		},
	}

	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	res, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srv.URL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    sch,
		Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Heal(fallback LLM): %v", err)
	}
	if res.Method != "llm" {
		t.Errorf("Method = %q, want llm", res.Method)
	}
	if got := llmCalls.Load(); got < 2 {
		t.Errorf("llmCalls = %d, want >= 2", got)
	}
	// Verify no URL was fetched twice.
	fetchCounts.Range(func(k, v any) bool {
		if c := v.(*atomic.Int32).Load(); c != 1 { //nolint:forcetypeassert // test counter
			t.Errorf("path %v fetched %d times, want 1", k, c)
		}
		return true
	})

	// Also verify below-threshold decline with nil Extractor wraps ErrHealNoExtractor (exit 7).
	if err := db.PutSelectors(host, selector.SchemaHash(sch), string(rawBase), baseDoc.SamplesUsed); err != nil {
		t.Fatal(err)
	}
	_, err = Heal(t.Context(), db, runID, HealOptions{
		Domain:  host,
		SeedURL: srv.URL + "/seed",
		Schema:  sch,
	})
	if !errors.Is(err, ErrHealNoExtractor) {
		t.Errorf("nil Extractor after decline err = %v, want ErrHealNoExtractor", err)
	}
	if code := ExitCode(err); code != 7 {
		t.Errorf("ExitCode(ErrHealNoExtractor) = %d, want 7", code)
	}
}

func TestScrapeHeal_NoPriorDocUsesLLM(t *testing.T) {
	db := openHealDB(t)
	sch := healPriceSchema(t)

	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		links := ""
		if r.URL.Path == "/seed" {
			links = `<a href="/second">x</a>`
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><h1>Widget</h1><span class="price">12.99</span>` + links + `</body></html>`)) //nolint:errcheck // httptest local
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	// Empty cache DB with nil Extractor fails pre-I/O (0 fetches).
	_, err := Heal(t.Context(), db, "run-no-prior", HealOptions{
		Domain:  host,
		SeedURL: srv.URL + "/seed",
		Schema:  sch,
	})
	if !errors.Is(err, ErrHealNoExtractor) {
		t.Errorf("empty cache + nil Extractor err = %v, want ErrHealNoExtractor", err)
	}
	if got := fetches.Load(); got != 0 {
		t.Errorf("fetches = %d, want 0 (pre-I/O check)", got)
	}

	// Empty cache DB with Extractor uses LLM path and succeeds.
	fx := &healFakeExtractor{
		extract: func(_ int, _ extract.ExtractInput) (map[string]any, error) {
			return map[string]any{"name": "Widget", "price": 12.99}, nil
		},
	}
	runID := store.NewRunID()
	if err := db.BeginRun(runID, "cache-heal"); err != nil {
		t.Fatal(err)
	}
	res, err := Heal(t.Context(), db, runID, HealOptions{
		Domain:    host,
		SeedURL:   srv.URL + "/seed",
		Provider:  "openai",
		Model:     "gpt-4o-mini",
		Schema:    sch,
		Extractor: fx,
	})
	if err != nil {
		t.Fatalf("Heal(no prior doc): %v", err)
	}
	if res.Method != "llm" {
		t.Errorf("Method = %q, want llm", res.Method)
	}
}
