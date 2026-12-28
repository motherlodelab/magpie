package research_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/research"
)

// TestMatrix_CellsCiteFacts (US-T07-2): every non-empty comparison matrix cell
// cites >= 1 existing usable ledger fact, unknown fact IDs are stripped, and
// the rendered GFM table resolves every [fN] into footnotes.
func TestMatrix_CellsCiteFacts(t *testing.T) {
	pages := e2ePages(t)
	var idAlpha, idDelta string
	script := func(task, material string) (string, error) {
		if task == "matrix" {
			idAlpha = idOf(material, cA)
			idDelta = idOf(material, "Lab tests")
			if idAlpha == "" || idDelta == "" {
				return "", fmt.Errorf("matrix missing expected facts:\n%s", material)
			}
			b, _ := json.Marshal(map[string]any{ //nolint:errcheck // static shape
				"rows": []map[string]any{
					{
						"option": "Alpha Index",
						"cells": []map[string]any{
							{"column": "Growth", "text": "Rose 12% in 2025", "facts": []string{idAlpha, "f99"}},
							{"column": "Battery Life", "text": "Not applicable", "facts": []string{}},
						},
					},
					{
						"option": "Delta Battery",
						"cells": []map[string]any{
							{"column": "Growth", "text": "", "facts": []string{}},
							{"column": "Battery Life", "text": "Degraded within four years", "facts": []string{idDelta}},
						},
					},
				},
			})
			return string(b), nil
		}
		return defaultScript(task, material)
	}

	e := newEnv(t, pages, e2eSerp, script)
	rep, err := research.Run(context.Background(), e.deps, e2eJob(e, func(j *research.Job) {
		j.Options.Matrix = []string{"Growth", "Battery Life"}
	}))
	if err != nil {
		t.Fatalf("Run with matrix: %v", err)
	}
	if rep.Status != "done" {
		t.Fatalf("status = %q, want done", rep.Status)
	}
	if rep.Matrix == nil {
		t.Fatalf("Report.Matrix = nil, want populated matrix")
	}
	if !slices.Equal(rep.Matrix.Columns, []string{"Growth", "Battery Life"}) {
		t.Errorf("Columns = %v, want [Growth, Battery Life]", rep.Matrix.Columns)
	}
	if len(rep.Matrix.Rows) != 2 {
		t.Fatalf("Rows = %d, want 2", len(rep.Matrix.Rows))
	}

	usable := map[string]bool{}
	for _, f := range rep.Facts {
		if f.Status == "verified" || f.Status == "softened" || f.Status == "contested" {
			usable[f.FactID] = true
		}
	}
	for _, row := range rep.Matrix.Rows {
		for _, col := range rep.Matrix.Columns {
			cell, ok := row.Cells[col]
			if !ok {
				t.Errorf("row %q missing column %q", row.Option, col)
				continue
			}
			if cell.Facts == nil {
				t.Errorf("row %q col %q has nil Facts, want non-nil slice", row.Option, col)
			}
			if cell.Text != "" && len(cell.Facts) == 0 {
				t.Errorf("row %q col %q has non-empty text %q with 0 facts", row.Option, col, cell.Text)
			}
			for _, id := range cell.Facts {
				if !usable[id] {
					t.Errorf("row %q col %q cites non-usable fact %q", row.Option, col, id)
				}
			}
		}
	}

	// Row 0 Growth must have idAlpha only (f99 stripped).
	gotGrowth := rep.Matrix.Rows[0].Cells["Growth"]
	if !slices.Equal(gotGrowth.Facts, []string{idAlpha}) {
		t.Errorf("Alpha Growth facts = %v, want [%s] (f99 stripped)", gotGrowth.Facts, idAlpha)
	}
	// Row 1 Battery Life must cite idDelta.
	gotBatt := rep.Matrix.Rows[1].Cells["Battery Life"]
	if !slices.Equal(gotBatt.Facts, []string{idDelta}) {
		t.Errorf("Delta Battery Life facts = %v, want [%s]", gotBatt.Facts, idDelta)
	}

	// Markdown contains GFM table header + rows, resolved footnotes, and no raw [fN].
	for _, want := range []string{
		"| Option | Growth | Battery Life |",
		"| --- | --- | --- |",
		"| Alpha Index | Rose 12% in 2025 [^",
		"| Delta Battery | — no evidence | Degraded within four years [^",
	} {
		if !strings.Contains(rep.Markdown, want) {
			t.Errorf("report markdown lacks %q:\n%s", want, rep.Markdown)
		}
	}
	if strings.Contains(rep.Markdown, "[f") {
		t.Errorf("unresolved [fN] left in report:\n%s", rep.Markdown)
	}
	if !slices.Contains(rep.Cited, idAlpha) || !slices.Contains(rep.Cited, idDelta) {
		t.Errorf("Cited = %v, want both %s and %s", rep.Cited, idAlpha, idDelta)
	}
	e.settle(t)
}

