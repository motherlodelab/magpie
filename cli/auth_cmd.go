package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/motherlodelab/magpie/extract"
	"github.com/spf13/cobra"
)

func newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Sign in, sign out, and inspect OAuth provider connections",
	}

	login := &cobra.Command{
		Use:   "login <provider>",
		Short: "Sign in to an OAuth provider (google-ai-ultra)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := strings.ToLower(strings.TrimSpace(args[0]))
			if !extract.NeedsOAuth(p) {
				return fail(2, "auth login: %q is not an OAuth provider (supported: google-ai-ultra)", args[0])
			}
			client := cliUltraClient
			if client.ClientID == "" || client.ClientSecret == "" {
				var err error
				client, err = extract.ResolveGoogleUltraClient()
				if err != nil {
					return err
				}
			}
			return runAuthLogin(cmd.Context(), client, cliOAuthStore, os.Stdin, os.Stdout, os.Stderr, openBrowserURL)
		},
	}

	logout := &cobra.Command{
		Use:   "logout <provider>",
		Short: "Sign out of an OAuth provider on this device",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := strings.ToLower(strings.TrimSpace(args[0]))
			if !extract.NeedsOAuth(p) {
				return fail(2, "auth logout: %q is not an OAuth provider (supported: google-ai-ultra)", args[0])
			}
			return runAuthLogout(p, cliOAuthStore, os.Stdout)
		},
	}

	var statusJSON bool
	status := &cobra.Command{
		Use:   "status",
		Short: "Show OAuth connection status (never prints tokens)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAuthStatus(cliUltraClient, cliOAuthStore, statusJSON, os.Stdout)
		},
	}
	status.Flags().BoolVar(&statusJSON, "json", false, "output status as JSON")

	cmd.AddCommand(login, logout, status)
	return cmd
}

type authStatusRow struct {
	Provider   string `json:"provider"`
	Configured bool   `json:"configured"`
	Connected  bool   `json:"connected"`
	Email      string `json:"email,omitempty"`
	ExpiresAt  string `json:"expires_at,omitempty"`
	Error      string `json:"error,omitempty"`
}

func runAuthLogin(ctx context.Context, client extract.GoogleUltraClient, store extract.OAuthCredentialStore, in io.Reader, out, errOut io.Writer, opener func(string) error) error {
	sess, err := extract.StartGoogleUltraLogin(ctx, client, store)
	if err != nil {
		return err
	}
	defer func() { _ = sess.Close() }() //nolint:errcheck // best-effort cleanup

	_, _ = fmt.Fprintf(errOut, "Open this URL in your browser to sign in to Google AI Ultra plan:\n  %s\n\n", sess.AuthURL())                                                                                        //nolint:errcheck // best-effort prompt output
	_, _ = fmt.Fprintf(errOut, "Notice: Requests on the Google AI Ultra plan follow Google's Unpaid Services terms — Google may log and review prompts and responses.\n  %s\n\n", extract.GoogleUltraUnpaidTermsURL) //nolint:errcheck // best-effort prompt output
	_, _ = fmt.Fprintf(errOut, "Waiting for browser callback on %s (or paste the final callback URL from a remote browser):\n", sess.RedirectURI())                                                                  //nolint:errcheck // best-effort prompt output

	if opener != nil {
		_ = opener(sess.AuthURL()) //nolint:errcheck // URL is already printed above
	}

	type waitRes struct {
		cred extract.GoogleUltraCredential
		err  error
	}
	waitCh := make(chan waitRes, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		cred, werr := sess.Wait(ctx)
		waitCh <- waitRes{cred: cred, err: werr}
	}()

	var pasteErrCh chan error
	if in != nil {
		pasteErrCh = make(chan error, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			sc := bufio.NewScanner(in)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				if _, cerr := sess.CompleteFromURL(ctx, line); cerr != nil {
					pasteErrCh <- cerr
				}
				return
			}
		}()
	}

	var res waitRes
	select {
	case res = <-waitCh:
	case perr := <-pasteErrCh:
		_ = sess.Close() //nolint:errcheck // unwind Wait goroutine
		<-waitCh
		res.err = perr
	}

	// Unblock any deadline-capable reader (e.g., pipes in tests) when the
	// loopback callback wins before EOF; os.Stdin is left to process exit.
	if dl, ok := in.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = dl.SetReadDeadline(time.Now()) //nolint:errcheck // best-effort wake
	}
	if in == nil || in != os.Stdin {
		wg.Wait()
	}

	if res.err != nil {
		return res.err
	}
	if res.cred.Email != "" {
		if _, err := fmt.Fprintf(out, "Connected to Google AI Ultra plan (%s)\n", res.cred.Email); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintln(out, "Connected to Google AI Ultra plan"); err != nil {
			return err
		}
	}
	return nil
}

func runAuthLogout(provider string, store extract.OAuthCredentialStore, out io.Writer) error {
	if store == nil {
		return errors.New("auth logout: no credential store configured")
	}
	if err := store.Delete(provider); err != nil {
		return fmt.Errorf("auth logout: %w", err)
	}
	_, err := fmt.Fprintf(out, "Signed out of %s on this device.\nTo revoke access everywhere, visit %s\n", provider, extract.GoogleUltraRevokeURL)
	return err
}

func runAuthStatus(client extract.GoogleUltraClient, store extract.OAuthCredentialStore, asJSON bool, out io.Writer) error {
	configured := client.ClientID != "" && client.ClientSecret != ""
	if !configured {
		if _, err := extract.ResolveGoogleUltraClient(); err == nil {
			configured = true
		}
	}
	row := authStatusRow{
		Provider:   "google-ai-ultra",
		Configured: configured,
	}
	if store != nil {
		raw, err := store.Load("google-ai-ultra")
		switch {
		case err == nil && len(raw) > 0:
			cred, perr := extract.ParseGoogleUltraCredential(raw)
			if perr != nil {
				row.Error = perr.Error()
			} else {
				row.Connected = true
				row.Email = cred.Email
				if cred.ExpiresAt > 0 {
					row.ExpiresAt = time.Unix(cred.ExpiresAt, 0).UTC().Format(time.RFC3339)
				}
			}
		case err != nil && !errors.Is(err, os.ErrNotExist):
			row.Error = err.Error()
		}
	}
	if asJSON {
		b, err := json.MarshalIndent(row, "", "  ")
		if err != nil {
			return fmt.Errorf("auth status: %w", err)
		}
		_, err = fmt.Fprintln(out, string(b))
		return err
	}
	state := "not signed in"
	if !row.Configured {
		state = "not configured (Google allowlisted OAuth client required)"
	} else if row.Connected {
		if row.Email != "" {
			state = "connected (" + row.Email + ")"
		} else {
			state = "connected"
		}
	} else if row.Error != "" {
		state = "error: " + row.Error
	}
	if _, err := fmt.Fprintf(out, "provider: %s\nconfigured: %v\nconnected: %v\nstatus: %s\n", row.Provider, row.Configured, row.Connected, state); err != nil {
		return err
	}
	if row.Email != "" {
		if _, err := fmt.Fprintf(out, "email: %s\n", row.Email); err != nil {
			return err
		}
	}
	if row.ExpiresAt != "" {
		if _, err := fmt.Fprintf(out, "expires_at: %s\n", row.ExpiresAt); err != nil {
			return err
		}
	}
	return nil
}

func openBrowserURL(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}
