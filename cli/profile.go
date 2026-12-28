package cli

import (
	"fmt"
	"strings"

	"github.com/motherlodelab/magpie/config"
	"github.com/spf13/cobra"
)

// Profile aliases config.Profile so CLI callers and tests keep working
// seamlessly across the move to config/profiles.go.
type Profile = config.Profile

func loadProfiles() (map[string]Profile, error) { return config.LoadProfiles() }
func saveProfiles(m map[string]Profile) error   { return config.SaveProfiles(m) }
func maskSecret(s string) string                { return config.MaskSecret(s) }
func maskHeader(h string) string                { return config.MaskHeader(h) }

func resolveProfile(name, cookies string, headers []string) (string, []string, error) {
	return config.ResolveProfile(name, cookies, headers)
}

func newProfileCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Save and manage scrape credential profiles",
	}
	cmd.AddCommand(newProfileSaveCmd(), newProfileLsCmd(), newProfileRmCmd())
	return cmd
}

func newProfileSaveCmd() *cobra.Command {
	var cookies string
	var headers []string
	cmd := &cobra.Command{
		Use:   "save <name>",
		Short: "Upsert a profile (--cookies and/or --header, repeatable)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !config.ValidProfileName(name) {
				return fail(2, "profile name %q must match ^[a-zA-Z0-9_-]{1,32}$", name)
			}
			if cookies == "" && len(headers) == 0 {
				return fail(2, "nothing to save: pass --cookies and/or --header")
			}
			m, err := loadProfiles()
			if err != nil {
				return err
			}
			m[name] = Profile{Cookies: cookies, Headers: headers}
			return saveProfiles(m)
		},
	}
	cmd.Flags().StringVar(&cookies, "cookies", "", "raw Cookie header value, e.g. \"a=b; c=d\"")
	cmd.Flags().StringSliceVar(&headers, "header", nil, "raw request header, repeatable: \"Name: value\"")
	return cmd
}

func newProfileLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List profiles (secrets masked)",
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := loadProfiles()
			if err != nil {
				return err
			}
			for name, p := range m {
				var parts []string
				if p.Cookies != "" {
					parts = append(parts, "cookies="+maskSecret(p.Cookies))
				}
				for _, h := range p.Headers {
					parts = append(parts, maskHeader(h))
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", name, strings.Join(parts, " ")) //nolint:errcheck // stdout write to a cobra buffer; a short ls line is unactionable
			}
			return nil
		},
	}
}

func newProfileRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			m, err := loadProfiles()
			if err != nil {
				return err
			}
			if _, ok := m[name]; !ok {
				return fail(2, "unknown profile %q", name)
			}
			delete(m, name)
			return saveProfiles(m)
		},
	}
}
