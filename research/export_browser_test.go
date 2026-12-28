//go:build browser

package research_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/research"
	"github.com/motherlodelab/magpie/store"
)

// TestExport_PDF (US-T07-3, browser tier): exports a report with headings,
// a GFM table, and footnotes to PDF via fetch.PrintPDF and verifies PDF framing.
func TestExport_PDF(t *testing.T) {
	if !fetch.BrowserStatus().Found {
		t.Skip("no installed or managed browser found")
	}
	at := time.Date(2026, 10, 5, 8, 0, 0, 0, time.UTC)
	facts := []research.Fact{
		{FactID: "f1", URL: "https://a.example/everest", Quote: "Water boils at 70 degrees Celsius", CheckedAt: at, ContentHash: "h1", Status: "verified"},
	}
	md, _, _ := research.Resolve("## Summary\n\nWater boils lower at altitude [f1].\n\n| Place | Temp |\n| --- | --- |\n| Everest | 70 C [f1] |\n", facts)
	rr := store.ResearchRun{
		RunID:      "rpdf1",
		Question:   "Boiling point at altitude",
		Status:     "done",
		Report:     md,
		FinishedAt: at,
	}
	pdf, ct, err := research.ExportReport(context.Background(), rr, facts, "pdf")
	if err != nil {
		t.Fatalf("ExportReport pdf: %v", err)
	}
	if ct != "application/pdf" {
		t.Errorf("contentType = %q, want application/pdf", ct)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatalf("pdf lacks %%PDF- prefix (%d bytes)", len(pdf))
	}
	if !bytes.Contains(pdf[max(0, len(pdf)-64):], []byte("%%EOF")) {
		t.Fatalf("pdf lacks %%%%EOF suffix")
	}
}
