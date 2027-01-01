package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/motherlodelab/magpie/config"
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
type mcpClientTarget struct {
	Spec clients.Spec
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
	dbSizeBytes   func(db *store.DB) (int64, error)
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
	if d.dbSizeBytes == nil {
		d.dbSizeBytes = func(db *store.DB) (int64, error) { return db.SizeBytes() }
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
