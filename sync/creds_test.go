package sync

import (
	"testing"

	"github.com/zalando/go-keyring"
)

func TestS3Credentials_PrecedenceAndKeyring(t *testing.T) {
	keyring.MockInit()
	t.Setenv(EnvS3AccessKey, "")
	t.Setenv(EnvS3SecretKey, "")

	if HasS3Credentials() {
		t.Fatal("expected HasS3Credentials() = false initially")
	}

	// Save into mocked OS keyring under service "magpie".
	if err := SaveS3Credentials("AK-KEYRING", "SK-KEYRING"); err != nil {
		t.Fatalf("SaveS3Credentials: %v", err)
	}
	if !HasS3Credentials() {
		t.Fatal("expected HasS3Credentials() = true after SaveS3Credentials")
	}
	gotA, gotS := ResolveS3Credentials("", "")
	if gotA != "AK-KEYRING" || gotS != "SK-KEYRING" {
		t.Fatalf("ResolveS3Credentials(keyring) = (%q, %q), want (AK-KEYRING, SK-KEYRING)", gotA, gotS)
	}

	// Verify exact keyring service + slot names.
	rawA, err := keyring.Get("magpie", KeyringS3AccessKeySlot)
	if err != nil || rawA != "AK-KEYRING" {
		t.Fatalf("keyring slot %q = (%q, %v), want AK-KEYRING", KeyringS3AccessKeySlot, rawA, err)
	}
	rawS, err := keyring.Get("magpie", KeyringS3SecretKeySlot)
	if err != nil || rawS != "SK-KEYRING" {
		t.Fatalf("keyring slot %q = (%q, %v), want SK-KEYRING", KeyringS3SecretKeySlot, rawS, err)
	}

	// Env vars override keyring.
	t.Setenv(EnvS3AccessKey, "AK-ENV")
	t.Setenv(EnvS3SecretKey, "SK-ENV")
	gotA, gotS = ResolveS3Credentials("", "")
	if gotA != "AK-ENV" || gotS != "SK-ENV" {
		t.Fatalf("ResolveS3Credentials(env) = (%q, %q), want (AK-ENV, SK-ENV)", gotA, gotS)
	}

	// Explicit override beats env.
	gotA, gotS = ResolveS3Credentials("AK-FLAG", "SK-FLAG")
	if gotA != "AK-FLAG" || gotS != "SK-FLAG" {
		t.Fatalf("ResolveS3Credentials(override) = (%q, %q), want (AK-FLAG, SK-FLAG)", gotA, gotS)
	}

	// Delete removes from keyring cleanly and is idempotent.
	t.Setenv(EnvS3AccessKey, "")
	t.Setenv(EnvS3SecretKey, "")
	if err := DeleteS3Credentials(); err != nil {
		t.Fatalf("DeleteS3Credentials: %v", err)
	}
	if err := DeleteS3Credentials(); err != nil {
		t.Fatalf("DeleteS3Credentials(idempotent): %v", err)
	}
	if HasS3Credentials() {
		t.Fatal("expected HasS3Credentials() = false after DeleteS3Credentials")
	}
}
