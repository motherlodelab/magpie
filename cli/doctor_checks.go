package cli

import (
	"errors"
	"fmt"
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
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

	"gopkg.in/yaml.v3"
)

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

	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 && hasYAMLAPIKey(raw) {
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

	archiveNote := ""
	if st, serr := db.ArchiveStats(); serr == nil {
		archiveNote = fmt.Sprintf("; archive index: %d of %d documents", st.Indexed, st.Indexed+st.Pending)
	}
	legacyNote := ""
	legacy := deps.legacyDBPath()
	dataDB := deps.dataDBPath()
	if legacy != "" && filepath.Clean(dbPath) == filepath.Clean(legacy) && dataDB != "" && filepath.Clean(dataDB) != filepath.Clean(legacy) {
		legacyNote = fmt.Sprintf("; legacy cache path — new installs use %s", dataDB)
	}
	if deps.dbSizeBytes != nil {
		if size, serr := deps.dbSizeBytes(db); serr == nil && size >= store.CacheDBWarnBytes {
			return doctorCheck{
				Name:   "cache_db",
				Status: "warn",
				Detail: fmt.Sprintf("%s (%s — above 256 MiB%s%s)", dbPath, fmtDoctorBytes(size), legacyNote, archiveNote),
				Fix:    "cache.db exceeds 256 MiB; keep-N snapshot retention pruning (A28-T06) is recommended",
			}
		}
	}
	detail := fmt.Sprintf("%s (ok%s%s)", dbPath, legacyNote, archiveNote)
	return doctorCheck{
		Name:   "cache_db",
		Status: "ok",
		Detail: detail,
	}
}

func fmtDoctorBytes(n int64) string {
	const (
		kib = 1 << 10
		mib = 1 << 20
		gib = 1 << 30
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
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
	case provider == "ollama":
		u, err := scrape.EffectiveOllamaURL(cfg.OllamaHost)
		if err != nil {
			return doctorCheck{
				Name:   "auth",
				Status: "fail",
				Detail: fmt.Sprintf("provider ollama: %v", err),
				Fix:    "set ollama_host, MAGPIE_OLLAMA_HOST, or OLLAMA_HOST to host root or /v1",
			}
		}
		return doctorCheck{Name: "auth", Status: "ok", Detail: fmt.Sprintf("provider ollama (keyless; %s)", u)}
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
	for _, name := range clients.Names() {
		spec, ok := clients.Lookup(name)
		if !ok {
			continue
		}
		targets = append(targets, mcpClientTarget{Spec: spec, Name: spec.ID, Path: spec.Path(d)})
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
	var skippedJSONC []string
	var issues []string
	var brokenNames []string

	for _, t := range deps.mcpTargets(d) {
		spec := t.Spec
		if spec.ID == "" {
			if looked, ok := clients.Lookup(t.Name); ok {
				spec = looked
			} else {
				spec = clients.Spec{ID: t.Name, Format: clients.FormatJSON, RootKey: "mcpServers"}
			}
		}
		cmdStr, configured, err := clients.CheckConfig(spec, t.Path, "magpie")
		if err == nil && !configured {
			continue
		}
		if err != nil {
			if errors.Is(err, clients.ErrJSONC) {
				skippedJSONC = append(skippedJSONC, t.Name)
				continue
			}
			if configured && hasRemoteURL(spec, t.Path, "magpie") {
				okClients = append(okClients, t.Name+" (http)")
				continue
			}
			issues = append(issues, fmt.Sprintf("%s (%s): %v", t.Name, t.Path, err))
			brokenNames = append(brokenNames, t.Name)
			continue
		}
		if checkExecutable(cmdStr) == nil {
			okClients = append(okClients, t.Name)
		} else {
			issues = append(issues, fmt.Sprintf("%s (%s): binary %q not found or not executable", t.Name, t.Path, cmdStr))
			brokenNames = append(brokenNames, t.Name)
		}
	}

	if len(issues) > 0 {
		detail := strings.Join(issues, "; ")
		if len(okClients) > 0 {
			detail += fmt.Sprintf(" (ok: %s)", strings.Join(okClients, ", "))
		}
		if len(skippedJSONC) > 0 {
			detail += fmt.Sprintf(" (skipped JSONC: %s)", strings.Join(skippedJSONC, ", "))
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
		detail := fmt.Sprintf("configured: %s", strings.Join(okClients, ", "))
		if len(skippedJSONC) > 0 {
			detail += fmt.Sprintf(" (skipped JSONC: %s)", strings.Join(skippedJSONC, ", "))
		}
		return doctorCheck{
			Name:   "mcp_clients",
			Status: "ok",
			Detail: detail,
		}
	}
	if len(skippedJSONC) > 0 {
		return doctorCheck{
			Name:   "mcp_clients",
			Status: "ok",
			Detail: fmt.Sprintf("none configured (skipped JSONC: %s)", strings.Join(skippedJSONC, ", ")),
		}
	}
	return doctorCheck{
		Name:   "mcp_clients",
		Status: "ok",
		Detail: "none configured",
	}
}

func hasYAMLAPIKey(raw []byte) bool {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return false
	}
	return nodeHasAPIKey(&doc)
}

func nodeHasAPIKey(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := strings.ToLower(strings.TrimSpace(n.Content[i].Value))
			if k == "api_key" || strings.HasSuffix(k, "_api_key") {
				v := n.Content[i+1]
				if v.Kind == yaml.ScalarNode && v.Tag != "!!null" && strings.TrimSpace(v.Value) != "" {
					return true
				}
			}
			if nodeHasAPIKey(n.Content[i+1]) {
				return true
			}
		}
		return false
	}
	for _, c := range n.Content {
		if nodeHasAPIKey(c) {
			return true
		}
	}
	return false
}

func hasRemoteURL(spec clients.Spec, path, name string) bool {
	u, configured, err := clients.RemoteURL(spec, path, name)
	return err == nil && configured && strings.TrimSpace(u) != ""
}

func checkExecutable(cmd string) error {
	if strings.ContainsRune(cmd, os.PathSeparator) || strings.ContainsRune(cmd, '/') {
		fi, err := os.Stat(cmd)
		if err != nil {
			return fmt.Errorf("binary %q not found: %w", cmd, err)
		}
		if fi.IsDir() {
			return fmt.Errorf("binary %q is a directory", cmd)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("binary %q is not executable (mode %04o)", cmd, fi.Mode().Perm())
		}
		return nil
	}
	if _, err := exec.LookPath(cmd); err != nil {
		return fmt.Errorf("binary %q not found in PATH: %w", cmd, err)
	}
	return nil
}
