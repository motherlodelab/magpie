package scrape

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

// tinyPNG is a valid 1x1 transparent PNG.
var tinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func visionTestSchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(`{
		"type": "object",
		"properties": {"total": {"type": "string"}},
		"required": ["total"],
		"additionalProperties": false
	}`))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	return sch
}

type stubVisionExtractor struct {
	calls   atomic.Int32
	lastIn  extract.ExtractInput
	record  map[string]any
	logCall func(purpose string, u extract.TokenUsage)
}

func (s *stubVisionExtractor) Name() string { return "openai" }

func (s *stubVisionExtractor) Extract(_ context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	s.calls.Add(1)
	s.lastIn = in
	u := extract.TokenUsage{PromptTokens: 250, CompletionTokens: 30, USDEstimate: 0.0012}
	if s.logCall != nil {
		purpose := in.Purpose
		if purpose == "" {
			purpose = "extract"
		}
		s.logCall(purpose, u)
	}
	raw, err := json.Marshal(s.record)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{
		Record:   s.record,
		Raw:      raw,
		Usage:    u,
		Provider: "openai",
		Model:    "gpt-4o-mini",
		Attempts: 1,
	}, nil
}

func TestVision_OptionsValidation(t *testing.T) {
	t.Parallel()
	sch := visionTestSchema(t)

	// --vision without schema rejected (exit 2).
	err := ValidateOptions(Options{Vision: true})
	var oe *OptionsError
	if !errors.As(err, &oe) {
		t.Fatalf("ValidateOptions(Vision without schema) = %v, want *OptionsError", err)
	}
	if ExitCode(err) != 2 {
		t.Errorf("ExitCode = %d, want 2", ExitCode(err))
	}

	// --vision + --page-format screenshot rejected.
	err = ValidateOptions(Options{Vision: true, Schema: sch, PageFormat: "screenshot"})
	if !errors.As(err, &oe) {
		t.Fatalf("ValidateOptions(Vision + screenshot) = %v, want *OptionsError", err)
	}

	// --vision-pages 25 rejected (cap 20).
	err = ValidateOptions(Options{Vision: true, Schema: sch, MaxVisionPages: 25})
	if !errors.As(err, &oe) {
		t.Fatalf("ValidateOptions(MaxVisionPages=25) = %v, want *OptionsError", err)
	}

	// --vision-pages -1 rejected.
	err = ValidateOptions(Options{Vision: true, Schema: sch, MaxVisionPages: -1})
	if !errors.As(err, &oe) {
		t.Fatalf("ValidateOptions(MaxVisionPages=-1) = %v, want *OptionsError", err)
	}

	// Valid --vision with schema accepted.
	if err := ValidateOptions(Options{Vision: true, Schema: sch, MaxVisionPages: 5}); err != nil {
		t.Fatalf("ValidateOptions(valid vision) = %v, want nil", err)
	}
}

func TestVision_PDFRasterization_WithStubCmd(t *testing.T) {
	sch := visionTestSchema(t)
	db := openTestDB(t)

	// Seed a selector cache entry for example.com to prove --vision bypasses cache.
	if err := db.PutSelectors("example.com", selector.SchemaHash(sch), `{"version":1,"fields":{"total":{"css":"h1"}}}`, 1); err != nil {
		t.Fatalf("PutSelectors: %v", err)
	}

	// Stub rasterizer writes 2 minimal valid PNGs to the output prefix ($2).
	pngB64 := base64.StdEncoding.EncodeToString(tinyPNG)
	stubScript := writeExecScript(t, "fake-pdftoppm.sh", fmt.Sprintf(`#!/bin/sh
out="$2"
printf '%%s' %q | base64 -d > "${out}-1.png"
printf '%%s' %q | base64 -d > "${out}-2.png"
`, pngB64, pngB64))

	stubEx := &stubVisionExtractor{record: map[string]any{"total": "$420.00"}}
	res, err := Run(t.Context(), Deps{
		DB:      db,
		Fetcher: staticPDFStub{body: buildScannedPDF(), ct: "application/pdf"},
		APIKeyFor: func(string) string {
			return "sk-test"
		},
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, runID string) (extract.Extractor, error) {
			stubEx.logCall = func(purpose string, u extract.TokenUsage) {
				if err := db.LogLLMCall(runID, store.LLMCall{
					Provider: "openai", Model: "gpt-4o-mini", Purpose: purpose,
					PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, USDEstimate: u.USDEstimate,
				}); err != nil {
					t.Errorf("LogLLMCall: %v", err)
				}
			}
			return stubEx, nil
		},
	}, "https://example.com/scanned.pdf", Options{
		Schema:       sch,
		Render:       "static",
		Provider:     "openai",
		Model:        "gpt-4o-mini",
		UseCache:     true, // must be bypassed by Vision: true
		Vision:       true,
		PDFRasterCmd: stubScript,
	})
	if err != nil {
		t.Fatalf("Run(Vision PDF): %v", err)
	}
	if res.FromCache {
		t.Error("expected FromCache == false when Vision is true")
	}
	if stubEx.calls.Load() != 1 {
		t.Fatalf("extractor calls = %d, want 1", stubEx.calls.Load())
	}
	if len(stubEx.lastIn.Images) != 2 {
		t.Fatalf("len(in.Images) = %d, want 2", len(stubEx.lastIn.Images))
	}
	if stubEx.lastIn.Purpose != "vision_extract" {
		t.Errorf("in.Purpose = %q, want vision_extract", stubEx.lastIn.Purpose)
	}
	if res.Record["total"] != "$420.00" {
		t.Errorf("Record = %v, want total=$420.00", res.Record)
	}
	// Verify llm_calls recorded the vision_extract call.
	info, err := db.GetRun(res.RunID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if info.PromptTokens != 250 || info.CompletionTokens != 30 {
		t.Errorf("logged tokens = %d/%d, want 250/30", info.PromptTokens, info.CompletionTokens)
	}
}

