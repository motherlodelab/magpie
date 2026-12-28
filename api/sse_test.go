package api

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// sseFrame is one parsed frame of the stream.
type sseFrame struct {
	event string
	data  map[string]any
	ping  bool
}

// readSSE parses frames until the reader ends (EOF, a read deadline, or —
// with stopAtTerminal — a done/error frame), or max frames.
func readSSE(t *testing.T, rd *bufio.Reader, stopAtTerminal bool, max int) []sseFrame {
	t.Helper()
	var out []sseFrame
	var cur sseFrame
	for len(out) < max {
		line, err := rd.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, ":"):
				cur.ping = true
			case strings.HasPrefix(line, "event:"):
				cur.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				cur.data = map[string]any{}
				if jerr := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &cur.data); jerr != nil {
					t.Fatalf("bad data line %q: %v", line, jerr)
				}
			case line == "":
				out = append(out, cur)
				if stopAtTerminal && (cur.event == evDone || cur.event == evError) {
					return out
				}
				cur = sseFrame{}
			}
		}
		if err != nil {
			return out
		}
	}
	return out
}

// sseNames is the event-name sequence (":ping" for comment frames).
func sseNames(frames []sseFrame) []string {
	out := make([]string, 0, len(frames))
	for _, f := range frames {
		if f.ping {
			out = append(out, ":ping")
		} else {
			out = append(out, f.event)
		}
	}
	return out
}

// openSSE opens a stream and returns a reader over the de-chunked body
// plus the connection (a test can stop reading, or set a deadline). The
// body reader is lazy: nothing is read until the first Read.
func openSSE(t *testing.T, tsURL, path string) (*bufio.Reader, net.Conn) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(tsURL, "http://"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // best effort
	if _, err := conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: 127.0.0.1\r\nAccept: text/event-stream\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() }) //nolint:errcheck // read-only
	rd := bufio.NewReaderSize(resp.Body, 1<<16)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("GET %s = %d %q", path, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Errorf("SSE headers = %v", resp.Header)
	}
	return rd, conn
}

func TestSSE_UnknownJobIs404(t *testing.T) {
	_, _, ts := jobsServer(t, 1, false)
	code, body, _ := get(t, ts, "/api/v1/runs/nope/events")
	if code != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
		t.Errorf("events of unknown job = %d %s, want the 404 envelope", code, body)
	}
}

// A subscriber attached while the job runs sees the whole story in order
// — the ring replays what it missed, then live frames — and the stream
// ends with exactly one done.
func TestSSE_StreamOrder(t *testing.T) {
	_, f, ts := jobsServer(t, 1, true)
	_, body, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","schema":`+priceSchemaJSON+`,"max_pages":10,"no_sitemap":true}`)
	var acc JobAccepted
	if err := json.Unmarshal([]byte(body), &acc); err != nil {
		t.Fatal(body)
	}
	// The seed is done (p2 is gated): its frames exist before we listen.
	waitStatus(t, ts, acc.ID, "running")
	rd, _ := openSSE(t, ts.URL, acc.EventsURL)
	f.release()
	frames := readSSE(t, rd, true, 1000)
	names := sseNames(frames)
	if len(names) < 3 {
		t.Fatalf("frames = %v", names)
	}
	if names[0] != evProgress && names[0] != evRecord {
		t.Errorf("first frame = %q, want the ring's first progress/record", names[0])
	}
	if last := names[len(names)-1]; last != evDone {
		t.Fatalf("stream ended with %q, want done (%v)", last, names)
	}
	var records, progress, done int
	for _, fr := range frames {
		switch fr.event {
		case evRecord:
			records++
			if fr.data["url"] == "" || fr.data["record"] == nil {
				t.Errorf("record frame = %v", fr.data)
			}
		case evProgress:
			progress++
			if _, ok := fr.data["done"].(float64); !ok {
				t.Errorf("progress frame = %v, want done", fr.data)
			}
		case evDone:
			done++
			if fr.data["pages_ok"] != float64(4) || fr.data["records"] != float64(4) || fr.data["run_id"] == "" {
				t.Errorf("done frame = %v", fr.data)
			}
		case evError:
			t.Errorf("unexpected error frame %v", fr.data)
		}
	}
	if done != 1 || records != 4 || progress != 4 {
		t.Errorf("frames: done %d record %d progress %d; want 1/4/4 (%v)", done, records, progress, names)
	}
}

