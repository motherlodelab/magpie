package store_test

import (
	"math"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/recdiff"
	"github.com/motherlodelab/magpie/store"
)

func TestDatasetDeltas_InsertQuerySummary(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	t1 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)

	res1 := recdiff.Result{
		Added:   1,
		Changed: 1,
		Gone:    1,
		Rows: []recdiff.Row{
			{Key: "sku-4", Change: "added"},
			{
				Key:    "sku-2",
				Change: "changed",
				Fields: []recdiff.FieldChange{
					{Path: "price", Old: "19.99", New: "17.99"},
					{Path: "title", Old: "Gadget", New: "Gadget Pro"},
				},
			},
			{Key: "sku-3", Change: "gone"},
		},
	}
	n1, err := db.InsertDatasetDeltas("prices-watch", "run-1", "run-0", res1, t1)
	if err != nil {
		t.Fatalf("InsertDatasetDeltas(run-1): %v", err)
	}
	if n1 != 4 {
		t.Fatalf("inserted(run-1) = %d, want 4", n1)
	}

	res2 := recdiff.Result{
		Added: 2,
		Rows: []recdiff.Row{
			{Key: "sku-5", Change: "added"},
			{Key: "sku-6", Change: "added"},
		},
	}
	n2, err := db.InsertDatasetDeltas("prices-watch", "run-2", "run-1", res2, t2)
	if err != nil {
		t.Fatalf("InsertDatasetDeltas(run-2): %v", err)
	}
	if n2 != 2 {
		t.Fatalf("inserted(run-2) = %d, want 2", n2)
	}

	// Query by RunID
	gotRun1, err := db.ListDatasetDeltas(store.DeltaQuery{RunID: "run-1"})
	if err != nil {
		t.Fatalf("ListDatasetDeltas(run-1): %v", err)
	}
	if len(gotRun1) != 4 {
		t.Fatalf("len(run-1) = %d, want 4", len(gotRun1))
	}

	// Filter by ChangeType + Field
	gotPrice, err := db.ListDatasetDeltas(store.DeltaQuery{
		SeriesKey:  "prices-watch",
		RunID:      "run-1",
		ChangeType: "changed",
		Field:      "price",
	})
	if err != nil {
		t.Fatalf("ListDatasetDeltas(price): %v", err)
	}
	if len(gotPrice) != 1 {
		t.Fatalf("len(price) = %d, want 1", len(gotPrice))
	}
	d := gotPrice[0]
	if d.RowKey != "sku-2" || d.OldVal != "19.99" || d.NewVal != "17.99" || d.PrevRunID != "run-0" {
		t.Fatalf("unexpected delta row: %+v", d)
	}
	if d.DeltaNum == nil || math.Abs(*d.DeltaNum-(-2.0)) > 1e-6 {
		t.Fatalf("DeltaNum = %v, want -2.0", d.DeltaNum)
	}

	// Pagination (Limit + Offset)
	page, err := db.ListDatasetDeltas(store.DeltaQuery{RunID: "run-1", Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("ListDatasetDeltas(page): %v", err)
	}
	if len(page) != 2 || page[0].RowKey != "sku-2" {
		t.Fatalf("unexpected page: %+v", page)
	}

	// Empty result returns non-nil empty slice
	empty, err := db.ListDatasetDeltas(store.DeltaQuery{SeriesKey: "nonexistent"})
	if err != nil {
		t.Fatalf("ListDatasetDeltas(empty): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty query = %#v, want non-nil empty slice", empty)
	}

	// Series summary counts distinct rows per change_type, newest first.
	sum, err := db.DatasetDeltaSeriesSummary("prices-watch", 10)
	if err != nil {
		t.Fatalf("DatasetDeltaSeriesSummary: %v", err)
	}
	if len(sum) != 2 {
		t.Fatalf("summary len = %d, want 2: %+v", len(sum), sum)
	}
	if sum[0].RunID != "run-2" || sum[0].PrevRunID != "run-1" || sum[0].Added != 2 || sum[0].Changed != 0 || sum[0].Gone != 0 {
		t.Fatalf("summary[0] = %+v, want run-2 (+2 ~0 -0)", sum[0])
	}
	if sum[1].RunID != "run-1" || sum[1].PrevRunID != "run-0" || sum[1].Added != 1 || sum[1].Changed != 1 || sum[1].Gone != 1 {
		t.Fatalf("summary[1] = %+v, want run-1 (+1 ~1 -1)", sum[1])
	}

	// Validation errors
	if _, err := db.InsertDatasetDeltas("", "run-x", "", res2, t1); err == nil {
		t.Fatal("expected error for empty seriesKey")
	}
	if _, err := db.InsertDatasetDeltas("series-x", "", "", res2, t1); err == nil {
		t.Fatal("expected error for empty runID")
	}
	if _, err := db.DatasetDeltaSeriesSummary("", 10); err == nil {
		t.Fatal("expected error for empty seriesKey in summary")
	}
}

