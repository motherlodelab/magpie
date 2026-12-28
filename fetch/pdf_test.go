package fetch

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPrintPDF_NoBrowser(t *testing.T) {
	withNoBrowser(t)
	calls := countingHook(t)

	_, err := PrintPDF(t.Context(), "<html><body><h1>Report</h1></body></html>", PDFOptions{})
	if !errors.Is(err, ErrNoBrowser) {
		t.Fatalf("err = %v, want ErrNoBrowser", err)
	}
	if calls.Load() != 1 {
		t.Errorf("AskBeforeDownload calls = %d, want 1", calls.Load())
	}
	if !strings.Contains(err.Error(), ErrNoBrowser.Error()) {
		t.Errorf("err = %q, want actionable ErrNoBrowser sentence", err)
	}
}

func TestPrintPDF_InvalidFormat(t *testing.T) {
	_, err := PrintPDF(t.Context(), "<html><body>hi</body></html>", PDFOptions{Format: "tabloid"})
	if err == nil || !strings.Contains(err.Error(), "tabloid") {
		t.Fatalf("err = %v, want error naming tabloid", err)
	}
}

func TestPrintPDF_CanceledCtx(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := PrintPDF(ctx, "<html><body>hi</body></html>", PDFOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
