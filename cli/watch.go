package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/webhook"

	"github.com/spf13/cobra"
)

// watchEveryFloor is the minimum loop interval: watch is a cron-shaped
// check, not a load tool; faster polling belongs to a crawler.
const watchEveryFloor = 30 * time.Second

func newWatchCmd() *cobra.Command {
	var every, webhook string
	var once bool
	var render, lang string
	var include, exclude []string
	cmd := &cobra.Command{
		Use:   "watch <url>",
		Short: "Watch a URL for changes: snapshot → word-diff → webhook",
		Long: `Store a markdown snapshot of the URL, then report a word-diff whenever
the content changes. --once runs a single check (the cron/systemd-timer
mode); otherwise the loop repeats every --every until Ctrl-C (exit 0).
On change (and only on change) the word-diff prints and --webhook
receives one POST {url, changed, old_hash, new_hash, diff}. Silence on
no-change, like magpie diff. Zero LLM.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWatch(cmd.Context(), args[0], watchOptions{
				Every: every, Webhook: webhook, Once: once, Render: render, Lang: lang,
				Include: include, Exclude: exclude,
			})
		},
	}
	cmd.Flags().StringVar(&every, "every", "", "check interval, e.g. 5m, 1h (minimum 30s; required)")
	cmd.Flags().BoolVar(&once, "once", false, "run a single check and exit (cron/systemd-timer mode)")
	cmd.Flags().StringVar(&webhook, "webhook", "", "URL to POST {url, changed, old_hash, new_hash, diff} on change")
	cmd.Flags().StringVar(&render, "render", "", "auto|static|browser")
	cmd.Flags().StringVar(&lang, "lang", "", "Accept-Language header value, e.g. fr-CA,fr;q=0.9")
	cmd.Flags().StringSliceVar(&include, "include", nil, "comma-separated CSS selectors: watch only matching subtrees")
	cmd.Flags().StringSliceVar(&exclude, "exclude", nil, "comma-separated CSS selectors: drop matching nodes")
	return cmd
}

type watchOptions struct {
	Every   string
	Webhook string
	Once    bool
	Render  string
	Lang    string
	Include []string
	Exclude []string
}

// validateWatch is watch's pre-I/O gate: --every (present, a duration, at
// the floor), scrape.ValidateOptions, then the resolved config. Shared by
// runWatch and `magpie run`; it returns the config the loop proceeds with
// and the parsed interval, so nothing is resolved twice.
func validateWatch(o watchOptions) (cfg config.Config, interval time.Duration, err error) {
	if o.Every == "" {
		return cfg, 0, fail(2, "watch: --every is required (e.g. --every 5m)")
	}
	interval, err = time.ParseDuration(o.Every)
	if err != nil {
		return cfg, 0, fail(2, "watch: --every %q is not a duration (e.g. 5m, 1h)", o.Every)
	}
	if interval < watchEveryFloor {
		return cfg, 0, fail(2, "watch: --every %s is below the %s floor", o.Every, watchEveryFloor)
	}
	if err := scrape.ValidateOptions(scrape.Options{
		Render: o.Render, Lang: o.Lang,
		Scope: clean.Scope{Include: o.Include, Exclude: o.Exclude},
	}); err != nil {
		return cfg, 0, err
	}
	cfg, err = resolveConfig()
	if err != nil {
		return cfg, 0, err
	}
	return cfg, interval, nil
}

func runWatch(ctx context.Context, rawURL string, o watchOptions) error {
	cfg, interval, err := validateWatch(o)
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)
	deps := scrapeDeps(db, cfg)
	opts := scrape.Options{
		Render: o.Render, Lang: o.Lang, Webhook: o.Webhook,
		Scope: clean.Scope{Include: o.Include, Exclude: o.Exclude},
	}

	check := func() error {
		res, err := scrape.CheckForChange(ctx, deps, rawURL, opts)
		if err != nil {
			return err
		}
		// Diff-command precedent: silence = unchanged, exit 0 either way.
		if !res.Changed {
			return nil
		}
		fmt.Printf("changed=true old=%s new=%s\n%s", res.OldHash, res.NewHash, res.Diff)
		if res.WebhookStatus != "" && res.WebhookStatus != "sent" {
			fmt.Fprintf(os.Stderr, "watch: webhook %s\n", res.WebhookStatus)
		}
		return nil
	}

	if o.Once {
		return check()
	}
	// Immediate first check, then ticker; Ctrl-C exits 0. Loop mode also
	// drains due webhook rows between checks so transient sink failures
	// retry without a separate daemon.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	var q *webhook.Queue
	if o.Webhook != "" {
		q = webhook.NewQueue(db, webhook.QueueOptions{})
	}
	if err := check(); err != nil {
		return err
	}
	if q != nil {
		_ = q.Drain(ctx, 0) //nolint:errcheck // best-effort drain; watch loop must continue on sink errors
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if q != nil {
				_ = q.Drain(ctx, 0) //nolint:errcheck // best-effort drain between checks
			}
			if err := check(); err != nil {
				return err
			}
		}
	}
}
