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
	header, err := formatTOMLHeaderParts(section, name)
	if err != nil {
		return "", err
	}
	keys := orderedTOMLKeys(kv)
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s]\n", header)
	for _, k := range keys {
		val, err := formatTOMLValue(kv[k])
		if err != nil {
			return "", fmt.Errorf("key %q: %w", k, err)
		}
		fmt.Fprintf(&sb, "%s = %s\n", formatTOMLKey(k), val)
	}
	return sb.String(), nil
}

func formatTOMLHeaderParts(section, name string) (string, error) {
	segs := strings.Split(section, ".")
	parts := make([]string, 0, len(segs)+1)
	for _, seg := range segs {
		if seg == "" {
			return "", fmt.Errorf("empty segment in toml section %q", section)
		}
		parts = append(parts, formatTOMLKey(seg))
	}
	parts = append(parts, formatTOMLKey(name))
	return strings.Join(parts, "."), nil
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
	case "command", "url":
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
		s := val.String()
		if s == "" || strings.ContainsAny(s, " \t\r\n_xXpP") {
			return "", fmt.Errorf("invalid json.Number %q", s)
		}
		if _, err := strconv.ParseInt(s, 10, 64); err == nil {
			return s, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("invalid json.Number %q", s)
		}
		return s, nil
	case map[string]any:
		if len(val) == 0 {
			return "{}", nil
		}
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			f, err := formatTOMLValue(val[k])
			if err != nil {
				return "", fmt.Errorf("inline table key %q: %w", k, err)
			}
			parts[i] = formatTOMLKey(k) + " = " + f
		}
		return "{ " + strings.Join(parts, ", ") + " }", nil
	default:
		return "", fmt.Errorf("unsupported TOML value type %T", v)
	}
}

type tomlHeader struct {
	line    int
	isArray bool
	parts   []string
}

func detectTOMLLineEnding(raw []byte) string {
	if bytes.Contains(raw, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func splitTOMLLines(content string) (lines []string, hadTrailingNL bool) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	hadTrailingNL = strings.HasSuffix(norm, "\n")
	trimmed := strings.TrimSuffix(norm, "\n")
	return strings.Split(trimmed, "\n"), hadTrailingNL
}

func scanTOMLHeaders(path string, lines []string) ([]tomlHeader, error) {
	var headers []tomlHeader
	delim := ""
	bracketDepth := 0
	for i, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		if delim != "" {
			delim, bracketDepth = advanceTOMLState(line, delim, bracketDepth)
			continue
		}
		trimmed := strings.TrimLeft(line, " \t")
		if bracketDepth == 0 && strings.HasPrefix(trimmed, "[") {
			isArray, parts, err := parseTOMLHeader(trimmed)
			if err != nil {
				return nil, fmt.Errorf("clients: parse %s line %d: %w", path, i+1, err)
			}
			headers = append(headers, tomlHeader{line: i, isArray: isArray, parts: parts})
			continue
		}
		delim, bracketDepth = advanceTOMLState(line, "", bracketDepth)
	}
	if delim != "" {
		return nil, fmt.Errorf("clients: parse %s: unclosed multi-line string", path)
	}
	if bracketDepth != 0 {
		return nil, fmt.Errorf("clients: parse %s: unclosed array", path)
	}
	return headers, nil
}

func checkTOMLConflicts(path string, lines []string, headers []tomlHeader, want []string) error {
	for _, h := range headers {
		if h.isArray && slices.Equal(h.parts, want) {
			return fmt.Errorf("clients: %s: conflicting [[%s]] array-of-tables definition", path, strings.Join(want, "."))
		}
	}

	headerByLine := make(map[int][]string, len(headers))
	for _, h := range headers {
		headerByLine[h.line] = h.parts
	}

	var currentTable []string
	delim := ""
	bracketDepth := 0
	for i, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		if delim != "" {
			delim, bracketDepth = advanceTOMLState(line, delim, bracketDepth)
			continue
		}
		if parts, isHeader := headerByLine[i]; isHeader {
			currentTable = parts
			continue
		}
		if bracketDepth == 0 && !slices.Equal(currentTable, want) {
			trimmed := strings.TrimLeft(line, " \t")
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				if keyParts, ok := parseTOMLDottedKeyAssignment(trimmed); ok {
					full := make([]string, 0, len(currentTable)+len(keyParts))
					full = append(full, currentTable...)
					full = append(full, keyParts...)
					if pathsConflict(full, want) {
						return fmt.Errorf("clients: %s line %d: conflicting definition %q for [%s]", path, i+1, strings.Join(full, "."), strings.Join(want, "."))
					}
				}
			}
		}
		delim, bracketDepth = advanceTOMLState(line, "", bracketDepth)
	}
	return nil
}

func pathsConflict(full, want []string) bool {
	if slices.Equal(full, want) {
		return true
	}
	if len(full) > len(want) && slices.Equal(full[:len(want)], want) {
		return true
	}
	if len(full) < len(want) && slices.Equal(want[:len(full)], full) {
		return true
	}
	return false
}

