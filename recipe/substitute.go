package recipe

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// varRef matches one variable reference: `${NAME}` or `${NAME:-default}`.
// The default cannot contain `$` or `}` (no nesting) — any other `${` is a
// malformed reference the error names.
// ponytail: no escaping; a literal "${" in a value is unreachable in v1.
var varRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}$]*))?\}`)

// Substitute resolves every reference in the recipe's scalar values —
// name, description and the kind's keys; version, kind and the vars
// defaults are literal — against vars (the --var overrides) over the
// declared defaults and each reference's own `:-` default, then decodes
// the kind's keys into the typed spec. An undefined name and an override
// the recipe neither references nor declares are both errors: a typo in
// either direction is caught before anything runs.
func (r *Recipe) Substitute(vars map[string]string) error {
	if r.root == nil {
		return errors.New("recipe: parse before substitute")
	}
	var scalars []*yaml.Node
	for i := 0; i+1 < len(r.root.Content); i += 2 {
		if literalKeys[r.root.Content[i].Value] {
			continue
		}
		collectScalars(r.root.Content[i+1], &scalars) // keys are never substituted
	}
	resolved := map[string]string{}
	used := map[string]bool{}
	for _, n := range scalars {
		if ref, ok := malformedRef(n.Value); ok {
			return fmt.Errorf("recipe: malformed variable reference %q at line %d", ref, n.Line)
		}
		for _, m := range varRef.FindAllStringSubmatch(n.Value, -1) {
			used[m[1]] = true
			if _, seen := resolved[m[1]]; seen {
				continue
			}
			v, ok := lookup(vars, r.Vars, m[1])
			if !ok {
				if !strings.Contains(m[0], ":-") {
					return fmt.Errorf("recipe: undefined variable %q (pass --var %s=… or declare vars.%s)", m[1], m[1], m[1])
				}
				v = m[2]
			}
			resolved[m[1]] = v
		}
	}
	for name, v := range vars {
		if _, declared := r.Vars[name]; !used[name] && !declared {
			return fmt.Errorf("recipe: --var %s is not used by this recipe", name)
		}
		resolved[name] = v
	}
	for name, v := range r.Vars {
		if _, ok := resolved[name]; !ok {
			resolved[name] = v // a declared default nothing referenced or overrode
		}
	}
	r.resolved = resolved

	substituted := make(map[*yaml.Node]bool, len(scalars))
	for _, n := range scalars {
		n.Value = varRef.ReplaceAllStringFunc(n.Value, func(m string) string {
			sub := varRef.FindStringSubmatch(m)
			if v, ok := lookup(vars, r.Vars, sub[1]); ok {
				return v
			}
			return sub[2]
		})
		// The scalar is re-resolved on decode as if written plain: "${N}"
		// becomes an int when the field is one, whatever the quoting.
		n.Tag, n.Style = "", 0
		substituted[n] = true
	}
	for i := 0; i+1 < len(r.root.Content); i += 2 {
		switch k, v := r.root.Content[i], r.root.Content[i+1]; k.Value {
		case "name":
			if err := v.Decode(&r.Name); err != nil {
				return fmt.Errorf("recipe: name: %s", yamlErr(err))
			}
		case "description":
			if err := v.Decode(&r.Description); err != nil {
				return fmt.Errorf("recipe: description: %s", yamlErr(err))
			}
		}
	}
	if r.Kind == KindPipeline {
		ps, err := decodePipelineSpec(r.root, substituted)
		if err != nil {
			return err
		}
		r.Pipeline = ps
		r.Steps = ps.Steps
		return nil
	}
	spec := newSpec(r.Kind)
	if err := r.root.Decode(spec); err != nil {
		return fmt.Errorf("recipe: %s: %s", r.Kind, yamlErr(err))
	}
	switch s := spec.(type) {
	case *ScrapeSpec:
		r.Scrape = s
	case *CrawlSpec:
		r.Crawl = s
	case *BatchSpec:
		r.Batch = s
	case *WatchSpec:
		r.Watch = s
	case *ResearchSpec:
		r.Research = s
	}
	return nil
}

// ResolvedVars is every variable the recipe references or declares, with
// its effective value — the dry-run's `vars` object. Never nil.
func (r *Recipe) ResolvedVars() map[string]string {
	out := make(map[string]string, len(r.resolved))
	maps.Copy(out, r.resolved)
	return out
}

// collectScalars gathers every scalar node under n that mentions a
// variable. Mapping keys are skipped: a key is structure, not a value.
func collectScalars(n *yaml.Node, out *[]*yaml.Node) {
	switch n.Kind {
	case yaml.ScalarNode:
		if strings.Contains(n.Value, "${") {
			*out = append(*out, n)
		}
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			collectScalars(n.Content[i], out)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			collectScalars(c, out)
		}
	}
}

// lookup is the override-then-default order; a nil map reads as empty.
func lookup(overrides, declared map[string]string, name string) (string, bool) {
	if v, ok := overrides[name]; ok {
		return v, true
	}
	v, ok := declared[name]
	return v, ok
}

// malformedRef finds the first `${` in value that does not open a valid
// reference and returns it through the first `}` (or the value's end).
func malformedRef(value string) (string, bool) {
	valid := map[int]bool{}
	for _, m := range varRef.FindAllStringSubmatchIndex(value, -1) {
		valid[m[0]] = true
	}
	for i := 0; i < len(value); {
		j := strings.Index(value[i:], "${")
		if j < 0 {
			return "", false
		}
		i += j
		if !valid[i] {
			ref := value[i:]
			if j := strings.Index(ref, "}"); j >= 0 {
				ref = ref[:j+1]
			}
			return ref, true
		}
		i += 2
	}
	return "", false
}
