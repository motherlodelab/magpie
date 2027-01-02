package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/zalando/go-keyring"
)

// TestMain swaps the OS keyring for go-keyring's in-memory mock for the whole
// config test binary. APIKey's last tier reads the real Secret Service, so on
// a desktop session Redacted()/APIKey would otherwise read the operator's
// keyring (cli and scrape mock it for the same reason). Never a read of the
// real one; a test that needs the lookup to miss finds an empty mock.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

func isolatedXDG(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("APPDATA", "")
	return dir
}

func TestPrecedence(t *testing.T) {
	dir := isolatedXDG(t)
	cfgPath := filepath.Join(dir, "magpie", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("extract_provider: openai\nmodel: file-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_EXTRACT_PROVIDER", "ollama")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ExtractProvider != "ollama" {
		t.Errorf("env should beat file: %q", cfg.ExtractProvider)
	}
	if cfg.Model != "file-model" {
		t.Errorf("file value lost: %q", cfg.Model)
	}
	cfg.ApplyFlags(config.Flags{Provider: "anthropic", ProviderChanged: true})
	if cfg.ExtractProvider != "anthropic" {
		t.Errorf("flag should beat env: %q", cfg.ExtractProvider)
	}
	def, err := config.Load(filepath.Join(dir, "nonexistent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if def.ExtractProvider != "ollama" {
		t.Errorf("defaults+env: %q", def.ExtractProvider)
	}
}

func TestKeyLookupOrder(t *testing.T) {
	isolatedXDG(t)
	cfg := config.DefaultConfig()
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "env-key")
	if k := cfg.APIKey("anthropic"); k != "env-key" {
		t.Errorf("env key: %q", k)
	}
	cfg.APIKeyFlag = "flag-key"
	if k := cfg.APIKey("anthropic"); k != "flag-key" {
		t.Errorf("flag key: %q", k)
	}
}

func TestKeyEnvDashToUnderscore(t *testing.T) {
	isolatedXDG(t)
	cfg := config.DefaultConfig()
	t.Setenv("MAGPIE_OPENCODE_GO_API_KEY", "env-key")
	if k := cfg.APIKey("opencode-go"); k != "env-key" {
		t.Errorf("APIKey(opencode-go) = %q, want dash-to-underscore env hit", k)
	}
}

func TestDefaultModels(t *testing.T) {
	for provider, want := range map[string]string{
		"anthropic":    "claude-sonnet-5",
		"openai":       "gpt-4o-mini",
		"ollama":       "llama3.1",
		"openrouter":   "openai/gpt-4o-mini",
		"codex":        "gpt-5.2",
		"opencode-go":  "glm-5.3",
		"opencode-zen": "claude-sonnet-4-6",
		// Phase CC — the spike-locked defaults (plan/newPlan/phase-CC.md).
		"gemini":          "gemini-3.8-flash",
		"google-ai-ultra": "gemini-3.5-flash-lite",
		"deepseek":        "deepseek-flash",
		"zai":             "glm-5.4",
		"kimi":            "kimi-k3.1-pro",
		// zai-coding: the GLM Coding Plan tier — same catalog as zai, flat bill.
		"zai-coding": "glm-5.4",
	} {
		if got := config.DefaultModel(provider); got != want {
			t.Errorf("DefaultModel(%q) = %q, want %q", provider, got, want)
		}
	}
}

// TestDefaultModels_Priced — US-8/US-11: no provider falls through to the
// anthropic default, and every default a metered provider lands on is in
// the price table (extract/prices.go), so --max-cost meters real spend from
// the first call instead of the warned fallback. Flat and keyless providers
// (codex, opencode-go, ollama) cost 0 by policy and may be unpriced.
func TestDefaultModels_Priced(t *testing.T) {
	for _, p := range extract.ProviderNames() {
		m := config.DefaultModel(p)
		if m == "claude-sonnet-5" && p != "anthropic" {
			t.Errorf("DefaultModel(%q) fell through to the anthropic default %q", p, m)
		}
		if extract.IsFlatRateProvider(p) || extract.IsLocalProvider(p) {
			continue
		}
		if extract.InputPrice(m) <= 0 {
			t.Errorf("DefaultModel(%q) = %q has no priceTable row — caps would run on the fallback", p, m)
		}
		// …and the per-provider view a tooltip shows lists it — except Zen,
		// whose default is a Claude model: its tooltip lists only Zen-exclusive
		// ids and points to the vendor providers for the shared families.
		if p == "opencode-zen" {
			continue
		}
		listed := false
		for _, row := range extract.ProviderPricing(p).Models {
			listed = listed || row.Model == m
		}
		if !listed {
			t.Errorf("DefaultModel(%q) = %q is priced but missing from ProviderPricing(%q).Models", p, m, p)
		}
	}
}

// TestKeyEnvVar — US-4: the env var every hint names is the one APIKey
// reads, derived from the id alone. Ids are [a-z-] only (hence "zai", not
// "z.ai"), so the name can never carry a dot.
func TestKeyEnvVar(t *testing.T) {
	for p, want := range map[string]string{
		"opencode-go": "MAGPIE_OPENCODE_GO_API_KEY",
		"zai":         "MAGPIE_ZAI_API_KEY",
		"gemini":      "MAGPIE_GEMINI_API_KEY",
		"deepseek":    "MAGPIE_DEEPSEEK_API_KEY",
		"kimi":        "MAGPIE_KIMI_API_KEY",
		"zai-coding":  "MAGPIE_ZAI_CODING_API_KEY",
	} {
		if got := config.KeyEnvVar(p); got != want {
			t.Errorf("KeyEnvVar(%q) = %q, want %q", p, got, want)
		}
	}
	for _, p := range extract.ProviderNames() {
		if v := config.KeyEnvVar(p); strings.ContainsAny(v, ".") || !strings.HasPrefix(v, "MAGPIE_") || !strings.HasSuffix(v, "_API_KEY") {
			t.Errorf("KeyEnvVar(%q) = %q, not a well-formed MAGPIE_*_API_KEY name", p, v)
		}
	}
	// The read path uses the same home: set the named var, read it back.
	isolatedXDG(t)
	t.Setenv(config.KeyEnvVar("zai"), "z-key")
	if got := (config.Config{}).APIKey("zai"); got != "z-key" {
		t.Errorf("APIKey(zai) = %q, want the value of %s", got, config.KeyEnvVar("zai"))
	}
}

// TestSaveExtractProvider_RoundTrip — US-11: a new provider id survives a
// Save → Load round-trip byte-stable (the desktop Settings picker writes
// exactly this path).
func TestSaveExtractProvider_RoundTrip(t *testing.T) {
	for _, p := range []string{"gemini", "deepseek", "zai", "kimi"} {
		dir := isolatedXDG(t)
		t.Setenv(config.KeyEnvVar(p), "") // an exported specific key would win the lookup below
		path := filepath.Join(dir, "magpie", "config.yaml")
		model := config.DefaultModel(p)
		if err := config.Save(path, func(c *config.Config) error {
			c.ExtractProvider, c.Model = p, model
			return nil
		}); err != nil {
			t.Fatalf("%s: Save: %v", p, err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatalf("%s: Load: %v", p, err)
		}
		if cfg.ExtractProvider != p || cfg.Model != model {
			t.Errorf("round-trip = %s/%s, want %s/%s", cfg.ExtractProvider, cfg.Model, p, model)
		}
		if !strings.Contains(mustRead(t, path), "extract_provider: "+p+"\n") {
			t.Errorf("%s: file lost the id:\n%s", p, mustRead(t, path))
		}
		// The generic key tier reaches it: the allowlist carries the id.
		t.Setenv("MAGPIE_API_KEY", "generic")
		if !slices.Contains(config.LLMProviders(), p) || (config.Config{}).APIKey(p) != "generic" {
			t.Errorf("%s: generic MAGPIE_API_KEY tier does not reach the provider", p)
		}
		t.Setenv("MAGPIE_API_KEY", "")
	}
}

func TestShowRedacts(t *testing.T) {
	isolatedXDG(t)
	t.Setenv("MAGPIE_ANTHROPIC_API_KEY", "super-secret")
	cfg, err := config.Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Redacted()
	if m["api_key"] != "***redacted***" {
		t.Errorf("api_key = %v", m["api_key"])
	}
	for _, v := range m {
		if s, ok := v.(string); ok && strings.Contains(s, "super-secret") {
			t.Error("raw key leaked in redacted output")
		}
	}
}

func TestServeKeys_OverlayChain(t *testing.T) {
	dir := isolatedXDG(t)
	cfgPath := filepath.Join(dir, "magpie", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Defaults.
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServeTransport != "stdio" {
		t.Errorf("default serve_transport = %q, want stdio", cfg.ServeTransport)
	}
	if cfg.ExporterCmd != "" {
		t.Errorf("default exporter_cmd = %q, want empty", cfg.ExporterCmd)
	}
	// File sets serve_addr.
	if err := os.WriteFile(cfgPath, []byte("serve_addr: 127.0.0.1:9999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServeAddr != "127.0.0.1:9999" {
		t.Errorf("file serve_addr = %q, want 127.0.0.1:9999", cfg.ServeAddr)
	}
	// Env beats file.
	t.Setenv("MAGPIE_SERVE_TRANSPORT", "http")
	t.Setenv("MAGPIE_EXPORTER_CMD", "myprog --fast")
	cfg, err = config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServeTransport != "http" {
		t.Errorf("env serve_transport = %q, want http", cfg.ServeTransport)
	}
	if cfg.ExporterCmd != "myprog --fast" {
		t.Errorf("env exporter_cmd = %q", cfg.ExporterCmd)
	}
	// Flags beat env.
	cfg.ApplyFlags(config.Flags{
		ServeTransport: "stdio", ServeTransportChanged: true,
		ServeAddr: "127.0.0.1:1111", ServeAddrChanged: true,
		ExporterCmd: "other", ExporterCmdChanged: true,
	})
	if cfg.ServeTransport != "stdio" || cfg.ServeAddr != "127.0.0.1:1111" || cfg.ExporterCmd != "other" {
		t.Errorf("flag overlay = %+v, want stdio/127.0.0.1:1111/other", cfg)
	}
}

// writeInitial seeds a config file and returns its path.
func writeInitial(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "magpie", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestSavePreservesUnknownsAndComments: Save mutates ONLY the known
// fields it is asked to — the operator's hand-edits (comments, unknown
// keys) are contract, not collateral. The shared config.yaml is
// hand-editable by design; a GUI save that reorders or drops it is the
// exact clobber this function exists to prevent.
func TestSavePreservesUnknownsAndComments(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, `# magpie config — hand-tuned
extract_provider: openai
model: old-model
# my scoring tweak, leave alone
custom_tuning: {a: 1, b: [2, 3]}
`)

	err := config.Save(path, func(c *config.Config) error {
		c.ExtractProvider = "anthropic"
		c.Model = "claude-sonnet-5"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	s := mustRead(t, path)
	for _, want := range []string{
		"# magpie config — hand-tuned",    // header comment survives
		"# my scoring tweak, leave alone", // inline comment survives
		"custom_tuning",                   // unknown key survives
		"a: 1",                            // unknown key's content survives
		"extract_provider: anthropic",     // known field mutated
		"model: claude-sonnet-5",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("after Save, file lost %q\nfile:\n%s", want, s)
		}
	}
	if strings.Contains(s, "old-model") {
		t.Errorf("old value not replaced:\n%s", s)
	}
}

// TestSaveCreatesMissing: no file yet → Save creates it from defaults,
// then applies the mutation.
func TestSaveCreatesMissing(t *testing.T) {
	dir := isolatedXDG(t)
	path := filepath.Join(dir, "magpie", "config.yaml")

	if err := config.Save(path, func(c *config.Config) error {
		c.ExtractProvider = "openai"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	s := mustRead(t, path)
	for _, want := range []string{"extract_provider: openai", "render: auto", "format: json"} {
		if !strings.Contains(s, want) {
			t.Errorf("fresh Save missing %q\nfile:\n%s", want, s)
		}
	}
	// The created file must Load back cleanly.
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load created file: %v", err)
	}
	if cfg.ExtractProvider != "openai" {
		t.Errorf("Load round-trip provider = %q, want openai", cfg.ExtractProvider)
	}
	// QA §3 (K2): the config dir holds API keys — a dir Save creates is private.
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("created config dir mode = %v (%v), want 0700", fi.Mode().Perm(), err)
		}
	}
}

// TestSaveMutateErrorLeavesFile: a mutate error aborts before any
// write — the file stays byte-identical.
func TestSaveMutateErrorLeavesFile(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "extract_provider: openai\n")
	before := mustRead(t, path)

	err := config.Save(path, func(c *config.Config) error {
		return errors.New("forced")
	})
	if err == nil {
		t.Fatal("mutate error must propagate")
	}
	if got := mustRead(t, path); got != before {
		t.Errorf("failed mutate must not touch the file:\nbefore=%q after=%q", before, got)
	}
}

// TestSaveUnparseableExisting: garbage in the file → loud error, file
// untouched (never truncated to "fix" itself).
func TestSaveUnparseableExisting(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "broken: [yaml\n  ::nope\n")
	before := mustRead(t, path)

	err := config.Save(path, func(c *config.Config) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("err = %v, want parse failure", err)
	}
	if got := mustRead(t, path); got != before {
		t.Errorf("failed parse must not touch the file:\nbefore=%q after=%q", before, got)
	}
}

// TestSaveCommentsOnlyRefused: a comments-only file parses to no
// document — the notes are content Save cannot round-trip, so it must
// refuse instead of silently replacing the file with defaults.
func TestSaveCommentsOnlyRefused(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "# operator's notes, no keys yet\n")
	before := mustRead(t, path)

	err := config.Save(path, func(c *config.Config) error { c.ExtractProvider = "openai"; return nil })
	if err == nil || !strings.Contains(err.Error(), "no configuration keys") {
		t.Fatalf("err = %v, want the comments-only refusal", err)
	}
	if got := mustRead(t, path); got != before {
		t.Errorf("refused save must not touch the file:\nbefore=%q after=%q", before, got)
	}
}

func TestConfigShow_HasPhase3Keys(t *testing.T) {
	isolatedXDG(t)
	cfg, err := config.Load(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "magpie", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	red := cfg.Redacted()
	for _, k := range []string{"serve_transport", "serve_addr", "exporter_cmd", "no_cache"} {
		if _, ok := red[k]; !ok {
			t.Errorf("Redacted() missing %q", k)
		}
	}
}

// TestSaveExporterCmd: exporter_cmd round-trips like the other GUI-set
// keys — set persists, and an explicit empty clears a stale value (the
// desktop's Integrations field writes both).
func TestSaveExporterCmd(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "# hand-tuned\nextract_provider: openai\nexporter_cmd: old-pipe\n")

	if err := config.Save(path, func(c *config.Config) error {
		c.ExporterCmd = "jq -c ."
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s := mustRead(t, path)
	for _, want := range []string{"# hand-tuned", "exporter_cmd: jq -c ."} {
		if !strings.Contains(s, want) {
			t.Errorf("set: file missing %q\nfile:\n%s", want, s)
		}
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.ExporterCmd != "jq -c ." {
		t.Fatalf("Load round-trip = %q, %v; want jq -c .", cfg.ExporterCmd, err)
	}

	if err := config.Save(path, func(c *config.Config) error {
		c.ExporterCmd = "" // explicit clear — the mutate sees the file's current value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := config.Load(path); err != nil || cfg.ExporterCmd != "" {
		t.Errorf("clear: Load = %q, %v; want empty", cfg.ExporterCmd, err)
	}
}

// TestSave_AtomicKeepsModeAndLink — QA ST4: Save replaces config.yaml via
// temp + rename (a crash leaves the old file or the new one, never half),
// keeps a hand-set mode, and writes through a dotfiles symlink.
func TestSave_AtomicKeepsModeAndLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix perms + symlinks")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "config.yaml")
	link := filepath.Join(dir, "config.yaml")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("model: old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(target, 0o640), os.Symlink(target, link)); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Save(link, func(c *config.Config) error { c.Model = "new"; return nil }); err != nil {
		t.Fatalf("Save: %v", err)
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("config.yaml was rewritten in place, want temp + rename")
	}
	if after.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want the existing 0640 kept", after.Mode().Perm())
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced by a regular file (%v)", err)
	}
	if b, err := os.ReadFile(target); err != nil || !strings.Contains(string(b), "model: new") {
		t.Errorf("target = %q, want model: new", b)
	}
}

// TestLLMProvidersMatchExtract (QA ST9): config is a leaf and keeps its own
// copy of the LLM provider names (the generic key's allowlist); this drift
// test, next to the list it guards (an external test package may import
// extract), fails the day extract gains a provider config doesn't know.
func TestLLMProvidersMatchExtract(t *testing.T) {
	got := slices.Sorted(slices.Values(config.LLMProviders()))
	want := slices.Sorted(slices.Values(extract.ProviderNames()))
	if !slices.Equal(got, want) {
		t.Errorf("config.LLMProviders() = %v, extract.ProviderNames() = %v: keep them in step", got, want)
	}
}

// dbPathEnv isolates every input DefaultDBPath reads: the XDG pair (Linux),
// HOME (darwin's UserConfigDir) and LOCALAPPDATA (Windows).
func dbPathEnv(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("HOME", root)
	t.Setenv("LOCALAPPDATA", filepath.Join(root, "local"))
	return root
}

// QA §4: a new install keeps user data in the OS's data dir, never under a
// cache dir that cleaners (BleachBit, `rm -rf ~/.cache`) treat as disposable.
func TestDefaultDBPath_NewInstall(t *testing.T) {
	root := dbPathEnv(t)
	got := config.DefaultDBPath()
	var want string
	switch runtime.GOOS {
	case "darwin":
		want = filepath.Join(root, "Library", "Application Support", "magpie", "cache.db")
	case "windows":
		want = filepath.Join(root, "local", "magpie", "cache.db")
	default:
		want = filepath.Join(root, "data", "magpie", "cache.db")
	}
	if got != want {
		t.Fatalf("DefaultDBPath() = %s, want %s", got, want)
	}
	if strings.HasPrefix(got, filepath.Join(root, "cache")) { // the legacy dir — what pre-S3 returned
		t.Fatalf("new install under the cache dir: %s", got)
	}
}

// An existing store is never moved: a move races the CLI and can lose the
// WAL or records/ on a cross-volume rename. The legacy path wins.
func TestDefaultDBPath_LegacyWins(t *testing.T) {
	root := dbPathEnv(t)
	legacy := filepath.Join(root, "cache", "magpie", "cache.db")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := config.DefaultDBPath(); got != legacy {
		t.Fatalf("DefaultDBPath() = %s, want the existing store %s", got, legacy)
	}
}

// The desktop's legacy-store hint (S4 BR5) compares the open store with
// both locations: the pre-v0.1.30 cache path and the data-dir path a new
// install gets. DefaultDBPath still picks between them (LegacyWins above).
func TestLegacyAndDataDBPath(t *testing.T) {
	root := dbPathEnv(t)
	if got, want := config.LegacyDBPath(), filepath.Join(root, "cache", "magpie", "cache.db"); got != want {
		t.Errorf("LegacyDBPath() = %s, want %s (XDG_CACHE_HOME)", got, want)
	}
	if got := config.DataDBPath(); got == "" || got != config.DefaultDBPath() {
		t.Errorf("DataDBPath() = %q, want the new-install path %s", got, config.DefaultDBPath())
	}
	if got := config.DataDBPath(); strings.HasPrefix(got, filepath.Join(root, "cache")) {
		t.Errorf("DataDBPath() = %s is under the cache dir", got)
	}
}

func TestDefaultConfig_ServeAddrLoopback(t *testing.T) {
	isolatedXDG(t)
	cfg := config.DefaultConfig()
	if cfg.ServeAddr != "127.0.0.1:8080" {
		t.Fatalf("DefaultConfig().ServeAddr = %q, want 127.0.0.1:8080", cfg.ServeAddr)
	}
}

// TestSchemaDir pins the one schema-library location the CLI and the
// desktop both read: beside config.yaml (DefaultConfigPath). On the
// APPDATA branch that is NOT DefaultConfigDir — the Windows trap, asserted
// as an explicit negative. No t.Parallel: every branch sets env.
func TestSchemaDir(t *testing.T) {
	t.Run("XDG_CONFIG_HOME set", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "/x")
		t.Setenv("APPDATA", "")
		if got, want := config.SchemaDir(), filepath.Join("/x", "magpie", "schemas"); got != want {
			t.Errorf("SchemaDir() = %q, want %q", got, want)
		}
	})
	t.Run("neither set", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("APPDATA", "")
		if runtime.GOOS != "windows" {
			want := filepath.Join(os.Getenv("HOME"), ".config", "magpie", "schemas")
			if got := config.SchemaDir(); got != want {
				t.Errorf("SchemaDir() = %q, want %q", got, want)
			}
		}
		if got, want := config.SchemaDir(), filepath.Join(config.DefaultConfigDir(), "schemas"); got != want {
			t.Errorf("SchemaDir() = %q, want DefaultConfigDir()/schemas %q", got, want)
		}
	})
	t.Run("APPDATA set", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("APPDATA", `C:\Users\u\AppData\Roaming`)
		want := filepath.Join(filepath.Dir(config.DefaultConfigPath()), "schemas")
		if got := config.SchemaDir(); got != want {
			t.Errorf("SchemaDir() = %q, want Dir(DefaultConfigPath())/schemas %q", got, want)
		}
		if got := config.SchemaDir(); got == filepath.Join(config.DefaultConfigDir(), "schemas") {
			t.Errorf("SchemaDir() = %q: must not follow DefaultConfigDir() on the APPDATA branch", got)
		}
	})
}