func TestVision_MissingRasterizer_ActionableError(t *testing.T) {
	sch := visionTestSchema(t)
	db := openTestDB(t)
	t.Setenv("MAGPIE_OCR_CMD", "")
	t.Setenv("MAGPIE_PDF_RASTER_CMD", "")
	// Point PATH to an empty temp dir so default pdftoppm is guaranteed missing.
	t.Setenv("PATH", t.TempDir())

	stubEx := &stubVisionExtractor{record: map[string]any{"total": "$1"}}
	_, err := Run(t.Context(), Deps{
		DB:        db,
		Fetcher:   staticPDFStub{body: buildScannedPDF(), ct: "application/pdf"},
		APIKeyFor: func(string) string { return "sk-test" },
		ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
			return stubEx, nil
		},
	}, "https://example.com/scanned.pdf", Options{
		Schema:   sch,
		Render:   "static",
		Provider: "openai",
		Model:    "gpt-4o-mini",
		Vision:   true,
	})
	if err == nil {
		t.Fatal("expected error when pdftoppm is missing")
	}
	msg := err.Error()
	if !strings.Contains(msg, "pdftoppm") || !strings.Contains(msg, "MAGPIE_OCR_CMD") {
		t.Errorf("error %q must name both pdftoppm and MAGPIE_OCR_CMD", msg)
	}
	if stubEx.calls.Load() != 0 {
		t.Errorf("extractor should not be called when rasterizer is missing (calls=%d)", stubEx.calls.Load())
	}
}

func TestVision_WebPageScreenshot_AndSizeCap(t *testing.T) {
	sch := visionTestSchema(t)
	db := openTestDB(t)
	htmlBody := []byte(`<!doctype html><html><head><title>Invoice</title></head><body><main><p>` + strings.Repeat("invoice detail word ", 60) + `</p></main></body></html>`)

	t.Run("captures_png", func(t *testing.T) {
		oldShot := visionScreenshot
		visionScreenshot = func(_ context.Context, _ string, _ Options) ([]byte, error) {
			return tinyPNG, nil
		}
		t.Cleanup(func() { visionScreenshot = oldShot })

		stubEx := &stubVisionExtractor{record: map[string]any{"total": "$99.00"}}
		res, err := Run(t.Context(), Deps{
			DB:        db,
			Fetcher:   staticPDFStub{body: htmlBody, ct: "text/html"},
			APIKeyFor: func(string) string { return "sk-test" },
			ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
				return stubEx, nil
			},
		}, "https://example.com/invoice", Options{
			Schema:   sch,
			Render:   "static",
			Provider: "openai",
			Model:    "gpt-4o-mini",
			Vision:   true,
		})
		if err != nil {
			t.Fatalf("Run(Vision HTML): %v", err)
		}
		if len(stubEx.lastIn.Images) != 1 || stubEx.lastIn.Images[0].MediaType != "image/png" {
			t.Fatalf("Images = %+v, want 1 image/png", stubEx.lastIn.Images)
		}
		if res.Record["total"] != "$99.00" {
			t.Errorf("Record = %v, want total=$99.00", res.Record)
		}
	})

	t.Run("rejects_oversized_png", func(t *testing.T) {
		oldShot := visionScreenshot
		visionScreenshot = func(_ context.Context, _ string, _ Options) ([]byte, error) {
			return make([]byte, MaxVisionImageBytes+1), nil
		}
		t.Cleanup(func() { visionScreenshot = oldShot })

		stubEx := &stubVisionExtractor{record: map[string]any{"total": "$99.00"}}
		_, err := Run(t.Context(), Deps{
			DB:        db,
			Fetcher:   staticPDFStub{body: htmlBody, ct: "text/html"},
			APIKeyFor: func(string) string { return "sk-test" },
			ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
				return stubEx, nil
			},
		}, "https://example.com/invoice", Options{
			Schema:   sch,
			Render:   "static",
			Provider: "openai",
			Model:    "gpt-4o-mini",
			Vision:   true,
		})
		if err == nil || !strings.Contains(err.Error(), "4 MiB") {
			t.Fatalf("err = %v, want error mentioning 4 MiB cap", err)
		}
	})
}
