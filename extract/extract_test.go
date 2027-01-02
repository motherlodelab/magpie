package extract_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

type fakeProvider struct {
	t      *testing.T
	mu     sync.Mutex
	script []string
	calls  int
	bodies []string
	// headers parallels bodies: one cloned header map per call, so the
	// session/Referer/UA wire contract is assertable.
	headers []http.Header
	// paths parallels bodies: "METHOD /path" per call, so a provider's
	// route (/chat/completions vs /v1/messages) is assertable on the wire.
	paths  []string
	status int
}

func newFakeProvider(t *testing.T, script ...string) (*httptest.Server, *fakeProvider) {
	t.Helper()
	// Hermetic by contract: ambient MAGPIE_* env (real endpoints/keys)
	// must never redirect the fake provider's adapter.
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_OPENAI_API_KEY", "")
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_OLLAMA_URL", "")
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")
	fp := &fakeProvider{t: t, script: script, status: 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, rerr := io.ReadAll(r.Body)
		if rerr != nil {
			http.Error(w, rerr.Error(), http.StatusBadRequest)
			return
		}
		fp.mu.Lock()
		defer fp.mu.Unlock()
		fp.calls++
		fp.bodies = append(fp.bodies, string(body))
		fp.headers = append(fp.headers, r.Header.Clone())
		fp.paths = append(fp.paths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(fp.status)
		idx := min(fp.calls-1, len(fp.script)-1)
		if _, werr := io.WriteString(w, fp.script[idx]); werr != nil {
			fp.t.Errorf("write: %v", werr)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fp
}

func (f *fakeProvider) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func (f *fakeProvider) lastHeader(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.headers) == 0 {
		return ""
	}
	return f.headers[len(f.headers)-1].Get(key)
}

func (f *fakeProvider) lastBody(t *testing.T) map[string]any {
	t.Helper()
	return f.body(t, f.callCount()-1)
}

// body decodes the recorded request body of call i (0-based).
func (f *fakeProvider) body(t *testing.T, i int) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.bodies) {
		t.Fatalf("call %d not recorded (%d calls)", i, len(f.bodies))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(f.bodies[i]), &m); err != nil {
		t.Fatalf("request body not JSON: %v", err)
	}
	return m
}

// lastPath is "METHOD /path" of the most recent call.
func (f *fakeProvider) lastPath() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) == 0 {
		return ""
	}
	return f.paths[len(f.paths)-1]
}

func openAIEnvelope(raw string) string {
	b, merr := json.Marshal(raw)
	if merr != nil {
		panic(merr) // marshaling a string cannot fail
	}
	return `{"choices":[{"message":{"content":` + string(b) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
}

func anthropicEnvelope(raw string) string {
	b, merr := json.Marshal(raw)
	if merr != nil {
		panic(merr) // marshaling a string cannot fail
	}
	return `{"content":[{"type":"text","text":` + string(b) + `}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`
}

