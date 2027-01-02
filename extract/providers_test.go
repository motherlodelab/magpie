package extract

import (
	"errors"
	"strings"
	"testing"
)

func TestProviders_CanonicalSet(t *testing.T) {
	want := []struct {
		name       string
		needsKey   bool
		needsOAuth bool
	}{
		{"anthropic", true, false}, {"openai", true, false}, {"ollama", false, false},
		{"openrouter", true, false}, {"codex", false, false},
		{"opencode-go", true, false}, {"opencode-zen", true, false},
		{"gemini", true, false},
		{"google-ai-ultra", false, true}, // Google AI Ultra plan — OAuth flat-rate sibling of gemini
		{"deepseek", true, false}, {"zai", true, false},
		{"zai-coding", true, false}, // the GLM Coding Plan tier — flat-rate sibling of zai
		{"kimi", true, false},
		{"custom", false, false},
		{"groq", true, false},
		{"mistral", true, false},
		{"azure-openai", true, false},
		{"bedrock", false, false},
		{"vertex", false, false},
	}
	got := Providers()
	if len(got) != len(want) {
		t.Fatalf("Providers() len = %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Name != w.name || got[i].NeedsKey != w.needsKey || got[i].NeedsOAuth != w.needsOAuth {
			t.Errorf("Providers()[%d] = {%s key=%v oauth=%v}, want {%s key=%v oauth=%v}",
				i, got[i].Name, got[i].NeedsKey, got[i].NeedsOAuth, w.name, w.needsKey, w.needsOAuth)
		}
		if NeedsOAuth(w.name) != w.needsOAuth {
			t.Errorf("NeedsOAuth(%q) = %v, want %v", w.name, NeedsOAuth(w.name), w.needsOAuth)
		}
	}
	// The seam Providers feeds (help text) must spell the same set.
	if help := strings.Join(ProviderNames(), "|"); help != "anthropic|openai|ollama|openrouter|codex|opencode-go|opencode-zen|gemini|google-ai-ultra|deepseek|zai|zai-coding|kimi|custom|groq|mistral|azure-openai|bedrock|vertex" {
		t.Errorf("ProviderNames() = %q", help)
	}
	// A copy, not the package's own slice: a caller editing it must not
	// fork the registry every other surface derives from.
	got[0].Name = "mutated"
	if Providers()[0].Name != "anthropic" {
		t.Error("Providers() handed out the registry slice, not a copy")
	}
}

