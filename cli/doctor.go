package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/mcp/clients"
	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok" | "warn" | "fail"
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// mcpClientTarget names one MCP client config file to inspect.
// Kept as a narrow seam so H0-T04 can swap defaultMCPTargets to clients.Detect.
type mcpClientTarget struct {
	Name string
	Path string
}

type doctorDeps struct {
	version       string
	executable    func() (string, error)
	cfgPath       string
	dbPath        string
	apiKeyFlag    string
	legacyDBPath  func() string
	dataDBPath    func() string
	browserProbe  func() fetch.BrowserInfo
	authPreflight func(provider, key string) error
	apiKeyFor     func(cfg config.Config, provider string) string
	proxyEnv      func() (file, single, strategy string)
	mcpDirs       func() (clients.Dirs, error)
	mcpTargets    func(d clients.Dirs) []mcpClientTarget
	stdout        io.Writer
}

func newDoctorCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check local binary, config, cache DB, browser, auth, proxy, and MCP clients",
		Long: `Run offline local health checks and report actionable fixes.

Makes zero network calls, never launches or downloads a browser, and never
writes to the OS keyring or prints secret values. Exits 0 when all checks
are ok or warn, and 1 if any check fails.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDoctor(defaultDoctorDeps(cmd.OutOrStdout()), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output check results as a JSON array")
	return cmd
}

func defaultDoctorDeps(stdout io.Writer) doctorDeps {
	return fillDoctorDefaults(doctorDeps{
		cfgPath:    cfgFile,
		dbPath:     cacheDB,
		apiKeyFlag: apiKey,
		stdout:     stdout,
	})
}

func fillDoctorDefaults(d doctorDeps) doctorDeps {
	if strings.TrimSpace(d.version) == "" {
		d.version = Version
	}
	if strings.TrimSpace(d.version) == "" {
		d.version = "dev"
	}
	if d.executable == nil {
		d.executable = os.Executable
	}
	if d.cfgPath == "" {
		d.cfgPath = config.DefaultConfigPath()
	}
	if d.legacyDBPath == nil {
		d.legacyDBPath = config.LegacyDBPath
	}
	if d.dataDBPath == nil {
		d.dataDBPath = config.DataDBPath
	}
	if d.browserProbe == nil {
		d.browserProbe = fetch.BrowserStatus
	}
	if d.authPreflight == nil {
		d.authPreflight = preflightProviderAuth
	}
	if d.apiKeyFor == nil {
		d.apiKeyFor = func(cfg config.Config, provider string) string { return cfg.APIKey(provider) }
	}
	if d.proxyEnv == nil {
		d.proxyEnv = func() (string, string, string) {
			return os.Getenv("MAGPIE_PROXY_FILE"), os.Getenv("MAGPIE_PROXY"), os.Getenv("MAGPIE_PROXY_STRATEGY")
		}
	}
	if d.mcpDirs == nil {
		d.mcpDirs = clients.UserDirs
	}
	if d.mcpTargets == nil {
		d.mcpTargets = defaultMCPTargets
	}
	if d.stdout == nil {
		d.stdout = os.Stdout
	}
	return d
}

func runDoctor(deps doctorDeps, asJSON bool) error {
	deps = fillDoctorDefaults(deps)

	cfgCheck, cfg := checkConfig(deps)
	checks := []doctorCheck{
		checkBinary(deps),
		cfgCheck,
		checkCacheDB(deps, cfg),
		checkBrowser(deps),
		checkAuth(deps, cfg),
		checkProxy(deps),
		checkMCPClients(deps),
	}

	if asJSON {
		b, err := json.MarshalIndent(checks, "", "  ")
		if err != nil {
			return fmt.Errorf("doctor: marshal output: %w", err)
		}
		if _, err := fmt.Fprintln(deps.stdout, string(b)); err != nil {
			return fmt.Errorf("doctor: write output: %w", err)
		}
	} else {
		for _, c := range checks {
			if _, err := fmt.Fprintf(deps.stdout, "[%-4s] %s: %s\n", c.Status, c.Name, c.Detail); err != nil {
				return fmt.Errorf("doctor: write output: %w", err)
			}
			if c.Fix != "" {
				if _, err := fmt.Fprintf(deps.stdout, "       fix: %s\n", c.Fix); err != nil {
					return fmt.Errorf("doctor: write output: %w", err)
				}
			}
		}
	}

	fails := 0
	for _, c := range checks {
		if c.Status == "fail" {
			fails++
		}
	}
	if fails > 0 {
		return fail(1, "doctor: %d check(s) failed", fails)
	}
	return nil
}

func checkBinary(deps doctorDeps) doctorCheck {
	exe, err := deps.executable()
	if err != nil {
		return doctorCheck{
			Name:   "binary",
			Status: "warn",
			Detail: fmt.Sprintf("magpie %s (%s/%s); executable path unavailable: %v", deps.version, runtime.GOOS, runtime.GOARCH, err),
		}
	}
	return doctorCheck{
		Name:   "binary",
		Status: "ok",
		Detail: fmt.Sprintf("magpie %s (%s/%s) at %s", deps.version, runtime.GOOS, runtime.GOARCH, exe),
	}
}

func checkConfig(deps doctorDeps) (doctorCheck, config.Config) {
	path := deps.cfgPath
	applyOverrides := func(cfg *config.Config) {
		var f config.Flags
		if deps.dbPath != "" {
			f.CacheDB, f.CacheDBChanged = deps.dbPath, true
		}
		if deps.apiKeyFlag != "" {
			f.APIKey, f.APIKeyChanged = deps.apiKeyFlag, true
		}
		cfg.ApplyFlags(f)
	}

	fi, statErr := os.Stat(path)
	if os.IsNotExist(statErr) {
		cfg, err := config.Load(path)
		if err != nil {
			cfg = config.DefaultConfig()
		}
		applyOverrides(&cfg)
		return doctorCheck{
			Name:   "config",
			Status: "ok",
			Detail: fmt.Sprintf("%s (not present; using defaults)", path),
		}, cfg
	}
	if statErr != nil {
		cfg := config.DefaultConfig()
		applyOverrides(&cfg)
		return doctorCheck{
			Name:   "config",
			Status: "fail",
			Detail: fmt.Sprintf("%s: %v", path, statErr),
			Fix:    fmt.Sprintf("check file permissions on %s", path),
		}, cfg
	}

	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		cfg := config.DefaultConfig()
		applyOverrides(&cfg)
		return doctorCheck{
			Name:   "config",
			Status: "fail",
			Detail: fmt.Sprintf("%s: %v", path, readErr),
			Fix:    fmt.Sprintf("check readability of %s", path),
		}, cfg
	}

	cfg, loadErr := config.Load(path)
	if loadErr != nil {
		fallback := config.DefaultConfig()
		applyOverrides(&fallback)
		return doctorCheck{
			Name:   "config",
			Status: "fail",
			Detail: loadErr.Error(),
			Fix:    fmt.Sprintf("fix invalid YAML in %s", path),
		}, fallback
	}
	applyOverrides(&cfg)

	if fi.Mode().Perm()&0o077 != 0 && strings.Contains(string(raw), "api_key") {
		return doctorCheck{
			Name:   "config",
			Status: "warn",
			Detail: fmt.Sprintf("%s contains plaintext api_key and is readable by others (mode %04o)", path, fi.Mode().Perm()),
			Fix:    fmt.Sprintf("chmod 0600 %s and migrate keys with `magpie config set-key`", path),
		}, cfg
	}

	return doctorCheck{
		Name:   "config",
		Status: "ok",
		Detail: fmt.Sprintf("%s (valid)", path),
	}, cfg
}

func checkCacheDB(deps doctorDeps, cfg config.Config) doctorCheck {
	dbPath := strings.TrimSpace(cfg.CacheDB)
	if dbPath == "" {
		return doctorCheck{
			Name:   "cache_db",
			Status: "fail",
			Detail: "cache_db path is empty",
			Fix:    "set cache_db in config or pass --cache-db",
		}
	}
	parent := filepath.Dir(dbPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return doctorCheck{
			Name:   "cache_db",
			Status: "fail",
			Detail: fmt.Sprintf("%s: parent directory not writable: %v", dbPath, err),
			Fix:    fmt.Sprintf("make %s writable or pass --cache-db", parent),
		}
	}
	probe, err := os.CreateTemp(parent, ".magpie-doctor-*")
	if err != nil {
		return doctorCheck{
			Name:   "cache_db",
			Status: "fail",
			Detail: fmt.Sprintf("%s: parent directory not writable: %v", dbPath, err),
			Fix:    fmt.Sprintf("make %s writable or pass --cache-db", parent),
		}
	}
	probePath := probe.Name()
	_ = probe.Close()        //nolint:errcheck // temp probe file
	_ = os.Remove(probePath) //nolint:errcheck // best-effort cleanup of temp probe

	db, err := store.Open(dbPath)
	if err != nil {
		return doctorCheck{
			Name:   "cache_db",
			Status: "fail",
			Detail: err.Error(),
			Fix:    fmt.Sprintf("back up and remove corrupt database at %s or pass --cache-db", dbPath),
		}
	}
	defer closeDB(db)

	if err := db.QuickCheck(); err != nil {
		return doctorCheck{
			Name:   "cache_db",
			Status: "fail",
			Detail: err.Error(),
			Fix:    fmt.Sprintf("back up and recreate %s", dbPath),
		}
	}

	detail := fmt.Sprintf("%s (ok)", dbPath)
	legacy := deps.legacyDBPath()
	dataDB := deps.dataDBPath()
	if legacy != "" && filepath.Clean(dbPath) == filepath.Clean(legacy) && dataDB != "" && filepath.Clean(dataDB) != filepath.Clean(legacy) {
		detail = fmt.Sprintf("%s (ok; legacy cache path — new installs use %s)", dbPath, dataDB)
	}
	return doctorCheck{
		Name:   "cache_db",
		Status: "ok",
		Detail: detail,
	}
}

func checkBrowser(deps doctorDeps) doctorCheck {
	info := deps.browserProbe()
	if info.Found {
		if info.InContainer && !info.NoSandbox {
			return doctorCheck{
				Name:   "browser",
				Status: "warn",
				Detail: fmt.Sprintf("%s (%s; container detected without MAGPIE_CHROME_NO_SANDBOX=1)", info.Path, info.Source),
				Fix:    "export MAGPIE_CHROME_NO_SANDBOX=1 if Chromium fails to launch in this container",
			}
		}
		detail := fmt.Sprintf("%s (%s)", info.Path, info.Source)
		if info.NoSandbox {
			detail += ", no-sandbox"
		}
		return doctorCheck{
			Name:   "browser",
			Status: "ok",
			Detail: detail,
		}
	}

	fix := "install Chrome/Edge, or run a browser scrape to download Chromium (~150 MB)"
	if info.InContainer && !info.NoSandbox {
		fix += "; in containers also export MAGPIE_CHROME_NO_SANDBOX=1"
	}
	return doctorCheck{
		Name:   "browser",
		Status: "warn",
		Detail: "no system Chrome/Edge or managed Chromium found (static scraping still works)",
		Fix:    fix,
	}
}

func checkAuth(deps doctorDeps, cfg config.Config) doctorCheck {
	provider := strings.ToLower(strings.TrimSpace(cfg.ExtractProvider))
	if provider == "" {
		provider = "anthropic"
	}
	if provider != "auto" && !slices.Contains(extract.ProviderNames(), provider) {
		return doctorCheck{
			Name:   "auth",
			Status: "warn",
			Detail: fmt.Sprintf("unknown provider %q", provider),
			Fix:    fmt.Sprintf("set extract_provider to one of %s", ProviderHelp),
		}
	}

	key := deps.apiKeyFor(cfg, provider)
	if err := deps.authPreflight(provider, key); err != nil {
		if extract.NeedsOAuth(provider) {
			return doctorCheck{
				Name:   "auth",
				Status: "warn",
				Detail: fmt.Sprintf("provider %s: not signed in (%v)", provider, err),
				Fix:    fmt.Sprintf("run `magpie auth login %s`", provider),
			}
		}
		return doctorCheck{
			Name:   "auth",
			Status: "warn",
			Detail: fmt.Sprintf("provider %s: API key not configured (zero-LLM commands still work)", provider),
			Fix:    setKeyHint(provider),
		}
	}

	switch {
	case provider == "auto":
		return doctorCheck{Name: "auth", Status: "ok", Detail: "provider auto"}
	case extract.NeedsOAuth(provider):
		return doctorCheck{Name: "auth", Status: "ok", Detail: fmt.Sprintf("provider %s (OAuth credential present)", provider)}
	case !extract.NeedsAPIKey(provider):
		return doctorCheck{Name: "auth", Status: "ok", Detail: fmt.Sprintf("provider %s (keyless)", provider)}
	default:
		return doctorCheck{Name: "auth", Status: "ok", Detail: fmt.Sprintf("provider %s (API key configured)", provider)}
	}
}

func checkProxy(deps doctorDeps) doctorCheck {
	file, single, strategy := deps.proxyEnv()
	status, err := fetch.ValidateProxyEnv(file, single, strategy)
	if err != nil {
		return doctorCheck{
			Name:   "proxy",
			Status: "fail",
			Detail: err.Error(),
			Fix:    fmt.Sprintf("fix MAGPIE_PROXY / MAGPIE_PROXY_FILE (%s)", fetch.ProxyHelp),
		}
	}
	if !status.Configured {
		return doctorCheck{
			Name:   "proxy",
			Status: "ok",
			Detail: "none configured (direct)",
		}
	}
	noun := "entries"
	if status.Count == 1 {
		noun = "entry"
	}
	return doctorCheck{
		Name:   "proxy",
		Status: "ok",
		Detail: fmt.Sprintf("%s (%d %s, %s: %s)", status.Source, status.Count, noun, status.Strategy, strings.Join(status.Endpoints, ", ")),
	}
}

func defaultMCPTargets(d clients.Dirs) []mcpClientTarget {
	var targets []mcpClientTarget
	for _, name := range []string{"claude-code", "claude-desktop", "cursor"} {
		if p, err := clients.ConfigPath(name, d); err == nil {
			targets = append(targets, mcpClientTarget{Name: name, Path: p})
		}
	}
	return targets
}

func checkMCPClients(deps doctorDeps) doctorCheck {
	d, err := deps.mcpDirs()
	if err != nil {
		return doctorCheck{
			Name:   "mcp_clients",
			Status: "warn",
			Detail: fmt.Sprintf("unable to resolve client directories: %v", err),
		}
	}

	var okClients []string
	var issues []string
	var brokenNames []string

	for _, t := range deps.mcpTargets(d) {
		raw, err := os.ReadFile(t.Path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s: read %s: %v", t.Name, t.Path, err))
			brokenNames = append(brokenNames, t.Name)
			continue
		}
		var cfg map[string]any
		if err := json.Unmarshal(raw, &cfg); err != nil {
			issues = append(issues, fmt.Sprintf("%s: invalid JSON in %s", t.Name, t.Path))
			brokenNames = append(brokenNames, t.Name)
			continue
		}
		servers, _ := cfg["mcpServers"].(map[string]any)
		rawEntry, exists := servers["magpie"]
		if !exists {
			continue
		}
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			issues = append(issues, fmt.Sprintf("%s (%s): magpie entry is not an object", t.Name, t.Path))
			brokenNames = append(brokenNames, t.Name)
			continue
		}
		if cmdStr, _ := entry["command"].(string); cmdStr != "" {
			if executableExists(cmdStr) {
				okClients = append(okClients, t.Name)
			} else {
				issues = append(issues, fmt.Sprintf("%s (%s): binary %q not found or not executable", t.Name, t.Path, cmdStr))
				brokenNames = append(brokenNames, t.Name)
			}
			continue
		}
		if urlStr, _ := entry["url"].(string); urlStr != "" {
			okClients = append(okClients, t.Name+" (http)")
			continue
		}
		issues = append(issues, fmt.Sprintf("%s (%s): magpie entry missing command or url", t.Name, t.Path))
		brokenNames = append(brokenNames, t.Name)
	}

	if len(issues) > 0 {
		detail := strings.Join(issues, "; ")
		if len(okClients) > 0 {
			detail += fmt.Sprintf(" (ok: %s)", strings.Join(okClients, ", "))
		}
		fix := "fix the MCP client config or re-run `magpie init --client <name>`"
		if len(brokenNames) > 0 {
			fix = fmt.Sprintf("re-run `magpie init --client %s`", brokenNames[0])
		}
		return doctorCheck{
			Name:   "mcp_clients",
			Status: "warn",
			Detail: detail,
			Fix:    fix,
		}
	}
	if len(okClients) > 0 {
		return doctorCheck{
			Name:   "mcp_clients",
			Status: "ok",
			Detail: fmt.Sprintf("configured: %s", strings.Join(okClients, ", ")),
		}
	}
	return doctorCheck{
		Name:   "mcp_clients",
		Status: "ok",
		Detail: "none configured",
	}
}

func executableExists(cmd string) bool {
	if strings.ContainsRune(cmd, os.PathSeparator) || strings.ContainsRune(cmd, '/') {
		fi, err := os.Stat(cmd)
		if err != nil || fi.IsDir() {
			return false
		}
		if runtime.GOOS == "windows" {
			return true
		}
		return fi.Mode().Perm()&0o111 != 0
	}
	_, err := exec.LookPath(cmd)
	return err == nil
}
