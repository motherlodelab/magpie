package clients

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// ---- helpers (scoped to this file) ----

// stanza is the CLI's stdio entry shape (cli.mcpStanza), restated so the
// moved merge cases keep exercising a struct entry.
type stanza struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

func testDirs(t *testing.T) Dirs {
	t.Helper()
	return Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
}

func writeConfig(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return cfg
}

const siblingConfigJSON = `{"other":{"enabled":true},"mcpServers":{"other":{"command":"x","args":["-y"]}}}`

// ---- Registry & ConfigPath ----

func TestConfigPath_AllTenClients(t *testing.T) {
	t.Parallel()
	d := testDirs(t)
	cases := []struct {
		client        string
		wantPath      string
		wantFormat    Format
		wantRootKey   string
		projectScoped bool
	}{
		{"claude-code", filepath.Join(d.CWD, ".mcp.json"), FormatJSON, "mcpServers", true},
		{"claude-desktop", filepath.Join(d.ConfigDir, "Claude", "claude_desktop_config.json"), FormatJSON, "mcpServers", false},
		{"cursor", filepath.Join(d.Home, ".cursor", "mcp.json"), FormatJSON, "mcpServers", false},
		{"windsurf", filepath.Join(d.Home, ".codeium", "windsurf", "mcp_config.json"), FormatJSON, "mcpServers", false},
		{"vscode", filepath.Join(d.CWD, ".vscode", "mcp.json"), FormatJSON, "servers", true},
		{"zed", filepath.Join(xdgConfigDir(d), "zed", "settings.json"), FormatJSON, "context_servers", false},
		{"cline", filepath.Join(d.ConfigDir, "Code", "User", "globalStorage", "saoudrizwan.claude-dev", "settings", "cline_mcp_settings.json"), FormatJSON, "mcpServers", false},
		{"opencode", filepath.Join(xdgConfigDir(d), "opencode", "opencode.json"), FormatJSON, "mcp.servers", false},
		{"pi", filepath.Join(d.Home, ".pi", "agent", "mcp.json"), FormatJSON, "mcpServers", false},
		{"codex", filepath.Join(d.Home, ".codex", "config.toml"), FormatTOML, "mcp_servers", false},
	}

	names := Names()
	if len(names) != len(cases) {
		t.Fatalf("Names() len = %d, want %d (%v)", len(names), len(cases), names)
	}

	for i, tc := range cases {
		if names[i] != tc.client {
			t.Errorf("Names()[%d] = %q, want %q", i, names[i], tc.client)
		}
		spec, ok := Lookup(tc.client)
		if !ok {
			t.Fatalf("Lookup(%q) = false", tc.client)
		}
		if spec.Format != tc.wantFormat || spec.RootKey != tc.wantRootKey || spec.ProjectScoped != tc.projectScoped {
			t.Errorf("%s spec = %+v, want format=%q rootKey=%q projectScoped=%v", tc.client, spec, tc.wantFormat, tc.wantRootKey, tc.projectScoped)
		}
		got, err := ConfigPath(tc.client, d)
		if err != nil {
			t.Fatalf("%s: %v", tc.client, err)
		}
		if got != tc.wantPath {
			t.Errorf("%s = %q, want %q", tc.client, got, tc.wantPath)
		}
	}

	for _, client := range []string{"nope", "generic"} { // generic is the CLI's print-only mode, not a file
		if _, ok := Lookup(client); ok {
			t.Errorf("Lookup(%q) = true, want false", client)
		}
		_, err := ConfigPath(client, d)
		want := `clients: unknown client "` + client + `" (valid: ` + strings.Join(Names(), ", ") + `)`
		if err == nil || err.Error() != want {
			t.Errorf("ConfigPath(%q) err = %v, want %q", client, err, want)
		}
	}
}

// ---- Merge: fresh file ----

func TestMerge_FreshFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".mcp.json")
	if err := Merge(path, "magpie", stanza{Command: "/opt/magpie", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	cfg := readJSON(t, path)
	servers, ok := cfg["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers type %T, want object", cfg["mcpServers"])
	}
	got, ok := servers["magpie"].(map[string]any)
	if !ok {
		t.Fatalf("magpie entry type %T, want object", servers["magpie"])
	}
	if got["command"] != "/opt/magpie" || !reflect.DeepEqual(got["args"], []any{"serve"}) {
		t.Errorf("magpie entry = %#v, want command+/serve", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte("\n")) || !bytes.Contains(raw, []byte("\n  \"mcpServers\"")) {
		t.Errorf("want 2-space indent + trailing newline, got %q", raw)
	}
}

func TestMerge_NullServers(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".mcp.json")
	writeConfig(t, path, `{"mcpServers":null,"keep":1}`)
	if err := Merge(path, "magpie", stanza{Command: "x", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	cfg := readJSON(t, path)
	if _, ok := cfg["mcpServers"].(map[string]any)["magpie"]; !ok {
		t.Errorf("null mcpServers not replaced by an object holding magpie: %#v", cfg)
	}
	if cfg["keep"] != float64(1) {
		t.Errorf("top-level key dropped: %#v", cfg)
	}
}

func TestMerge_CreatedFilePerms(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("posix perms only")
	}
	path := filepath.Join(t.TempDir(), ".mcp.json")
	if err := Merge(path, "magpie", stanza{Command: "x", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("perms = %v, want 0600 (sibling configs hold API keys)", fi.Mode().Perm())
	}
}

// TestMerge_AtomicKeepsModeAndLink — QA ST4: another app's config is
// replaced via temp + rename (a crash can't leave it half-written), keeps
// its mode, and a symlinked config stays a symlink.
func TestMerge_AtomicKeepsModeAndLink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("posix perms + symlinks")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	link := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(target, []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(target, 0o640), os.Symlink(target, link)); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := Merge(link, "magpie", stanza{Command: "x", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("config was rewritten in place, want temp + rename")
	}
	if after.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want the existing 0640 kept", after.Mode().Perm())
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced by a regular file (%v)", err)
	}
	if b, err := os.ReadFile(target); err != nil || !bytes.Contains(b, []byte(`"magpie"`)) || !bytes.Contains(b, []byte(`"theme"`)) {
		t.Errorf("target = %s, want the merged entry and the user's key", b)
	}
}

// ---- Merge: preserve + overwrite ----

func TestMerge_PreservesSibling(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".mcp.json")
	writeConfig(t, path, siblingConfigJSON)
	before := readJSON(t, path)

	if err := Merge(path, "magpie", stanza{Command: "/opt/magpie", Args: []string{"serve"}}); err != nil {
		t.Fatalf("merge: %v", err)
	}

	after := readJSON(t, path)
	servers, ok := after["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers type %T, want object", after["mcpServers"])
	}
	if !reflect.DeepEqual(servers["other"], before["mcpServers"].(map[string]any)["other"]) {
		t.Errorf("sibling server mutated: got %#v", servers["other"])
	}
	if !reflect.DeepEqual(after["other"], before["other"]) {
		t.Errorf("unknown top-level key dropped: got %#v", after["other"])
	}
	got := servers["magpie"].(map[string]any)
	if got["command"] != "/opt/magpie" || !reflect.DeepEqual(got["args"], []any{"serve"}) {
		t.Errorf("magpie entry = %#v, want command+/serve", got)
	}
}

