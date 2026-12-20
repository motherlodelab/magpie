package cli

import (
	"math"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/config"
	"github.com/zalando/go-keyring"
)

// Phase CC — the four OpenAI-compatible vendors (gemini, deepseek, zai,
// kimi) through the CLI seam: the exit-7 key gate, llm_calls identity and
// cost, and the --max-cost ceiling. Each test dials a recording fake via
// MAGPIE_BASE_URL (the adapters' test-only override); no key, network or
// subprocess is involved.

// ccProviders is the phase-CC table with the env var the key gate must name
// and the price row the run must book (USD per 1M in/out), literal so the
// test pins the contract rather than the helpers it checks.
var ccProviders = []struct {
	provider, env, model string
	priceIn, priceOut    float64
}{
	{"gemini", "MAGPIE_GEMINI_API_KEY", "gemini-3.8-flash", 1.50, 7.50},
	{"deepseek", "MAGPIE_DEEPSEEK_API_KEY", "deepseek-flash", 0.30, 1.20},
	{"zai", "MAGPIE_ZAI_API_KEY", "glm-5.4", 1.40, 4.40},
	{"kimi", "MAGPIE_KIMI_API_KEY", "kimi-k3.1-pro", 2.00, 10.00},
}

// TestCC_MissingKeyExit7 — US-4: a keyless run fails loudly with exit 7
// and names the exact env var, so setup is self-explanatory.
func TestCC_MissingKeyExit7(t *testing.T) {
	for _, tc := range ccProviders {
		t.Run(tc.provider, func(t *testing.T) {
			testEnv(t, "cache.db")
			keyring.MockInit() // no stored key, whatever an earlier test left in the mock
			t.Setenv("MAGPIE_API_KEY", "")
			t.Setenv(tc.env, "")
			err := scrapeOne(t, tc.provider, tc.model)
			if codeOf(err) != 7 {
				t.Fatalf("exit = %d, want 7 (err=%v)", codeOf(err), err)
			}
			if !strings.Contains(err.Error(), tc.env) {
				t.Errorf("error = %q, want it to name %s", err.Error(), tc.env)
			}
			if !strings.Contains(err.Error(), "config set-key "+tc.provider) {
				t.Errorf("error = %q, want the set-key hint for %s", err.Error(), tc.provider)
			}
		})
	}
}

// TestCC_MissingKey_GenericHintOutsideRegistry — the exact-name hint is
// for registry ids only: a provider the pipeline names but the registry
// does not know (the auto dispatcher's own id, a typo) gets the generic
// form, byte for byte the historical text — never a variable nothing reads
// from. Pinned exactly, since the exact form also contains "set-key".
func TestCC_MissingKey_GenericHintOutsideRegistry(t *testing.T) {
	const generic = "set via --api-key flag, MAGPIE_* env, or `magpie config set-key`"
	for _, p := range []string{"", "auto", "wat"} {
		if h := setKeyHint(p); h != generic {
			t.Errorf("setKeyHint(%q) = %q, want the generic hint %q", p, h, generic)
		}
	}
	// Raw flag casing resolves to the canonical id in both the variable and
	// the set-key command.
	if h := setKeyHint("DeepSeek"); h != "set via --api-key flag, MAGPIE_DEEPSEEK_API_KEY env, or `magpie config set-key deepseek`" {
		t.Errorf("setKeyHint(DeepSeek) = %q", h)
	}
}

// TestCC_CostRows — US-3: the llm_calls row carries the real provider id
// (never the adapter's default, openai) and the default model's table cost.
func TestCC_CostRows(t *testing.T) {
	for _, tc := range ccProviders {
		t.Run(tc.provider, func(t *testing.T) {
			dbPath := testEnv(t, "cache.db")
			srv, fp := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
			t.Setenv("MAGPIE_BASE_URL", srv.URL)
			t.Setenv(tc.env, "test-key")
			if err := scrapeOne(t, tc.provider, tc.model); err != nil {
				t.Fatalf("scrape: %v", err)
			}
			if fp.callCount() != 1 {
				t.Errorf("provider hits = %d, want 1", fp.callCount())
			}
			if h := fp.lastHeader("Authorization"); h != "Bearer test-key" {
				t.Errorf("Authorization = %q", h)
			}
			db := mustOpenDB(t, dbPath)
			calls, err := db.LLMCalls("")
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 {
				t.Fatalf("llm_calls rows = %d, want 1 (%+v)", len(calls), calls)
			}
			c := calls[0]
			if c.Provider != tc.provider {
				t.Errorf("llm_calls.provider = %q, want %q (spend booked to the wrong vendor)", c.Provider, tc.provider)
			}
			if c.Model != tc.model || c.Purpose != "extract" {
				t.Errorf("llm_calls row = %+v, want model %s purpose extract", c, tc.model)
			}
			// The fake envelope reports 100 prompt / 10 completion tokens.
			want := 100.0/1e6*tc.priceIn + 10.0/1e6*tc.priceOut
			if math.Abs(c.USDEstimate-want) > 1e-12 {
				t.Errorf("usd_estimate = %v, want %v from the price table", c.USDEstimate, want)
			}
		})
	}
}

// TestCC_MaxCost_Metered — US-9: the ceiling meters the new providers —
// a tiny --max-cost aborts before the call with exit 6 and zero hits
// (no flat-rate exemption: all four are pay-as-you-go).
func TestCC_MaxCost_Metered(t *testing.T) {
	for _, tc := range ccProviders {
		t.Run(tc.provider, func(t *testing.T) {
			testEnv(t, "cache.db")
			srv, fp := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
			t.Setenv("MAGPIE_BASE_URL", srv.URL)
			t.Setenv(tc.env, "test-key")
			t.Setenv("MAGPIE_MAX_COST", "0.000001")
			err := scrapeOne(t, tc.provider, tc.model)
			if codeOf(err) != 6 {
				t.Fatalf("exit = %d, want 6 (err=%v)", codeOf(err), err)
			}
			if fp.callCount() != 0 {
				t.Errorf("provider hits = %d, want 0 (aborted pre-call)", fp.callCount())
			}
		})
	}
}

// TestCC_DefaultsAreRegistryWide — every new provider has a default model
// (so `--provider x` alone works) and the default is what the scrape ran
// with above; the table in this file matches config.DefaultModel.
func TestCC_DefaultsAreRegistryWide(t *testing.T) {
	for _, tc := range ccProviders {
		if got := config.DefaultModel(tc.provider); got != tc.model {
			t.Errorf("DefaultModel(%q) = %q, want %q (test table drifted)", tc.provider, got, tc.model)
		}
	}
}
