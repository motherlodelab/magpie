package extract_test

import (
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

// TestPriceTable_SpotCheck pins one row per vendor against the number read
// off that vendor's pricing page on 2026-12-20 (extract/prices.go). A drift
// here is a data change: re-confirm the page, then edit both together.
func TestPriceTable_SpotCheck(t *testing.T) {
	for _, tc := range []struct {
		model   string
		in, out float64
	}{
		{"gpt-5.2", 1.75, 14.00},           // OpenAI, Standard tier
		{"claude-opus-5-5", 4.00, 20.00},   // Anthropic
		{"gemini-4-carbon", 4.00, 20.00},   // Google
		{"deepseek-v4-pro", 1.74, 3.96},    // DeepSeek peak ∨ Zen, per component
		{"glm-5.3-flashx", 0.37, 1.25},     // z.ai
		{"kimi-k3", 3.00, 15.00},           // Kimi
		{"openai/gpt-4o-mini", 0.15, 0.60}, // OpenRouter's fallback row
		{"qwen3.8-max", 2.00, 6.00},        // Zen-only id
	} {
		if in := extract.InputPrice(tc.model); in != tc.in {
			t.Errorf("InputPrice(%q) = %v, want %v", tc.model, in, tc.in)
		}
		if out := extract.EstimateCost(tc.model, 0, 1_000_000); out != tc.out {
			t.Errorf("EstimateCost(%q, 0, 1M) = %v, want the output rate %v", tc.model, out, tc.out)
		}
	}
}

// TestProviderPricing — the per-provider view a tooltip shows: every
// registry provider has one, its rows agree with the lookup the run books
// (InputPrice / EstimateCost), and the billing kinds match how CostFor
// treats the provider (flat and local book 0; OpenRouter books usage.cost).
func TestProviderPricing(t *testing.T) {
	for _, p := range extract.ProviderNames() {
		pr := extract.ProviderPricing(p)
		if pr.Note == "" {
			t.Errorf("ProviderPricing(%q).Note is empty — the tooltip's first line", p)
		}
		switch pr.Billing {
		case extract.BillingMetered:
			if len(pr.Models) == 0 {
				t.Errorf("ProviderPricing(%q): metered with no priced models", p)
			}
			for _, m := range pr.Models {
				if m.In != extract.InputPrice(m.Model) || m.Out != extract.EstimateCost(m.Model, 0, 1_000_000) {
					t.Errorf("ProviderPricing(%q) row %s = %v/%v, but the run books %v/%v", p, m.Model, m.In, m.Out,
						extract.InputPrice(m.Model), extract.EstimateCost(m.Model, 0, 1_000_000))
				}
			}
			if extract.IsFlatRateProvider(p) || !extract.NeedsAPIKey(p) {
				t.Errorf("ProviderPricing(%q) = metered, but CostFor books it as flat/local", p)
			}
		case extract.BillingFlat:
			if !extract.IsFlatRateProvider(p) || len(pr.Models) != 0 {
				t.Errorf("ProviderPricing(%q) = flat with %d models, want flat and none (nothing is booked per call)", p, len(pr.Models))
			}
		case extract.BillingLocal:
			if extract.NeedsAPIKey(p) || len(pr.Models) != 0 {
				t.Errorf("ProviderPricing(%q) = local, but it needs a key or lists %d models", p, len(pr.Models))
			}
		case extract.BillingUsage:
			if p != "openrouter" {
				t.Errorf("ProviderPricing(%q) = usage; only OpenRouter reports per-call cost", p)
			}
		default:
			t.Errorf("ProviderPricing(%q).Billing = %q, not a known kind", p, pr.Billing)
		}
	}
	// The copy is the caller's: editing it must not fork the package data.
	pr := extract.ProviderPricing("zai")
	pr.Models[0].In = -1
	if extract.ProviderPricing("zai").Models[0].In <= 0 {
		t.Error("ProviderPricing handed out the package's own slice")
	}
	if got := extract.ProviderPricing("ZAI").Billing; got != extract.BillingMetered {
		t.Errorf("ProviderPricing is case-sensitive: ZAI → %q", got)
	}
	if got := extract.ProviderPricing("no-such-provider").Billing; got != "unknown" {
		t.Errorf("ProviderPricing(unknown).Billing = %q, want unknown", got)
	}
	u := extract.ProviderPricing("google-ai-ultra")
	if u.Billing != extract.BillingFlat || len(u.Models) != 0 || !strings.Contains(u.Note, "Unpaid Services") {
		t.Errorf("ProviderPricing(google-ai-ultra) = %+v, want flat, nil models, Unpaid Services note", u)
	}
}