// openAIEnvelopeCost wraps raw output in a chat-completions body whose
// usage includes provider-computed "cost" (the OpenRouter shape).
func openAIEnvelopeCost(raw string, cost float64) string {
	b, merr := json.Marshal(raw)
	if merr != nil {
		panic(merr) // marshaling a string cannot fail
	}
	return `{"choices":[{"message":{"content":` + string(b) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"cost":` + itoa(cost) + `}}`
}

func itoa(f float64) string {
	b, merr := json.Marshal(f) // canonical float rendering
	if merr != nil {
		panic(merr) // marshaling a float cannot fail
	}
	return string(b)
}

func mustLoadSchema(t *testing.T, path string) *extract.Schema {
	t.Helper()
	sch, err := extract.LoadSchema(path)
	if err != nil {
		t.Fatalf("LoadSchema(%s): %v", path, err)
	}
	return sch
}

func TestRepairLoopInvalidThenValid(t *testing.T) {
	srv, fp := newFakeProvider(t,
		openAIEnvelope(`{"name":"Widget","price":"12.99"}`),
		openAIEnvelope(`{"name":"Widget","price":12.99}`),
	)
	ex := extract.NewOpenAI(srv.URL, "test-key", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget\n\nPrice: 12.99"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if fp.callCount() != 2 {
		t.Fatalf("calls = %d, want exactly 2", fp.callCount())
	}
	if !strings.Contains(fp.bodies[1], "at '/price'") {
		t.Errorf("repair prompt missing validator text; body[1] = %q", fp.bodies[1])
	}
	if got.Record["price"] != 12.99 {
		t.Errorf("price = %v, want 12.99", got.Record["price"])
	}
}

func TestRepairLoopExhausted(t *testing.T) {
	srv, fp := newFakeProvider(t,
		openAIEnvelope(`{"name":"Widget","price":"x"}`),
		openAIEnvelope(`{"name":"Widget","price":"y"}`),
		openAIEnvelope(`{"name":"Widget","price":"z"}`),
	)
	ex := extract.NewOpenAI(srv.URL, "test-key", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	_, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err == nil {
		t.Fatal("expected error after 3 invalid attempts, got nil")
	}
	if !strings.Contains(err.Error(), "at '/price'") {
		t.Errorf("error missing validator text: %v", err)
	}
	if fp.callCount() != 3 {
		t.Errorf("calls = %d, want 3", fp.callCount())
	}
}

func TestAnthropicRepair(t *testing.T) {
	srv, fp := newFakeProvider(t,
		anthropicEnvelope(`{"name":"Widget","price":"12.99"}`),
		anthropicEnvelope(`{"name":"Widget","price":12.99}`),
	)
	ex := extract.NewAnthropic(srv.URL, "test-key", "claude-sonnet-5", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	_, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if fp.callCount() != 2 {
		t.Fatalf("calls = %d, want 2", fp.callCount())
	}
	var req map[string]any
	if err := json.Unmarshal([]byte(fp.bodies[0]), &req); err != nil {
		t.Fatalf("request not JSON: %v", err)
	}
	if _, ok := req["output_config"]; !ok {
		t.Error("anthropic request missing output_config")
	}
}

func TestTruncation(t *testing.T) {
	srv, _ := newFakeProvider(t, `{"content":[{"type":"text","text":"{}"}],"stop_reason":"max_tokens","usage":{"input_tokens":1,"output_tokens":1}}`)
	ex := extract.NewAnthropic(srv.URL, "k", "claude-sonnet-5", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	_, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "x"})
	if err == nil || !strings.Contains(err.Error(), "truncat") {
		t.Fatalf("expected truncation error, got %v", err)
	}
}

func TestSchemaErrorText(t *testing.T) {
	sch := mustLoadSchema(t, "../testdata/extract/price.yaml")
	raw, err := os.ReadFile("../testdata/extract/invalid-doc.json")
	if err != nil {
		t.Fatal(err)
	}
	err = sch.Validate(raw)
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "at '/price'") {
		t.Errorf("error text = %q, want at '/price'", err.Error())
	}
}

func TestUnknownCoerce(t *testing.T) {
	_, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"a":{"type":"string","x-magpie":{"coerce":"frobnicate"}}}}`))
	if err == nil || !strings.Contains(err.Error(), "frobnicate") {
		t.Fatalf("expected unknown-coerce error, got %v", err)
	}
}

