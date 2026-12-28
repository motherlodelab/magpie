package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/fetch"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// shapes is the H1-G4 artifact (testdata/firecrawl-v2-shapes.json — the
// structural transcription of the pinned upstream spec; see its README).
var shapes = func() map[string]any {
	raw, err := os.ReadFile(filepath.Join("testdata", "firecrawl-v2-shapes.json"))
	if err != nil {
		panic(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		panic(err)
	}
	return doc
}()

// compatSchema resolves the upstream response schema for a /v2 request:
// the mount prefix is stripped, then the JSON pointer into the artifact
// is followed by the compiler (bare, offline).
func compatSchema(t *testing.T, method, v2Path string, status int) *jsonschema.Schema {
	t.Helper()
	path := strings.TrimPrefix(v2Path, "/v2")
	// A JSON pointer escapes "/" as "~1" (the paths keys keep their slash).
	seg := strings.ReplaceAll(path, "/", "~1")
	methodKey := strings.ToLower(method)
	codes := responseCodes(shapes, path, methodKey)
	if codes == nil {
		// A path the artifact does not describe (an unmounted /v2 route):
		// the failure object is the generic one, /scrape's 400.
		seg, codes = "~1scrape", responseCodes(shapes, "/scrape", "post")
	}
	code := strconv.Itoa(status)
	if _, declared := codes[code]; !declared {
		// A status upstream does not declare for this operation (our D4
		// table has 422/412/504; Firecrawl's list is 400/402/403/404/408/
		// 409/429/500/503) validates against the generic failure object.
		code = "400"
		if _, declared = codes[code]; !declared {
			for c := range codes {
				if strings.HasPrefix(c, "4") || strings.HasPrefix(c, "5") {
					code = c
					break
				}
			}
		}
	}
	ptr := "/paths/" + seg + "/" + strings.ToLower(method) + "/responses/" + code
	root := map[string]any{"$ref": "#" + ptr}
	for k, v := range shapes {
		root[k] = v
	}
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("shapes.json", decoded); err != nil {
		t.Fatalf("%s %s %d: %v", method, v2Path, status, err)
	}
	sch, err := c.Compile("shapes.json")
	if err != nil {
		t.Fatalf("%s %s %d: %v", method, v2Path, status, err)
	}
	return sch
}

// compatOK asserts a /v2 answer validates against the pinned upstream
// shape for its status, and names the upstream schema in the failure.
// responseCodes is the artifact's {code: schema} for one operation, or
// nil when the path or method is not described.
func responseCodes(doc map[string]any, path, method string) map[string]any {
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		return nil
	}
	op, ok := paths[path].(map[string]any)
	if !ok {
		return nil
	}
	operation, ok := op[method].(map[string]any)
	if !ok {
		return nil
	}
	codes, _ := operation["responses"].(map[string]any)
	return codes
}

func compatOK(t *testing.T, method, v2Path string, status int, body string) map[string]any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%s %s %d: not JSON: %v (%s)", method, v2Path, status, err, body)
	}
	if err := compatSchema(t, method, v2Path, status).Validate(v); err != nil {
		t.Errorf("%s %s %d does not validate against the pinned upstream shape: %v\nbody: %s", method, v2Path, status, err, body)
	}
	m, _ := v.(map[string]any) //nolint:errcheck // nil for non-objects; callers that need it check
	return m
}

func compatServer(t *testing.T) (*Server, *fixture, *httptest.Server) {
	t.Helper()
	s, db, _, _, _ := syncServer(t, CompatFirecrawl)
	// Rebuild with a registry so crawl works; same deps.
	s = New(Deps{DB: db, ScrapeDeps: s.deps.ScrapeDeps, Jobs: mustRegistry(t, db, 2), SchemaDir: s.deps.SchemaDir, Compat: CompatFirecrawl, Version: "test"})
	mux := http.NewServeMux()
	s.Mount(mux, passGuard)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return s, newGatedFixture(t, false), ts
}

