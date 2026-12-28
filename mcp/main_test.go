package mcp_test

import (
	"os"
	"testing"

	"github.com/zalando/go-keyring"
)

// TestMain replaces the OS keyring with go-keyring's in-memory mock for the
// mcp test binary so real desktop keyrings are never touched.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}