func TestBuildExtractor_ConstructsPerProvider(t *testing.T) {
	// MAGPIE_BASE_URL (test-only override) and Ollama host env vars may be
	// set in the shell from unrelated debugging — neutralize them so
	// constructor args assert true.
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")
	log := func(string, TokenUsage) {}
	const session = "run-123"

	t.Run("openai-family", func(t *testing.T) {
		for _, name := range []string{"openai", "ollama", "openrouter", "OpenAI"} {
			a, err := BuildExtractor(name, "k", "m", session, nil, log)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			oa, ok := a.(*OpenAIAdapter)
			if !ok {
				t.Fatalf("%s: type %T, want *OpenAIAdapter", name, a)
			}
			if oa.Log == nil {
				t.Errorf("%s: Log not attached — llm_calls rows would be lost", name)
			}
			// ollama is the local daemon: its prompts (page text) must
			// never go to api.openai.com, the OpenAI adapter's default.
			if name == "ollama" && oa.BaseURL != "http://127.0.0.1:11434/v1" {
				t.Errorf("ollama baseURL = %q, want the local daemon", oa.BaseURL)
			}
			if name == "openrouter" {
				if oa.BaseURL != "https://openrouter.ai/api/v1" {
					t.Errorf("openrouter baseURL = %q", oa.BaseURL)
				}
				if oa.Provider != "openrouter" {
					t.Errorf("openrouter Provider = %q", oa.Provider)
				}
				if oa.ExtraHeaders["X-Title"] != "magpie" {
					t.Error("openrouter: X-Title header not set")
				}
				prov, _ := oa.BodyExtra["provider"].(map[string]any)
				if prov["require_parameters"] != true {
					t.Error("openrouter: require_parameters routing missing — schema would be a hint")
				}
			}
		}
	})
	t.Run("anthropic", func(t *testing.T) {
		a, err := BuildExtractor("anthropic", "k", "m", session, nil, log)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := a.(*AnthropicAdapter); !ok {
			t.Fatalf("type %T, want *AnthropicAdapter", a)
		}
	})
	// Phase CC: four OpenAI-compatible vendors, each at its own base URL so
	// page text never lands on another vendor's API, each logging its own id
	// so llm_calls attributes spend to the real provider. No ExtraHeaders
	// (no Referer/X-Title equivalent) and no BodyExtra (no routing knob) —
	// the openrouter-only knobs must not leak onto them.
	t.Run("openai-compatible-vendors", func(t *testing.T) {
		for _, tc := range []struct {
			name, baseURL  string
			jsonObjectOnly bool
		}{
			{"gemini", "https://generativelanguage.googleapis.com/v1beta/openai", false},
			{"deepseek", "https://api.deepseek.com", true},
			{"zai", "https://api.z.ai/api/paas/v4", true},
			{"Kimi", "https://api.moonshot.ai/v1", false},               // raw flag casing normalizes
			{"zai-coding", "https://api.z.ai/api/coding/paas/v4", true}, // the Coding Plan endpoint, json_object-only like zai
		} {
			a, err := BuildExtractor(tc.name, "k", "m", session, nil, log)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			oa, ok := a.(*OpenAIAdapter)
			if !ok {
				t.Fatalf("%s: type %T, want *OpenAIAdapter", tc.name, a)
			}
			if oa.BaseURL != tc.baseURL {
				t.Errorf("%s baseURL = %q, want %q", tc.name, oa.BaseURL, tc.baseURL)
			}
			if want := strings.ToLower(tc.name); oa.Provider != want {
				t.Errorf("%s Provider = %q, want %q (ExtractResult.Provider and CostFor would see openai)", tc.name, oa.Provider, want)
			}
			if oa.JSONObjectOnly != tc.jsonObjectOnly {
				t.Errorf("%s JSONObjectOnly = %v, want %v", tc.name, oa.JSONObjectOnly, tc.jsonObjectOnly)
			}
			if oa.Log == nil {
				t.Errorf("%s: Log not attached — llm_calls rows would be lost", tc.name)
			}
			if len(oa.ExtraHeaders) != 0 || len(oa.BodyExtra) != 0 {
				t.Errorf("%s: openrouter-only knobs leaked: ExtraHeaders=%v BodyExtra=%v", tc.name, oa.ExtraHeaders, oa.BodyExtra)
			}
			if oa.SessionID != "" {
				t.Errorf("%s: SessionID = %q, want empty (only Zen/Go bill by session header)", tc.name, oa.SessionID)
			}
			if got := oa.Name(); got != strings.ToLower(tc.name) {
				t.Errorf("%s Name() = %q", tc.name, got)
			}
		}
		// Every new row is a keyed one, so a keyless run fails closed
		// (exit 7) instead of silently spending or defaulting.
		for _, name := range []string{"gemini", "deepseek", "zai", "kimi", "zai-coding"} {
			if !NeedsAPIKey(name) {
				t.Errorf("NeedsAPIKey(%q) = false, want true", name)
			}
		}
	})
	t.Run("zen-routing-and-session", func(t *testing.T) {
		// opencode-zen (credits) + a /messages model → Anthropic-shaped.
		a, err := BuildExtractor("opencode-zen", "k", "claude-sonnet-4", session, nil, log)
		if err != nil {
			t.Fatal(err)
		}
		an, ok := a.(*AnthropicAdapter)
		if !ok {
			t.Fatalf("zen+anthropic model: type %T, want Anthropic leg", a)
		}
		if an.BaseURL != "https://opencode.ai/zen/v1" {
			t.Errorf("zen base = %q", an.BaseURL)
		}
		if an.SessionID != session {
			t.Errorf("zen SessionID = %q, want %q (x-opencode-session billing header)", an.SessionID, session)
		}
		if an.ExtraHeaders["User-Agent"] != MagpieUA {
			t.Error("zen: session UA header not set")
		}
		// opencode-go (flat plan) + a /chat/completions model → OpenAI-shaped.
		a, err = BuildExtractor("opencode-go", "k", "gpt-x", session, nil, log)
		if err != nil {
			t.Fatal(err)
		}
		oa, ok := a.(*OpenAIAdapter)
		if !ok {
			t.Fatalf("go+openai model: type %T, want OpenAI leg", a)
		}
		if oa.BaseURL != "https://opencode.ai/zen/go/v1" {
			t.Errorf("go base = %q, want the Go (flat-plan) URL", oa.BaseURL)
		}
		if oa.SessionID != session {
			t.Errorf("go SessionID = %q, want %q", oa.SessionID, session)
		}
	})
	// Codex Preflight shells out to the codex binary. PATH is emptied so
	// the binary is guaranteed absent on any machine — an assertion that
	// loosens when the binary IS installed would be an environment flake,
	// and flakes are bugs. The contract: loud wrapped error, never silent,
	// never a panic.
	t.Run("codex-never-silent", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		a, err := BuildExtractor("codex", "", "m", session, nil, log)
		if err == nil {
			t.Fatalf("codex with no binary on PATH built %T — preflight skipped?", a)
		}
		if !strings.Contains(err.Error(), "codex") {
			t.Errorf("codex error should name the CLI: %v", err)
		}
	})
	t.Run("google-ai-ultra", func(t *testing.T) {
		a, err := BuildExtractor("google-ai-ultra", "", "gemini-3.5-flash-lite", session, nil, log)
		if err != nil {
			t.Fatalf("google-ai-ultra: %v", err)
		}
		ga, ok := a.(*GoogleUltraAdapter)
		if !ok {
			t.Fatalf("type %T, want *GoogleUltraAdapter", a)
		}
		if ga.Name() != "google-ai-ultra" {
			t.Errorf("Name() = %q, want google-ai-ultra", ga.Name())
		}
		if ga.Log == nil {
			t.Error("google-ai-ultra: Log not attached")
		}
		if NeedsAPIKey("google-ai-ultra") {
			t.Error("NeedsAPIKey(google-ai-ultra) = true, want false")
		}
		if !NeedsOAuth("google-ai-ultra") {
			t.Error("NeedsOAuth(google-ai-ultra) = false, want true")
		}
		if _, _, err := ga.PromptText(t.Context(), "sys", "hi"); !errors.Is(err, ErrNotSignedIn) {
			t.Errorf("PromptText without store = %v, want ErrNotSignedIn", err)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		_, err := BuildExtractor("gpt5-turbo", "k", "m", session, nil, log)
		if !errors.Is(err, ErrUnknownProvider) {
			t.Fatalf("err = %v, want ErrUnknownProvider", err)
		}
		// US-10: a typo names the full valid set, in canonical order, so the
		// mistake self-corrects — and it is the registry's own spelling.
		want := strings.Join(ProviderNames(), "|")
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should name the valid set %q: %v", want, err)
		}
		if !strings.Contains(err.Error(), "\"gpt5-turbo\"") {
			t.Errorf("error should echo the typo: %v", err)
		}
	})
}

