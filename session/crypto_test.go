package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestLoadSealKey_EmptyMachineIDFallsBackToKeyring(t *testing.T) {
	keyring.MockInit()
	emptyID := filepath.Join(t.TempDir(), "machine-id")
	if err := os.WriteFile(emptyID, []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldPath := machineIDPath
	oldMemo := sealKeyMemo.key
	machineIDPath = emptyID
	sealKeyMemo.key = nil
	t.Cleanup(func() {
		machineIDPath = oldPath
		sealKeyMemo.key = oldMemo
	})

	key, err := loadSealKey()
	if err != nil {
		t.Fatalf("loadSealKey: %v", err)
	}
	if len(key) != 32 {
		t.Fatalf("len(key) = %d, want 32", len(key))
	}
	// Verify the seal key was generated and persisted in the keyring (not derived from empty machine-id).
	if stored, err := sealKeyring.get(sessionKeyringService, sealKeyUser); err != nil || stored == "" {
		t.Fatalf("expected keyring seal key fallback for empty machine-id, got stored=%q err=%v", stored, err)
	}
}
