package webhook_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/webhook"
)

var (
	fixtureTS    = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	fixtureEvent = "watch.changed"
	fixtureData  = json.RawMessage(`{"url":"https://example.com/pricing","changed":true,"old_hash":"aaa111","new_hash":"bbb222","diff":"- 10\n+ 20"}`)
)

func loadFormatterFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "formatters", name+".json"))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, raw); err != nil {
		t.Fatalf("compact fixture %s: %v", name, err)
	}
	return compacted.Bytes()
}

func TestFormat_GenericIsByteIdentical(t *testing.T) {
	t.Parallel()

	got, err := webhook.FormatWithOptions("generic", fixtureEvent, fixtureData, webhook.FormatOptions{
		Timestamp: fixtureTS,
	})
	if err != nil {
		t.Fatalf("FormatWithOptions(generic): %v", err)
	}

	// Byte-identical to the fixture file.
	wantFixture := loadFormatterFixture(t, "generic")
	if !bytes.Equal(got, wantFixture) {
		t.Errorf("generic mismatch:\ngot:  %s\nwant: %s", got, wantFixture)
	}

	// Byte-identical to today's desktop envelopeOf({type, timestamp, data}).
	type legacyEnvelope struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		Data      json.RawMessage `json:"data"`
	}
	wantLegacy, err := json.Marshal(legacyEnvelope{
		Type:      fixtureEvent,
		Timestamp: fixtureTS.UTC().Format(time.RFC3339Nano),
		Data:      fixtureData,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, wantLegacy) {
		t.Errorf("generic != legacy envelopeOf:\ngot:  %s\nwant: %s", got, wantLegacy)
	}

	// Plain Format("generic", ...) produces valid JSON with the same shape.
	gotDefault, err := webhook.Format("generic", fixtureEvent, fixtureData)
	if err != nil {
		t.Fatalf("Format(generic): %v", err)
	}
	var env legacyEnvelope
	if err := json.Unmarshal(gotDefault, &env); err != nil {
		t.Fatalf("unmarshal Format(generic): %v", err)
	}
	if env.Type != fixtureEvent || env.Timestamp == "" || !bytes.Equal(env.Data, fixtureData) {
		t.Errorf("Format(generic) decoded = %+v", env)
	}

	// Unknown target fails loudly.
	if _, err := webhook.Format("bogus", fixtureEvent, fixtureData); err == nil {
		t.Error("Format(bogus) = nil error, want unknown target error")
	}
}

func TestFormat_Slack(t *testing.T) {
	t.Parallel()

	got, err := webhook.FormatWithOptions("slack", fixtureEvent, fixtureData, webhook.FormatOptions{
		Timestamp: fixtureTS,
	})
	if err != nil {
		t.Fatalf("FormatWithOptions(slack): %v", err)
	}
	want := loadFormatterFixture(t, "slack")
	if !bytes.Equal(got, want) {
		t.Errorf("slack mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestFormat_Discord(t *testing.T) {
	t.Parallel()

	got, err := webhook.FormatWithOptions("discord", fixtureEvent, fixtureData, webhook.FormatOptions{
		Timestamp: fixtureTS,
	})
	if err != nil {
		t.Fatalf("FormatWithOptions(discord): %v", err)
	}
	want := loadFormatterFixture(t, "discord")
	if !bytes.Equal(got, want) {
		t.Errorf("discord mismatch:\ngot:  %s\nwant: %s", got, want)
	}

	// Discord rejects empty bodies: even with minimal data, content must be non-empty.
	minimal, err := webhook.Format("discord", "webhook.test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Format(discord, empty): %v", err)
	}
	var parsed struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(minimal, &parsed); err != nil {
		t.Fatalf("unmarshal discord minimal: %v", err)
	}
	if parsed.Content == "" {
		t.Error("discord content is empty — Discord rejects empty bodies")
	}
}

func TestFormat_Teams(t *testing.T) {
	t.Parallel()

	got, err := webhook.FormatWithOptions("teams", fixtureEvent, fixtureData, webhook.FormatOptions{
		Timestamp: fixtureTS,
	})
	if err != nil {
		t.Fatalf("FormatWithOptions(teams): %v", err)
	}
	want := loadFormatterFixture(t, "teams")
	if !bytes.Equal(got, want) {
		t.Errorf("teams mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestFormat_PagerDuty(t *testing.T) {
	t.Parallel()

	got, err := webhook.FormatWithOptions("pagerduty", fixtureEvent, fixtureData, webhook.FormatOptions{
		Timestamp:  fixtureTS,
		RoutingKey: "rk_test_0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("FormatWithOptions(pagerduty): %v", err)
	}
	want := loadFormatterFixture(t, "pagerduty")
	if !bytes.Equal(got, want) {
		t.Errorf("pagerduty mismatch:\ngot:  %s\nwant: %s", got, want)
	}

	// Ergonomic Format("pagerduty", ...) still emits a valid Events API v2 trigger.
	plain, err := webhook.Format("pagerduty", "crawl.failed", json.RawMessage(`{"seed_url":"https://example.com","error":"timeout"}`))
	if err != nil {
		t.Fatalf("Format(pagerduty): %v", err)
	}
	var pd struct {
		EventAction string `json:"event_action"`
		Payload     struct {
			Summary  string `json:"summary"`
			Severity string `json:"severity"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(plain, &pd); err != nil {
		t.Fatalf("unmarshal pagerduty: %v", err)
	}
	if pd.EventAction != "trigger" || pd.Payload.Severity != "error" || pd.Payload.Summary == "" {
		t.Errorf("pagerduty crawl.failed = %+v, want trigger/error/non-empty summary", pd)
	}
}
