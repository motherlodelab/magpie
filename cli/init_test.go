package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/mcp/clients"
)

// ---- helpers (scoped to this file; the merge/path cases live in mcp/clients) ----

func exe(t *testing.T) string { // os.Executable() = test binary, not "magpie"
	t.Helper()
	p, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func withInitDirs(t *testing.T, d clients.Dirs) {
	t.Helper()
	prev := initUserDirs
	initUserDirs = func() (clients.Dirs, error) { return d, nil }
	t.Cleanup(func() { initUserDirs = prev })
}

// ---- buildStanza (US-1) ----

func TestBuildStanza(t *testing.T) {
	st, err := buildStanza()
	if err != nil {
		t.Fatal(err)
	}
	if want := exe(t); st.Command != want { // test binary, not "magpie"
		t.Errorf("command = %q, want %q", st.Command, want)
	}
	if !filepath.IsAbs(st.Command) {
		t.Errorf("command %q not absolute", st.Command)
	}
	if !reflect.DeepEqual(st.Args, []string{"serve"}) {
		t.Errorf("args = %#v, want [serve]", st.Args)
	}
}

// ---- command-level wiring (US-1, US-3, US-4) ----

func TestInit_ClaudeCode_CleanDir(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init", "--client", "claude-code"})
	_, _ = captureOutput(t, func() {
		if err := root.Execute(); err != nil {
			t.Fatalf("init: %v", err)
		}
	})
	raw, err := os.ReadFile(filepath.Join(tmp, ".mcp.json"))
	if err != nil {
		t.Fatalf(".mcp.json not created in cwd: %v", err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	m, ok := cfg.MCPServers["magpie"]
	if !ok {
		t.Fatal("no magpie entry")
	}
	if want := exe(t); m.Command != want { // test binary, not "magpie"
		t.Errorf("command = %q, want %q", m.Command, want)
	}
	if !reflect.DeepEqual(m.Args, []string{"serve"}) {
		t.Errorf("args = %#v, want [serve]", m.Args)
	}
}

func TestInit_GenericStdout(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init", "--client", "generic"})
	out, _ := captureOutput(t, func() {
		if err := root.Execute(); err != nil {
			t.Fatalf("init: %v", err)
		}
	})
	var st struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("stdout does not parse as stanza: %v\nout: %q", err, out)
	}
	if want := exe(t); st.Command != want || !reflect.DeepEqual(st.Args, []string{"serve"}) {
		t.Errorf("stanza = %+v, want command+serve", st)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("generic wrote files: %v", entries)
	}
}

func TestInit_DryRunWritesNothing(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init", "--client", "claude-code", "--dry-run"})
	out, _ := captureOutput(t, func() {
		if err := root.Execute(); err != nil {
			t.Fatalf("init: %v", err)
		}
	})
	var st struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("stdout does not parse as stanza: %v\nout: %q", err, out)
	}
	if want := exe(t); st.Command != want || !reflect.DeepEqual(st.Args, []string{"serve"}) {
		t.Errorf("stanza = %+v, want command+serve", st)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".mcp.json")); !os.IsNotExist(err) {
		t.Errorf(".mcp.json exists after --dry-run (stat err %v)", err)
	}
}

func TestInit_DryRun_ClientFormats(t *testing.T) {
	d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
	withInitDirs(t, d)

	t.Run("codex_toml", func(t *testing.T) {
		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--client", "codex", "--dry-run"})
		out, _ := captureOutput(t, func() {
			if err := root.Execute(); err != nil {
				t.Fatalf("init codex dry-run: %v", err)
			}
		})
		if !strings.Contains(out, "[mcp_servers.magpie]") || !strings.Contains(out, `args = ["serve"]`) {
			t.Errorf("unexpected codex dry-run output:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(d.Home, ".codex")); !os.IsNotExist(err) {
			t.Errorf("dry-run created .codex dir")
		}
	})

	t.Run("opencode_json", func(t *testing.T) {
		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--client", "opencode", "--dry-run"})
		out, _ := captureOutput(t, func() {
			if err := root.Execute(); err != nil {
				t.Fatalf("init opencode dry-run: %v", err)
			}
		})
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("parse opencode dry-run: %v\n%s", err, out)
		}
		if got["type"] != "local" {
			t.Errorf("opencode dry-run = %#v, want type=local", got)
		}
		if _, hasEnabled := got["enabled"]; hasEnabled {
			t.Errorf("opencode dry-run should not include deprecated enabled key: %#v", got)
		}
	})
}

