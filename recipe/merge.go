package recipe

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// MergeOptions describes how MergeRecord attaches an extracted value under
// MergeAs onto a pipeline's working record set.
type MergeOptions struct {
	// MergeAs is the destination key written on the matched record(s).
	MergeAs string
	// TargetURL is the URL being extracted (default URL-matched merge mode).
	TargetURL string
	// URLField is non-empty when extracting from records[RecordIdx][URLField];
	// MergeRecord attaches the value in place on records[RecordIdx].
	URLField string
	// RecordIdx is the originating record index when URLField is set.
	RecordIdx int
	// Target is a scalar target (e.g. a CIK from "${CIK}"); MergeRecord
	// attaches val directly onto every existing record (or creates one record
	// when records is empty). Blank Target is a no-op.
	Target string
}

// MergeRecord attaches val under opts.MergeAs onto records according to opts
// (url_field in-place, scalar target onto existing records, or URL-matched)
// and returns the resulting slice.
func MergeRecord(records []map[string]any, opts MergeOptions, val any) []map[string]any {
	mergeAs := strings.TrimSpace(opts.MergeAs)
	if mergeAs == "" {
		return records
	}
	if strings.TrimSpace(opts.URLField) != "" {
		if opts.RecordIdx >= 0 && opts.RecordIdx < len(records) {
			if records[opts.RecordIdx] == nil {
				records[opts.RecordIdx] = map[string]any{}
			}
			records[opts.RecordIdx][mergeAs] = val
		}
		return records
	}
	if opts.Target != "" {
		target := strings.TrimSpace(opts.Target)
		if target == "" {
			return records
		}
		if len(records) == 0 {
			return append(records, map[string]any{"url": target, mergeAs: val})
		}
		for i, rec := range records {
			if rec == nil {
				rec = map[string]any{}
				records[i] = rec
			}
			rec[mergeAs] = val
		}
		return records
	}
	for _, rec := range records {
		if u, ok := rec["url"].(string); ok && u == opts.TargetURL {
			rec[mergeAs] = val
			return records
		}
	}
	return append(records, map[string]any{"url": opts.TargetURL, mergeAs: val})
}

// RecordURLField extracts a non-empty string URL from rec at field (supporting
// dot-separated nested map paths such as "meta.website").
func RecordURLField(rec map[string]any, field string) string {
	field = strings.TrimSpace(field)
	if rec == nil || field == "" {
		return ""
	}
	if s, ok := rec[field].(string); ok {
		return strings.TrimSpace(s)
	}
	parts := strings.Split(field, ".")
	var cur any = rec
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[p]
	}
	s, _ := cur.(string)
	return strings.TrimSpace(s)
}

// SkipEmptyTarget checks whether an extract step config specifies a `target`
// key. When `target` is present and blank after `${VAR}` substitution, skip is
// true so callers skip the step cleanly without falling back to state URLs.
func SkipEmptyTarget(cfg map[string]any) (target string, hasTarget bool, skip bool) {
	if cfg == nil {
		return "", false, false
	}
	raw, exists := cfg["target"]
	if !exists {
		return "", false, false
	}
	if raw == nil {
		return "", true, true
	}
	s, ok := raw.(string)
	if !ok {
		return "", true, true
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "", true, true
	}
	return trimmed, true, false
}

// FormatDossierMarkdown renders records as a deterministic, human-readable
// Markdown dossier with per-record headings, top-level scalar metadata, and
// section headings for nested maps and slices.
func FormatDossierMarkdown(records []map[string]any) string {
	if len(records) == 0 {
		return ""
	}
	var b strings.Builder
	for i, rec := range records {
		if i > 0 {
			b.WriteString("\n---\n\n")
		}
		title, _ := rec["title"].(string)
		urlStr, _ := rec["url"].(string)
		urlStr = strings.TrimSpace(urlStr)
		heading := strings.TrimSpace(title)
		if heading == "" {
			heading = urlStr
		}
		if heading == "" {
			heading = fmt.Sprintf("Record %d", i+1)
		}
		fmt.Fprintf(&b, "# %s\n", heading)
		if urlStr != "" && urlStr != heading {
			fmt.Fprintf(&b, "\n- **URL**: %s\n", urlStr)
		}

		keys := sortedMapKeys(rec)
		var scalars []string
		var sections []string
		for _, k := range keys {
			if k == "title" || k == "url" {
				continue
			}
			v := rec[k]
			if v == nil {
				continue
			}
			if isNestedValue(v) {
				sections = append(sections, k)
			} else {
				scalars = append(scalars, k)
			}
		}
		if len(scalars) > 0 {
			if urlStr == "" || urlStr == heading {
				b.WriteByte('\n')
			}
			for _, k := range scalars {
				fmt.Fprintf(&b, "- **%s**: %s\n", k, formatScalarMD(rec[k]))
			}
		}
		for _, k := range sections {
			fmt.Fprintf(&b, "\n## %s\n\n", k)
			writeNestedMD(&b, rec[k], 0)
		}
	}
	return b.String()
}

func isNestedValue(v any) bool {
	switch v.(type) {
	case map[string]any, []any, []string, []map[string]any:
		return true
	default:
		return false
	}
}

func writeNestedMD(b *strings.Builder, v any, depth int) {
	indent := strings.Repeat("  ", depth)
	switch x := v.(type) {
	case map[string]any:
		for _, k := range sortedMapKeys(x) {
			val := x[k]
			if val == nil {
				continue
			}
			if isNestedValue(val) {
				fmt.Fprintf(b, "%s- **%s**:\n", indent, k)
				writeNestedMD(b, val, depth+1)
			} else {
				fmt.Fprintf(b, "%s- **%s**: %s\n", indent, k, formatScalarMD(val))
			}
		}
	case []string:
		for _, item := range x {
			fmt.Fprintf(b, "%s- %s\n", indent, item)
		}
	case []map[string]any:
		for _, item := range x {
			writeNestedMD(b, item, depth)
		}
	case []any:
		for _, item := range x {
			if item == nil {
				continue
			}
			if isNestedValue(item) {
				writeNestedMD(b, item, depth)
			} else {
				fmt.Fprintf(b, "%s- %s\n", indent, formatScalarMD(item))
			}
		}
	default:
		fmt.Fprintf(b, "%s- %s\n", indent, formatScalarMD(v))
	}
}

func formatScalarMD(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64, float32, int, int64, int32, uint, uint64, uint32, bool:
		return fmt.Sprintf("%v", t)
	default:
		raw, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		return string(raw)
	}
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
