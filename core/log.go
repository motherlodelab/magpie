package core

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
)

// Structured lifecycle event names emitted under --log-format json.
const (
	EventRunStart    = "run_start"
	EventFetch       = "fetch"
	EventExtract     = "extract"
	EventCacheHit    = "cache_hit"
	EventCacheHeal   = "cache_heal"
	EventChallenge   = "challenge"
	EventRunFinish   = "run_finish"
	EventHTTPRequest = "http_request"
)

// LogFields carries typed observability attributes for a structured event.
// Empty strings and unset numeric metrics are omitted to keep NDJSON lines compact.
type LogFields struct {
	RunID    string
	URL      string
	Domain   string
	Status   string
	Vendor   string
	Command  string
	Provider string
	Model    string
	Method   string
	Endpoint string
	Error    string
	PagesOK  int
	PagesErr int
	HasPages bool
	Bytes    int64
	HasBytes bool
	MS       int64
	HasMS    bool
	USD      float64
	HasUSD   bool
}

type stderrWriter struct{}

func (stderrWriter) Write(p []byte) (int, error) {
	return os.Stderr.Write(p)
}

var jsonLogger atomic.Pointer[slog.Logger]

// SetJSONLogging toggles structured NDJSON event logging via stdlib log/slog.
// When disabled (the default --log-format text), LogEvent is a no-op so
// existing stdout/stderr output stays byte-identical. When enabled with a nil
// writer, writes dynamically target the current os.Stderr.
func SetJSONLogging(enabled bool, w io.Writer) {
	if !enabled {
		jsonLogger.Store(nil)
		return
	}
	if w == nil {
		w = stderrWriter{}
	}
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) != 0 {
				return a
			}
			switch a.Key {
			case slog.TimeKey:
				a.Key = "ts"
			case slog.MessageKey:
				a.Key = "event"
			}
			return a
		},
	})
	jsonLogger.Store(slog.New(h))
}

// JSONLogging reports whether structured JSON logging is active.
func JSONLogging() bool {
	return jsonLogger.Load() != nil
}

// LogEvent emits one NDJSON lifecycle record when JSON logging is enabled.
func LogEvent(level slog.Level, event string, f LogFields) {
	l := jsonLogger.Load()
	if l == nil {
		return
	}
	attrs := make([]slog.Attr, 0, 12)
	if f.RunID != "" {
		attrs = append(attrs, slog.String("run_id", f.RunID))
	}
	if f.Command != "" {
		attrs = append(attrs, slog.String("command", f.Command))
	}
	if f.Method != "" {
		attrs = append(attrs, slog.String("method", f.Method))
	}
	if f.Endpoint != "" {
		attrs = append(attrs, slog.String("endpoint", f.Endpoint))
	}
	if f.URL != "" {
		attrs = append(attrs, slog.String("url", f.URL))
	}
	if f.Domain != "" {
		attrs = append(attrs, slog.String("domain", f.Domain))
	}
	if f.Status != "" {
		attrs = append(attrs, slog.String("status", f.Status))
	}
	if f.Vendor != "" {
		attrs = append(attrs, slog.String("vendor", f.Vendor))
	}
	if f.Provider != "" {
		attrs = append(attrs, slog.String("provider", f.Provider))
	}
	if f.Model != "" {
		attrs = append(attrs, slog.String("model", f.Model))
	}
	if f.HasPages {
		attrs = append(attrs, slog.Int("pages_ok", f.PagesOK), slog.Int("pages_err", f.PagesErr))
	}
	if f.HasBytes {
		attrs = append(attrs, slog.Int64("bytes", f.Bytes))
	}
	if f.HasMS {
		attrs = append(attrs, slog.Int64("ms", f.MS))
	}
	if f.HasUSD {
		attrs = append(attrs, slog.Float64("usd", f.USD))
	}
	if f.Error != "" {
		attrs = append(attrs, slog.String("error", f.Error))
	}
	l.LogAttrs(context.Background(), level, event, attrs...)
}
