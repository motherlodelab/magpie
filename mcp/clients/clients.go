// Package clients writes one MCP server entry into an agent client's config
// (JSON or TOML). It merges, never replaces: every other key, comment (in
// TOML), and sibling server survives, and JSON number literals round-trip
// verbatim. Existing files are backed up once as <path>.magpie.bak and
// replaced atomically; missing parent directories are never created.
package clients

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ErrJSONC is returned when a JSON config file fails to parse and contains
// JSONC comments (// or /* ... */). Callers should surface the failure and
// leave the user's file untouched.
var ErrJSONC = errors.New("clients: JSONC comments are not supported")

// Format identifies a client config file's serialization format.
type Format string

const (
	FormatJSON Format = "json"
	FormatTOML Format = "toml"
)

// Dirs is the path-resolution input. Pure seam: tests inject temp dirs
// instead of faking GOOS; UserDirs reads the real environment.
type Dirs struct{ CWD, Home, ConfigDir string }

// Spec describes one supported MCP client's config location and entry shape.
type Spec struct {
	ID            string
	Format        Format
	RootKey       string
	ProjectScoped bool

	legacyRootKey string
	pathFn        func(Dirs) string
	stdioEntry    func(exe string) any
	extractExe    func(entry any) (string, bool)
}

// Path resolves the client's config path against d.
func (s Spec) Path(d Dirs) string {
	if s.pathFn == nil {
		return ""
	}
	return s.pathFn(d)
}

// StdioEntry builds the CLI stdio MCP entry value for exe in this client's
// native schema.
func (s Spec) StdioEntry(exe string) any {
	if s.stdioEntry == nil {
		return standardStdioEntry(exe)
	}
	return s.stdioEntry(exe)
}