func TestDatasetDeltas_NumericParsing(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	ts := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	res := recdiff.Result{
		Changed: 3,
		Rows: []recdiff.Row{
			{
				Key:    "laptop",
				Change: "changed",
				Fields: []recdiff.FieldChange{
					{Path: "price", Old: "$1,299.50", New: "$1,099.50"},
				},
			},
			{
				Key:    "free-to-paid",
				Change: "changed",
				Fields: []recdiff.FieldChange{
					{Path: "price", Old: "0", New: "10"},
				},
			},
			{
				Key:    "status-flip",
				Change: "changed",
				Fields: []recdiff.FieldChange{
					{Path: "stock", Old: "in_stock", New: "out_of_stock"},
					{Path: "body", Long: true},
				},
			},
		},
	}

	n, err := db.InsertDatasetDeltas("num-test", "run-num", "run-prev", res, ts)
	if err != nil {
		t.Fatalf("InsertDatasetDeltas: %v", err)
	}
	if n != 4 {
		t.Fatalf("inserted = %d, want 4", n)
	}

	deltas, err := db.ListDatasetDeltas(store.DeltaQuery{RunID: "run-num"})
	if err != nil {
		t.Fatalf("ListDatasetDeltas: %v", err)
	}
	if len(deltas) != 4 {
		t.Fatalf("len = %d, want 4", len(deltas))
	}

	byKeyField := make(map[string]store.DatasetDelta, len(deltas))
	for _, d := range deltas {
		byKeyField[d.RowKey+":"+d.Field] = d
	}

	// "$1,299.50" -> "$1,099.50": delta_num = -200.0, delta_pct ≈ -15.3905
	laptop := byKeyField["laptop:price"]
	if laptop.DeltaNum == nil || math.Abs(*laptop.DeltaNum-(-200.0)) > 1e-6 {
		t.Fatalf("laptop.DeltaNum = %v, want -200.0", laptop.DeltaNum)
	}
	wantPct := (-200.0 / 1299.50) * 100
	if laptop.DeltaPct == nil || math.Abs(*laptop.DeltaPct-wantPct) > 1e-4 {
		t.Fatalf("laptop.DeltaPct = %v, want %.4f", laptop.DeltaPct, wantPct)
	}

	// "0" -> "10": delta_num = 10, delta_pct = nil (no NaN/Inf)
	z := byKeyField["free-to-paid:price"]
	if z.DeltaNum == nil || math.Abs(*z.DeltaNum-10.0) > 1e-6 {
		t.Fatalf("free-to-paid.DeltaNum = %v, want 10.0", z.DeltaNum)
	}
	if z.DeltaPct != nil {
		t.Fatalf("free-to-paid.DeltaPct = %v, want nil (old == 0)", *z.DeltaPct)
	}

	// "in_stock" -> "out_of_stock": both nil
	st := byKeyField["status-flip:stock"]
	if st.DeltaNum != nil || st.DeltaPct != nil {
		t.Fatalf("stock non-numeric deltas must be nil: num=%v pct=%v", st.DeltaNum, st.DeltaPct)
	}

	// Long field: both nil
	lg := byKeyField["status-flip:body"]
	if lg.DeltaNum != nil || lg.DeltaPct != nil {
		t.Fatalf("long field deltas must be nil: num=%v pct=%v", lg.DeltaNum, lg.DeltaPct)
	}
}

func TestDatasetDeltas_DeleteByRun(t *testing.T) {
	t.Parallel()
	db := openTempDB(t)

	ts := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	resA := recdiff.Result{
		Added: 2,
		Rows: []recdiff.Row{
			{Key: "a1", Change: "added"},
			{Key: "a2", Change: "added"},
		},
	}
	resB := recdiff.Result{
		Gone: 1,
		Rows: []recdiff.Row{
			{Key: "b1", Change: "gone"},
		},
	}
	if _, err := db.InsertDatasetDeltas("s1", "run-a", "", resA, ts); err != nil {
		t.Fatalf("insert run-a: %v", err)
	}
	if _, err := db.InsertDatasetDeltas("s1", "run-b", "run-a", resB, ts.Add(time.Minute)); err != nil {
		t.Fatalf("insert run-b: %v", err)
	}

	deleted, err := db.DeleteDatasetDeltasByRun("run-a")
	if err != nil {
		t.Fatalf("DeleteDatasetDeltasByRun(run-a): %v", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}

	remA, err := db.ListDatasetDeltas(store.DeltaQuery{RunID: "run-a"})
	if err != nil {
		t.Fatalf("list run-a: %v", err)
	}
	if len(remA) != 0 {
		t.Fatalf("run-a should have 0 rows after delete, got %d", len(remA))
	}

	remB, err := db.ListDatasetDeltas(store.DeltaQuery{RunID: "run-b"})
	if err != nil {
		t.Fatalf("list run-b: %v", err)
	}
	if len(remB) != 1 || remB[0].RowKey != "b1" {
		t.Fatalf("run-b should be untouched, got %+v", remB)
	}
}
