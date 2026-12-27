// The per-job event bus behind GET /runs/{id}/events (SSE). Every job owns
// a ring of its recent events plus its live subscribers. Publishing never
// blocks the job: a subscriber whose buffer is full misses the event and
// its next delivered frame carries `dropped`. The HTTP surface is sse.go.
package api

import (
	"sync"
	"sync/atomic"
)

// SSE event names (D6).
const (
	evProgress = "progress"
	evRecord   = "record"
	evDone     = "done"
	evError    = "error"
	evResearch = "research_event"
)

// busRing is how many recent events a job keeps for a late subscriber.
const busRing = 256

// subscriberBuffer is each subscriber's channel capacity — a reader that
// falls this far behind starts missing events instead of stalling the job.
const subscriberBuffer = 256

type event struct {
	name string
	data any
}

type subscriber struct {
	ch      chan event
	dropped atomic.Int64 // events missed because the buffer was full
}

type jobBus struct {
	ring     []event
	subs     map[*subscriber]struct{}
	terminal *event
}

type bus struct {
	mu   sync.Mutex
	jobs map[string]*jobBus
}

func newBus() *bus { return &bus{jobs: map[string]*jobBus{}} }

func (b *bus) job(id string) *jobBus {
	jb := b.jobs[id]
	if jb == nil {
		jb = &jobBus{subs: map[*subscriber]struct{}{}}
		b.jobs[id] = jb
	}
	return jb
}

func terminal(e event) bool { return e.name == evDone || e.name == evError }

// publish appends to the job's ring and offers the event to every
// subscriber without blocking.
func (b *bus) publish(id string, e event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	jb := b.job(id)
	jb.ring = append(jb.ring, e)
	if len(jb.ring) > busRing {
		jb.ring = jb.ring[len(jb.ring)-busRing:]
	}
	if terminal(e) {
		e := e
		jb.terminal = &e
	}
	for s := range jb.subs {
		select {
		case s.ch <- e:
		default:
			s.dropped.Add(1)
		}
	}
}

// subscribe registers a subscriber and returns what to replay first: a
// finished job's terminal event alone (a late subscriber gets done/error
// then EOF), otherwise the ring so far (best-effort after a reconnect).
func (b *bus) subscribe(id string) (*subscriber, []event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	jb := b.job(id)
	s := &subscriber{ch: make(chan event, subscriberBuffer)}
	jb.subs[s] = struct{}{}
	if jb.terminal != nil {
		return s, []event{*jb.terminal}
	}
	return s, append([]event(nil), jb.ring...)
}

func (b *bus) unsubscribe(id string, s *subscriber) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if jb := b.jobs[id]; jb != nil {
		delete(jb.subs, s)
	}
}

// takeDropped reports how many events the subscriber missed since its
// last delivery and resets the count (atomic: publish bumps it under the
// bus mutex, the subscriber's reader swaps it here).
func (s *subscriber) takeDropped() int {
	return int(s.dropped.Swap(0))
}

// ProgressEvent is the `progress` frame: pages done, no total (the
// frontier total is unknowable upfront — the MCP rule). `dropped` rides
// any delivered frame after the subscriber's buffer overflowed.
type ProgressEvent struct {
	Done    int `json:"done"`
	Dropped int `json:"dropped,omitempty"`
}

// DoneEvent is the `done` frame.
type DoneEvent struct {
	RunID    string `json:"run_id"`
	PagesOK  int    `json:"pages_ok"`
	PagesErr int    `json:"pages_err"`
	Records  int    `json:"records"`
	Dropped  int    `json:"dropped,omitempty"`
}

// ErrorEvent is the `error` frame: the pipeline error verbatim and the
// exit code the CLI would return.
type ErrorEvent struct {
	Message  string `json:"message"`
	ExitCode int    `json:"exit_code"`
	Dropped  int    `json:"dropped,omitempty"`
}
