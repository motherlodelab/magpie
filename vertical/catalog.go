package vertical

import (
	"fmt"
	"sort"
	"strings"
)

// CatalogMarkdown renders a deterministic, agent-readable Markdown catalog of
// every registered zero-LLM vertical extractor, including URL patterns and
// top-level schema field names. Shared by `magpie vertical list --md` and the
// MCP resource `magpie://catalog/verticals`.
func CatalogMarkdown() string {
	infos := List()
	var b strings.Builder
	fmt.Fprintf(&b, "# Magpie Vertical Extractors\n\n")
	fmt.Fprintf(&b, "%d built-in zero-LLM extractors.\n\n", len(infos))
	b.WriteString("| Name | Label | Description | Patterns |\n")
	b.WriteString("| :-- | :-- | :-- | :-- |\n")
	for _, info := range infos {
		patterns := make([]string, len(info.Patterns))
		for i, p := range info.Patterns {
			patterns[i] = "`" + strings.ReplaceAll(p, "|", "\\|") + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n",
			info.Name,
			escapeMDCell(info.Label),
			escapeMDCell(info.Desc),
			strings.Join(patterns, ", "),
		)
	}
	for _, info := range infos {
		fmt.Fprintf(&b, "\n## `%s` — %s\n\n", info.Name, info.Label)
		fmt.Fprintf(&b, "%s\n\n", info.Desc)
		if len(info.Patterns) > 0 {
			b.WriteString("**URL patterns:** ")
			for i, p := range info.Patterns {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "`%s`", p)
			}
			b.WriteString("\n\n")
		}
		if fields := SchemaFields(info.Name); len(fields) > 0 {
			b.WriteString("**Schema fields:** ")
			for i, f := range fields {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "`%s`", f)
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func escapeMDCell(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "|", "\\|")
}

// SchemaFields returns the sorted top-level JSON Schema property names for
// vertical name, or an empty slice if unknown. Shared by CatalogMarkdown and
// Desktop's Library catalog.
func SchemaFields(name string) []string {
	sch, ok := Schema(name)
	if !ok {
		return []string{}
	}
	props, ok := sch["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return []string{}
	}
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}
