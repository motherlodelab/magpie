package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResearch_CorpusHeadlessGate(t *testing.T) {
	dir := t.TempDir()
	note := filepath.Join(dir, "doc.md")
	if err := os.WriteFile(note, []byte("# Local doc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()

	_, _, _, _, ts := syncServer(t, "")
	reqBytes, err := json.Marshal(map[string]any{
		"question": "summarize",
		"options":  map[string]any{"corpus": []string{note}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unset MAGPIE_CORPUS_ROOT must refuse POST /api/v1/research with options.corpus.
	t.Setenv("MAGPIE_CORPUS_ROOT", "")
	code, body, _ := post(t, ts, "/api/v1/research", string(reqBytes))
	if code != http.StatusBadRequest {
		t.Fatalf("unset root status = %d, want 400 (body=%s)", code, body)
	}
	if !strings.Contains(body, "MAGPIE_CORPUS_ROOT") {
		t.Errorf("body = %s, want MAGPIE_CORPUS_ROOT", body)
	}

	// Path outside MAGPIE_CORPUS_ROOT must also be refused with 400.
	t.Setenv("MAGPIE_CORPUS_ROOT", other)
	code, body, _ = post(t, ts, "/api/v1/research", string(reqBytes))
	if code != http.StatusBadRequest {
		t.Fatalf("outside root status = %d, want 400 (body=%s)", code, body)
	}
	if !strings.Contains(body, "MAGPIE_CORPUS_ROOT") {
		t.Errorf("body = %s, want MAGPIE_CORPUS_ROOT", body)
	}
}
