package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/motherlodelab/magpie/scrape"

	"github.com/spf13/cobra"
)

func newProbeCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "probe <url>",
		Short: "Pre-flight a URL: what it is, what blocks it, and how to scrape it (zero LLM, zero browser)",
		Long: `Fetch a URL once with the static fetcher (plus its robots.txt and one
sitemap document) and print eleven signals — status, content type, quality,
bot-challenge vendor, JS score, data islands, og metadata, matching vertical
extractors, robots.txt, sitemap, cached selectors — ending with the recommended
scrape strategy and a copy-pasteable command (for the schema strategy the
command is the base run; the --schema <file> to add rides in alternatives).
Never launches a browser and never calls an LLM: it reports whether a browser
is needed instead.

Exit 0 for every completed probe (blocked, challenged and robots-disallowed
pages are findings); exit 1 only when the URL could not be fetched at all;
exit 2 for a bad URL.`,
		// ArbitraryArgs + an explicit count: a wrong arg count is a usage
		// error (exit 2), which cobra's own ExactArgs error is not (exit 1).
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fail(2, "probe: exactly one URL is required")
			}
			return runProbe(cmd.Context(), args[0], probeOptions{JSON: jsonOut})
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the full report as JSON")
	return cmd
}

type probeOptions struct {
	JSON bool
}

// runProbe pre-flights rawURL and prints the report. A completed probe
// always prints (stdout) and exits 0; only rule 1 — the main fetch failed
// at transport — returns exit 1, after the report. A bad URL is exit 2
// before any I/O, the cache DB included (no new exitCode arm: the
// OptionsError already maps to 2).
func runProbe(ctx context.Context, rawURL string, o probeOptions) error {
	if err := scrape.ValidateProbeURL(rawURL); err != nil {
		return err
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	// Zero LLM by construction: no ExtractorFor, so nothing can be asked
	// for a key. Fetcher nil = the static fetcher, as every probe is.
	report, err := scrape.Probe(ctx, scrape.Deps{DB: db}, rawURL)
	if err != nil {
		return err
	}
	if o.JSON {
		doc, merr := marshalOut(report, "probe")
		if merr != nil {
			return merr
		}
		fmt.Println(doc)
	} else {
		fmt.Print(probeHuman(report))
	}
	if report.Recommendation.Strategy == scrape.ProbeStrategyUnreachable {
		return fail(1, "probe: %s", report.Recommendation.Reason)
	}
	return nil
}

// probeHuman renders the report as grouped `key: value` lines, ending with
// the recommendation and its command. Pure over the report (golden-tested);
// sections the probe did not check say so instead of printing zeros.
func probeHuman(r scrape.ProbeReport) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	yesno := func(v bool) string {
		if v {
			return "true"
		}
		return "false"
	}
	orNone := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}

	line("url: %s", r.URL)
	if r.FinalURL != "" && r.FinalURL != r.URL {
		line("final_url: %s", r.FinalURL)
	}
	if r.StatusCode != 0 {
		line("status: %d", r.StatusCode)
	}
	line("ms: %d", r.Ms)
	// Body-derived signals only when a body was analyzed: a typed
	// ChallengeError carries a status but no body, and an unreachable host
	// neither.
	if r.Bytes > 0 {
		line("content_type: %s", orNone(r.ContentType))
		line("bytes: %d", r.Bytes)
		quality := string(r.Quality)
		if quality == "" {
			quality = "ok"
		}
		line("quality: %s", quality)
	}
	line("challenge: %s", orNone(r.Challenge))
	if r.Bytes > 0 {
		line("js:")
		line("  score: %d", r.JS.Score)
		line("  needs_browser: %s", yesno(r.JS.NeedsBrowser))
		line("  embedded: %s", yesno(r.JS.Embedded))
		line("islands:")
		line("  jsonld_blocks: %d", r.Islands.JSONLDBlocks)
		line("  next_data: %s", yesno(r.Islands.NextData))
		line("  nuxt: %s", yesno(r.Islands.Nuxt))
		line("og: %s", yesno(r.OG))
	}

	var verts []string
	for _, v := range r.Verticals {
		if v.OptIn {
			verts = append(verts, v.Name+" (explicit)")
		} else {
			verts = append(verts, v.Name)
		}
	}
	line("verticals: %s", orNone(strings.Join(verts, ", ")))

	switch r.Robots {
	case nil:
		line("robots: not checked")
	default:
		line("robots:")
		line("  allowed: %s", yesno(r.Robots.Allowed))
		line("  crawl_delay_ms: %d", r.Robots.CrawlDelayMS)
		line("  fetched: %s", yesno(r.Robots.Fetched))
	}
	switch {
	case r.Sitemap == nil:
		line("sitemap: unknown")
	case !r.Sitemap.Present:
		line("sitemap: none")
	default:
		line("sitemap: present, %d urls%s", len(r.Sitemap.URLs), map[bool]string{true: fmt.Sprintf(" (truncated at %d)", scrape.MaxProbeSitemapURLs), false: ""}[r.Sitemap.Truncated])
		// ponytail: first 10 listed — the human line is a summary; --json has them all.
		for _, u := range r.Sitemap.URLs[:min(len(r.Sitemap.URLs), 10)] {
			line("  - %s", u)
		}
		if n := len(r.Sitemap.URLs) - 10; n > 0 {
			line("  … and %d more", n)
		}
	}
	if r.SelectorCache != nil {
		if r.SelectorCache.SchemaRows == 0 {
			line("selector_cache: no cached selectors on %s", r.SelectorCache.Domain)
		} else {
			line("selector_cache: %d schemas on %s, fields: %s", r.SelectorCache.SchemaRows, r.SelectorCache.Domain, strings.Join(r.SelectorCache.Fields, ", "))
		}
	}

	rec := r.Recommendation
	line("recommendation: %s — %s", rec.Strategy, rec.Reason)
	if len(rec.Alternatives) > 0 {
		line("alternatives: %s", strings.Join(rec.Alternatives, "; "))
	}
	if rec.Command == "" {
		line("command: (none — fix the fetch first)")
	} else {
		line("command: %s", rec.Command)
	}
	return b.String()
}