// TestMatrix_NoEvidenceCell (US-T07-2): any cell with no valid supporting fact
// (empty facts or only unknown fact IDs) drops invented text, renders
// "— no evidence" in Markdown, and marshals `"facts":[]` in JSON.
func TestMatrix_NoEvidenceCell(t *testing.T) {
	pages := map[string]page{
		uAlpha: {200, pad(t, "Alpha report", "The alpha index rose 12 percent in 2025 across all surveyed regions, the annual report found.")},
	}
	serp := map[string][]string{"alpha index 2025": {uAlpha}}
	script := func(task, material string) (string, error) {
		switch task {
		case "plan":
			return planJSON(research.Angle{Question: angle1Q, Queries: []string{"alpha index 2025"}}), nil
		case "extract":
			return extractJSON([]xfact{{Claim: cA, Quote: qA, Published: "2025-12-01", Confidence: 0.9}}, nil, "none"), nil
		case "judge":
			return judgeJSON(material, func(string) (string, string) { return "supported", "" }), nil
		case "replan":
			return replanDone, nil
		case "write":
			return "Alpha rose 12% [f1].", nil
		case "matrix":
			b, _ := json.Marshal(map[string]any{ //nolint:errcheck // static shape
				"rows": []map[string]any{
					{
						"option": "Alpha",
						"cells": []map[string]any{
							{"column": "Growth", "text": "12% in 2025", "facts": []string{"f1"}},
							{"column": "Pricing", "text": "Invented $99/mo", "facts": []string{}},
							{"column": "SLA", "text": "Invented 99.99%", "facts": []string{"f999"}},
						},
					},
				},
			})
			return string(b), nil
		}
		return "", fmt.Errorf("unexpected task %q", task)
	}

	e := newEnv(t, pages, serp, script)
	rep, err := research.Run(context.Background(), e.deps, e.job(e2eAsk, func(j *research.Job) {
		j.Options.Effort = "quick"
		j.Options.Matrix = []string{"Growth", "Pricing", "SLA"}
	}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Matrix == nil || len(rep.Matrix.Rows) != 1 {
		t.Fatalf("Matrix = %+v, want 1 row", rep.Matrix)
	}
	for _, col := range []string{"Pricing", "SLA"} {
		cell := rep.Matrix.Rows[0].Cells[col]
		if cell.Text != "" {
			t.Errorf("%s text = %q, want empty (never invented)", col, cell.Text)
		}
		if cell.Facts == nil || len(cell.Facts) != 0 {
			t.Errorf("%s facts = %#v, want non-nil empty slice", col, cell.Facts)
		}
	}
	if strings.Contains(rep.Markdown, "Invented") {
		t.Errorf("invented cell text leaked into markdown:\n%s", rep.Markdown)
	}
	wantRow := "| Alpha | 12% in 2025 [^1] | — no evidence | — no evidence |"
	if !strings.Contains(rep.Markdown, wantRow) {
		t.Errorf("markdown lacks %q:\n%s", wantRow, rep.Markdown)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"Pricing":{"text":"","facts":[]}`) {
		t.Errorf("JSON lacks empty facts array for Pricing:\n%s", raw)
	}
	if !strings.Contains(string(raw), `"SLA":{"text":"","facts":[]}`) {
		t.Errorf("JSON lacks empty facts array for SLA:\n%s", raw)
	}
	e.settle(t)
}

// TestMatrix_JSONShape (US-T07-2): pins the JSON wire shape of Matrix/MatrixRow/
// MatrixCell, omitempty on Report.Matrix and Options.Matrix, and Options.Matrix
// normalization.
func TestMatrix_JSONShape(t *testing.T) {
	t.Parallel()

	// Without Matrix, Report omits "matrix" key.
	plain, err := json.Marshal(research.Report{RunID: "r1", Status: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), `"matrix"`) {
		t.Errorf("nil Matrix was not omitted: %s", plain)
	}

	// With Matrix, exact JSON keys match the contract.
	m := &research.Matrix{
		Columns: []string{"Price", "Latency"},
		Rows: []research.MatrixRow{
			{
				Option: "Plan A",
				Cells: map[string]research.MatrixCell{
					"Price":   {Text: "$10/mo", Facts: []string{"f1"}},
					"Latency": {Text: "", Facts: []string{}},
				},
			},
		},
	}
	b, err := json.Marshal(research.Report{RunID: "r2", Status: "done", Matrix: m})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Matrix *research.Matrix `json:"matrix"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Matrix == nil || !slices.Equal(got.Matrix.Columns, m.Columns) || len(got.Matrix.Rows) != 1 {
		t.Fatalf("round-trip Matrix = %+v", got.Matrix)
	}
	if !slices.Equal(got.Matrix.Rows[0].Cells["Price"].Facts, []string{"f1"}) {
		t.Errorf("Price facts = %v, want [f1]", got.Matrix.Rows[0].Cells["Price"].Facts)
	}
	if got.Matrix.Rows[0].Cells["Latency"].Facts == nil || len(got.Matrix.Rows[0].Cells["Latency"].Facts) != 0 {
		t.Errorf("Latency facts = %#v, want empty non-nil slice", got.Matrix.Rows[0].Cells["Latency"].Facts)
	}

	// Options.Matrix normalization: trims, preserves order, deduplicates, rejects blank.
	o := valid()
	orig := []string{" Speed ", "Price", "Speed"}
	o.Matrix = orig
	n := mustNorm(t, o)
	if !slices.Equal(n.Matrix, []string{"Speed", "Price"}) {
		t.Errorf("Normalized Matrix = %v, want [Speed Price]", n.Matrix)
	}
	if !slices.Equal(orig, []string{" Speed ", "Price", "Speed"}) {
		t.Errorf("Normalized mutated caller Matrix slice: %v", orig)
	}
	bad := valid()
	bad.Matrix = []string{"Price", "   "}
	if _, err := bad.Normalized(); err == nil || !strings.Contains(err.Error(), "matrix") {
		t.Errorf("blank matrix criterion err = %v, want error naming matrix", err)
	}
}