func parseTOMLDottedKeyAssignment(trimmed string) ([]string, bool) {
	s := trimmed
	var parts []string
	for {
		s = strings.TrimLeft(s, " \t")
		seg, rest, ok, err := parseTOMLKeySegment(s)
		if err != nil || !ok {
			return nil, false
		}
		parts = append(parts, seg)
		s = strings.TrimLeft(rest, " \t")
		if strings.HasPrefix(s, ".") {
			s = s[1:]
			continue
		}
		if strings.HasPrefix(s, "=") {
			return parts, true
		}
		return nil, false
	}
}

func spliceTOMLTable(path string, raw []byte, section, name string, blockLines []string) ([]byte, error) {
	eol := detectTOMLLineEnding(raw)
	lines, _ := splitTOMLLines(string(raw))

	headers, err := scanTOMLHeaders(path, lines)
	if err != nil {
		return nil, err
	}

	want := append(strings.Split(section, "."), name)
	if err := checkTOMLConflicts(path, lines, headers, want); err != nil {
		return nil, err
	}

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
		bodyEnd := len(lines)
		if matchIdx+1 < len(headers) {
			// Keep blank separator lines and contiguous header comments
			// immediately before the next table untouched.
			bodyEnd = headers[matchIdx+1].line
			for bodyEnd > start+1 {
				t := strings.TrimSpace(lines[bodyEnd-1])
				if t == "" || strings.HasPrefix(t, "#") {
					bodyEnd--
					continue
				}
				break
			}
		}
		outLines := make([]string, 0, len(lines)-(bodyEnd-start)+len(blockLines))
		outLines = append(outLines, lines[:start]...)
		outLines = append(outLines, blockLines...)
		outLines = append(outLines, lines[bodyEnd:]...)
		return []byte(strings.Join(outLines, eol) + eol), nil
	}

	// Not present: preserve existing lines and append with a blank separator line.
	outLines := make([]string, 0, len(lines)+1+len(blockLines))
	outLines = append(outLines, lines...)
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
		outLines = append(outLines, "")
	}
	outLines = append(outLines, blockLines...)
	return []byte(strings.Join(outLines, eol) + eol), nil
}

// readTOMLCommand extracts the "command" string from [section.name] in raw.
// Returns ("", false, nil) if the table is absent.
func readTOMLCommand(path string, raw []byte, section, name string) (string, bool, error) {
	val, configured, found, err := readTOMLStringKey(path, raw, section, name, "command")
	if err != nil {
		return "", configured, err
	}
	if !configured {
		return "", false, nil
	}
	if !found {
		return "", true, fmt.Errorf("clients: %s: [%s.%s] missing command", path, section, name)
	}
	if val == "" {
		return "", true, fmt.Errorf("clients: %s: [%s.%s] command is empty", path, section, name)
	}
	return val, true, nil
}

// readTOMLURL extracts the "url" string from [section.name] in raw.
// Returns ("", false, nil) if the table is absent, or ("", true, nil) if the
// table exists without a "url" key (e.g. a stdio entry).
func readTOMLURL(path string, raw []byte, section, name string) (string, bool, error) {
	val, configured, found, err := readTOMLStringKey(path, raw, section, name, "url")
	if err != nil {
		return "", configured, err
	}
	if !configured || !found {
		return "", configured, nil
	}
	return val, true, nil
}

