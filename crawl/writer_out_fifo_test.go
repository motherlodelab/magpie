//go:build linux || darwin

package crawl

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestWriter_OutNonRegularTargetNotProbed — the up-front validation opens
// an existing --out to prove it is writable, but only a regular file:
// opening a FIFO blocks until a reader attaches, and MCP passes /dev/null.
// Construction must return promptly and succeed for a FIFO target; the
// first write owns it. A regression hangs, so the wait is bounded.
func TestWriter_OutNonRegularTargetNotProbed(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		lo, err := newLazyOut(fifo)
		if err == nil {
			_ = lo.close() //nolint:errcheck // nothing written
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("fifo target: newLazyOut = %v, want none (not probed)", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("fifo target: newLazyOut blocked — the up-front probe opened a non-regular file")
	}
	if fi, err := os.Lstat(fifo); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("fifo = %v (%v), want still a named pipe", fi, err)
	}
}
