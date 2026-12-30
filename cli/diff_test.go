package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/recdiff"
	"github.com/motherlodelab/magpie/store"
)

// The plan's fixture pair: +1 · ~1 · -1, no changes prints nothing (exit 0).
func diffFixtures(t *testing.T) (prevPath, curPath string) {
	t.Helper()
	dir := t.TempDir()
	prev := filepath.Join(dir, "prev.jsonl")
	cur := filepath.Join(dir, "cur.jsonl")
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(prev, `{"sku":"sku-1","price":"19.99","name":"Widget"}
{"sku":"sku-2","price":"19.99","name":"Gadget"}
{"sku":"sku-3","price":"9.99","name":"Mousetrap"}
`)
	write(cur, `{"sku":"sku-1","price":"19.99","name":"Widget"}
{"sku":"sku-2","price":"17.99","name":"Gadget"}
{"sku":"sku-4","price":"5.99","name":"Sprocket"}
`)
	return prev, cur
}

func runRecordDiff(prevPath, curPath string, o recdiff.Options, format string, out, errW io.Writer) error {
	return runRecordDiffWithSeries(prevPath, curPath, o, format, "", "", "", out, errW)
}

func TestDiffRecords_NoChangeSilent(t *testing.T) {
	prev, _ := diffFixtures(t)
	var out, errW bytes.Buffer
	err := runRecordDiff(prev, prev, recdiff.Options{Key: "sku"}, "text", &out, &errW)
	if err != nil {
		t.Fatalf("exit: %v", err)
	}
	if out.Len() != 0 || errW.Len() != 0 {
		t.Fatalf("no changes must print nothing: out=%q err=%q", out.String(), errW.String())
	}
}

func TestDiffRecords_JSONShape(t *testing.T) {
	prev, cur := diffFixtures(t)
	var out, errW bytes.Buffer
	err := runRecordDiff(prev, cur, recdiff.Options{Key: "sku"}, "json", &out, &errW)
	if err != nil {
		t.Fatalf("exit: %v", err)
	}
	var res recdiff.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("json: %v (%s)", err, out.String())
	}
	if res.Added != 1 || res.Changed != 1 || res.Gone != 1 {
		t.Fatalf("counts: +(%d)~(%d)-(%d)", res.Added, res.Changed, res.Gone)
	}
	var changed *recdiff.Row
	for i := range res.Rows {
		if res.Rows[i].Key == "sku-2" {
			changed = &res.Rows[i]
		}
	}
	if changed == nil || changed.Change != "changed" || len(changed.Fields) != 1 ||
		changed.Fields[0].Path != "price" || changed.Fields[0].Old != "19.99" ||
		changed.Fields[0].New != "17.99" {
		b, merr := json.Marshal(res.Rows)
		if merr != nil {
			t.Fatal(merr)
		}
		t.Fatalf("changed row: %s", b)
	}
}

func TestDiffRecords_Text(t *testing.T) {
	prev, cur := diffFixtures(t)
	var out, errW bytes.Buffer
	err := runRecordDiff(prev, cur, recdiff.Options{Key: "sku"}, "text", &out, &errW)
	if err != nil {
		t.Fatalf("exit: %v", err)
	}
	for _, want := range []string{"+ sku-4\n", "- sku-3\n", "~ sku-2 price: 19.99 → 17.99\n"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %q", want, out.String())
		}
	}
}

func TestDiffRecords_BadInput(t *testing.T) {
	var out, errW bytes.Buffer
	if err := runRecordDiff("-", "x.jsonl", recdiff.Options{}, "text", &out, &errW); err == nil {
		t.Fatal("stdin must be refused in records mode")
	}
	if err := runRecordDiff(filepath.Join(t.TempDir(), "gone.jsonl"), "x.jsonl", recdiff.Options{}, "text", &out, &errW); err == nil {
		t.Fatal("missing prev file must error")
	}
	if err := runRecordDiff("/dev/null", "/dev/null", recdiff.Options{}, "yaml", &out, &errW); err == nil {
		t.Fatal("bad format must error")
	}
}

