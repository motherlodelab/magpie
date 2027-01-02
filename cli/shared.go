package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/vertical"

	"github.com/spf13/cobra"
)

// ProviderHelp is the --provider value list, derived from the one home
// for the provider set (extract.Providers) so help text can't drift from
// what BuildExtractor accepts.
var ProviderHelp = strings.Join(extract.ProviderNames(), "|")

// Version is stamped at build time via -ldflags; sent as User-Agent on
// Google AI Ultra Interactions API requests.
var Version = "dev"

var (
	cliOAuthStore  extract.OAuthCredentialStore = config.KeyringOAuthStore{}
	cliUltraClient extract.GoogleUltraClient
)

func cliUserAgent() string {
	v := strings.TrimSpace(Version)
	if v == "" {
		v = "dev"
	}
	return "magpie/" + v
}

func buildCommit() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	var rev string
	var dirty bool
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "unknown"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version and build metadata",
		Args:  cobra.NoArgs,
		Run: func(_ *cobra.Command, _ []string) {
			v := strings.TrimSpace(Version)
			if v == "" {
				v = "dev"
			}
			fmt.Printf("magpie %s (%s, %s/%s)\n", v, buildCommit(), runtime.GOOS, runtime.GOARCH)
		},
	}
}

// preflightProviderAuth validates provider credentials pre-I/O: API-key
// providers check for a non-empty key; OAuth providers check client config
// and a readable credential in the store (zero network I/O).
func preflightProviderAuth(provider, key string) error {
	if provider == "auto" {
		return nil
	}
	if key == "" && extract.NeedsAPIKey(provider) {
		return missingKeyErr(provider)
	}
	if extract.NeedsOAuth(provider) {
		return extract.PreflightOAuth(cliUltraClient, cliOAuthStore, provider)
	}
	return nil
}

// newExtractor builds the provider adapter with run-logging attached —
// a thin wrapper over extract.BuildExtractorWith (the one home for the
// provider switch) that owns the llm_calls log closure and the usage
// exit code for unknown providers.
func newExtractor(provider, key, model string, sch *extract.Schema, db *store.DB, runID string, cfg config.Config) (extract.Extractor, error) {
	// Normalize once: adapters log this id into llm_calls, so raw flag
	// casing must never fork the accounting.
	provider = strings.ToLower(provider)
	var ollamaHost string
	if provider == "ollama" {
		var err error
		ollamaHost, err = scrape.ResolveOllamaHost(cfg.OllamaHost)
		if err != nil {
			return nil, err
		}
	}
	log := func(purpose string, u extract.TokenUsage) {
		if err := db.LogLLMCall(runID, store.LLMCall{
			Provider: provider, Model: model,
			PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens,
			USDEstimate: u.USDEstimate, Purpose: purpose,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: log llm call: %v\n", err)
		}
	}
	ex, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider:        provider,
		APIKey:          key,
		Model:           model,
		SessionID:       runID,
		Schema:          sch,
		Log:             log,
		OAuthStore:      cliOAuthStore,
		UltraClient:     cliUltraClient,
		UserAgent:       cliUserAgent(),
		OllamaHost:      ollamaHost,
		CustomBaseURL:   cfg.CustomBaseURL,
		AzureEndpoint:   cfg.AzureEndpoint,
		AzureDeployment: cfg.AzureDeployment,
		AzureAPIVersion: cfg.AzureAPIVersion,
		BedrockRegion:   cfg.BedrockRegion,
		VertexProject:   cfg.VertexProject,
		VertexLocation:  cfg.VertexLocation,
	})
	if errors.Is(err, extract.ErrUnknownProvider) {
		return nil, fail(2, "%v", err)
	}
	return ex, err
}

