package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/vertical"

	"github.com/spf13/cobra"
)

// defaultShopifyMaxPages caps the pages fetched per store; the walk ends
// earlier on a short or empty page.
const defaultShopifyMaxPages = 50

func newShopifyCmd() *cobra.Command {
	var limit, maxPages int
	var out, format, browser, lang string
	cmd := &cobra.Command{
		Use:   "shopify <store-url>",
		Short: "Stream a Shopify store's whole catalog as product records, zero LLM",
		Long: `Walk a Shopify store's /products.json and print one product record per line
{title,vendor,price,type,images,url} — the shopify_product record shape, with
zero per-product fetches and zero LLM calls (no schema, provider or API key).
Static fetch only. Exit 3 when the store has no catalog.`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fail(2, "shopify: exactly one store URL is required, got %d", len(args))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runShopify(cmd.Context(), args[0], shopifyOptions{
				Limit: limit, MaxPages: maxPages, Out: out, Format: format,
				Browser: browser, Lang: lang,
			})
		},
	}
	cmd.Flags().IntVar(&limit, "limit", vertical.CatalogLimitMax,
		fmt.Sprintf("products per page, 1..%d (Shopify's per-page ceiling)", vertical.CatalogLimitMax))
	cmd.Flags().IntVar(&maxPages, "max-pages", defaultShopifyMaxPages,
		"pages to fetch for the store; the walk ends earlier on the first short or empty page (a catalog that is an exact multiple of --limit costs one extra, empty request)")
	cmd.Flags().StringVar(&out, "out", "", "output path (default stdout; jsonl is created on the first record, so a run that writes no record leaves an existing file untouched; --format json writes [] for an empty catalog)")
	cmd.Flags().StringVar(&format, "format", "jsonl", "jsonl|json")
	cmd.Flags().StringVar(&browser, "browser", "", "TLS-impersonating browser fingerprint: "+fetch.BrowserHelp)
	cmd.Flags().StringVar(&lang, "lang", "", "Accept-Language header value, e.g. fr-CA,fr;q=0.9 (no control characters)")
	return cmd
}

type shopifyOptions struct {
	Limit    int
	MaxPages int
	Out      string
	Format   string
	Browser  string
	Lang     string
}

// runShopify streams a store's catalog. Every validation happens before
// any I/O (usage errors exit 2); fetch outcomes keep their own classes —
// no catalog is 3 via exitCode, a transport failure stays 1 — and the
// summary line reports the pages actually fetched.
func runShopify(ctx context.Context, storeURL string, o shopifyOptions) error {
	u, ok := parseHTTPURL(storeURL)
	if !ok {
		return fail(2, "shopify: store must be an absolute http(s) URL, got %q", storeURL)
	}
	format := o.Format
	if format == "" {
		format = "jsonl"
	}
	if format != "jsonl" && format != "json" {
		return fail(2, "shopify: --format %q must be jsonl|json", o.Format)
	}
	opts := vertical.CatalogOptions{Limit: o.Limit, MaxPages: o.MaxPages}
	if err := vertical.ValidateCatalogOptions(opts); err != nil {
		return fail(2, "%v", err)
	}
	// Pre-I/O: an unknown fingerprint or bad lang must exit 2, never burn a fetch.
	if err := scrape.ValidateOptions(scrape.Options{Browser: o.Browser, Lang: o.Lang}); err != nil {
		return err
	}

	static, err := fetch.NewStaticFetcher()
	if err != nil {
		return err
	}
	defer func() { _ = static.Close() }() //nolint:errcheck // end of command; close error unactionable
	// One fetcher for every page; the fingerprint and language ride the
	// per-request fields, the same seam scrape uses.
	f := shopifyFetcher{StaticFetcher: static, browser: o.Browser, lang: o.Lang}

	var pages, count int
	var capped bool
	if format == "json" {
		var all []map[string]any
		pages, capped, err = vertical.Catalog(ctx, f, u, opts, func(r map[string]any) error {
			all = append(all, r)
			return nil
		})
		if err != nil {
			return err
		}
		if all == nil {
			all = []map[string]any{} // an empty catalog is [], never null
		}
		doc, merr := marshalOut(all, "shopify")
		if merr != nil {
			return merr
		}
		if werr := writeOut(o.Out, doc); werr != nil {
			return werr
		}
		count = len(all)
	} else {
		count, pages, capped, err = shopifyJSONL(ctx, f, u, opts, o.Out)
		if err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "shopify: %d products, %d pages, store %s\n", count, pages, u.Host)
	// The CAP ending the walk is worth a line: a 30k-product store would
	// otherwise report 12,500 products and exit 0 (crawl's budget warning is
	// the precedent). A short or empty page that happens to land on the cap
	// is a complete walk and says nothing. Stderr only; stdout is the records.
	if capped {
		fmt.Fprintf(os.Stderr, "shopify: --max-pages %d reached; the catalog may have more pages — raise --max-pages to continue\n", opts.MaxPages)
	}
	return nil
}