func fcDo(t *testing.T, ts *httptest.Server, method, path, body string) (int, string) {
	t.Helper()
	var code int
	var out string
	if body != "" || method == http.MethodPost {
		code, out, _ = post(t, ts, path, body)
		return code, out
	}
	if method == http.MethodGet {
		code, out, _ = get(t, ts, path)
		return code, out
	}
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out = readAll(t, resp)
	return resp.StatusCode, out
}

func TestCompat_Scrape_Formats(t *testing.T) {
	_, f, ts := compatServer(t)
	code, body := fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/","formats":["markdown","html"]}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	m := compatOK(t, http.MethodPost, "/v2/scrape", code, body)
	if m["success"] != true {
		t.Errorf("success = %v", m["success"])
	}
	data := m["data"].(map[string]any) //nolint:forcetypeassert // shape under test
	if data["markdown"] == "" || data["html"] == "" {
		t.Errorf("formats markdown/html not both served: keys %v", keysOf(data))
	}
	if md := data["metadata"].(map[string]any); md["title"] != "Widget - Buy" || md["sourceURL"] != f.URL+"/" || md["description"] == "" { //nolint:forcetypeassert // shape under test
		t.Errorf("metadata = %v", md)
	}
	// The typed-object form of formats is accepted too (the published
	// schema's shape at this commit).
	_, body = fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/","formats":[{"type":"rawHtml"}]}`)
	m = compatOK(t, http.MethodPost, "/v2/scrape", http.StatusOK, body)
	if data = m["data"].(map[string]any); data["rawHtml"] == "" { //nolint:forcetypeassert // shape under test
		t.Errorf("rawHtml not served: keys %v", keysOf(data))
	}
	// formats defaults to markdown.
	_, body = fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/"}`)
	m = compatOK(t, http.MethodPost, "/v2/scrape", http.StatusOK, body)
	if data = m["data"].(map[string]any); data["markdown"] == "" { //nolint:forcetypeassert // shape under test
		t.Errorf("default formats must yield markdown: keys %v", keysOf(data))
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestCompat_Scrape_Warnings(t *testing.T) {
	_, f, ts := compatServer(t)
	code, body := fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/","onlyMainContent":false,"formats":["markdown","summary"],"totallyUnknown":1,"location":{"country":"DE"}}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	m := compatOK(t, http.MethodPost, "/v2/scrape", code, body)
	warning, _ := m["data"].(map[string]any)["warning"].(string) //nolint:forcetypeassert // shape under test
	for _, name := range []string{"onlyMainContent", "summary", "totallyUnknown", "location"} {
		if !strings.Contains(warning, name) {
			t.Errorf("warning %q must name the ignored %q", warning, name)
		}
	}
	// onlyMainContent: true (the default) is honoured by construction: no warning.
	_, body = fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/","onlyMainContent":true}`)
	m = compatOK(t, http.MethodPost, "/v2/scrape", http.StatusOK, body)
	if w, _ := m["data"].(map[string]any)["warning"].(string); strings.Contains(w, "onlyMainContent") { //nolint:forcetypeassert // shape under test
		t.Errorf("onlyMainContent:true must not warn: %q", w)
	}
}

func TestCompat_Scrape_Json(t *testing.T) {
	_, f, ts := compatServer(t)
	code, body := fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/","formats":["json"],"jsonOptions":{"schema":`+priceSchemaJSON+`}}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	m := compatOK(t, http.MethodPost, "/v2/scrape", code, body)
	if j := m["data"].(map[string]any)["json"].(map[string]any); j["name"] != "Widget" { //nolint:forcetypeassert // shape under test
		t.Errorf("data.json = %v", j)
	}
	// jsonOptions.prompt is not supported: a warning, no json.
	_, body = fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/","formats":["json"],"jsonOptions":{"prompt":"summarize"}}`)
	m = compatOK(t, http.MethodPost, "/v2/scrape", http.StatusOK, body)
	data := m["data"].(map[string]any)                                                        //nolint:forcetypeassert // shape under test
	if _, has := data["json"]; has || !strings.Contains(data["warning"].(string), "prompt") { //nolint:forcetypeassert // shape under test
		t.Errorf("prompt extraction must warn, not extract: %v", data)
	}
}

func TestCompat_Scrape_ActionsMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want []string
		warn []string
	}{
		{"click", `[{"type":"click","selector":"#more"}]`, []string{"click #more"}, nil},
		{"wait ms", `[{"type":"wait","milliseconds":500}]`, []string{"wait 500"}, nil},
		{"wait selector", `[{"type":"wait","selector":"#x"}]`, []string{"wait-for #x"}, nil},
		{"scroll down", `[{"type":"scroll","direction":"down"}]`, []string{"scroll bottom"}, nil},
		{"scroll up", `[{"type":"scroll","direction":"up"}]`, []string{"scroll top"}, nil},
		{"scroll amount", `[{"type":"scroll","direction":"down","amount":300}]`, []string{"scroll 300"}, nil},
		{"scroll left", `[{"type":"scroll","direction":"left"}]`, nil, []string{"left"}},
		{"write with selector", `[{"type":"write","selector":"#q","text":"hi"}]`, []string{"type #q hi"}, nil},
		{"write without selector", `[{"type":"write","text":"hi"}]`, nil, []string{"write"}},
		{"press", `[{"type":"press","key":"Enter"}]`, []string{"press Enter"}, nil},
		{"executeJavascript", `[{"type":"executeJavascript","script":"document.title"}]`, []string{"eval-js document.title"}, nil},
		{"executeJavascript multiline", `[{"type":"executeJavascript","script":"a()\nb()"}]`, nil, []string{"executeJavascript"}},
		{"scrape", `[{"type":"scrape","selector":"#a"}]`, nil, []string{"scrape"}},
		{"pdf", `[{"type":"pdf"}]`, nil, []string{"pdf"}},
		{"unknown action type", `[{"type":"hover","selector":"#a"}]`, nil, []string{"hover"}},
		{"waitFor int", `[]`, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var actions []fireAction
			if err := json.Unmarshal([]byte(tc.in), &actions); err != nil {
				t.Fatal(err)
			}
			lines, warnings, shot := mapFireActions(actions)
			if strings.Join(lines, "|") != strings.Join(tc.want, "|") {
				t.Errorf("lines = %v, want %v", lines, tc.want)
			}
			for _, w := range tc.warn {
				if !containsAny(warnings, w) {
					t.Errorf("warnings %v must name %q", warnings, w)
				}
			}
			if tc.warn == nil && len(warnings) != 0 {
				t.Errorf("unexpected warnings %v", warnings)
			}
			if shot {
				t.Errorf("screenshot flag set for a non-screenshot action")
			}
			// Every produced line is one fetch.ParseActions accepts.
			if len(lines) > 0 {
				if _, err := fetch.ParseActions(lines); err != nil {
					t.Errorf("produced lines are not valid action lines: %v (%v)", err, lines)
				}
			}
		})
	}
	// waitFor: an integer is a wait, a selector a wait-for.
	if l, _, _ := mapFireWait(float64(750)); strings.Join(l, "|") != "wait 750" {
		t.Errorf("waitFor int → %v", l)
	}
	if l, _, _ := mapFireWait("#late"); strings.Join(l, "|") != "wait-for #late" {
		t.Errorf("waitFor selector → %v", l)
	}
}

