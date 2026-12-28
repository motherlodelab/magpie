package fetch

import (
	"context"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// pdfBudget bounds a single HTML-to-PDF render (matches screenshotBudget).
const pdfBudget = 45 * time.Second

// PDFOptions configures headless Chromium HTML-to-PDF rendering.
type PDFOptions struct {
	Format string  // paper format: "" or "letter" (8.5×11 in) | "a4" (8.27×11.69 in)
	Margin float64 // uniform margin in inches; 0 = 0.6 in
}

func pdfPaperDims(o PDFOptions) (width, height, margin float64, err error) {
	switch strings.ToLower(strings.TrimSpace(o.Format)) {
	case "", "letter":
		width, height = 8.5, 11.0
	case "a4":
		width, height = 8.27, 11.69
	default:
		return 0, 0, 0, fmt.Errorf("fetch: print pdf: format %q, want letter|a4", o.Format)
	}
	margin = o.Margin
	if math.IsNaN(margin) || math.IsInf(margin, 0) || margin < 0 {
		return 0, 0, 0, fmt.Errorf("fetch: print pdf: margin %v, want >= 0", o.Margin)
	}
	if margin == 0 {
		margin = 0.6
	}
	return width, height, margin, nil
}

// PrintPDF renders a self-contained HTML document to PDF bytes using a pooled
// Chromium session. When no installed or managed browser is available, it
// fails immediately with an error wrapping ErrNoBrowser without downloading.
func PrintPDF(ctx context.Context, html string, o PDFOptions) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, h, m, err := pdfPaperDims(o)
	if err != nil {
		return nil, err
	}
	if !BrowserStatus().Found {
		if AskBeforeDownload != nil {
			AskBeforeDownload()
		}
		return nil, fmt.Errorf("fetch: print pdf: %w", ErrNoBrowser)
	}
	r := Session("", "")
	defer func() { _ = r.Close() }() //nolint:errcheck // browser teardown; failure unactionable
	if err := r.ensureBrowser(); err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, pdfBudget)
	defer cancel()
	page, err := r.browser.Context(cctx).Page(proto.TargetCreateTarget{})
	if err != nil {
		return nil, fmt.Errorf("fetch: print pdf: open page: %w", err)
	}
	defer func() { _ = page.Close() }() //nolint:errcheck // page teardown; failure unactionable
	// Enforce the self-contained HTML contract: block all subresource network
	// requests (e.g. external images/stylesheets or metadata IPs) inside PDF renders.
	router := page.HijackRequests()
	if err := router.Add("*", "", func(h *rod.Hijack) {
		scheme := strings.ToLower(h.Request.URL().Scheme)
		if scheme == "data" || scheme == "about" {
			h.ContinueRequest(&proto.FetchContinueRequest{})
			return
		}
		h.Response.Fail(proto.NetworkErrorReasonBlockedByClient)
	}); err != nil {
		return nil, fmt.Errorf("fetch: print pdf: hijack: %w", err)
	}
	go router.Run()
	defer func() { _ = router.Stop() }() //nolint:errcheck // teardown; failure unactionable
	if err := page.Context(cctx).SetDocumentContent(html); err != nil {
		return nil, fmt.Errorf("fetch: print pdf: set content: %w", err)
	}
	stream, err := page.Context(cctx).PDF(&proto.PagePrintToPDF{
		PrintBackground: true,
		PaperWidth:      &w,
		PaperHeight:     &h,
		MarginTop:       &m,
		MarginBottom:    &m,
		MarginLeft:      &m,
		MarginRight:     &m,
	})
	if err != nil {
		return nil, fmt.Errorf("fetch: print pdf: %w", err)
	}
	defer func() { _ = stream.Close() }() //nolint:errcheck // stream teardown; failure unactionable
	data, err := io.ReadAll(stream)
	if err != nil {
		return nil, fmt.Errorf("fetch: print pdf: read stream: %w", err)
	}
	return data, nil
}