func TestInit_UnknownClient(t *testing.T) {
	t.Chdir(t.TempDir())
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init", "--client", "nope"})
	err := root.Execute()
	if err == nil {
		t.Fatal("want error for unknown client, got nil")
	}
	if code := exitCode(err); code != 2 {
		t.Errorf("exitCode = %d, want 2", code)
	}
	for _, name := range append(clients.Names(), "generic") {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error must list %q, got: %v", name, err)
		}
	}
}

func TestInit_MissingClientFlag(t *testing.T) {
	t.Chdir(t.TempDir())
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init"})
	err := root.Execute()
	if err == nil {
		t.Fatal("want error for missing mode flag, got nil")
	}
	if code := exitCode(err); code != 2 {
		t.Errorf("exitCode = %d, want 2", code)
	}
}

func TestInit_MutualExclusion(t *testing.T) {
	cases := [][]string{
		{"init"},
		{"init", "--client", "cursor", "--all"},
		{"init", "--client", "cursor", "--check"},
		{"init", "--all", "--check"},
		{"init", "--client", "cursor", "--all", "--check"},
		{"init", "--check", "--dry-run"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args[1:], "_"), func(t *testing.T) {
			resetGlobals()
			root := rootCmd()
			root.SetArgs(args)
			err := root.Execute()
			if err == nil {
				t.Fatalf("args %v: want error, got nil", args)
			}
			if code := exitCode(err); code != 2 {
				t.Errorf("args %v: exitCode = %d, want 2 (err=%v)", args, code, err)
			}
		})
	}
}

