package recipe

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// StepType is the stage kind of one pipeline step.
type StepType string

const (
	StepSource    StepType = "source"
	StepFilter    StepType = "filter"
	StepExtract   StepType = "extract"
	StepTransform StepType = "transform"
	StepSink      StepType = "sink"
)

// StepTypes lists every valid pipeline step type in stage order.
var StepTypes = []StepType{StepSource, StepFilter, StepExtract, StepTransform, StepSink}

var (
	validSourceModes = []string{"urls", "map", "search", "watch"}
	validSinkFormats = []string{"jsonl", "json", "csv", "xlsx", "sqlite", "parquet", "markdown", "webhook"}
	validExtractFmts = []string{"markdown", "text", "html", "llm", "json", "raw", "tables"}
	validRenders     = []string{"auto", "static", "browser"}
	pipelineStepKeys = map[string]bool{"id": true, "type": true, "config": true}

	// pipelineStringConfigKeys lists pipeline step config keys whose substituted
	// scalar values must always decode as exact strings (preserving leading
	// zeros such as octal-digit CIKs like "0000051143", numeric IDs like
	// "320193", and empty strings "") rather than YAML-inferred int/null.
	pipelineStringConfigKeys = map[string]bool{
		"target":    true,
		"url":       true,
		"url_field": true,
		"merge_as":  true,
		"query":     true,
		"out":       true,
		"format":    true,
		"render":    true,
		"vertical":  true,
		"provider":  true,
		"model":     true,
		"schema":    true,
		"mode":      true,
		"merge":     true,
		"secret":    true,
	}
	pipelineStringListConfigKeys = map[string]bool{
		"urls":      true,
		"queries":   true,
		"include":   true,
		"exclude":   true,
		"wasm":      true,
		"providers": true,
	}
)

// PipelineSpec is the typed spec for `kind: pipeline` recipes.
type PipelineSpec struct {
	Steps []PipelineStep `yaml:"steps"`
}

// PipelineStep is one ordered stage in a `kind: pipeline` recipe.
type PipelineStep struct {
	ID     string         `yaml:"id" json:"id"`
	Type   StepType       `yaml:"type" json:"type"`
	Config map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

// validatePipelineNode checks the raw YAML structure of `steps` during Parse
// so unknown or duplicate keys on a PipelineStep fail immediately.
func validatePipelineNode(root *yaml.Node) error {
	stepsNode := findMapValue(root, "steps")
	if stepsNode == nil {
		return nil // missing steps is rejected by Validate
	}
	if stepsNode.Kind != yaml.SequenceNode {
		return fmt.Errorf("recipe: pipeline: steps must be a list at line %d", stepsNode.Line)
	}
	for i, stepNode := range stepsNode.Content {
		if stepNode.Kind != yaml.MappingNode {
			return fmt.Errorf("recipe: pipeline: step %d must be a mapping at line %d", i+1, stepNode.Line)
		}
		seen := make(map[string]bool, len(stepNode.Content)/2)
		for j := 0; j+1 < len(stepNode.Content); j += 2 {
			k := stepNode.Content[j]
			if seen[k.Value] {
				return fmt.Errorf("recipe: pipeline: step %d: duplicate key %q at line %d", i+1, k.Value, k.Line)
			}
			seen[k.Value] = true
			if !pipelineStepKeys[k.Value] {
				return fmt.Errorf("recipe: pipeline: step %d: unknown field %q", i+1, k.Value)
			}
		}
	}
	return nil
}

// decodePipelineSpec decodes `steps` from root using yaml.Decoder.KnownFields(true)
// so unknown fields on PipelineSpec or PipelineStep are strictly rejected.
// Substituted scalar nodes under known string config keys are explicitly tagged
// as !!str before re-encoding so numeric/octal strings (e.g. CIK "0000051143")
// and empty strings survive untyped map[string]any decoding verbatim.
func decodePipelineSpec(root *yaml.Node, substituted map[*yaml.Node]bool) (*PipelineSpec, error) {
	stepsNode := findMapValue(root, "steps")
	if stepsNode == nil {
		return &PipelineSpec{}, nil
	}
	preservePipelineStringScalars(stepsNode, substituted)
	wrap := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "steps"},
			stepsNode,
		},
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	if err := enc.Encode(wrap); err != nil {
		_ = enc.Close() //nolint:errcheck // encode already failed
		return nil, fmt.Errorf("recipe: pipeline: %s", yamlErr(err))
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("recipe: pipeline: %s", yamlErr(err))
	}
	var ps PipelineSpec
	dec := yaml.NewDecoder(bytes.NewReader(buf.Bytes()))
	dec.KnownFields(true)
	if err := dec.Decode(&ps); err != nil {
		return nil, fmt.Errorf("recipe: pipeline: %s", yamlErr(err))
	}
	return &ps, nil
}

