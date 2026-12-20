package cli

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/research"
	"github.com/zalando/go-keyring"
)

func seedCLIGoogleUltraCred(t *testing.T, access, refresh, email string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dBuf, err := priv.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	pubBuf, err := priv.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	cred := extract.GoogleUltraCredential{
		Type:      "oauth",
		Access:    access,
		Refresh:   refresh,
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
		DPoPJWK: extract.DPoPJWK{
			Kty: "EC",
			Crv: "P-256",
			X:   base64.RawURLEncoding.EncodeToString(pubBuf[1:33]),
			Y:   base64.RawURLEncoding.EncodeToString(pubBuf[33:65]),
			D:   base64.RawURLEncoding.EncodeToString(dBuf),
		},
		Email: email,
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	if err := (config.KeyringOAuthStore{}).Save("google-ai-ultra", raw); err != nil {
		t.Fatal(err)
	}
}

func TestCLI_AuthStatusAndLogout(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	const (
		accessCanary  = "secret-access-token-canary"
		refreshCanary = "secret-refresh-token-canary"
	)
	seedCLIGoogleUltraCred(t, accessCanary, refreshCanary, "cli@gmail.com")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_ID", "cid")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET", "csec")

	var out bytes.Buffer
	if err := runAuthStatus(extract.GoogleUltraClient{}, config.KeyringOAuthStore{}, true, &out); err != nil {
		t.Fatalf("runAuthStatus JSON: %v", err)
	}
	s := out.String()
	if !strings.Contains(s, `"connected": true`) || !strings.Contains(s, `"email": "cli@gmail.com"`) {
		t.Errorf("auth status JSON = %s", s)
	}
	for _, secret := range []string{accessCanary, refreshCanary, `"d":`, `"dpop_jwk"`, "csec"} {
		if strings.Contains(s, secret) {
			t.Errorf("auth status leaked secret %q in:\n%s", secret, s)
		}
	}

	out.Reset()
	if err := runAuthLogout("google-ai-ultra", config.KeyringOAuthStore{}, &out); err != nil {
		t.Fatalf("runAuthLogout: %v", err)
	}
	if !strings.Contains(out.String(), extract.GoogleUltraRevokeURL) {
		t.Errorf("logout output missing revoke URL: %s", out.String())
	}
	if _, err := (config.KeyringOAuthStore{}).Load("google-ai-ultra"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cred should be deleted after logout, got err=%v", err)
	}
}

func TestCLI_AuthLoginManualPaste(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	const (
		clientID     = "cli-cid"
		clientSecret = "cli-csec"
	)
	var capturedNonce string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, err := json.Marshal(map[string]string{"alg": "RS256"})
		if err != nil {
			t.Errorf("marshal header: %v", err)
			return
		}
		p, err := json.Marshal(map[string]any{
			"iss":   "https://accounts.google.com",
			"aud":   clientID,
			"nonce": capturedNonce,
			"exp":   time.Now().Add(time.Hour).Unix(),
			"email": "paste@gmail.com",
		})
		if err != nil {
			t.Errorf("marshal payload: %v", err)
			return
		}
		idTok := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(p) + ".sig"
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "paste-access",
			"refresh_token": "paste-refresh",
			"expires_in":    3600,
			"scope":         extract.GoogleUltraScopes,
			"id_token":      idTok,
		}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	defer srv.Close()

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pr.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close pr: %v", err)
		}
		if err := pw.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close pw: %v", err)
		}
	})

	var outBuf, errBuf bytes.Buffer
	client := extract.GoogleUltraClient{ClientID: clientID, ClientSecret: clientSecret, TokenURL: srv.URL}
	opener := func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		capturedNonce = u.Query().Get("nonce")
		cb := u.Query().Get("redirect_uri") + "?code=pasted-code&state=" + url.QueryEscape(u.Query().Get("state")) + "\n"
		if _, err := pw.WriteString(cb); err != nil {
			return err
		}
		return pw.Close()
	}

	if err := runAuthLogin(t.Context(), client, config.KeyringOAuthStore{}, pr, &outBuf, &errBuf, opener); err != nil {
		t.Fatalf("runAuthLogin: %v", err)
	}
	if !strings.Contains(errBuf.String(), extract.GoogleUltraUnpaidTermsURL) {
		t.Errorf("login stderr missing Unpaid Services terms URL:\n%s", errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "Connected to Google AI Ultra plan (paste@gmail.com)") {
		t.Errorf("login stdout = %q", outBuf.String())
	}
	raw, err := (config.KeyringOAuthStore{}).Load("google-ai-ultra")
	if err != nil {
		t.Fatalf("stored cred missing: %v", err)
	}
	cred, err := extract.ParseGoogleUltraCredential(raw)
	if err != nil || cred.Email != "paste@gmail.com" {
		t.Fatalf("cred = %+v, err = %v", cred, err)
	}
}