func readTOMLStringKey(path string, raw []byte, section, name, key string) (val string, configured, found bool, err error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", false, false, nil
	}
	lines, _ := splitTOMLLines(string(raw))
	headers, err := scanTOMLHeaders(path, lines)
	if err != nil {
		return "", false, false, err
	}
	want := append(strings.Split(section, "."), name)
	matchIdx := -1
	for hi, h := range headers {
		if !h.isArray && slices.Equal(h.parts, want) {
			if matchIdx >= 0 {
				return "", true, false, fmt.Errorf("clients: parse %s: duplicate [%s.%s] table", path, section, name)
			}
			matchIdx = hi
		}
	}
	if matchIdx < 0 {
		return "", false, false, nil
	}
	start := headers[matchIdx].line + 1
	end := len(lines)
	if matchIdx+1 < len(headers) {
		end = headers[matchIdx+1].line
	}
	for i := start; i < end; i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, rest, ok := parseTOMLKeyPrefix(line)
		if !ok || k != key {
			continue
		}
		rest = strings.TrimLeft(rest, " \t")
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		valStr := strings.TrimLeft(rest[1:], " \t")
		if strings.HasPrefix(valStr, `"""`) || strings.HasPrefix(valStr, `'''`) {
			delim := valStr[:3]
			if d, _ := advanceTOMLState(valStr, "", 0); d != "" {
				var sb strings.Builder
				sb.WriteString(valStr)
				for i+1 < end && d != "" {
					i++
					sb.WriteByte('\n')
					sb.WriteString(lines[i])
					d, _ = advanceTOMLState(lines[i], d, 0)
				}
				if d != "" {
					return "", true, false, fmt.Errorf("clients: parse %s line %d: unterminated %s string", path, i+1, delim)
				}
				valStr = sb.String()
			}
		}
		parsed, perr := parseTOMLStringValue(valStr)
		if perr != nil {
			return "", true, false, fmt.Errorf("clients: parse %s line %d: %w", path, i+1, perr)
		}
		return parsed, true, true, nil
	}
	return "", true, false, nil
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
	switch {
	case strings.HasPrefix(s, `"""`):
		val, rem, err = parseTOMLMultilineBasicString(s)
	case strings.HasPrefix(s, `'''`):
		val, rem, err = parseTOMLMultilineLiteralString(s)
	case s[0] == '"':
		val, rem, err = parseTOMLBasicString(s)
	case s[0] == '\'':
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

func parseTOMLMultilineBasicString(s string) (string, string, error) {
	if !strings.HasPrefix(s, `"""`) {
		return "", "", fmt.Errorf("expected opening \"\"\"")
	}
	i := 3
	if i < len(s) && s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
		i += 2
	} else if i < len(s) && s[i] == '\n' {
		i++
	}
	var sb strings.Builder
	for i < len(s) {
		if strings.HasPrefix(s[i:], `"""`) {
			q := 0
			for i+q < len(s) && s[i+q] == '"' {
				q++
			}
			if q > 5 {
				return "", "", fmt.Errorf("too many consecutive quotes in multiline basic string")
			}
			for range q - 3 {
				sb.WriteByte('"')
			}
			return sb.String(), s[i+q:], nil
		}
		if s[i] == '\\' {
			if i+1 >= len(s) {
				return "", "", fmt.Errorf("unterminated escape")
			}
			// Line-ending backslash trims newline and following whitespace.
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < len(s) && (s[j] == '\n' || (s[j] == '\r' && j+1 < len(s) && s[j+1] == '\n')) {
				for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n') {
					j++
				}
				i = j
				continue
			}
			r, next, err := parseTOMLEscape(s, i+1)
			if err != nil {
				return "", "", err
			}
			sb.WriteRune(r)
			i = next
			continue
		}
		sb.WriteByte(s[i])
		i++
	}
	return "", "", fmt.Errorf("unterminated multiline basic string")
}

func parseTOMLMultilineLiteralString(s string) (string, string, error) {
	if !strings.HasPrefix(s, `'''`) {
		return "", "", fmt.Errorf("expected opening '''")
	}
	i := 3
	if i < len(s) && s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
		i += 2
	} else if i < len(s) && s[i] == '\n' {
		i++
	}
	start := i
	for i < len(s) {
		if strings.HasPrefix(s[i:], `'''`) {
			q := 0
			for i+q < len(s) && s[i+q] == '\'' {
				q++
			}
			if q > 5 {
				return "", "", fmt.Errorf("too many consecutive quotes in multiline literal string")
			}
			return s[start : i+q-3], s[i+q:], nil
		}
		i++
	}
	return "", "", fmt.Errorf("unterminated multiline literal string")
}

func parseTOMLEscape(s string, i int) (rune, int, error) {
	switch s[i] {
	case 'b':
		return '\b', i + 1, nil
	case 't':
		return '\t', i + 1, nil
	case 'n':
		return '\n', i + 1, nil
	case 'f':
		return '\f', i + 1, nil
	case 'r':
		return '\r', i + 1, nil
	case '"':
		return '"', i + 1, nil
	case '\\':
		return '\\', i + 1, nil
	case 'u', 'U':
		n := 4
		if s[i] == 'U' {
			n = 8
		}
		if i+1+n > len(s) {
			return 0, 0, fmt.Errorf("short unicode escape")
		}
		code, err := strconv.ParseUint(s[i+1:i+1+n], 16, 32)
		if err != nil || !utf8.ValidRune(rune(code)) {
			return 0, 0, fmt.Errorf("invalid unicode escape")
		}
		return rune(code), i + 1 + n, nil
	default:
		return 0, 0, fmt.Errorf("unknown escape \\%c", s[i])
	}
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
			r, next, err := parseTOMLEscape(s, i+1)
			if err != nil {
				return "", "", err
			}
			sb.WriteRune(r)
			i = next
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

func advanceTOMLState(line, delim string, bracketDepth int) (string, int) {
	for i := 0; i < len(line); {
		if delim != "" {
			if delim == `"""` && line[i] == '\\' && i+1 < len(line) {
				i += 2
				continue
			}
			if strings.HasPrefix(line[i:], delim) {
				q := 0
				ch := delim[0]
				for i+q < len(line) && line[i+q] == ch {
					q++
				}
				if q <= 5 {
					i += q
				} else {
					i += 3
				}
				delim = ""
				continue
			}
			i++
			continue
		}
		switch {
		case line[i] == '#':
			return "", bracketDepth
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
		case line[i] == '[':
			bracketDepth++
			i++
		case line[i] == ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
			i++
		default:
			i++
		}
	}
	return delim, bracketDepth
}
