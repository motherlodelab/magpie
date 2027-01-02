package api

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/openapi.json")

// (a) It is an OpenAPI 3.1 document with the pinned server and the
// version as its only disclosure.
func TestOpenAPI_Is31(t *testing.T) {
	s, _, _, _ := newTestServer(t, "")
	doc := openAPIDoc(t, s)
	if doc["openapi"] != openAPIVersion {
		t.Errorf("openapi = %v, want %s", doc["openapi"], openAPIVersion)
	}
	info := doc["info"].(map[string]any) //nolint:forcetypeassert // the document's shape is under test
	if info["title"] != "magpie" || info["version"] != "test" {
		t.Errorf("info = %v", info)
	}
	if srv := doc["servers"].([]any); len(srv) != 1 || srv[0].(map[string]any)["url"] != "http://127.0.0.1:8080" { //nolint:forcetypeassert // shape under test
		t.Errorf("servers = %v", srv)
	}
}

// (b) The route table and the paths agree in both directions — a route
// without documentation and a documented path without a route both fail.
func TestOpenAPI_RoutesMatchPaths(t *testing.T) {
	s, _, _, _ := newTestServer(t, "")
	doc := openAPIDoc(t, s)
	paths := doc["paths"].(map[string]any) //nolint:forcetypeassert // shape under test
	want := map[string]bool{}
	for _, r := range s.routes() {
		if r.Compat {
			continue
		}
		want[r.Path+" "+strings.ToLower(r.Method)] = true
		op, ok := paths[r.Path].(map[string]any)
		if !ok {
			t.Errorf("%s %s is in the table but missing from paths", r.Method, r.Path)
			continue
		}
		if _, has := op[strings.ToLower(r.Method)]; !has {
			t.Errorf("%s %s is in the table but paths[%s] lacks the operation", r.Method, r.Path, r.Path)
		}
	}
	for path, ops := range paths {
		for m := range ops.(map[string]any) { //nolint:forcetypeassert // shape under test
			if !want[path+" "+m] {
				t.Errorf("paths documents %s %s, which is not in the route table", m, path)
			}
		}
	}
}

// (c) Every $ref stays inside the document, and every component validates
// against the embedded 2020-12 metaschema — compileComponent uses a bare
// jsonschema.NewCompiler() (no URLLoader: an external $ref is a loud
// "no URLLoader set", never a network call; a non-2020-12 component fails
// the metaschema check at compile).
func TestOpenAPI_ComponentsValidateOffline(t *testing.T) {
	s, _, _, _ := newTestServer(t, "")
	var walk func(v any, where string)
	walk = func(v any, where string) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok && !strings.HasPrefix(ref, "#/") {
				t.Errorf("$ref %q at %s points outside the document", ref, where)
			}
			for k, vv := range x {
				walk(vv, where+"/"+k)
			}
		case []any:
			for i, vv := range x {
				walk(vv, where+"/"+strconv.Itoa(i))
			}
		}
	}
	walk(openAPIDoc(t, s), "")
	comps := openAPIDoc(t, s)["components"].(map[string]any)["schemas"].(map[string]any) //nolint:forcetypeassert // shape under test
	if len(comps) < 10 {
		t.Fatalf("only %d components; the document is incomplete", len(comps))
	}
	for name := range comps {
		if compileComponent(t, s, name) == nil {
			t.Errorf("component %s did not compile", name)
		}
	}
}

// (d) Every route's live response validates against its declared schema,
// and every request schema accepts what its handler accepts — including
// the page whose JSON-LD makes structured_data a real value.
func TestOpenAPI_LiveResponsesValidate(t *testing.T) {
	s, _, _, ts := newTestServer(t, "")
	f := newFixture(t)
	calls := []struct{ method, path, body string }{
		{http.MethodGet, "/healthz", ""},
		{http.MethodPost, "/api/v1/scrape", `{"url":"` + f.URL + `/","schema":` + priceSchemaJSON + `}`},
		{http.MethodPost, "/api/v1/batch", `{"urls":["` + f.URL + `/page1"]}`},
		{http.MethodPost, "/api/v1/map", `{"site":"` + f.URL + `"}`},
		{http.MethodPost, "/api/v1/probe", `{"url":"` + f.URL + `/"}`},
	}
	for _, cl := range calls {
		var status int
		var body string
		if cl.method == http.MethodGet {
			status, body, _ = get(t, ts, cl.path)
		} else {
			status, body, _ = post(t, ts, cl.path, cl.body)
			validateJSON(t, requestSchema(t, s, cl.method, cl.path), cl.path+" request", []byte(cl.body))
		}
		assertResponse(t, s, cl.method, cl.path, status, []byte(body))
	}
	_, body, _ := post(t, ts, "/api/v1/scrape", `{"url":"`+f.URL+`/"}`)
	if !strings.Contains(body, `"structured_data":{"@context"`) {
		t.Errorf("structured_data missing on the JSON-LD page (the `any` schema would validate vacuously): %s", body[:min(len(body), 200)])
	}
	// The request schemas refuse what the handlers refuse.
	scrapeReq := requestSchema(t, s, http.MethodPost, "/api/v1/scrape")
	var bad any
	if err := json.Unmarshal([]byte(`{"url":"https://x","nope":1}`), &bad); err != nil {
		t.Fatal(err)
	}
	if err := scrapeReq.Validate(bad); err == nil {
		t.Errorf("ScrapeRequest accepts an unknown field; the document must be as strict as the decode")
	}
}

// Golden: the served document is byte-equal to testdata/openapi.json
// (regenerate with -update; a diff is a contract change, hunk-review it).
func TestOpenAPI_Golden(t *testing.T) {
	s, _, _, _ := newTestServer(t, "")
	golden := filepath.Join("testdata", "openapi.json")
	if *update {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, s.openapi, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run `go test ./api/ -update` once): %v", err)
	}
	if !bytes.Equal(want, s.openapi) {
		t.Errorf("openapi.json differs from the golden; run `go test ./api/ -update` and hunk-review the diff")
	}
	if bytes.Contains(s.openapi, []byte("MAGPIE_ALLOW_PRIVATE=1")) {
		t.Errorf("openapi.json still contains inaccurate MAGPIE_ALLOW_PRIVATE=1 claim (C13)")
	}
}
