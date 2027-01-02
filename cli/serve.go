package cli

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/motherlodelab/magpie/api"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/core"
	"github.com/motherlodelab/magpie/embed"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/jobs"
	"github.com/motherlodelab/magpie/loopback"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

const (
	defaultServeAddr  = "127.0.0.1:8080"
	maxTokenFileBytes = 64 * 1024
)

func newServeCmd() *cobra.Command {
	var (
		transport    string
		addr         string
		tokenFile    string
		allowOrigins []string
		apiOn        bool
		metricsOn    bool
		compat       string
		maxJobs      int
		healthcheck  bool
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the pipeline over MCP (stdio or Streamable HTTP) and, with --api, REST",
		Long: `Serve magpie tools over MCP.

Tools: scrape_url, crawl_site, extract_structured, get_cached_selectors,
batch, map, summarize, diff, brand, list_extractors, vertical_scrape,
search, research, probe_url, get_vertical_schema, archive_search.

crawl_site runs synchronously to completion by default: keep MaxPages
bounded or pass async:true, which starts the crawl in the background
registry (--max-jobs at once) and returns {run_id, status:"queued"} at
once — poll that run_id; its records are kept.

--api (HTTP transport) mounts the REST API beside /mcp: /api/v1/scrape,
crawl (async: 202 + /runs/{id}, SSE events, records), batch, map, probe,
search, extract, diff, research (async), and /openapi.json (OpenAPI 3.1).
--compat firecrawl adds Firecrawl's v2 shapes under /v2/* so the Firecrawl
SDKs run against this server (point them at http://127.0.0.1:8080).

HTTP mode is stateless (no sticky sessions needed) and binds loopback
(127.0.0.1:8080) by default. Binding a non-loopback address requires a
bearer token via --token-file or MAGPIE_SERVE_TOKEN.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe(cmd.Context(), serveOptions{
				Transport:    transport,
				Addr:         addr,
				TokenFile:    tokenFile,
				AllowOrigins: allowOrigins,
				API:          apiOn,
				Metrics:      metricsOn,
				Compat:       compat,
				MaxJobs:      maxJobs,
				Healthcheck:  healthcheck,
			})
		},
	}
	cmd.Flags().StringVar(&transport, "transport", "", "stdio|http (default stdio)")
	cmd.Flags().StringVar(&addr, "addr", "", "HTTP listen addr (default "+defaultServeAddr+")")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "file containing Bearer token for HTTP mode (overrides MAGPIE_SERVE_TOKEN)")
	cmd.Flags().StringArrayVar(&allowOrigins, "allow-origin", nil, "additional Origin header value to allow in HTTP mode (repeatable)")
	cmd.Flags().BoolVar(&apiOn, "api", false, "mount the REST API (/api/v1/*, /openapi.json) beside /mcp (HTTP transport only)")
	cmd.Flags().BoolVar(&metricsOn, "metrics", false, "expose Prometheus metrics at GET /metrics (HTTP transport only)")
	cmd.Flags().StringVar(&compat, "compat", "", "compatibility mount: firecrawl adds Firecrawl v2 shapes under /v2/* (requires --api)")
	cmd.Flags().IntVar(&maxJobs, "max-jobs", 2, "max background jobs (async crawl/research) running at once")
	cmd.Flags().BoolVar(&healthcheck, "healthcheck", false, "probe http://<addr>/healthz and exit 0 on HTTP 200 (for container/service health checks)")
	return cmd
}

type serveOptions struct {
	Transport    string
	Addr         string
	TokenFile    string
	AllowOrigins []string
	API          bool
	Metrics      bool
	Compat       string
	MaxJobs      int
	Healthcheck  bool
}

func runServe(ctx context.Context, o serveOptions) error {
	// --healthcheck runs pre-config/pre-DB so a default stdio config.yaml
	// never rejects it and container health checks never touch cache.db.
	if o.Healthcheck {
		if o.API || o.Metrics || o.Compat != "" || o.Transport == "stdio" {
			return fail(2, "serve: --healthcheck cannot be combined with --api, --metrics, --compat, or --transport stdio")
		}
		return runServeHealthcheck(ctx, o.Addr)
	}
	// Usage errors fail pre-I/O, before the token file or the DB is touched.
	switch o.Compat {
	case api.CompatNone, api.CompatFirecrawl:
	default:
		return fail(2, "serve: --compat must be firecrawl")
	}
	if o.Compat != "" && !o.API {
		return fail(2, "serve: --compat requires --api")
	}
	if o.MaxJobs < 0 {
		return fail(2, "serve: --max-jobs must be ≥ 1")
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	f := config.Flags{}
	if o.Transport != "" {
		f.ServeTransport, f.ServeTransportChanged = o.Transport, true
	}
	if o.Addr != "" {
		f.ServeAddr, f.ServeAddrChanged = o.Addr, true
	}
	cfg.ApplyFlags(f)

	switch cfg.ServeTransport {
	case "stdio", "http", "":
	default:
		return fail(2, "serve: --transport must be stdio|http")
	}
	transport := cfg.ServeTransport
	if transport == "" {
		transport = "stdio"
	}
	if o.API && transport != "http" {
		return fail(2, "serve: --api requires --transport http")
	}
	if o.Metrics && transport != "http" {
		return fail(2, "serve: --metrics requires --transport http")
	}
	addr := cfg.ServeAddr
	if addr == "" {
		addr = defaultServeAddr
	}

	var token string
	if transport == "http" {
		token, err = resolveServeToken(o.TokenFile, os.Stderr)
		if err != nil {
			return err
		}
		if err := validateServeBind(addr, token); err != nil {
			return err
		}
	}

	// Signal-aware from here on: the server, and every background job the
	// registry starts, ends on Ctrl-C / SIGTERM.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	// The registry opens after the store and closes on EVERY return path,
	// after the server returned and before the deferred db.Close (defers
	// run last-registered-first): no job goroutine outlives the store.
	reg, err := jobs.Open(jobs.Options{DB: db, MaxConcurrent: o.MaxJobs, Base: ctx})
	if err != nil {
		return err
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := reg.Close(shutCtx); err != nil {
			fmt.Fprintf(os.Stderr, "warning: serve: jobs: %v\n", err) //nolint:errcheck // stderr warning at shutdown
		}
	}()

	var embedProvider embed.Provider
	if cfg.EmbedProvider != "" || cfg.EmbedBaseURL != "" {
		if ep, eerr := resolveEmbedProvider(cfg, "", "", ""); eerr == nil {
			embedProvider = ep
		}
	}

	provider, model := cfg.ExtractProvider, cfg.Model
	srv := magpiemcp.NewServer(magpiemcp.Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB: db,
			ExtractorFor: func(p, key, m string, sch *extract.Schema, runID string) (extract.Extractor, error) {
				return newExtractor(p, key, m, sch, db, runID, cfg)
			},
			APIKeyFor: cfg.APIKey,
		},
		DefaultProvider: provider, DefaultModel: model, MaxCost: cfg.MaxCost, Jobs: reg,
		EmbedProvider: embedProvider,
		OCRCmd:        cfg.OCRCmd, PDFRasterCmd: cfg.PDFRasterCmd,
	})

	if transport == "http" {
		var apiSrv *api.Server
		if o.API {
			apiSrv = api.New(api.Deps{
				DB: db, Jobs: reg,
				ScrapeDeps: scrape.Deps{
					DB: db,
					ExtractorFor: func(p, key, m string, sch *extract.Schema, runID string) (extract.Extractor, error) {
						return newExtractor(p, key, m, sch, db, runID, cfg)
					},
					APIKeyFor: cfg.APIKey,
				},
				DefaultProvider: provider, DefaultModel: model, MaxCost: cfg.MaxCost,
				Compat: o.Compat, Version: Version, SchemaDir: config.SchemaDir(),
				OCRCmd: cfg.OCRCmd, PDFRasterCmd: cfg.PDFRasterCmd,
				ResolveProfile: resolveProfile,
			})
		}
		var metricsReg *api.MetricsRegistry
		if o.Metrics {
			metricsReg = api.NewMetricsRegistry(db)
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		boundAddr := ln.Addr().String()
		httpSrv := &http.Server{
			Addr:              boundAddr,
			Handler:           buildServeHTTPHandler(serveHTTPDeps{mcp: srv, token: token, origins: o.AllowOrigins, api: apiSrv, metrics: metricsReg}),
			ReadHeaderTimeout: 10 * time.Second,
		}
		if core.JSONLogging() {
			core.LogEvent(slog.LevelInfo, core.EventRunStart, core.LogFields{
				Command: "serve",
				URL:     "http://" + boundAddr,
				Status:  "listening",
			})
		} else {
			if apiSrv != nil {
				fmt.Fprintf(os.Stderr, "magpie: serving REST API on http://%s/openapi.json\n", boundAddr)
			}
			if metricsReg != nil {
				fmt.Fprintf(os.Stderr, "magpie: serving Prometheus metrics on http://%s/metrics\n", boundAddr)
			}
			fmt.Fprintf(os.Stderr, "magpie: serving MCP over http on %s\n", boundAddr)
		}
		if err := serveHTTP(ctx, httpSrv, ln); err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	}
	if err := srv.Run(ctx, &sdk.StdioTransport{}); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// resolveServeToken resolves the HTTP bearer token: --token-file > MAGPIE_SERVE_TOKEN.
// Missing, directory, oversized (>64 KiB), or empty --token-file fails with exit 2;
// group/world-readable files warn on stderr on non-Windows systems.
func resolveServeToken(tokenFile string, stderr io.Writer) (string, error) {
	if tokenFile != "" {
		f, err := os.Open(tokenFile)
		if err != nil {
			return "", fail(2, "serve: open --token-file %s: %v", tokenFile, err)
		}
		defer func() { _ = f.Close() }() //nolint:errcheck // read-only file
		fi, err := f.Stat()
		if err != nil {
			return "", fail(2, "serve: stat --token-file %s: %v", tokenFile, err)
		}
		if fi.IsDir() {
			return "", fail(2, "serve: --token-file %s is a directory", tokenFile)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 && !isContainerSecretPath(tokenFile) && stderr != nil {
			_, _ = fmt.Fprintf(stderr, "warning: token file %s is readable by others; chmod 0600\n", tokenFile) //nolint:errcheck // best-effort stderr warning
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxTokenFileBytes+1))
		if err != nil {
			return "", fail(2, "serve: read --token-file %s: %v", tokenFile, err)
		}
		if len(raw) > maxTokenFileBytes {
			return "", fail(2, "serve: --token-file %s exceeds %d bytes", tokenFile, maxTokenFileBytes)
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return "", fail(2, "serve: --token-file %s is empty", tokenFile)
		}
		return tok, nil
	}
	return strings.TrimSpace(os.Getenv("MAGPIE_SERVE_TOKEN")), nil
}

// validateServeBind refuses non-loopback HTTP binds unless a bearer token is configured.
func validateServeBind(addr, token string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fail(2, "serve: invalid --addr %q: %v", addr, err)
	}
	p, perr := strconv.Atoi(port)
	if perr != nil || p < 0 || p > 65535 {
		return fail(2, "serve: invalid --addr %q: port %q must be 0-65535", addr, port)
	}
	if !loopback.IsLoopbackHost(host) && token == "" {
		return fail(2, "serve: refusing to bind non-loopback address %q without a bearer token (set MAGPIE_SERVE_TOKEN or pass --token-file)", addr)
	}
	return nil
}

// newGuard is the one guard chain for every authenticated subtree (/mcp,
// /, /api/v1/*, /v2/*): the Host check first (DNS rebinding — a loopback
// arrival naming a foreign Host is 403 before anything else), then the
// Origin check, then the constant-time static Bearer. A token-less loopback
// bind skips only the Bearer step.
func newGuard(token string, allowOrigins []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		h := next
		if token != "" {
			want := []byte(token)
			verify := func(_ context.Context, got string, _ *http.Request) (*auth.TokenInfo, error) {
				if subtle.ConstantTimeCompare([]byte(got), want) != 1 {
					return nil, auth.ErrInvalidToken
				}
				return &auth.TokenInfo{}, nil
			}
			// Static bearer tokens carry no exp claim; without AllowMissingExpiration every request 401s.
			h = auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
				AllowMissingExpiration: true,
			})(h)
		}
		return loopback.HostGuard(loopback.OriginGuard(allowOrigins)(h))
	}
}

// serveHTTPDeps is what the HTTP handler is built from: the MCP server,
// the guard inputs, and — with --api / --metrics — the REST server and
// Prometheus registry (nil otherwise).
type serveHTTPDeps struct {
	mcp     *sdk.Server
	token   string
	origins []string
	api     *api.Server
	metrics *api.MetricsRegistry
}

// buildServeHTTPHandler assembles the mux. With --api the api package
// mounts /healthz, /openapi.json (bare, Host-checked) and /api/v1/* (plus
// /v2/* under --compat) through the same guard; without it, /healthz is
// served here exactly as before. /mcp and the / alias (MCP clients POST to
// /) are always mounted last in meaning: Go's mux resolves /api/v1/ and
// /v2/ over the / alias, so paths outside the mounts keep their behaviour.
func buildServeHTTPHandler(o serveHTTPDeps) http.Handler {
	guard := newGuard(o.token, o.origins)
	var mcpHandler http.Handler = sdk.NewStreamableHTTPHandler(func(_ *http.Request) *sdk.Server {
		return o.mcp
	}, &sdk.StreamableHTTPOptions{Stateless: true})

	mux := http.NewServeMux()
	if o.api != nil {
		o.api.Mount(mux, guard)
	} else {
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok")) //nolint:errcheck // best-effort health probe response
		})
	}
	if o.metrics != nil {
		// Mounted outside api.Server.routes() so /openapi.json stays byte-identical.
		mux.Handle("GET /metrics", guard(o.metrics.Handler()))
	}
	mux.Handle("/mcp", guard(mcpHandler))
	mux.Handle("/", guard(mcpHandler))
	if o.metrics != nil {
		return o.metrics.Middleware(mux)
	}
	if core.JSONLogging() {
		return api.HTTPRequestLogMiddleware(mux)
	}
	return mux
}

func serveHTTP(ctx context.Context, srv *http.Server, ln net.Listener) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutErr := srv.Shutdown(shutCtx)
		serveErr := <-errCh
		if shutErr != nil {
			return shutErr
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			return serveErr
		}
		return nil
	}
}

func isContainerSecretPath(p string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(p))
	return strings.HasPrefix(cleaned, "/run/secrets/")
}

func normalizeHealthcheckAddr(addr string) (string, error) {
	if strings.TrimSpace(addr) == "" {
		addr = strings.TrimSpace(os.Getenv("MAGPIE_SERVE_ADDR"))
	}
	if addr == "" {
		addr = defaultServeAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fail(2, "serve: invalid --addr %q: %v", addr, err)
	}
	p, perr := strconv.Atoi(port)
	if perr != nil || p < 1 || p > 65535 {
		return "", fail(2, "serve: invalid --addr %q: port %q must be 1-65535", addr, port)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port), nil
}

func runServeHealthcheck(ctx context.Context, addr string) error {
	probeAddr, err := normalizeHealthcheckAddr(addr)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	target := "http://" + probeAddr + "/healthz"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return fail(1, "serve: healthcheck %s: %v", target, err)
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return fail(1, "serve: healthcheck %s failed: %v", target, err)
	}
	defer func() { _ = resp.Body.Close() }()                    //nolint:errcheck // best-effort close
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck // best-effort drain for connection reuse
	if resp.StatusCode != http.StatusOK {
		return fail(1, "serve: healthcheck %s returned HTTP %d", target, resp.StatusCode)
	}
	return nil
}
