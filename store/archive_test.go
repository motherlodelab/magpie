package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/store"
)

func TestArchive_RoundTrip(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	// Empty store returns empty slice, no error.
	empty, err := db.SearchArchive("price drop", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive empty: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty store hits = %d, want 0", len(empty))
	}

	// 3 snapshots (2 matching "price drop", 1 unrelated; one with Café for diacritics).
	if _, err := db.PutSnapshot("https://shop.example/a", "h1", "# Widget A\n\nBig price drop on the Café espresso machine today.", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordSnapshot("https://shop.example/b", "# Widget B\n\nAnother price drop announced for autumn models."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutSnapshot("https://blog.example/c", "h3", "# Weather\n\nSunny skies expected all week.", false); err != nil {
		t.Fatal(err)
	}

	// 2 runs × 3 records.
	if err := db.BeginRun("run-1", "crawl"); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []string{
		`{"ProductName":"Alpha","Price":"10"}`,
		`{"ProductName":"Beta","Price":"20"}`,
		`{"ProductName":"Gamma","Price":"30"}`,
	} {
		if err := db.InsertRecord("run-1", "https://shop.example/list", rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.BeginRun("run-2", "crawl"); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []string{
		`{"Name":"Delta","Category":"tools"}`,
		`{"Name":"Epsilon","Category":"tools"}`,
		`{"Name":"Zeta","Category":"tools"}`,
	} {
		if err := db.InsertRecord("run-2", "https://tools.example/list", rec); err != nil {
			t.Fatal(err)
		}
	}

	// 1 research report matching "price drop".
	if err := db.BeginRun("res-1", "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{
		RunID:    "res-1",
		Question: "Did espresso prices fall?",
		Plan:     "{}",
		Options:  "{}",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun("res-1", "done", "# Report\n\nEvidence confirms a clear price drop across espresso machines."); err != nil {
		t.Fatal(err)
	}

	// Search "price drop" → 2 snapshots + 1 report, each with snippet containing both terms.
	hits, err := db.SearchArchive("price drop", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive(price drop): %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d (%+v), want 3 (2 snapshots + 1 report)", len(hits), hits)
	}
	kinds := map[string]int{}
	for i, h := range hits {
		kinds[h.Kind]++
		lower := strings.ToLower(h.Snippet)
		if !strings.Contains(lower, "price") || !strings.Contains(lower, "drop") {
			t.Errorf("hit[%d] snippet %q missing 'price' and 'drop'", i, h.Snippet)
		}
		if i > 0 && h.Rank < hits[i-1].Rank {
			t.Errorf("hits not ordered by bm25: hit[%d].Rank=%v < hit[%d].Rank=%v", i, h.Rank, i-1, hits[i-1].Rank)
		}
	}
	if kinds["snapshot"] != 2 || kinds["report"] != 1 {
		t.Errorf("kinds = %v, want 2 snapshots + 1 report", kinds)
	}

	// Diacritics folding: "cafe" matches "Café".
	diacHits, err := db.SearchArchive("cafe", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive(cafe): %v", err)
	}
	if len(diacHits) != 1 || diacHits[0].URL != "https://shop.example/a" {
		t.Fatalf("diacritics hits = %+v, want shop.example/a", diacHits)
	}

	// Custom highlight markers for caller-side snippet rendering.
	marked, err := db.SearchArchive("espresso", store.ArchiveQuery{
		MarkStart: "<mark>",
		MarkEnd:   "</mark>",
	})
	if err != nil {
		t.Fatalf("SearchArchive(marked): %v", err)
	}
	if len(marked) == 0 || !strings.Contains(marked[0].Snippet, "<mark>espresso</mark>") {
		t.Errorf("marked snippet = %+v, want <mark>espresso</mark>", marked)
	}

	// Lowercased JSON key search on records.
	recHits, err := db.SearchArchive("productname alpha", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive(productname alpha): %v", err)
	}
	if len(recHits) != 1 || recHits[0].Kind != "record" || recHits[0].RunID != "run-1" {
		t.Fatalf("record key hit = %+v, want run-1 record", recHits)
	}
}

func TestArchive_ListRecordsSameURLNoCollision(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	if err := db.BeginRun("list-run", "crawl"); err != nil {
		t.Fatal(err)
	}
	// 3 F-10 list records sharing the exact same (run_id, url, ts) must never collide.
	for _, rec := range []string{
		`{"sku":"sku-1","item":"ceramic mug"}`,
		`{"sku":"sku-2","item":"ceramic mug"}`,
		`{"sku":"sku-3","item":"ceramic mug"}`,
	} {
		if err := db.InsertRecord("list-run", "https://store.example/catalog", rec); err != nil {
			t.Fatalf("InsertRecord: %v", err)
		}
	}

	hits, err := db.SearchArchive("ceramic mug", store.ArchiveQuery{Kind: "record", RunID: "list-run"})
	if err != nil {
		t.Fatalf("SearchArchive: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d (%+v), want 3 distinct list records", len(hits), hits)
	}
	seenAID := map[int64]bool{}
	for _, h := range hits {
		if seenAID[h.AID] {
			t.Errorf("duplicate AID %d", h.AID)
		}
		seenAID[h.AID] = true
	}
}

func TestArchive_KindAndRunFilters(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	if err := db.BeginRun("r1", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRun("r2", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRun("res-1", "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{RunID: "res-1", Question: "Widgets", Plan: "{}", Options: "{}"}); err != nil {
		t.Fatal(err)
	}

	for _, rec := range []string{`{"name":"widget 1"}`, `{"name":"widget 2"}`, `{"name":"widget 3"}`} {
		if err := db.InsertRecord("r1", "https://ex.test/p", rec); err != nil {
			t.Fatal(err)
		}
	}
	for _, rec := range []string{`{"name":"widget 4"}`, `{"name":"widget 5"}`} {
		if err := db.InsertRecord("r2", "https://ex.test/p", rec); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RecordRunSnapshot("res-1", "https://ex.test/doc", "# Widget Spec\n\nWidget details here."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordSnapshot("https://ex.test/other", "# Other\n\nUnlinked widget snapshot."); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun("res-1", "done", "Final widget summary."); err != nil {
		t.Fatal(err)
	}

	// Kind: "record" + RunID: "r1" → exactly r1's 3 records.
	r1Hits, err := db.SearchArchive("widget", store.ArchiveQuery{Kind: "record", RunID: "r1"})
	if err != nil {
		t.Fatalf("SearchArchive(r1 records): %v", err)
	}
	if len(r1Hits) != 3 {
		t.Fatalf("r1 record hits = %d, want 3", len(r1Hits))
	}
	for _, h := range r1Hits {
		if h.Kind != "record" || h.RunID != "r1" {
			t.Errorf("unexpected hit: %+v", h)
		}
	}

	// RunID: "res-1" with Kind: "snapshot" → linked snapshot via run_snapshots join (not unlinked snapshot).
	snapHits, err := db.SearchArchive("widget", store.ArchiveQuery{Kind: "snapshot", RunID: "res-1"})
	if err != nil {
		t.Fatalf("SearchArchive(res-1 snapshots): %v", err)
	}
	if len(snapHits) != 1 || snapHits[0].URL != "https://ex.test/doc" {
		t.Fatalf("res-1 snapshot hits = %+v, want only https://ex.test/doc", snapHits)
	}

	// RunID: "res-1" with empty Kind → linked snapshot + report.
	allResHits, err := db.SearchArchive("widget", store.ArchiveQuery{RunID: "res-1"})
	if err != nil {
		t.Fatalf("SearchArchive(res-1 all): %v", err)
	}
	if len(allResHits) != 2 {
		t.Fatalf("res-1 all hits = %d (%+v), want 2 (1 snapshot + 1 report)", len(allResHits), allResHits)
	}

	// Limit and Offset.
	paged, err := db.SearchArchive("widget", store.ArchiveQuery{Kind: "record", RunID: "r1", Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("SearchArchive(paged): %v", err)
	}
	if len(paged) != 2 {
		t.Fatalf("paged hits = %d, want 2", len(paged))
	}
}

func TestArchive_Sanitiser(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	docs := []struct {
		url  string
		body string
	}{
		{"https://s.test/or", "Contains literal a OR b sequence."},
		{"https://s.test/only-a", "Contains only a without the second letter."},
		{"https://s.test/near", "The word NEAR appears literally here."},
		{"https://s.test/star", "Literal x* marker in text."},
		{"https://s.test/star-long", "Contains xyz only."},
		{"https://s.test/minus", "Literal -y flag in notes."},
		{"https://s.test/paren", "Grouped (a) expression in prose."},
	}
	for _, d := range docs {
		if _, err := db.RecordSnapshot(d.url, d.body); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name    string
		query   string
		wantURL string
	}{
		{"quoted OR", `"a OR b"`, "https://s.test/or"},
		{"bare OR", `a OR b`, "https://s.test/or"},
		{"NEAR", `NEAR`, "https://s.test/near"},
		{"wildcard star", `x*`, "https://s.test/star"},
		{"leading minus", `-y`, "https://s.test/minus"},
		{"parens", `(a)`, "https://s.test/paren"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := db.SearchArchive(tc.query, store.ArchiveQuery{})
			if err != nil {
				t.Fatalf("SearchArchive(%q) error = %v, want literal match without error", tc.query, err)
			}
			found := false
			for _, h := range hits {
				if h.URL == tc.wantURL {
					found = true
				}
			}
			if !found {
				t.Errorf("SearchArchive(%q) hits = %+v, want %s", tc.query, hits, tc.wantURL)
			}
		})
	}

	// Verify "x*" did NOT act as a prefix wildcard matching "xyz".
	starHits, err := db.SearchArchive("x*", store.ArchiveQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range starHits {
		if h.URL == "https://s.test/star-long" {
			t.Errorf("x* acted as prefix wildcard and matched %s", h.URL)
		}
	}

	// Verify "a OR b" did NOT act as boolean OR matching "only-a".
	orHits, err := db.SearchArchive(`"a OR b"`, store.ArchiveQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range orHits {
		if h.URL == "https://s.test/only-a" {
			t.Errorf(`"a OR b" acted as boolean OR and matched %s`, h.URL)
		}
	}
}

func TestArchive_DeletionCascades(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	if err := db.BeginRun("forget-me", "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{
		RunID:    "forget-me",
		Question: "Quantum widgets",
		Plan:     "{}",
		Options:  "{}",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordRunSnapshot("forget-me", "https://q.test/page", "# Quantum\n\nUnique xylophone snapshot copy."); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord("forget-me", "https://q.test/rec", `{"note":"unique xylophone record"}`); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun("forget-me", "done", "# Report\n\nUnique xylophone research report."); err != nil {
		t.Fatal(err)
	}
	// Unrelated snapshot that must survive deletion.
	if _, err := db.RecordSnapshot("https://keep.test/page", "# Keep\n\nSurviving watch content."); err != nil {
		t.Fatal(err)
	}

	// Vacuity guard: before deletion, all 3 docs for "xylophone" are found.
	before, err := db.SearchArchive("xylophone", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive before delete: %v", err)
	}
	if len(before) != 3 {
		t.Fatalf("before delete hits = %d (%+v), want 3 (snapshot + record + report)", len(before), before)
	}

	if _, err := db.DeleteResearchRun("forget-me"); err != nil {
		t.Fatalf("DeleteResearchRun: %v", err)
	}

	// After deletion: 0 hits for report, record, and linked snapshot.
	after, err := db.SearchArchive("xylophone", store.ArchiveQuery{})
	if err != nil {
		t.Fatalf("SearchArchive after delete: %v", err)
	}
	if len(after) != 0 {
		t.Fatalf("after delete hits = %d (%+v), want 0", len(after), after)
	}

	// Unrelated snapshot still searchable.
	kept, err := db.SearchArchive("surviving", store.ArchiveQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0].URL != "https://keep.test/page" {
		t.Fatalf("kept hits = %+v, want keep.test/page", kept)
	}

	// Reopening (lazy backfill) must not resurrect deleted docs.
	db2, err := store.Open(db.Path())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() {
		if err := db2.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	reopened, err := db2.SearchArchive("xylophone", store.ArchiveQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened) != 0 {
		t.Fatalf("reopened hits = %d, want 0", len(reopened))
	}

	// DeleteArchiveByURL removes matching snapshot docs without affecting others.
	n, err := db2.DeleteArchiveByURL("snapshot", "https://keep.test/page")
	if err != nil || n != 1 {
		t.Fatalf("DeleteArchiveByURL = %d, %v; want 1, nil", n, err)
	}
	afterURLDel, err := db2.SearchArchive("surviving", store.ArchiveQuery{})
	if err != nil || len(afterURLDel) != 0 {
		t.Fatalf("after DeleteArchiveByURL hits = %+v, %v; want empty", afterURLDel, err)
	}
}

func TestArchive_BackfillIdempotent(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	// Seed source rows directly (simulating a pre-v0.4.0 store).
	if err := db.BeginRun("bf-run", "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw(`INSERT INTO snapshots(url_hash, url, content_hash, markdown, checked_at, changed, source)
		VALUES('h1', 'https://bf.test/1', 'c1', '# Backfill Snap\n\nAlpha backfill text.', '2026-01-01T00:00:00Z', 0, 'watch')`); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw(`INSERT INTO records(run_id, url, record_json, ts)
		VALUES('bf-run', 'https://bf.test/r', '{"ItemName":"Beta backfill"}', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.ExecRaw(`INSERT INTO research_runs(run_id, question, plan, options, status, report, started_at, finished_at)
		VALUES('bf-run', 'Gamma question', '{}', '{}', 'done', 'Gamma backfill report.', '2026-01-01T00:00:00Z', '2026-01-01T00:01:00Z')`); err != nil {
		t.Fatal(err)
	}

	st0, err := db.ArchiveStats()
	if err != nil {
		t.Fatal(err)
	}
	if st0.Indexed != 0 || st0.Pending != 3 {
		t.Fatalf("before backfill stats = %+v, want indexed=0 pending=3", st0)
	}

	n1, err := db.BackfillArchive(context.Background(), 2000)
	if err != nil {
		t.Fatalf("BackfillArchive 1: %v", err)
	}
	if n1 != 3 {
		t.Fatalf("BackfillArchive 1 = %d, want 3", n1)
	}
	st1, err := db.ArchiveStats()
	if err != nil {
		t.Fatal(err)
	}
	if st1.Indexed != 3 || st1.Pending != 0 || st1.DBBytes <= 0 {
		t.Fatalf("after backfill 1 stats = %+v, want indexed=3 pending=0 db_bytes>0", st1)
	}

	// Second call is idempotent: 0 new docs, identical count, no duplicates.
	n2, err := db.BackfillArchive(context.Background(), 2000)
	if err != nil {
		t.Fatalf("BackfillArchive 2: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("BackfillArchive 2 = %d, want 0", n2)
	}
	st2, err := db.ArchiveStats()
	if err != nil {
		t.Fatal(err)
	}
	if st2.Indexed != st1.Indexed || st2.Pending != 0 {
		t.Fatalf("after backfill 2 stats = %+v, want indexed=%d pending=0", st2, st1.Indexed)
	}
	tblCount, err := db.TableCount("archive_docs")
	if err != nil || tblCount != 3 {
		t.Fatalf("archive_docs TableCount = %d (%v), want 3", tblCount, err)
	}

	hits, err := db.SearchArchive("backfill", store.ArchiveQuery{})
	if err != nil || len(hits) != 3 {
		t.Fatalf("SearchArchive(backfill) = %d (%v), want 3", len(hits), err)
	}
}

func TestArchive_EmptyQuery(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	// Vacuity guard: seed a row so we know empty-query error is not just "empty DB".
	if _, err := db.RecordSnapshot("https://e.test/1", "Hello world content."); err != nil {
		t.Fatal(err)
	}
	if hits, err := db.SearchArchive("hello", store.ArchiveQuery{}); err != nil || len(hits) != 1 {
		t.Fatalf("vacuity guard search = %d, %v; want 1", len(hits), err)
	}

	for _, q := range []string{"", "   ", `""`, `"""   """`, "\t\n"} {
		_, err := db.SearchArchive(q, store.ArchiveQuery{})
		if !errors.Is(err, store.ErrEmptyArchiveQuery) {
			t.Errorf("SearchArchive(%q) err = %v, want ErrEmptyArchiveQuery", q, err)
		}
		if err != nil && err.Error() != "store: archive: empty query" {
			t.Errorf("SearchArchive(%q) err text = %q, want %q", q, err.Error(), "store: archive: empty query")
		}
	}
}
