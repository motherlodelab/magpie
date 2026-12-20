package extract

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mustWriteStr(t *testing.T, w io.Writer, s string) {
	t.Helper()
	if _, err := io.WriteString(w, s); err != nil {
		t.Errorf("write response: %v", err)
	}
}

func sseInteractionsResponse(t *testing.T, thought, text, status string, inTok, outTok, thoughtTok int) string {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(": keepalive\n\n")
	if thought != "" {
		sb.WriteString(`data: {"event_type":"step.start","index":0,"step":{"type":"thought"}}` + "\n\n")
		b := mustMarshalJSON(t, map[string]any{
			"event_type": "step.delta",
			"index":      0,
			"delta":      map[string]any{"type": "text", "text": thought},
		})
		sb.WriteString("data: " + string(b) + "\n\n")
		sb.WriteString(`data: {"event_type":"step.stop","index":0}` + "\n\n")
	}
	sb.WriteString(`data: {"event_type":"step.start","index":1,"step":{"type":"model_output"}}` + "\n\n")
	for _, chunk := range []string{text[:len(text)/2], text[len(text)/2:]} {
		b := mustMarshalJSON(t, map[string]any{
			"event_type": "step.delta",
			"index":      1,
			"delta":      map[string]any{"type": "text", "text": chunk},
		})
		sb.WriteString("data: " + string(b) + "\n\n")
	}
	sb.WriteString(`data: {"event_type":"step.stop","index":1}` + "\n\n")
	comp := mustMarshalJSON(t, map[string]any{
		"event_type": "interaction.completed",
		"interaction": map[string]any{
			"status": status,
			"usage": map[string]any{
				"total_input_tokens":   inTok,
				"total_output_tokens":  outTok,
				"total_thought_tokens": thoughtTok,
			},
		},
	})
	sb.WriteString("data: " + string(comp) + "\n\n")
	sb.WriteString("data: [DONE]\n\n")
	return sb.String()
}

func seededTokenSource(t *testing.T, access string) *GoogleUltraTokenSource {
	t.Helper()
	store := newMemOAuthStore()
	cred := seedCred(t, store, time.Now().Add(time.Hour).Unix(), "")
	cred.Access = access
	raw := mustMarshalJSON(t, cred)
	if err := store.Save("google-ai-ultra", raw); err != nil {
		t.Fatal(err)
	}
	return NewGoogleUltraTokenSource(GoogleUltraClient{ClientID: "cid", ClientSecret: "csec"}, store)
}

