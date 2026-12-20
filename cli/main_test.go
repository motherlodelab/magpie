package cli

import (
	"os"
	"testing"

	"github.com/zalando/go-keyring"
)

// TestMain swaps the OS keyring for go-keyring's in-memory mock for the
// whole cli test binary. config.APIKey falls back to the real Secret
// Service, so on a desktop session a stored key would satisfy a "missing
// key" test (and TestSetKey_* would write into the operator's keyring —
// which then fed "bogus" to real vendors from the next run's keyless
// tests). Hermetic by construction: never a read of, or a write to, the
// real one. A test that needs the failure message calls
// keyring.MockInitWithError and restores MockInit itself.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}