type stdEntry struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type vscodeEntry struct {
	Type    string   `json:"type"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type zedCommand struct {
	Path string   `json:"path"`
	Args []string `json:"args"`
}

type zedEntry struct {
	Command zedCommand `json:"command"`
}

type opencodeEntry struct {
	Type    string   `json:"type"`
	Command []string `json:"command"`
}

func standardStdioEntry(exe string) any {
	return stdEntry{Command: exe, Args: []string{"serve"}}
}

func extractCommandString(entry any) (string, bool) {
	m, ok := entry.(map[string]any)
	if !ok {
		return "", false
	}
	cmd, ok := m["command"].(string)
	if !ok || cmd == "" {
		return "", false
	}
	return cmd, true
}

func extractZedCommand(entry any) (string, bool) {
	m, ok := entry.(map[string]any)
	if !ok {
		return "", false
	}
	cmdObj, ok := m["command"].(map[string]any)
	if !ok {
		return "", false
	}
	p, ok := cmdObj["path"].(string)
	if !ok || p == "" {
		return "", false
	}
	return p, true
}

func extractOpenCodeCommand(entry any) (string, bool) {
	m, ok := entry.(map[string]any)
	if !ok {
		return "", false
	}
	arr, ok := m["command"].([]any)
	if !ok || len(arr) == 0 {
		return "", false
	}
	cmd, ok := arr[0].(string)
	if !ok || cmd == "" {
		return "", false
	}
	return cmd, true
}

var registry = []Spec{
	{
		ID:            "claude-code",
		Format:        FormatJSON,
		RootKey:       "mcpServers",
		ProjectScoped: true,
		pathFn:        func(d Dirs) string { return filepath.Join(d.CWD, ".mcp.json") },
		stdioEntry:    standardStdioEntry,
		extractExe:    extractCommandString,
	},
	{
		ID:         "claude-desktop",
		Format:     FormatJSON,
		RootKey:    "mcpServers",
		pathFn:     func(d Dirs) string { return filepath.Join(d.ConfigDir, "Claude", "claude_desktop_config.json") },
		stdioEntry: standardStdioEntry,
		extractExe: extractCommandString,
	},
	{
		ID:         "cursor",
		Format:     FormatJSON,
		RootKey:    "mcpServers",
		pathFn:     func(d Dirs) string { return filepath.Join(d.Home, ".cursor", "mcp.json") },
		stdioEntry: standardStdioEntry,
		extractExe: extractCommandString,
	},
	{
		ID:         "windsurf",
		Format:     FormatJSON,
		RootKey:    "mcpServers",
		pathFn:     func(d Dirs) string { return filepath.Join(d.Home, ".codeium", "windsurf", "mcp_config.json") },
		stdioEntry: standardStdioEntry,
		extractExe: extractCommandString,
	},
	{
		ID:            "vscode",
		Format:        FormatJSON,
		RootKey:       "servers",
		ProjectScoped: true,
		pathFn:        func(d Dirs) string { return filepath.Join(d.CWD, ".vscode", "mcp.json") },
		stdioEntry: func(exe string) any {
			return vscodeEntry{Type: "stdio", Command: exe, Args: []string{"serve"}}
		},
		extractExe: extractCommandString,
	},
	{
		ID:      "zed",
		Format:  FormatJSON,
		RootKey: "context_servers",
		pathFn:  func(d Dirs) string { return filepath.Join(xdgConfigDir(d), "zed", "settings.json") },
		stdioEntry: func(exe string) any {
			return zedEntry{Command: zedCommand{Path: exe, Args: []string{"serve"}}}
		},
		extractExe: extractZedCommand,
	},
	{
		ID:      "cline",
		Format:  FormatJSON,
		RootKey: "mcpServers",
		pathFn: func(d Dirs) string {
			return filepath.Join(d.ConfigDir, "Code", "User", "globalStorage", "saoudrizwan.claude-dev", "settings", "cline_mcp_settings.json")
		},
		stdioEntry: standardStdioEntry,
		extractExe: extractCommandString,
	},
	{
		ID:            "opencode",
		Format:        FormatJSON,
		RootKey:       "mcp.servers",
		legacyRootKey: "mcp",
		pathFn:        func(d Dirs) string { return filepath.Join(xdgConfigDir(d), "opencode", "opencode.json") },
		stdioEntry: func(exe string) any {
			return opencodeEntry{Type: "local", Command: []string{exe, "serve"}}
		},
		extractExe: extractOpenCodeCommand,
	},
	{
		ID:         "pi",
		Format:     FormatJSON,
		RootKey:    "mcpServers",
		pathFn:     func(d Dirs) string { return filepath.Join(d.Home, ".pi", "agent", "mcp.json") },
		stdioEntry: standardStdioEntry,
		extractExe: extractCommandString,
	},
	{
		ID:      "codex",
		Format:  FormatTOML,
		RootKey: "mcp_servers",
		pathFn:  func(d Dirs) string { return filepath.Join(d.Home, ".codex", "config.toml") },
		stdioEntry: func(exe string) any {
			return map[string]any{"command": exe, "args": []string{"serve"}}
		},
	},
}

// xdgConfigDir resolves the XDG config root used by tools like Zed and OpenCode.
// On macOS they use $XDG_CONFIG_HOME or ~/.config rather than ~/Library/Application Support.
func xdgConfigDir(d Dirs) string {
	return xdgConfigDirForOS(runtime.GOOS, d)
}

func xdgConfigDirForOS(goos string, d Dirs) string {
	if goos == "darwin" {
		if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
			return v
		}
		return filepath.Join(d.Home, ".config")
	}
	return d.ConfigDir
}

// UserDirs is the real environment: working dir, home, OS config dir.
func UserDirs() (Dirs, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return Dirs{}, fmt.Errorf("clients: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Dirs{}, fmt.Errorf("clients: %w", err)
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return Dirs{}, fmt.Errorf("clients: %w", err)
	}
	return Dirs{CWD: cwd, Home: home, ConfigDir: configDir}, nil
}

// Lookup returns the Spec for client id, or false if unknown.
func Lookup(id string) (Spec, bool) {
	for _, s := range registry {
		if s.ID == id {
			return s, true
		}
	}
	return Spec{}, false
}

// Names returns all supported client IDs in canonical registry order.
func Names() []string {
	out := make([]string, len(registry))
	for i, s := range registry {
		out[i] = s.ID
	}
	return out
}

// Detect returns installed global clients whose config parent directory
// already exists on disk. Project-scoped clients (claude-code, vscode) are
// excluded, and Detect never creates directories.
func Detect(d Dirs) []Spec {
	var found []Spec
	for _, s := range registry {
		if s.ProjectScoped {
			continue
		}
		dir := filepath.Dir(s.Path(d))
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			found = append(found, s)
		}
	}
	return found
}

// ConfigPath is where client keeps its MCP servers.
func ConfigPath(client string, d Dirs) (string, error) {
	spec, ok := Lookup(client)
	if !ok {
		return "", fmt.Errorf("clients: unknown client %q (valid: %s)", client, strings.Join(Names(), ", "))
	}
	return spec.Path(d), nil
}

// Merge sets mcpServers[name] = entry and nothing else. Retained with its
// original signature for magpie-desktop callers.
func Merge(path, name string, entry any) error {
	return MergeKey(path, "mcpServers", name, entry)
}

func splitRootKey(rootKey string) ([]string, error) {
	if rootKey == "" {
		return nil, fmt.Errorf("clients: rootKey must be non-empty")
	}
	segs := strings.Split(rootKey, ".")
	if len(segs) > 2 {
		return nil, fmt.Errorf("clients: root key %q too deep", rootKey)
	}
	for _, s := range segs {
		if s == "" {
			return nil, fmt.Errorf("clients: invalid root key %q", rootKey)
		}
	}
	return segs, nil
}

func lookupJSONRoot(path string, cfg map[string]any, rootKey string) (map[string]any, bool, error) {
	segs, err := splitRootKey(rootKey)
	if err != nil {
		return nil, false, err
	}
	raw, ok := cfg[segs[0]]
	if !ok || raw == nil {
		return nil, false, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("clients: %s: %s is %T, want an object", path, segs[0], raw)
	}
	if len(segs) == 1 {
		return m, true, nil
	}
	child, ok := m[segs[1]]
	if !ok || child == nil {
		return nil, false, nil
	}
	cm, ok := child.(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("clients: %s: %s is %T, want an object", path, rootKey, child)
	}
	return cm, true, nil
}

func lookupJSONEntry(spec Spec, path string, cfg map[string]any, name string) (entry any, found bool, err error) {
	servers, ok, err := lookupJSONRoot(path, cfg, spec.RootKey)
	if err != nil {
		return nil, false, err
	}
	if ok {
		if v, exists := servers[name]; exists && v != nil {
			return v, true, nil
		}
	}
	if spec.legacyRootKey != "" {
		legacy, ok, lerr := lookupJSONRoot(path, cfg, spec.legacyRootKey)
		if lerr != nil {
			return nil, false, lerr
		}
		if ok {
			if v, exists := legacy[name]; exists && v != nil {
				return v, true, nil
			}
		}
	}
	return nil, false, nil
}

// MergeKey sets <rootKey>[name] = entry in a JSON config file and nothing
// else. rootKey may have one segment ("mcpServers") or two dotted segments
// ("mcp.servers"). Read-side is map[string]any — client configs carry
// arbitrary user keys a typed struct would drop. A non-object rootKey or
// JSONC comments are hard errors, never overwrites and never create a
// .magpie.bak backup. The write is atomic: 0600 on create, an existing file
// keeps its mode, and a missing parent directory is an error (never created).
func MergeKey(path, rootKey, name string, entry any) error {
	if rootKey == "" || name == "" {
		return fmt.Errorf("clients: rootKey and name must be non-empty")
	}
	segs, err := splitRootKey(rootKey)
	if err != nil {
		return err
	}
	var cfg map[string]any
	raw, err := os.ReadFile(path)
	if err == nil {
		cfg, err = decodeJSONConfig(path, raw)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("clients: read %s: %w", path, err)
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	if len(segs) == 1 {
		var servers map[string]any
		switch v := cfg[segs[0]].(type) {
		case map[string]any:
			servers = v
		case nil: // key absent, or explicit JSON null — nothing of theirs to lose
			servers = map[string]any{}
		default:
			return fmt.Errorf("clients: %s: %s is %T, want an object — not overwriting", path, rootKey, cfg[segs[0]])
		}
		servers[name] = entry
		cfg[segs[0]] = servers
	} else {
		var parent map[string]any
		switch v := cfg[segs[0]].(type) {
		case map[string]any:
			parent = v
		case nil:
			parent = map[string]any{}
		default:
			return fmt.Errorf("clients: %s: %s is %T, want an object — not overwriting", path, segs[0], cfg[segs[0]])
		}
		var servers map[string]any
		switch v := parent[segs[1]].(type) {
		case map[string]any:
			servers = v
		case nil:
			servers = map[string]any{}
		default:
			return fmt.Errorf("clients: %s: %s is %T, want an object — not overwriting", path, rootKey, parent[segs[1]])
		}
		servers[name] = entry
		parent[segs[1]] = servers
		cfg[segs[0]] = parent
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("clients: encode %s: %w", path, err)
	}
	b = append(b, '\n')
	if raw != nil {
		if err := backupOnce(path, raw); err != nil {
			return fmt.Errorf("clients: back up %s: %w", path, err)
		}
	}
	if err := writeFileAtomic(path, b); err != nil {
		return fmt.Errorf("clients: write %s: %w", path, err)
	}
	return nil
}

// WriteStdio merges a CLI stdio MCP server entry for exe under name into path
// using spec's format, root key, and native entry schema.
func WriteStdio(spec Spec, path, name, exe string) error {
	if name == "" || exe == "" {
		return fmt.Errorf("clients: name and executable path must be non-empty")
	}
	switch spec.Format {
	case FormatJSON:
		return MergeKey(path, spec.RootKey, name, spec.StdioEntry(exe))
	case FormatTOML:
		return MergeTOML(path, spec.RootKey, name, map[string]any{
			"command": exe,
			"args":    []string{"serve"},
		})
	default:
		return fmt.Errorf("clients: unsupported format %q for %s", spec.Format, spec.ID)
	}
}

// CheckConfig inspects path for a configured MCP entry under name using spec's
// schema. A missing file or absent entry returns ("", false, nil). Parse
// errors or malformed entries return a non-nil error.
func CheckConfig(spec Spec, path, name string) (exePath string, configured bool, err error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("clients: read %s: %w", path, err)
	}
	switch spec.Format {
	case FormatTOML:
		return readTOMLCommand(path, raw, spec.RootKey, name)
	case FormatJSON:
		cfg, derr := decodeJSONConfig(path, raw)
		if derr != nil {
			return "", false, derr
		}
		if cfg == nil {
			return "", false, nil
		}
		entry, ok, lerr := lookupJSONEntry(spec, path, cfg, name)
		if lerr != nil {
			return "", false, lerr
		}
		if !ok {
			return "", false, nil
		}
		extract := spec.extractExe
		if extract == nil {
			extract = extractCommandString
		}
		cmd, ok := extract(entry)
		if !ok {
			return "", true, fmt.Errorf("clients: %s: %s.%s missing executable command path", path, spec.RootKey, name)
		}
		return cmd, true, nil
	default:
		return "", false, fmt.Errorf("clients: unsupported format %q for %s", spec.Format, spec.ID)
	}
}

// RemoteURL inspects path for a remote/HTTP MCP entry under name using spec's
// schema. Missing files or absent entries return ("", false, nil). An entry
// present without a URL (such as a stdio entry) returns ("", true, nil).
// JSONC comment files propagate ErrJSONC; malformed or non-object entries
// return an error.
func RemoteURL(spec Spec, path, name string) (url string, configured bool, err error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("clients: read %s: %w", path, err)
	}
	switch spec.Format {
	case FormatTOML:
		return readTOMLURL(path, raw, spec.RootKey, name)
	case FormatJSON:
		cfg, derr := decodeJSONConfig(path, raw)
		if derr != nil {
			return "", false, derr
		}
		if cfg == nil {
			return "", false, nil
		}
		entry, ok, lerr := lookupJSONEntry(spec, path, cfg, name)
		if lerr != nil {
			return "", false, lerr
		}
		if !ok {
			return "", false, nil
		}
		m, ok := entry.(map[string]any)
		if !ok {
			return "", true, fmt.Errorf("clients: %s: %s.%s is %T, want an object", path, spec.RootKey, name, entry)
		}
		if u, ok := m["url"].(string); ok && strings.TrimSpace(u) != "" {
			return u, true, nil
		}
		if u, ok := m["serverUrl"].(string); ok && strings.TrimSpace(u) != "" {
			return u, true, nil
		}
		return "", true, nil
	default:
		return "", false, fmt.Errorf("clients: unsupported format %q for %s", spec.Format, spec.ID)
	}
}

func decodeJSONConfig(path string, raw []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var cfg map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	// UseNumber keeps the user config's number literals verbatim on the
	// round-trip — float64 would silently rewrite integers past 2^53 in keys
	// we promised not to touch.
	dec.UseNumber()
	if err := dec.Decode(&cfg); err != nil {
		if hasJSONCComments(raw) {
			return nil, fmt.Errorf("%w in %s — add the entry manually (%v)", ErrJSONC, path, err)
		}
		return nil, fmt.Errorf("clients: parse %s: %w", path, err)
	}
	// Reject trailing tokens (including trailing // or /* comments) so we
	// never silently drop user content after the root object.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if hasJSONCComments(raw) {
			return nil, fmt.Errorf("%w in %s — add the entry manually", ErrJSONC, path)
		}
		if err == nil {
			return nil, fmt.Errorf("clients: parse %s: unexpected trailing JSON value", path)
		}
		return nil, fmt.Errorf("clients: parse %s: %w", path, err)
	}
	return cfg, nil
}

// hasJSONCComments reports whether raw contains // or /* outside JSON string
// literals.
func hasJSONCComments(raw []byte) bool {
	inString := false
	escaped := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if c == '/' && i+1 < len(raw) && (raw[i+1] == '/' || raw[i+1] == '*') {
			return true
		}
	}
	return false
}

// backupOnce keeps the user's own config as <path>.magpie.bak (same mode)
// before magpie's first write to it (QA §3). O_EXCL: a later merge never
// overwrites it, so the backup is the user's file, not a magpie write.
func backupOnce(path string, raw []byte) error {
	perm := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	f, err := os.OpenFile(path+".magpie.bak", os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Chmod(perm), f.Close()); err != nil {
		_ = os.Remove(f.Name()) //nolint:errcheck // a partial backup must not block the next try
		return err
	}
	return nil
}

// writeFileAtomic replaces path via a same-dir temp + rename, so a crash
// leaves the old file or the new one, never half. An existing file keeps
// its mode (new files get 0600), and a symlinked path (a dotfiles setup)
// is written through, not replaced.
func writeFileAtomic(path string, b []byte) error {
	if realPath, err := filepath.EvalSymlinks(path); err == nil {
		path = realPath
	}
	perm := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() //nolint:errcheck // no-op after the rename
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(perm), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