func TestGoogleUltra_ExtractSSE(t *testing.T) {
	sch, err := ParseSchema([]byte(`{"type":"object","properties":{"name":{"type":"string"},"price":{"type":"number"}},"required":["name","price"],"additionalProperties":false}`))
	if err != nil {
		t.Fatal(err)
	}
	var gotPath, gotAuth, gotDPoP, gotUA string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotDPoP = r.Header.Get("DPoP")
		gotUA = r.Header.Get("User-Agent")
		raw, rerr := io.ReadAll(r.Body)
		if rerr != nil {
			t.Errorf("read body: %v", rerr)
		}
		if uerr := json.Unmarshal(raw, &gotBody); uerr != nil {
			t.Errorf("unmarshal body: %v", uerr)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Thought step emits invalid JSON; only model_output must reach parser.
		mustWriteStr(t, w, sseInteractionsResponse(t, "{not json thought}", `{"name":"Widget","price":12.99}`, "completed", 120, 30, 15))
	}))
	defer srv.Close()

	var loggedUsage TokenUsage
	var loggedPurpose string
	ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", sch, seededTokenSource(t, "bearer-tok-1"))
	ex.UserAgent = "magpie/0.1.34"
	ex.Log = func(purpose string, u TokenUsage) {
		loggedPurpose = purpose
		loggedUsage = u
	}

	res, err := ex.Extract(t.Context(), ExtractInput{Markdown: "# Widget\nPrice: $12.99"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if gotPath != "/interactions:createPerUserQuota" {
		t.Errorf("path = %q, want /interactions:createPerUserQuota", gotPath)
	}
	if gotAuth != "Bearer bearer-tok-1" {
		t.Errorf("Authorization = %q, want Bearer bearer-tok-1", gotAuth)
	}
	if gotDPoP != "" {
		t.Errorf("DPoP header MUST be absent on model calls, got %q", gotDPoP)
	}
	if gotUA != "magpie/0.1.34" {
		t.Errorf("User-Agent = %q, want magpie/0.1.34", gotUA)
	}
	if gotBody["store"] != false || gotBody["stream"] != true || gotBody["model"] != "gemini-3.5-flash-lite" {
		t.Errorf("request body flags = %v", gotBody)
	}
	if res.Provider != "google-ai-ultra" || res.Record["name"] != "Widget" || res.Record["price"] != 12.99 {
		t.Errorf("res = %+v", res)
	}
	if res.Usage.PromptTokens != 120 || res.Usage.CompletionTokens != 45 || res.Usage.USDEstimate != 0 {
		t.Errorf("usage = %+v, want prompt=120 completion=45 usd=0", res.Usage)
	}
	if loggedPurpose != "extract" || loggedUsage.USDEstimate != 0 {
		t.Errorf("logged = %q %+v", loggedPurpose, loggedUsage)
	}
}

func TestGoogleUltra_PromptText(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, rerr := io.ReadAll(r.Body)
		if rerr != nil {
			t.Errorf("read body: %v", rerr)
		}
		if uerr := json.Unmarshal(raw, &gotBody); uerr != nil {
			t.Errorf("unmarshal body: %v", uerr)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		mustWriteStr(t, w, sseInteractionsResponse(t, "thinking...", "Plain summary text.", "completed", 50, 10, 5))
	}))
	defer srv.Close()

	ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", nil, seededTokenSource(t, "tok"))
	text, u, err := ex.PromptText(t.Context(), "Be brief.", "Summarize this.")
	if err != nil {
		t.Fatalf("PromptText: %v", err)
	}
	if text != "Plain summary text." {
		t.Errorf("text = %q", text)
	}
	if _, hasRF := gotBody["response_format"]; hasRF {
		t.Errorf("PromptText must omit response_format: %v", gotBody)
	}
	if _, hasMime := gotBody["response_mime_type"]; hasMime {
		t.Errorf("PromptText must omit response_mime_type: %v", gotBody)
	}
	if u.PromptTokens != 50 || u.CompletionTokens != 15 {
		t.Errorf("usage = %+v", u)
	}
}

