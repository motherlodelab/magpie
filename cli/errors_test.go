package cli

import (
	"strings"
	"testing"
)

// Every command error reaches stderr exactly once: the line paired with
// the exit code. Before SilenceErrors, cobra printed it as well
// ("Error: …"), so every usage error appeared twice.
func TestRoot_ErrorPrintsOnce(t *testing.T) {
	root := rootCmd()
	root.SetArgs([]string{"shopify"})
	var code int
	_, stderr := captureOutput(t, func() {
		if err := root.Execute(); err != nil {
			code = exitFor(err)
		}
	})
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if n := strings.Count(stderr, "exactly one store URL is required"); n != 1 {
		t.Errorf("the error reached stderr %d times, want exactly once:\n%s", n, stderr)
	}
	if strings.Contains(stderr, "Error: ") {
		t.Errorf("stderr = %q, cobra's duplicate line must be gone", stderr)
	}
}
