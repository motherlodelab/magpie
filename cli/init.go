package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	magpiemcp "github.com/motherlodelab/magpie/mcp"
	"github.com/motherlodelab/magpie/mcp/clients"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

// mcpStanza is the fixed generic stdio shape we emit; the struct keeps field
// order stable. No env block, ever — init never touches secrets.
type mcpStanza struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// initUserDirs is the directory-resolution seam for tests.
var initUserDirs = clients.UserDirs

// initExecutable is the executable-resolution seam for tests.
var initExecutable = os.Executable

func newInitCmd() *cobra.Command {
	var (
		client string
		all    bool
		dryRun bool
		check  bool
		list   bool
		asJSON bool
	)
	validClients := strings.Join(append(clients.Names(), "generic"), "|")
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write or verify the magpie MCP stanza in agent client configs",
		Long: `Write or verify the magpie MCP stanza in agent client configs.

Merges into existing JSON or TOML configs (never drops other servers, keys, or
TOML comments; backs up existing files once to <path>.magpie.bak) and is
idempotent on re-run. Never creates missing app directories and never emits an
env block; keys flow from your own environment.

Modes (mutually exclusive):
  --client <id|generic>  Write one client's config (or print generic JSON)
  --all                  Write all detected installed global clients
  --check                Verify configured client files, binary, and MCP handshake
  --list [--json]        List all supported clients with detected/configured status`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runInit(cmd.Context(), initOptions{
				Client: client,
				All:    all,
				DryRun: dryRun,
				Check:  check,
				List:   list,
				JSON:   asJSON,
			})
		},
	}
	cmd.Flags().StringVar(&client, "client", "", validClients)
	cmd.Flags().BoolVar(&all, "all", false, "write to all detected installed global clients")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the stanza or planned writes to stdout instead of writing")
	cmd.Flags().BoolVar(&check, "check", false, "validate configured client files, binary, and MCP handshake")
	cmd.Flags().BoolVar(&list, "list", false, "list supported MCP clients with detected and configured status")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output --list as JSON")
	return cmd
}

type initOptions struct {
	Client string
	All    bool
	DryRun bool
	Check  bool
	List   bool
	JSON   bool
}

// InitClientStatus is one row emitted by `magpie init --list --json`.
type InitClientStatus struct {
	ID            string `json:"id"`
	Path          string `json:"path"`
	Detected      bool   `json:"detected"`
	Configured    bool   `json:"configured"`
	ProjectScoped bool   `json:"project_scoped"`
}

func runInit(ctx context.Context, o initOptions) error {
	modes := 0
	if o.Client != "" {
		modes++
	}
	if o.All {
		modes++
	}
	if o.Check {
		modes++
	}
	if o.List {
		modes++
	}
	if modes == 0 {
		return fail(2, "init: specify one of --client, --all, --check, or --list")
	}
	if modes > 1 {
		return fail(2, "init: --client, --all, --check, and --list are mutually exclusive")
	}
	if o.Check && o.DryRun {
		return fail(2, "init: --check and --dry-run cannot be combined")
	}
	if o.List && o.DryRun {
		return fail(2, "init: --list and --dry-run cannot be combined")
	}
	if o.JSON && !o.List {
		return fail(2, "init: --json requires --list")
	}

	switch {
	case o.List:
		return runInitList(o.JSON)
	case o.Check:
		return runInitCheck(ctx)
	case o.All:
		return runInitAll(o.DryRun)
	default:
		return runInitClient(o.Client, o.DryRun)
	}
}

func runInitList(asJSON bool) error {
	d, err := initUserDirs()
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}
	detectedSet := map[string]bool{}
	for _, spec := range clients.Detect(d) {
		detectedSet[spec.ID] = true
	}
	names := clients.Names()
	items := make([]InitClientStatus, 0, len(names))
	for _, id := range names {
		spec, _ := clients.Lookup(id)
		path := spec.Path(d)
		_, cfgd, cerr := clients.CheckConfig(spec, path, "magpie")
		configured := false
		if cerr == nil {
			configured = cfgd
		} else if !errors.Is(cerr, clients.ErrJSONC) && cfgd && hasRemoteURL(spec, path, "magpie") {
			configured = true
		}
		items = append(items, InitClientStatus{
			ID:            spec.ID,
			Path:          path,
			Detected:      detectedSet[spec.ID],
			Configured:    configured,
			ProjectScoped: spec.ProjectScoped,
		})
	}
	if asJSON {
		b, err := json.MarshalIndent(items, "", "  ")
		if err != nil {
			return fmt.Errorf("init: %w", err)
		}
		fmt.Println(string(b))
		return nil
	}
	fmt.Printf("%-16s %-10s %-11s %-8s %s\n", "CLIENT", "DETECTED", "CONFIGURED", "SCOPE", "PATH")
	for _, it := range items {
		scope := "global"
		if it.ProjectScoped {
			scope = "project"
		}
		fmt.Printf("%-16s %-10t %-11t %-8s %s\n", it.ID, it.Detected, it.Configured, scope, it.Path)
	}
	return nil
}

func runInitClient(client string, dryRun bool) error {
	if client == "generic" {
		st, err := buildStanza()
		if err != nil {
			return err
		}
		b, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return fmt.Errorf("init: %w", err)
		}
		fmt.Println(string(b))
		return nil
	}

	spec, ok := clients.Lookup(client)
	if !ok {
		return fail(2, "init: unknown client %q (valid: %s, generic)", client, strings.Join(clients.Names(), ", "))
	}

	exe, err := resolveInitExecutable()
	if err != nil {
		return err
	}

	if dryRun {
		snippet, err := formatClientStanza(spec, exe)
		if err != nil {
			return fmt.Errorf("init: %w", err)
		}
		fmt.Print(snippet)
		return nil
	}

	d, err := initUserDirs()
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}
	path := spec.Path(d)
	if err := clients.WriteStdio(spec, path, "magpie", exe); err != nil {
		if errors.Is(err, clients.ErrJSONC) {
			printJSONCSnippet(spec, exe)
		}
		return fmt.Errorf("init: %w", err)
	}
	fmt.Println("wrote", path)
	return nil
}

