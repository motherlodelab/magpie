package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const researchQuote = "The alpha index rose 12 percent in 2025"

// researchHTML is a static, browser-free page (the JS heuristic needs
// visible text and a few links).
func researchHTML(t *testing.T, para string) []byte {
	t.Helper()
	var b strings.Builder
	b.WriteString("<!doctype html><html><head><title>Fixture</title></head><body><article><h1>Fixture</h1><p>" + para + "</p>")
	for i := range 6 {
		fmt.Fprintf(&b, "<p>Background paragraph %d explains the survey method, the sample size and how respondents were chosen across regions.</p>", i)
	}
	b.WriteString(`</article><footer><a href="/a">About</a> <a href="/h">Help</a> <a href="/p">Privacy</a></footer></body></html>`)
	html := []byte(b.String())
	if s, _ := fetch.ScoreJSRequired(html, http.Header{"Content-Type": {"text/html"}}); fetch.NeedsBrowser(s) {
		t.Fatalf("fixture would launch Chrome (JS score %d)", s)
	}
	return html
}

// taskLLM answers every research call by its TASK tag and logs spend the
// way the CLI's extractor closure does.
type taskLLM struct{ db *store.DB }

type boundTask struct {
	l                      *taskLLM
	provider, model, runID string
}

func (b *boundTask) Name() string { return "fake-research" }

var factID = regexp.MustCompile(`(f\d+) \| `)

func (b *boundTask) answer(task, material string) string {
	switch task {
	case "plan":
		return `{"brief":"How the alpha index moved.","angles":[{"question":"How did the alpha index move?","queries":["alpha index"]}]}`
	case "extract":
		if strings.Contains(material, "alpha.example") {
			return `{"facts":[{"claim":"The alpha index rose 12% in 2025.","quote":"` + researchQuote + `","published":"","confidence":0.9,"pivotal":false,"counter_query":""}],"gaps":[],"stance":"none"}`
		}
		return `{"facts":[],"gaps":[],"stance":"none"}`
	case "judge":
		return `{"verdicts":[{"id":"` + factID.FindStringSubmatch(material)[1] + `","verdict":"supported","claim":"","reason":"stated"}]}`
	case "replan":
		return `{"done":true,"reason":"answered","angles":[]}`
	case "write":
		return "The alpha index rose 12% in 2025 [" + regexp.MustCompile(`\[(f\d+)\]`).FindStringSubmatch(material)[1] + "]."
	}
	return "{}"
}

func taskOfText(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimPrefix(line, "TASK: ")
}

func (b *boundTask) Extract(_ context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	raw := b.answer(taskOfText(in.PromptExtra), in.Markdown)
	if err := b.l.db.LogLLMCall(b.runID, store.LLMCall{Provider: b.provider, Model: b.model, USDEstimate: 0.001, Purpose: in.Purpose}); err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{Raw: json.RawMessage(raw), Provider: b.provider, Model: b.model, Attempts: 1}, nil
}

func (b *boundTask) PromptText(_ context.Context, system, user string) (string, extract.TokenUsage, error) {
	return b.answer(taskOfText(system), user), extract.TokenUsage{USDEstimate: 0.001}, nil
}

