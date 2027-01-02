package scrape

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/selector"
)

const (
	// DefaultMaxVisionPages is the default page cap for PDF vision rasterization.
	DefaultMaxVisionPages = 5
	// MaxAllowedVisionPages is the hard upper bound on --vision-pages.
	MaxAllowedVisionPages = 20
	// MaxVisionImageBytes caps each PNG sent to a vision model at 4 MiB.
	MaxVisionImageBytes = 4 << 20
)

// visionScreenshot captures a web page PNG for --vision (var so unit tests can stub).
var visionScreenshot = screenshotPage

// pdfRasterTimeout bounds one PDF rasterizer command invocation.
var pdfRasterTimeout = 60 * time.Second

func effectiveVisionPages(n int) int {
	if n <= 0 {
		return DefaultMaxVisionPages
	}
	return n
}

func resolvePDFRasterCmd(o Options) string {
	if s := strings.TrimSpace(o.PDFRasterCmd); s != "" {
		return s
	}
	return strings.TrimSpace(os.Getenv("MAGPIE_PDF_RASTER_CMD"))
}

// runVisionExtract executes the opt-in --vision extraction path: bypasses the
// selector cache, captures page PNGs (screenshot for HTML, rasterizer for PDF),
// enforces the 4 MiB/PNG cap and cost ceiling, and calls ex.Extract with
// Purpose: "vision_extract".
func runVisionExtract(
	ctx context.Context,
	d Deps,
	runID, rawURL string,
	page *fetch.FetchResponse,
	cleaned clean.CleanedPage,
	ex extract.Extractor,
	o Options,
	base Result,
) (Result, error) {
	promptText := "Extract structured data.\n" + string(cleaned.StructuredData) + "\n" + cleaned.Markdown
	if err := CheckCostCeiling(d.DB, runID, o.Provider, o.Model, promptText, o.MaxCost); err != nil {
		return base, fmt.Errorf("scrape: %w", err)
	}

	images, err := captureVisionImages(ctx, rawURL, page, cleaned, o)
	if err != nil {
		return base, err
	}

	extractStart := time.Now()
	res, err := ex.Extract(ctx, extract.ExtractInput{
		Markdown:       cleaned.Markdown,
		StructuredData: cleaned.StructuredData,
		Schema:         o.Schema,
		Images:         images,
		Purpose:        "vision_extract",
	})
	if err != nil {
		return base, err
	}
	logScrapeExtract(runID, cleaned.FinalURL, res.Provider, res.Model, time.Since(extractStart).Milliseconds(), res.Usage.USDEstimate)
	base.Record = res.Record
	base.Usage = res.Usage
	base.Provider = res.Provider
	base.Model = res.Model
	if listProp, isList := selector.ListProperty(o.Schema); isList {
		base.Records = dedupeItems(projectItems(res.Record, listProp), o.Schema)
	}
	return base, nil
}

func captureVisionImages(ctx context.Context, rawURL string, page *fetch.FetchResponse, cleaned clean.CleanedPage, o Options) ([]extract.ImageInput, error) {
	isPDF := cleaned.DocKind == "pdf" || clean.IsPDFContentType(page.Headers.Get("Content-Type"))
	if isPDF {
		return rasterizePDF(ctx, page.HTML, effectiveVisionPages(o.MaxVisionPages), resolvePDFRasterCmd(o))
	}
	png, err := visionScreenshot(ctx, rawURL, o)
	if err != nil {
		return nil, fmt.Errorf("scrape: vision screenshot: %w", err)
	}
	if len(png) == 0 {
		return nil, errors.New("scrape: vision screenshot returned empty PNG")
	}
	if len(png) > MaxVisionImageBytes {
		return nil, fmt.Errorf("scrape: vision screenshot size %d exceeds 4 MiB cap", len(png))
	}
	return []extract.ImageInput{{MediaType: "image/png", Data: png}}, nil
}

func rasterizePDF(ctx context.Context, pdfBytes []byte, maxPages int, rasterCmd string) ([]extract.ImageInput, error) {
	tmpDir, err := os.MkdirTemp("", "magpie-vision-pdf-*")
	if err != nil {
		return nil, fmt.Errorf("scrape: vision: create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }() //nolint:errcheck // best-effort temp cleanup

	pdfPath := filepath.Join(tmpDir, "input.pdf")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o600); err != nil {
		return nil, fmt.Errorf("scrape: vision: write temp pdf: %w", err)
	}
	outPrefix := filepath.Join(tmpDir, "page")

	var parts []string
	if rasterCmd != "" {
		parts = strings.Fields(rasterCmd)
	} else {
		parts = []string{"pdftoppm", "-png", "-r", "150", "-f", "1", "-l", strconv.Itoa(maxPages)}
	}
	if len(parts) == 0 {
		return nil, errors.New("scrape: vision: empty pdf_raster_cmd")
	}
	binPath, err := exec.LookPath(parts[0])
	if err != nil {
		return nil, fmt.Errorf("scrape: vision: PDF rasterizer %q not found on PATH; install poppler-utils (pdftoppm), configure pdf_raster_cmd / MAGPIE_PDF_RASTER_CMD, or use zero-LLM OCR via MAGPIE_OCR_CMD: %w", parts[0], err)
	}

	args := append(append([]string{}, parts[1:]...), pdfPath, outPrefix)
	rctx, cancel := context.WithTimeout(ctx, pdfRasterTimeout)
	defer cancel()

	cmd := exec.CommandContext(rctx, binPath, args...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append(os.Environ(),
		"MAGPIE_PDF_INPUT="+pdfPath,
		"MAGPIE_PDF_OUT_DIR="+tmpDir,
	)
	stderr := limitedBuffer{max: maxSubprocessStderrBytes}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		if msg != "" {
			return nil, fmt.Errorf("scrape: vision: %q failed: %w: %s", parts[0], err, msg)
		}
		return nil, fmt.Errorf("scrape: vision: %q failed: %w", parts[0], err)
	}

	matches, err := filepath.Glob(filepath.Join(tmpDir, "*.png"))
	if err != nil {
		return nil, fmt.Errorf("scrape: vision: glob pngs: %w", err)
	}
	sort.Strings(matches)
	if len(matches) == 0 {
		return nil, fmt.Errorf("scrape: vision: %q produced no PNG pages", parts[0])
	}
	if len(matches) > maxPages {
		matches = matches[:maxPages]
	}

	imgs := make([]extract.ImageInput, 0, len(matches))
	for i, p := range matches {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("scrape: vision: read page %d png: %w", i+1, err)
		}
		if len(data) > MaxVisionImageBytes {
			return nil, fmt.Errorf("scrape: vision: page %d PNG size %d exceeds 4 MiB cap", i+1, len(data))
		}
		imgs = append(imgs, extract.ImageInput{MediaType: "image/png", Data: data})
	}
	return imgs, nil
}
