package api

import (
	"os"
	"testing"

	"github.com/zalando/go-keyring"
)

// TestMain swaps the OS keyring for go-keyring's in-memory mock for the
// whole api test binary (the cli/main_test.go rule): the handlers resolve
// provider keys, and a desktop session's stored key would satisfy — or a
// test write would pollute — the real Secret Service.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}
