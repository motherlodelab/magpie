package mcp

// scrape_url's suggest_api + quality-gate result. Package-internal:
// qualityErrorResult is unexported, and the real composition (suggest_api
// on a page that fails the gate) needs Chrome — render=static is rejected
// with the flag — so the shaping is pinned here, hermetically: the pure
// function, and once through the real SDK wrapping over the in-memory
// transport (the semantics the design rests on: a nil Go error keeps the
// handler's result; StructuredContent comes from Out). scrape's
// TestRun_SuggestSurvivesQualityGate owns the Run side.

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/scrape"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// suggestHintsFixture is a drain-shaped list (two plain, one cut at the
// capture cap) — the same numbers cli's TestScrape_SuggestHintOnQualityGate
// pins on stderr.
func suggestHintsFixture() []scrape.EndpointSuggestion {
	return []scrape.EndpointSuggestion{
		{URL: "https://x/api/items", Score: 6, Items: 12, Keys: []string{"id", "name"}},
		{URL: "https://x/api/stock", Score: 4, Items: 3, Keys: []string{"id"}},
		{URL: "https://x/api/big", Score: 7, Items: 40, Keys: []string{"id"}, Truncated: true},
	}
}

// cliHintLines is the CLI's stderr text for suggestHintsFixture, verbatim.
const cliHintLines = "suggested_api: https://x/api/items  (score 6, items 12, keys: id,name)\n" +
	"suggested_api: https://x/api/stock  (score 4, items 3, keys: id)\n" +
	"suggested_api: https://x/api/big  (score 7, items ≥40 truncated, keys: id)"

func qualityGateErr() error {
	return fmt.Errorf("mcp: scrape_url: %w", &clean.QualityError{Issue: clean.IssueEmpty, URL: "https://x"})
}

func TestQualityErrorResult(t *testing.T) {
	t.Parallel()
	err, sugg := qualityGateErr(), suggestHintsFixture()
	res, out, gerr := qualityErrorResult(err, sugg)
	if gerr != nil {
		t.Fatalf("Go error = %v, want nil: a non-nil one makes the SDK discard the result", gerr)
	}
	if !res.IsError {
		t.Fatal("IsError = false, want true: an error result (exit-8 semantics for agents that check isError)")
	}
	// One text block: today's message, then the CLI's hint lines. The
	// literals are cli's, so the two surfaces cannot drift apart.
	if len(res.Content) != 1 {
		t.Fatalf("Content = %+v, want exactly one text block", res.Content)
	}
	text, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *sdk.TextContent", res.Content[0])
	}
	if want := err.Error() + "\n" + cliHintLines; text.Text != want {
		t.Errorf("text = %q, want %q", text.Text, want)
	}
	// The suggestions ride ScrapeOut — the SDK derives StructuredContent
	// from Out on every nil-error return (TestQualityErrorResult_ThroughSDK
	// pins that over the wire). Nothing else of the page leaks: the error
	// path carries no markdown, title or captures.
	var structured struct {
		URL          string                      `json:"url"`
		SuggestedAPI []scrape.EndpointSuggestion `json:"suggested_api"`
	}
	raw, merr := json.Marshal(out)
	if merr != nil {
		t.Fatal(merr)
	}
	if uerr := json.Unmarshal(raw, &structured); uerr != nil {
		t.Fatal(uerr)
	}
	if !reflect.DeepEqual(structured.SuggestedAPI, sugg) {
		t.Errorf("structured suggested_api = %+v, want the suggestions verbatim", structured.SuggestedAPI)
	}
	if structured.URL != "" {
		t.Errorf("structured url = %q, want empty: the error path names no page", structured.URL)
	}
}

// TestQualityErrorResult_ThroughSDK runs the shaped return through the
// real SDK tool wrapping (output schema from ScrapeOut, result handling)
// over the in-memory transport — no browser. It pins the three facts the
// design rests on: a nil Go error keeps the handler's result (IsError and
// its Content survive), and StructuredContent is filled from Out, so the
// suggestions reach an agent that reads structured content.
func TestQualityErrorResult_ThroughSDK(t *testing.T) {
	t.Parallel()
	err, sugg := qualityGateErr(), suggestHintsFixture()
	srv := sdk.NewServer(&sdk.Implementation{Name: "magpie", Version: "v1.0.0"}, nil)
	sdk.AddTool(srv, widenedTool[ScrapeIn]("scrape_url", "test"), func(context.Context, *sdk.CallToolRequest, ScrapeIn) (*sdk.CallToolResult, ScrapeOut, error) {
		return qualityErrorResult(err, sugg)
	})
	ctx := context.Background()
	ct, st := sdk.NewInMemoryTransports()
	ss, serr := srv.Connect(ctx, st, nil)
	if serr != nil {
		t.Fatalf("server Connect: %v", serr)
	}
	t.Cleanup(func() { _ = ss.Close() }) //nolint:errcheck // test teardown; failure unactionable
	cs, cerr := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "v0.0.1"}, nil).Connect(ctx, ct, nil)
	if cerr != nil {
		t.Fatalf("client Connect: %v", cerr)
	}
	t.Cleanup(func() { _ = cs.Close() }) //nolint:errcheck // test teardown; failure unactionable
	res, rerr := cs.CallTool(ctx, &sdk.CallToolParams{Name: "scrape_url", Arguments: map[string]any{"url": "https://x"}})
	if rerr != nil {
		t.Fatalf("CallTool: %v", rerr)
	}
	if !res.IsError {
		t.Fatal("over the wire: IsError = false, want true")
	}
	if len(res.Content) != 1 {
		t.Fatalf("over the wire: Content = %+v, want the one handler-built text block", res.Content)
	}
	if text := res.Content[0].(*sdk.TextContent).Text; text != err.Error()+"\n"+cliHintLines {
		t.Errorf("over the wire: text = %q, want %q", text, err.Error()+"\n"+cliHintLines)
	}
	// The client decodes structuredContent into any; re-marshal to decode.
	raw, merr := json.Marshal(res.StructuredContent)
	if merr != nil {
		t.Fatal(merr)
	}
	var structured struct {
		SuggestedAPI []scrape.EndpointSuggestion `json:"suggested_api"`
	}
	if uerr := json.Unmarshal(raw, &structured); uerr != nil {
		t.Fatalf("decode structuredContent %s: %v", raw, uerr)
	}
	if !reflect.DeepEqual(structured.SuggestedAPI, sugg) {
		t.Errorf("over the wire: suggested_api = %s, want the suggestions verbatim", raw)
	}
}
