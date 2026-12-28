package scrape_test

import (
	"errors"
	"testing"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
)

func TestOllamaHost_UserinfoRejectedAndSchemelessEnvAccepted(t *testing.T) {
	if _, err := extract.NormalizeOllamaHost("http://user:pass@127.0.0.1:11434"); !errors.Is(err, extract.ErrInvalidOllamaHost) {
		t.Errorf("NormalizeOllamaHost with userinfo err = %v, want ErrInvalidOllamaHost", err)
	}
	cfgPath := t.TempDir() + "/config.yaml"
	if err := config.Set(cfgPath, "ollama_host", "http://user:pass@127.0.0.1:11434"); !errors.Is(err, config.ErrInvalid) {
		t.Errorf("config.Set with userinfo err = %v, want ErrInvalid", err)
	}

	// Upstream Ollama CLI allows schemeless host:port in OLLAMA_HOST.
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "127.0.0.1:11434")
	got, err := scrape.ResolveOllamaHost("")
	if err != nil {
		t.Fatalf("ResolveOllamaHost(OLLAMA_HOST=127.0.0.1:11434): %v", err)
	}
	if got != "http://127.0.0.1:11434/v1" {
		t.Errorf("ResolveOllamaHost = %q, want http://127.0.0.1:11434/v1", got)
	}
}
