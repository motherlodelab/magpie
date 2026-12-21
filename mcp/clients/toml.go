package clients

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MergeTOML sets the [section.name] table in path to kv, preserving all
// comments, top-level keys, and sibling tables. If [section.name] already
// exists, it is replaced in place; otherwise it is appended cleanly. Like
// MergeKey, writes are atomic, preserve file mode (0600 on create), keep a
// one-time <path>.magpie.bak backup of an existing file, and refuse a
// missing parent directory without creating it.
func MergeTOML(path, section, name string, kv map[string]any) error {
	if section == "" || name == "" {
		return fmt.Errorf("clients: toml section and name must be non-empty")
	}
	block, err := FormatTOMLSection(section, name, kv)
	if err != nil {
		return fmt.Errorf("clients: encode %s: %w", path, err)
	}
	blockLines := strings.Split(strings.TrimSuffix(block, "\n"), "\n")

	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("clients: read %s: %w", path, err)
	}

	var out []byte
	if raw == nil || len(bytes.TrimSpace(raw)) == 0 {
		out = []byte(block)
	} else {
		merged, merr := spliceTOMLTable(path, raw, section, name, blockLines)
		if merr != nil {
			return merr
		}
		out = merged
	}

	if raw != nil {
		if err := backupOnce(path, raw); err != nil {
			return fmt.Errorf("clients: back up %s: %w", path, err)
		}
	}
	if err := writeFileAtomic(path, out); err != nil {
		return fmt.Errorf("clients: write %s: %w", path, err)
	}
	return nil
}

// FormatTOMLSection renders a single [section.name] table with deterministic
// key ordering and properly escaped TOML values, ending with a newline.
func FormatTOMLSection(section, name string, kv map[string]any) (string, error) {
	if section == "" || name == "" {
		return "", fmt.Errorf("toml section and name must be non-empty")
	}
	keys := orderedTOMLKeys(kv)
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s.%s]\n", formatTOMLKey(section), formatTOMLKey(name))
	for _, k := range keys {
		val, err := formatTOMLValue(kv[k])
		if err != nil {
			return "", fmt.Errorf("key %q: %w", k, err)
		}
		fmt.Fprintf(&sb, "%s = %s\n", formatTOMLKey(k), val)
	}
	return sb.String(), nil
}

func orderedTOMLKeys(kv map[string]any) []string {
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		pa, pb := tomlKeyRank(a), tomlKeyRank(b)
		if pa != pb {
			return pa - pb
		}
		return strings.Compare(a, b)
	})
	return keys
}

func tomlKeyRank(k string) int {
	switch k {
	case "command":
		return 0
	case "args":
		return 1
	default:
		return 2
	}
}

func isBareTOMLKey(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func formatTOMLKey(s string) string {
	if isBareTOMLKey(s) {
		return s
	}
	return formatTOMLString(s)
}

func formatTOMLString(s string) string {
	var sb strings.Builder
	sb.Grow(len(s) + 2)
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			sb.WriteString(`\\`)
		case '"':
			sb.WriteString(`\"`)
		case '\b':
			sb.WriteString(`\b`)
		case '\t':
			sb.WriteString(`\t`)
		case '\n':
			sb.WriteString(`\n`)
		case '\f':
			sb.WriteString(`\f`)
		case '\r':
			sb.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&sb, `\u%04x`, r)
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

func formatTOMLValue(v any) (string, error) {
	switch val := v.(type) {
	case string:
		return formatTOMLString(val), nil
	case []string:
		parts := make([]string, len(val))
		for i, s := range val {
			parts[i] = formatTOMLString(s)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case []any:
		parts := make([]string, len(val))
		for i, elem := range val {
			f, err := formatTOMLValue(elem)
			if err != nil {
				return "", err
			}
			parts[i] = f
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case bool:
		return strconv.FormatBool(val), nil
	case int:
		return strconv.Itoa(val), nil
	case int64:
		return strconv.FormatInt(val, 10), nil
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return "", fmt.Errorf("non-finite float %v", val)
		}
		return strconv.FormatFloat(val, 'g', -1, 64), nil
	case json.Number:
		return val.String(), nil
	default:
		return "", fmt.Errorf("unsupported TOML value type %T", v)
	}
}

type tomlHeader struct {
	line    int
	isArray bool
	parts   []string
}

func scanTOMLHeaders(path string, lines []string) ([]tomlHeader, error) {
	var headers []tomlHeader
	delim := ""
	for i, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		if delim != "" {
			delim = advanceTOMLMultiline(line, delim)
			continue
		}
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "[") {
			isArray, parts, err := parseTOMLHeader(trimmed)
			if err != nil {
				return nil, fmt.Errorf("clients: parse %s line %d: %w", path, i+1, err)
			}
			headers = append(headers, tomlHeader{line: i, isArray: isArray, parts: parts})
			continue
		}
		delim = advanceTOMLMultiline(line, "")
	}
	if delim != "" {
		return nil, fmt.Errorf("clients: parse %s: unclosed multi-line string", path)
	}
	return headers, nil
}

