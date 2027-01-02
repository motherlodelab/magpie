package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func TestWatch_SIGTERMGracefulExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM delivery test is POSIX-only")
	}
	dbPath := filepath.Join(t.TempDir(), "watch.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	ctx, stop := watchSignalContext(context.Background())
	defer stop()

	done := make(chan error, 1)
	go func() {
		defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup
		<-ctx.Done()
		done <- nil
	}()

	// Give the signal handler a moment to register, then send SIGTERM to self.
	time.Sleep(20 * time.Millisecond)
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watch loop returned err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watchSignalContext did not cancel on SIGTERM")
	}

	// Verify SQLite store closed cleanly and passes PRAGMA quick_check.
	db2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer func() { _ = db2.Close() }() //nolint:errcheck // test cleanup
	if err := db2.QuickCheck(); err != nil {
		t.Fatalf("QuickCheck after SIGTERM close: %v", err)
	}
}
