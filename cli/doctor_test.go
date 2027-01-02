package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/mcp/clients"
	"github.com/motherlodelab/magpie/store"

	"github.com/zalando/go-keyring"
)

func newTestFakeBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "magpie-bin")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func newHealthyDoctorDeps(t *testing.T, out *bytes.Buffer) (doctorDeps, string) {
	t.Helper()
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)

	const secret = "sk-ant-doctor-secret-value-987654"
	if err := keyring.Set("magpie", "anthropic", secret); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("extract_provider: anthropic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "cache.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	closeDB(db)

	bin := newTestFakeBinary(t)
	mcpDir := t.TempDir()
	dirs := clients.Dirs{
		CWD:       mcpDir,
		Home:      filepath.Join(mcpDir, "home"),
		ConfigDir: filepath.Join(mcpDir, "config"),
	}
	mcpPath, err := clients.ConfigPath("claude-code", dirs)
	if err != nil {
		t.Fatal(err)
	}
	if err := clients.Merge(mcpPath, "magpie", map[string]any{
		"command": bin,
		"args":    []string{"serve"},
	}); err != nil {
		t.Fatal(err)
	}

	deps := doctorDeps{
		version:    "0.2.0-test",
		executable: func() (string, error) { return bin, nil },
		cfgPath:    cfgPath,
		dbPath:     dbPath,
		legacyDBPath: func() string {
			return filepath.Join(dir, "legacy-cache.db")
		},
		dataDBPath: func() string {
			return filepath.Join(dir, "data-cache.db")
		},
		browserProbe: func() fetch.BrowserInfo {
			return fetch.BrowserInfo{
				Found:  true,
				Source: "system",
				Path:   "/usr/bin/chromium",
			}
		},
		proxyEnv: func() (string, string, string) { return "", "", "" },
		mcpDirs:  func() (clients.Dirs, error) { return dirs, nil },
		stdout:   out,
	}
	return deps, secret
}

func decodeDoctorChecks(t *testing.T, raw string) []doctorCheck {
	t.Helper()
	var checks []doctorCheck
	if err := json.Unmarshal([]byte(raw), &checks); err != nil {
		t.Fatalf("invalid JSON output: %v\nraw:\n%s", err, raw)
	}
	return checks
}

func findCheck(t *testing.T, checks []doctorCheck, name string) doctorCheck {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not found in %+v", name, checks)
	return doctorCheck{}
}

func TestDoctor_AllHealthy(t *testing.T) {
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")

	var out bytes.Buffer
	deps, secret := newHealthyDoctorDeps(t, &out)

	if err := runDoctor(deps, true); err != nil {
		t.Fatalf("runDoctor(--json) error = %v", err)
	}
	raw := out.String()
	if strings.Contains(raw, secret) {
		t.Fatalf("secret key leaked in JSON output: %s", raw)
	}

	checks := decodeDoctorChecks(t, raw)
	wantNames := []string{"binary", "config", "cache_db", "browser", "auth", "proxy", "mcp_clients"}
	if len(checks) != len(wantNames) {
		t.Fatalf("got %d checks, want %d: %+v", len(checks), len(wantNames), checks)
	}
	for i, name := range wantNames {
		if checks[i].Name != name {
			t.Errorf("checks[%d].Name = %q, want %q", i, checks[i].Name, name)
		}
		if checks[i].Status != "ok" {
			t.Errorf("check %q status = %q (detail=%q fix=%q), want ok", checks[i].Name, checks[i].Status, checks[i].Detail, checks[i].Fix)
		}
	}

	// Human output also succeeds and never prints secrets.
	out.Reset()
	if err := runDoctor(deps, false); err != nil {
		t.Fatalf("runDoctor(human) error = %v", err)
	}
	human := out.String()
	if strings.Contains(human, secret) {
		t.Fatalf("secret key leaked in human output: %s", human)
	}
	for _, name := range wantNames {
		if !strings.Contains(human, "[ok  ] "+name+":") {
			t.Errorf("human output missing ok line for %q:\n%s", name, human)
		}
	}
}