func TestSave_AllAllowlistedKeys(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, `# user header comment
extract_provider: anthropic
# keep this comment
custom_unknown: {keep: true}
`)

	err := config.Save(path, func(c *config.Config) error {
		c.ExtractProvider = "openai"
		c.Model = "gpt-4o-mini"
		c.Render = "static"
		c.Format = "jsonl"
		c.CacheDB = filepath.Join(dir, "custom.db")
		c.MaxCost = 2.5
		c.NoCache = true
		c.ServeTransport = "http"
		c.ServeAddr = "127.0.0.1:9090"
		c.ExporterCmd = "jq -c ."
		c.OllamaHost = "http://gpu-box:11434"
		return nil
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	raw := mustRead(t, path)
	for _, want := range []string{
		"# user header comment",
		"# keep this comment",
		"custom_unknown",
		"keep: true",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("Save lost %q\nfile:\n%s", want, raw)
		}
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ExtractProvider != "openai" ||
		cfg.Model != "gpt-4o-mini" ||
		cfg.Render != "static" ||
		cfg.Format != "jsonl" ||
		cfg.CacheDB != filepath.Join(dir, "custom.db") ||
		cfg.MaxCost != 2.5 ||
		!cfg.NoCache ||
		cfg.ServeTransport != "http" ||
		cfg.ServeAddr != "127.0.0.1:9090" ||
		cfg.ExporterCmd != "jq -c ." ||
		cfg.OllamaHost != "http://gpu-box:11434" {
		t.Errorf("round-trip mismatch: got %+v", cfg)
	}
}

func TestSet_OllamaHost(t *testing.T) {
	dir := isolatedXDG(t)
	initial := "# operator comment\nextract_provider: ollama\n"
	path := writeInitial(t, dir, initial)

	if err := config.Set(path, "ollama_host", "http://h:11434"); err != nil {
		t.Fatalf("Set(ollama_host): %v", err)
	}
	after := mustRead(t, path)
	want := initial + "ollama_host: http://h:11434\n"
	if after != want {
		t.Errorf("file diff mismatch:\ngot:\n%q\nwant:\n%q", after, want)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OllamaHost != "http://h:11434" {
		t.Errorf("OllamaHost = %q, want http://h:11434", cfg.OllamaHost)
	}
	if red := cfg.Redacted(); red["ollama_host"] != "http://h:11434" {
		t.Errorf("Redacted()[ollama_host] = %v, want http://h:11434", red["ollama_host"])
	}

	// Bad path or scheme rejected without mutating file.
	for _, bad := range []string{"http://h/custom", "ftp://h:11434", "not-a-url"} {
		err := config.Set(path, "ollama_host", bad)
		if !errors.Is(err, config.ErrInvalid) {
			t.Errorf("Set(ollama_host, %q) err = %v, want ErrInvalid", bad, err)
		}
		if got := mustRead(t, path); got != after {
			t.Fatalf("Set(ollama_host, %q) mutated file:\nbefore=%q\nafter=%q", bad, after, got)
		}
	}

	// Explicit empty clears it.
	if err := config.Set(path, "ollama_host", ""); err != nil {
		t.Fatalf("Set(ollama_host, \"\"): %v", err)
	}
	cfg, err = config.Load(path)
	if err != nil || cfg.OllamaHost != "" {
		t.Errorf("after clear: OllamaHost=%q err=%v, want empty", cfg.OllamaHost, err)
	}
}

func TestSave_RejectsSecretAndUnknown(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "# keep comments\nextract_provider: openai\n")
	before := mustRead(t, path)

	for _, tc := range []struct {
		key, val string
	}{
		{"api_key", "sk-secret"},
		{"bogus_key", "foo"},
		{"max_cost", "-1"},
		{"max_cost", "notanumber"},
		{"no_cache", "maybe"},
		{"serve_transport", "grpc"},
		{"render", "headless"},
		{"format", "xml"},
		{"extract_provider", "unknown-llm"},
		{"serve_addr", "not-an-addr"},
		{"serve_addr", "127.0.0.1:"},
		{"serve_addr", "127.0.0.1:http"},
		{"serve_addr", "127.0.0.1:70000"},
		{"serve_addr", "127.0.0.1:-1"},
	} {
		err := config.Set(path, tc.key, tc.val)
		if err == nil {
			t.Errorf("Set(%q, %q) = nil, want error", tc.key, tc.val)
		}
		if !errors.Is(err, config.ErrInvalid) {
			t.Errorf("Set(%q, %q) err = %v, want errors.Is(config.ErrInvalid)", tc.key, tc.val, err)
		}
		if got := mustRead(t, path); got != before {
			t.Fatalf("Set(%q, %q) mutated file:\nbefore=%q\nafter=%q", tc.key, tc.val, before, got)
		}
	}

	// Vacuity guard: valid Set succeeds and preserves comments.
	if err := config.Set(path, "max_cost", "2"); err != nil {
		t.Fatalf("Set(max_cost, 2): %v", err)
	}
	if rawWhole := mustRead(t, path); strings.Contains(rawWhole, "!!float") || !strings.Contains(rawWhole, "max_cost: 2\n") {
		t.Errorf("whole-number max_cost YAML should omit !!float, got:\n%s", rawWhole)
	}
	if err := config.Set(path, "max_cost", "3.25"); err != nil {
		t.Fatalf("Set(max_cost, 3.25): %v", err)
	}
	if rawFrac := mustRead(t, path); strings.Contains(rawFrac, "!!float") || !strings.Contains(rawFrac, "max_cost: 3.25\n") {
		t.Errorf("fractional max_cost YAML should omit !!float, got:\n%s", rawFrac)
	}
	if err := config.Set(path, "no_cache", "true"); err != nil {
		t.Fatalf("Set(no_cache, true): %v", err)
	}
	after := mustRead(t, path)
	if !strings.Contains(after, "# keep comments") {
		t.Errorf("Set lost comments:\n%s", after)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MaxCost != 3.25 || !cfg.NoCache {
		t.Errorf("Set round-trip: max_cost=%v no_cache=%v, want 3.25 true", cfg.MaxCost, cfg.NoCache)
	}
}

func TestWASMTransforms_ConfigRoundTrip(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "# keep comments\nextract_provider: openai\nwasm_transforms:\n  - /tmp/a.wasm\n  - /tmp/b.wasm\n")

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"/tmp/a.wasm", "/tmp/b.wasm"}
	if !slices.Equal(cfg.WASMTransforms, want) {
		t.Fatalf("Load WASMTransforms = %v, want %v", cfg.WASMTransforms, want)
	}

	// Save preserves comments and updates wasm_transforms.
	updated := []string{"/tmp/c.wasm", "/tmp/d.wasm"}
	if err := config.Save(path, func(c *config.Config) error {
		c.WASMTransforms = updated
		return nil
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw := mustRead(t, path)
	if !strings.Contains(raw, "# keep comments") {
		t.Errorf("Save lost comment:\n%s", raw)
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatalf("Load after Save: %v", err)
	}
	if !slices.Equal(cfg.WASMTransforms, updated) {
		t.Errorf("Load after Save WASMTransforms = %v, want %v", cfg.WASMTransforms, updated)
	}

	// Set via comma-separated list and clear via empty string.
	if err := config.Set(path, "wasm_transforms", "/tmp/x.wasm, /tmp/y.wasm"); err != nil {
		t.Fatalf("Set(wasm_transforms): %v", err)
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatalf("Load after Set: %v", err)
	}
	if !slices.Equal(cfg.WASMTransforms, []string{"/tmp/x.wasm", "/tmp/y.wasm"}) {
		t.Errorf("Load after Set WASMTransforms = %v, want [/tmp/x.wasm /tmp/y.wasm]", cfg.WASMTransforms)
	}
	if red := cfg.Redacted(); !slices.Equal(red["wasm_transforms"].([]string), []string{"/tmp/x.wasm", "/tmp/y.wasm"}) {
		t.Errorf("Redacted()[wasm_transforms] = %v", red["wasm_transforms"])
	}

	if err := config.Set(path, "wasm_transforms", ""); err != nil {
		t.Fatalf("Set(wasm_transforms, \"\"): %v", err)
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatalf("Load after clear: %v", err)
	}
	if len(cfg.WASMTransforms) != 0 {
		t.Errorf("after clear WASMTransforms = %v, want empty", cfg.WASMTransforms)
	}
}

func TestEmbedConfig_SetSaveEnvRoundTrip(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "# embed comment\nextract_provider: anthropic\n")

	// Default config must leave embed_provider unset (never auto-enable paid embeddings).
	def, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load default: %v", err)
	}
	if def.EmbedProvider != "" || def.EmbedModel != "" || def.EmbedBaseURL != "" {
		t.Fatalf("defaults = (%q, %q, %q), want all empty", def.EmbedProvider, def.EmbedModel, def.EmbedBaseURL)
	}

	// Set valid values and verify comment-preserving round-trip.
	if err := config.Set(path, "embed_provider", "ollama"); err != nil {
		t.Fatalf("Set embed_provider: %v", err)
	}
	if err := config.Set(path, "embed_model", "nomic-embed-text"); err != nil {
		t.Fatalf("Set embed_model: %v", err)
	}
	if err := config.Set(path, "embed_base_url", "http://127.0.0.1:11434/v1"); err != nil {
		t.Fatalf("Set embed_base_url: %v", err)
	}
	raw := mustRead(t, path)
	if !strings.Contains(raw, "# embed comment") {
		t.Errorf("Set lost comment:\n%s", raw)
	}

	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load after Set: %v", err)
	}
	if loaded.EmbedProvider != "ollama" || loaded.EmbedModel != "nomic-embed-text" || loaded.EmbedBaseURL != "http://127.0.0.1:11434/v1" {
		t.Fatalf("loaded = (%q, %q, %q)", loaded.EmbedProvider, loaded.EmbedModel, loaded.EmbedBaseURL)
	}
	red := loaded.Redacted()
	if red["embed_provider"] != "ollama" || red["embed_model"] != "nomic-embed-text" || red["embed_base_url"] != "http://127.0.0.1:11434/v1" {
		t.Errorf("Redacted() embed fields = %v", red)
	}

	// Invalid provider and base_url rejected with ErrInvalid.
	if err := config.Set(path, "embed_provider", "bogus"); !errors.Is(err, config.ErrInvalid) {
		t.Errorf("Set bad embed_provider = %v, want ErrInvalid", err)
	}
	if err := config.Set(path, "embed_base_url", "ftp://bad.example/v1"); !errors.Is(err, config.ErrInvalid) {
		t.Errorf("Set bad embed_base_url = %v, want ErrInvalid", err)
	}

	// Env vars override file values.
	t.Setenv("MAGPIE_EMBED_PROVIDER", "openai")
	t.Setenv("MAGPIE_EMBED_MODEL", "text-embedding-3-small")
	t.Setenv("MAGPIE_EMBED_BASE_URL", "https://custom.example/v1")
	envCfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if envCfg.EmbedProvider != "openai" || envCfg.EmbedModel != "text-embedding-3-small" || envCfg.EmbedBaseURL != "https://custom.example/v1" {
		t.Fatalf("env overlay = (%q, %q, %q)", envCfg.EmbedProvider, envCfg.EmbedModel, envCfg.EmbedBaseURL)
	}
}