func spliceTOMLTable(path string, raw []byte, section, name string, blockLines []string) ([]byte, error) {
	content := string(raw)
	hadTrailingNL := strings.HasSuffix(content, "\n")
	trimmedContent := strings.TrimSuffix(content, "\n")
	lines := strings.Split(trimmedContent, "\n")

	headers, err := scanTOMLHeaders(path, lines)
	if err != nil {
		return nil, err
	}

	want := append(strings.Split(section, "."), name)
	matchIdx := -1
	for hi, h := range headers {
		if !h.isArray && slices.Equal(h.parts, want) {
			if matchIdx >= 0 {
				return nil, fmt.Errorf("clients: parse %s: duplicate [%s.%s] table", path, section, name)
			}
			matchIdx = hi
		}
	}

	if matchIdx >= 0 {
		start := headers[matchIdx].line
		end := len(lines)
		bodyEnd := end
		if matchIdx+1 < len(headers) {
			end = headers[matchIdx+1].line
			// Keep any blank separator lines immediately before the next table
			// untouched so replacing the section stays idempotent.
			bodyEnd = end
			for bodyEnd > start+1 && strings.TrimSpace(lines[bodyEnd-1]) == "" {
				bodyEnd--
			}
		}
		outLines := make([]string, 0, len(lines)-(bodyEnd-start)+len(blockLines))
		outLines = append(outLines, lines[:start]...)
		outLines = append(outLines, blockLines...)
		outLines = append(outLines, lines[bodyEnd:]...)
		return []byte(strings.Join(outLines, "\n") + "\n"), nil
	}

	// Not present: preserve existing bytes and append with a blank separator line.
	var sb strings.Builder
	sb.WriteString(content)
	if !hadTrailingNL {
		sb.WriteByte('\n')
	}
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
		sb.WriteByte('\n')
	}
	sb.WriteString(strings.Join(blockLines, "\n"))
	sb.WriteByte('\n')
	return []byte(sb.String()), nil
}

// readTOMLCommand extracts the "command" string from [section.name] in raw.
// Returns ("", false, nil) if the table is absent.
func readTOMLCommand(path string, raw []byte, section, name string) (string, bool, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", false, nil
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	headers, err := scanTOMLHeaders(path, lines)
	if err != nil {
		return "", false, err
	}
	want := append(strings.Split(section, "."), name)
	matchIdx := -1
	for hi, h := range headers {
		if !h.isArray && slices.Equal(h.parts, want) {
			if matchIdx >= 0 {
				return "", true, fmt.Errorf("clients: parse %s: duplicate [%s.%s] table", path, section, name)
			}
			matchIdx = hi
		}
	}
	if matchIdx < 0 {
		return "", false, nil
	}
	start := headers[matchIdx].line + 1
	end := len(lines)
	if matchIdx+1 < len(headers) {
		end = headers[matchIdx+1].line
	}
	for i := start; i < end; i++ {
		line := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, rest, ok := parseTOMLKeyPrefix(line)
		if !ok || k != "command" {
			continue
		}
		rest = strings.TrimLeft(rest, " \t")
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		valStr := strings.TrimLeft(rest[1:], " \t")
		cmd, perr := parseTOMLStringValue(valStr)
		if perr != nil {
			return "", true, fmt.Errorf("clients: parse %s line %d: %w", path, i+1, perr)
		}
		if cmd == "" {
			return "", true, fmt.Errorf("clients: %s: [%s.%s] command is empty", path, section, name)
		}
		return cmd, true, nil
	}
	return "", true, fmt.Errorf("clients: %s: [%s.%s] missing command", path, section, name)
}

func parseTOMLHeader(trimmed string) (isArray bool, parts []string, err error) {
	s := trimmed
	if strings.HasPrefix(s, "[[") {
		isArray = true
		s = s[2:]
	} else {
		s = s[1:]
	}

	for {
		s = strings.TrimLeft(s, " \t")
		seg, rest, ok, perr := parseTOMLKeySegment(s)
		if perr != nil {
			return false, nil, perr
		}
		if !ok {
			return false, nil, fmt.Errorf("invalid table header %q", trimmed)
		}
		parts = append(parts, seg)
		s = strings.TrimLeft(rest, " \t")
		if strings.HasPrefix(s, ".") {
			s = s[1:]
			continue
		}
		break
	}

	closeTok := "]"
	if isArray {
		closeTok = "]]"
	}
	if !strings.HasPrefix(s, closeTok) {
		return false, nil, fmt.Errorf("unclosed table header %q", trimmed)
	}
	tail := strings.TrimLeft(s[len(closeTok):], " \t")
	if tail != "" && !strings.HasPrefix(tail, "#") {
		return false, nil, fmt.Errorf("unexpected trailing text in table header %q", trimmed)
	}
	return isArray, parts, nil
}

