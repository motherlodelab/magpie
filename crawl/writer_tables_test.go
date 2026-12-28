package crawl

import (
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/core"
)

func TestWriter_CorpusTablesOmitEmpty(t *testing.T) {
	t.Parallel()
	w := &writer{corpus: true}

	plain := w.record(core.PageResult{
		Task:  core.FetchTask{URL: "https://example.com/plain"},
		Title: "Plain",
		Text:  "Hello",
	})
	if _, has := plain["tables"]; has {
		t.Errorf("table-free corpus record unexpectedly carries tables key: %v", plain)
	}

	withTables := w.record(core.PageResult{
		Task:   core.FetchTask{URL: "https://example.com/pricing"},
		Title:  "Pricing",
		Text:   "| Plan | Price |\n|---|---|\n| Pro | $10 |",
		Tables: []clean.Table{{Headers: []string{"Plan", "Price"}, Rows: [][]string{{"Pro", "$10"}}}},
	})
	got, has := withTables["tables"]
	if !has {
		t.Fatalf("table-bearing corpus record omitted tables key: %v", withTables)
	}
	tbls, ok := got.([]clean.Table)
	if !ok || len(tbls) != 1 || len(tbls[0].Headers) != 2 {
		t.Errorf("tables = %#v, want 1 table with 2 headers", got)
	}
}
