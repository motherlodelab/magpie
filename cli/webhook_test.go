package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/store"
)

func TestWatchCmd_OnceOutputUnchanged(t *testing.T) {
	dbPath := testEnv(t, "watch_once_persist.db")
	var flip atomic.Bool
	pageURL := watchOrigin(t, &flip)

	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) //nolint:errcheck // test sink
		w.WriteHeader(int(statusCode.Load()))
	}))
	defer srv.Close()

	// Baseline: silence on stdout and stderr.
	resetGlobals()
	root := rootCmd()
	var err error
	out1, err1 := captureOutput(t, func() {
		root.SetArgs([]string{"watch", pageURL, "--every", "30m", "--once", "--render", "static", "--webhook", srv.URL})
		_, err = executeFor(root)
	})
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if out1 != "" || err1 != "" {
		t.Errorf("baseline output = (%q, %q), want empty stdout and stderr", out1, err1)
	}

	// Change with 200 sink: exact stdout prefix, empty stderr, 1 delivered row.
	flip.Store(true)
	resetGlobals()
	root2 := rootCmd()
	out2, err2 := captureOutput(t, func() {
		root2.SetArgs([]string{"watch", pageURL, "--every", "30m", "--once", "--render", "static", "--webhook", srv.URL})
		_, err = executeFor(root2)
	})
	if err != nil {
		t.Fatalf("change 200: %v", err)
	}
	if !strings.HasPrefix(out2, "changed=true old=") || err2 != "" {
		t.Errorf("change 200 output = (%q, %q), want changed=true prefix and empty stderr", out2, err2)
	}

	// Change back with 500 sink: exact stderr warning preserved, 1 pending row added.
	statusCode.Store(http.StatusInternalServerError)
	flip.Store(false)
	resetGlobals()
	root3 := rootCmd()
	out3, err3 := captureOutput(t, func() {
		root3.SetArgs([]string{"watch", pageURL, "--every", "30m", "--once", "--render", "static", "--webhook", srv.URL})
		_, err = executeFor(root3)
	})
	if err != nil {
		t.Fatalf("change 500: %v", err)
	}
	if !strings.HasPrefix(out3, "changed=true old=") {
		t.Errorf("change 500 stdout = %q, want changed=true prefix", out3)
	}
	if err3 != "watch: webhook failed: HTTP 500\n" {
		t.Errorf("change 500 stderr = %q, want exact %q", err3, "watch: webhook failed: HTTP 500\n")
	}

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // test cleanup
	rows, err := db.ListDeliveries("", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("webhook_deliveries rows = %d, want 2", len(rows))
	}
	if rows[0].Status != store.DeliveryPending || rows[1].Status != store.DeliveryDelivered {
		t.Errorf("rows statuses = [%s, %s], want [pending, delivered]", rows[0].Status, rows[1].Status)
	}
	for _, r := range rows {
		if !strings.HasPrefix(r.MsgID, "msg_") || len(r.MsgID) != 28 {
			t.Errorf("msg_id = %q, want msg_<24 hex>", r.MsgID)
		}
	}
}

