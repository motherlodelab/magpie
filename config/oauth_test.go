package config_test

import (
	"errors"
	"os"
	"testing"

	"github.com/motherlodelab/magpie/config"
	"github.com/zalando/go-keyring"
)

func TestKeyringOAuthStore_RoundTrip(t *testing.T) {
	keyring.MockInit()
	var s config.KeyringOAuthStore

	if _, err := s.Load("google-ai-ultra"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing Load = %v, want os.ErrNotExist", err)
	}
	payload := []byte(`{"type":"oauth","access":"tok","refresh":"ref"}`)
	if err := s.Save("google-ai-ultra", payload); err != nil {
		t.Fatalf("Save: %v", err)
	}
	// Stored under colon-prefixed slot "oauth:google-ai-ultra", never colliding with API keys.
	if got, err := keyring.Get("magpie", "oauth:google-ai-ultra"); err != nil || got != string(payload) {
		t.Fatalf("keyring slot oauth:google-ai-ultra = %q (%v)", got, err)
	}
	got, err := s.Load("Google-AI-Ultra")
	if err != nil || string(got) != string(payload) {
		t.Fatalf("Load = %q (%v), want %q", got, err, payload)
	}
	if err := s.Delete("google-ai-ultra"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := s.Delete("google-ai-ultra"); err != nil {
		t.Fatalf("idempotent Delete: %v", err)
	}
	if _, err := s.Load("google-ai-ultra"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("post-Delete Load = %v, want os.ErrNotExist", err)
	}

	keyring.MockInitWithError(errors.New("secret service unavailable"))
	t.Cleanup(keyring.MockInit)
	if err := s.Save("google-ai-ultra", payload); err == nil {
		t.Fatal("Save with broken keyring must fail loudly")
	}
}