// schemaRefIsPath reports whether a --schema ref must load from disk:
// it contains a path separator, wears a schema file extension, or names
// something on disk. Everything else is a library name. Only a regular
// FILE shadows a library entry (README: "names an existing file") — a cwd
// directory called product/ must not hide the library's product. A ref
// that could never be a library name ("..", "Product") keeps the
// historical read error rather than a not-in-library usage error.
func schemaRefIsPath(ref string) bool {
	if strings.ContainsAny(ref, `/\`) || slices.Contains(extract.SchemaExts, filepath.Ext(ref)) {
		return true
	}
	fi, err := os.Stat(ref)
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular() || !extract.SchemaNameRe.MatchString(ref)
}

// loadSchemaRef is the one resolver behind every --schema flag: "" → nil
// (no schema); a path-like ref (schemaRefIsPath) loads from disk with the
// historical error text and exit class; anything else is a name in the
// shared schema library (config.SchemaDir). A name that is neither a file
// nor a library entry is a usage error naming the library (exit 2) — the
// one behaviour change: it used to exit 1 with "read schema: no such file".
func loadSchemaRef(ref string) (*extract.Schema, error) {
	if ref == "" {
		return nil, nil
	}
	if schemaRefIsPath(ref) {
		return extract.LoadSchema(ref)
	}
	sch, path, err := extract.ResolveSchema(config.SchemaDir(), ref)
	if err != nil {
		if path == "" {
			return nil, fail(2, "schema %q is not a file and not in the library %s — see `magpie schema ls`", ref, config.SchemaDir())
		}
		return nil, err // in the library but broken: surface the compile error
	}
	return sch, nil
}

// openCmdDB opens the cache DB from resolved config. Called after all
// flag validation so usage errors fail before any I/O or file creation.
// Caller defers closeDB(db). One home so new commands stop copying the
// open + nolint-close pair (it already drifted 4×).
func openCmdDB(cfg config.Config) (*store.DB, error) {
	return store.Open(cfg.CacheDB)
}

// openConfigDB resolves config and opens the cache DB in one call.
func openConfigDB() (config.Config, *store.DB, error) {
	cfg, err := resolveConfig()
	if err != nil {
		return config.Config{}, nil, err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return config.Config{}, nil, err
	}
	return cfg, db, nil
}

// closeDB closes the command DB; end-of-command close errors are unactionable.
func closeDB(db *store.DB) {
	_ = db.Close() //nolint:errcheck // end of command; close error unactionable
}

// writeFileAtomic writes data to path via a sibling temp file, chmod 0600, fsync, and rename.
func writeFileAtomic(path string, data []byte, pattern string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() //nolint:errcheck // no-op after rename
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Chmod(0o600), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// setKeyHint is the single home for the API-key setup hint, shared by
// the pre-flight checks and the pipeline error path. A provider from the
// registry names the exact env var its lookup reads (config.KeyEnvVar —
// the same name set-key's fallback message spells), so a keyless run is
// self-explanatory. "" (no provider in scope), "auto" and a typo get the
// generic form: naming a variable nothing reads from would mislead.
func setKeyHint(provider string) string {
	provider = strings.ToLower(provider)
	if slices.Contains(extract.ProviderNames(), provider) {
		return fmt.Sprintf("set via --api-key flag, %s env, or `magpie config set-key %s`", config.KeyEnvVar(provider), provider)
	}
	return "set via --api-key flag, MAGPIE_* env, or `magpie config set-key`"
}

// scrapeDeps builds the pipeline Deps over db with the CLI extractor
// wiring. Shared so batch's goroutine fan-out uses the exact same
// constructors as single scrapes (thread-safety contract: see Deps).
// cliFetcherOverride is a test seam allowing CLI tests to inject a hermetic
// vertical.Fetcher without hitting live network endpoints.
var cliFetcherOverride vertical.Fetcher

func scrapeDeps(db *store.DB, cfg config.Config) scrape.Deps {
	return scrape.Deps{
		DB: db,
		ExtractorFor: func(p, key, m string, s *extract.Schema, runID string) (extract.Extractor, error) {
			return newExtractor(p, key, m, s, db, runID, cfg)
		},
		APIKeyFor: cfg.APIKey,
		OAuthPreflight: func(p string) error {
			return extract.PreflightOAuth(cliUltraClient, cliOAuthStore, p)
		},
		Fetcher: cliFetcherOverride,
	}
}

// missingKeyErr builds the pre-flight missing-key failure. It wraps
// scrape.ErrMissingKey so exitFor decides the code (7).
func missingKeyErr(provider string) error {
	return fmt.Errorf("%w for %s: %s", scrape.ErrMissingKey, provider, setKeyHint(provider))
}

// keyHint attaches the set-key hint to a missing-key error from the
// pipeline (which already names the provider), preserving the chain so
// exitFor still maps it to 7. All other errors pass through unchanged —
// their messages self-describe (quality, cost ceiling, robots, SSRF).
// provider is the one the command resolved ("" when none is in scope).
func keyHint(err error, provider string) error {
	if errors.Is(err, scrape.ErrMissingKey) {
		return fmt.Errorf("%w: %s", err, setKeyHint(provider))
	}
	return err
}

type markdownOut struct {
	URL            string                      `json:"url"`
	FinalURL       string                      `json:"final_url"`
	Title          string                      `json:"title"`
	Markdown       string                      `json:"markdown"`
	StructuredData json.RawMessage             `json:"structured_data"`
	Tables         []clean.Table               `json:"tables,omitempty"`
	XHR            []fetch.XHRCapture          `json:"xhr,omitempty"`
	SuggestedAPI   []scrape.EndpointSuggestion `json:"suggested_api,omitempty"`
	// Records/RecordCount ride a list-schema run (D10): the items across
	// every snapshot, deduplicated. Absent for scalar runs — the envelope
	// is byte-identical to before.
	Records     []map[string]any `json:"records,omitempty"`
	RecordCount int              `json:"record_count,omitempty"`
}

type usageOut struct {
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	USDEstimate      float64 `json:"usd_estimate"`
	Attempts         int     `json:"attempts"`
}

type extractedOut struct {
	URL       string         `json:"url"`
	FinalURL  string         `json:"final_url"`
	Title     string         `json:"title"`
	Extracted map[string]any `json:"extracted"`
	Usage     usageOut       `json:"usage"`
	FromCache bool           `json:"from_cache"`
	// Records/RecordCount ride a list-schema run (D10); absent otherwise.
	Records     []map[string]any `json:"records,omitempty"`
	RecordCount int              `json:"record_count,omitempty"`
}

func marshalOut(v any, what string) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", fmt.Errorf("%s: marshal output: %w", what, err)
	}
	return string(b), nil
}

func writeOut(path, s string) error {
	if path == "" {
		fmt.Println(s)
		return nil
	}
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		return fmt.Errorf("write out: %w", err)
	}
	return nil
}
