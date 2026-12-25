//go:build linux || darwin

package cli

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestShopify_OutNonRegularTargetNotProbed — the up-front validation opens
// an existing --out to prove it is writable, but only a regular file:
// opening a FIFO blocks until a reader attaches. newLazySink must return
// promptly and succeed for a FIFO target. A regression hangs, so the wait
// is bounded.
func TestShopify_OutNonRegularTargetNotProbed(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		sink, err := newLazySink(fifo)
		if err == nil {
			_ = sink.close() //nolint:errcheck // nothing written
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("fifo target: newLazySink = %v, want none (not probed)", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("fifo target: newLazySink blocked — the up-front probe opened a non-regular file")
	}
	if fi, err := os.Lstat(fifo); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("fifo = %v (%v), want still a named pipe", fi, err)
	}
}