func TestSet_RegistryURL(t *testing.T) {
	dir := isolatedXDG(t)
	initial := "# operator comment\nextract_provider: anthropic\n"
	path := writeInitial(t, dir, initial)

	if !slices.Contains(config.SettableKeys(), "registry_url") {
		t.Fatalf("SettableKeys() missing registry_url: %v", config.SettableKeys())
	}

	const customURL = "https://example.com/magpie-registry/index.json"
	if err := config.Set(path, "registry_url", customURL); err != nil {
		t.Fatalf("Set(registry_url): %v", err)
	}
	after := mustRead(t, path)
	want := initial + "registry_url: " + customURL + "\n"
	if after != want {
		t.Errorf("file diff mismatch:\ngot:\n%q\nwant:\n%q", after, want)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.RegistryURL != customURL {
		t.Errorf("RegistryURL = %q, want %q", cfg.RegistryURL, customURL)
	}
	if red := cfg.Redacted(); red["registry_url"] != customURL {
		t.Errorf("Redacted()[registry_url] = %v, want %q", red["registry_url"], customURL)
	}

	// Env MAGPIE_REGISTRY_URL overrides file.
	const envURL = "https://mirror.example.com/index.json"
	t.Setenv("MAGPIE_REGISTRY_URL", envURL)
	cfgEnv, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if cfgEnv.RegistryURL != envURL {
		t.Errorf("env RegistryURL = %q, want %q", cfgEnv.RegistryURL, envURL)
	}
	t.Setenv("MAGPIE_REGISTRY_URL", "")

	// Invalid or non-HTTPS URLs are rejected without mutating the file.
	for _, bad := range []string{"http://example.com/index.json", "file:///etc/passwd", "not-a-url", "https://user:pass@example.com/index.json"} {
		err := config.Set(path, "registry_url", bad)
		if !errors.Is(err, config.ErrInvalid) {
			t.Errorf("Set(registry_url, %q) err = %v, want ErrInvalid", bad, err)
		}
		if got := mustRead(t, path); got != after {
			t.Fatalf("Set(registry_url, %q) mutated file", bad)
		}
	}

	// Clearing sets it back to empty (default).
	if err := config.Set(path, "registry_url", ""); err != nil {
		t.Fatalf("Set(registry_url, \"\"): %v", err)
	}
	cfg, err = config.Load(path)
	if err != nil || cfg.RegistryURL != "" {
		t.Errorf("after clear: RegistryURL=%q err=%v, want empty", cfg.RegistryURL, err)
	}
}

func TestConfig_RejectsEnterpriseSecretsInYAML(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "extract_provider: bedrock\n")
	before := mustRead(t, path)

	for _, secretKey := range []string{"aws_secret_access_key", "azure_openai_api_key"} {
		// config.Set must reject and leave file untouched.
		err := config.Set(path, secretKey, "super-secret-value")
		if !errors.Is(err, config.ErrInvalid) {
			t.Errorf("Set(%q) err = %v, want ErrInvalid", secretKey, err)
		}
		if got := mustRead(t, path); got != before {
			t.Fatalf("Set(%q) mutated config.yaml", secretKey)
		}

		// Hand-editing the secret into config.yaml must be rejected by config.Load.
		badPath := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(badPath, []byte("extract_provider: bedrock\n"+secretKey+": super-secret-value\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.Load(badPath); !errors.Is(err, config.ErrInvalid) {
			t.Errorf("Load(%s in YAML) err = %v, want ErrInvalid", secretKey, err)
		}
	}
}

func TestConfig_EnterpriseProviderFields(t *testing.T) {
	dir := isolatedXDG(t)
	path := writeInitial(t, dir, "# enterprise config\nextract_provider: custom\n")

	pairs := map[string]string{
		"custom_base_url":   "https://gateway.internal/v1",
		"azure_endpoint":    "https://my-res.openai.azure.com",
		"azure_deployment":  "gpt4o-prod",
		"azure_api_version": "2024-10-21",
		"bedrock_region":    "eu-west-1",
		"vertex_project":    "acme-prod-123",
		"vertex_location":   "europe-west4",
	}
	for k, v := range pairs {
		if err := config.Set(path, k, v); err != nil {
			t.Fatalf("Set(%s, %s): %v", k, v, err)
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.CustomBaseURL != pairs["custom_base_url"] ||
		cfg.AzureEndpoint != pairs["azure_endpoint"] ||
		cfg.AzureDeployment != pairs["azure_deployment"] ||
		cfg.AzureAPIVersion != pairs["azure_api_version"] ||
		cfg.BedrockRegion != pairs["bedrock_region"] ||
		cfg.VertexProject != pairs["vertex_project"] ||
		cfg.VertexLocation != pairs["vertex_location"] {
		t.Fatalf("Load round-trip mismatch: %+v", cfg)
	}
	red := cfg.Redacted()
	for k, v := range pairs {
		if red[k] != v {
			t.Errorf("Redacted()[%s] = %v, want %q", k, red[k], v)
		}
	}

	// Env overlays beat YAML file values.
	t.Setenv("MAGPIE_CUSTOM_BASE_URL", "http://127.0.0.1:8000/v1")
	t.Setenv("MAGPIE_AZURE_ENDPOINT", "https://env.openai.azure.com")
	t.Setenv("MAGPIE_AZURE_DEPLOYMENT", "env-dep")
	t.Setenv("MAGPIE_AZURE_API_VERSION", "2025-01-01")
	t.Setenv("MAGPIE_BEDROCK_REGION", "ap-southeast-1")
	t.Setenv("MAGPIE_VERTEX_PROJECT", "env-proj")
	t.Setenv("MAGPIE_VERTEX_LOCATION", "asia-east1")

	envCfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if envCfg.CustomBaseURL != "http://127.0.0.1:8000/v1" ||
		envCfg.AzureEndpoint != "https://env.openai.azure.com" ||
		envCfg.AzureDeployment != "env-dep" ||
		envCfg.AzureAPIVersion != "2025-01-01" ||
		envCfg.BedrockRegion != "ap-southeast-1" ||
		envCfg.VertexProject != "env-proj" ||
		envCfg.VertexLocation != "asia-east1" {
		t.Fatalf("env overlay mismatch: %+v", envCfg)
	}
}

func TestConfig_OCRCmdAndPDFRasterCmd(t *testing.T) {
	dir := isolatedXDG(t)
	path := filepath.Join(dir, "config.yaml")

	if err := config.Set(path, "ocr_cmd", "tesseract stdin stdout"); err != nil {
		t.Fatalf("Set(ocr_cmd): %v", err)
	}
	if err := config.Set(path, "pdf_raster_cmd", "pdftoppm -png -r 200"); err != nil {
		t.Fatalf("Set(pdf_raster_cmd): %v", err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OCRCmd != "tesseract stdin stdout" {
		t.Errorf("OCRCmd = %q, want %q", cfg.OCRCmd, "tesseract stdin stdout")
	}
	if cfg.PDFRasterCmd != "pdftoppm -png -r 200" {
		t.Errorf("PDFRasterCmd = %q, want %q", cfg.PDFRasterCmd, "pdftoppm -png -r 200")
	}
	red := cfg.Redacted()
	if red["ocr_cmd"] != "tesseract stdin stdout" {
		t.Errorf("Redacted()[ocr_cmd] = %v, want %q", red["ocr_cmd"], "tesseract stdin stdout")
	}
	if red["pdf_raster_cmd"] != "pdftoppm -png -r 200" {
		t.Errorf("Redacted()[pdf_raster_cmd] = %v, want %q", red["pdf_raster_cmd"], "pdftoppm -png -r 200")
	}

	t.Setenv("MAGPIE_OCR_CMD", "paddleocr --stdin")
	t.Setenv("MAGPIE_PDF_RASTER_CMD", "mutool draw -o out.png")
	envCfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if envCfg.OCRCmd != "paddleocr --stdin" {
		t.Errorf("env OCRCmd = %q, want %q", envCfg.OCRCmd, "paddleocr --stdin")
	}
	if envCfg.PDFRasterCmd != "mutool draw -o out.png" {
		t.Errorf("env PDFRasterCmd = %q, want %q", envCfg.PDFRasterCmd, "mutool draw -o out.png")
	}
}
