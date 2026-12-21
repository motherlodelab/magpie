package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var (
	readPasswordFn = term.ReadPassword
	isTerminalFn   = term.IsTerminal
)

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Manage configuration and API keys"}

	var fromStdin bool
	setKey := &cobra.Command{
		Use:   "set-key <provider>",
		Short: "Prompt (masked) or read from stdin and store provider key in OS keyring",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if extract.NeedsOAuth(args[0]) {
				p := strings.ToLower(args[0])
				return fail(2, "config set-key: %s uses Google sign-in, not an API key — run `magpie auth login %s`", p, p)
			}
			var (
				raw []byte
				err error
			)
			fd := int(os.Stdin.Fd())
			if fromStdin || !isTerminalFn(fd) {
				raw, err = io.ReadAll(os.Stdin)
			} else {
				fmt.Fprintf(os.Stderr, "Enter API key for %s: ", args[0])
				raw, err = readPasswordFn(fd)
				fmt.Fprintln(os.Stderr)
			}
			if err != nil {
				return fmt.Errorf("config set-key: read key: %w", err)
			}
			key := strings.TrimSpace(string(raw))
			if key == "" {
				return fail(2, "config set-key: empty key")
			}
			if err := config.SetKey(args[0], key); err != nil {
				return fail(1, "%v", err)
			}
			fmt.Println("stored")
			return nil
		},
	}
	setKey.Flags().BoolVar(&fromStdin, "stdin", false, "read API key from stdin without prompting")

	set := &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Persist a configuration setting in config.yaml",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := cfgFile
			if path == "" {
				path = config.DefaultConfigPath()
			}
			if err := config.Set(path, args[0], args[1]); err != nil {
				return err
			}
			fmt.Printf("%s = %s\n", args[0], args[1])
			return nil
		},
	}
	// Stop flag parsing at <key> so negative numbers (e.g. max_cost -1) reach validation instead of pflag shorthand parsing.
	set.Flags().SetInterspersed(false)

	show := &cobra.Command{
		Use:   "show",
		Short: "Print resolved config (keys redacted)",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := resolveConfig()
			if err != nil {
				return err
			}
			b, err := json.MarshalIndent(cfg.Redacted(), "", "  ")
			if err != nil {
				return fmt.Errorf("config show: %w", err)
			}
			fmt.Println(string(b))
			return nil
		},
	}
	cmd.AddCommand(setKey, set, show)
	return cmd
}
