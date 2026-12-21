package cli

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/store"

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
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the pipeline over MCP (stdio or Streamable HTTP)",
		Long: `Serve magpie tools over MCP.

Tools: scrape_url, crawl_site, extract_structured, get_cached_selectors,
batch, map, summarize, diff, brand, list_extractors, vertical_scrape.

crawl_site runs synchronously to completion (no background jobs): keep
MaxPages bounded or use HTTP mode, and set generous client timeouts for
large crawls.

HTTP mode is stateless (no sticky sessions needed) and binds loopback
(127.0.0.1:8080) by default. Binding a non-loopback address requires a
bearer token via --token-file or MAGPIE_SERVE_TOKEN.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe(cmd.Context(), serveOptions{
				Transport:    transport,
				Addr:         addr,
				TokenFile:    tokenFile,
				AllowOrigins: allowOrigins,
			})
		},
	}
	cmd.Flags().StringVar(&transport, "transport", "", "stdio|http (default stdio)")
	cmd.Flags().StringVar(&addr, "addr", "", "HTTP listen addr (default "+defaultServeAddr+")")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "file containing Bearer token for HTTP mode (overrides MAGPIE_SERVE_TOKEN)")
	cmd.Flags().StringArrayVar(&allowOrigins, "allow-origin", nil, "additional Origin header value to allow in HTTP mode (repeatable)")
	return cmd
}

type serveOptions struct {
	Transport    string
	Addr         string
	TokenFile    string
	AllowOrigins []string
}

func runServe(ctx context.Context, o serveOptions) error {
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

	db, err := store.Open(cfg.CacheDB)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // server lifetime; close unactionable

	provider, model := cfg.ExtractProvider, cfg.Model
	srv := magpiemcp.NewServer(magpiemcp.Deps{
		DB: db,
		ScrapeDeps: scrape.Deps{
			DB: db,
			ExtractorFor: func(p, key, m string, sch *extract.Schema, runID string) (extract.Extractor, error) {
				return newExtractor(p, key, m, sch, db, runID)
			},
			APIKeyFor: cfg.APIKey,
		},
		DefaultProvider: provider, DefaultModel: model, MaxCost: cfg.MaxCost,
	})

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if transport == "http" {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		boundAddr := ln.Addr().String()
		httpSrv := &http.Server{
			Addr:              boundAddr,
			Handler:           newServeHTTPHandler(srv, token, o.AllowOrigins),
			ReadHeaderTimeout: 10 * time.Second,
		}
		fmt.Fprintf(os.Stderr, "magpie: serving MCP over http on %s\n", boundAddr)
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
		if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 && stderr != nil {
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

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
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
	if !isLoopbackHost(host) && token == "" {
		return fail(2, "serve: refusing to bind non-loopback address %q without a bearer token (set MAGPIE_SERVE_TOKEN or pass --token-file)", addr)
	}
	return nil
}

func originGuard(allowOrigins []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origins := r.Header.Values("Origin")
			if len(origins) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			if len(origins) > 1 || origins[0] == "" {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			origin := origins[0]
			if slices.Contains(allowOrigins, origin) {
				next.ServeHTTP(w, r)
				return
			}
			if u, err := url.Parse(origin); err == nil &&
				(u.Scheme == "http" || u.Scheme == "https") &&
				u.User == nil &&
				u.Opaque == "" &&
				u.Path == "" &&
				u.RawQuery == "" &&
				u.Fragment == "" &&
				isLoopbackHost(u.Hostname()) {
				next.ServeHTTP(w, r)
				return
			}
			http.Error(w, "forbidden origin", http.StatusForbidden)
		})
	}
}

func newServeHTTPHandler(srv *sdk.Server, token string, allowOrigins []string) http.Handler {
	var mcpHandler http.Handler = sdk.NewStreamableHTTPHandler(func(_ *http.Request) *sdk.Server {
		return srv
	}, &sdk.StreamableHTTPOptions{Stateless: true})

	if token != "" {
		want := []byte(token)
		verify := func(_ context.Context, got string, _ *http.Request) (*auth.TokenInfo, error) {
			if subtle.ConstantTimeCompare([]byte(got), want) != 1 {
				return nil, auth.ErrInvalidToken
			}
			return &auth.TokenInfo{}, nil
		}
		// Static bearer tokens carry no exp claim; without AllowMissingExpiration every request 401s.
		mcpHandler = auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
			AllowMissingExpiration: true,
		})(mcpHandler)
	}
	mcpHandler = originGuard(allowOrigins)(mcpHandler)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok")) //nolint:errcheck // best-effort health probe response
	})
	mux.Handle("/mcp", mcpHandler)
	mux.Handle("/", mcpHandler)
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