// A client that never reads cannot slow the crawl: the job finishes
// within 2x of an unobserved run. (This stream is small enough that the
// kernel socket buffers absorb it, so no frame is dropped here — the
// overflow path is proven at the bus level in TestBus_SlowSubscriber.)
func TestSSE_SlowReaderNeverBlocks(t *testing.T) {
	_, _, ts := jobsServer(t, 1, false)
	f := newFixture(t)
	crawl := `{"url":"` + f.URL + `/many","max_pages":400,"no_sitemap":true,"rate":1000,"concurrency":16`
	start := time.Now()
	code, body, _ := post(t, ts, "/api/v1/crawl", crawl+`,"wait":true}`)
	if code != http.StatusOK || !strings.Contains(body, `"status":"completed"`) {
		t.Fatalf("baseline = %d %s", code, body)
	}
	base := time.Since(start)

	_, body, _ = post(t, ts, "/api/v1/crawl", crawl+`}`)
	var acc JobAccepted
	if err := json.Unmarshal([]byte(body), &acc); err != nil {
		t.Fatal(body)
	}
	// Subscribe and stop reading for the whole crawl.
	rd, conn := openSSE(t, ts.URL, acc.EventsURL)
	start = time.Now()
	done := pollJobWithin(t, ts, acc.ID, "completed", max(10*time.Second, 2*base+5*time.Second))
	elapsed := time.Since(start)
	if elapsed > 2*base+3*time.Second {
		t.Errorf("observed crawl took %v, unobserved %v: the slow reader slowed it", elapsed, base)
	}
	if done.Run == nil || done.Run.Records < manyLeaves {
		t.Errorf("crawl = %+v, want ≥ %d records", done.Run, manyLeaves)
	}
	// Reading afterwards, the stream still ends with its done frame.
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	frames := readSSE(t, rd, true, 1_000_000)
	if names := sseNames(frames); len(names) == 0 || names[len(names)-1] != evDone {
		t.Errorf("stream ended with %v, want done", names[len(names)-1:])
	}
}

// The overflow path: a subscriber that does not drain its buffer misses
// events beyond 256, publish never blocks, and the next frame it takes
// carries the count.
func TestBus_SlowSubscriber(t *testing.T) {
	t.Parallel()
	b := newBus()
	sub, replay := b.subscribe("j")
	if len(replay) != 0 {
		t.Fatalf("fresh job replayed %d events", len(replay))
	}
	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		for i := 0; i < subscriberBuffer*3; i++ {
			b.publish("j", event{evProgress, ProgressEvent{Done: i}})
		}
		done <- time.Since(start)
	}()
	// Do not read while publishing.
	select {
	case d := <-done:
		if d > 2*time.Second {
			t.Errorf("publishing %d events with a stalled subscriber took %v", subscriberBuffer*3, d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("publish blocked on a stalled subscriber")
	}
	if got := sub.takeDropped(); got < subscriberBuffer*2-1 {
		t.Errorf("dropped = %d, want ≥ %d", got, subscriberBuffer*2-1)
	}
	if got := sub.takeDropped(); got != 0 {
		t.Errorf("takeDropped must reset, got %d", got)
	}
	// The buffered frames are the OLDEST ones (a stalled reader lags, it
	// does not skip ahead), in order.
	first := <-sub.ch
	if p := first.data.(ProgressEvent); p.Done != 0 { //nolint:forcetypeassert // the published type
		t.Errorf("first buffered frame = %+v, want Done 0", p)
	}
	b.unsubscribe("j", sub)
}

// A subscriber on a finished job gets exactly done then EOF; on a failed
// one exactly error with the verbatim message and the exit code.
func TestSSE_LateSubscriber(t *testing.T) {
	_, f, ts := jobsServer(t, 1, false)
	_, body, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","max_pages":10,"no_sitemap":true,"wait":true}`)
	var j Job
	if err := json.Unmarshal([]byte(body), &j); err != nil {
		t.Fatal(body)
	}
	rd, _ := openSSE(t, ts.URL, "/api/v1/runs/"+j.ID+"/events")
	frames := readSSE(t, rd, false, 10)
	if names := sseNames(frames); len(names) != 1 || names[0] != evDone {
		t.Errorf("late subscriber got %v, want exactly [done] then EOF", names)
	}
	if frames[0].data["pages_ok"] != float64(4) {
		t.Errorf("done = %v", frames[0].data)
	}

	_, body, _ = post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/blocked","max_pages":5,"wait":true}`)
	if err := json.Unmarshal([]byte(body), &j); err != nil || j.Status != "failed" {
		t.Fatalf("robots job = %s", body)
	}
	rd, _ = openSSE(t, ts.URL, "/api/v1/runs/"+j.ID+"/events")
	frames = readSSE(t, rd, false, 10)
	if names := sseNames(frames); len(names) != 1 || names[0] != evError {
		t.Fatalf("failed job stream = %v, want [error]", names)
	}
	if frames[0].data["exit_code"] != float64(5) || !strings.Contains(frames[0].data["message"].(string), "robots") { //nolint:forcetypeassert // the frame's shape is under test
		t.Errorf("error frame = %v", frames[0].data)
	}
}

// With the ping interval at 50 ms, a stream on a job held in place shows
// ": ping" comment frames while nothing else happens.
func TestSSE_Ping(t *testing.T) {
	old := ssePingInterval
	ssePingInterval = 50 * time.Millisecond
	t.Cleanup(func() { ssePingInterval = old })
	_, f, ts := jobsServer(t, 1, true)
	_, body, _ := post(t, ts, "/api/v1/crawl", `{"url":"`+f.URL+`/crawl","max_pages":10,"no_sitemap":true}`)
	var acc JobAccepted
	if err := json.Unmarshal([]byte(body), &acc); err != nil {
		t.Fatal(body)
	}
	waitStatus(t, ts, acc.ID, "running")
	rd, conn := openSSE(t, ts.URL, acc.EventsURL)
	if err := conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	frames := readSSE(t, rd, false, 200)
	sawPing := false
	for _, fr := range frames {
		if fr.ping {
			sawPing = true
			break
		}
	}
	if !sawPing {
		t.Errorf("no ping within 400 ms at a 50 ms interval (frames %v)", sseNames(frames))
	}
	f.release()
}
