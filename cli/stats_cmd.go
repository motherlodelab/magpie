package cli

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/motherlodelab/magpie/store"

	"github.com/spf13/cobra"
)

func newStatsCmd() *cobra.Command {
	var since string
	var jsonOut bool
	var project string
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Summarize runs, cache efficiency, challenges, and LLM spend",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runStats(statsOptions{Since: since, JSON: jsonOut, Project: project})
		},
	}
	cmd.Flags().StringVar(&since, "since", "30d", "lookback window (e.g. 30d, 7d, 24h, all, or YYYY-MM-DD)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit summary as JSON")
	cmd.Flags().StringVar(&project, "project", "", "filter by project ID")
	return cmd
}

type statsOptions struct {
	Since   string
	JSON    bool
	Project string
}

func runStats(o statsOptions) error {
	since, err := parseSince(o.Since, time.Now().UTC())
	if err != nil {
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

	// ponytail: wire o.Project filter into store.StatsSummary once H3-T10a merges project_id.
	_ = o.Project
	sum, err := db.StatsSummary(since)
	if err != nil {
		return err
	}
	if o.JSON {
		doc, merr := marshalOut(sum, "stats")
		if merr != nil {
			return merr
		}
		fmt.Println(doc)
		return nil
	}
	return writeStatsTable(sum)
}

func parseSince(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "all") || s == "0" {
		return time.Time{}, nil
	}
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		days, err := strconv.Atoi(s[:len(s)-1])
		if err != nil || days < 0 {
			return time.Time{}, fail(2, "stats: invalid --since %q (use e.g. 30d, 24h, all, or YYYY-MM-DD)", raw)
		}
		if days == 0 {
			return time.Time{}, nil
		}
		return now.Add(-time.Duration(days) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, fail(2, "stats: --since %q must not be negative", raw)
		}
		if d == 0 {
			return time.Time{}, nil
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fail(2, "stats: invalid --since %q (use e.g. 30d, 24h, all, or YYYY-MM-DD)", raw)
}

func writeStatsTable(sum store.StatsSummary) error {
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "METRIC\tVALUE")                                   //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Runs\t%d\n", sum.Runs)                             //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Pages OK\t%d\n", sum.PagesOK)                      //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Pages Err\t%d\n", sum.PagesErr)                    //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Cache Hits\t%d\n", sum.CacheHits)                  //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Cache Hit Ratio\t%.1f%%\n", sum.CacheHitRatio*100) //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Cache Heals\t%d\n", sum.CacheHeals)                //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Challenges\t%d\n", sum.Challenges)                 //nolint:errcheck // tabwriter buffers; Flush reports write errors
	fmt.Fprintf(tw, "Total USD\t$%.4f\n", sum.USDTotal)                 //nolint:errcheck // tabwriter buffers; Flush reports write errors
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(sum.ByProvider) == 0 {
		return nil
	}
	fmt.Println()
	ptw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(ptw, "PROVIDER\tCALLS\tPROMPT_TOKENS\tCOMPLETION_TOKENS\tUSD") //nolint:errcheck // tabwriter buffers; Flush reports write errors
	for _, p := range sum.ByProvider {
		fmt.Fprintf(ptw, "%s\t%d\t%d\t%d\t$%.4f\n", //nolint:errcheck // tabwriter buffers; Flush reports write errors
			p.Provider, p.Calls, p.PromptTokens, p.CompletionTokens, p.USDEstimate)
	}
	return ptw.Flush()
}
