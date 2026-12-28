package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/session"
	"github.com/spf13/cobra"
)

func newSessionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "List or remove saved login sessions",
		Long: `Inspect or delete saved login sessions stored in the OS keyring
(or sealed 0600 sessions.json fallback). Cookie values are never printed.

Subcommands:
  magpie session ls [--json]
  magpie session rm <domain>`,
	}
	cmd.AddCommand(newSessionLsCmd(), newSessionRmCmd())
	return cmd
}

func newSessionLsCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List saved sessions (metadata only; cookie values never printed)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := session.Open(config.DefaultConfigDir())
			if err != nil {
				return err
			}
			metas, err := st.List()
			if err != nil {
				return err
			}
			if asJSON {
				if metas == nil {
					metas = []session.Meta{}
				}
				raw, merr := json.MarshalIndent(metas, "", "  ")
				if merr != nil {
					return fmt.Errorf("session ls: encode output: %w", merr)
				}
				if _, werr := fmt.Fprintln(cmd.OutOrStdout(), string(raw)); werr != nil {
					return fmt.Errorf("session ls: write output: %w", werr)
				}
				return nil
			}
			if len(metas) == 0 {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "session: no saved sessions") //nolint:errcheck // empty-state stderr hint
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "DOMAIN\tCAPTURED_AT\tEXPIRED\tCOOKIES") //nolint:errcheck // tabwriter buffers; Flush reports write errors
			for _, m := range metas {
				fmt.Fprintf(tw, "%s\t%s\t%t\t%d\n", //nolint:errcheck // tabwriter buffers; Flush reports write errors
					m.Domain, m.CapturedAt.UTC().Format(time.RFC3339), m.Expired, m.CookieCount)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print session metadata as a JSON array")
	return cmd
}

func newSessionRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rm <domain>",
		Short: "Delete a saved login session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := session.Open(config.DefaultConfigDir())
			if err != nil {
				return err
			}
			if err := st.Delete(args[0]); err != nil {
				if errors.Is(err, session.ErrNoSession) {
					return fmt.Errorf("session rm: %w for %q (see `magpie session ls`)", err, args[0])
				}
				return err
			}
			if _, werr := fmt.Fprintf(cmd.OutOrStdout(), "removed session for %s\n", session.NormalizeDomain(args[0])); werr != nil {
				return fmt.Errorf("session rm: write output: %w", werr)
			}
			return nil
		},
	}
}