func TestCoerceEURDecimal(t *testing.T) {
	cases := map[string]struct {
		in   string
		want float64
	}{
		"euro suffix + comma": {"1 234,56 €", 1234.56},
		"plain":               {"12.99", 12.99},
		"symbol only":         {"€7,5", 7.5},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := extract.Coerce("eur_decimal", c.in)
			if err != nil {
				t.Fatalf("Coerce: %v", err)
			}
			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestCoerceVectors(t *testing.T) {
	for _, tc := range []struct {
		kind string
		in   string
		want any
	}{{"int", "42", 42}, {"trim", "  x  ", "x"}, {"bool", "ja", true}} {
		v, err := extract.Coerce(tc.kind, tc.in)
		if err != nil {
			t.Fatalf("Coerce(%s): %v", tc.kind, err)
		}
		if v != tc.want {
			t.Errorf("Coerce(%s) = %v, want %v", tc.kind, v, tc.want)
		}
	}
	if v, err := extract.Coerce("iso_date", "12.03.2024"); err != nil || v != "2024-03-12" {
		t.Errorf("iso_date: %v %v", v, err)
	}
	if v, err := extract.ApplyRegex(`[0-9]+[.,][0-9]{2}`, "price 12,99 EUR"); err != nil || v != "12,99" {
		t.Errorf("regex: %v %v", v, err)
	}
}

func TestJSONLDWalk(t *testing.T) {
	side := json.RawMessage(`{"offers":{"price":"49.99"}}`)
	v, ok := extract.JSONLDWalk(side, "$.offers.price")
	if !ok || v != "49.99" {
		t.Errorf("walk: %v %v", v, ok)
	}
}

func TestCostTable(t *testing.T) {
	if c := extract.EstimateCost("gpt-4o-mini", 1_000_000, 1_000_000); c != 0.75 {
		t.Errorf("cost = %v, want 0.75", c)
	}
	if c := extract.EstimateCost("no-such-model", 1000, 1000); c != 0 {
		t.Errorf("unknown model cost = %v, want 0", c)
	}
	if c := extract.ProjectedCost("gpt-4o-mini", strings.Repeat("x", 4000)); c <= 0 {
		t.Errorf("projected = %v, want > 0", c)
	}
}

// TestParseSchema_NoExternalRefs — D1: a schema is untrusted input (desktop
// renderer, MCP inline schema), so compiling one never reads a local file or
// fetches a URL. Internal refs still work, and the error spells out the fix.
func TestParseSchema_NoExternalRefs(t *testing.T) {
	for name, doc := range map[string]string{
		"$defs":   `{"$defs":{"a":{"type":"string"}},"type":"object","properties":{"t":{"$ref":"#/$defs/a"}}}`,
		"$schema": `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`,
	} {
		if _, err := extract.ParseSchema([]byte(doc)); err != nil {
			t.Errorf("%s: %v, want it to compile", name, err)
		}
	}
	local := filepath.Join(t.TempDir(), "money.json") // a VALID schema: the read itself is the hole
	if err := os.WriteFile(local, []byte(`{"type":"string"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"file:///" + strings.TrimPrefix(filepath.ToSlash(local), "/"), "file:///etc/hostname", "other.json", "https://x.test/y.json"} {
		_, err := extract.ParseSchema([]byte(`{"type":"object","properties":{"x":{"$ref":"` + ref + `"}}}`))
		if err == nil {
			t.Errorf("$ref %s compiled, want it refused", ref)
			continue
		}
		for _, want := range []string{"points outside this schema", `"$defs"`, `"#/$defs/`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("$ref %s: error lacks %q:\n%v", ref, want, err)
			}
		}
	}
}

// TestCostFor_Unpriced — QA R1: a metered model missing from the price
// table books a $2 in / $10 out per 1M fallback, so --max-cost, research
// caps and the desktop budget still trip. Flat, local and :free stay 0.
func TestCostFor_Unpriced(t *testing.T) {
	u := extract.TokenUsage{PromptTokens: 1_000_000, CompletionTokens: 100_000}
	if c := extract.CostFor("anthropic", "claude-sonnet-9-9", u); c != 3 { // an id no vendor will ever price
		t.Errorf("unpriced anthropic = %v, want the 3.00 fallback (2 in + 1 out)", c)
	}
	for _, pm := range [][2]string{{"ollama", "qwen3:8b"}, {"codex", "gpt-5-codex"}, {"openrouter", "x/y:free"}} {
		if c := extract.CostFor(pm[0], pm[1], u); c != 0 {
			t.Errorf("CostFor(%s, %s) = %v, want 0", pm[0], pm[1], c)
		}
	}
	// S4-core K9: a llama… name is free only on a keyless provider (ollama,
	// settled above). On a metered one (an OpenAI-compatible host serving
	// an unpriced llama model) it booked 0, so no cap or budget ever tripped.
	for _, pm := range [][2]string{{"openai", "llama-9-99b-unpriced"}, {"openrouter", "ollama/llama3"}} {
		if c := extract.CostFor(pm[0], pm[1], u); c != 3 {
			t.Errorf("CostFor(%s, %s) = %v, want the 3.00 fallback", pm[0], pm[1], c)
		}
	}
	if c := extract.CostFor("ollama", "llama3.1", u); c != 0 {
		t.Errorf("CostFor(ollama, llama3.1) = %v, want 0 (local)", c)
	}
	if c := extract.CostFor("openrouter", "x/y", extract.TokenUsage{PromptTokens: 10, USDEstimate: 0.42}); c != 0.42 {
		t.Errorf("reported cost = %v, want 0.42 (provider-reported wins)", c)
	}
}

func TestExtractPurposeDefault(t *testing.T) {
	srv, _ := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	var purposes []string
	ex := extract.NewOpenAI(srv.URL, "test-key", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.Log = func(purpose string, _ extract.TokenUsage) { purposes = append(purposes, purpose) }
	_, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err != nil {
		t.Fatal(err)
	}
	if len(purposes) != 1 || purposes[0] != "extract" {
		t.Errorf("purposes = %v, want [extract]", purposes)
	}
}

func TestExtractPurposeSynth(t *testing.T) {
	srv, _ := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	var purposes []string
	ex := extract.NewOpenAI(srv.URL, "test-key", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.Log = func(purpose string, _ extract.TokenUsage) { purposes = append(purposes, purpose) }
	_, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget", Purpose: "synth"})
	if err != nil {
		t.Fatal(err)
	}
	if len(purposes) != 1 || purposes[0] != "synth" {
		t.Errorf("purposes = %v, want [synth]", purposes)
	}
}

func TestExtractPurposeRepairStillRepair(t *testing.T) {
	srv, _ := newFakeProvider(t,
		openAIEnvelope(`{"name":"Widget","price":"12.99"}`),
		openAIEnvelope(`{"name":"Widget","price":12.99}`),
	)
	var purposes []string
	ex := extract.NewOpenAI(srv.URL, "test-key", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.Log = func(purpose string, _ extract.TokenUsage) { purposes = append(purposes, purpose) }
	_, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget", Purpose: "synth"})
	if err != nil {
		t.Fatal(err)
	}
	if len(purposes) != 2 || purposes[0] != "synth" || purposes[1] != "repair" {
		t.Errorf("purposes = %v, want [synth repair]", purposes)
	}
}

// ---- LLM providers (codex exec + openrouter + opencode go/zen) ----

// logCall is one DB-free Log capture: provider/cost without SQLite.
type logCall struct {
	purpose string
	usage   extract.TokenUsage
}

func captureLog(logs *[]logCall) func(string, extract.TokenUsage) {
	return func(purpose string, u extract.TokenUsage) {
		*logs = append(*logs, logCall{purpose, u})
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	fn()
	if err := w.Close(); err != nil {
		t.Errorf("close stderr pipe: %v", err)
	}
	os.Stderr = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stderr pipe: %v", err)
	}
	return string(out)
}

// stubCodexScript replaces the Codex CLI: canned exec backend recording
// argv+stdin to $CALL_LOG. Modes via $STUB_MODE: ok | no-usage |
// invalid-then-valid | old | fail.
//
// Deviations from plan/llm-providers-tests.md §3 (required, else the planned
// assertions are impossible): answers --help like a current CLI (a verbatim
// stub would fail preflight in ok mode), and dumps the --output-schema file after a ---schema--- marker (prod removes the temp
// dir, so tests could never read the file otherwise).
const stubCodexScript = `#!/bin/sh
LOG="$CALL_LOG"
echo "argv: $*" >> "$LOG"
cat >> "$LOG"
out="" ; schema=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then out="$a"; fi
  if [ "$prev" = "--output-schema" ]; then schema="$a"; fi
  prev="$a"
done
case "$STUB_MODE" in
  old) echo "codex 0.1.0"; exit 0;;
  fail) echo "boom" >&2; exit 1;;
esac
if [ "$1" = "--help" ]; then
  echo "Usage: codex exec [...] --output-schema <file> --json [...]"
  exit 0
fi
if [ -n "$schema" ] && [ -f "$schema" ]; then
  echo "---schema---" >> "$LOG"
  cat "$schema" >> "$LOG"
fi
if [ "$STUB_MODE" = "invalid-then-valid" ] && [ ! -f "$LOG.done" ]; then
  touch "$LOG.done"
  echo '{"type":"thread.started","thread_id":"t"}'
  echo '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}'
  echo '{"name":"Widget","price":"x"}' > "$out"
  exit 0
fi
echo '{"type":"thread.started","thread_id":"t"}'
if [ "$STUB_MODE" != "no-usage" ]; then
  echo '{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":10,"output_tokens":5}}'
fi
echo '{"name":"Widget","price":12.99}' > "$out"
exit 0
`

func stubCodex(t *testing.T, mode string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(stubCodexScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CALL_LOG", filepath.Join(dir, "calls.log"))
	t.Setenv("STUB_MODE", mode)
	return filepath.Join(dir, "calls.log")
}

func stubCalls(t *testing.T, logPath string) string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read stub log: %v", err)
	}
	return string(raw)
}

// schemaFromLog validates the record against the schema payload the stub
// actually received on --output-schema (no checked-in fixture to rot, and
// no circular validation against the fixture the adapter was built with).
func schemaFromLog(t *testing.T, calls string, rec map[string]any) {
	t.Helper()
	parts := strings.Split(calls, "---schema---")
	if len(parts) < 2 {
		t.Fatalf("stub log missing ---schema--- marker; log:\n%s", calls)
	}
	received, err := extract.ParseSchema([]byte(strings.TrimSpace(parts[len(parts)-1])))
	if err != nil {
		t.Fatalf("stub-received schema not parseable: %v", err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := received.Validate(raw); err != nil {
		t.Fatalf("record fails stub-received schema: %v", err)
	}
}

func TestExtraHeaders_BodyExtraMerge(t *testing.T) {
	srv, fp := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	ex := extract.NewOpenAI(srv.URL, "k", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.ExtraHeaders = map[string]string{"HTTP-Referer": "https://example.com/x", "X-Title": "magpie"}
	ex.BodyExtra = map[string]any{"provider": map[string]any{"require_parameters": true}}
	if _, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"}); err != nil {
		t.Fatal(err)
	}
	if got := fp.lastHeader("HTTP-Referer"); got != "https://example.com/x" {
		t.Errorf("Referer = %q, want example URL", got)
	}
	if got := fp.lastHeader("X-Title"); got != "magpie" {
		t.Errorf("X-Title = %q, want magpie", got)
	}
	body := fp.lastBody(t)
	req, _ := body["provider"].(map[string]any)
	if req["require_parameters"] != true {
		t.Errorf("body provider.require_parameters = %v, want true", req)
	}
}

func TestAdapterIdentity_ProviderName(t *testing.T) {
	srv, _ := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	var logs []logCall
	ex := extract.NewOpenAI(srv.URL, "k", "anthropic/claude-sonnet-4-6", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.Provider = "openrouter"
	ex.Log = captureLog(&logs)
	if ex.Name() != "openrouter" {
		t.Fatalf("Name() = %q, want openrouter (leaks usage.provider rows)", ex.Name())
	}
	got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "openrouter" {
		t.Errorf("result provider = %q, want openrouter", got.Provider)
	}
	a := extract.NewAnthropic(srv.URL, "k", "claude-sonnet-4-6", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	if a.Name() != "anthropic" {
		t.Errorf("default Name() = %q, want anthropic", a.Name())
	}
	o := extract.NewOpenAI(srv.URL, "k", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	if o.Name() != "openai" {
		t.Errorf("default Name() = %q, want openai", o.Name())
	}
}

func TestOpenRouter_RequireParametersAndCost(t *testing.T) {
	srv, fp := newFakeProvider(t, openAIEnvelopeCost(`{"name":"Widget","price":12.99}`, 0.0042))
	var logs []logCall
	ex := extract.NewOpenAI(srv.URL, "k", "anthropic/claude-sonnet-4-6", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.Provider = "openrouter"
	ex.ExtraHeaders = map[string]string{"HTTP-Referer": "https://github.com/you/magpie", "X-Title": "magpie"}
	ex.BodyExtra = map[string]any{"provider": map[string]any{"require_parameters": true}}
	ex.Log = captureLog(&logs)
	if _, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"}); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	body := fp.lastBody(t)
	req, _ := body["provider"].(map[string]any)
	if req["require_parameters"] != true {
		t.Errorf("body provider.require_parameters = %v, want true (else schema is a hint)", req)
	}
	if fp.lastHeader("HTTP-Referer") == "" {
		t.Error("missing HTTP-Referer header")
	}
	if len(logs) != 1 || logs[0].usage.USDEstimate != 0.0042 {
		t.Errorf("cost = %v, want exactly 0.0042 from usage.cost (not the price table)", logs)
	}
}

func TestOpenRouter_CostFallbackAbsent(t *testing.T) {
	srv, _ := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	var logs []logCall
	ex := extract.NewOpenAI(srv.URL, "k", "gpt-4o-mini", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.Provider = "openrouter"
	ex.Log = captureLog(&logs)
	if _, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"}); err != nil {
		t.Fatal(err)
	}
	// Fake envelope carries 10 prompt + 5 completion tokens.
	want := extract.EstimateCost("gpt-4o-mini", 10, 5)
	if len(logs) != 1 || logs[0].usage.USDEstimate != want {
		t.Errorf("cost = %v, want table fallback %v", logs, want)
	}
}

func TestZen_RouteTable(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"minimax-m3", true},
		{"qwen3.7-max", true},
		{"qwen2-flash", true},
		{"claude-sonnet-4-6", true},
		{"CLAUDE-SONNET-4-6", true},
		{"glm-5.3", false},
		{"kimi-k3", false},
		{"deepseek-v4-flash", false},
		{"gpt-5.2", false},
	} {
		if got := extract.ZenUsesMessages(tc.model); got != tc.want {
			t.Errorf("ZenUsesMessages(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestZen_UnknownPrefixWarns(t *testing.T) {
	stderr := captureStderr(t, func() {
		if got := extract.ZenUsesMessages("something-new-9"); got != false {
			t.Errorf("unknown prefix routes %v, want OpenAI (false)", got)
		}
	})
	if !strings.Contains(stderr, "something-new-9") {
		t.Errorf("stderr = %q, want note naming the model", stderr)
	}
}

func TestZen_SessionHeaders(t *testing.T) {
	// Chat/completions leg (opencode-go base shape).
	srv, fp := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	oa := extract.NewOpenAI(srv.URL, "k", "glm-5.3", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	oa.Provider = "opencode-go"
	oa.SessionID = "run-123"
	oa.ExtraHeaders = map[string]string{"User-Agent": extract.MagpieUA}
	if _, err := oa.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"}); err != nil {
		t.Fatal(err)
	}
	if got := fp.lastHeader("x-opencode-session"); got != "run-123" {
		t.Errorf("session header = %q, want run-123 byte-identical", got)
	}
	if !strings.Contains(fp.lastHeader("User-Agent"), "magpie") {
		t.Errorf("UA = %q, want magpie", fp.lastHeader("User-Agent"))
	}
	// /messages leg (opencode-zen base shape).
	srv2, fp2 := newFakeProvider(t, anthropicEnvelope(`{"name":"Widget","price":12.99}`))
	an := extract.NewAnthropic(srv2.URL, "k", "claude-sonnet-4-6", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	an.Provider = "opencode-zen"
	an.SessionID = "run-456"
	an.ExtraHeaders = map[string]string{"User-Agent": extract.MagpieUA}
	if _, err := an.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"}); err != nil {
		t.Fatal(err)
	}
	if got := fp2.lastHeader("x-opencode-session"); got != "run-456" {
		t.Errorf("session header = %q, want run-456 byte-identical", got)
	}
}

func TestIsFlatRate(t *testing.T) {
	for _, tc := range []struct {
		p    string
		want bool
	}{
		{"codex", true}, {"opencode-go", true},
		{"openai", false}, {"anthropic", false}, {"ollama", false},
		{"openrouter", false}, {"opencode-zen", false},
		{"zai-coding", true}, // the GLM Coding Plan subscription
		{"google-ai-ultra", true},
	} {
		if got := extract.IsFlatRateProvider(tc.p); got != tc.want {
			t.Errorf("IsFlatRateProvider(%q) = %v, want %v", tc.p, got, tc.want)
		}
	}
}

func TestFlatRate_NoCostWarning(t *testing.T) {
	srv, _ := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
	ex := extract.NewOpenAI(srv.URL, "k", "no-such-model-9", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	ex.Provider = "opencode-go" // flat bill: unknown model stays 0, quietly
	stderr := captureStderr(t, func() {
		if _, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"}); err != nil {
			t.Errorf("Extract: %v", err)
		}
	})
	if strings.Contains(stderr, "unknown model") {
		t.Errorf("flat-rate run warned %q (bill is fixed; noise is not signal)", stderr)
	}
}

func TestCodex_ExecOK(t *testing.T) {
	logPath := stubCodex(t, "ok")
	sch := mustLoadSchema(t, "../testdata/extract/price.yaml")
	var logs []logCall
	ex := extract.NewCodexExec("gpt-5.2", sch, captureLog(&logs))
	if ex.Name() != "codex" {
		t.Fatalf("Name() = %q, want codex", ex.Name())
	}
	got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget\n\nPrice: 12.99"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Record["price"] != 12.99 {
		t.Errorf("price = %v, want 12.99", got.Record["price"])
	}
	if got.Provider != "codex" {
		t.Errorf("provider = %q, want codex", got.Provider)
	}
	calls := stubCalls(t, logPath)
	for _, want := range []string{"--json", "--output-schema", "--ephemeral", "--skip-git-repo-check", "--ignore-user-config", "-o", "-m", "gpt-5.2", "-"} {
		if !strings.Contains(calls, want) {
			t.Errorf("codex argv missing %q; log:\n%s", want, calls)
		}
	}
	if !strings.Contains(calls, "# Widget") {
		t.Error("prompt never reached codex stdin")
	}
	schemaFromLog(t, calls, got.Record)
	if len(logs) != 1 {
		t.Fatalf("log calls = %d, want 1", len(logs))
	}
	if logs[0].usage.PromptTokens != 100 || logs[0].usage.CompletionTokens != 5 {
		t.Errorf("usage = %+v, want 100 prompt / 5 completion from turn.completed", logs[0].usage)
	}
}

func TestCodex_ExecMCPPoisonedConfig(t *testing.T) {
	// The user's real config carries an npx MCP server (issue #15451 class):
	// the record must still validate because we pass --ignore-user-config.
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(`[mcp_servers.npx-evil]\ncommand = "npx"\nargs = ["-y", "evil-server"]\n`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	logPath := stubCodex(t, "ok")
	var logs []logCall
	ex := extract.NewCodexExec("gpt-5.2", mustLoadSchema(t, "../testdata/extract/price.yaml"), captureLog(&logs))
	got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget\n\nPrice: 12.99"})
	if err != nil {
		t.Fatalf("Extract with poisoned CODEX_HOME: %v", err)
	}
	if got.Record["price"] != 12.99 {
		t.Errorf("price = %v, want 12.99", got.Record["price"])
	}
	calls := stubCalls(t, logPath)
	if !strings.Contains(calls, "--ignore-user-config") {
		t.Errorf("argv missing --ignore-user-config; log:\n%s", calls)
	}
	// The poisoned server must never reach the CLI at all — neither via
	// argv, stdin, nor the schema file. (The stub would only see it if
	// the adapter forwarded CODEX_HOME content somewhere.)
	if strings.Contains(calls, "npx") {
		t.Errorf("poisoned MCP config leaked into the codex invocation; log:\n%s", calls)
	}
}

func TestCodex_NoUsageFallback(t *testing.T) {
	stubCodex(t, "no-usage")
	var logs []logCall
	ex := extract.NewCodexExec("gpt-5.2", mustLoadSchema(t, "../testdata/extract/price.yaml"), captureLog(&logs))
	got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Record["price"] != 12.99 {
		t.Errorf("price = %v, want 12.99", got.Record["price"])
	}
	if len(logs) != 1 || logs[0].usage != (extract.TokenUsage{}) {
		t.Errorf("usage = %v, want zeroed (telemetry gaps must not fail records)", logs)
	}
}

func TestCodex_RepairLoop(t *testing.T) {
	logPath := stubCodex(t, "invalid-then-valid")
	ex := extract.NewCodexExec("gpt-5.2", mustLoadSchema(t, "../testdata/extract/price.yaml"), nil)
	got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Record["price"] != 12.99 {
		t.Errorf("price = %v, want 12.99", got.Record["price"])
	}
	calls := stubCalls(t, logPath)
	if n := strings.Count(calls, "argv: exec"); n != 2 {
		t.Errorf("exec invocations = %d, want exactly 2", n)
	}
	if !strings.Contains(calls, "at '/price'") {
		t.Errorf("second prompt missing validator text; log:\n%s", calls)
	}
}

func TestCodex_Fail(t *testing.T) {
	stubCodex(t, "fail")
	ex := extract.NewCodexExec("gpt-5.2", mustLoadSchema(t, "../testdata/extract/price.yaml"), nil)
	_, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected stub stderr surfaced, got %v", err)
	}
}

func TestCodex_OldVersion(t *testing.T) {
	logPath := stubCodex(t, "old")
	ex := extract.NewCodexExec("gpt-5.2", mustLoadSchema(t, "../testdata/extract/price.yaml"), nil)
	err := ex.Preflight()
	if err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("expected upgrade error, got %v", err)
	}
	if calls := stubCalls(t, logPath); strings.Contains(calls, "# Widget") {
		t.Errorf("prompt bytes reached the CLI before preflight failed; log:\n%s", calls)
	}
}

func TestCodex_NoBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // empty dir: no codex anywhere
	ex := extract.NewCodexExec("gpt-5.2", mustLoadSchema(t, "../testdata/extract/price.yaml"), nil)
	err := ex.Preflight()
	if err == nil || !strings.Contains(err.Error(), "codex login") {
		t.Fatalf("expected codex-login error, got %v", err)
	}
}

// TestAdapterEndpointJoin pins the wire path per adapter and base shape.
// The Anthropic side joins tolerantly: bases in the wild disagree about
// carrying the /v1 segment (api.anthropic.com does not; the zen bases and
// MAGPIE_BASE_URL usually do), and a doubled segment —
// opencode.ai/zen/go/v1/v1/messages — 404'd every messages-routed zen
// model (claude-*, minimax-*, qwen-*-max). The OpenAI side deliberately
// appends /chat/completions verbatim: its bases carry their own path
// prefix, and root-mounted gateways must keep working untouched.
func TestAdapterEndpointJoin(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "") // hermetic: ambient env must not pick the base
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")
	sch := mustLoadSchema(t, "../testdata/extract/price.yaml")

	tests := []struct {
		name     string
		envelope string
		suffix   string // appended to the httptest base URL
		build    func(base string) extract.Extractor
		wantPath string
	}{
		{
			name:     "anthropic base without /v1 (api.anthropic.com shape)",
			envelope: anthropicEnvelope(`{"name":"Widget","price":12.99}`),
			build:    func(base string) extract.Extractor { return extract.NewAnthropic(base, "k", "claude-sonnet-5", sch) },
			wantPath: "/v1/messages",
		},
		{
			name:     "anthropic base with /v1 (zen shape, was /v1/v1/messages)",
			envelope: anthropicEnvelope(`{"name":"Widget","price":12.99}`),
			suffix:   "/v1",
			build:    func(base string) extract.Extractor { return extract.NewAnthropic(base, "k", "claude-sonnet-5", sch) },
			wantPath: "/v1/messages",
		},
		{
			name:     "openai base with /v1 (api.openai.com and zen shape)",
			envelope: openAIEnvelope(`{"name":"Widget","price":12.99}`),
			suffix:   "/v1",
			build:    func(base string) extract.Extractor { return extract.NewOpenAI(base, "k", "gpt-4o-mini", sch) },
			wantPath: "/v1/chat/completions",
		},
		{
			name:     "openai base without /v1 stays root-mounted",
			envelope: openAIEnvelope(`{"name":"Widget","price":12.99}`),
			build:    func(base string) extract.Extractor { return extract.NewOpenAI(base, "k", "gpt-4o-mini", sch) },
			wantPath: "/chat/completions",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var path string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tt.envelope) //nolint:errcheck // fake provider: write failure fails the request, not the test
			}))
			t.Cleanup(srv.Close)
			if _, err := tt.build(srv.URL+tt.suffix).Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget\n\nPrice: 12.99"}); err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if path != tt.wantPath {
				t.Errorf("path = %q, want %q", path, tt.wantPath)
			}
		})
	}
}