func runInitAll(dryRun bool) error {
	d, err := initUserDirs()
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}
	exe, err := resolveInitExecutable()
	if err != nil {
		return err
	}
	detected := clients.Detect(d)
	if len(detected) == 0 {
		fmt.Println("no supported MCP clients detected")
		return nil
	}

	var errs []error
	for _, spec := range detected {
		path := spec.Path(d)
		if dryRun {
			fmt.Printf("would write %s (%s)\n", spec.ID, path)
			continue
		}
		if err := clients.WriteStdio(spec, path, "magpie", exe); err != nil {
			if errors.Is(err, clients.ErrJSONC) {
				printJSONCSnippet(spec, exe)
			}
			errs = append(errs, fmt.Errorf("%s: %w", spec.ID, err))
			continue
		}
		fmt.Printf("wrote %s (%s)\n", spec.ID, path)
	}
	if len(errs) > 0 {
		return fmt.Errorf("init: %w", errors.Join(errs...))
	}
	return nil
}

func runInitCheck(ctx context.Context) error {
	d, err := initUserDirs()
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}

	broken := false
	configuredCount := 0
	for _, id := range clients.Names() {
		spec, _ := clients.Lookup(id)
		path := spec.Path(d)
		exePath, configured, err := clients.CheckConfig(spec, path, "magpie")
		if err != nil {
			if errors.Is(err, clients.ErrJSONC) {
				fmt.Printf("SKIP %s (%s): JSONC comments (manual config)\n", spec.ID, path)
				continue
			}
			if configured && hasRemoteURL(spec, path, "magpie") {
				configuredCount++
				fmt.Printf("OK   %s (%s): http\n", spec.ID, path)
				continue
			}
			fmt.Printf("FAIL %s (%s): %v\n", spec.ID, path, err)
			broken = true
			continue
		}
		if !configured {
			continue
		}
		configuredCount++
		if err := checkExecutable(exePath); err != nil {
			fmt.Printf("FAIL %s (%s): %v\n", spec.ID, path, err)
			broken = true
			continue
		}
		fmt.Printf("OK   %s (%s): %s\n", spec.ID, path, exePath)
	}
	if configuredCount == 0 && !broken {
		fmt.Println("INFO no MCP clients configured (run 'magpie init --all' or 'magpie init --client <id>')")
	}

	if ctx == nil {
		ctx = context.Background()
	}
	toolCount, err := checkMCPHandshake(ctx)
	if err != nil {
		fmt.Printf("FAIL mcp (in-process): %v\n", err)
		broken = true
	} else {
		fmt.Printf("OK   mcp (in-process): initialize + tools/list (%d tools)\n", toolCount)
	}

	if broken {
		return fail(1, "init: check failed")
	}
	return nil
}

func checkMCPHandshake(ctx context.Context) (int, error) {
	srv := magpiemcp.NewServer(magpiemcp.Deps{})
	ct, st := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		return 0, fmt.Errorf("server connect: %w", err)
	}
	defer func() { _ = ss.Close() }() //nolint:errcheck // best-effort cleanup

	client := sdk.NewClient(&sdk.Implementation{Name: "magpie-init-check", Version: Version}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		return 0, fmt.Errorf("initialize: %w", err)
	}
	defer func() { _ = cs.Close() }() //nolint:errcheck // best-effort cleanup

	res, err := cs.ListTools(ctx, &sdk.ListToolsParams{})
	if err != nil {
		return 0, fmt.Errorf("tools/list: %w", err)
	}
	if len(res.Tools) == 0 {
		return 0, fmt.Errorf("tools/list returned 0 tools")
	}
	return len(res.Tools), nil
}

func formatClientStanza(spec clients.Spec, exe string) (string, error) {
	if spec.Format == clients.FormatTOML {
		return clients.FormatTOMLSection(spec.RootKey, "magpie", map[string]any{
			"command": exe,
			"args":    []string{"serve"},
		})
	}
	b, err := json.MarshalIndent(spec.StdioEntry(exe), "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func printJSONCSnippet(spec clients.Spec, exe string) {
	inner := map[string]any{
		"magpie": spec.StdioEntry(exe),
	}
	var root map[string]any
	if a, b, ok := strings.Cut(spec.RootKey, "."); ok {
		root = map[string]any{a: map[string]any{b: inner}}
	} else {
		root = map[string]any{spec.RootKey: inner}
	}
	snippet, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return
	}
	fmt.Fprintf(os.Stderr, "Add this snippet manually to your %s config:\n%s\n", spec.ID, snippet)
}

func resolveInitExecutable() (string, error) {
	exe, err := initExecutable()
	if err != nil {
		return "", fmt.Errorf("init: resolve magpie path: %w", err)
	}
	return exe, nil
}

// buildStanza uses the absolute executable path — GUI clients don't
// inherit your shell PATH, so a bare "magpie" only works when the client
// was launched from a terminal that has it.
func buildStanza() (mcpStanza, error) {
	exe, err := resolveInitExecutable()
	if err != nil {
		return mcpStanza{}, err
	}
	return mcpStanza{Command: exe, Args: []string{"serve"}}, nil
}
