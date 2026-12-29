// Package recipe parses magpie recipe files (`.magpie.yaml`): a versioned,
// flat YAML document that names one CLI command — `kind: scrape|crawl|batch|
// watch|research` — and one value per flag, so a run can live in a file and
// be replayed with `magpie run`. Pure: no I/O and no magpie imports. The cli
// reads the file, resolves relative paths and maps the typed spec onto its
// own options (cli/run.go); nothing downstream is re-mapped.
//
// Shape (version 1): the common keys `version`, `kind`, `name`,
// `description`, `vars` sit beside the kind's keys, each named after its
// CLI flag in snake_case (`max_pages` is `--max-pages`). A key the kind
// does not own is an error, not a silent ignore.
//
// Values may reference variables — `${NAME}` or `${NAME:-default}` — on
// scalar nodes only, resolved after parsing and before the typed decode,
// so a variable can never add keys to the document (structure is already
// fixed). Overrides come from `--var NAME=value`; the `vars` block declares
// defaults, which are literal.
package recipe

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Version is the only recipe format this binary reads.
const Version = 1

// Kind is the CLI command a recipe maps onto.
type Kind string

const (
	KindScrape   Kind = "scrape"
	KindCrawl    Kind = "crawl"
	KindBatch    Kind = "batch"
	KindWatch    Kind = "watch"
	KindResearch Kind = "research"
	KindPipeline Kind = "pipeline"
)

// Kinds lists every kind, in the order error messages name them.
var Kinds = []Kind{KindScrape, KindCrawl, KindBatch, KindWatch, KindResearch, KindPipeline}

// commonKeys are shared by every kind, beside the kind's own keys.
var commonKeys = map[string]bool{"version": true, "kind": true, "name": true, "description": true, "vars": true}

// literalKeys are never substituted — they fix the document's shape, and
// a default is a value, not a template.
var literalKeys = map[string]bool{"version": true, "kind": true, "vars": true}

// Recipe is one parsed recipe file. Parse → Substitute → Validate is the
// chain; Substitute performs the typed decode (it follows substitution),
// so exactly one spec pointer is set once it has run.
type Recipe struct {
	Version     int
	Kind        Kind
	Name        string
	Description string
	Vars        map[string]string // the declared defaults, literal

	Scrape   *ScrapeSpec
	Crawl    *CrawlSpec
	Batch    *BatchSpec
	Watch    *WatchSpec
	Research *ResearchSpec
	Pipeline *PipelineSpec

	Steps []PipelineStep `yaml:"steps,omitempty"`

	root     *yaml.Node // the document mapping; kind keys decode after substitution
	resolved map[string]string
}

// Parse decodes data and refuses, before anything else runs: a document
// that is not a mapping, a missing or unsupported version, a missing or
// unknown kind, a duplicate key, and any key the kind does not own.
func Parse(data []byte) (*Recipe, error) {
	var doc yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("recipe: empty recipe")
		}
		return nil, fmt.Errorf("recipe: %s", yamlErr(err))
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		line := doc.Line
		if line == 0 {
			line = 1
		}
		return nil, fmt.Errorf("recipe: expected a mapping at line %d", line)
	}
	root := doc.Content[0]
	var version, kind, vars *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if !commonKeys[k.Value] {
			continue
		}
		switch k.Value {
		case "version":
			version = v
		case "kind":
			kind = v
		case "vars":
			vars = v
		}
	}
	r := &Recipe{root: root}
	if version == nil {
		return nil, fmt.Errorf("recipe: version is required (this binary supports %d)", Version)
	}
	if err := version.Decode(&r.Version); err != nil {
		return nil, fmt.Errorf("recipe: version: %s", yamlErr(err))
	}
	if r.Version != Version {
		return nil, fmt.Errorf("recipe: unsupported version %d (this binary supports %d)", r.Version, Version)
	}
	if kind == nil {
		return nil, errors.New("recipe: kind is required (one of " + kindList() + ")")
	}
	if err := kind.Decode(&r.Kind); err != nil {
		return nil, fmt.Errorf("recipe: kind: %s", yamlErr(err))
	}
	if specType(r.Kind) == nil {
		return nil, fmt.Errorf("recipe: kind must be one of %s (got %q)", kindList(), r.Kind)
	}
	if vars != nil {
		if err := vars.Decode(&r.Vars); err != nil {
			return nil, fmt.Errorf("recipe: vars: %s", yamlErr(err))
		}
	}
	keys, err := SpecKeys(r.Kind)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(root.Content)/2)
	for i := 0; i+1 < len(root.Content); i += 2 {
		k := root.Content[i]
		if seen[k.Value] {
			return nil, fmt.Errorf("recipe: duplicate key %q at line %d", k.Value, k.Line)
		}
		seen[k.Value] = true
		if commonKeys[k.Value] || slices.Contains(keys, k.Value) {
			continue
		}
		return nil, fmt.Errorf("recipe: %s: unknown field %q", r.Kind, k.Value)
	}
	if r.Kind == KindPipeline {
		if err := validatePipelineNode(root); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// SpecKeys lists a kind's recipe keys — the yaml tags of its spec struct —
// in declaration order. Parse refuses any other key; the cli's parity test
// walks the same list to hold every flag to a key or a documented exclusion.
func SpecKeys(kind Kind) ([]string, error) {
	t := specType(kind)
	if t == nil {
		return nil, fmt.Errorf("recipe: unknown kind %q", kind)
	}
	keys := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		tag := t.Field(i).Tag.Get("yaml")
		if name, _, ok := strings.Cut(tag, ","); ok {
			tag = name
		}
		keys = append(keys, tag)
	}
	return keys, nil
}

func specType(kind Kind) reflect.Type {
	switch kind {
	case KindScrape:
		return reflect.TypeOf(ScrapeSpec{})
	case KindCrawl:
		return reflect.TypeOf(CrawlSpec{})
	case KindBatch:
		return reflect.TypeOf(BatchSpec{})
	case KindWatch:
		return reflect.TypeOf(WatchSpec{})
	case KindResearch:
		return reflect.TypeOf(ResearchSpec{})
	case KindPipeline:
		return reflect.TypeOf(PipelineSpec{})
	}
	return nil
}

func newSpec(kind Kind) any {
	switch kind {
	case KindScrape:
		return &ScrapeSpec{}
	case KindCrawl:
		return &CrawlSpec{}
	case KindBatch:
		return &BatchSpec{}
	case KindWatch:
		return &WatchSpec{}
	case KindResearch:
		return &ResearchSpec{}
	case KindPipeline:
		return &PipelineSpec{}
	}
	return nil
}

func kindList() string {
	names := make([]string, len(Kinds))
	for i, k := range Kinds {
		names[i] = string(k)
	}
	return strings.Join(names, "|")
}

// yamlErr renders a decode error as one line: the first `line N: …` entry
// of a *yaml.TypeError, else the error's text without the "yaml: " prefix.
func yamlErr(err error) string {
	var te *yaml.TypeError
	if errors.As(err, &te) && len(te.Errors) > 0 {
		return te.Errors[0]
	}
	return strings.TrimPrefix(err.Error(), "yaml: ")
}