func TestDoctor_WarningsStayZero(t *testing.T) {
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")

	var out bytes.Buffer
	deps, _ := newHealthyDoctorDeps(t, &out)
	// Clear keyring so auth check warns.
	keyring.MockInit()

	// Missing browser inside a container without MAGPIE_CHROME_NO_SANDBOX=1.
	deps.browserProbe = func() fetch.BrowserInfo {
		return fetch.BrowserInfo{Found: false, InContainer: true, NoSandbox: false}
	}

	// Plaintext api_key in world-readable config file → warn.
	if err := os.WriteFile(deps.cfgPath, []byte("extract_provider: anthropic\napi_key: not-used\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(deps.cfgPath, 0o644); err != nil {
		t.Fatal(err)
	}

	// Point MCP client at a nonexistent binary → warn.
	dirs, err := deps.mcpDirs()
	if err != nil {
		t.Fatal(err)
	}
	mcpPath, err := clients.ConfigPath("claude-code", dirs)
	if err != nil {
		t.Fatal(err)
	}
	if err := clients.Merge(mcpPath, "magpie", map[string]any{
		"command": filepath.Join(t.TempDir(), "missing-magpie"),
		"args":    []string{"serve"},
	}); err != nil {
		t.Fatal(err)
	}

	if err := runDoctor(deps, true); err != nil {
		t.Fatalf("warnings must exit 0, got err = %v", err)
	}
	checks := decodeDoctorChecks(t, out.String())

	if c := findCheck(t, checks, "config"); c.Status != "warn" || !strings.Contains(c.Fix, "0600") {
		t.Errorf("config check = %+v, want warn with 0600 fix", c)
	}
	if c := findCheck(t, checks, "browser"); c.Status != "warn" || !strings.Contains(c.Fix, "MAGPIE_CHROME_NO_SANDBOX") {
		t.Errorf("browser check = %+v, want warn with MAGPIE_CHROME_NO_SANDBOX hint", c)
	}
	if c := findCheck(t, checks, "auth"); c.Status != "warn" || !strings.Contains(c.Fix, "MAGPIE_ANTHROPIC_API_KEY") {
		t.Errorf("auth check = %+v, want warn with setKeyHint", c)
	}
	if c := findCheck(t, checks, "mcp_clients"); c.Status != "warn" || !strings.Contains(c.Fix, "magpie init") {
		t.Errorf("mcp_clients check = %+v, want warn with init fix", c)
	}
}

func TestDoctor_FailuresExitOne(t *testing.T) {
	t.Run("invalid YAML config", func(t *testing.T) {
		var out bytes.Buffer
		deps, _ := newHealthyDoctorDeps(t, &out)
		if err := os.WriteFile(deps.cfgPath, []byte(":\t[broken yaml"), 0o600); err != nil {
			t.Fatal(err)
		}

		err := runDoctor(deps, true)
		if codeOf(err) != 1 {
			t.Fatalf("exit code = %d (err=%v), want 1", codeOf(err), err)
		}
		// Even on exit 1, stdout must remain a valid JSON array.
		checks := decodeDoctorChecks(t, out.String())
		if c := findCheck(t, checks, "config"); c.Status != "fail" || c.Fix == "" {
			t.Errorf("config check = %+v, want fail with fix", c)
		}
	})

	t.Run("malformed MAGPIE_PROXY", func(t *testing.T) {
		var out bytes.Buffer
		deps, _ := newHealthyDoctorDeps(t, &out)
		const proxySecret = "super-secret-proxy-pass"
		deps.proxyEnv = func() (string, string, string) {
			return "", "ftp://user:" + proxySecret + "@proxy.example:8080", ""
		}

		err := runDoctor(deps, true)
		if codeOf(err) != 1 {
			t.Fatalf("exit code = %d (err=%v), want 1", codeOf(err), err)
		}
		if strings.Contains(out.String(), proxySecret) {
			t.Fatalf("proxy secret leaked in output:\n%s", out.String())
		}
		checks := decodeDoctorChecks(t, out.String())
		if c := findCheck(t, checks, "proxy"); c.Status != "fail" || c.Fix == "" {
			t.Errorf("proxy check = %+v, want fail with fix", c)
		}
	})

	t.Run("invalid MAGPIE_PROXY_FILE", func(t *testing.T) {
		var out bytes.Buffer
		deps, _ := newHealthyDoctorDeps(t, &out)
		badFile := filepath.Join(t.TempDir(), "proxies.txt")
		if err := os.WriteFile(badFile, []byte("not-a-valid-proxy-line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		deps.proxyEnv = func() (string, string, string) {
			return badFile, "", ""
		}

		err := runDoctor(deps, true)
		if codeOf(err) != 1 {
			t.Fatalf("exit code = %d (err=%v), want 1", codeOf(err), err)
		}
		checks := decodeDoctorChecks(t, out.String())
		if c := findCheck(t, checks, "proxy"); c.Status != "fail" {
			t.Errorf("proxy check = %+v, want fail", c)
		}
	})

	t.Run("unwritable DB path", func(t *testing.T) {
		var out bytes.Buffer
		deps, _ := newHealthyDoctorDeps(t, &out)
		// Place a regular file where the parent directory would be — works on all OSes and even as root.
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		deps.dbPath = filepath.Join(blocker, "cache.db")

		err := runDoctor(deps, true)
		if codeOf(err) != 1 {
			t.Fatalf("exit code = %d (err=%v), want 1", codeOf(err), err)
		}
		checks := decodeDoctorChecks(t, out.String())
		if c := findCheck(t, checks, "cache_db"); c.Status != "fail" || c.Fix == "" {
			t.Errorf("cache_db check = %+v, want fail with fix", c)
		}
	})

	t.Run("corrupt DB file", func(t *testing.T) {
		var out bytes.Buffer
		deps, _ := newHealthyDoctorDeps(t, &out)
		corrupt := filepath.Join(t.TempDir(), "corrupt.db")
		if err := os.WriteFile(corrupt, []byte("this is not a sqlite file"), 0o600); err != nil {
			t.Fatal(err)
		}
		deps.dbPath = corrupt

		err := runDoctor(deps, true)
		if codeOf(err) != 1 {
			t.Fatalf("exit code = %d (err=%v), want 1", codeOf(err), err)
		}
		checks := decodeDoctorChecks(t, out.String())
		if c := findCheck(t, checks, "cache_db"); c.Status != "fail" || c.Fix == "" {
			t.Errorf("cache_db check = %+v, want fail with fix", c)
		}
	})
}

func TestDoctor_MissingConfigIsOKAndLegacyDBNoted(t *testing.T) {
	var out bytes.Buffer
	deps, _ := newHealthyDoctorDeps(t, &out)
	deps.cfgPath = filepath.Join(t.TempDir(), "does-not-exist.yaml")
	deps.legacyDBPath = func() string { return deps.dbPath }
	deps.dataDBPath = func() string { return filepath.Join(t.TempDir(), "share", "magpie", "cache.db") }

	if err := runDoctor(deps, true); err != nil {
		t.Fatalf("runDoctor error = %v", err)
	}
	checks := decodeDoctorChecks(t, out.String())
	if c := findCheck(t, checks, "config"); c.Status != "ok" {
		t.Errorf("missing config check = %+v, want ok", c)
	}
	if c := findCheck(t, checks, "cache_db"); c.Status != "ok" || !strings.Contains(c.Detail, "legacy") {
		t.Errorf("legacy cache_db check = %+v, want ok with legacy note", c)
	}
}

func TestDoctor_NeverWritesKeyring(t *testing.T) {
	const envSecret = "sk-env-secret-never-store-or-print"
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", envSecret)
	t.Setenv("MAGPIE_API_KEY", "")

	var out bytes.Buffer
	deps, _ := newHealthyDoctorDeps(t, &out)
	// Reset to a completely empty mock keyring before doctor runs.
	keyring.MockInit()

	if err := runDoctor(deps, true); err != nil {
		t.Fatalf("runDoctor error = %v", err)
	}
	if strings.Contains(out.String(), envSecret) {
		t.Fatalf("env secret leaked in doctor output:\n%s", out.String())
	}
	if got, err := keyring.Get("magpie", "anthropic"); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("doctor wrote to keyring: Get = %q, err = %v (want ErrNotFound)", got, err)
	}
	checks := decodeDoctorChecks(t, out.String())
	if c := findCheck(t, checks, "auth"); c.Status != "ok" {
		t.Errorf("auth check = %+v, want ok", c)
	}
}

func TestDoctor_ProxyValidRedactsCredentials(t *testing.T) {
	var out bytes.Buffer
	deps, _ := newHealthyDoctorDeps(t, &out)
	const proxySecret = "my-secret-proxy-password"
	deps.proxyEnv = func() (string, string, string) {
		return "", "http://alice:" + proxySecret + "@proxy.internal:8888", "sticky-host"
	}

	if err := runDoctor(deps, true); err != nil {
		t.Fatalf("runDoctor error = %v", err)
	}
	raw := out.String()
	if strings.Contains(raw, proxySecret) || strings.Contains(raw, "alice") {
		t.Fatalf("proxy credentials leaked in output:\n%s", raw)
	}
	checks := decodeDoctorChecks(t, raw)
	if c := findCheck(t, checks, "proxy"); c.Status != "ok" || !strings.Contains(c.Detail, "proxy.internal:8888") {
		t.Errorf("proxy check = %+v, want ok with redacted host:port", c)
	}
}

func TestDoctor_CLICommandWiring(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX temp paths")
	}
	resetGlobals()
	t.Cleanup(resetGlobals)
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	t.Setenv("MAGPIE_PROXY", "")
	t.Setenv("MAGPIE_PROXY_FILE", "")
	t.Setenv("MAGPIE_PROXY_STRATEGY", "")
	t.Setenv("MAGPIE_OLLAMA_HOST", "")
	t.Setenv("OLLAMA_HOST", "")
	t.Setenv("MAGPIE_BASE_URL", "")

	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg-config"))
	t.Setenv("APPDATA", "")

	cfgPath := filepath.Join(dir, "config.yaml")
	dbPath := filepath.Join(dir, "cache.db")
	if err := os.WriteFile(cfgPath, []byte("extract_provider: ollama\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := rootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"--config", cfgPath, "--cache-db", dbPath, "doctor", "--json"})

	if err := root.Execute(); err != nil {
		t.Fatalf("magpie doctor --json failed: %v\nstderr: %s\nstdout: %s", err, stderr.String(), stdout.String())
	}
	checks := decodeDoctorChecks(t, stdout.String())
	if len(checks) != 7 {
		t.Fatalf("got %d checks, want 7", len(checks))
	}
	if c := findCheck(t, checks, "auth"); c.Status != "ok" || !strings.Contains(c.Detail, "ollama") || !strings.Contains(c.Detail, "http://127.0.0.1:11434/v1") {
		t.Errorf("auth check = %+v, want ok for keyless ollama with effective URL", c)
	}

	// Failure path via rootCmd(): stdout stays valid JSON, error goes to stderr, exit code is 1.
	if err := os.WriteFile(cfgPath, []byte(":\t[broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	root = rootCmd()
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"--config", cfgPath, "--cache-db", dbPath, "doctor", "--json"})
	var err error
	var edge string
	_, edge = captureOutput(t, func() { _, err = executeFor(root) })
	if codeOf(err) != 1 {
		t.Fatalf("broken config exit code = %d (err=%v), want 1", codeOf(err), err)
	}
	checks = decodeDoctorChecks(t, stdout.String())
	if c := findCheck(t, checks, "config"); c.Status != "fail" {
		t.Errorf("config check = %+v, want fail", c)
	}
	if edge == "" {
		t.Error("expected error output on stderr when doctor fails")
	}
}

func TestDoctor_ZedJSONCIsOKNotWarn(t *testing.T) {
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")

	var out bytes.Buffer
	deps, _ := newHealthyDoctorDeps(t, &out)
	dirs, err := deps.mcpDirs()
	if err != nil {
		t.Fatal(err)
	}
	zedSpec, ok := clients.Lookup("zed")
	if !ok {
		t.Fatal("zed spec missing")
	}
	zedPath := zedSpec.Path(dirs)
	if err := os.MkdirAll(filepath.Dir(zedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zedPath, []byte("{\n  // Zed comment\n  \"theme\": \"One Dark\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runDoctor(deps, true); err != nil {
		t.Fatalf("runDoctor error = %v", err)
	}
	checks := decodeDoctorChecks(t, out.String())
	c := findCheck(t, checks, "mcp_clients")
	if c.Status != "ok" {
		t.Errorf("mcp_clients with Zed JSONC = %+v, want status ok (not warn/fail)", c)
	}
	if strings.Contains(c.Fix, "magpie init --client zed") {
		t.Errorf("mcp_clients must not suggest magpie init --client zed on JSONC: %+v", c)
	}
}

func TestDoctor_ConfigCommentAPIKeyNotWarn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix perms only")
	}
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")

	var out bytes.Buffer
	deps, _ := newHealthyDoctorDeps(t, &out)
	if err := os.WriteFile(deps.cfgPath, []byte("# api_key: sk-commented-out\nextract_provider: anthropic\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(deps.cfgPath, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runDoctor(deps, true); err != nil {
		t.Fatalf("runDoctor error = %v", err)
	}
	checks := decodeDoctorChecks(t, out.String())
	if c := findCheck(t, checks, "config"); c.Status != "ok" {
		t.Errorf("commented # api_key should not warn: %+v", c)
	}
}

func TestDoctor_OllamaReportsEffectiveURL(t *testing.T) {
	tests := []struct {
		name       string
		cfgYAML    string
		magpieEnv  string
		ollamaEnv  string
		baseURLEnv string
		wantStatus string
		wantDetail string
	}{
		{
			name:       "default local daemon",
			cfgYAML:    "extract_provider: ollama\n",
			wantStatus: "ok",
			wantDetail: "http://127.0.0.1:11434/v1",
		},
		{
			name:       "config ollama_host beats env",
			cfgYAML:    "extract_provider: ollama\nollama_host: http://gpu-box:11434\n",
			magpieEnv:  "http://magpie-env:11434",
			ollamaEnv:  "http://ollama-env:11434",
			baseURLEnv: "http://base-env:11434/v1",
			wantStatus: "ok",
			wantDetail: "http://gpu-box:11434/v1",
		},
		{
			name:       "MAGPIE_OLLAMA_HOST beats OLLAMA_HOST",
			cfgYAML:    "extract_provider: ollama\n",
			magpieEnv:  "http://magpie-env:11434/",
			ollamaEnv:  "http://ollama-env:11434",
			wantStatus: "ok",
			wantDetail: "http://magpie-env:11434/v1",
		},
		{
			name:       "OLLAMA_HOST beats MAGPIE_BASE_URL",
			cfgYAML:    "extract_provider: ollama\n",
			ollamaEnv:  "http://ollama-env:11434",
			baseURLEnv: "http://base-env:11434/v1",
			wantStatus: "ok",
			wantDetail: "http://ollama-env:11434/v1",
		},
		{
			name:       "MAGPIE_BASE_URL fallback",
			cfgYAML:    "extract_provider: ollama\n",
			baseURLEnv: "http://base-env:11434/v1",
			wantStatus: "ok",
			wantDetail: "http://base-env:11434/v1",
		},
		{
			name:       "bad path fails doctor",
			cfgYAML:    "extract_provider: ollama\nollama_host: http://h/custom\n",
			wantStatus: "fail",
			wantDetail: "/custom",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MAGPIE_OLLAMA_HOST", tc.magpieEnv)
			t.Setenv("OLLAMA_HOST", tc.ollamaEnv)
			t.Setenv("MAGPIE_BASE_URL", tc.baseURLEnv)

			var out bytes.Buffer
			deps, _ := newHealthyDoctorDeps(t, &out)
			if err := os.WriteFile(deps.cfgPath, []byte(tc.cfgYAML), 0o600); err != nil {
				t.Fatal(err)
			}

			err := runDoctor(deps, true)
			if tc.wantStatus == "fail" {
				if codeOf(err) != 1 {
					t.Fatalf("runDoctor exit = %d (err=%v), want 1", codeOf(err), err)
				}
			} else if err != nil {
				t.Fatalf("runDoctor error = %v", err)
			}
			checks := decodeDoctorChecks(t, out.String())
			c := findCheck(t, checks, "auth")
			if c.Status != tc.wantStatus {
				t.Errorf("auth status = %q, want %q (check=%+v)", c.Status, tc.wantStatus, c)
			}
			if !strings.Contains(c.Detail, "ollama") || !strings.Contains(c.Detail, tc.wantDetail) {
				t.Errorf("auth detail = %q, want ollama and %q", c.Detail, tc.wantDetail)
			}
		})
	}
}

func TestDoctor_CacheDBWarn(t *testing.T) {
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "")
	t.Setenv("MAGPIE_API_KEY", "")

	var outOK bytes.Buffer
	depsOK, _ := newHealthyDoctorDeps(t, &outOK)
	depsOK.dbSizeBytes = func(*store.DB) (int64, error) { return store.CacheDBWarnBytes - 1, nil }
	if err := runDoctor(depsOK, true); err != nil {
		t.Fatalf("runDoctor ok: %v", err)
	}
	cOK := findCheck(t, decodeDoctorChecks(t, outOK.String()), "cache_db")
	if cOK.Status != "ok" {
		t.Errorf("below threshold status = %q, want ok (check=%+v)", cOK.Status, cOK)
	}

	var outWarn bytes.Buffer
	depsWarn, _ := newHealthyDoctorDeps(t, &outWarn)
	depsWarn.dbSizeBytes = func(*store.DB) (int64, error) { return store.CacheDBWarnBytes + (10 << 20), nil }
	if err := runDoctor(depsWarn, true); err != nil {
		t.Fatalf("runDoctor warn: %v", err)
	}
	cWarn := findCheck(t, decodeDoctorChecks(t, outWarn.String()), "cache_db")
	if cWarn.Status != "warn" {
		t.Errorf("above threshold status = %q, want warn (check=%+v)", cWarn.Status, cWarn)
	}
	if !strings.Contains(cWarn.Detail, "266.0 MiB") || !strings.Contains(cWarn.Fix, "magpie cache prune --older-than 90d --vacuum") {
		t.Errorf("warn check = %+v, want size and magpie cache prune recommendation", cWarn)
	}
}