func preservePipelineStringScalars(stepsNode *yaml.Node, substituted map[*yaml.Node]bool) {
	if stepsNode == nil || stepsNode.Kind != yaml.SequenceNode || len(substituted) == 0 {
		return
	}
	for _, stepNode := range stepsNode.Content {
		cfgNode := findMapValue(stepNode, "config")
		if cfgNode == nil || cfgNode.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(cfgNode.Content); i += 2 {
			k, v := cfgNode.Content[i], cfgNode.Content[i+1]
			if pipelineStringConfigKeys[k.Value] && v.Kind == yaml.ScalarNode && substituted[v] {
				v.Tag = "!!str"
				v.Style = yaml.DoubleQuotedStyle
			} else if pipelineStringListConfigKeys[k.Value] && v.Kind == yaml.SequenceNode {
				for _, item := range v.Content {
					if item.Kind == yaml.ScalarNode && substituted[item] {
						item.Tag = "!!str"
						item.Style = yaml.DoubleQuotedStyle
					}
				}
			}
		}
	}
}

func findMapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func validatePipeline(steps []PipelineStep, opts ValidateOptions) error {
	if len(steps) == 0 {
		return errors.New("recipe: pipeline: steps is required (at least one)")
	}
	if steps[0].Type != StepSource {
		return fmt.Errorf("recipe: pipeline: first step must be type %q (got %q)", StepSource, steps[0].Type)
	}
	seenIDs := make(map[string]bool, len(steps))
	for i, st := range steps {
		id := strings.TrimSpace(st.ID)
		if id == "" {
			return fmt.Errorf("recipe: pipeline: step %d: id is required", i+1)
		}
		if seenIDs[id] {
			return fmt.Errorf("recipe: pipeline: duplicate step id %q", id)
		}
		seenIDs[id] = true
		if !slices.Contains(StepTypes, st.Type) {
			return fmt.Errorf("recipe: pipeline: step %q: unknown type %q (must be %s)", id, st.Type, stepTypeList())
		}
		if err := validatePipelineStep(id, st, opts); err != nil {
			return err
		}
	}
	return nil
}

