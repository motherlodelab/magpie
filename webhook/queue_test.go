package webhook_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/webhook"
)

type queueHit struct {
	path string
	id   string
	ts   string
	sig  string
	body string
}

func openQueueDB(t *testing.T) (*store.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queue.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close() //nolint:errcheck // test cleanup
	})
	return db, path
}

func TestQueue_CrashAndResumeDeliversOnceWithSameID(t *testing.T) {
	db, dbPath := openQueueDB(t)
	secret, err := webhook.NewSecret()
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var hits []queueHit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) //nolint:errcheck // test sink
		mu.Lock()
		hits = append(hits, queueHit{
			path: r.URL.Path,
			id:   r.Header.Get("webhook-id"),
			ts:   r.Header.Get("webhook-timestamp"),
			sig:  r.Header.Get("webhook-signature"),
			body: string(b),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Phase 1: Enqueue write-ahead, then cancel Run between Enqueue and Send.
	reached := make(chan struct{})
	var reachedOnce sync.Once
	runCtx, cancelRun := context.WithCancel(context.Background())
	q1 := webhook.NewQueue(db, webhook.QueueOptions{
		Resolve: func(endpoint string) (string, string, error) {
			reachedOnce.Do(func() { close(reached) })
			<-runCtx.Done()
			return "", "", runCtx.Err()
		},
	})
	id, err := q1.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: "ep_crash",
		Event:    "watch.changed",
		MsgID:    "msg_crash_resume_001",
		Payload:  []byte(`{"url":"https://example.com/price"}`),
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- q1.Run(runCtx) }()
	<-reached
	cancelRun()
	if err := <-runDone; err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}

	mu.Lock()
	if len(hits) != 0 {
		mu.Unlock()
		t.Fatalf("hits before crash = %d, want 0", len(hits))
	}
	mu.Unlock()

	if err := db.Close(); err != nil {
		t.Fatalf("close db1: %v", err)
	}

	// Phase 2: Reopen store, resolve endpoint ID -> URL + secret, Run delivers once.
	db2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer func() { _ = db2.Close() }() //nolint:errcheck // test cleanup

	q2 := webhook.NewQueue(db2, webhook.QueueOptions{
		Resolve: func(endpoint string) (string, string, error) {
			if endpoint != "ep_crash" {
				t.Errorf("unexpected endpoint %q", endpoint)
			}
			return srv.URL, secret, nil
		},
	})
	if err := q2.Drain(context.Background(), 0); err != nil {
		t.Fatalf("Drain 1: %v", err)
	}

	mu.Lock()
	if len(hits) != 1 {
		mu.Unlock()
		t.Fatalf("hits after resume = %d, want 1", len(hits))
	}
	h := hits[0]
	mu.Unlock()

	if h.id != "msg_crash_resume_001" {
		t.Errorf("webhook-id = %q, want msg_crash_resume_001", h.id)
	}
	ts, err := strconv.ParseInt(h.ts, 10, 64)
	if err != nil {
		t.Fatalf("bad webhook-timestamp %q: %v", h.ts, err)
	}
	wantSig, err := webhook.Sign(secret, h.id, time.Unix(ts, 0), []byte(h.body))
	if err != nil {
		t.Fatal(err)
	}
	if h.sig != wantSig {
		t.Errorf("webhook-signature = %q, want %q", h.sig, wantSig)
	}

	// Verify SQLite row never stores the secret or resolved URL.
	row, err := db2.GetDelivery(id)
	if err != nil {
		t.Fatalf("GetDelivery: %v", err)
	}
	if row.Status != store.DeliveryDelivered || row.HTTPCode != 200 || row.Attempts != 1 {
		t.Errorf("row = %+v, want delivered/200/1", row)
	}
	for _, field := range []string{row.Endpoint, row.Payload, row.Error, row.MsgID} {
		if strings.Contains(field, secret) {
			t.Errorf("SQLite row leaked signing secret in %q", field)
		}
	}

	// Phase 3: Second Drain delivers 0 more.
	if err := q2.Drain(context.Background(), 0); err != nil {
		t.Fatalf("Drain 2: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 1 {
		t.Errorf("hits after second drain = %d, want still 1", len(hits))
	}
}