// researchServer is one hermetic research world behind the MCP server:
// searxng over httptest, a fake fetcher, the task LLM.
func researchServer(t *testing.T, maxCost float64, opts *sdk.ClientOptions) (*sdk.ClientSession, *store.DB) {
	t.Helper()
	db := openMCPDB(t)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[{"title":"a","url":"https://alpha.example/report","content":""},{"title":"b","url":"https://beta.example/notes","content":""}]}`) //nolint:errcheck // test server
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	l := &taskLLM{db: db}
	srv := magpiemcp.NewServer(magpiemcp.Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB: db,
			Fetcher: &fakeAgentFetcher{bodies: map[string]fakeAgentResp{
				"alpha.example/report": {body: researchHTML(t, researchQuote+" across all surveyed regions, the annual report found.")},
				"beta.example/notes":   {body: researchHTML(t, "Nothing on this page bears on the question, though it is long enough to read.")},
				"/robots.txt$":         {status: 404}, // research reads check robots: a 404 allows all (an error would block every read)
			}},
			ExtractorFor: func(p, _, m string, _ *extract.Schema, runID string) (extract.Extractor, error) {
				return &boundTask{l: l, provider: p, model: m, runID: runID}, nil
			},
			APIKeyFor: func(string) string { return "test-key" },
		},
		DefaultProvider: "openai", DefaultModel: "gpt-4o-mini", MaxCost: maxCost,
	})
	return dialInMemory(t, srv, opts), db
}

var researchArgs = map[string]any{"question": "How did the alpha index move in 2025?", "effort": "quick", "search_providers": []string{"searxng"}}

func TestResearch_Tool(t *testing.T) {
	var mu sync.Mutex
	var notes []string
	cs, _ := researchServer(t, 0, &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
			mu.Lock()
			defer mu.Unlock()
			notes = append(notes, req.Params.Message)
			if req.Params.Message == "" {
				t.Error("progress notification with empty message")
			}
		},
	})
	out := decodeOut(t, callTool(t, cs, "research", researchArgs, "r1"))
	if out["status"] != "done" || !strings.Contains(fmt.Sprint(out["report"]), "https://alpha.example/report") {
		t.Errorf("out = %v, want done with a report citing alpha", out)
	}
	cited, _ := out["cited"].([]any)
	if len(cited) != 1 || cited[0].(map[string]any)["quote"] != researchQuote {
		t.Errorf("cited = %v, want alpha's one fact", out["cited"])
	}
	mu.Lock()
	defer mu.Unlock()
	// The run id comes first, so a client that times out can still poll.
	if len(notes) < 1 || !strings.Contains(notes[0], fmt.Sprint(out["run_id"])) {
		t.Errorf("progress = %q, want ≥ 1 with the run id first", notes)
	}
}

func TestResearch_Poll(t *testing.T) {
	cs, db := researchServer(t, 0, nil)
	first := decodeOut(t, callTool(t, cs, "research", researchArgs, ""))
	before := llmCalls(t, db)
	poll := decodeOut(t, callTool(t, cs, "research", map[string]any{"run_id": first["run_id"]}, ""))
	if poll["status"] != first["status"] || poll["report"] != first["report"] || poll["verified"] != first["verified"] {
		t.Errorf("poll = %v, want the run's status, report and counts %v", poll, first)
	}
	if after := llmCalls(t, db); after != before {
		t.Errorf("a poll made %d LLM calls, want 0", after-before)
	}
}

func TestResearch_DefaultCap(t *testing.T) {
	cs, db := researchServer(t, 0, nil)
	out := decodeOut(t, callTool(t, cs, "research", researchArgs, ""))
	rr, err := db.GetResearchRun(fmt.Sprint(out["run_id"]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rr.Options, `"max_cost_usd":1`) {
		t.Errorf("stored options %s, want the $1 default cap", rr.Options)
	}
}

// TestResearch_ServerCap: a client may lower the server's cap, never raise
// it (review of #60).
func TestResearch_ServerCap(t *testing.T) {
	cs, db := researchServer(t, 0.5, nil)
	for _, tc := range []struct {
		ask  float64
		want string
	}{{500, `"max_cost_usd":0.5`}, {0.2, `"max_cost_usd":0.2`}} {
		args := map[string]any{"max_cost_usd": tc.ask}
		for k, v := range researchArgs {
			args[k] = v
		}
		out := decodeOut(t, callTool(t, cs, "research", args, ""))
		rr, err := db.GetResearchRun(fmt.Sprint(out["run_id"]))
		if err != nil || !strings.Contains(rr.Options, tc.want) {
			t.Errorf("asked $%v: stored options %s (%v), want %s", tc.ask, rr.Options, err, tc.want)
		}
	}
}

func TestResearch_Errors(t *testing.T) {
	cs, db := researchServer(t, 0, nil)
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"effort": "quick"}, "question"},
		{map[string]any{"question": "q", "from": "2026-13-01"}, "from"},
		{map[string]any{"question": "q", "run_id": "abc"}, "run_id"}, // never a second paid run
	} {
		if msg := toolErrText(t, callTool(t, cs, "research", tc.args, "")); !strings.Contains(msg, tc.want) {
			t.Errorf("error %s does not name %q", msg, tc.want)
		}
	}
	if n := llmCalls(t, db); n != 0 {
		t.Errorf("refused calls made %d LLM calls", n)
	}
}

func TestResearch_CorpusAndFromRun(t *testing.T) {
	dir := t.TempDir()
	const localQuote = "Local MCP corpus measured 22 percent energy savings in 2025"
	if err := os.WriteFile(filepath.Join(dir, "savings.md"), []byte("# Energy\n\n"+localQuote+".\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badZip := filepath.Join(dir, "ignored.zip")
	if err := os.WriteFile(badZip, []byte("PK\x03\x04raw"), 0o600); err != nil {
		t.Fatal(err)
	}

	db := openMCPDB(t)
	const priorRun = "mcp-prior-1"
	if err := db.BeginRun(priorRun, "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord(priorRun, "https://prior.example/energy", `{"summary":"Prior crawl tracked baseline energy consumption in 2024"}`); err != nil {
		t.Fatal(err)
	}

	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[]}`) //nolint:errcheck // test server
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)

	l := &taskLLM{db: db}
	srv := magpiemcp.NewServer(magpiemcp.Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB: db,
			Fetcher: &fakeAgentFetcher{bodies: map[string]fakeAgentResp{
				"/robots.txt$": {status: 404},
			}},
			ExtractorFor: func(p, _, m string, _ *extract.Schema, runID string) (extract.Extractor, error) {
				return &corpusTaskLLM{l: l, provider: p, model: m, runID: runID, quote: localQuote}, nil
			},
			APIKeyFor: func(string) string { return "test-key" },
		},
		DefaultProvider: "openai", DefaultModel: "gpt-4o-mini",
	})
	cs := dialInMemory(t, srv, nil)

	// Invalid from_run is refused with zero LLM calls.
	if msg := toolErrText(t, callTool(t, cs, "research", map[string]any{
		"question": "What energy savings occurred?", "effort": "quick", "search_providers": []string{"searxng"},
		"from_run": "no-such-run-7",
	}, "")); !strings.Contains(msg, "no-such-run-7") {
		t.Errorf("unknown from_run error = %s, want no-such-run-7", msg)
	}
	if n := llmCalls(t, db); n != 0 {
		t.Fatalf("refused from_run made %d LLM calls", n)
	}

	// corpus_dirs is refused by default when MAGPIE_CORPUS_ROOT is unset (0 LLM calls).
	t.Setenv("MAGPIE_CORPUS_ROOT", "")
	if msg := toolErrText(t, callTool(t, cs, "research", map[string]any{
		"question": "What energy savings occurred?", "effort": "quick", "search_providers": []string{"searxng"},
		"corpus_dirs": dir,
	}, "")); !strings.Contains(msg, "MAGPIE_CORPUS_ROOT") {
		t.Errorf("corpus_dirs without MAGPIE_CORPUS_ROOT error = %s, want MAGPIE_CORPUS_ROOT", msg)
	}
	if n := llmCalls(t, db); n != 0 {
		t.Fatalf("refused corpus_dirs made %d LLM calls", n)
	}

	// Path outside MAGPIE_CORPUS_ROOT is refused.
	otherDir := t.TempDir()
	t.Setenv("MAGPIE_CORPUS_ROOT", otherDir)
	if msg := toolErrText(t, callTool(t, cs, "research", map[string]any{
		"question": "What energy savings occurred?", "effort": "quick", "search_providers": []string{"searxng"},
		"corpus_dirs": dir,
	}, "")); !strings.Contains(msg, "MAGPIE_CORPUS_ROOT") {
		t.Errorf("corpus_dirs outside root error = %s, want MAGPIE_CORPUS_ROOT", msg)
	}

	// Happy path with corpus_dirs inside MAGPIE_CORPUS_ROOT + from_run.
	t.Setenv("MAGPIE_CORPUS_ROOT", dir)
	out := decodeOut(t, callTool(t, cs, "research", map[string]any{
		"question":         "What energy savings occurred?",
		"effort":           "quick",
		"search_providers": []string{"searxng"},
		"corpus_dirs":      dir,
		"from_run":         priorRun,
	}, ""))
	if out["status"] != "done" {
		t.Fatalf("out = %v, want status=done", out)
	}
	if rep := fmt.Sprint(out["report"]); !strings.Contains(rep, "file://") {
		t.Errorf("report missing file:// citation:\n%s", rep)
	}
	unreadableLocal, _ := out["unreadable_local"].([]any)
	if len(unreadableLocal) != 1 || fmt.Sprint(unreadableLocal[0]) != badZip {
		t.Errorf("unreadable_local = %v, want [%s]", out["unreadable_local"], badZip)
	}

	// Polling a run with a persisted Matrix returns structured matrix JSON.
	runID := fmt.Sprint(out["run_id"])
	if err := db.SetResearchMatrix(runID, `{"columns":["Metric"],"rows":[{"option":"Solar","cells":{"Metric":{"text":"22%","facts":["f1"]}}}]}`); err != nil {
		t.Fatalf("SetResearchMatrix: %v", err)
	}
	polled := decodeOut(t, callTool(t, cs, "research", map[string]any{"run_id": runID}, ""))
	mat, _ := polled["matrix"].(map[string]any)
	if mat == nil {
		t.Fatalf("polled research output missing persisted matrix: %v", polled)
	}
}

