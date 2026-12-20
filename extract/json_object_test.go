package extract_test

import (
	"math"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

// Phase CC — the json_object downgrade (OpenAIAdapter.JSONObjectOnly) and
// the schema-in-prompt branch that goes with it. The scripted fake returns
// a valid record whatever the prompt says, so it cannot see a prompt blind
// spot on its own: these tests decode the recorded request and assert both
// the wire shape (response_format mode) and the message content (schema
// present on downgrade providers, absent on the strict path).

// schemaMarker is a substring only the compact schema doc produces, never
// the page markdown: proof the schema itself rides the prompt.
const schemaMarker = `"required":["name","price"]`

// phaseCCVendors is the phase-CC table as code: the vendor's default model
// and base path (US-2: the route on the wire must be base +
// /chat/completions), the response_format mode that must be sent, whether
// the schema must ride the prompt, and the price row the run must book
// (USD per 1M in/out).
var phaseCCVendors = []struct {
	provider, path, model, mode string
	schemaInPrompt              bool
	priceIn, priceOut           float64
}{
	{"gemini", "/v1beta/openai", "gemini-3.8-flash", "json_schema", false, 1.50, 7.50},
	{"deepseek", "", "deepseek-flash", "json_object", true, 0.30, 1.20},
	{"zai", "/api/paas/v4", "glm-5.4", "json_object", true, 1.40, 4.40},
	{"kimi", "/v1", "kimi-k3.1-pro", "json_schema", false, 2.00, 10.00},
}

// userContent decodes the last message of a recorded chat-completions body.
func userContent(t *testing.T, body map[string]any) string {
	t.Helper()
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatalf("body has no messages: %v", body)
	}
	last, _ := msgs[len(msgs)-1].(map[string]any)
	s, _ := last["content"].(string)
	if s == "" {
		t.Fatalf("last message has no string content: %v", last)
	}
	return s
}

func responseFormat(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	rf, _ := body["response_format"].(map[string]any)
	if rf == nil {
		t.Fatalf("no response_format object on the wire: %v", body)
	}
	return rf
}

// assertJSONObjectCalls checks every recorded call of a downgrade run: the
// mode on the wire and the schema in the prompt — on repairs too, where the
// repair text replaces the user message and the branch must re-attach it.
func assertJSONObjectCalls(t *testing.T, fp *fakeProvider, n int) {
	t.Helper()
	if got := fp.callCount(); got != n {
		t.Fatalf("calls = %d, want %d", got, n)
	}
	for i := range n {
		body := fp.body(t, i)
		if rf := responseFormat(t, body); rf["type"] != "json_object" {
			t.Errorf("call %d response_format = %v, want json_object", i, rf)
		}
		if u := userContent(t, body); !strings.Contains(u, schemaMarker) {
			t.Errorf("call %d lost the schema in the prompt", i)
		}
	}
}

// TestPhaseCC_WireShapePerProvider — US-2, US-3, US-5, US-5b: every vendor
// built through the real BuildExtractor, dialed at the recording fake
// mounted on the vendor's own base path, asserted on the wire it produced.
func TestPhaseCC_WireShapePerProvider(t *testing.T) {
	for _, tc := range phaseCCVendors {
		t.Run(tc.provider, func(t *testing.T) {
			srv, fp := newFakeProvider(t, openAIEnvelope(`{"name":"Widget","price":12.99}`))
			t.Setenv("MAGPIE_BASE_URL", srv.URL+tc.path)
			var logs []logCall
			ex, err := extract.BuildExtractor(tc.provider, "test-key", tc.model, "run-cc",
				mustLoadSchema(t, "../testdata/extract/price.yaml"), captureLog(&logs))
			if err != nil {
				t.Fatalf("BuildExtractor(%s): %v", tc.provider, err)
			}
			got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget\n\nPrice: 12.99"})
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}

			// US-2: the vendor's own route and auth, on every call.
			if p := fp.lastPath(); p != "POST "+tc.path+"/chat/completions" {
				t.Errorf("route = %q, want POST %s/chat/completions", p, tc.path)
			}
			if h := fp.lastHeader("Authorization"); h != "Bearer test-key" {
				t.Errorf("Authorization = %q, want Bearer test-key", h)
			}
			body := fp.lastBody(t)
			if body["model"] != tc.model {
				t.Errorf("body model = %v, want %q", body["model"], tc.model)
			}
			// No openrouter/zen knobs leak onto these vendors.
			if _, has := body["provider"]; has {
				t.Error("body carries OpenRouter's provider routing on a non-OpenRouter vendor")
			}
			if h := fp.lastHeader("HTTP-Referer"); h != "" {
				t.Errorf("HTTP-Referer = %q on a non-OpenRouter vendor", h)
			}
			if h := fp.lastHeader("x-opencode-session"); h != "" {
				t.Errorf("x-opencode-session = %q on a non-Zen vendor", h)
			}

			// US-3: identity — the record and the log closure carry the vendor id,
			// and the default model books its table rate (10 prompt / 5 completion
			// tokens from the fake envelope; no "unpriced model" fallback).
			if got.Provider != tc.provider {
				t.Errorf("result provider = %q, want %q", got.Provider, tc.provider)
			}
			want := 10.0/1e6*tc.priceIn + 5.0/1e6*tc.priceOut
			if len(logs) != 1 || logs[0].usage.PromptTokens != 10 || logs[0].purpose != "extract" ||
				math.Abs(logs[0].usage.USDEstimate-want) > 1e-12 {
				t.Errorf("log = %+v, want one 10-prompt-token extract call costed %v from the table", logs, want)
			}

			// US-5: response_format mode, and json_schema only where it belongs.
			rf := responseFormat(t, body)
			if rf["type"] != tc.mode {
				t.Errorf("response_format.type = %v, want %s", rf["type"], tc.mode)
			}
			js, hasSchema := rf["json_schema"]
			if hasSchema != (tc.mode == "json_schema") {
				t.Errorf("json_schema on the wire = %v, want %v (never send it to a json_object-only API)", hasSchema, tc.mode == "json_schema")
			}
			if hasSchema {
				m, _ := js.(map[string]any)
				if m["strict"] != true { // price.yaml closes every object and lists every property
					t.Errorf("json_schema.strict = %v, want true (strict-capable path unchanged)", m["strict"])
				}
				sch, _ := m["schema"].(map[string]any)
				if sch["type"] != "object" || sch["additionalProperties"] != false {
					t.Errorf("json_schema.schema = %v, want the schema doc", m["schema"])
				}
			}

			// US-5b: the schema rides the prompt exactly when the wire can't carry it.
			user := userContent(t, body)
			if has := strings.Contains(user, schemaMarker); has != tc.schemaInPrompt {
				t.Errorf("schema doc in prompt = %v, want %v\nuser message tail: %.200s", has, tc.schemaInPrompt, user[max(0, len(user)-200):])
			}
			if !strings.Contains(user, "# Widget") {
				t.Error("page markdown missing from the prompt")
			}
		})
	}
}

