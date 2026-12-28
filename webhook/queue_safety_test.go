package webhook_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/webhook"
)

func TestQueue_NilResolverSkipsNamedEndpointIDs(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cerr := db.Close(); cerr != nil {
			t.Errorf("close db: %v", cerr)
		}
	})

	var rawHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rawHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	q := webhook.NewQueue(db, webhook.QueueOptions{Now: func() time.Time { return now }})

	namedID, err := q.Enqueue(t.Context(), webhook.Delivery{
		Endpoint: "wh_named_slack",
		Event:    "watch.changed",
		Payload:  []byte(`{"ok":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	rawID, err := q.Enqueue(t.Context(), webhook.Delivery{
		Endpoint: srv.URL,
		Event:    "watch.changed",
		Payload:  []byte(`{"ok":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := q.Drain(t.Context(), 2*time.Second); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if rawHits.Load() != 1 {
		t.Errorf("rawHits = %d, want 1", rawHits.Load())
	}
	gotRaw, err := db.GetDelivery(rawID)
	if err != nil || gotRaw.Status != store.DeliveryDelivered {
		t.Fatalf("raw row = %+v (err=%v), want delivered", gotRaw, err)
	}
	gotNamed, err := db.GetDelivery(namedID)
	if err != nil || gotNamed.Status != store.DeliveryPending {
		t.Fatalf("named endpoint row = %+v (err=%v), want untouched pending", gotNamed, err)
	}
}

func TestNextDueDeliveryAt_ExpiredLeaseBlockedByActiveSibling(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cerr := db.Close(); cerr != nil {
			t.Errorf("close db: %v", cerr)
		}
	})

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	expired := now.Add(-10 * time.Second)
	activeUntil := now.Add(90 * time.Second)

	if err := db.PutDelivery(store.WebhookDelivery{
		ID: "whd_expired", Endpoint: "https://hook.example/a", Event: "e", MsgID: "msg_1",
		Payload: `{}`, Status: store.DeliveryDelivering,
		CreatedAt: expired.Format(time.RFC3339Nano), NextRetryAt: expired.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutDelivery(store.WebhookDelivery{
		ID: "whd_active", Endpoint: "https://hook.example/a", Event: "e", MsgID: "msg_2",
		Payload: `{}`, Status: store.DeliveryDelivering,
		CreatedAt: now.Format(time.RFC3339Nano), NextRetryAt: activeUntil.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}

	// ClaimDueDelivery must return nothing because whd_active holds the endpoint lease.
	if _, ok, err := db.ClaimDueDelivery(now, time.Minute); err != nil || ok {
		t.Fatalf("ClaimDueDelivery = (ok=%t, err=%v), want (false, nil)", ok, err)
	}
	// NextDueDeliveryAt must return activeUntil (future), NOT expired (past), avoiding a tight spin loop.
	nextAt, hasNext, err := db.NextDueDeliveryAt(now)
	if err != nil || !hasNext {
		t.Fatalf("NextDueDeliveryAt = (%v, %t, %v), want (%v, true, nil)", nextAt, hasNext, err, activeUntil)
	}
	if !nextAt.Equal(activeUntil) {
		t.Errorf("NextDueDeliveryAt = %v, want active lease expiry %v", nextAt, activeUntil)
	}

	// RequeueDelivery must refuse the in-flight delivering row atomically.
	if err := db.RequeueDelivery("whd_active"); err == nil {
		t.Error("RequeueDelivery on delivering row succeeded, want error")
	}
}