func containsAny(hay []string, needle string) bool {
	for _, h := range hay {
		if strings.Contains(h, needle) {
			return true
		}
	}
	return false
}

func TestCompat_V1NotMounted(t *testing.T) {
	_, _, ts := compatServer(t)
	// Through the api mux alone nothing answers /v1 (the mux's own 404);
	// behind serve, the / MCP alias answers — never an API envelope. Both
	// facts are pinned: here the mux, in cli/serve_test the alias.
	code, body := fcDo(t, ts, http.MethodPost, "/v1/scrape", `{"url":"https://x"}`)
	if code != http.StatusNotFound || strings.Contains(body, `"success"`) || strings.Contains(body, `"error":{"code"`) {
		t.Errorf("POST /v1/scrape = %d %s; /v1 is not mounted", code, body)
	}
	// And the README's contract: /v2 answers.
	code, body = fcDo(t, ts, http.MethodPost, "/v2/nope", `{}`)
	if code != http.StatusNotFound || !strings.Contains(body, `"success":false`) {
		t.Errorf("POST /v2/nope = %d %s, want Firecrawl's 404 failure object", code, body)
	}
	compatOK(t, http.MethodPost, "/v2/nope", http.StatusNotFound, body)
}

func TestCompat_ErrorShape(t *testing.T) {
	_, f, ts := compatServer(t)
	// A pipeline failure → {success:false, error} with the D4 status.
	code, body := fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"url":"`+f.URL+`/challenge","formats":["markdown"]}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d %s, want 422", code, body)
	}
	m := compatOK(t, http.MethodPost, "/v2/scrape", code, body)
	if m["success"] != false || m["error"] == "" {
		t.Errorf("failure = %s", body)
	}
	// A usage error → 400 {success:false, error}.
	code, body = fcDo(t, ts, http.MethodPost, "/v2/scrape", `{`)
	if code != http.StatusBadRequest || !strings.Contains(body, `"success":false`) {
		t.Errorf("bad body = %d %s", code, body)
	}
	compatOK(t, http.MethodPost, "/v2/scrape", code, body)
	// A missing url → 400.
	code, body = fcDo(t, ts, http.MethodPost, "/v2/scrape", `{"formats":["markdown"]}`)
	if code != http.StatusBadRequest {
		t.Errorf("missing url = %d %s", code, body)
	}
	compatOK(t, http.MethodPost, "/v2/scrape", code, body)
}

