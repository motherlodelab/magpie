package cli

import (
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/embed"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/registry"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
	msync "github.com/motherlodelab/magpie/sync"

	"github.com/spf13/cobra"
)

var (
	cfgFile   string
	cacheDB   string
	maxCost   float64
	apiKey    string
	proxyFile string
	projectID string
	logFormat = "text"
)

// Execute runs the magpie command tree and returns the process exit code.
// The cmd/magpie shim is `os.Exit(cli.Execute())` so generated custom
// binaries share the exact tree.
func Execute() int {
	// The warm browser pool outlives no process: Chrome is shut down and
	// its temp profiles removed here, once, on the way out.
	defer func() { _ = fetch.ClosePool() }() //nolint:errcheck // teardown at exit; failure unactionable
	code, _ := executeFor(rootCmd())         //nolint:errcheck // already printed by exitFor inside executeFor
	return code
}

// executeFor runs root the way the process edge does — an error is
// printed once by exitFor, paired with the exit code — and returns both.
// Tests that assert on stderr route through it: root.Execute() alone
// prints nothing (SilenceErrors), which is exactly what a user never sees.
func executeFor(root *cobra.Command) (int, error) {
	err := root.Execute()
	if err != nil {
		return exitFor(err), err
	}
	return 0, nil
}

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:     "magpie",
		Short:   "Fetch → clean → extract structured data from the web",
		Version: Version,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			switch logFormat {
			case "", "text":
				core.SetJSONLogging(false, nil)
			case "json":
				core.SetJSONLogging(true, nil)
			default:
				core.SetJSONLogging(false, nil)
				return fail(2, "invalid --log-format %q: must be text|json", logFormat)
			}
			// ponytail: the env is the real config surface; the flag is
			// sugar so GUI/docs don't need env plumbing.
			if proxyFile != "" {
				if err := os.Setenv("MAGPIE_PROXY_FILE", proxyFile); err != nil {
					return fmt.Errorf("set MAGPIE_PROXY_FILE: %w", err)
				}
			}
			return nil
		},
		// SilenceErrors: exitFor prints the error once, paired with the exit
		// code; cobra's own "Error: …" would duplicate every usage error.
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&cfgFile, "config", "", "config file path")
	root.PersistentFlags().StringVar(&cacheDB, "cache-db", "", "SQLite cache DB path")
	root.PersistentFlags().Float64Var(&maxCost, "max-cost", 0, "USD cost ceiling (abort before exceeding; flat-rate providers codex, opencode-go, zai-coding, google-ai-ultra exempt)")
	root.PersistentFlags().StringVar(&apiKey, "api-key", "", "LLM provider API key (overrides env/keyring; never sent to a search engine)")
	root.PersistentFlags().StringVar(&proxyFile, "proxy-file", "", "proxy pool file: one URL (http|https|socks5) or host:port:user:pass per line; # comments (overrides MAGPIE_PROXY)")
	root.PersistentFlags().StringVar(&projectID, "project", "", "project ID to tag runs with in the local store")
	root.PersistentFlags().StringVar(&logFormat, "log-format", "text", "stderr log format: text|json")
	root.AddCommand(newScrapeCmd(), newExtractCmd(), newConfigCmd(), newAuthCmd(), newCrawlCmd(), newCacheCmd(), newArchiveCmd(), newServeCmd(), newBuildCmd(),
		newBatchCmd(), newMapCmd(), newProbeCmd(), newSummarizeCmd(), newDiffCmd(), newBrandCmd(), newVerticalCmd(), newShopifyCmd(), newSearchCmd(), newWatchCmd(), newWebhookCmd(), newInitCmd(), newProfileCmd(), newSessionCmd(), newResearchCmd(), newVersionCmd(), newDoctorCmd(),
		newSchemaCmd(), newRunCmd(), newStatsCmd(), newPluginCmd(), newPackCmd(), newRecipeCmd(), newSyncCmd())
	registerCompletions(root)
	return root
}

// resolveConfig loads file+env then overlays global flags.
func resolveConfig() (config.Config, error) {
	path := cfgFile
	if path == "" {
		path = config.DefaultConfigPath()
	}
	cfg, err := config.Load(path)
	if err != nil {
		return cfg, err
	}
	f := config.Flags{}
	if cacheDB != "" {
		f.CacheDB, f.CacheDBChanged = cacheDB, true
	}
	if maxCost != 0 {
		f.MaxCost, f.MaxCostChanged = maxCost, true
	}
	if apiKey != "" {
		f.APIKey, f.APIKeyChanged = apiKey, true
	}
	cfg.ApplyFlags(f)
	return cfg, nil
}

// exitCode maps an error to the process exit code — pure, no printing
// (tests assert the map directly). The pipeline table lives in
// scrape.ExitCode (the one home every surface shares: CLI, REST, MCP);
// this adds only the CLI-local arms: command usage failures (*cmdError,
// each single-site fail(code, …)) and config.ErrInvalid — config never
// crosses HTTP, so it is not part of the shared table. Handlers return
// the error (with context attached) and never re-map.
func exitCode(err error) int {
	if ce, ok := err.(*cmdError); ok {
		return ce.code
	}
	if errors.Is(err, config.ErrInvalid) ||
		errors.Is(err, embed.ErrInvalidProvider) ||
		errors.Is(err, registry.ErrInsecureURL) ||
		errors.Is(err, registry.ErrInvalidIndex) ||
		errors.Is(err, registry.ErrDigestMismatch) ||
		errors.Is(err, registry.ErrSizeExceeded) ||
		errors.Is(err, registry.ErrNotFound) ||
		errors.Is(err, msync.ErrSecretRefused) ||
		errors.Is(err, msync.ErrEmbeddedGitCreds) ||
		errors.Is(err, msync.ErrInvalidBundle) {
		return 2
	}
	if errors.Is(err, msync.ErrMissingS3Credentials) {
		return 7
	}
	return scrape.ExitCode(err)
}

// exitFor prints err the way the process edge does and returns exitCode's
// mapping. Only Execute calls it; tests use exitCode to stay silent.
func exitFor(err error) int {
	code := exitCode(err)
	if core.JSONLogging() {
		msg := err.Error()
		if ce, ok := err.(*cmdError); ok {
			msg = ce.msg
		}
		core.LogEvent(slog.LevelError, "error", core.LogFields{
			Status: "error",
			Error:  msg,
		})
		return code
	}
	if ce, ok := err.(*cmdError); ok {
		fmt.Fprintln(os.Stderr, ce.msg)
		return code
	}
	if code == 1 {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Fprintln(os.Stderr, err)
	return code
}

type cmdError struct {
	code int
	msg  string
}

func (e *cmdError) Error() string { return e.msg }

func fail(code int, format string, args ...any) error {
	return &cmdError{code: code, msg: fmt.Sprintf(format, args...)}
}

// tagRunProject tags a run_history row as a CLI run ("cli") and attaches the
// root --project flag when set. Warn-only: the run already executed, so
// tagging failure never drops output.
func tagRunProject(db *store.DB, runID string) {
	if runID == "" || db == nil {
		return
	}
	if err := db.SetRunSource(runID, "cli"); err != nil {
		fmt.Fprintf(os.Stderr, "warning: tag run source: %v\n", err)
	}
	if projectID == "" {
		return
	}
	if err := db.SetRunProject(runID, projectID); err != nil {
		fmt.Fprintf(os.Stderr, "warning: tag run project: %v\n", err)
	}
}
