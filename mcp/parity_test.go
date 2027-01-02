package mcp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/extract"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCP_BatchDescriptionAccurate(t *testing.T) {
	db := openMCPDB(t)
	cs := dialInMemory(t, testMCPServer(t, db, &fakeExtractor{}), nil)
	res, err := cs.ListTools(t.Context(), &sdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name == "batch" {
			if strings.Contains(strings.ToLower(tool.Description), "markdown only, zero llm") {
				t.Errorf("batch description is stale: %q", tool.Description)
			}
			return
		}
	}
	t.Fatal("batch tool not registered")
}

func TestMCP_ScrapeSchemaName(t *testing.T) {
	fx := &fakeExtractor{script: map[string]any{"title": "Widget", "price": "19.99"}}
	db := openMCPDB(t)
	schemaDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(schemaDir, "product.json"), []byte(`{
		"type":"object",
		"properties":{"title":{"type":"string"},"price":{"type":"string"}},
		"required":["title","price"],
		"additionalProperties":false
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := magpiemcp.NewServer(magpiemcp.Deps{
		DB:        db,
		SchemaDir: schemaDir,
		ScrapeDeps: scrape.Deps{
			DB: db,
			ExtractorFor: func(_, _, _ string, _ *extract.Schema, _ string) (extract.Extractor, error) {
				return fx, nil
			},
			APIKeyFor: func(string) string { return "test-key" },
		},
		DefaultProvider: "fake",
		DefaultModel:    "fake",
	})
	cs := dialInMemory(t, srv, nil)
	out := decodeOut(t, callTool(t, cs, "scrape_url", map[string]any{
		"url":         origin3Pages(t),
		"schema_name": "product",
	}, ""))
	extracted, ok := out["extracted"].(map[string]any)
	if !ok || extracted["title"] != "Widget" || extracted["price"] != "19.99" {
		t.Fatalf("extracted = %v, want {title:Widget, price:19.99}", out)
	}
}

func TestMCP_DiffRecdiff(t *testing.T) {
	db := openMCPDB(t)
	if err := db.BeginRun("run-a", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRun("run-b", "crawl"); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord("run-a", "https://shop.test/1", `{"sku":"A1","price":10}`); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord("run-a", "https://shop.test/2", `{"sku":"A2","price":20}`); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord("run-b", "https://shop.test/1", `{"sku":"A1","price":15}`); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRecord("run-b", "https://shop.test/3", `{"sku":"A3","price":30}`); err != nil {
		t.Fatal(err)
	}

	cs := dialInMemory(t, testMCPServer(t, db, &fakeExtractor{}), nil)
	out := decodeOut(t, callTool(t, cs, "diff", map[string]any{
		"run_a": "run-a",
		"run_b": "run-b",
		"key":   "sku",
	}, ""))
	if changed, _ := out["changed"].(bool); !changed {
		t.Fatalf("changed = %v, want true: %v", out["changed"], out)
	}
	rd, ok := out["recdiff"].(map[string]any)
	if !ok {
		t.Fatalf("recdiff missing from diff output: %v", out)
	}
	if rd["Added"] != float64(1) || rd["Changed"] != float64(1) || rd["Gone"] != float64(1) {
		t.Errorf("recdiff counts = %v, want Added=1 Changed=1 Gone=1", rd)
	}
}

func TestMCP_ResearchPollReturnsCitedFacts(t *testing.T) {
	db := openMCPDB(t)
	if err := db.BeginRun("res-cited", "research"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResearchRun(store.ResearchRun{
		RunID:    "res-cited",
		Question: "What happened to widget prices?",
		Plan:     "{}",
		Options:  "{}",
	}); err != nil {
		t.Fatal(err)
	}
	ts, err := db.RecordRunSnapshot("res-cited", "https://shop.test/news", "Widget prices dropped by 20 percent this quarter.")
	if err != nil {
		t.Fatal(err)
	}
	ids, err := db.PutFacts("res-cited", []store.Fact{{
		Claim:      "Widget prices dropped 20%",
		Quote:      "Widget prices dropped by 20 percent",
		URL:        "https://shop.test/news",
		CheckedAt:  ts,
		Confidence: 0.95,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetFactStatus("res-cited", ids[0], "verified", "exact quote match"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishResearchRun("res-cited", "done", "# Report\n\nWidget prices dropped 20% [1]."); err != nil {
		t.Fatal(err)
	}

	cs := dialInMemory(t, testMCPServer(t, db, &fakeExtractor{}), nil)
	out := decodeOut(t, callTool(t, cs, "research", map[string]any{"run_id": "res-cited"}, ""))
	cited, ok := out["cited"].([]any)
	if !ok || len(cited) != 1 {
		t.Fatalf("pollResearch cited = %v, want 1 cited fact", out["cited"])
	}
	f0, _ := cited[0].(map[string]any)
	if f0["claim"] != "Widget prices dropped 20%" || f0["status"] != "verified" {
		t.Errorf("cited[0] = %v", f0)
	}
}

func TestMCPResource_SchemasAndRecipes(t *testing.T) {
	db := openMCPDB(t)
	schemaDir := t.TempDir()
	recipeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(schemaDir, "product.json"), []byte(`{"type":"object","properties":{"name":{"type":"string"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recipeDir, "daily.magpie.yaml"), []byte("version: 1\nkind: scrape\nurl: https://example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := magpiemcp.NewServer(magpiemcp.Deps{
		DB:        db,
		SchemaDir: schemaDir,
		RecipeDir: recipeDir,
	})
	cs := dialInMemory(t, srv, nil)

	list, err := cs.ListResources(t.Context(), &sdk.ListResourcesParams{})
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	var uris []string
	for _, r := range list.Resources {
		uris = append(uris, r.URI)
	}
	for _, want := range []string{"magpie://catalog/verticals", "magpie://schemas", "magpie://recipes"} {
		if !slices.Contains(uris, want) {
			t.Errorf("ListResources missing %q (got %v)", want, uris)
		}
	}

	for _, uri := range []string{"magpie://schemas", "magpie://recipes"} {
		res, err := cs.ReadResource(t.Context(), &sdk.ReadResourceParams{URI: uri})
		if err != nil {
			t.Fatalf("ReadResource(%q): %v", uri, err)
		}
		if len(res.Contents) != 1 {
			t.Fatalf("ReadResource(%q) contents len = %d, want 1", uri, len(res.Contents))
		}
		var parsed any
		if err := json.Unmarshal([]byte(res.Contents[0].Text), &parsed); err != nil {
			t.Errorf("ReadResource(%q) returned invalid JSON: %v (%s)", uri, err, res.Contents[0].Text)
		}
	}
}