// TestPhaseCC_PromptTextNeverDowngraded — US-6: the text path sends no
// response_format at all, flag or no flag, so a summary never comes back
// as forced JSON — and carries no schema in its prompt.
func TestPhaseCC_PromptTextNeverDowngraded(t *testing.T) {
	for _, provider := range []string{"deepseek", "zai"} {
		t.Run(provider, func(t *testing.T) {
			srv, fp := newFakeProvider(t, openAIEnvelope("A plain sentence."))
			t.Setenv("MAGPIE_BASE_URL", srv.URL)
			ex, err := extract.BuildExtractor(provider, "k", "m", "run-cc", mustLoadSchema(t, "../testdata/extract/price.yaml"), nil)
			if err != nil {
				t.Fatal(err)
			}
			text, _, err := ex.(extract.Prompter).PromptText(t.Context(), "sys", "summarize this")
			if err != nil {
				t.Fatalf("PromptText: %v", err)
			}
			if text != "A plain sentence." {
				t.Errorf("text = %q", text)
			}
			body := fp.lastBody(t)
			if _, has := body["response_format"]; has {
				t.Errorf("PromptText put response_format on the wire: %v (BodyExtra-style merging would force json_object here)", body["response_format"])
			}
			if u := userContent(t, body); strings.Contains(u, schemaMarker) || u != "summarize this" {
				t.Errorf("PromptText user message = %q, want the prompt untouched", u)
			}
		})
	}
	// A hand-built adapter with the flag set is the direct contract.
	srv, fp := newFakeProvider(t, openAIEnvelope("ok"))
	oa := extract.NewOpenAI(srv.URL, "k", "m", mustLoadSchema(t, "../testdata/extract/price.yaml"))
	oa.JSONObjectOnly = true
	if _, _, err := oa.PromptText(t.Context(), "sys", "u"); err != nil {
		t.Fatal(err)
	}
	if _, has := fp.lastBody(t)["response_format"]; has {
		t.Error("JSONObjectOnly adapter sent response_format on PromptText")
	}
}

// TestPhaseCC_JSONObjectRepairLoop — US-7: drifted json_object output is
// repaired, not fatal, with the validator text quoted on the repair call.
func TestPhaseCC_JSONObjectRepairLoop(t *testing.T) {
	srv, fp := newFakeProvider(t,
		openAIEnvelope(`{"name":"Widget","price":"12.99"}`), // drift: price is a string
		openAIEnvelope(`{"name":"Widget","price":12.99}`),
	)
	t.Setenv("MAGPIE_BASE_URL", srv.URL)
	got := extractOnce(t)
	if got.Record["price"] != 12.99 || got.Attempts != 2 {
		t.Errorf("record = %v after %d attempts, want price 12.99 in 2", got.Record, got.Attempts)
	}
	assertJSONObjectCalls(t, fp, 2)
	if u := userContent(t, fp.body(t, 1)); !strings.Contains(u, "at '/price'") {
		t.Errorf("repair prompt missing the validator text: %.300s", u)
	}
}

