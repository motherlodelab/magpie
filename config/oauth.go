package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/zalando/go-keyring"
)

// KeyringOAuthStore persists OAuth credentials in the OS keyring under
// service "magpie" and slot "oauth:<provider>" (colon-prefixed so it never
// collides with API-key slots or session domains, and shared between CLI
// and Desktop when an OS keyring is available).
type KeyringOAuthStore struct{}

func oauthSlot(provider string) string {
	return "oauth:" + strings.ToLower(strings.TrimSpace(provider))
}

// Load returns the stored credential bytes, or os.ErrNotExist when absent.
func (KeyringOAuthStore) Load(provider string) ([]byte, error) {
	v, err := keyring.Get(keyringService, oauthSlot(provider))
	if err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return nil, os.ErrNotExist
		}
		return nil, fmt.Errorf("config: read keyring OAuth credential for %s: %w", provider, err)
	}
	if v == "" {
		return nil, os.ErrNotExist
	}
	return []byte(v), nil
}

// Save stores the serialized credential bytes in the OS keyring.
func (KeyringOAuthStore) Save(provider string, data []byte) error {
	if err := keyring.Set(keyringService, oauthSlot(provider), string(data)); err != nil {
		return fmt.Errorf("config: no secret service to store OAuth credential for %s: %w", provider, err)
	}
	return nil
}

// Delete removes the stored credential from the OS keyring (idempotent when absent).
func (KeyringOAuthStore) Delete(provider string) error {
	if err := keyring.Delete(keyringService, oauthSlot(provider)); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("config: remove keyring OAuth credential for %s: %w", provider, err)
	}
	return nil
}
