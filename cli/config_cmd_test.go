package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestConfigSet_OllamaHost(t *testing.T) {
	testEnv(t, "cache.db")
	t.Cleanup(resetGlobals)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	initial := "# operator comment\nextract_provider: ollama\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"--config", cfgPath, "config", "set", "ollama_host", "http://h:11434"})
	var err error
	captureOutput(t, func() {
		err = root.Execute()
	})
	if err != nil {
		t.Fatalf("config set ollama_host: %v", err)
	}

	after := string(mustRead(t, cfgPath))
	beforeLines := strings.Split(strings.TrimSuffix(initial, "\n"), "\n")
	afterLines := strings.Split(strings.TrimSuffix(after, "\n"), "\n")
	if len(afterLines) != len(beforeLines)+1 {
		t.Fatalf("expected exactly 1 new line in config.yaml:\nbefore:\n%s\nafter:\n%s", initial, after)
	}
	for i := range beforeLines {
		if afterLines[i] != beforeLines[i] {
			t.Errorf("line %d mutated: got %q, want %q", i, afterLines[i], beforeLines[i])
		}
	}
	if afterLines[len(afterLines)-1] != "ollama_host: http://h:11434" {
		t.Errorf("added line = %q, want %q", afterLines[len(afterLines)-1], "ollama_host: http://h:11434")
	}

	// `config show` prints the configured ollama_host.
	resetGlobals()
	showRoot := rootCmd()
	showRoot.SetArgs([]string{"--config", cfgPath, "config", "show"})
	stdout, _ := captureOutput(t, func() {
		err = showRoot.Execute()
	})
	if err != nil {
		t.Fatalf("config show: %v", err)
	}
	var shown map[string]any
	if err := json.Unmarshal([]byte(stdout), &shown); err != nil {
		t.Fatalf("config show invalid JSON: %v\n%s", err, stdout)
	}
	if shown["ollama_host"] != "http://h:11434" {
		t.Errorf("config show ollama_host = %v, want http://h:11434", shown["ollama_host"])
	}

	// Bad path is rejected with exit 2 and leaves the file untouched.
	resetGlobals()
	badRoot := rootCmd()
	badRoot.SetArgs([]string{"--config", cfgPath, "config", "set", "ollama_host", "http://h/custom"})
	captureOutput(t, func() {
		err = badRoot.Execute()
	})
	if codeOf(err) != 2 {
		t.Errorf("bad ollama_host exit = %d (err=%v), want 2", codeOf(err), err)
	}
	if got := string(mustRead(t, cfgPath)); got != after {
		t.Fatalf("bad config set mutated file:\nbefore=%q\nafter=%q", after, got)
	}
}

func TestScrape_OllamaHostRoutingAndBadPathExit2(t *testing.T) {
	testEnv(t, "cache.db")
	t.Cleanup(resetGlobals)

	// Target server for ollama_host (must receive /v1/chat/completions).
	var gotPath atomic.Value
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath.Store(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(openAIEnvelope(`{"name":"Widget","price":12.99}`))); err != nil {
			t.Errorf("write fake ollama response: %v", err)
		}
	}))
	t.Cleanup(ollamaSrv.Close)

	// Decoy MAGPIE_BASE_URL server — must NOT be hit when ollama_host is set.
	var decoyHits atomic.Int32
	decoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decoyHits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	t.Cleanup(decoy.Close)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("extract_provider: ollama\nollama_host: "+ollamaSrv.URL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_BASE_URL", decoy.URL)
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")

	resetGlobals()
	cfgFile = cfgPath
	var err error
	captureOutput(t, func() {
		err = runScrape(t.Context(), writeFileSite(t, 1), scrapeOptions{
			Schema: priceSchema(t), Format: "json", Render: "static", Provider: "ollama", Model: "llama3.1",
		})
	})
	if err != nil {
		t.Fatalf("scrape with ollama_host: %v", err)
	}
	if decoyHits.Load() != 0 {
		t.Errorf("MAGPIE_BASE_URL decoy received %d calls, want 0 (ollama_host must win)", decoyHits.Load())
	}
	if p, _ := gotPath.Load().(string); p != "/v1/chat/completions" {
		t.Errorf("remote ollama request path = %q, want /v1/chat/completions", p)
	}

	// Bad OLLAMA_HOST path exits 2 pre-I/O without fetching.
	resetGlobals()
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "http://h/custom")
	err = runScrape(t.Context(), "file:///nonexistent-ollama-bad-path.html", scrapeOptions{
		Schema: priceSchema(t), Format: "json", Render: "static", Provider: "ollama", Model: "llama3.1",
	})
	if codeOf(err) != 2 {
		t.Fatalf("bad OLLAMA_HOST exit = %d (err=%v), want 2", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "/custom") {
		t.Errorf("err = %q, want path /custom named", err.Error())
	}
}