// TestPhaseCC_JSONObjectRepairLoop_FailureModes — json_object is a softer
// guarantee than json_schema, so the failure modes its vendors document
// (DeepSeek replaces output it cannot read as JSON with blank content,
// finish_reason still "stop") or that the mode permits (a code-fenced
// reply) must be repaired, not fatal — every repair call still carrying
// mode and schema.
func TestPhaseCC_JSONObjectRepairLoop_FailureModes(t *testing.T) {
	for _, tc := range []struct{ name, first string }{
		{"blank content", openAIEnvelope("   ")},
		{"code-fenced json", openAIEnvelope("```json\n{\"name\":\"Widget\",\"price\":12.99}\n```")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, fp := newFakeProvider(t, tc.first, openAIEnvelope(`{"name":"Widget","price":12.99}`))
			t.Setenv("MAGPIE_BASE_URL", srv.URL)
			got := extractOnce(t)
			if got.Record["price"] != 12.99 || got.Attempts != 2 {
				t.Errorf("record = %v after %d attempts, want price 12.99 in 2", got.Record, got.Attempts)
			}
			assertJSONObjectCalls(t, fp, 2)
		})
	}
}

// extractOnce runs one deepseek extraction (the representative json_object
// vendor, at its default model) against whatever MAGPIE_BASE_URL points at.
func extractOnce(t *testing.T) extract.ExtractResult {
	t.Helper()
	ex, err := extract.BuildExtractor("deepseek", "k", "deepseek-flash", "run-cc", mustLoadSchema(t, "../testdata/extract/price.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "# Widget"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	return got
}

// usdEq asserts USD math to a ninth of a cent: the table's rates are
// decimals, so their sums are not bit-exact, but a wrong rate is off by
// far more than 1e-9.
func usdEq(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// TestPhaseCC_CostTable — US-8: the default models are costed from the
// table (exact math, with the two rates told apart), and a model missing
// from it on one of the new metered providers still books the warned
// fallback — the cap is never bypassed (QA R1).
func TestPhaseCC_CostTable(t *testing.T) {
	for _, tc := range []struct {
		model   string
		in, out float64
	}{
		{"gemini-3.8-flash", 1.50, 7.50},
		{"deepseek-flash", 0.30, 1.20},
		{"glm-5.4", 1.40, 4.40},
		{"kimi-k3.1-pro", 2.00, 10.00},
	} {
		// 2M in / 500k out: the rates applied separately — swapped in/out
		// rates would not pass.
		usdEq(t, "EstimateCost("+tc.model+", 2M, 500k)",
			extract.EstimateCost(tc.model, 2_000_000, 500_000), 2*tc.in+0.5*tc.out)
		// The projection --max-cost trips on reads the input rate alone.
		if in := extract.InputPrice(tc.model); math.Abs(in-tc.in) > 1e-12 {
			t.Errorf("%s: InputPrice = %v, want %v", tc.model, in, tc.in)
		}
	}
	// CostFor on the real provider: table row, no warning.
	stderr := captureStderr(t, func() {
		usdEq(t, "CostFor(zai, glm-5.4, 1M/100k)",
			extract.CostFor("zai", "glm-5.4", extract.TokenUsage{PromptTokens: 1_000_000, CompletionTokens: 100_000}), 1.40+0.44)
		usdEq(t, "CostFor(kimi, kimi-k3.1-pro, 10/5)",
			extract.CostFor("kimi", "kimi-k3.1-pro", extract.TokenUsage{PromptTokens: 10, CompletionTokens: 5}), 10.0/1e6*2+5.0/1e6*10)
	})
	if strings.Contains(stderr, "warning") {
		t.Errorf("priced default models warned: %q", stderr)
	}
	// Unknown model on a new metered provider: EstimateCost warns and books
	// 0; CostFor (what the run books) warns and takes the $2/$10 fallback.
	stderr = captureStderr(t, func() {
		if c := extract.EstimateCost("deepseek-unknown-9", 1_000, 1_000); c != 0 {
			t.Errorf("EstimateCost(unknown) = %v, want 0", c)
		}
		u := extract.TokenUsage{PromptTokens: 1_000_000, CompletionTokens: 100_000}
		for _, provider := range []string{"gemini", "deepseek", "zai", "kimi"} {
			usdEq(t, "CostFor("+provider+", unknown, 1M/100k)", extract.CostFor(provider, "no-such-model", u), 3)
		}
	})
	if !strings.Contains(stderr, `unknown model "deepseek-unknown-9"`) || !strings.Contains(stderr, "unpriced model") {
		t.Errorf("stderr = %q, want both warnings", stderr)
	}
	// --max-cost can trip on every default model: a positive projection.
	for _, model := range []string{"gemini-3.8-flash", "deepseek-flash", "glm-5.4", "kimi-k3.1-pro"} {
		if p := extract.ProjectedCost(model, strings.Repeat("x", 4000)); p <= 0 {
			t.Errorf("ProjectedCost(%s) = %v, want > 0", model, p)
		}
	}
}
