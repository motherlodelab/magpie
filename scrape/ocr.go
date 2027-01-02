package scrape

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/clean"
)

// ocrTimeout bounds one external OCR command invocation; var so unit tests
// can exercise cancellation without waiting 60 seconds.
var ocrTimeout = 60 * time.Second

// maxOCROutputBytes caps stdout read from the external OCR command (16 MiB).
var maxOCROutputBytes int64 = 16 << 20

// resolveOCRCmd returns the configured OCR command or MAGPIE_OCR_CMD env fallback.
func resolveOCRCmd(o Options) string {
	if s := strings.TrimSpace(o.OCRCmd); s != "" {
		return s
	}
	return strings.TrimSpace(os.Getenv("MAGPIE_OCR_CMD"))
}

// maybeApplyPDFOCR runs the zero-LLM external OCR hook when a PDF produced
// IssueEmpty and an OCR command is configured. Non-empty stdout replaces
// cleaned.Markdown and re-runs clean.ClassifyPDF.
func maybeApplyPDFOCR(ctx context.Context, cleaned *clean.CleanedPage, pdfBytes []byte, statusCode int, o Options) error {
	if cleaned.DocKind != "pdf" || cleaned.Quality != clean.IssueEmpty {
		return nil
	}
	ocrCmd := resolveOCRCmd(o)
	if ocrCmd == "" {
		return nil
	}
	text, err := runPDFOCR(ctx, pdfBytes, ocrCmd)
	if err != nil {
		return err
	}
	text = strings.TrimSpace(text)
	if text != "" {
		cleaned.Markdown = text
		cleaned.Quality = clean.ClassifyPDF(*cleaned, statusCode)
	}
	return nil
}

// runPDFOCR executes ocrCmd (tokenized with strings.Fields, never sh -c),
// writing pdfBytes to a 0600 temp file exposed via MAGPIE_OCR_INPUT and also
// piping pdfBytes on stdin. Stdout is bounded at maxOCROutputBytes and the
// process is cancelled after ocrTimeout.
func runPDFOCR(ctx context.Context, pdfBytes []byte, ocrCmd string) (string, error) {
	parts := strings.Fields(ocrCmd)
	if len(parts) == 0 {
		return "", nil
	}
	tmp, err := os.CreateTemp("", "magpie-ocr-*.pdf")
	if err != nil {
		return "", fmt.Errorf("scrape: ocr: create temp pdf: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }() //nolint:errcheck // best-effort temp cleanup
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("scrape: ocr: chmod temp pdf: %w", err)
	}
	if _, err := tmp.Write(pdfBytes); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("scrape: ocr: write temp pdf: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("scrape: ocr: close temp pdf: %w", err)
	}

	ocrCtx, cancel := context.WithTimeout(ctx, ocrTimeout)
	defer cancel()

	cmd := exec.CommandContext(ocrCtx, parts[0], parts[1:]...)
	cmd.Env = append(os.Environ(), "MAGPIE_OCR_INPUT="+tmpPath)
	cmd.Stdin = bytes.NewReader(pdfBytes)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("scrape: ocr: stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("scrape: ocr: start %q: %w", parts[0], err)
	}

	out, readErr := io.ReadAll(io.LimitReader(stdout, maxOCROutputBytes))
	// Drain any excess bytes past the cap so the child never blocks on a full pipe.
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if readErr != nil {
		return "", fmt.Errorf("scrape: ocr: read stdout: %w", readErr)
	}
	if waitErr != nil {
		if ocrCtx.Err() != nil {
			return "", fmt.Errorf("scrape: ocr: %q timed out: %w", parts[0], ocrCtx.Err())
		}
		errMsg := strings.TrimSpace(stderr.String())
		if len(errMsg) > 300 {
			errMsg = errMsg[:300] + "…"
		}
		if errMsg != "" {
			return "", fmt.Errorf("scrape: ocr: %q failed: %w: %s", parts[0], waitErr, errMsg)
		}
		return "", fmt.Errorf("scrape: ocr: %q failed: %w", parts[0], waitErr)
	}
	return string(out), nil
}