func validatePipelineStep(id string, st PipelineStep, opts ValidateOptions) error {
	cfg := st.Config
	switch st.Type {
	case StepSource:
		mode, ok := configStr(cfg, "mode")
		if !ok || strings.TrimSpace(mode) == "" {
			return fmt.Errorf("recipe: pipeline: step %q: source config.mode is required (must be %s)", id, strings.Join(validSourceModes, "|"))
		}
		if !slices.Contains(validSourceModes, mode) {
			return fmt.Errorf("recipe: pipeline: step %q: source config.mode %q must be %s", id, mode, strings.Join(validSourceModes, "|"))
		}
		switch mode {
		case "urls":
			urls, ok := configStrSlice(cfg, "urls")
			if !ok || len(urls) == 0 {
				return fmt.Errorf("recipe: pipeline: step %q: source mode \"urls\" requires non-empty config.urls", id)
			}
		case "map":
			u, ok := configStr(cfg, "url")
			if !ok || strings.TrimSpace(u) == "" {
				return fmt.Errorf("recipe: pipeline: step %q: source mode \"map\" requires config.url", id)
			}
		case "search":
			q, qok := configStr(cfg, "query")
			qs, qsok := configStrSlice(cfg, "queries")
			if (!qok || strings.TrimSpace(q) == "") && (!qsok || len(qs) == 0) {
				return fmt.Errorf("recipe: pipeline: step %q: source mode \"search\" requires config.query or config.queries", id)
			}
		case "watch":
			u, uok := configStr(cfg, "url")
			us, usok := configStrSlice(cfg, "urls")
			if (!uok || strings.TrimSpace(u) == "") && (!usok || len(us) == 0) {
				return fmt.Errorf("recipe: pipeline: step %q: source mode \"watch\" requires config.url or config.urls", id)
			}
		}
		if err := checkOptionalNonNegInt(cfg, "limit", id, "source"); err != nil {
			return err
		}

	case StepFilter:
		if err := checkOptionalStrSlice(cfg, "include", id, "filter"); err != nil {
			return err
		}
		if err := checkOptionalStrSlice(cfg, "exclude", id, "filter"); err != nil {
			return err
		}
		if err := checkOptionalBool(cfg, "dedupe", id, "filter"); err != nil {
			return err
		}
		if err := checkOptionalNonNegInt(cfg, "max_items", id, "filter"); err != nil {
			return err
		}

	case StepExtract:
		if raw, exists := cfg["format"]; exists && raw != nil {
			f, ok := raw.(string)
			if !ok || (f != "" && !slices.Contains(validExtractFmts, f)) {
				return fmt.Errorf("recipe: pipeline: step %q: extract config.format %q must be %s", id, fmt.Sprint(raw), strings.Join(validExtractFmts, "|"))
			}
		}
		if raw, exists := cfg["render"]; exists && raw != nil {
			rn, ok := raw.(string)
			if !ok || (rn != "" && !slices.Contains(validRenders, rn)) {
				return fmt.Errorf("recipe: pipeline: step %q: extract config.render %q must be %s", id, fmt.Sprint(raw), strings.Join(validRenders, "|"))
			}
		}
		if err := checkOptionalNonNegInt(cfg, "chunk_tokens", id, "extract"); err != nil {
			return err
		}
		if err := checkOptionalNonNegInt(cfg, "chunk_overlap", id, "extract"); err != nil {
			return err
		}
		if err := checkOptionalStrSlice(cfg, "include", id, "extract"); err != nil {
			return err
		}
		if err := checkOptionalStrSlice(cfg, "exclude", id, "extract"); err != nil {
			return err
		}
		if raw, exists := cfg["merge_as"]; exists && raw != nil {
			if _, ok := raw.(string); !ok {
				return fmt.Errorf("recipe: pipeline: step %q: extract config.merge_as must be a string", id)
			}
		}
		if raw, exists := cfg["url_field"]; exists && raw != nil {
			if _, ok := raw.(string); !ok {
				return fmt.Errorf("recipe: pipeline: step %q: extract config.url_field must be a string", id)
			}
		}
		if raw, exists := cfg["target"]; exists && raw != nil {
			if _, ok := raw.(string); !ok {
				return fmt.Errorf("recipe: pipeline: step %q: extract config.target must be a string", id)
			}
		}
		if err := checkOptionalBool(cfg, "continue_on_error", id, "extract"); err != nil {
			return err
		}

	case StepTransform:
		if err := checkOptionalStrSlice(cfg, "wasm", id, "transform"); err != nil {
			return err
		}

	case StepSink:
		allowed := validSinkFormats
		if len(opts.ExtraSinkFormats) > 0 {
			allowed = make([]string, 0, len(validSinkFormats)+len(opts.ExtraSinkFormats))
			allowed = append(allowed, validSinkFormats...)
			for _, extra := range opts.ExtraSinkFormats {
				if extra != "" && !slices.Contains(allowed, extra) {
					allowed = append(allowed, extra)
				}
			}
		}
		format, ok := configStr(cfg, "format")
		if !ok || strings.TrimSpace(format) == "" {
			return fmt.Errorf("recipe: pipeline: step %q: sink config.format is required (must be %s)", id, strings.Join(allowed, "|"))
		}
		if !slices.Contains(allowed, format) {
			return fmt.Errorf("recipe: pipeline: step %q: sink config.format %q must be %s", id, format, strings.Join(allowed, "|"))
		}
		if format == "webhook" {
			u, uok := configStr(cfg, "url")
			out, ook := configStr(cfg, "out")
			if (!uok || strings.TrimSpace(u) == "") && (!ook || strings.TrimSpace(out) == "") {
				return fmt.Errorf("recipe: pipeline: step %q: sink format \"webhook\" requires config.url", id)
			}
		}
		if err := checkOptionalBool(cfg, "continue_on_error", id, "sink"); err != nil {
			return err
		}
	}
	return nil
}

func stepTypeList() string {
	names := make([]string, len(StepTypes))
	for i, t := range StepTypes {
		names[i] = string(t)
	}
	return strings.Join(names, "|")
}

func configStr(cfg map[string]any, key string) (string, bool) {
	if cfg == nil {
		return "", false
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func configStrSlice(cfg map[string]any, key string) ([]string, bool) {
	if cfg == nil {
		return nil, false
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return nil, false
	}
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, str)
		}
		return out, true
	default:
		return nil, false
	}
}