func TestCompat_CrawlStartStatusCancel(t *testing.T) {
	s, f, ts := compatServer(t)
	gated := newGatedFixture(t, true)
	// Start: {success:true, id, url:"/v2/crawl/<id>"}.
	code, body := fcDo(t, ts, http.MethodPost, "/v2/crawl", `{"url":"`+gated.URL+`/crawl","limit":10,"sitemap":"skip"}`)
	if code != http.StatusOK {
		t.Fatalf("start = %d %s", code, body)
	}
	m := compatOK(t, http.MethodPost, "/v2/crawl", code, body)
	id, _ := m["id"].(string) //nolint:forcetypeassert // shape under test
	if m["success"] != true || id == "" || m["url"] != "/v2/crawl/"+id {
		t.Fatalf("start = %s", body)
	}
	// Status while running → scraping (wait until the crawl has seeded and
	// hit the fixture so total >= 1 is deterministic instead of racing startup).
	waitStatus(t, ts, id, "running")
	for deadline := time.Now().Add(10 * time.Second); gated.hits.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	code, body = fcDo(t, ts, http.MethodGet, "/v2/crawl/"+id, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, body)
	}
	st := compatOK(t, http.MethodGet, "/v2/crawl/{id}", code, body)
	if st["status"] != "scraping" {
		t.Errorf("status while running = %v", st["status"])
	}
	// Both official SDKs (firecrawl-py 4.63.0 `_parse_crawl_status_response`,
	// @mendable/firecrawl-js 4.61.0 `getCrawlStatus`) refuse a status body
	// without success:true, although the published schema omits the key —
	// found by the operator smoke. Additive: the schema permits extra keys.
	if ok, _ := st["success"].(bool); !ok {
		t.Errorf("crawl status must carry success:true — both official SDKs reject the body without it: %s", body)
	}
	if tot, _ := st["total"].(float64); tot < 1 {
		t.Errorf("total = %v, want ≥ 1 page", st["total"])
	}
	if _, has := st["creditsUsed"]; !has {
		t.Errorf("creditsUsed missing (local: pages, nothing billed)")
	}
	gated.release()
	waitStatus(t, ts, id, "completed")
	code, body = fcDo(t, ts, http.MethodGet, "/v2/crawl/"+id, "")
	st = compatOK(t, http.MethodGet, "/v2/crawl/{id}", code, body)
	if st["status"] != "completed" || st["completed"] != float64(4) {
		t.Errorf("final status = %s", body)
	}
	if data, _ := st["data"].([]any); len(data) != 4 {
		t.Errorf("data = %d items, want 4 corpus pages", len(data))
	} else if d0 := data[0].(map[string]any); d0["markdown"] == "" || d0["metadata"].(map[string]any)["sourceURL"] == "" { //nolint:forcetypeassert // shape under test
		t.Errorf("data[0] = %v", d0)
	}
	// Unknown id → 404 {success:false, error}.
	code, body = fcDo(t, ts, http.MethodGet, "/v2/crawl/nope", "")
	if code != http.StatusNotFound {
		t.Errorf("unknown status = %d %s", code, body)
	}
	compatOK(t, http.MethodGet, "/v2/crawl/{id}", code, body)
	// Cancel: running → 200 {status:"cancelled"}; terminal → 409.
	_, body = fcDo(t, ts, http.MethodPost, "/v2/crawl", `{"url":"`+f.URL+`/slow","limit":1}`)
	id, _ = compatOK(t, http.MethodPost, "/v2/crawl", http.StatusOK, body)["id"].(string) //nolint:forcetypeassert // shape under test
	waitStatus(t, ts, id, "running")
	code, body = fcDo(t, ts, http.MethodDelete, "/v2/crawl/"+id, "")
	if code != http.StatusOK || !strings.Contains(body, `"status":"cancelled"`) || strings.Contains(body, `"success"`) {
		t.Errorf("cancel = %d %s, want 200 {status:cancelled} exactly", code, body)
	}
	compatOK(t, http.MethodDelete, "/v2/crawl/{id}", code, body)
	waitStatus(t, ts, id, "cancelled")
	code, body = fcDo(t, ts, http.MethodGet, "/v2/crawl/"+id, "")
	if st = compatOK(t, http.MethodGet, "/v2/crawl/{id}", code, body); st["status"] != "cancelled" {
		t.Errorf("cancelled crawl status = %v", st["status"])
	}
	code, body = fcDo(t, ts, http.MethodDelete, "/v2/crawl/"+id, "")
	if code != http.StatusConflict || !strings.Contains(body, `"success":false`) {
		t.Errorf("cancel of terminal = %d %s, want 409 {success:false,error}", code, body)
	}
	compatOK(t, http.MethodDelete, "/v2/crawl/{id}", code, body)
	code, body = fcDo(t, ts, http.MethodDelete, "/v2/crawl/nope", "")
	if code != http.StatusNotFound {
		t.Errorf("cancel unknown = %d %s, want 404", code, body)
	}
	compatOK(t, http.MethodDelete, "/v2/crawl/{id}", code, body)
	// The crawl's ignored options are never silent: a Warning header.
	_, _, hdr := post(t, ts, "/v2/crawl", `{"url":"`+f.URL+`/page1","limit":1,"zeroDataRetention":true}`)
	if !strings.Contains(hdr.Get("Warning"), "zeroDataRetention") {
		t.Errorf("ignored crawl option not reported: Warning=%q", hdr.Get("Warning"))
	}
	_ = s
}