func TestBuildExtractor_OllamaHostOnlyOllama(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")

	const remote = "http://gpu-box:11434"
	a, err := BuildExtractorWith(BuildOptions{
		Provider:   "ollama",
		Model:      "llama3.1",
		OllamaHost: remote,
	})
	if err != nil {
		t.Fatalf("ollama with OllamaHost: %v", err)
	}
	oa, ok := a.(*OpenAIAdapter)
	if !ok {
		t.Fatalf("ollama type = %T, want *OpenAIAdapter", a)
	}
	if oa.BaseURL != "http://gpu-box:11434/v1" {
		t.Errorf("ollama BaseURL = %q, want %q", oa.BaseURL, "http://gpu-box:11434/v1")
	}

	// Explicit OllamaHost must beat ambient MAGPIE_BASE_URL for ollama.
	t.Setenv("MAGPIE_BASE_URL", "http://global-override:9999/v1")
	a2, err := BuildExtractorWith(BuildOptions{
		Provider:   "ollama",
		Model:      "llama3.1",
		OllamaHost: remote,
	})
	if err != nil {
		t.Fatalf("ollama with OllamaHost + MAGPIE_BASE_URL: %v", err)
	}
	if oa2 := a2.(*OpenAIAdapter); oa2.BaseURL != "http://gpu-box:11434/v1" {
		t.Errorf("ollama BaseURL with MAGPIE_BASE_URL = %q, want %q", oa2.BaseURL, "http://gpu-box:11434/v1")
	}
	t.Setenv("MAGPIE_BASE_URL", "")

	// Other providers must remain completely unaffected by OllamaHost.
	for _, tc := range []struct {
		provider string
		wantBase string
	}{
		{"openai", "https://api.openai.com/v1"},
		{"openrouter", "https://openrouter.ai/api/v1"},
		{"gemini", "https://generativelanguage.googleapis.com/v1beta/openai"},
		{"deepseek", "https://api.deepseek.com"},
		{"zai", "https://api.z.ai/api/paas/v4"},
		{"zai-coding", "https://api.z.ai/api/coding/paas/v4"},
		{"kimi", "https://api.moonshot.ai/v1"},
	} {
		got, err := BuildExtractorWith(BuildOptions{
			Provider:   tc.provider,
			APIKey:     "k",
			Model:      "m",
			OllamaHost: remote,
		})
		if err != nil {
			t.Fatalf("%s with OllamaHost: %v", tc.provider, err)
		}
		if oa := got.(*OpenAIAdapter); oa.BaseURL != tc.wantBase {
			t.Errorf("%s BaseURL = %q, want %q (OllamaHost leaked)", tc.provider, oa.BaseURL, tc.wantBase)
		}
	}

	an, err := BuildExtractorWith(BuildOptions{
		Provider:   "anthropic",
		APIKey:     "k",
		Model:      "m",
		OllamaHost: remote,
	})
	if err != nil {
		t.Fatalf("anthropic with OllamaHost: %v", err)
	}
	if aa := an.(*AnthropicAdapter); aa.BaseURL != "https://api.anthropic.com" {
		t.Errorf("anthropic BaseURL = %q, want https://api.anthropic.com (OllamaHost leaked)", aa.BaseURL)
	}
}