// shopifyFetcher sets Browser/Lang on every catalog request.
type shopifyFetcher struct {
	*fetch.StaticFetcher
	browser, lang string
}

func (f shopifyFetcher) Fetch(ctx context.Context, req fetch.FetchRequest) (*fetch.FetchResponse, error) {
	req.Browser, req.Lang = f.browser, f.lang
	return f.StaticFetcher.Fetch(ctx, req)
}

// shopifyJSONL streams one record per line to stdout or --out and returns
// the products written plus the pages fetched. Whatever was encoded before
// a failure is flushed first, so a partial run keeps its records; a run
// that encodes nothing creates no --out file at all.
func shopifyJSONL(ctx context.Context, f shopifyFetcher, u *url.URL, opts vertical.CatalogOptions, out string) (count, pages int, capped bool, err error) {
	w, closeSink, err := openShopifySink(out)
	if err != nil {
		return 0, 0, false, err
	}
	defer closeSink()
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	pages, capped, err = vertical.Catalog(ctx, f, u, opts, func(r map[string]any) error {
		if eerr := enc.Encode(r); eerr != nil {
			return fmt.Errorf("shopify: write record: %w", eerr)
		}
		count++
		return nil
	})
	if ferr := bw.Flush(); ferr != nil && err == nil {
		err = fmt.Errorf("shopify: write output: %w", ferr)
	}
	return count, pages, capped, err
}

// openShopifySink is where JSONL records go: stdout, or a --out file that
// is created on the first write (lazySink) — a run that fails before any
// record leaves a pre-existing file untouched and creates nothing. The
// path is validated up front, so a bad --out still fails before the first
// request (crawl/writer.go keeps the same rule for crawl --out). The
// returned close is a no-op on the stdout form and on a file never created.
func openShopifySink(out string) (io.Writer, func(), error) {
	if out == "" {
		return os.Stdout, func() {}, nil
	}
	sink, err := newLazySink(out)
	if err != nil {
		return nil, nil, err
	}
	return sink, func() { _ = sink.close() }, nil //nolint:errcheck // end of command; close error unactionable
}

// lazySink is --out for shopify JSONL: validated at construction, created
// on the first Write. bufio sits in front of it, so the file appears when
// the buffer first fills or at the final Flush — never for a run that
// encoded nothing.
type lazySink struct {
	path string
	f    *os.File
}

// newLazySink validates --out without creating it: parent directory
// present and writable (probed by creating and removing a temp file), an
// existing regular-file target writable (so a read-only or directory
// target fails now, not on the first record). Non-regular targets are not
// probed — opening a FIFO blocks until a reader attaches.
func newLazySink(path string) (*lazySink, error) {
	fi, err := os.Stat(path)
	switch {
	case err == nil && fi.IsDir():
		return nil, fmt.Errorf("shopify: create out: open %s: is a directory", path)
	case err == nil:
		if fi.Mode().IsRegular() {
			f, oerr := os.OpenFile(path, os.O_WRONLY, 0)
			if oerr != nil {
				return nil, fmt.Errorf("shopify: create out: %w", oerr)
			}
			_ = f.Close() //nolint:errcheck // probe only; nothing was written
		}
	case errors.Is(err, fs.ErrNotExist):
		dir := filepath.Dir(path)
		di, derr := os.Stat(dir)
		switch {
		case derr != nil:
			return nil, fmt.Errorf("shopify: create out: %w", derr)
		case !di.IsDir():
			return nil, fmt.Errorf("shopify: create out: %s: not a directory", dir)
		}
		// Prove the directory is writable now (mode bits are not enough:
		// ACLs, root, Windows) — the first record is too late to find out.
		tf, terr := os.CreateTemp(dir, ".magpie-out-*")
		if terr != nil {
			return nil, fmt.Errorf("shopify: create out: %w", terr)
		}
		_ = tf.Close()           //nolint:errcheck // probe only; nothing was written
		_ = os.Remove(tf.Name()) //nolint:errcheck // probe only
	default:
		return nil, fmt.Errorf("shopify: create out: %w", err)
	}
	return &lazySink{path: path}, nil
}

func (s *lazySink) Write(p []byte) (int, error) {
	if s.f == nil {
		f, err := os.Create(s.path)
		if err != nil {
			return 0, err
		}
		s.f = f
	}
	return s.f.Write(p)
}

// close is a no-op when nothing was written: no file was created.
func (s *lazySink) close() error {
	if s.f == nil {
		return nil
	}
	return s.f.Close()
}
