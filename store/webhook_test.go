package store_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func TestWebhookDeliveries_SchemaVersionStaysOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wh.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	n, err := db.TableCount("webhook_deliveries")
	if err != nil {
		t.Fatalf("webhook_deliveries table missing: %v", err)
	}
	if n != 0 {
		t.Errorf("fresh webhook_deliveries count = %d, want 0", n)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if v := rawUserVersion(t, path, -1); v != 1 {
		t.Fatalf("PRAGMA user_version = %d, want 1", v)
	}
}

func TestWebhookDeliveries_PutClaimFinishListCount(t *testing.T) {
	db := openTempDB(t)
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	d1 := store.WebhookDelivery{
		ID:          "whd_1",
		Endpoint:    "ep_a",
		Event:       "watch.changed",
		MsgID:       "msg_1",
		Payload:     `{"url":"https://example.com/1"}`,
		Status:      store.DeliveryPending,
		CreatedAt:   t0.Format(time.RFC3339Nano),
		NextRetryAt: t0.Format(time.RFC3339Nano),
	}
	d2 := store.WebhookDelivery{
		ID:          "whd_2",
		Endpoint:    "ep_a",
		Event:       "watch.changed",
		MsgID:       "msg_2",
		Payload:     `{"url":"https://example.com/2"}`,
		Status:      store.DeliveryPending,
		CreatedAt:   t0.Add(time.Second).Format(time.RFC3339Nano),
		NextRetryAt: t0.Add(time.Second).Format(time.RFC3339Nano),
	}
	d3 := store.WebhookDelivery{
		ID:          "whd_3",
		Endpoint:    "ep_b",
		Event:       "crawl.finished",
		MsgID:       "msg_3",
		Payload:     `{"run_id":"r1"}`,
		Status:      store.DeliveryPending,
		CreatedAt:   t0.Add(2 * time.Second).Format(time.RFC3339Nano),
		NextRetryAt: t0.Add(2 * time.Second).Format(time.RFC3339Nano),
	}
	for _, d := range []store.WebhookDelivery{d1, d2, d3} {
		if err := db.PutDelivery(d); err != nil {
			t.Fatalf("PutDelivery(%s): %v", d.ID, err)
		}
	}

	if n, err := db.CountDeliveries(store.DeliveryPending); err != nil || n != 3 {
		t.Fatalf("CountDeliveries(pending) = %d, %v; want 3", n, err)
	}

	now := t0.Add(5 * time.Second)
	lease := 2 * time.Minute

	// Claim 1: oldest due row (whd_1 on ep_a).
	c1, ok, err := db.ClaimDueDelivery(now, lease)
	if err != nil || !ok || c1.ID != "whd_1" || c1.Status != store.DeliveryDelivering {
		t.Fatalf("Claim 1 = (%+v, %v, %v), want whd_1 delivering", c1, ok, err)
	}

	// Claim 2: ep_a is active in-lease, so whd_2 is skipped and whd_3 (ep_b) is claimed!
	c2, ok, err := db.ClaimDueDelivery(now, lease)
	if err != nil || !ok || c2.ID != "whd_3" {
		t.Fatalf("Claim 2 = (%+v, %v, %v), want whd_3 (per-endpoint exclusion)", c2, ok, err)
	}

	// Claim 3: both ep_a and ep_b are active -> nothing claimable.
	if c3, ok, err := db.ClaimDueDelivery(now, lease); err != nil || ok {
		t.Fatalf("Claim 3 = (%+v, %v, %v), want none while both endpoints active", c3, ok, err)
	}

	// Finish whd_1 as delivered -> unlocks ep_a -> whd_2 is now claimable.
	if err := db.FinishDelivery("whd_1", store.DeliveryOutcome{
		Status:     store.DeliveryDelivered,
		HTTPCode:   200,
		LatencyMs:  42,
		Attempts:   1,
		FinishedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatalf("FinishDelivery(whd_1): %v", err)
	}
	c4, ok, err := db.ClaimDueDelivery(now.Add(time.Second), lease)
	if err != nil || !ok || c4.ID != "whd_2" {
		t.Fatalf("Claim 4 = (%+v, %v, %v), want whd_2 after whd_1 finished", c4, ok, err)
	}

	// Finish whd_2 as dead and whd_3 as pending (scheduled for retry).
	if err := db.FinishDelivery("whd_2", store.DeliveryOutcome{
		Status:     store.DeliveryDead,
		HTTPCode:   500,
		LatencyMs:  15,
		Error:      "HTTP 500",
		Attempts:   4,
		FinishedAt: now.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("FinishDelivery(whd_2): %v", err)
	}
	if err := db.FinishDelivery("whd_3", store.DeliveryOutcome{
		Status:      store.DeliveryPending,
		HTTPCode:    503,
		LatencyMs:   20,
		Error:       "HTTP 503",
		Attempts:    1,
		NextRetryAt: now.Add(10 * time.Second),
	}); err != nil {
		t.Fatalf("FinishDelivery(whd_3): %v", err)
	}

	// Verify counts.
	for status, want := range map[string]int{
		store.DeliveryDelivered: 1,
		store.DeliveryDead:      1,
		store.DeliveryPending:   1,
		"":                      3,
	} {
		if got, err := db.CountDeliveries(status); err != nil || got != want {
			t.Errorf("CountDeliveries(%q) = %d, %v; want %d", status, got, err, want)
		}
	}

	// Verify ListDeliveries filters and newest-first order.
	allA, err := db.ListDeliveries("ep_a", "", 10)
	if err != nil || len(allA) != 2 || allA[0].ID != "whd_2" || allA[1].ID != "whd_1" {
		t.Errorf("ListDeliveries(ep_a) = %+v (%v), want [whd_2, whd_1]", allA, err)
	}
	deadOnly, err := db.ListDeliveries("", store.DeliveryDead, 10)
	if err != nil || len(deadOnly) != 1 || deadOnly[0].ID != "whd_2" || deadOnly[0].Error != "HTTP 500" {
		t.Errorf("ListDeliveries(dead) = %+v (%v), want [whd_2]", deadOnly, err)
	}
	limited, err := db.ListDeliveries("", "", 2)
	if err != nil || len(limited) != 2 {
		t.Errorf("ListDeliveries(limit=2) = %d (%v), want 2", len(limited), err)
	}
}

func TestWebhookDeliveries_LeaseReclaim(t *testing.T) {
	db := openTempDB(t)
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if err := db.PutDelivery(store.WebhookDelivery{
		ID:          "whd_stuck",
		Endpoint:    "ep_x",
		Event:       "watch.changed",
		MsgID:       "msg_stuck",
		Payload:     `{"a":1}`,
		Status:      store.DeliveryPending,
		CreatedAt:   t0.Format(time.RFC3339Nano),
		NextRetryAt: t0.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}

	lease := 2 * time.Minute
	c1, ok, err := db.ClaimDueDelivery(t0, lease)
	if err != nil || !ok || c1.ID != "whd_stuck" {
		t.Fatalf("first claim = (%+v, %v, %v)", c1, ok, err)
	}
	// Before lease expires: not reclaimed.
	if _, ok, err := db.ClaimDueDelivery(t0.Add(lease-time.Second), lease); err != nil || ok {
		t.Fatalf("claim before lease expiry = (%v, %v), want false", ok, err)
	}
	// At/after lease expiry: reclaimed!
	c2, ok, err := db.ClaimDueDelivery(t0.Add(lease), lease)
	if err != nil || !ok || c2.ID != "whd_stuck" || c2.MsgID != "msg_stuck" {
		t.Fatalf("reclaim at lease expiry = (%+v, %v, %v), want whd_stuck", c2, ok, err)
	}
}

func TestWebhookDeliveries_RequeueKeepsMsgID(t *testing.T) {
	db := openTempDB(t)
	t0 := time.Now().UTC().Add(-time.Minute)
	if err := db.PutDelivery(store.WebhookDelivery{
		ID:          "whd_dead",
		Endpoint:    "ep_r",
		Event:       "watch.changed",
		MsgID:       "msg_same_id",
		Payload:     `{"ok":false}`,
		Status:      store.DeliveryDead,
		HTTPCode:    500,
		LatencyMs:   10,
		Error:       "HTTP 500",
		Attempts:    4,
		CreatedAt:   t0.Format(time.RFC3339Nano),
		NextRetryAt: t0.Format(time.RFC3339Nano),
		FinishedAt:  t0.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.RequeueDelivery("whd_dead"); err != nil {
		t.Fatalf("RequeueDelivery: %v", err)
	}
	got, err := db.GetDelivery("whd_dead")
	if err != nil {
		t.Fatalf("GetDelivery: %v", err)
	}
	if got.Status != store.DeliveryPending || got.MsgID != "msg_same_id" || got.Attempts != 0 || got.Error != "" || got.FinishedAt != "" {
		t.Errorf("after requeue = %+v, want pending, same msg_id, attempts=0, cleared error/finished_at", got)
	}

	if err := db.RequeueDelivery("whd_missing"); !errors.Is(err, store.ErrNoDelivery) {
		t.Errorf("RequeueDelivery(missing) = %v, want ErrNoDelivery", err)
	}
}