func TestCompat_Map(t *testing.T) {
	_, f, ts := compatServer(t)
	code, body := fcDo(t, ts, http.MethodPost, "/v2/map", `{"url":"`+f.URL+`"}`)
	if code != http.StatusOK {
		t.Fatalf("map = %d %s", code, body)
	}
	m := compatOK(t, http.MethodPost, "/v2/map", code, body)
	links, _ := m["links"].([]any) //nolint:forcetypeassert // shape under test — TOP-LEVEL links
	if m["success"] != true || len(links) != 3 {
		t.Errorf("map = %s (want 3 sitemap links at the top level)", body)
	}
	if l0 := links[0].(map[string]any); !strings.HasPrefix(l0["url"].(string), f.URL) { //nolint:forcetypeassert // shape under test
		t.Errorf("link[0] = %v", l0)
	}
	// search → substring filter; limit caps.
	code, body = fcDo(t, ts, http.MethodPost, "/v2/map", `{"url":"`+f.URL+`","search":"page2"}`)
	m = compatOK(t, http.MethodPost, "/v2/map", code, body)
	if links = m["links"].([]any); len(links) != 1 { //nolint:forcetypeassert // shape under test
		t.Errorf("search filter = %s", body)
	}
	code, body = fcDo(t, ts, http.MethodPost, "/v2/map", `{"url":"`+f.URL+`","limit":1}`)
	m = compatOK(t, http.MethodPost, "/v2/map", code, body)
	if links = m["links"].([]any); len(links) != 1 { //nolint:forcetypeassert // shape under test
		t.Errorf("limit = %s", body)
	}
	// sitemap: skip → no links (the fixture has no other discovery source for map).
	code, body = fcDo(t, ts, http.MethodPost, "/v2/map", `{"url":"`+f.URL+`","sitemap":"skip"}`)
	if code != http.StatusOK {
		t.Errorf("sitemap skip = %d %s", code, body)
	}
	compatOK(t, http.MethodPost, "/v2/map", code, body)
	// missing url → 400.
	code, body = fcDo(t, ts, http.MethodPost, "/v2/map", `{}`)
	if code != http.StatusBadRequest {
		t.Errorf("map without url = %d %s", code, body)
	}
	compatOK(t, http.MethodPost, "/v2/map", code, body)
}

