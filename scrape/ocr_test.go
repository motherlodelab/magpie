package scrape

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/store"
)

// buildScannedPDF returns a minimal valid PDF with one empty-text page
// (clean.Clean classifies it as DocKind=="pdf", Quality==IssueEmpty).
func buildScannedPDF() []byte {
	type obj struct {
		num int
		raw string
	}
	stream := "BT /F1 12 Tf 72 720 Td () Tj ET"
	objs := []obj{
		{3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>"},
		{4, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream)},
		{1, "<< /Type /Catalog /Pages 2 0 R >>"},
		{2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
		{5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"},
	}
	var buf bytes.Buffer
	offsets := map[int]int{}
	buf.WriteString("%PDF-1.4\n")
	for _, o := range objs {
		offsets[o.num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", o.num, o.raw)
	}
	xrefOff := buf.Len()
	buf.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for n := 1; n <= 5; n++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[n])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOff)
	return buf.Bytes()
}

type staticPDFStub struct {
	body []byte
	ct   string
}

func (s staticPDFStub) Fetch(_ context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	h := make(http.Header)
	h.Set("Content-Type", s.ct)
	return &fetch.FetchResponse{
		URL:        req.URL,
		FinalURL:   req.URL,
		StatusCode: 200,
		Headers:    h,
		HTML:       s.body,
	}, nil
}

func openTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	return db
}

func writeExecScript(t *testing.T, name, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires unix")
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return p
}

func TestOCR_ScannedPDF_ZeroLLM(t *testing.T) {
	dir := t.TempDir()
	recordedPathFile := filepath.Join(dir, "ocr-input-path.txt")
	script := writeExecScript(t, "fake-ocr.sh", fmt.Sprintf(`#!/bin/sh
printf '%%s' "$MAGPIE_OCR_INPUT" > %q
# Verify stdin also received the PDF bytes and MAGPIE_OCR_INPUT file exists.
test -f "$MAGPIE_OCR_INPUT" || exit 11
head -c 5 | grep -q '%%PDF-' || exit 12
printf 'Invoice Total: $420.00 (arg=%%s)\n' "$1"
`, recordedPathFile))

	t.Setenv("MAGPIE_OCR_CMD", script+" --lang-en")
	db := openTestDB(t)
	res, err := Run(t.Context(), Deps{
		DB:      db,
		Fetcher: staticPDFStub{body: buildScannedPDF(), ct: "application/pdf"},
		// ExtractorFor intentionally nil: proves zero-LLM path.
	}, "https://example.com/invoice.pdf", Options{Render: "static"})
	if err != nil {
		t.Fatalf("Run with OCR fallback: %v", err)
	}
	if !strings.Contains(res.Cleaned.Markdown, "Invoice Total: $420.00 (arg=--lang-en)") {
		t.Errorf("Markdown = %q, want Invoice Total: $420.00 (arg=--lang-en)", res.Cleaned.Markdown)
	}
	if res.Cleaned.Quality != clean.IssueNone {
		t.Errorf("Quality = %q, want IssueNone", res.Cleaned.Quality)
	}
	if res.Usage.PromptTokens != 0 || res.Usage.CompletionTokens != 0 {
		t.Errorf("expected zero LLM usage, got %+v", res.Usage)
	}
	// Temp PDF file must be removed after OCR completes.
	rawPath, err := os.ReadFile(recordedPathFile)
	if err != nil {
		t.Fatalf("read recorded path: %v", err)
	}
	tmpPath := strings.TrimSpace(string(rawPath))
	if tmpPath == "" {
		t.Fatal("MAGPIE_OCR_INPUT was empty")
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Errorf("temp OCR file %q still exists (err=%v)", tmpPath, err)
	}
}

func TestOCR_TimeoutAndSizeCap(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		oldTimeout := ocrTimeout
		ocrTimeout = 150 * time.Millisecond
		t.Cleanup(func() { ocrTimeout = oldTimeout })

		slowScript := writeExecScript(t, "slow-ocr.sh", "#!/bin/sh\nexec sleep 5\n")
		_, err := runPDFOCR(t.Context(), buildScannedPDF(), slowScript)
		if err == nil {
			t.Fatal("expected timeout error from slow OCR command, got nil")
		}
	})

	t.Run("size_cap", func(t *testing.T) {
		oldCap := maxOCROutputBytes
		maxOCROutputBytes = 1024
		t.Cleanup(func() { maxOCROutputBytes = oldCap })

		bigScript := writeExecScript(t, "big-ocr.sh", "#!/bin/sh\ndd if=/dev/zero bs=4096 count=1 2>/dev/null | tr '\\0' 'A'\n")
		out, err := runPDFOCR(t.Context(), buildScannedPDF(), bigScript)
		if err != nil {
			t.Fatalf("runPDFOCR(big): %v", err)
		}
		if len(out) > 1024 {
			t.Errorf("OCR output length = %d, want <= 1024 (capped)", len(out))
		}
		if len(out) != 1024 {
			t.Errorf("OCR output length = %d, want 1024", len(out))
		}
	})
}
