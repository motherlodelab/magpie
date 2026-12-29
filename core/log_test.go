package core

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

func TestJSONLogging_DisabledByDefaultAndEmitsNDJSON(t *testing.T) {
	t.Cleanup(func() { SetJSONLogging(false, nil) })
	SetJSONLogging(false, nil)
	if JSONLogging() {
		t.Fatal("JSONLogging() = true when disabled")
	}

	var buf bytes.Buffer
	// Disabled: LogEvent must emit nothing.
	LogEvent(slog.LevelInfo, EventRunStart, LogFields{RunID: "r0", URL: "https://example.com"})
	if buf.Len() != 0 {
		t.Fatalf("disabled logger wrote %q", buf.String())
	}

	// Enabled: emits valid NDJSON with all expected fields.
	SetJSONLogging(true, &buf)
	if !JSONLogging() {
		t.Fatal("JSONLogging() = false after enabling")
	}
	LogEvent(slog.LevelInfo, EventExtract, LogFields{
		RunID:  "r1",
		URL:    "https://example.com/item",
		Domain: "example.com",
		Status: "ok",
		MS:     42,
		HasMS:  true,
		USD:    0.0015,
		HasUSD: true,
	})
	LogEvent(slog.LevelWarn, EventChallenge, LogFields{
		RunID:  "r1",
		URL:    "https://example.com/blocked",
		Domain: "example.com",
		Status: "403",
		Vendor: "cloudflare",
	})

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d (%q), want 2", len(lines), buf.String())
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line 0 invalid JSON: %v (%q)", err, lines[0])
	}
	for _, k := range []string{"ts", "level", "event", "run_id", "url", "domain", "status", "ms", "usd"} {
		if _, ok := first[k]; !ok {
			t.Errorf("line 0 missing key %q in %v", k, first)
		}
	}
	for _, dup := range []string{"time", "msg"} {
		if _, ok := first[dup]; ok {
			t.Errorf("line 0 should rename/omit %q in %v", dup, first)
		}
	}
	if first["event"] != EventExtract || first["run_id"] != "r1" || first["domain"] != "example.com" {
		t.Errorf("line 0 values = %v", first)
	}

	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("line 1 invalid JSON: %v (%q)", err, lines[1])
	}
	if second["level"] != "WARN" || second["event"] != EventChallenge || second["vendor"] != "cloudflare" {
		t.Errorf("line 1 values = %v", second)
	}
}

func TestJSONLogging_ConcurrentRace(t *testing.T) {
	t.Cleanup(func() { SetJSONLogging(false, nil) })
	var mu sync.Mutex
	var buf bytes.Buffer
	syncWriter := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	})
	SetJSONLogging(true, syncWriter)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				LogEvent(slog.LevelInfo, EventFetch, LogFields{RunID: "r", URL: "https://example.com", MS: int64(j), HasMS: true})
			}
		}()
	}
	wg.Wait()

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 200 {
		t.Fatalf("lines = %d, want 200", len(lines))
	}
	for i, ln := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("line %d invalid JSON: %v", i, err)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
