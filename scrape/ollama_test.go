package scrape

import (
	"errors"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

func TestOllamaHostResolutionOrder(t *testing.T) {
	// Precedence: cfg.OllamaHost > MAGPIE_OLLAMA_HOST > OLLAMA_HOST > MAGPIE_BASE_URL > default.
	tests := []struct {
		name          string
		cfgHost       string
		magpieEnv     string
		ollamaEnv     string
		baseURLEnv    string
		wantResolved  string // passed to extract.BuildOptions.OllamaHost
		wantEffective string // effective BaseURL on *extract.OpenAIAdapter and EffectiveOllamaURL
	}{
		{
			name:          "config beats all env vars",
			cfgHost:       "http://cfg-host:11434",
			magpieEnv:     "http://magpie-env:11434",
			ollamaEnv:     "http://ollama-env:11434",
			baseURLEnv:    "http://base-url:11434/v1",
			wantResolved:  "http://cfg-host:11434/v1",
			wantEffective: "http://cfg-host:11434/v1",
		},
		{
			name:          "MAGPIE_OLLAMA_HOST beats OLLAMA_HOST and MAGPIE_BASE_URL",
			magpieEnv:     "http://magpie-env:11434/",
			ollamaEnv:     "http://ollama-env:11434",
			baseURLEnv:    "http://base-url:11434/v1",
			wantResolved:  "http://magpie-env:11434/v1",
			wantEffective: "http://magpie-env:11434/v1",
		},
		{
			name:          "OLLAMA_HOST beats MAGPIE_BASE_URL",
			ollamaEnv:     "http://ollama-env:11434/v1",
			baseURLEnv:    "http://base-url:11434/v1",
			wantResolved:  "http://ollama-env:11434/v1",
			wantEffective: "http://ollama-env:11434/v1",
		},
		{
			name:          "MAGPIE_BASE_URL beats literal default when no ollama host configured",
			baseURLEnv:    "http://base-url:11434/v1",
			wantResolved:  "",
			wantEffective: "http://base-url:11434/v1",
		},
		{
			name:          "literal default when nothing configured",
			wantResolved:  "",
			wantEffective: "http://127.0.0.1:11434/v1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MAGPIE_OLLAMA_HOST", tc.magpieEnv)
			t.Setenv("OLLAMA_HOST", tc.ollamaEnv)
			t.Setenv("MAGPIE_BASE_URL", tc.baseURLEnv)

			gotResolved, err := ResolveOllamaHost(tc.cfgHost)
			if err != nil {
				t.Fatalf("ResolveOllamaHost(%q): %v", tc.cfgHost, err)
			}
			if gotResolved != tc.wantResolved {
				t.Errorf("ResolveOllamaHost = %q, want %q", gotResolved, tc.wantResolved)
			}

			gotEffective, err := EffectiveOllamaURL(tc.cfgHost)
			if err != nil {
				t.Fatalf("EffectiveOllamaURL(%q): %v", tc.cfgHost, err)
			}
			if gotEffective != tc.wantEffective {
				t.Errorf("EffectiveOllamaURL = %q, want %q", gotEffective, tc.wantEffective)
			}

			ex, err := extract.BuildExtractorWith(extract.BuildOptions{
				Provider:   "ollama",
				Model:      "llama3.1",
				OllamaHost: gotResolved,
			})
			if err != nil {
				t.Fatalf("BuildExtractorWith: %v", err)
			}
			oa := ex.(*extract.OpenAIAdapter)
			if oa.BaseURL != tc.wantEffective {
				t.Errorf("adapter BaseURL = %q, want %q", oa.BaseURL, tc.wantEffective)
			}
		})
	}

	t.Run("bad path yields OptionsError and exit 2", func(t *testing.T) {
		t.Setenv("MAGPIE_OLLAMA_HOST", "")
		t.Setenv("OLLAMA_HOST", "http://h/custom")
		t.Setenv("MAGPIE_BASE_URL", "")

		_, err := ResolveOllamaHost("")
		if err == nil {
			t.Fatal("expected error for bad path, got nil")
		}
		var oe *OptionsError
		if !errors.As(err, &oe) {
			t.Errorf("err = %T (%v), want *OptionsError", err, err)
		}
		if ExitCode(err) != 2 {
			t.Errorf("ExitCode(err) = %d, want 2", ExitCode(err))
		}
		if !strings.Contains(err.Error(), "/custom") {
			t.Errorf("err = %q, want path /custom named", err.Error())
		}

		// ValidateOptions catches it pre-I/O for ollama, not for openai.
		if verr := ValidateOptions(Options{Provider: "ollama"}); !errors.As(verr, &oe) {
			t.Errorf("ValidateOptions(ollama) = %v, want *OptionsError", verr)
		}
		if verr := ValidateOptions(Options{Provider: "openai", OllamaHost: "http://h/custom"}); verr != nil {
			t.Errorf("ValidateOptions(openai) = %v, want nil (non-ollama unaffected)", verr)
		}
	})
}