type corpusTaskLLM struct {
	l                      *taskLLM
	provider, model, runID string
	quote                  string
}

func (b *corpusTaskLLM) Name() string { return "fake-corpus-research" }

func (b *corpusTaskLLM) answer(task, material string) string {
	switch task {
	case "plan":
		return `{"brief":"Energy savings.","angles":[{"question":"What energy savings occurred?","queries":["energy savings"]}]}`
	case "extract":
		if strings.Contains(material, b.quote) {
			return `{"facts":[{"claim":"Energy savings reached 22% in 2025.","quote":"` + b.quote + `","published":"","confidence":0.9,"pivotal":false,"counter_query":""}],"gaps":[],"stance":"none"}`
		}
		return `{"facts":[],"gaps":[],"stance":"none"}`
	case "judge":
		return `{"verdicts":[{"id":"` + factID.FindStringSubmatch(material)[1] + `","verdict":"supported","claim":"","reason":"stated"}]}`
	case "replan":
		return `{"done":true,"reason":"answered","angles":[]}`
	case "write":
		return "Energy savings reached 22% [" + regexp.MustCompile(`\[(f\d+)\]`).FindStringSubmatch(material)[1] + "]."
	}
	return "{}"
}

func (b *corpusTaskLLM) Extract(_ context.Context, in extract.ExtractInput) (extract.ExtractResult, error) {
	raw := b.answer(taskOfText(in.PromptExtra), in.Markdown)
	if err := b.l.db.LogLLMCall(b.runID, store.LLMCall{Provider: b.provider, Model: b.model, USDEstimate: 0.001, Purpose: in.Purpose}); err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{Raw: json.RawMessage(raw), Provider: b.provider, Model: b.model, Attempts: 1}, nil
}