func TestQueue_DeadLetterAndReplaySameID(t *testing.T) {
	db, _ := openQueueDB(t)

	var statusCode atomic.Int32
	statusCode.Store(http.StatusInternalServerError)
	var mu sync.Mutex
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) //nolint:errcheck // test sink
		mu.Lock()
		ids = append(ids, r.Header.Get("webhook-id"))
		mu.Unlock()
		w.WriteHeader(int(statusCode.Load()))
	}))
	defer srv.Close()

	// Anchor fake clock at real now so RequeueDelivery's now <= fake clock.
	var clkMu sync.Mutex
	now := time.Now().UTC()
	clock := func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clkMu.Lock()
		now = now.Add(d)
		clkMu.Unlock()
	}

	q := webhook.NewQueue(db, webhook.QueueOptions{
		MaxAttempts: 4,
		Backoff:     2 * time.Second,
		Lease:       2 * time.Minute,
		Now:         clock,
	})

	id, err := q.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: srv.URL,
		Event:    "watch.changed",
		MsgID:    "msg_dead_replay_001",
		Payload:  []byte(`{"changed":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 4 failing attempts (advancing fake clock past backoff each time, zero sleep).
	for attempt := 1; attempt <= 4; attempt++ {
		if err := q.Drain(context.Background(), 0); err != nil {
			t.Fatalf("Drain attempt %d: %v", attempt, err)
		}
		advance(time.Minute)
	}

	row, err := db.GetDelivery(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != store.DeliveryDead || row.Attempts != 4 || row.HTTPCode != 500 {
		t.Fatalf("after 4 failures: row = %+v, want dead / 4 attempts / HTTP 500", row)
	}

	// Requeue keeps the SAME msg_id and resets attempts.
	if err := db.RequeueDelivery(id); err != nil {
		t.Fatalf("RequeueDelivery: %v", err)
	}
	requeued, err := db.GetDelivery(id)
	if err != nil {
		t.Fatal(err)
	}
	if requeued.Status != store.DeliveryPending || requeued.MsgID != "msg_dead_replay_001" || requeued.Attempts != 0 {
		t.Fatalf("requeued = %+v, want pending / same msg_id / 0 attempts", requeued)
	}

	// Flip sink to 200 and drain again.
	statusCode.Store(http.StatusOK)
	advance(time.Minute)
	if err := q.Drain(context.Background(), 0); err != nil {
		t.Fatalf("Drain after replay: %v", err)
	}

	final, err := db.GetDelivery(id)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != store.DeliveryDelivered || final.HTTPCode != 200 || final.Attempts != 1 {
		t.Fatalf("final = %+v, want delivered / 200 / 1 attempt", final)
	}

	mu.Lock()
	gotIDs := append([]string(nil), ids...)
	mu.Unlock()
	if len(gotIDs) != 5 {
		t.Fatalf("total hits = %d (%v), want 5", len(gotIDs), gotIDs)
	}
	for i, got := range gotIDs {
		if got != "msg_dead_replay_001" {
			t.Errorf("hit %d webhook-id = %q, want msg_dead_replay_001", i+1, got)
		}
	}

	// Non-retryable 4xx (400) goes straight to dead on attempt 1.
	statusCode.Store(http.StatusBadRequest)
	badID, err := q.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: srv.URL,
		Event:    "watch.changed",
		MsgID:    "msg_bad_400",
		Payload:  []byte(`{"bad":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Drain(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	badRow, err := db.GetDelivery(badID)
	if err != nil {
		t.Fatal(err)
	}
	if badRow.Status != store.DeliveryDead || badRow.Attempts != 1 || badRow.HTTPCode != 400 {
		t.Errorf("400 row = %+v, want dead after 1 attempt", badRow)
	}
}

func TestQueue_PerEndpointOrder(t *testing.T) {
	db, _ := openQueueDB(t)

	a1Started := make(chan struct{})
	releaseA1 := make(chan struct{})
	bDone := make(chan struct{})
	a2Done := make(chan struct{})

	var mu sync.Mutex
	var orderA []string
	var a2BeforeA1Release bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) //nolint:errcheck // test sink
		msgID := r.Header.Get("webhook-id")
		switch r.URL.Path {
		case "/a":
			if msgID == "msg_a1" {
				close(a1Started)
				<-releaseA1
				mu.Lock()
				orderA = append(orderA, msgID)
				mu.Unlock()
			} else {
				select {
				case <-releaseA1:
				default:
					mu.Lock()
					a2BeforeA1Release = true
					mu.Unlock()
				}
				mu.Lock()
				orderA = append(orderA, msgID)
				mu.Unlock()
				defer close(a2Done)
			}
		case "/b":
			defer close(bDone)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	q := webhook.NewQueue(db, webhook.QueueOptions{})
	if _, err := q.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: srv.URL + "/a", Event: "watch.changed", MsgID: "msg_a1", Payload: []byte(`{"n":1}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: srv.URL + "/a", Event: "watch.changed", MsgID: "msg_a2", Payload: []byte(`{"n":2}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: srv.URL + "/b", Event: "watch.changed", MsgID: "msg_b1", Payload: []byte(`{"n":3}`),
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- q.Run(ctx) }()

	// Wait for /a's first delivery to be in-flight.
	<-a1Started
	// /b MUST interleave and complete while /a's first delivery is blocked!
	<-bDone
	// Release /a's first delivery; /a's second delivery runs next.
	close(releaseA1)
	<-a2Done

	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if a2BeforeA1Release {
		t.Error("msg_a2 started before msg_a1 finished — per-endpoint order violated")
	}
	if len(orderA) != 2 || orderA[0] != "msg_a1" || orderA[1] != "msg_a2" {
		t.Errorf("endpoint /a order = %v, want [msg_a1 msg_a2]", orderA)
	}
}

func TestQueue_LeaseReclaimsStuckDelivery(t *testing.T) {
	db, _ := openQueueDB(t)

	var hits atomic.Int32
	var gotID atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) //nolint:errcheck // test sink
		hits.Add(1)
		gotID.Store(r.Header.Get("webhook-id"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var clkMu sync.Mutex
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clkMu.Lock()
		now = now.Add(d)
		clkMu.Unlock()
	}

	lease := 2 * time.Minute
	q := webhook.NewQueue(db, webhook.QueueOptions{
		Lease: lease,
		Now:   clock,
	})
	id, err := q.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: srv.URL,
		Event:    "watch.changed",
		MsgID:    "msg_lease_001",
		Payload:  []byte(`{"stuck":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a crashed worker that claimed the row and died mid-delivery.
	claimed, ok, err := db.ClaimDueDelivery(clock(), lease)
	if err != nil || !ok || claimed.ID != id {
		t.Fatalf("simulate crash claim = (%+v, %v, %v)", claimed, ok, err)
	}

	// Halfway through the lease: must NOT reclaim yet.
	advance(time.Minute)
	if err := q.Drain(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("hits before lease expiry = %d, want 0", n)
	}

	// Past the lease: reclaimed and delivered!
	advance(time.Minute)
	if err := q.Drain(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("hits after lease expiry = %d, want 1", n)
	}
	if got := gotID.Load(); got != "msg_lease_001" {
		t.Errorf("webhook-id = %v, want msg_lease_001", got)
	}
	row, err := db.GetDelivery(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != store.DeliveryDelivered {
		t.Errorf("status = %q, want delivered", row.Status)
	}
}

func TestQueue_ResolveEndpointSecret(t *testing.T) {
	db, _ := openQueueDB(t)
	secret, err := webhook.NewSecret()
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var hits []queueHit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) //nolint:errcheck // test sink
		mu.Lock()
		hits = append(hits, queueHit{
			id:   r.Header.Get("webhook-id"),
			ts:   r.Header.Get("webhook-timestamp"),
			sig:  r.Header.Get("webhook-signature"),
			body: string(b),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Case 1: Resolve == nil -> treats Endpoint as raw unsigned URL.
	qRaw := webhook.NewQueue(db, webhook.QueueOptions{})
	if _, err := qRaw.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: srv.URL,
		Event:    "watch.changed",
		MsgID:    "msg_raw_unsigned",
		Payload:  []byte(`{"mode":"raw"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := qRaw.Drain(context.Background(), 0); err != nil {
		t.Fatal(err)
	}

	// Case 2: Resolve maps endpoint ID -> (URL, secret) -> signed delivery.
	qSigned := webhook.NewQueue(db, webhook.QueueOptions{
		Resolve: func(endpoint string) (string, string, error) {
			if endpoint == "ep_prod" {
				return srv.URL, secret, nil
			}
			return "", "", context.DeadlineExceeded
		},
	})
	if _, err := qSigned.Enqueue(context.Background(), webhook.Delivery{
		Endpoint: "ep_prod",
		Event:    "crawl.finished",
		MsgID:    "msg_resolved_signed",
		Payload:  []byte(`{"mode":"signed"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := qSigned.Drain(context.Background(), 0); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 2 {
		t.Fatalf("hits = %d, want 2", len(hits))
	}
	if hits[0].sig != "" || hits[0].id != "msg_raw_unsigned" {
		t.Errorf("unsigned hit = %+v, want empty sig", hits[0])
	}
	if hits[1].sig == "" || hits[1].id != "msg_resolved_signed" {
		t.Fatalf("signed hit = %+v, want non-empty sig", hits[1])
	}
	ts, err := strconv.ParseInt(hits[1].ts, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	wantSig, err := webhook.Sign(secret, hits[1].id, time.Unix(ts, 0), []byte(hits[1].body))
	if err != nil {
		t.Fatal(err)
	}
	if hits[1].sig != wantSig {
		t.Errorf("sig = %q, want %q", hits[1].sig, wantSig)
	}
}