func parseTOMLKeyPrefix(line string) (key, rest string, ok bool) {
	seg, rem, found, err := parseTOMLKeySegment(line)
	if err != nil || !found {
		return "", "", false
	}
	return seg, rem, true
}

func parseTOMLKeySegment(s string) (key, rest string, ok bool, err error) {
	if s == "" {
		return "", "", false, nil
	}
	switch s[0] {
	case '"':
		val, rem, perr := parseTOMLBasicString(s)
		if perr != nil {
			return "", "", false, perr
		}
		return val, rem, true, nil
	case '\'':
		val, rem, perr := parseTOMLLiteralString(s)
		if perr != nil {
			return "", "", false, perr
		}
		return val, rem, true, nil
	default:
		i := 0
		for i < len(s) {
			c := s[i]
			if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
				i++
				continue
			}
			break
		}
		if i == 0 {
			return "", "", false, nil
		}
		return s[:i], s[i:], true, nil
	}
}

func parseTOMLStringValue(s string) (string, error) {
	if s == "" {
		return "", fmt.Errorf("missing string value")
	}
	var val, rem string
	var err error
	switch s[0] {
	case '"':
		val, rem, err = parseTOMLBasicString(s)
	case '\'':
		val, rem, err = parseTOMLLiteralString(s)
	default:
		return "", fmt.Errorf("expected quoted string, got %q", s)
	}
	if err != nil {
		return "", err
	}
	tail := strings.TrimLeft(rem, " \t")
	if tail != "" && !strings.HasPrefix(tail, "#") {
		return "", fmt.Errorf("unexpected trailing text %q", tail)
	}
	return val, nil
}

func parseTOMLBasicString(s string) (string, string, error) {
	if !strings.HasPrefix(s, `"`) {
		return "", "", fmt.Errorf("expected opening quote")
	}
	var sb strings.Builder
	for i := 1; i < len(s); {
		c := s[i]
		if c == '"' {
			return sb.String(), s[i+1:], nil
		}
		if c == '\\' {
			if i+1 >= len(s) {
				return "", "", fmt.Errorf("unterminated escape")
			}
			i++
			switch s[i] {
			case 'b':
				sb.WriteByte('\b')
				i++
			case 't':
				sb.WriteByte('\t')
				i++
			case 'n':
				sb.WriteByte('\n')
				i++
			case 'f':
				sb.WriteByte('\f')
				i++
			case 'r':
				sb.WriteByte('\r')
				i++
			case '"':
				sb.WriteByte('"')
				i++
			case '\\':
				sb.WriteByte('\\')
				i++
			case 'u', 'U':
				n := 4
				if s[i] == 'U' {
					n = 8
				}
				if i+1+n > len(s) {
					return "", "", fmt.Errorf("short unicode escape")
				}
				code, err := strconv.ParseUint(s[i+1:i+1+n], 16, 32)
				if err != nil || !utf8.ValidRune(rune(code)) {
					return "", "", fmt.Errorf("invalid unicode escape")
				}
				sb.WriteRune(rune(code))
				i += 1 + n
			default:
				return "", "", fmt.Errorf("unknown escape \\%c", s[i])
			}
			continue
		}
		sb.WriteByte(c)
		i++
	}
	return "", "", fmt.Errorf("unterminated string")
}

func parseTOMLLiteralString(s string) (string, string, error) {
	if !strings.HasPrefix(s, `'`) {
		return "", "", fmt.Errorf("expected opening quote")
	}
	end := strings.IndexByte(s[1:], '\'')
	if end < 0 {
		return "", "", fmt.Errorf("unterminated literal string")
	}
	return s[1 : 1+end], s[2+end:], nil
}

func advanceTOMLMultiline(line, delim string) string {
	for i := 0; i < len(line); {
		if delim != "" {
			if delim == `"""` && line[i] == '\\' && i+1 < len(line) {
				i += 2
				continue
			}
			if strings.HasPrefix(line[i:], delim) {
				i += 3
				delim = ""
				continue
			}
			i++
			continue
		}
		switch {
		case line[i] == '#':
			return ""
		case strings.HasPrefix(line[i:], `"""`):
			delim = `"""`
			i += 3
		case strings.HasPrefix(line[i:], `'''`):
			delim = `'''`
			i += 3
		case line[i] == '"':
			i++
			for i < len(line) {
				if line[i] == '\\' && i+1 < len(line) {
					i += 2
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				i++
			}
		case line[i] == '\'':
			i++
			for i < len(line) && line[i] != '\'' {
				i++
			}
			if i < len(line) {
				i++
			}
		default:
			i++
		}
	}
	return delim
}