func TestBuildExtractor_OllamaHostPathNormalised(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"http://h:11434", "http://h:11434/v1"},
		{"http://h:11434/", "http://h:11434/v1"},
		{"http://h:11434/v1", "http://h:11434/v1"},
		{"http://h:11434/v1/", "http://h:11434/v1"},
		{"https://ollama.internal", "https://ollama.internal/v1"},
		{"https://ollama.internal:443/v1", "https://ollama.internal:443/v1"},
	} {
		a, err := BuildExtractorWith(BuildOptions{
			Provider:   "ollama",
			Model:      "llama3.1",
			OllamaHost: tc.in,
		})
		if err != nil {
			t.Fatalf("OllamaHost=%q: %v", tc.in, err)
		}
		if oa := a.(*OpenAIAdapter); oa.BaseURL != tc.want {
			t.Errorf("OllamaHost=%q -> BaseURL=%q, want %q", tc.in, oa.BaseURL, tc.want)
		}
	}
}

func TestBuildExtractor_OllamaHostBadPath(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")

	for _, tc := range []struct {
		in       string
		wantPart string
	}{
		{"http://h/custom", "/custom"},
		{"http://h:11434/api/v1", "/api/v1"},
		{"http://h:11434/v1/chat", "/v1/chat"},
		{"ftp://h:11434", "http://"},
		{"not-a-url", "http://"},
	} {
		_, err := BuildExtractorWith(BuildOptions{
			Provider:   "ollama",
			Model:      "llama3.1",
			OllamaHost: tc.in,
		})
		if err == nil {
			t.Fatalf("OllamaHost=%q: got nil error, want error", tc.in)
		}
		if !errors.Is(err, ErrInvalidOllamaHost) {
			t.Errorf("OllamaHost=%q: err=%v, want errors.Is(ErrInvalidOllamaHost)", tc.in, err)
		}
		if !strings.Contains(err.Error(), tc.wantPart) {
			t.Errorf("OllamaHost=%q: err=%q, want substring %q", tc.in, err.Error(), tc.wantPart)
		}
	}
}
