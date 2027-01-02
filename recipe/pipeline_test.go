package recipe

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPipeline_ParseValidateRoundTrip(t *testing.T) {
	t.Parallel()

	doc := `version: 1
kind: pipeline
name: "Docs to RAG Corpus"
description: "Index ${product:-magpie} docs"
vars:
  site: "https://docs.example.com"
  prefix: "/docs"
  out: "./out/rag.jsonl"
steps:
  - id: discover
    type: source
    config:
      mode: map
      url: "${site}"
      limit: "${LIMIT:-200}"
  - id: filter
    type: filter
    config:
      include: ["${prefix}/**"]
      exclude: ["/docs/private/**"]
      dedupe: true
      max_items: 50
  - id: extract
    type: extract
    config:
      format: markdown
      chunk_tokens: 512
      meta:
        tag: "${product:-magpie}"
  - id: transform
    type: transform
    config:
      wasm: ["redact-pii.wasm"]
  - id: sink
    type: sink
    config:
      format: jsonl
      out: "${out}"
`

	r := mustParseAll(t, doc, map[string]string{
		"site":    "https://override.example.com",
		"LIMIT":   "150",
		"product": "core",
	})

	if r.Kind != KindPipeline {
		t.Fatalf("Kind = %q, want %q", r.Kind, KindPipeline)
	}
	if r.Name != "Docs to RAG Corpus" {
		t.Errorf("Name = %q", r.Name)
	}
	if r.Description != "Index core docs" {
		t.Errorf("Description = %q, want %q", r.Description, "Index core docs")
	}
	if r.Pipeline == nil {
		t.Fatal("Pipeline spec is nil")
	}
	if len(r.Steps) != 5 || len(r.Pipeline.Steps) != 5 {
		t.Fatalf("steps len = %d / %d, want 5", len(r.Steps), len(r.Pipeline.Steps))
	}

	// Verify variable substitution across strings, slices, nested maps, and typed scalars.
	if got := r.Steps[0].Config["url"]; got != "https://override.example.com" {
		t.Errorf("source url = %#v, want https://override.example.com", got)
	}
	if got := r.Steps[0].Config["limit"]; got != 150 {
		t.Errorf("source limit = %#v (%T), want int 150", got, got)
	}
	inc, ok := r.Steps[1].Config["include"].([]any)
	if !ok || len(inc) != 1 || inc[0] != "/docs/**" {
		t.Errorf("filter include = %#v, want [\"/docs/**\"]", r.Steps[1].Config["include"])
	}
	meta, ok := r.Steps[2].Config["meta"].(map[string]any)
	if !ok || meta["tag"] != "core" {
		t.Errorf("extract meta = %#v, want map[tag:core]", r.Steps[2].Config["meta"])
	}
	if got := r.Steps[4].Config["out"]; got != "./out/rag.jsonl" {
		t.Errorf("sink out = %#v, want ./out/rag.jsonl", got)
	}

	// SpecKeys reports the single pipeline spec key.
	keys, err := SpecKeys(KindPipeline)
	if err != nil {
		t.Fatalf("SpecKeys(pipeline): %v", err)
	}
	if !reflect.DeepEqual(keys, []string{"steps"}) {
		t.Errorf("SpecKeys(pipeline) = %v, want [steps]", keys)
	}

	// Round-trip via Marshal and yaml.Marshal: both must parse, substitute, and validate cleanly.
	raw, err := Marshal(r)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	rt := mustParseAll(t, string(raw), nil)
	if rt.Version != r.Version || rt.Kind != r.Kind || rt.Name != r.Name || rt.Description != r.Description {
		t.Errorf("round-trip header mismatch: got %+v", rt)
	}
	if !reflect.DeepEqual(rt.Steps, r.Steps) {
		t.Errorf("round-trip steps mismatch:\ngot:  %#v\nwant: %#v", rt.Steps, r.Steps)
	}

	raw2, err := yaml.Marshal(r)
	if err != nil {
		t.Fatalf("yaml.Marshal: %v", err)
	}
	rt2 := mustParseAll(t, string(raw2), nil)
	if !reflect.DeepEqual(rt2.Steps, r.Steps) {
		t.Errorf("yaml.Marshal round-trip steps mismatch:\ngot:  %#v\nwant: %#v", rt2.Steps, r.Steps)
	}

	// Every documented source mode and sink format validates cleanly.
	sourceCases := []string{
		`{ mode: urls, urls: ["https://example.com/a"] }`,
		`{ mode: map, url: "https://example.com" }`,
		`{ mode: search, query: "magpie scraper" }`,
		`{ mode: watch, url: "https://example.com/pricing" }`,
	}
	for _, sc := range sourceCases {
		d := "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: " + sc + "\n"
		if _, err := parseAll(t, d, nil); err != nil {
			t.Errorf("source %s rejected: %v", sc, err)
		}
	}
	sinkCases := []string{
		`{ format: jsonl, out: "a.jsonl" }`,
		`{ format: json, out: "a.json" }`,
		`{ format: csv, out: "a.csv" }`,
		`{ format: xlsx, out: "a.xlsx" }`,
		`{ format: sqlite, out: "a.db" }`,
		`{ format: parquet, out: "a.parquet" }`,
		`{ format: markdown, out: "a.md" }`,
		`{ format: webhook, url: "https://hooks.example.com/in" }`,
	}
	for _, sk := range sinkCases {
		d := "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n  - id: s2\n    type: sink\n    config: " + sk + "\n"
		if _, err := parseAll(t, d, nil); err != nil {
			t.Errorf("sink %s rejected: %v", sk, err)
		}
	}
	// Empty wasm list on transform is valid (no-op).
	noOpTransform := "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n  - id: t1\n    type: transform\n    config: { wasm: [] }\n"
	if _, err := parseAll(t, noOpTransform, nil); err != nil {
		t.Errorf("empty wasm transform rejected: %v", err)
	}
}

