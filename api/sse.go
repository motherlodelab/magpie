// GET /api/v1/runs/{id}/events — Server-Sent Events over the per-job bus
// (bus.go). Frames: progress {done}, record {url, extracted}, done {...},
// error {message, exit_code}, research_event {...}; ": ping" comment
// frames keep idle connections alive. The job is never blocked by a
// reader: the bus publishes without blocking, and a subscriber that falls
// behind sees `dropped` on its next delivered frame.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ssePingInterval is how often an idle stream sends ": ping" (a package
// var so tests shorten it). 15 s: under every proxy's idle timeout.
var ssePingInterval = 15 * time.Second

func (s *Server) handleRunEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.deps.Jobs.Get(id); err != nil {
		writeError(w, r, err)
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	// A per-job stream ends at the terminal frame: close the connection
	// after it so the client reads EOF, not a silent keep-alive.
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)

	sub, replay := s.bus.subscribe(id)
	defer s.bus.unsubscribe(id, sub)

	// writeFrame sends one event (or a ping) and flushes; `dropped` rides
	// the data when the subscriber's buffer overflowed since last time.
	writeFrame := func(e event) bool {
		var payload any
		if dropped := sub.takeDropped(); dropped > 0 {
			payload = withDropped(e.data, dropped)
		} else {
			payload = e.data
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.name, data); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	writePing := func() bool {
		if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	// Replay first: a finished job's terminal frame alone, otherwise the
	// ring so far (best-effort after a reconnect; clients re-fetch
	// /records for anything older).
	for _, e := range replay {
		if !writeFrame(e) {
			return
		}
		if terminal(e) {
			return
		}
	}
	ticker := time.NewTicker(ssePingInterval)
	defer ticker.Stop()
	for {
		select {
		case e := <-sub.ch:
			if !writeFrame(e) {
				return
			}
			if terminal(e) {
				return
			}
		case <-ticker.C:
			// Drain anything pending first (a terminal frame ends the
			// stream), then — the row being the truth — end from the row
			// when the job is terminal but its frame never reached this
			// stream (an overflowed buffer can drop `done` itself).
			for drained := true; drained; {
				select {
				case e := <-sub.ch:
					if !writeFrame(e) {
						return
					}
					if terminal(e) {
						return
					}
				default:
					drained = false
				}
			}
			if j, err := s.deps.Jobs.Get(id); err == nil && isTerminal(j.Status) {
				writeFrame(terminalEvent(j))
				return
			}
			if !writePing() {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

// withDropped copies a frame payload and adds its missed count. Every
// frame payload carries a Dropped field.
func withDropped(data any, dropped int) any {
	switch d := data.(type) {
	case ProgressEvent:
		d.Dropped = dropped
		return d
	case DoneEvent:
		d.Dropped = dropped
		return d
	case ErrorEvent:
		d.Dropped = dropped
		return d
	case ResearchEvent:
		d.Dropped = dropped
		return d
	case RecordOut:
		d.Dropped = dropped
		return d
	}
	return data
}

// ResearchEvent is the `research_event` frame (API.8): the research
// loop's activity line with its spend.
type ResearchEvent struct {
	Stage    string  `json:"stage"`
	Detail   string  `json:"detail,omitempty"`
	URL      string  `json:"url,omitempty"`
	Issue    string  `json:"issue,omitempty"`
	Session  bool    `json:"session,omitempty"`
	SpentUSD float64 `json:"spent_usd"`
	CapUSD   float64 `json:"cap_usd"`
	Facts    int     `json:"facts"`
	Usable   int     `json:"usable"`
	Dropped  int     `json:"dropped,omitempty"`
}