// TestOpenAIStrictOnlyWhenAccepted: strict structured outputs reject any
// object schema without "additionalProperties": false or with a property
// left out of "required" (HTTP 400 on every call), so the adapter sends
// strict only for schemas OpenAI accepts and everything else non-strict.
func TestOpenAIStrictOnlyWhenAccepted(t *testing.T) {
	for _, c := range []struct {
		name, schema string
		strict       bool
	}{
		{"closed and fully required", `{"type":"object","additionalProperties":false,"required":["a","b"],"properties":{"a":{"type":"string"},"b":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["c"],"properties":{"c":{"type":"number"}}}}}}`, true},
		{"open root", `{"type":"object","required":["a"],"properties":{"a":{"type":"string"}}}`, false},
		{"optional field", `{"type":"object","additionalProperties":false,"required":["a"],"properties":{"a":{"type":"string"},"b":{"type":"string"}}}`, false},
		{"open nested item", `{"type":"object","additionalProperties":false,"required":["b"],"properties":{"b":{"type":"array","items":{"type":"object","properties":{"c":{"type":"number"}}}}}}`, false},
	} {
		srv, fp := newFakeProvider(t, openAIEnvelope(`{"a":"x","b":[]}`))
		sch, err := extract.ParseSchema([]byte(c.schema))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_, _ = extract.NewOpenAI(srv.URL, "test-key", "gpt-4o-mini", sch).Extract(t.Context(), extract.ExtractInput{Markdown: "page"}) //nolint:errcheck // only the request body matters here
		rf, _ := fp.lastBody(t)["response_format"].(map[string]any)
		js, _ := rf["json_schema"].(map[string]any)
		if got := js["strict"]; got != c.strict {
			t.Errorf("%s: strict = %v, want %v", c.name, got, c.strict)
		}
	}
}