func TestPipeline_RejectsInvalidSteps(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, doc, want string
	}{
		{
			name: "missing steps",
			doc:  "version: 1\nkind: pipeline\n",
			want: "recipe: pipeline: steps is required (at least one)",
		},
		{
			name: "empty steps list",
			doc:  "version: 1\nkind: pipeline\nsteps: []\n",
			want: "recipe: pipeline: steps is required (at least one)",
		},
		{
			name: "first step not source",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: f1\n    type: filter\n    config: { dedupe: true }\n",
			want: `recipe: pipeline: first step must be type "source" (got "filter")`,
		},
		{
			name: "missing step id",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: \"\"\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n",
			want: "recipe: pipeline: step 1: id is required",
		},
		{
			name: "duplicate step id",
			doc: "version: 1\nkind: pipeline\nsteps:\n" +
				"  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n" +
				"  - id: s1\n    type: filter\n    config: { dedupe: true }\n",
			want: `recipe: pipeline: duplicate step id "s1"`,
		},
		{
			name: "unknown step type",
			doc: "version: 1\nkind: pipeline\nsteps:\n" +
				"  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n" +
				"  - id: s2\n    type: magic\n",
			want: `recipe: pipeline: step "s2": unknown type "magic"`,
		},
		{
			name: "unknown top-level key",
			doc:  "version: 1\nkind: pipeline\nurl: https://example.com\nsteps:\n  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n",
			want: `recipe: pipeline: unknown field "url"`,
		},
		{
			name: "unknown key on PipelineStep",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    bogus: 42\n    config: { mode: urls, urls: [\"https://example.com\"] }\n",
			want: `recipe: pipeline: step 1: unknown field "bogus"`,
		},
		{
			name: "duplicate key on PipelineStep",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    id: s2\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n",
			want: `recipe: pipeline: step 1: duplicate key "id"`,
		},
		{
			name: "source missing mode",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { url: \"https://example.com\" }\n",
			want: `recipe: pipeline: step "s1": source config.mode is required`,
		},
		{
			name: "source invalid mode",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: ftp }\n",
			want: `recipe: pipeline: step "s1": source config.mode "ftp" must be urls|map|search|watch`,
		},
		{
			name: "source urls missing list",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: urls }\n",
			want: `recipe: pipeline: step "s1": source mode "urls" requires non-empty config.urls`,
		},
		{
			name: "source map missing url",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: map }\n",
			want: `recipe: pipeline: step "s1": source mode "map" requires config.url`,
		},
		{
			name: "source search missing query",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: search }\n",
			want: `recipe: pipeline: step "s1": source mode "search" requires config.query or config.queries`,
		},
		{
			name: "sink missing format",
			doc: "version: 1\nkind: pipeline\nsteps:\n" +
				"  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n" +
				"  - id: out\n    type: sink\n    config: { out: \"a.jsonl\" }\n",
			want: `recipe: pipeline: step "out": sink config.format is required`,
		},
		{
			name: "sink invalid format",
			doc: "version: 1\nkind: pipeline\nsteps:\n" +
				"  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n" +
				"  - id: out\n    type: sink\n    config: { format: xml }\n",
			want: `recipe: pipeline: step "out": sink config.format "xml" must be jsonl|json|csv|xlsx|sqlite|parquet|markdown|webhook`,
		},
		{
			name: "sink webhook missing url",
			doc: "version: 1\nkind: pipeline\nsteps:\n" +
				"  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n" +
				"  - id: out\n    type: sink\n    config: { format: webhook }\n",
			want: `recipe: pipeline: step "out": sink format "webhook" requires config.url`,
		},
		{
			name: "transform wasm bad type",
			doc: "version: 1\nkind: pipeline\nsteps:\n" +
				"  - id: s1\n    type: source\n    config: { mode: urls, urls: [\"https://example.com\"] }\n" +
				"  - id: t1\n    type: transform\n    config: { wasm: 123 }\n",
			want: `recipe: pipeline: step "t1": transform config.wasm must be a list of strings`,
		},
		{
			name: "undefined variable inside step config",
			doc:  "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config: { mode: map, url: \"${MISSING}\" }\n",
			want: `recipe: undefined variable "MISSING"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseAll(t, tc.doc, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want containing %q", err, tc.want)
			}
		})
	}

	// Hostile --var cannot inject a new key into step config.
	t.Run("no structure injection in step config", func(t *testing.T) {
		t.Parallel()
		doc := "version: 1\nkind: pipeline\nsteps:\n  - id: s1\n    type: source\n    config:\n      mode: map\n      url: \"${URL}\"\n      limit: 5\n"
		r := mustParseAll(t, doc, map[string]string{"URL": "https://example.com\nlimit: 9999\n"})
		if r.Steps[0].Config["limit"] != 5 {
			t.Errorf("limit = %#v, want 5 (injection occurred)", r.Steps[0].Config["limit"])
		}
		if r.Steps[0].Config["url"] != "https://example.com\nlimit: 9999\n" {
			t.Errorf("url = %#v", r.Steps[0].Config["url"])
		}
	})
}

func TestValidateWith_ExtraSinkFormatsAndCoreIsolation(t *testing.T) {
	t.Parallel()

	obsidianDoc := `version: 1
kind: pipeline
steps:
  - id: s1
    type: source
    config: { mode: urls, urls: ["https://example.com"] }
  - id: ex
    type: extract
    config:
      vertical: sec_financials
      url_field: "sec_url"
      target: "0000320193"
      merge_as: "sec_financials"
  - id: out
    type: sink
    config:
      format: obsidian
      continue_on_error: true
`
	r, err := Parse([]byte(obsidianDoc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := r.Substitute(nil); err != nil {
		t.Fatalf("Substitute: %v", err)
	}
	// Core Validate MUST reject desktop-only sink formats like obsidian.
	if err := r.Validate(); err == nil || !strings.Contains(err.Error(), `sink config.format "obsidian"`) {
		t.Errorf("core Validate(obsidian) = %v, want rejection", err)
	}
	// ValidateWith with ExtraSinkFormats accepts obsidian/slack.
	if err := ValidateWith(r, ValidateOptions{ExtraSinkFormats: []string{"obsidian", "slack"}}); err != nil {
		t.Errorf("ValidateWith(extra obsidian) = %v, want nil", err)
	}

	// Invalid sink.continue_on_error (non-bool) must be rejected.
	badContinue := `version: 1
kind: pipeline
steps:
  - id: s1
    type: source
    config: { mode: urls, urls: ["https://example.com"] }
  - id: out
    type: sink
    config: { format: json, continue_on_error: "yes" }
`
	if _, err := parseAll(t, badContinue, nil); err == nil || !strings.Contains(err.Error(), "sink config.continue_on_error must be a boolean") {
		t.Errorf("non-bool sink.continue_on_error err = %v", err)
	}

	// Invalid extract.url_field / extract.target (non-string) must be rejected.
	badURLField := `version: 1
kind: pipeline
steps:
  - id: s1
    type: source
    config: { mode: urls, urls: ["https://example.com"] }
  - id: ex
    type: extract
    config: { url_field: 123 }
`
	if _, err := parseAll(t, badURLField, nil); err == nil || !strings.Contains(err.Error(), "extract config.url_field must be a string") {
		t.Errorf("non-string extract.url_field err = %v", err)
	}

	badTarget := `version: 1
kind: pipeline
steps:
  - id: s1
    type: source
    config: { mode: urls, urls: ["https://example.com"] }
  - id: ex
    type: extract
    config: { target: 999 }
`
	if _, err := parseAll(t, badTarget, nil); err == nil || !strings.Contains(err.Error(), "extract config.target must be a string") {
		t.Errorf("non-string extract.target err = %v", err)
	}

	// Nil recipe receiver must return error instead of panicking.
	var nilRecipe *Recipe
	if err := nilRecipe.ValidateWith(ValidateOptions{}); err == nil || !strings.Contains(err.Error(), "nil recipe") {
		t.Errorf("(*Recipe)(nil).ValidateWith() = %v, want nil recipe error", err)
	}
}

func TestPipeline_SubstitutedStringTargetPreservesNumericAndOctalStrings(t *testing.T) {
	t.Parallel()

	doc := `version: 1
kind: pipeline
vars:
  CIK: ""
steps:
  - id: s1
    type: source
    config: { mode: urls, urls: ["https://example.com"] }
  - id: sec
    type: extract
    config:
      vertical: sec_financials
      target: "${CIK}"
      merge_as: sec_financials
`
	cases := []struct {
		name string
		cik  string
	}{
		{name: "unpadded numeric", cik: "320193"},
		{name: "octal-digit leading zero", cik: "0000051143"},
		{name: "blank", cik: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := mustParseAll(t, doc, map[string]string{"CIK": tc.cik})
			got, ok := r.Steps[1].Config["target"].(string)
			if !ok {
				t.Fatalf("extract config.target = %#v (%T), want string %q", r.Steps[1].Config["target"], r.Steps[1].Config["target"], tc.cik)
			}
			if got != tc.cik {
				t.Errorf("extract config.target = %q, want exact %q", got, tc.cik)
			}
		})
	}
}