func TestCompat_Search(t *testing.T) {
	_, f, ts := compatServer(t)
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"Widget","url":"` + f.URL + `/","content":"a widget page"}]}`)) //nolint:errcheck // fixture
	}))
	t.Cleanup(searx.Close)
	t.Setenv("MAGPIE_SEARXNG_URL", searx.URL)
	// provider is magpie's extension key: without it the default backend
	// (duckduckgo) would be a live request — never in tests.
	code, body := fcDo(t, ts, http.MethodPost, "/v2/search", `{"query":"widget","limit":5,"provider":"searxng"}`)
	if code != http.StatusOK {
		t.Fatalf("search = %d %s", code, body)
	}
	m := compatOK(t, http.MethodPost, "/v2/search", code, body)
	web := m["data"].(map[string]any)["web"].([]any)                                                                                                        //nolint:forcetypeassert // shape under test
	if m["success"] != true || len(web) != 1 || web[0].(map[string]any)["title"] != "Widget" || web[0].(map[string]any)["description"] != "a widget page" { //nolint:forcetypeassert // shape under test
		t.Errorf("search = %s", body)
	}
	// scrapeOptions.formats markdown → the hits are read (markdown present).
	code, body = fcDo(t, ts, http.MethodPost, "/v2/search", `{"query":"widget","limit":5,"provider":"searxng","scrapeOptions":{"formats":["markdown"]}}`)
	m = compatOK(t, http.MethodPost, "/v2/search", code, body)
	web = m["data"].(map[string]any)["web"].([]any)          //nolint:forcetypeassert // shape under test
	if w0 := web[0].(map[string]any); w0["markdown"] == "" { //nolint:forcetypeassert // shape under test
		t.Errorf("scraped hit lacks markdown: %v", w0)
	}
	code, body = fcDo(t, ts, http.MethodPost, "/v2/search", `{}`)
	if code != http.StatusBadRequest {
		t.Errorf("search without query = %d %s", code, body)
	}
	compatOK(t, http.MethodPost, "/v2/search", code, body)
}