func checkOptionalStrSlice(cfg map[string]any, key, stepID, stage string) error {
	if cfg == nil {
		return nil
	}
	raw, exists := cfg[key]
	if !exists || raw == nil {
		return nil
	}
	if _, ok := configStrSlice(cfg, key); !ok {
		return fmt.Errorf("recipe: pipeline: step %q: %s config.%s must be a list of strings", stepID, stage, key)
	}
	return nil
}

func checkOptionalBool(cfg map[string]any, key, stepID, stage string) error {
	if cfg == nil {
		return nil
	}
	raw, exists := cfg[key]
	if !exists || raw == nil {
		return nil
	}
	if _, ok := raw.(bool); !ok {
		return fmt.Errorf("recipe: pipeline: step %q: %s config.%s must be a boolean", stepID, stage, key)
	}
	return nil
}

func checkOptionalNonNegInt(cfg map[string]any, key, stepID, stage string) error {
	if cfg == nil {
		return nil
	}
	raw, exists := cfg[key]
	if !exists || raw == nil {
		return nil
	}
	switch n := raw.(type) {
	case int:
		if n < 0 {
			return fmt.Errorf("recipe: pipeline: step %q: %s config.%s must be >= 0", stepID, stage, key)
		}
	case int64:
		if n < 0 {
			return fmt.Errorf("recipe: pipeline: step %q: %s config.%s must be >= 0", stepID, stage, key)
		}
	case uint64:
		// always >= 0
	default:
		return fmt.Errorf("recipe: pipeline: step %q: %s config.%s must be an integer", stepID, stage, key)
	}
	return nil
}

// Marshal serializes a Recipe to clean 2-space-indented YAML that round-trips
// losslessly through Parse → Substitute → Validate.
func Marshal(r *Recipe) ([]byte, error) {
	if r == nil {
		return nil, errors.New("recipe: nil recipe")
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(r); err != nil {
		_ = enc.Close() //nolint:errcheck // encode already failed
		return nil, fmt.Errorf("recipe: marshal: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("recipe: marshal: %w", err)
	}
	return buf.Bytes(), nil
}

// MarshalYAML implements yaml.Marshaler so yaml.Marshal(r) and recipe.Marshal(r)
// both emit a clean, flat, deterministic version-1 recipe document.
func (r *Recipe) MarshalYAML() (any, error) {
	if r == nil {
		return nil, errors.New("recipe: nil recipe")
	}
	ver := r.Version
	if ver == 0 {
		ver = Version
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	addKV := func(k string, v *yaml.Node) {
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k},
			v,
		)
	}
	encodeVal := func(v any) (*yaml.Node, error) {
		var n yaml.Node
		if err := n.Encode(v); err != nil {
			return nil, err
		}
		return &n, nil
	}

	verNode, err := encodeVal(ver)
	if err != nil {
		return nil, err
	}
	addKV("version", verNode)
	addKV("kind", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: string(r.Kind)})
	if r.Name != "" {
		addKV("name", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name})
	}
	if r.Description != "" {
		addKV("description", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Description})
	}
	if len(r.Vars) > 0 {
		varsNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		keys := make([]string, 0, len(r.Vars))
		for k := range r.Vars {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			varsNode.Content = append(varsNode.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Vars[k]},
			)
		}
		addKV("vars", varsNode)
	}

	switch r.Kind {
	case KindPipeline:
		steps := r.Steps
		if len(steps) == 0 && r.Pipeline != nil {
			steps = r.Pipeline.Steps
		}
		stepsNode, err := encodeVal(steps)
		if err != nil {
			return nil, err
		}
		addKV("steps", stepsNode)
	default:
		var spec any
		switch r.Kind {
		case KindScrape:
			spec = r.Scrape
		case KindCrawl:
			spec = r.Crawl
		case KindBatch:
			spec = r.Batch
		case KindWatch:
			spec = r.Watch
		case KindResearch:
			spec = r.Research
		}
		if spec != nil {
			sn, err := encodeVal(spec)
			if err != nil {
				return nil, err
			}
			if sn.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(sn.Content); i += 2 {
					if !isZeroNode(sn.Content[i+1]) {
						root.Content = append(root.Content, sn.Content[i], sn.Content[i+1])
					}
				}
			}
		}
	}
	return root, nil
}

func isZeroNode(n *yaml.Node) bool {
	if n == nil {
		return true
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Tag == "!!null" || n.Value == "" || (n.Tag == "!!bool" && n.Value == "false") || (n.Tag == "!!int" && n.Value == "0") || (n.Tag == "!!float" && n.Value == "0")
	case yaml.SequenceNode, yaml.MappingNode:
		return len(n.Content) == 0
	}
	return false
}
