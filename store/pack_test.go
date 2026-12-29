package store_test

import (
	"testing"

	"github.com/motherlodelab/magpie/store"
)

func TestExportSelectors_FiltersAndMetadata(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	seed := []store.SelectorEntry{
		{
			Domain:        "a.example",
			SchemaHash:    "h1",
			FieldsJSON:    `{"domain":"a.example","schema_hash":"h1","engine_version":3,"fields":{"title":{"type":"css","expr":"h1"}}}`,
			SamplesUsed:   3,
			EngineVersion: 3,
			SynthesizedAt: "2026-12-01T00:00:00Z",
		},
		{
			Domain:        "a.example",
			SchemaHash:    "h2",
			FieldsJSON:    `{"domain":"a.example","schema_hash":"h2","engine_version":2,"fields":{"price":{"type":"css","expr":".price"}}}`,
			SamplesUsed:   5,
			EngineVersion: 2,
			SynthesizedAt: "2026-12-02T00:00:00Z",
		},
		{
			Domain:        "b.example",
			SchemaHash:    "h1",
			FieldsJSON:    `{"domain":"b.example","schema_hash":"h1","engine_version":1,"fields":{"name":{"type":"css","expr":"h2"}}}`,
			SamplesUsed:   2,
			EngineVersion: 1,
			SynthesizedAt: "2026-12-03T00:00:00Z",
		},
	}
	rep, err := db.ImportSelectors(seed, store.ConflictSkip, false)
	if err != nil {
		t.Fatalf("ImportSelectors: %v", err)
	}
	if rep.Imported != 3 || rep.Skipped != 0 || rep.Overwritten != 0 {
		t.Fatalf("seed report = %+v, want {3 0 0}", rep)
	}

	all, err := db.ExportSelectors("", "")
	if err != nil {
		t.Fatalf("ExportSelectors(all): %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("ExportSelectors(all) = %d rows, want 3", len(all))
	}
	if all[0].Domain != "a.example" || all[0].SchemaHash != "h1" || all[0].EngineVersion != 3 || all[0].SamplesUsed != 3 || all[0].SynthesizedAt != "2026-12-01T00:00:00Z" {
		t.Errorf("row 0 metadata mismatch: %+v", all[0])
	}

	byDomain, err := db.ExportSelectors("a.example", "")
	if err != nil {
		t.Fatalf("ExportSelectors(domain): %v", err)
	}
	if len(byDomain) != 2 {
		t.Errorf("ExportSelectors(a.example) = %d, want 2", len(byDomain))
	}

	byHash, err := db.ExportSelectors("", "h1")
	if err != nil {
		t.Fatalf("ExportSelectors(hash): %v", err)
	}
	if len(byHash) != 2 {
		t.Errorf("ExportSelectors(h1) = %d, want 2", len(byHash))
	}

	exact, err := db.ExportSelectors("b.example", "h1")
	if err != nil {
		t.Fatalf("ExportSelectors(exact): %v", err)
	}
	if len(exact) != 1 || exact[0].Domain != "b.example" || exact[0].EngineVersion != 1 {
		t.Errorf("ExportSelectors(exact) = %+v, want b.example/h1 v1", exact)
	}
}

func TestImportSelectors_ConflictPoliciesAndDryRun(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	orig := store.SelectorEntry{
		Domain:        "shop.example",
		SchemaHash:    "h1",
		FieldsJSON:    `{"fields":{"title":{"type":"css","expr":"h1.orig"}}}`,
		SamplesUsed:   3,
		EngineVersion: 2,
		SynthesizedAt: "2026-01-01T00:00:00Z",
	}
	if _, err := db.ImportSelectors([]store.SelectorEntry{orig}, store.ConflictSkip, false); err != nil {
		t.Fatalf("seed: %v", err)
	}

	batch := []store.SelectorEntry{
		{
			Domain:        "shop.example",
			SchemaHash:    "h1",
			FieldsJSON:    `{"fields":{"title":{"type":"css","expr":"h1.updated"}}}`,
			SamplesUsed:   4,
			EngineVersion: 3,
			SynthesizedAt: "2026-12-29T00:00:00Z",
		},
		{
			Domain:        "new.example",
			SchemaHash:    "h2",
			FieldsJSON:    `{"fields":{"title":{"type":"css","expr":"h1.new"}}}`,
			SamplesUsed:   3,
			EngineVersion: 3,
			SynthesizedAt: "2026-12-29T00:00:00Z",
		},
	}

	// Dry-run with skip: reports accurately and writes 0 rows.
	drySkip, err := db.ImportSelectors(batch, store.ConflictSkip, true)
	if err != nil {
		t.Fatalf("dry-run skip: %v", err)
	}
	if drySkip.Imported != 1 || drySkip.Skipped != 1 || drySkip.Overwritten != 0 {
		t.Errorf("drySkip = %+v, want {1 1 0}", drySkip)
	}
	if n, _ := db.TableCount("selector_cache"); n != 1 { //nolint:errcheck // test assertion
		t.Errorf("after dry-run skip, table count = %d, want 1", n)
	}

	// Dry-run with overwrite: reports accurately and leaves existing untouched.
	dryOver, err := db.ImportSelectors(batch, store.ConflictOverwrite, true)
	if err != nil {
		t.Fatalf("dry-run overwrite: %v", err)
	}
	if dryOver.Imported != 1 || dryOver.Skipped != 0 || dryOver.Overwritten != 1 {
		t.Errorf("dryOver = %+v, want {1 0 1}", dryOver)
	}
	gotOrig, ok, err := db.GetSelectors("shop.example", "h1")
	if err != nil || !ok || gotOrig != orig.FieldsJSON {
		t.Errorf("dry-run overwrite modified existing row: ok=%v got=%q err=%v", ok, gotOrig, err)
	}

	// Real skip: adds new.example, keeps shop.example untouched.
	repSkip, err := db.ImportSelectors(batch, store.ConflictSkip, false)
	if err != nil {
		t.Fatalf("import skip: %v", err)
	}
	if repSkip.Imported != 1 || repSkip.Skipped != 1 || repSkip.Overwritten != 0 {
		t.Errorf("repSkip = %+v, want {1 1 0}", repSkip)
	}
	gotAfterSkip, _, _ := db.GetSelectors("shop.example", "h1") //nolint:errcheck // test assertion
	if gotAfterSkip != orig.FieldsJSON {
		t.Errorf("skip policy overwrote existing row: got %q", gotAfterSkip)
	}

	// Real overwrite: updates shop.example, overwrites new.example too.
	repOver, err := db.ImportSelectors(batch, store.ConflictOverwrite, false)
	if err != nil {
		t.Fatalf("import overwrite: %v", err)
	}
	if repOver.Imported != 0 || repOver.Skipped != 0 || repOver.Overwritten != 2 {
		t.Errorf("repOver = %+v, want {0 0 2}", repOver)
	}
	gotAfterOver, _, _ := db.GetSelectors("shop.example", "h1") //nolint:errcheck // test assertion
	if gotAfterOver != batch[0].FieldsJSON {
		t.Errorf("overwrite policy did not update row: got %q, want %q", gotAfterOver, batch[0].FieldsJSON)
	}
}

func TestImportSelectors_AtomicRollbackOnError(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	// Invalid conflict policy rejects without writes.
	if _, err := db.ImportSelectors([]store.SelectorEntry{
		{Domain: "a.example", SchemaHash: "h1", FieldsJSON: `{}`, EngineVersion: 3},
	}, "merge", false); err == nil {
		t.Error("expected error for invalid conflict policy")
	}
	if n, _ := db.TableCount("selector_cache"); n != 0 { //nolint:errcheck // test assertion
		t.Errorf("table count after bad policy = %d, want 0", n)
	}

	// Valid entry followed by invalid entry (empty domain) writes 0 rows.
	if _, err := db.ImportSelectors([]store.SelectorEntry{
		{Domain: "a.example", SchemaHash: "h1", FieldsJSON: `{}`, EngineVersion: 3},
		{Domain: "", SchemaHash: "h2", FieldsJSON: `{}`, EngineVersion: 3},
	}, store.ConflictSkip, false); err == nil {
		t.Error("expected error for entry with empty domain")
	}
	if n, _ := db.TableCount("selector_cache"); n != 0 { //nolint:errcheck // test assertion
		t.Errorf("table count after partial invalid batch = %d, want 0", n)
	}
}