func TestDiffRecords_SeriesPersistsDeltas(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	prev, cur := diffFixtures(t)

	root := rootCmd()
	var out, errW bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errW)
	root.SetArgs([]string{
		"diff", "--records", "--key", "sku",
		"--series", "catalog-watch",
		"--run-id", "run-2",
		"--prev-run-id", "run-1",
		prev, cur,
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("diff --records --series: %v", err)
	}
	if !strings.Contains(out.String(), "~ sku-2 price: 19.99 → 17.99") {
		t.Fatalf("unexpected stdout: %q", out.String())
	}

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			t.Errorf("close db: %v", cerr)
		}
	}()

	deltas, err := db.ListDatasetDeltas(store.DeltaQuery{SeriesKey: "catalog-watch", RunID: "run-2"})
	if err != nil {
		t.Fatalf("ListDatasetDeltas: %v", err)
	}
	if len(deltas) != 3 {
		t.Fatalf("len(deltas) = %d, want 3: %+v", len(deltas), deltas)
	}
	var foundPrice bool
	for _, d := range deltas {
		if d.RowKey == "sku-2" && d.Field == "price" {
			foundPrice = true
			if d.PrevRunID != "run-1" || d.OldVal != "19.99" || d.NewVal != "17.99" {
				t.Fatalf("unexpected price delta: %+v", d)
			}
			if d.DeltaNum == nil || math.Abs(*d.DeltaNum-(-2.0)) > 1e-6 {
				t.Fatalf("DeltaNum = %v, want -2.0", d.DeltaNum)
			}
		}
	}
	if !foundPrice {
		t.Fatalf("price delta not found in %+v", deltas)
	}

	sum, err := db.DatasetDeltaSeriesSummary("catalog-watch", 10)
	if err != nil {
		t.Fatalf("DatasetDeltaSeriesSummary: %v", err)
	}
	if len(sum) != 1 || sum[0].RunID != "run-2" || sum[0].PrevRunID != "run-1" ||
		sum[0].Added != 1 || sum[0].Changed != 1 || sum[0].Gone != 1 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestDiffRecords_SeriesAutoRunID(t *testing.T) {
	dbPath := testEnv(t, "cache.db")
	prev, cur := diffFixtures(t)

	root := rootCmd()
	var out, errW bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errW)
	root.SetArgs([]string{
		"diff", "--records", "--key", "sku",
		"--series", "auto-series",
		prev, cur,
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("diff --records --series (auto run-id): %v", err)
	}

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			t.Errorf("close db: %v", cerr)
		}
	}()

	sum, err := db.DatasetDeltaSeriesSummary("auto-series", 10)
	if err != nil {
		t.Fatalf("DatasetDeltaSeriesSummary: %v", err)
	}
	if len(sum) != 1 || sum[0].RunID == "" {
		t.Fatalf("expected auto-generated run_id in summary, got %+v", sum)
	}
}

func TestDiffRecords_SeriesFlagValidation(t *testing.T) {
	prev, cur := diffFixtures(t)
	cases := []struct {
		name string
		args []string
	}{
		{"series without records", []string{"diff", "--series", "s1", "--against", prev, "https://example.com"}},
		{"run-id without series", []string{"diff", "--records", "--run-id", "r1", prev, cur}},
		{"prev-run-id without series", []string{"diff", "--records", "--prev-run-id", "r0", prev, cur}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := rootCmd()
			root.SetArgs(tc.args)
			err := root.Execute()
			if err == nil {
				t.Fatalf("expected error for %v", tc.args)
			}
			if got := exitCode(err); got != 2 {
				t.Fatalf("exitCode(%v) = %d, want 2", err, got)
			}
		})
	}
}