func TestGoogleUltra_RepairLoop(t *testing.T) {
	sch, err := ParseSchema([]byte(`{"type":"object","properties":{"name":{"type":"string"},"price":{"type":"number"}},"required":["name","price"],"additionalProperties":false}`))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			mustWriteStr(t, w, sseInteractionsResponse(t, "", `{"name":"Widget"}`, "completed", 10, 5, 0))
			return
		}
		mustWriteStr(t, w, sseInteractionsResponse(t, "", `{"name":"Widget","price":9.5}`, "completed", 12, 8, 0))
	}))
	defer srv.Close()

	ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", sch, seededTokenSource(t, "tok"))
	res, err := ex.Extract(t.Context(), ExtractInput{Markdown: "Widget 9.5"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.Attempts != 2 || calls.Load() != 2 {
		t.Errorf("attempts=%d calls=%d, want 2", res.Attempts, calls.Load())
	}
}

func TestGoogleUltra_TruncatedOrBrokenStream(t *testing.T) {
	t.Run("incomplete-status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			mustWriteStr(t, w, sseInteractionsResponse(t, "", `{"partial":`, "incomplete", 10, 5, 0))
		}))
		defer srv.Close()
		ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", nil, seededTokenSource(t, "tok"))
		_, _, err := ex.PromptText(t.Context(), "", "hi")
		if !isTruncation(err) {
			t.Fatalf("err = %v (%T), want truncError", err, err)
		}
	})

	t.Run("premature-eof", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			mustWriteStr(t, w, "data: {\"event_type\":\"step.start\",\"index\":0,\"step\":{\"type\":\"model_output\"}}\n\n")
		}))
		defer srv.Close()
		ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", nil, seededTokenSource(t, "tok"))
		_, _, err := ex.PromptText(t.Context(), "", "hi")
		if err == nil || !strings.Contains(err.Error(), "interaction.completed") {
			t.Fatalf("err = %v, want missing interaction.completed error", err)
		}
	})

	t.Run("sse-error-event", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			mustWriteStr(t, w, "data: {\"event_type\":\"error\",\"error\":{\"message\":\"stream aborted by upstream\"}}\n\n")
		}))
		defer srv.Close()
		ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", nil, seededTokenSource(t, "tok"))
		_, _, err := ex.PromptText(t.Context(), "", "hi")
		if err == nil || !strings.Contains(err.Error(), "stream aborted by upstream") {
			t.Fatalf("err = %v, want upstream message", err)
		}
	})
}

func TestGoogleUltra_RetryPerMinuteNotMonthly(t *testing.T) {
	t.Run("per-minute-retries-and-succeeds", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				mustWriteStr(t, w, `{"error":{"message":"Resource exhausted, retry in a moment"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			mustWriteStr(t, w, sseInteractionsResponse(t, "", "ok", "completed", 5, 2, 0))
		}))
		defer srv.Close()
		ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", nil, seededTokenSource(t, "tok"))
		txt, _, err := ex.PromptText(t.Context(), "", "hi")
		if err != nil || txt != "ok" || calls.Load() != 2 {
			t.Fatalf("txt=%q err=%v calls=%d", txt, err, calls.Load())
		}
	})

	t.Run("monthly-allowance-fails-fast-once", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "90000")
			w.WriteHeader(http.StatusTooManyRequests)
			// >1 KiB google.rpc.Status array proving no 500-byte postJSON truncation!
			padding := strings.Repeat("x", 900)
			mustWriteStr(t, w, fmt.Sprintf(`[{"error":{"code":429,"message":"Rate limit exceeded (%s)","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"Per30DaysUltraAllowance","quotaValue":"1000000"}]}]}}]`, padding))
		}))
		defer srv.Close()
		ex := NewGoogleUltra(srv.URL, "gemini-3.5-flash-lite", nil, seededTokenSource(t, "tok"))
		_, _, err := ex.PromptText(t.Context(), "", "hi")
		if err == nil {
			t.Fatal("expected error")
		}
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want exact 1 (no retry on monthly allowance)", calls.Load())
		}
		if !strings.Contains(err.Error(), "1d 1h") || !strings.Contains(err.Error(), GoogleUltraGuideURL) {
			t.Errorf("err = %v, want 1d 1h and guide URL", err)
		}
		if strings.Contains(strings.ToLower(err.Error()), "choose another model") {
			t.Errorf("monthly allowance error must NOT suggest switching Ultra models: %v", err)
		}
	})

	t.Run("zero-limit-fails-fast-once", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			mustWriteStr(t, w, `{"error":{"message":"Quota exceeded. Please upgrade your tier."}}`)
		}))
		defer srv.Close()
		ex := NewGoogleUltra(srv.URL, "gemini-unknown", nil, seededTokenSource(t, "tok"))
		_, _, err := ex.PromptText(t.Context(), "", "hi")
		if err == nil || calls.Load() != 1 {
			t.Fatalf("err=%v calls=%d, want 1", err, calls.Load())
		}
		if !strings.Contains(err.Error(), "not available on the Google AI Ultra plan") {
			t.Errorf("err = %v", err)
		}
	})
}
