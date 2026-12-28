//go:build browser

package fetch_test

import (
	"bytes"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
)

func TestPrintPDF_Browser(t *testing.T) {
	if !fetch.BrowserStatus().Found {
		t.Skip("no installed or managed browser found")
	}
	html := `<!doctype html><html><head><meta charset="utf-8"><style>body{font-family:sans-serif}table{border-collapse:collapse}td,th{border:1px solid #ccc;padding:4px}</style></head><body><h1>Research Report</h1><p>Summary paragraph.</p><table><thead><tr><th>Option</th><th>Score</th></tr></thead><tbody><tr><td>Alpha</td><td>12%</td></tr></tbody></table></body></html>`
	pdf, err := fetch.PrintPDF(t.Context(), html, fetch.PDFOptions{Format: "a4"})
	if err != nil {
		t.Fatalf("PrintPDF: %v", err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatalf("PDF missing %%PDF- prefix (got %d bytes)", len(pdf))
	}
	if !bytes.Contains(pdf[max(0, len(pdf)-64):], []byte("%%EOF")) {
		t.Fatalf("PDF missing %%%%EOF trailer")
	}
}