func TestMerge_ExistingEntryOverwritten(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".mcp.json")
	writeConfig(t, path, `{"mcpServers":{"magpie":{"command":"stale","args":["old"]},"other":{"command":"x"}}}`)
	if err := Merge(path, "magpie", stanza{Command: "/new/magpie", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	cfg := readJSON(t, path)
	servers := cfg["mcpServers"].(map[string]any)
	got := servers["magpie"].(map[string]any)
	if got["command"] != "/new/magpie" || !reflect.DeepEqual(got["args"], []any{"serve"}) {
		t.Errorf("stale magpie entry not replaced: %#v", got)
	}
	if _, ok := servers["other"]; !ok {
		t.Error("sibling server dropped during overwrite")
	}
}

// TestMerge_Name: the entry lands under the caller's name — the desktop
// writes "magpie-desktop" so a CLI "magpie" entry survives (D6).
func TestMerge_Name(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := Merge(path, "x", map[string]string{"url": "u"}); err != nil {
		t.Fatal(err)
	}
	servers := readJSON(t, path)["mcpServers"].(map[string]any)
	if !reflect.DeepEqual(servers["x"], map[string]any{"url": "u"}) {
		t.Errorf("mcpServers.x = %#v, want {url: u}", servers["x"])
	}
	if _, ok := servers["magpie"]; ok {
		t.Error("Merge wrote a magpie entry it wasn't asked for")
	}
}

// ---- Merge: hostile shapes ----

func TestMerge_ServersNotObject(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"mcpServers":"nope"}`, `{"mcpServers":3}`} {
		path := filepath.Join(t.TempDir(), "claude_desktop_config.json")
		writeConfig(t, path, body)
		sentinel, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := Merge(path, "magpie", stanza{Command: "x", Args: []string{"serve"}}); err == nil || !strings.Contains(err.Error(), "not overwriting") {
			t.Fatalf("body %s: want a not-overwriting error for non-object mcpServers, got %v", body, err)
		}
		now, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(sentinel, now) {
			t.Fatalf("body %s: file mutated on error: before %q, after %q (err %v)", body, sentinel, now, err)
		}
		if _, err := os.Stat(path + ".magpie.bak"); !os.IsNotExist(err) {
			t.Fatalf("body %s: backup written on refused merge", body)
		}
	}
}

// TestMerge_MissingDirNotCreated: Merge never creates a client's config
// folder — the desktop turns this into "doesn't look installed".
func TestMerge_MissingDirNotCreated(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), ".cursor")
	if err := Merge(filepath.Join(dir, "mcp.json"), "x", map[string]string{"url": "u"}); err == nil {
		t.Fatal("want an error writing into a missing folder")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("Merge created %s (stat err %v)", dir, err)
	}
}

// ---- Merge: idempotence ----

func TestMerge_IdempotentRerun(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".mcp.json")
	st := stanza{Command: "/opt/magpie", Args: []string{"serve"}}
	if err := Merge(path, "magpie", st); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Merge(path, "magpie", st); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) { // json sorts map keys → deterministic bytes
		t.Errorf("re-run changed bytes:\nfirst  %q\nsecond %q", first, second)
	}
}

// ---- Merge: user numbers survive the round-trip (trust boundary) ----

func TestMerge_UserNumbersVerbatim(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".mcp.json")
	writeConfig(t, path, `{"big":12345678901234567890,"mcpServers":{"other":{"command":"x","maxTokens":123456789012345678}}}`)
	if err := Merge(path, "magpie", stanza{Command: "x", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, lit := range []string{"123456789012345678", "12345678901234567890"} {
		if !bytes.Contains(raw, []byte(lit)) {
			t.Errorf("user integer %s rewritten (float64 round-trip?): %s", lit, raw)
		}
	}
}

// ---- Merge: perms preserved on existing file ----

func TestMerge_ExistingFilePermsPreserved(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("posix perms only")
	}
	path := filepath.Join(t.TempDir(), ".mcp.json")
	writeConfig(t, path, siblingConfigJSON) // 0644
	if err := Merge(path, "magpie", stanza{Command: "x", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("perms = %v, want preserved 0644", fi.Mode().Perm())
	}
}

// ---- Merge: the user's own file is kept once (QA §3, K5) ----

func TestMerge_BackupOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "claude_desktop_config.json")
	writeConfig(t, path, siblingConfigJSON)
	if err := os.Chmod(path, 0o644); err != nil { // umask-proof
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bak := path + ".magpie.bak"
	for i := range 2 {
		if err := Merge(path, "magpie", map[string]string{"url": "u" + strings.Repeat("x", i)}); err != nil {
			t.Fatalf("merge %d: %v", i+1, err)
		}
		got, err := os.ReadFile(bak)
		if err != nil {
			t.Fatalf("merge %d: no backup: %v", i+1, err)
		}
		if !bytes.Equal(got, original) {
			t.Fatalf("merge %d: backup = %q, want the original %q", i+1, got, original)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(bak); err != nil || fi.Mode().Perm() != 0o644 {
			t.Errorf("backup mode = %v (%v), want the original's 0644", fi.Mode().Perm(), err)
		}
	}
	// Vacuity: the config itself did change.
	if cur, err := os.ReadFile(path); err != nil || bytes.Equal(cur, original) {
		t.Fatalf("config unchanged after merge (%v)", err)
	}
}

// Nothing of the user's existed, so there is nothing to back up.
func TestMerge_FreshFileNoBackup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".mcp.json")
	if err := Merge(path, "magpie", stanza{Command: "x", Args: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".magpie.bak"); !os.IsNotExist(err) {
		t.Errorf("fresh file got a backup (stat err %v)", err)
	}
}

// ---- MergeKey / WriteStdio / CheckConfig: all 9 JSON clients ----

func TestMergeKey_AllJSONClients(t *testing.T) {
	t.Parallel()
	const exePath = "/opt/bin/magpie"
	const exePath2 = "/usr/local/bin/magpie"

	jsonClients := []struct {
		id        string
		wantShape map[string]any
	}{
		{"claude-code", map[string]any{"command": exePath, "args": []any{"serve"}}},
		{"claude-desktop", map[string]any{"command": exePath, "args": []any{"serve"}}},
		{"cursor", map[string]any{"command": exePath, "args": []any{"serve"}}},
		{"windsurf", map[string]any{"command": exePath, "args": []any{"serve"}}},
		{"vscode", map[string]any{"type": "stdio", "command": exePath, "args": []any{"serve"}}},
		{"zed", map[string]any{"command": map[string]any{"path": exePath, "args": []any{"serve"}}}},
		{"cline", map[string]any{"command": exePath, "args": []any{"serve"}}},
		{"opencode", map[string]any{"type": "local", "command": []any{exePath, "serve"}}},
		{"pi", map[string]any{"command": exePath, "args": []any{"serve"}}},
	}

	for _, tc := range jsonClients {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			spec, ok := Lookup(tc.id)
			if !ok {
				t.Fatalf("Lookup(%q) = false", tc.id)
			}

			// 1. Missing parent dir refused (for clients whose config lives in a subdir).
			dMissing := testDirs(t)
			missingPath := spec.Path(dMissing)
			if filepath.Dir(missingPath) != dMissing.CWD {
				if err := WriteStdio(spec, missingPath, "magpie", exePath); err == nil {
					t.Fatalf("want error writing into missing dir %s", filepath.Dir(missingPath))
				}
				if _, err := os.Stat(filepath.Dir(missingPath)); !os.IsNotExist(err) {
					t.Fatalf("WriteStdio created missing dir %s", filepath.Dir(missingPath))
				}
			}

			// 2. Fresh file + CheckConfig.
			dFresh := testDirs(t)
			freshPath := spec.Path(dFresh)
			if err := os.MkdirAll(filepath.Dir(freshPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, configured, err := CheckConfig(spec, freshPath, "magpie"); err != nil || configured {
				t.Fatalf("CheckConfig on absent file = (_, %v, %v), want false/nil", configured, err)
			}
			if err := WriteStdio(spec, freshPath, "magpie", exePath); err != nil {
				t.Fatalf("fresh WriteStdio: %v", err)
			}
			cfg := readJSON(t, freshPath)
			root, ok := lookupRoot(cfg, spec.RootKey)
			if !ok {
				t.Fatalf("root key %q missing or wrong type: %#v", spec.RootKey, cfg)
			}
			if !reflect.DeepEqual(root["magpie"], tc.wantShape) {
				t.Errorf("%s entry = %#v, want %#v", tc.id, root["magpie"], tc.wantShape)
			}
			gotExe, configured, err := CheckConfig(spec, freshPath, "magpie")
			if err != nil || !configured || gotExe != exePath {
				t.Errorf("CheckConfig = (%q, %v, %v), want (%q, true, nil)", gotExe, configured, err, exePath)
			}

			// 3. Existing file: preserve sibling, top-level key, big int, .magpie.bak byte-equal across 2 merges.
			dExist := testDirs(t)
			existPath := spec.Path(dExist)
			if err := os.MkdirAll(filepath.Dir(existPath), 0o755); err != nil {
				t.Fatal(err)
			}
			original := []byte(buildOriginalJSON(spec.RootKey))
			if err := os.WriteFile(existPath, original, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := WriteStdio(spec, existPath, "magpie", exePath); err != nil {
				t.Fatalf("merge 1: %v", err)
			}
			raw1, err := os.ReadFile(existPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(raw1, []byte("12345678901234567890")) {
				t.Errorf("large integer rewritten: %s", raw1)
			}
			after1 := readJSON(t, existPath)
			afterRoot, ok := lookupRoot(after1, spec.RootKey)
			if !ok {
				t.Fatalf("root key %q missing after merge: %#v", spec.RootKey, after1)
			}
			if _, ok := afterRoot["sibling"]; !ok {
				t.Errorf("sibling server dropped: %#v", after1)
			}
			bak1, err := os.ReadFile(existPath + ".magpie.bak")
			if err != nil || !bytes.Equal(bak1, original) {
				t.Fatalf("backup after merge 1 = %q (%v), want %q", bak1, err, original)
			}

			// Second merge with new exe updates config, keeps .magpie.bak byte-identical to original.
			if err := WriteStdio(spec, existPath, "magpie", exePath2); err != nil {
				t.Fatalf("merge 2: %v", err)
			}
			bak2, err := os.ReadFile(existPath + ".magpie.bak")
			if err != nil || !bytes.Equal(bak2, original) {
				t.Fatalf("backup after merge 2 mutated: %q (%v)", bak2, err)
			}
			gotExe2, configured, err := CheckConfig(spec, existPath, "magpie")
			if err != nil || !configured || gotExe2 != exePath2 {
				t.Errorf("CheckConfig after merge 2 = (%q, %v, %v), want (%q, true, nil)", gotExe2, configured, err, exePath2)
			}
		})
	}
}

// ---- Zed JSONC comment refusal ----

func TestMergeKey_ZedJSONCCommentRefusal(t *testing.T) {
	t.Parallel()
	zedSpec, ok := Lookup("zed")
	if !ok {
		t.Fatal("zed spec missing")
	}

	cases := []struct {
		name string
		body string
	}{
		{"line_comment", "{\n  // Zed user settings\n  \"theme\": \"One Dark\"\n}\n"},
		{"block_comment", "{\n  /* block comment */\n  \"theme\": \"One Dark\"\n}\n"},
		{"trailing_comment", "{\"theme\": \"One Dark\"}\n// trailing comment\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "settings.json")
			original := []byte(tc.body)
			if err := os.WriteFile(path, original, 0o644); err != nil {
				t.Fatal(err)
			}
			err := WriteStdio(zedSpec, path, "magpie", "/opt/magpie")
			if err == nil {
				t.Fatal("want error for JSONC file, got nil")
			}
			if !errors.Is(err, ErrJSONC) {
				t.Errorf("err = %v, want errors.Is(err, ErrJSONC)", err)
			}
			after, rerr := os.ReadFile(path)
			if rerr != nil || !bytes.Equal(after, original) {
				t.Fatalf("file modified on JSONC refusal: before=%q after=%q (err=%v)", original, after, rerr)
			}
			if _, serr := os.Stat(path + ".magpie.bak"); !os.IsNotExist(serr) {
				t.Errorf(".magpie.bak was written on JSONC refusal (stat err=%v)", serr)
			}
		})
	}

	// Vacuity guard: valid JSON containing "https://..." inside a string literal succeeds.
	validPath := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(validPath, []byte(`{"homepage":"https://example.com","theme":"One Dark"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteStdio(zedSpec, validPath, "magpie", "/opt/magpie"); err != nil {
		t.Fatalf("valid JSON with URL string failed: %v", err)
	}
}

// ---- MergeTOML / Codex ----

func TestMergeTOML_Codex(t *testing.T) {
	t.Parallel()
	codexSpec, ok := Lookup("codex")
	if !ok {
		t.Fatal("codex spec missing")
	}

	t.Run("fresh_file_and_windows_escaping", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		winExe := `C:\Program Files\Magpie\magpie.exe`
		if err := WriteStdio(codexSpec, path, "magpie", winExe); err != nil {
			t.Fatalf("WriteStdio: %v", err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want := "[mcp_servers.magpie]\ncommand = \"C:\\\\Program Files\\\\Magpie\\\\magpie.exe\"\nargs = [\"serve\"]\n"
		if string(raw) != want {
			t.Errorf("got:\n%s\nwant:\n%s", raw, want)
		}
		if _, err := os.Stat(path + ".magpie.bak"); !os.IsNotExist(err) {
			t.Errorf("fresh TOML got a backup")
		}
		if runtime.GOOS != "windows" {
			fi, err := os.Stat(path)
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("fresh TOML perms = %v (%v), want 0600", fi.Mode().Perm(), err)
			}
		}
		gotExe, configured, err := CheckConfig(codexSpec, path, "magpie")
		if err != nil || !configured || gotExe != winExe {
			t.Errorf("CheckConfig = (%q, %v, %v), want (%q, true, nil)", gotExe, configured, err, winExe)
		}
	})

	t.Run("existing_preserves_comments_and_siblings_idempotent_and_backup", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		original := `# User Codex settings
model = "o3"

[mcp_servers.other]
# keep this comment
command = "/usr/bin/other"
args = ["--stdio"]
`
		if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}

		if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err != nil {
			t.Fatalf("merge 1: %v", err)
		}
		after1, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, mustHave := range []string{
			"# User Codex settings",
			`model = "o3"`,
			"[mcp_servers.other]",
			"# keep this comment",
			`command = "/usr/bin/other"`,
			"[mcp_servers.magpie]",
			`command = "/opt/magpie"`,
			`args = ["serve"]`,
		} {
			if !strings.Contains(string(after1), mustHave) {
				t.Errorf("missing %q in:\n%s", mustHave, after1)
			}
		}
		bak1, err := os.ReadFile(path + ".magpie.bak")
		if err != nil || string(bak1) != original {
			t.Fatalf("backup 1 = %q (%v), want %q", bak1, err, original)
		}

		// Idempotent re-run produces identical bytes and does not duplicate header.
		if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err != nil {
			t.Fatalf("merge 2: %v", err)
		}
		after2, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(after1, after2) {
			t.Errorf("re-run not idempotent:\nfirst:\n%s\nsecond:\n%s", after1, after2)
		}
		if strings.Count(string(after2), "[mcp_servers.magpie]") != 1 {
			t.Errorf("duplicate [mcp_servers.magpie] header:\n%s", after2)
		}

		// Update with new path keeps .magpie.bak byte-equal to original.
		if err := WriteStdio(codexSpec, path, "magpie", "/new/magpie"); err != nil {
			t.Fatalf("merge 3: %v", err)
		}
		bak3, err := os.ReadFile(path + ".magpie.bak")
		if err != nil || string(bak3) != original {
			t.Fatalf("backup 3 mutated: %q (%v)", bak3, err)
		}
		gotExe, configured, err := CheckConfig(codexSpec, path, "magpie")
		if err != nil || !configured || gotExe != "/new/magpie" {
			t.Errorf("CheckConfig = (%q, %v, %v), want (/new/magpie, true, nil)", gotExe, configured, err)
		}
	})

	t.Run("replace_middle_section_preserves_following_table", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		original := `# top
model = "o3"

[mcp_servers.magpie]
command = "/old/magpie"
args = ["old"]

[mcp_servers.after]
command = "/usr/bin/after"
args = ["run"]
`
		if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteStdio(codexSpec, path, "magpie", "/fresh/magpie"); err != nil {
			t.Fatalf("WriteStdio: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want := `# top
model = "o3"

[mcp_servers.magpie]
command = "/fresh/magpie"
args = ["serve"]

[mcp_servers.after]
command = "/usr/bin/after"
args = ["run"]
`
		if string(got) != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("multiline_string_not_mistaken_for_header", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		original := `[notes]
text = """
[mcp_servers.magpie]
not a real header
"""
`
		if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err != nil {
			t.Fatalf("WriteStdio: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), "not a real header") {
			t.Errorf("multiline string content clobbered:\n%s", got)
		}
		gotExe, configured, err := CheckConfig(codexSpec, path, "magpie")
		if err != nil || !configured || gotExe != "/opt/magpie" {
			t.Errorf("CheckConfig = (%q, %v, %v), want (/opt/magpie, true, nil)", gotExe, configured, err)
		}
	})

	t.Run("missing_dir_refused", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), ".codex")
		if err := WriteStdio(codexSpec, filepath.Join(dir, "config.toml"), "magpie", "/opt/magpie"); err == nil {
			t.Fatal("want error writing TOML into missing dir")
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("MergeTOML created missing dir %s", dir)
		}
	})

	t.Run("duplicate_section_refused_without_modifying", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		original := "[mcp_servers.magpie]\ncommand = \"a\"\n\n[mcp_servers.magpie]\ncommand = \"b\"\n"
		if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err == nil {
			t.Fatal("want error on duplicate [mcp_servers.magpie]")
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != original {
			t.Fatalf("file modified on duplicate section error")
		}
		if _, err := os.Stat(path + ".magpie.bak"); !os.IsNotExist(err) {
			t.Errorf("backup written on refused TOML merge")
		}
	})
}

// ---- Detect ----

func TestDetect_OnlyInstalledGlobalClients(t *testing.T) {
	t.Parallel()
	d := testDirs(t)

	// Create parent dirs for cursor, pi, and project-scoped vscode.
	for _, dir := range []string{
		filepath.Join(d.Home, ".cursor"),
		filepath.Join(d.Home, ".pi", "agent"),
		filepath.Join(d.CWD, ".vscode"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got := Detect(d)
	ids := make([]string, len(got))
	for i, s := range got {
		ids[i] = s.ID
	}
	want := []string{"cursor", "pi"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("Detect() = %v, want %v", ids, want)
	}

	// Ensure Detect never created any uninstalled client directory.
	for _, absent := range []string{
		filepath.Join(d.ConfigDir, "Claude"),
		filepath.Join(d.Home, ".codeium"),
		filepath.Join(xdgConfigDir(d), "zed"),
		filepath.Join(xdgConfigDir(d), "opencode"),
		filepath.Join(d.Home, ".codex"),
	} {
		if _, err := os.Stat(absent); !os.IsNotExist(err) {
			t.Errorf("Detect created %s (stat err %v)", absent, err)
		}
	}
}

func TestXDGConfigDir_DarwinAndNonDarwin(t *testing.T) {
	d := testDirs(t)

	t.Run("darwin_default_home_dot_config", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		got := xdgConfigDirForOS("darwin", d)
		want := filepath.Join(d.Home, ".config")
		if got != want {
			t.Fatalf("darwin default = %q, want %q", got, want)
		}
		// Zed and OpenCode on macOS resolve under ~/.config, not ~/Library/Application Support.
		if zed := filepath.Join(got, "zed", "settings.json"); zed != filepath.Join(d.Home, ".config", "zed", "settings.json") {
			t.Errorf("unexpected zed darwin path %q", zed)
		}
		if oc := filepath.Join(got, "opencode", "opencode.json"); oc != filepath.Join(d.Home, ".config", "opencode", "opencode.json") {
			t.Errorf("unexpected opencode darwin path %q", oc)
		}
	})

	t.Run("darwin_respects_xdg_config_home", func(t *testing.T) {
		custom := filepath.Join(t.TempDir(), "custom-xdg")
		t.Setenv("XDG_CONFIG_HOME", custom)
		if got := xdgConfigDirForOS("darwin", d); got != custom {
			t.Fatalf("darwin XDG_CONFIG_HOME = %q, want %q", got, custom)
		}
	})

	t.Run("linux_and_windows_use_config_dir", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "ignored"))
		for _, goos := range []string{"linux", "windows"} {
			if got := xdgConfigDirForOS(goos, d); got != d.ConfigDir {
				t.Errorf("%s = %q, want %q", goos, got, d.ConfigDir)
			}
		}
	})
}

func TestMergeKey_EmptyAndWhitespaceJSONFile(t *testing.T) {
	t.Parallel()
	spec, _ := Lookup("cursor")
	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"whitespace", "  \n\t \r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "mcp.json")
			writeConfig(t, path, tc.body)

			// CheckConfig treats empty/whitespace JSON as not configured.
			if cmd, configured, err := CheckConfig(spec, path, "magpie"); err != nil || configured || cmd != "" {
				t.Fatalf("CheckConfig = (%q, %v, %v), want (\"\", false, nil)", cmd, configured, err)
			}

			// MergeKey treats empty/whitespace JSON as fresh {}.
			if err := WriteStdio(spec, path, "magpie", "/opt/magpie"); err != nil {
				t.Fatalf("WriteStdio on %s JSON: %v", tc.name, err)
			}
			gotCmd, configured, err := CheckConfig(spec, path, "magpie")
			if err != nil || !configured || gotCmd != "/opt/magpie" {
				t.Errorf("CheckConfig after write = (%q, %v, %v), want (/opt/magpie, true, nil)", gotCmd, configured, err)
			}
		})
	}
}

func TestMergeTOML_EdgeCases(t *testing.T) {
	t.Parallel()
	codexSpec, _ := Lookup("codex")

	t.Run("preserves_crlf_line_endings", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		original := "model = \"o3\"\r\n\r\n[mcp_servers.other]\r\ncommand = \"/usr/bin/other\"\r\n"
		if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		// Append preserves CRLF.
		if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err != nil {
			t.Fatalf("append CRLF: %v", err)
		}
		afterAppend, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(afterAppend, []byte("[mcp_servers.magpie]\r\ncommand = \"/opt/magpie\"\r\nargs = [\"serve\"]\r\n")) {
			t.Errorf("append lost CRLF:\n%q", afterAppend)
		}
		// Ensure no bare LF exists.
		if bytes.Contains(bytes.ReplaceAll(afterAppend, []byte("\r\n"), nil), []byte("\n")) {
			t.Errorf("append introduced bare LF:\n%q", afterAppend)
		}

		// Replace in place preserves CRLF.
		if err := WriteStdio(codexSpec, path, "magpie", "/new/magpie"); err != nil {
			t.Fatalf("replace CRLF: %v", err)
		}
		afterReplace, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(afterReplace, []byte("[mcp_servers.magpie]\r\ncommand = \"/new/magpie\"\r\nargs = [\"serve\"]\r\n")) {
			t.Errorf("replace lost CRLF:\n%q", afterReplace)
		}
		if bytes.Contains(bytes.ReplaceAll(afterReplace, []byte("\r\n"), nil), []byte("\n")) {
			t.Errorf("replace introduced bare LF:\n%q", afterReplace)
		}
	})

	t.Run("replace_preserves_next_table_header_comment", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		original := `[mcp_servers.magpie]
command = "/old/magpie"
args = ["old"]

# Important comment for the next table
# Second comment line
[mcp_servers.after]
command = "/usr/bin/after"
`
		if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteStdio(codexSpec, path, "magpie", "/fresh/magpie"); err != nil {
			t.Fatalf("WriteStdio: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want := `[mcp_servers.magpie]
command = "/fresh/magpie"
args = ["serve"]

# Important comment for the next table
# Second comment line
[mcp_servers.after]
command = "/usr/bin/after"
`
		if string(got) != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("dotted_section_formatted_segment_by_segment", func(t *testing.T) {
		t.Parallel()
		block, err := FormatTOMLSection("tools.mcp_servers", "magpie", map[string]any{
			"command": "/opt/magpie",
			"args":    []string{"serve"},
		})
		if err != nil {
			t.Fatalf("FormatTOMLSection: %v", err)
		}
		if !strings.HasPrefix(block, "[tools.mcp_servers.magpie]\n") {
			t.Errorf("got header:\n%s\nwant [tools.mcp_servers.magpie]", block)
		}

		// Round-trip via MergeTOML + readTOMLCommand on dotted section.
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := MergeTOML(path, "tools.mcp_servers", "magpie", map[string]any{"command": "/opt/magpie"}); err != nil {
			t.Fatalf("MergeTOML dotted 1: %v", err)
		}
		if err := MergeTOML(path, "tools.mcp_servers", "magpie", map[string]any{"command": "/new/magpie"}); err != nil {
			t.Fatalf("MergeTOML dotted 2: %v", err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(raw), "[tools.mcp_servers.magpie]") != 1 {
			t.Errorf("expected single [tools.mcp_servers.magpie], got:\n%s", raw)
		}
		cmd, configured, err := readTOMLCommand(path, raw, "tools.mcp_servers", "magpie")
		if err != nil || !configured || cmd != "/new/magpie" {
			t.Errorf("readTOMLCommand = (%q, %v, %v), want (/new/magpie, true, nil)", cmd, configured, err)
		}
	})

	t.Run("multiline_nested_array_not_misparsed_as_header", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.toml")
		original := `matrix = [
  [1, 2],
  [3, 4],
]

[mcp_servers.other]
command = "/usr/bin/other"
`
		if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err != nil {
			t.Fatalf("WriteStdio with nested multiline array: %v", err)
		}
		gotExe, configured, err := CheckConfig(codexSpec, path, "magpie")
		if err != nil || !configured || gotExe != "/opt/magpie" {
			t.Errorf("CheckConfig = (%q, %v, %v), want (/opt/magpie, true, nil)", gotExe, configured, err)
		}
	})

	t.Run("json_number_validation", func(t *testing.T) {
		t.Parallel()
		for _, valid := range []json.Number{"42", "-7", "3.14", "1e5"} {
			if got, err := formatTOMLValue(valid); err != nil || got != string(valid) {
				t.Errorf("formatTOMLValue(%q) = (%q, %v), want (%q, nil)", valid, got, err, valid)
			}
		}
		for _, bad := range []json.Number{"not-a-number", "1\n[evil]", "NaN", "Inf", "", "0x1p2"} {
			if got, err := formatTOMLValue(bad); err == nil {
				t.Errorf("formatTOMLValue(%q) = %q, nil; want error", bad, got)
			}
		}
	})

	t.Run("triple_quoted_toml_string_values", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			body string
			want string
		}{
			{
				"single_line_triple_basic",
				"[mcp_servers.magpie]\ncommand = \"\"\"/opt/magpie\"\"\"\n",
				"/opt/magpie",
			},
			{
				"single_line_triple_literal",
				"[mcp_servers.magpie]\ncommand = '''C:\\Program Files\\magpie.exe'''\n",
				`C:\Program Files\magpie.exe`,
			},
			{
				"multiline_triple_basic",
				"[mcp_servers.magpie]\ncommand = \"\"\"\n/opt/magpie\"\"\"\n",
				"/opt/magpie",
			},
			{
				"multiline_triple_literal",
				"[mcp_servers.magpie]\ncommand = '''\n/opt/magpie'''\n",
				"/opt/magpie",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := filepath.Join(t.TempDir(), "config.toml")
				writeConfig(t, path, tc.body)
				got, configured, err := CheckConfig(codexSpec, path, "magpie")
				if err != nil || !configured || got != tc.want {
					t.Errorf("CheckConfig = (%q, %v, %v), want (%q, true, nil)", got, configured, err, tc.want)
				}
			})
		}
	})

	t.Run("conflicting_dotted_and_inline_definitions_rejected", func(t *testing.T) {
		t.Parallel()
		conflicts := []struct {
			name string
			body string
		}{
			{"top_level_dotted", "mcp_servers.magpie.command = \"/old/magpie\"\n"},
			{"top_level_inline_entry", "mcp_servers.magpie = { command = \"/old/magpie\", args = [\"serve\"] }\n"},
			{"top_level_inline_section", "mcp_servers = { magpie = { command = \"/old/magpie\" } }\n"},
			{"under_section_inline", "[mcp_servers]\nmagpie = { command = \"/old/magpie\", args = [\"serve\"] }\n"},
			{"under_section_dotted", "[mcp_servers]\nmagpie.command = \"/old/magpie\"\n"},
			{"array_of_tables", "[[mcp_servers.magpie]]\ncommand = \"/old/magpie\"\n"},
		}
		for _, tc := range conflicts {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				path := filepath.Join(t.TempDir(), "config.toml")
				writeConfig(t, path, tc.body)
				if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err == nil {
					t.Fatalf("want conflict error for %s, got nil", tc.name)
				}
				after, err := os.ReadFile(path)
				if err != nil || string(after) != tc.body {
					t.Fatalf("file modified on conflict: %q", after)
				}
				if _, err := os.Stat(path + ".magpie.bak"); !os.IsNotExist(err) {
					t.Errorf("backup written on conflict")
				}
			})
		}

		// Vacuity guard: sibling dotted key under mcp_servers does NOT conflict.
		path := filepath.Join(t.TempDir(), "config.toml")
		writeConfig(t, path, "[mcp_servers]\nother = { command = \"/usr/bin/other\" }\n")
		if err := WriteStdio(codexSpec, path, "magpie", "/opt/magpie"); err != nil {
			t.Fatalf("sibling inline entry should not conflict: %v", err)
		}
	})
}

func lookupRoot(cfg map[string]any, rootKey string) (map[string]any, bool) {
	if a, b, ok := strings.Cut(rootKey, "."); ok {
		parent, ok := cfg[a].(map[string]any)
		if !ok {
			return nil, false
		}
		child, ok := parent[b].(map[string]any)
		return child, ok
	}
	root, ok := cfg[rootKey].(map[string]any)
	return root, ok
}

func buildOriginalJSON(rootKey string) string {
	if a, b, ok := strings.Cut(rootKey, "."); ok {
		return `{"big":12345678901234567890,"url":"https://example.com","` + a + `":{"` + b + `":{"sibling":{"command":"other"}}}}`
	}
	return `{"big":12345678901234567890,"url":"https://example.com","` + rootKey + `":{"sibling":{"command":"other"}}}`
}

// ---- Dotted root keys, opencode V1 fallback, RemoteURL ----

func TestMergeKey_DottedRootKey(t *testing.T) {
	t.Parallel()

	t.Run("creates_nested_when_absent", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cfg.json")
		if err := MergeKey(path, "a.b", "magpie", map[string]any{"url": "http://127.0.0.1:8080/mcp"}); err != nil {
			t.Fatalf("MergeKey: %v", err)
		}
		cfg := readJSON(t, path)
		b, ok := lookupRoot(cfg, "a.b")
		if !ok {
			t.Fatalf("missing a.b in %#v", cfg)
		}
		if entry, ok := b["magpie"].(map[string]any); !ok || entry["url"] != "http://127.0.0.1:8080/mcp" {
			t.Errorf("a.b.magpie = %#v", b["magpie"])
		}
	})

	t.Run("merges_preserving_sibling_in_a", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cfg.json")
		writeConfig(t, path, `{"a":{"c":true,"b":{"other":{"url":"http://x"}}}}`)
		if err := MergeKey(path, "a.b", "magpie", map[string]any{"url": "http://127.0.0.1:8080/mcp"}); err != nil {
			t.Fatalf("MergeKey: %v", err)
		}
		cfg := readJSON(t, path)
		a := cfg["a"].(map[string]any)
		if a["c"] != true {
			t.Errorf("sibling a.c dropped: %#v", a)
		}
		b := a["b"].(map[string]any)
		if _, ok := b["other"]; !ok {
			t.Errorf("sibling a.b.other dropped: %#v", b)
		}
		if _, ok := b["magpie"]; !ok {
			t.Errorf("a.b.magpie missing: %#v", b)
		}
	})

	t.Run("refuses_non_object_child", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cfg.json")
		orig := `{"a":{"b":"nope"}}`
		writeConfig(t, path, orig)
		err := MergeKey(path, "a.b", "magpie", map[string]any{"url": "http://127.0.0.1/mcp"})
		if err == nil || !strings.Contains(err.Error(), "a.b is string, want an object — not overwriting") {
			t.Fatalf("err = %v, want non-object error for a.b", err)
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if string(raw) != orig {
			t.Errorf("file modified on error: %s", raw)
		}
	})

	t.Run("refuses_non_object_parent", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cfg.json")
		orig := `{"a":"nope"}`
		writeConfig(t, path, orig)
		err := MergeKey(path, "a.b", "magpie", map[string]any{"url": "http://127.0.0.1/mcp"})
		if err == nil || !strings.Contains(err.Error(), "a is string, want an object — not overwriting") {
			t.Fatalf("err = %v, want non-object error for a", err)
		}
	})

	t.Run("rejects_too_deep_root_key", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "cfg.json")
		err := MergeKey(path, "a.b.c", "magpie", map[string]any{"url": "http://127.0.0.1/mcp"})
		if err == nil || !strings.Contains(err.Error(), "too deep") {
			t.Fatalf("err = %v, want too deep error", err)
		}
	})
}

func TestCheckConfig_OpencodeV1Fallback(t *testing.T) {
	t.Parallel()
	spec, ok := Lookup("opencode")
	if !ok {
		t.Fatal("opencode spec missing")
	}
	path := filepath.Join(t.TempDir(), "opencode.json")
	writeConfig(t, path, `{"mcp":{"magpie":{"type":"local","command":["/opt/magpie","serve"],"enabled":true}}}`)
	exe, configured, err := CheckConfig(spec, path, "magpie")
	if err != nil || !configured || exe != "/opt/magpie" {
		t.Fatalf("CheckConfig V1 fallback = (%q, %v, %v), want (/opt/magpie, true, nil)", exe, configured, err)
	}
}

func TestRemoteURL(t *testing.T) {
	t.Parallel()

	t.Run("json_url", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("cursor")
		path := filepath.Join(t.TempDir(), "mcp.json")
		writeConfig(t, path, `{"mcpServers":{"magpie-desktop":{"url":"http://127.0.0.1:41234/mcp","headers":{"Authorization":"Bearer tok"}}}}`)
		u, ok, err := RemoteURL(spec, path, "magpie-desktop")
		if err != nil || !ok || u != "http://127.0.0.1:41234/mcp" {
			t.Fatalf("RemoteURL = (%q, %v, %v), want (url, true, nil)", u, ok, err)
		}
	})

	t.Run("json_serverUrl_windsurf", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("windsurf")
		path := filepath.Join(t.TempDir(), "mcp_config.json")
		writeConfig(t, path, `{"mcpServers":{"magpie-desktop":{"serverUrl":"http://127.0.0.1:41234/mcp"}}}`)
		u, ok, err := RemoteURL(spec, path, "magpie-desktop")
		if err != nil || !ok || u != "http://127.0.0.1:41234/mcp" {
			t.Fatalf("RemoteURL windsurf = (%q, %v, %v)", u, ok, err)
		}
	})

	t.Run("json_dotted_opencode_v2", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("opencode")
		path := filepath.Join(t.TempDir(), "opencode.json")
		writeConfig(t, path, `{"mcp":{"servers":{"magpie-desktop":{"type":"remote","url":"http://127.0.0.1:41234/mcp","oauth":false}}}}`)
		u, ok, err := RemoteURL(spec, path, "magpie-desktop")
		if err != nil || !ok || u != "http://127.0.0.1:41234/mcp" {
			t.Fatalf("RemoteURL opencode = (%q, %v, %v)", u, ok, err)
		}
	})

	t.Run("toml_url", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("codex")
		path := filepath.Join(t.TempDir(), "config.toml")
		writeConfig(t, path, "[mcp_servers.magpie-desktop]\nurl = \"http://127.0.0.1:41234/mcp\"\nhttp_headers = { Authorization = \"Bearer t\" }\n")
		u, ok, err := RemoteURL(spec, path, "magpie-desktop")
		if err != nil || !ok || u != "http://127.0.0.1:41234/mcp" {
			t.Fatalf("RemoteURL codex = (%q, %v, %v)", u, ok, err)
		}
	})

	t.Run("missing_file", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("cursor")
		u, ok, err := RemoteURL(spec, filepath.Join(t.TempDir(), "missing.json"), "magpie-desktop")
		if err != nil || ok || u != "" {
			t.Fatalf("RemoteURL missing = (%q, %v, %v), want (\"\", false, nil)", u, ok, err)
		}
	})

	t.Run("entry_without_url", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("cursor")
		path := filepath.Join(t.TempDir(), "mcp.json")
		writeConfig(t, path, `{"mcpServers":{"magpie-desktop":{"command":"/opt/magpie","args":["serve"]}}}`)
		u, ok, err := RemoteURL(spec, path, "magpie-desktop")
		if err != nil || !ok || u != "" {
			t.Fatalf("RemoteURL stdio = (%q, %v, %v), want (\"\", true, nil)", u, ok, err)
		}
	})

	t.Run("toml_entry_without_url", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("codex")
		path := filepath.Join(t.TempDir(), "config.toml")
		writeConfig(t, path, "[mcp_servers.magpie-desktop]\ncommand = \"/opt/magpie\"\nargs = [\"serve\"]\n")
		u, ok, err := RemoteURL(spec, path, "magpie-desktop")
		if err != nil || !ok || u != "" {
			t.Fatalf("RemoteURL toml stdio = (%q, %v, %v), want (\"\", true, nil)", u, ok, err)
		}
	})

	t.Run("jsonc_propagates", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("zed")
		path := filepath.Join(t.TempDir(), "settings.json")
		writeConfig(t, path, "{\n  // comment\n  \"theme\": \"One Dark\"\n}\n")
		_, _, err := RemoteURL(spec, path, "magpie-desktop")
		if !errors.Is(err, ErrJSONC) {
			t.Fatalf("RemoteURL jsonc err = %v, want ErrJSONC", err)
		}
	})

	t.Run("non_object_entry_errors", func(t *testing.T) {
		t.Parallel()
		spec, _ := Lookup("cursor")
		path := filepath.Join(t.TempDir(), "mcp.json")
		writeConfig(t, path, `{"mcpServers":{"magpie-desktop":"not-an-object"}}`)
		_, configured, err := RemoteURL(spec, path, "magpie-desktop")
		if err == nil || !configured {
			t.Fatalf("RemoteURL non-object = (_, %v, %v), want (_, true, err)", configured, err)
		}
	})
}