func (b *corpusTaskLLM) PromptText(_ context.Context, system, user string) (string, extract.TokenUsage, error) {
	return b.answer(taskOfText(system), user), extract.TokenUsage{USDEstimate: 0.001}, nil
}

func TestMCPResearch_PollVsResume(t *testing.T) {
	cs, db := researchServer(t, 0, nil)
	const runID = "mcp-resume-1"
	const pageURL = "https://alpha.example/report"
	if err := db.BeginRun(runID, "research"); err != nil {
		t.Fatal(err)
	}
	planJSON := `{"brief":"How alpha moved.","angles":[{"question":"How did alpha move?","queries":["alpha index"]}]}`
	optsJSON := `{"provider":"openai","model":"gpt-4o-mini","max_cost_usd":1,"effort":"quick","search":["searxng"]}`
	if err := db.PutResearchRun(store.ResearchRun{
		RunID: runID, Question: "How did the alpha index move?", Plan: planJSON, Options: optsJSON,
	}); err != nil {
		t.Fatal(err)
	}
	checkedAt, err := db.RecordSnapshot(pageURL, researchQuote+" across all surveyed regions.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Enqueue(runID, []string{pageURL}, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkDone(runID, store.URLHash(pageURL)); err != nil {
		t.Fatal(err)
	}
	ids, err := db.PutFacts(runID, []store.Fact{{
		Claim: "The alpha index rose 12% in 2025.", Quote: researchQuote,
		URL: pageURL, CheckedAt: checkedAt, Confidence: 0.9,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetFactStatus(runID, ids[0], "verified", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun(runID, "failed", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(runID, 1, 0, "error"); err != nil {
		t.Fatal(err)
	}

	// Default (resume omitted / false) polls read-only with 0 LLM calls.
	before := llmCalls(t, db)
	polled := decodeOut(t, callTool(t, cs, "research", map[string]any{"run_id": runID}, ""))
	if polled["status"] != "failed" {
		t.Errorf("poll status = %v, want failed", polled["status"])
	}
	if after := llmCalls(t, db); after != before {
		t.Errorf("poll made %d LLM calls, want 0", after-before)
	}

	// Resume=true with unknown run_id returns explicit error.
	if msg := toolErrText(t, callTool(t, cs, "research", map[string]any{"run_id": "no-such-mcp-run", "resume": true}, "")); !strings.Contains(msg, "not found") {
		t.Errorf("unknown resume error = %s, want not found", msg)
	}

	// Resume=true completes the failed run to done.
	resumed := decodeOut(t, callTool(t, cs, "research", map[string]any{"run_id": runID, "resume": true}, ""))
	if resumed["status"] != "done" || !strings.Contains(fmt.Sprint(resumed["report"]), pageURL) {
		t.Errorf("resumed = %v, want done with report citing %s", resumed, pageURL)
	}
}