func TestCLI_ConfigSetKeyRejectsOAuth(t *testing.T) {
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"config", "set-key", "google-ai-ultra"})
	err := root.Execute()
	if err == nil {
		t.Fatal("config set-key google-ai-ultra should fail")
	}
	if codeOf(err) != 2 {
		t.Errorf("exit = %d, want 2 (err=%v)", codeOf(err), err)
	}
	if !strings.Contains(err.Error(), "magpie auth login google-ai-ultra") {
		t.Errorf("err = %v, want hint pointing to magpie auth login google-ai-ultra", err)
	}
}

func TestCLI_GoogleUltraExit7WhenSignedOut(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	testEnv(t, "cache.db")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_ID", "")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET", "")

	// 1) Unconfigured client → exit 7 on extract, crawl, cache heal, research pre-I/O.
	mdFile := filepath.Join(t.TempDir(), "page.md")
	if err := os.WriteFile(mdFile, []byte("# Widget\n$12.99"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runExtract(t.Context(), extractOptions{
		Schema: priceSchema(t), ContentType: "markdown", File: mdFile,
		Provider: "google-ai-ultra", Model: "gemini-3.5-flash-lite",
	})
	if codeOf(err) != 7 || !errors.Is(err, extract.ErrOAuthNotConfigured) {
		t.Errorf("extract unconfigured: code=%d err=%v, want 7 / ErrOAuthNotConfigured", codeOf(err), err)
	}

	// 2) Configured client, but not signed in → exit 7 pre-I/O (nonexistent seed never fetched).
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_ID", "cid")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET", "csec")

	err = runCrawl(t.Context(), "file:///nonexistent-ultra-seed.html", crawlCLIOptions{
		Schema: priceSchema(t), Format: "jsonl",
		Provider: "google-ai-ultra", Model: "gemini-3.5-flash-lite",
	})
	if codeOf(err) != 7 || !errors.Is(err, extract.ErrNotSignedIn) {
		t.Errorf("crawl signed-out: code=%d err=%v, want 7 / ErrNotSignedIn", codeOf(err), err)
	}

	// research.Check pre-I/O
	cfg, err := resolveConfig()
	if err != nil {
		t.Fatal(err)
	}
	db := mustOpenDB(t, cfg.CacheDB)
	err = research.Check(scrapeDeps(db, cfg), research.Job{
		Question: "test question",
		Options:  research.Options{Provider: "google-ai-ultra", Model: "gemini-3.5-flash-lite", MaxCostUSD: 1},
	})
	if codeOf(err) != 7 || !errors.Is(err, extract.ErrNotSignedIn) {
		t.Errorf("research.Check signed-out: code=%d err=%v, want 7 / ErrNotSignedIn", codeOf(err), err)
	}

	// cache heal pre-I/O
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{
		"cache", "heal",
		"--domain", "example.com",
		"--schema", priceSchema(t),
		"--seed-url", "file:///nonexistent-heal.html",
		"--provider", "google-ai-ultra",
	})
	err = root.Execute()
	if codeOf(err) != 7 || !errors.Is(err, extract.ErrNotSignedIn) {
		t.Errorf("cache heal signed-out: code=%d err=%v, want 7 / ErrNotSignedIn", codeOf(err), err)
	}
}

func TestCLI_GoogleUltraCostAndMaxCostExempt(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	dbPath := testEnv(t, "cache.db")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_ID", "cid")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET", "csec")
	t.Setenv("MAGPIE_MAX_COST", "0.000001")
	seedCLIGoogleUltraCred(t, "ultra-tok", "ultra-ref", "u@gmail.com")

	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "text/event-stream")
		for _, line := range []string{
			"data: {\"event_type\":\"step.start\",\"index\":0,\"step\":{\"type\":\"model_output\"}}\n\n",
			"data: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"{\\\"name\\\":\\\"Widget\\\",\\\"price\\\":12.99}\"}}\n\n",
			"data: {\"event_type\":\"step.stop\",\"index\":0}\n\n",
			"data: {\"event_type\":\"interaction.completed\",\"interaction\":{\"status\":\"completed\",\"usage\":{\"total_input_tokens\":100,\"total_output_tokens\":20,\"total_thought_tokens\":5}}}\n\n",
			"data: [DONE]\n\n",
		} {
			if _, err := io.WriteString(w, line); err != nil {
				t.Errorf("write SSE: %v", err)
				return
			}
		}
	}))
	defer srv.Close()
	t.Setenv("MAGPIE_BASE_URL", srv.URL)

	if err := scrapeOne(t, "google-ai-ultra", "gemini-3.5-flash-lite"); err != nil {
		t.Fatalf("google-ai-ultra with tiny max-cost: %v (want flat exemption)", err)
	}
	if !strings.HasPrefix(gotUA, "magpie/") {
		t.Errorf("User-Agent = %q, want magpie/<ver>", gotUA)
	}
	db := mustOpenDB(t, dbPath)
	byProv, err := db.SpendByProvider(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range byProv {
		if row.Provider == "google-ai-ultra" {
			found = true
			if row.USDEstimate != 0 {
				t.Errorf("google-ai-ultra usd_estimate = %v, want 0", row.USDEstimate)
			}
		}
	}
	if !found {
		t.Errorf("llm_calls missing google-ai-ultra row: %+v", byProv)
	}
}