func TestInit_All(t *testing.T) {
	d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
	withInitDirs(t, d)

	// Install parent dirs for cursor, pi, codex, zed, plus project-scoped .vscode.
	for _, dir := range []string{
		filepath.Join(d.Home, ".cursor"),
		filepath.Join(d.Home, ".pi", "agent"),
		filepath.Join(d.Home, ".codex"),
		filepath.Join(d.ConfigDir, "zed"),
		filepath.Join(d.CWD, ".vscode"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init", "--all"})
	out, _ := captureOutput(t, func() {
		if err := root.Execute(); err != nil {
			t.Fatalf("init --all: %v", err)
		}
	})

	wantExe := exe(t)
	for _, id := range []string{"cursor", "pi", "codex", "zed"} {
		spec, _ := clients.Lookup(id)
		gotExe, configured, err := clients.CheckConfig(spec, spec.Path(d), "magpie")
		if err != nil || !configured || gotExe != wantExe {
			t.Errorf("%s: CheckConfig = (%q, %v, %v), want (%q, true, nil)", id, gotExe, configured, err, wantExe)
		}
		if !strings.Contains(out, "wrote "+id) {
			t.Errorf("stdout missing 'wrote %s':\n%s", id, out)
		}
	}

	// Project-scoped configs must NOT be written by --all.
	for _, proj := range []string{
		filepath.Join(d.CWD, ".mcp.json"),
		filepath.Join(d.CWD, ".vscode", "mcp.json"),
	} {
		if _, err := os.Stat(proj); !os.IsNotExist(err) {
			t.Errorf("--all wrote project-scoped file %s", proj)
		}
	}

	// Uninstalled global client dirs must NOT be created.
	for _, absent := range []string{
		filepath.Join(d.ConfigDir, "Claude"),
		filepath.Join(d.Home, ".codeium"),
		filepath.Join(d.ConfigDir, "opencode"),
		filepath.Join(d.ConfigDir, "Code"),
	} {
		if _, err := os.Stat(absent); !os.IsNotExist(err) {
			t.Errorf("--all created uninstalled dir %s", absent)
		}
	}
}

func TestInit_AllDryRun(t *testing.T) {
	d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
	withInitDirs(t, d)

	cursorDir := filepath.Join(d.Home, ".cursor")
	codexDir := filepath.Join(d.Home, ".codex")
	for _, dir := range []string{cursorDir, codexDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init", "--all", "--dry-run"})
	out, _ := captureOutput(t, func() {
		if err := root.Execute(); err != nil {
			t.Fatalf("init --all --dry-run: %v", err)
		}
	})

	if !strings.Contains(out, "would write cursor") || !strings.Contains(out, "would write codex") {
		t.Errorf("dry-run stdout missing planned writes:\n%s", out)
	}
	for _, p := range []string{
		filepath.Join(cursorDir, "mcp.json"),
		filepath.Join(codexDir, "config.toml"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("--all --dry-run wrote file %s", p)
		}
	}
}

func TestInit_ZedJSONC_RefusalPrintsSnippet(t *testing.T) {
	d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
	withInitDirs(t, d)

	zedDir := filepath.Join(d.ConfigDir, "zed")
	if err := os.MkdirAll(zedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	zedPath := filepath.Join(zedDir, "settings.json")
	original := "{\n  // user comment\n  \"theme\": \"One Dark\"\n}\n"
	if err := os.WriteFile(zedPath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"init", "--client", "zed"})
	var runErr error
	_, errOut := captureOutput(t, func() {
		runErr = root.Execute()
	})
	if runErr == nil {
		t.Fatal("want error on Zed JSONC config, got nil")
	}
	if !strings.Contains(errOut, `"context_servers"`) {
		t.Errorf("stderr should print paste snippet for Zed, got:\n%s", errOut)
	}
	after, err := os.ReadFile(zedPath)
	if err != nil || string(after) != original {
		t.Fatalf("Zed settings.json modified on JSONC refusal")
	}
	if _, err := os.Stat(zedPath + ".magpie.bak"); !os.IsNotExist(err) {
		t.Errorf(".magpie.bak created on JSONC refusal")
	}
}

func TestInit_Check_HealthyAndBroken(t *testing.T) {
	t.Run("healthy_json_and_toml_and_mcp_handshake", func(t *testing.T) {
		d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
		withInitDirs(t, d)

		for _, dir := range []string{
			filepath.Join(d.Home, ".cursor"),
			filepath.Join(d.Home, ".codex"),
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		// Configure via --all so real current test binary (executable) is written.
		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--all"})
		_, _ = captureOutput(t, func() {
			if err := root.Execute(); err != nil {
				t.Fatalf("init --all: %v", err)
			}
		})

		resetGlobals()
		root = rootCmd()
		root.SetArgs([]string{"init", "--check"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr != nil {
			t.Fatalf("init --check failed: %v\nstdout:\n%s", runErr, out)
		}
		for _, want := range []string{"OK   cursor", "OK   codex", "OK   mcp (in-process): initialize + tools/list"} {
			if !strings.Contains(out, want) {
				t.Errorf("stdout missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("broken_missing_binary_exits_1", func(t *testing.T) {
		d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
		withInitDirs(t, d)

		cursorDir := filepath.Join(d.Home, ".cursor")
		if err := os.MkdirAll(cursorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cursorSpec, _ := clients.Lookup("cursor")
		if err := clients.WriteStdio(cursorSpec, cursorSpec.Path(d), "magpie", "/nonexistent/magpie"); err != nil {
			t.Fatal(err)
		}

		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--check"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr == nil {
			t.Fatalf("want error for missing binary, got nil\nstdout:\n%s", out)
		}
		if code := exitCode(runErr); code != 1 {
			t.Errorf("exitCode = %d, want 1", code)
		}
		if !strings.Contains(out, "FAIL cursor") || !strings.Contains(out, "/nonexistent/magpie") {
			t.Errorf("stdout missing failure detail:\n%s", out)
		}
	})

	t.Run("broken_non_executable_binary_exits_1", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("posix execute bit only")
		}
		d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
		withInitDirs(t, d)

		cursorDir := filepath.Join(d.Home, ".cursor")
		if err := os.MkdirAll(cursorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		nonExec := filepath.Join(t.TempDir(), "not-exec-magpie")
		if err := os.WriteFile(nonExec, []byte("#!/bin/sh\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cursorSpec, _ := clients.Lookup("cursor")
		if err := clients.WriteStdio(cursorSpec, cursorSpec.Path(d), "magpie", nonExec); err != nil {
			t.Fatal(err)
		}

		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--check"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr == nil {
			t.Fatalf("want error for non-executable binary, got nil\nstdout:\n%s", out)
		}
		if code := exitCode(runErr); code != 1 {
			t.Errorf("exitCode = %d, want 1", code)
		}
		if !strings.Contains(out, "not executable") {
			t.Errorf("stdout missing 'not executable':\n%s", out)
		}
	})

	t.Run("broken_corrupt_config_exits_1", func(t *testing.T) {
		d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
		withInitDirs(t, d)

		cursorDir := filepath.Join(d.Home, ".cursor")
		if err := os.MkdirAll(cursorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cursorDir, "mcp.json"), []byte("{not-json"), 0o644); err != nil {
			t.Fatal(err)
		}

		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--check"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr == nil || exitCode(runErr) != 1 {
			t.Fatalf("want exit 1 for corrupt config, got err=%v\nstdout:\n%s", runErr, out)
		}
		if !strings.Contains(out, "FAIL cursor") {
			t.Errorf("stdout missing 'FAIL cursor':\n%s", out)
		}
	})

	t.Run("zed_jsonc_skipped_not_broken", func(t *testing.T) {
		d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
		withInitDirs(t, d)

		zedSpec, _ := clients.Lookup("zed")
		zedPath := zedSpec.Path(d)
		if err := os.MkdirAll(filepath.Dir(zedPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(zedPath, []byte("{\n  // Zed JSONC comment\n  \"theme\": \"One Dark\"\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--check"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr != nil {
			t.Fatalf("init --check with Zed JSONC failed: %v\nstdout:\n%s", runErr, out)
		}
		if !strings.Contains(out, "SKIP zed") || !strings.Contains(out, "JSONC comments (manual config)") {
			t.Errorf("stdout missing SKIP zed JSONC line:\n%s", out)
		}
		if strings.Contains(out, "FAIL zed") {
			t.Errorf("stdout must not FAIL zed on JSONC:\n%s", out)
		}
	})

	t.Run("path_command_magpie_ok", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("posix executable script in PATH")
		}
		d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
		withInitDirs(t, d)

		binDir := t.TempDir()
		fakeMagpie := filepath.Join(binDir, "magpie")
		if err := os.WriteFile(fakeMagpie, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		cursorDir := filepath.Join(d.Home, ".cursor")
		if err := os.MkdirAll(cursorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cursorSpec, _ := clients.Lookup("cursor")
		if err := clients.WriteStdio(cursorSpec, cursorSpec.Path(d), "magpie", "magpie"); err != nil {
			t.Fatal(err)
		}

		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--check"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr != nil {
			t.Fatalf("init --check with bare PATH command failed: %v\nstdout:\n%s", runErr, out)
		}
		if !strings.Contains(out, "OK   cursor") || !strings.Contains(out, ": magpie") {
			t.Errorf("stdout missing OK cursor for PATH command:\n%s", out)
		}
	})

	t.Run("http_url_entry_ok", func(t *testing.T) {
		d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
		withInitDirs(t, d)

		cursorDir := filepath.Join(d.Home, ".cursor")
		if err := os.MkdirAll(cursorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cursorSpec, _ := clients.Lookup("cursor")
		if err := clients.Merge(cursorSpec.Path(d), "magpie", map[string]any{
			"url": "http://127.0.0.1:8080/mcp",
		}); err != nil {
			t.Fatal(err)
		}

		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--check"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr != nil {
			t.Fatalf("init --check with HTTP URL entry failed: %v\nstdout:\n%s", runErr, out)
		}
		if !strings.Contains(out, "OK   cursor") || !strings.Contains(out, ": http") {
			t.Errorf("stdout missing OK cursor http:\n%s", out)
		}
	})
}

func TestInitList_JSONAndTable(t *testing.T) {
	d := clients.Dirs{CWD: t.TempDir(), Home: t.TempDir(), ConfigDir: t.TempDir()}
	withInitDirs(t, d)

	// Install two global clients: cursor (configured) and codex (unconfigured),
	// plus project-scoped claude-code with .mcp.json configured.
	for _, dir := range []string{
		filepath.Join(d.Home, ".cursor"),
		filepath.Join(d.Home, ".codex"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cursorSpec, _ := clients.Lookup("cursor")
	if err := clients.WriteStdio(cursorSpec, cursorSpec.Path(d), "magpie", exe(t)); err != nil {
		t.Fatal(err)
	}
	ccSpec, _ := clients.Lookup("claude-code")
	if err := clients.Merge(ccSpec.Path(d), "magpie", map[string]any{"url": "http://127.0.0.1:8080/mcp"}); err != nil {
		t.Fatal(err)
	}

	t.Run("json_output", func(t *testing.T) {
		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--list", "--json"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr != nil {
			t.Fatalf("init --list --json: %v", runErr)
		}
		var rows []InitClientStatus
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatalf("decode json: %v\nout:\n%s", err, out)
		}
		if len(rows) != len(clients.Names()) {
			t.Fatalf("len(rows) = %d, want %d", len(rows), len(clients.Names()))
		}
		byID := map[string]InitClientStatus{}
		for _, r := range rows {
			byID[r.ID] = r
		}
		if c := byID["cursor"]; !c.Detected || !c.Configured || c.ProjectScoped {
			t.Errorf("cursor = %+v, want detected=true configured=true project_scoped=false", c)
		}
		if c := byID["codex"]; !c.Detected || c.Configured || c.ProjectScoped {
			t.Errorf("codex = %+v, want detected=true configured=false project_scoped=false", c)
		}
		if c := byID["claude-code"]; c.Detected || !c.Configured || !c.ProjectScoped {
			t.Errorf("claude-code = %+v, want detected=false configured=true project_scoped=true", c)
		}
		if c := byID["vscode"]; c.Detected || c.Configured || !c.ProjectScoped {
			t.Errorf("vscode = %+v, want detected=false configured=false project_scoped=true", c)
		}
	})

	t.Run("table_output", func(t *testing.T) {
		resetGlobals()
		root := rootCmd()
		root.SetArgs([]string{"init", "--list"})
		var runErr error
		out, _ := captureOutput(t, func() {
			runErr = root.Execute()
		})
		if runErr != nil {
			t.Fatalf("init --list: %v", runErr)
		}
		for _, want := range []string{"CLIENT", "cursor", "codex", "claude-code", "project", "global"} {
			if !strings.Contains(out, want) {
				t.Errorf("table missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("flag_conflicts_exit_2", func(t *testing.T) {
		bad := [][]string{
			{"init", "--list", "--all"},
			{"init", "--list", "--client", "cursor"},
			{"init", "--list", "--check"},
			{"init", "--list", "--dry-run"},
			{"init", "--all", "--json"},
			{"init", "--json"},
		}
		for _, args := range bad {
			resetGlobals()
			root := rootCmd()
			root.SetArgs(args)
			err := root.Execute()
			if err == nil || exitCode(err) != 2 {
				t.Errorf("args %v: err=%v (code=%d), want exit 2", args, err, exitCode(err))
			}
		}
	})
}