func TestWebhookCmd_DeliveriesFilters(t *testing.T) {
	dbPath := testEnv(t, "wh_deliveries.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	seed := []store.WebhookDelivery{
		{ID: "whd_1", Endpoint: "ep_a", Event: "watch.changed", MsgID: "msg_1", Payload: `{}`, Status: store.DeliveryDelivered, HTTPCode: 200, Attempts: 1, CreatedAt: t0.Format(time.RFC3339Nano)},
		{ID: "whd_2", Endpoint: "ep_a", Event: "watch.changed", MsgID: "msg_2", Payload: `{}`, Status: store.DeliveryDead, HTTPCode: 500, Error: "HTTP 500", Attempts: 4, CreatedAt: t0.Add(time.Second).Format(time.RFC3339Nano)},
		{ID: "whd_3", Endpoint: "ep_a", Event: "crawl.failed", MsgID: "msg_3", Payload: `{}`, Status: store.DeliveryDead, HTTPCode: 503, Error: "HTTP 503", Attempts: 4, CreatedAt: t0.Add(2 * time.Second).Format(time.RFC3339Nano)},
		{ID: "whd_4", Endpoint: "ep_b", Event: "watch.changed", MsgID: "msg_4", Payload: `{}`, Status: store.DeliveryDead, HTTPCode: 400, Error: "HTTP 400", Attempts: 1, CreatedAt: t0.Add(3 * time.Second).Format(time.RFC3339Nano)},
	}
	for _, d := range seed {
		if err := db.PutDelivery(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Filtered JSON output.
	resetGlobals()
	root := rootCmd()
	var execErr error
	out, _ := captureOutput(t, func() {
		root.SetArgs([]string{"webhook", "deliveries", "--endpoint", "ep_a", "--status", "dead", "--limit", "5", "--json"})
		_, execErr = executeFor(root)
	})
	if execErr != nil {
		t.Fatalf("deliveries --json: %v", execErr)
	}
	var got []store.WebhookDelivery
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal deliveries: %v\nraw: %s", err, out)
	}
	if len(got) != 2 || got[0].ID != "whd_3" || got[1].ID != "whd_2" {
		t.Errorf("filtered rows = %+v, want [whd_3, whd_2]", got)
	}

	// Invalid status exits 2.
	resetGlobals()
	rootBad := rootCmd()
	captureOutput(t, func() {
		rootBad.SetArgs([]string{"webhook", "deliveries", "--status", "bogus"})
		execErr = rootBad.Execute()
	})
	if codeOf(execErr) != 2 {
		t.Errorf("bad status exit = %d (err=%v), want 2", codeOf(execErr), execErr)
	}
}

func TestWebhookCmd_Replay(t *testing.T) {
	dbPath := testEnv(t, "wh_replay.db")

	var mu sync.Mutex
	var gotIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) //nolint:errcheck // test sink
		mu.Lock()
		gotIDs = append(gotIDs, r.Header.Get("webhook-id"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutDelivery(store.WebhookDelivery{
		ID:       "whd_replay_1",
		Endpoint: srv.URL,
		Event:    "watch.changed",
		MsgID:    "msg_keep_same_id",
		Payload:  `{"changed":true}`,
		Status:   store.DeliveryDead,
		HTTPCode: 500,
		Error:    "HTTP 500",
		Attempts: 4,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	resetGlobals()
	root := rootCmd()
	var execErr error
	out, _ := captureOutput(t, func() {
		root.SetArgs([]string{"webhook", "replay", "whd_replay_1"})
		_, execErr = executeFor(root)
	})
	if execErr != nil {
		t.Fatalf("replay: %v", execErr)
	}
	if !strings.Contains(out, "delivered") || !strings.Contains(out, "msg_keep_same_id") {
		t.Errorf("replay output = %q, want delivered and msg_keep_same_id", out)
	}

	mu.Lock()
	ids := append([]string(nil), gotIDs...)
	mu.Unlock()
	if len(ids) != 1 || ids[0] != "msg_keep_same_id" {
		t.Errorf("receiver webhook-ids = %v, want [msg_keep_same_id]", ids)
	}

	// Unknown id fails naming the id.
	resetGlobals()
	rootMiss := rootCmd()
	_, stderr := captureOutput(t, func() {
		rootMiss.SetArgs([]string{"webhook", "replay", "whd_nope"})
		_, execErr = executeFor(rootMiss)
	})
	if execErr == nil || !strings.Contains(stderr, "whd_nope") {
		t.Errorf("unknown replay = (%v, stderr=%q), want error naming whd_nope", execErr, stderr)
	}
}

func TestWebhookCmd_Flush(t *testing.T) {
	dbPath := testEnv(t, "wh_flush.db")

	// Empty queue: exits 0 with "nothing due".
	resetGlobals()
	root := rootCmd()
	var execErr error
	out, _ := captureOutput(t, func() {
		root.SetArgs([]string{"webhook", "flush", "--wait", "5s"})
		_, execErr = executeFor(root)
	})
	if execErr != nil {
		t.Fatalf("flush empty: %v", execErr)
	}
	if !strings.Contains(out, "nothing due") {
		t.Errorf("flush empty stdout = %q, want 'nothing due'", out)
	}

	// Seed two pending deliveries and flush them.
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) //nolint:errcheck // test sink
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	for _, id := range []string{"whd_f1", "whd_f2"} {
		if err := db.PutDelivery(store.WebhookDelivery{
			ID:          id,
			Endpoint:    srv.URL,
			Event:       "watch.changed",
			MsgID:       "msg_" + id,
			Payload:     `{"ok":true}`,
			Status:      store.DeliveryPending,
			CreatedAt:   past,
			NextRetryAt: past,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	resetGlobals()
	root2 := rootCmd()
	out2, _ := captureOutput(t, func() {
		root2.SetArgs([]string{"webhook", "flush", "--wait", "5s"})
		_, execErr = executeFor(root2)
	})
	if execErr != nil {
		t.Fatalf("flush pending: %v", execErr)
	}
	if hits.Load() != 2 {
		t.Errorf("flush hits = %d, want 2", hits.Load())
	}
	if !strings.Contains(out2, "pending=0") {
		t.Errorf("flush output = %q, want pending=0 summary", out2)
	}
}
