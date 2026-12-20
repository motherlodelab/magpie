package extract

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// GoogleUltraAuthorizeURL is Google's OAuth 2.0 authorization endpoint.
	GoogleUltraAuthorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	// GoogleUltraTokenURL is Google's OAuth 2.0 token endpoint (DPoP htu target).
	GoogleUltraTokenURL = "https://oauth2.googleapis.com/token"
	// GoogleUltraQuotaScope is the required scope for :createPerUserQuota.
	GoogleUltraQuotaScope = "https://www.googleapis.com/auth/generative-language.peruserquota"
	// GoogleUltraScopes is the full OAuth scope string requested at consent.
	GoogleUltraScopes = "openid email profile " + GoogleUltraQuotaScope
	// GoogleUltraUnpaidTermsURL is the required disclosure link for Google AI Ultra third-party apps.
	GoogleUltraUnpaidTermsURL = "https://ai.google.dev/gemini-api/terms#unpaid-services"
	// GoogleUltraUpgradeURL is Google's upgrade landing page for ineligible accounts.
	GoogleUltraUpgradeURL = "https://ai.dev/ultra"
	// GoogleUltraGuideURL is Google's third-party allowance guide.
	GoogleUltraGuideURL = "https://ai.dev/connect"
	// GoogleUltraRevokeURL is Google's account connections page for disconnecting everywhere.
	GoogleUltraRevokeURL = "https://myaccount.google.com/connections"
	// GoogleUltraCallbackPath is the loopback OAuth redirect path.
	GoogleUltraCallbackPath = "/oauth2callback"
	// GoogleUltraCallbackTimeout bounds how long a sign-in flow waits for browser consent.
	GoogleUltraCallbackTimeout = 10 * time.Minute

	googleUltraRefreshLead = 5 * time.Minute
	googleUltraProviderID  = "google-ai-ultra"
)

// Exported OAuth sentinels (cli.exitCode maps all three auth-setup sentinels to exit 7).
var (
	// ErrOAuthNotConfigured means no allowlisted Google Desktop OAuth client ID/secret is configured.
	ErrOAuthNotConfigured = errors.New("extract: google-ai-ultra OAuth client is not configured — Google requires an allowlisted Desktop app OAuth client (or use the gemini provider with your monthly included Gemini API credits)")
	// ErrNotSignedIn means no OAuth credential is stored for the provider.
	ErrNotSignedIn = errors.New("extract: not signed in to google-ai-ultra — run `magpie auth login google-ai-ultra` or sign in from Settings")
	// ErrOAuthReauth means the stored OAuth grant expired (7-day DPoP refresh window), was revoked, or is corrupt.
	ErrOAuthReauth = errors.New("extract: google-ai-ultra sign-in is no longer valid — sign in again")
	// ErrOAuthClientUnauthorized means Google rejected or disabled the OAuth client itself.
	ErrOAuthClientUnauthorized = errors.New("extract: google-ai-ultra OAuth client is not authorized")
)

// Build-time OAuth client coordinates injected via -ldflags once Motherlode Labs'
// own GCP Desktop app OAuth client is allowlisted by Google. Intentionally empty
// in source control: never copy or embed another application's OAuth client.
var (
	googleUltraClientID     string
	googleUltraClientSecret string
)

// OAuthCredentialStore persists opaque serialized OAuth credentials for a
// provider (keyring in CLI; keyring + sealed keys.json in desktop).
// Missing credentials MUST return os.ErrNotExist.
type OAuthCredentialStore interface {
	Load(provider string) ([]byte, error)
	Save(provider string, data []byte) error
	Delete(provider string) error
}

// DPoPJWK holds an ES256 (P-256) JSON Web Key bound to the OAuth refresh grant.
type DPoPJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d"`
}

// GoogleUltraCredential is the serialized credential stored inside OAuthCredentialStore.
type GoogleUltraCredential struct {
	Type      string  `json:"type"`
	Access    string  `json:"access"`
	Refresh   string  `json:"refresh"`
	ExpiresAt int64   `json:"expires_at"`
	DPoPJWK   DPoPJWK `json:"dpop_jwk"`
	DPoPNonce string  `json:"dpop_nonce,omitempty"`
	Email     string  `json:"email,omitempty"`
}

// GoogleUltraClient configures the Google OAuth Desktop app client and
// endpoints (AuthorizeURL and TokenURL default to Google's production URLs
// and can be overridden in hermetic tests).
type GoogleUltraClient struct {
	ClientID     string
	ClientSecret string
	AuthorizeURL string
	TokenURL     string
	HTTPClient   *http.Client
}

func (c GoogleUltraClient) authorizeURL() string {
	if c.AuthorizeURL != "" {
		return c.AuthorizeURL
	}
	return GoogleUltraAuthorizeURL
}

func (c GoogleUltraClient) tokenURL() string {
	if c.TokenURL != "" {
		return c.TokenURL
	}
	return GoogleUltraTokenURL
}

var oauthHTTPClient = &http.Client{Timeout: 30 * time.Second}

func (c GoogleUltraClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return oauthHTTPClient
}

// ResolveGoogleUltraClient resolves the OAuth client from env
// (MAGPIE_GOOGLE_ULTRA_CLIENT_ID + MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET) first,
// falling back to build-time -ldflags variables. Missing either fails closed
// with ErrOAuthNotConfigured.
func ResolveGoogleUltraClient() (GoogleUltraClient, error) {
	envID := strings.TrimSpace(os.Getenv("MAGPIE_GOOGLE_ULTRA_CLIENT_ID"))
	envSecret := strings.TrimSpace(os.Getenv("MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET"))
	if envID != "" || envSecret != "" {
		if envID == "" || envSecret == "" {
			return GoogleUltraClient{}, ErrOAuthNotConfigured
		}
		return GoogleUltraClient{ClientID: envID, ClientSecret: envSecret}, nil
	}
	id := strings.TrimSpace(googleUltraClientID)
	secret := strings.TrimSpace(googleUltraClientSecret)
	if id == "" || secret == "" {
		return GoogleUltraClient{}, ErrOAuthNotConfigured
	}
	return GoogleUltraClient{ClientID: id, ClientSecret: secret}, nil
}

// ParseGoogleUltraCredential validates raw JSON bytes from a store.
// Corrupt JSON or a malformed/incomplete DPoP key returns ErrOAuthReauth.
func ParseGoogleUltraCredential(raw []byte) (GoogleUltraCredential, error) {
	var cred GoogleUltraCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return GoogleUltraCredential{}, fmt.Errorf("%w: malformed credential", ErrOAuthReauth)
	}
	if cred.Access == "" || cred.Refresh == "" {
		return GoogleUltraCredential{}, fmt.Errorf("%w: incomplete credential", ErrOAuthReauth)
	}
	if _, err := parseDPoPKey(cred.DPoPJWK); err != nil {
		return GoogleUltraCredential{}, fmt.Errorf("%w: invalid DPoP key", ErrOAuthReauth)
	}
	return cred, nil
}

// PreflightOAuth checks (with zero network I/O) that an OAuth provider has
// a configured client and a structurally valid stored credential.
func PreflightOAuth(client GoogleUltraClient, store OAuthCredentialStore, provider string) error {
	p := strings.ToLower(provider)
	if !NeedsOAuth(p) {
		return nil
	}
	if client.ClientID == "" || client.ClientSecret == "" {
		resolved, err := ResolveGoogleUltraClient()
		if err != nil {
			return err
		}
		client = resolved
	}
	if store == nil {
		return ErrNotSignedIn
	}
	raw, err := store.Load(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotSignedIn
		}
		return fmt.Errorf("extract: load %s credential: %w", p, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return ErrNotSignedIn
	}
	if _, err := ParseGoogleUltraCredential(raw); err != nil {
		return err
	}
	return nil
}

func randomBase64URL(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("extract: random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func generatePKCE() (verifier, challenge string, err error) {
	verifier, err = randomBase64URL(32)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func generateDPoPKey() (*ecdsa.PrivateKey, DPoPJWK, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, DPoPJWK{}, fmt.Errorf("extract: generate P-256 key: %w", err)
	}
	dBuf, err := priv.Bytes()
	if err != nil {
		return nil, DPoPJWK{}, fmt.Errorf("extract: encode P-256 private key: %w", err)
	}
	pubBuf, err := priv.PublicKey.Bytes()
	if err != nil || len(pubBuf) != 65 || pubBuf[0] != 0x04 {
		return nil, DPoPJWK{}, fmt.Errorf("extract: encode P-256 public key: %w", err)
	}
	jwk := DPoPJWK{
		Kty: "EC",
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(pubBuf[1:33]),
		Y:   base64.RawURLEncoding.EncodeToString(pubBuf[33:65]),
		D:   base64.RawURLEncoding.EncodeToString(dBuf),
	}
	return priv, jwk, nil
}

func parseDPoPKey(jwk DPoPJWK) (*ecdsa.PrivateKey, error) {
	if jwk.Kty != "EC" || jwk.Crv != "P-256" {
		return nil, errors.New("unsupported JWK type/curve")
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil || len(xBytes) != 32 {
		return nil, errors.New("invalid JWK x")
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(jwk.Y)
	if err != nil || len(yBytes) != 32 {
		return nil, errors.New("invalid JWK y")
	}
	dBytes, err := base64.RawURLEncoding.DecodeString(jwk.D)
	if err != nil || len(dBytes) != 32 {
		return nil, errors.New("invalid JWK d")
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), dBytes)
	if err != nil {
		return nil, errors.New("invalid P-256 private scalar")
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil || len(pub) != 65 || pub[0] != 0x04 || !bytes.Equal(pub[1:33], xBytes) || !bytes.Equal(pub[33:65], yBytes) {
		return nil, errors.New("JWK public coordinates do not match private scalar")
	}
	return priv, nil
}

type dpopProofClaims struct {
	JTI   string
	Nonce string
	IAT   int64
}

// createDPoPProof signs an RFC 9449 ES256 DPoP JWT with a raw 64-byte R||S signature.
func createDPoPProof(priv *ecdsa.PrivateKey, jwk DPoPJWK, htu string, claims dpopProofClaims) (string, error) {
	header := map[string]any{
		"typ": "dpop+jwt",
		"alg": "ES256",
		"jwk": map[string]string{
			"kty": jwk.Kty,
			"crv": jwk.Crv,
			"x":   jwk.X,
			"y":   jwk.Y,
		},
	}
	payload := map[string]any{
		"htm": "POST",
		"htu": htu,
		"iat": claims.IAT,
		"jti": claims.JTI,
	}
	if claims.Nonce != "" {
		payload["nonce"] = claims.Nonce
	}
	hJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	pJSON, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hJSON) + "." + base64.RawURLEncoding.EncodeToString(pJSON)
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		return "", fmt.Errorf("extract: sign DPoP proof: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

type tokenEndpointResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int64  `json:"expires_in"`
	Scope            string `json:"scope"`
	IDToken          string `json:"id_token"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

type tokenHTTPResult struct {
	status     int
	body       tokenEndpointResponse
	nonce      string
	serverTime int64
}

func postGoogleToken(ctx context.Context, client GoogleUltraClient, params url.Values, dpop string) (tokenHTTPResult, error) {
	form := make(url.Values, len(params)+2)
	for k, v := range params {
		form[k] = slices.Clone(v)
	}
	form.Set("client_id", client.ClientID)
	form.Set("client_secret", client.ClientSecret)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.tokenURL(), strings.NewReader(form.Encode()))
	if err != nil {
		return tokenHTTPResult{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("DPoP", dpop)

	resp, err := client.httpClient().Do(req)
	if err != nil {
		return tokenHTTPResult{}, err
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // body read below; close error unactionable

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return tokenHTTPResult{}, err
	}
	var parsed tokenEndpointResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		parsed = tokenEndpointResponse{
			Error:            fmt.Sprintf("HTTP %d", resp.StatusCode),
			ErrorDescription: truncate(raw, 200),
		}
	}
	var serverTime int64
	if d := resp.Header.Get("Date"); d != "" {
		if t, perr := http.ParseTime(d); perr == nil {
			serverTime = t.Unix()
		}
	}
	return tokenHTTPResult{
		status:     resp.StatusCode,
		body:       parsed,
		nonce:      resp.Header.Get("DPoP-Nonce"),
		serverTime: serverTime,
	}, nil
}

func describeTokenError(prefix string, status int, body tokenEndpointResponse) error {
	parts := []string{fmt.Sprintf("%s: HTTP %d", prefix, status)}
	if body.Error != "" {
		parts = append(parts, body.Error)
	}
	if body.ErrorDescription != "" {
		parts = append(parts, body.ErrorDescription)
	}
	return errors.New(strings.Join(parts, " "))
}

func validateGoogleIDToken(idToken, wantNonce, wantClientID string, now time.Time) (string, error) {
	if idToken == "" {
		return "", errors.New("extract: Google sign-in returned no ID token")
	}
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return "", errors.New("extract: Google sign-in returned a malformed ID token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", errors.New("extract: Google sign-in returned an unreadable ID token")
	}
	var claims struct {
		Iss   string `json:"iss"`
		Aud   string `json:"aud"`
		Nonce string `json:"nonce"`
		Exp   int64  `json:"exp"`
		Email string `json:"email"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return "", errors.New("extract: Google sign-in returned invalid ID token JSON")
	}
	issuerOK := claims.Iss == "https://accounts.google.com" || claims.Iss == "accounts.google.com"
	notExpired := claims.Exp > now.Unix()-60
	if !issuerOK || claims.Aud != wantClientID || claims.Nonce != wantNonce || !notExpired {
		return "", errors.New("extract: Google sign-in returned an ID token that failed validation")
	}
	return claims.Email, nil
}

// GoogleUltraLoginSession owns one in-flight loopback OAuth 2.0 + PKCE + DPoP
// login flow, including its loopback http.Server goroutine.
type GoogleUltraLoginSession struct {
	client      GoogleUltraClient
	store       OAuthCredentialStore
	authURL     string
	redirectURI string
	verifier    string
	state       string
	nonce       string
	dpopPriv    *ecdsa.PrivateKey
	dpopJWK     DPoPJWK
	now         func() time.Time

	srv *http.Server
	ln  net.Listener
	wg  sync.WaitGroup

	exchangeMu sync.Mutex // serializes code exchange so duplicate callbacks never burn the single-use code
	mu         sync.Mutex
	closed     bool
	finished   bool
	resCred    GoogleUltraCredential
	resErr     error
	doneCh     chan struct{}
	closeOnce  sync.Once
}

// StartGoogleUltraLogin starts a loopback OAuth callback server on 127.0.0.1:0
// and returns the session whose AuthURL should be opened in the browser.
// Callers MUST call Wait or Close to stop the server and release its port.
func StartGoogleUltraLogin(ctx context.Context, client GoogleUltraClient, store OAuthCredentialStore) (*GoogleUltraLoginSession, error) {
	if client.ClientID == "" || client.ClientSecret == "" {
		return nil, ErrOAuthNotConfigured
	}
	verifier, challenge, err := generatePKCE()
	if err != nil {
		return nil, err
	}
	state, err := randomBase64URL(32)
	if err != nil {
		return nil, err
	}
	nonce, err := randomBase64URL(32)
	if err != nil {
		return nil, err
	}
	priv, jwk, err := generateDPoPKey()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("extract: listen loopback callback: %w", err)
	}
	redirectURI := "http://" + ln.Addr().String() + GoogleUltraCallbackPath
	q := url.Values{
		"client_id":             {client.ClientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"scope":                 {GoogleUltraScopes},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"nonce":                 {nonce},
	}
	s := &GoogleUltraLoginSession{
		client:      client,
		store:       store,
		authURL:     client.authorizeURL() + "?" + q.Encode(),
		redirectURI: redirectURI,
		verifier:    verifier,
		state:       state,
		nonce:       nonce,
		dpopPriv:    priv,
		dpopJWK:     jwk,
		now:         time.Now,
		ln:          ln,
		doneCh:      make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(GoogleUltraCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		s.handleCallback(ctx, w, r)
	})
	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		_ = s.srv.Serve(ln) //nolint:errcheck // returns http.ErrServerClosed on shutdown
	}()
	return s, nil
}

// AuthURL returns the full Google authorization URL to open in the user's browser.
func (s *GoogleUltraLoginSession) AuthURL() string { return s.authURL }

// RedirectURI returns the loopback redirect_uri bound for this session.
func (s *GoogleUltraLoginSession) RedirectURI() string { return s.redirectURI }

func (s *GoogleUltraLoginSession) handleCallback(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("state") != s.state {
		writeCallbackHTML(w, http.StatusBadRequest, "Sign-in failed", "Sign-in state mismatch. Please start sign-in again.")
		return
	}
	if oauthErr := q.Get("error"); oauthErr != "" {
		var err error
		if oauthErr == "access_denied" {
			err = errors.New("extract: Google sign-in was canceled")
		} else {
			err = fmt.Errorf("extract: Google sign-in failed: %s", oauthErr)
		}
		s.finishWithResult(GoogleUltraCredential{}, err)
		writeCallbackHTML(w, http.StatusOK, "Sign-in not completed", err.Error())
		return
	}
	code := q.Get("code")
	if code == "" {
		err := errors.New("extract: Google sign-in callback missing authorization code")
		s.finishWithResult(GoogleUltraCredential{}, err)
		writeCallbackHTML(w, http.StatusBadRequest, "Sign-in failed", err.Error())
		return
	}
	cred, err := s.completeCode(ctx, code)
	if err != nil {
		writeCallbackHTML(w, http.StatusBadRequest, "Sign-in failed", err.Error())
		return
	}
	msg := "Signed in to Google AI Ultra plan. You can close this tab."
	if cred.Email != "" {
		msg = fmt.Sprintf("Signed in to Google AI Ultra plan as %s. You can close this tab.", cred.Email)
	}
	writeCallbackHTML(w, http.StatusOK, "Signed in", msg)
}

func writeCallbackHTML(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	doc := fmt.Sprintf("<!doctype html><html><head><meta charset=utf-8><title>%s</title></head><body style=\"font-family:system-ui,sans-serif;max-width:34rem;margin:4rem auto;padding:0 1rem\"><h1>%s</h1><p>%s</p></body></html>",
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(body))
	_, _ = io.WriteString(w, doc) //nolint:errcheck // best-effort browser response
}

// CompleteFromURL completes a login session from a manually pasted final callback URL
// (for remote SSH or headless hosts where the browser ran on another machine).
func (s *GoogleUltraLoginSession) CompleteFromURL(ctx context.Context, rawURL string) (GoogleUltraCredential, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return GoogleUltraCredential{}, fmt.Errorf("extract: invalid callback URL: %w", err)
	}
	q := u.Query()
	if q.Get("state") != s.state {
		return GoogleUltraCredential{}, errors.New("extract: sign-in state mismatch")
	}
	if oauthErr := q.Get("error"); oauthErr != "" {
		if oauthErr == "access_denied" {
			err = errors.New("extract: Google sign-in was canceled")
		} else {
			err = fmt.Errorf("extract: Google sign-in failed: %s", oauthErr)
		}
		s.finishWithResult(GoogleUltraCredential{}, err)
		return GoogleUltraCredential{}, err
	}
	code := q.Get("code")
	if code == "" {
		return GoogleUltraCredential{}, errors.New("extract: missing authorization code")
	}
	return s.completeCode(ctx, code)
}

func (s *GoogleUltraLoginSession) completeCode(ctx context.Context, code string) (GoogleUltraCredential, error) {
	s.exchangeMu.Lock()
	defer s.exchangeMu.Unlock()

	s.mu.Lock()
	if s.finished {
		cred, err := s.resCred, s.resErr
		s.mu.Unlock()
		return cred, err
	}
	s.mu.Unlock()

	cred, err := s.exchangeCode(ctx, code)
	s.finishWithResult(cred, err)
	return cred, err
}

func (s *GoogleUltraLoginSession) finishWithResult(cred GoogleUltraCredential, err error) {
	s.mu.Lock()
	if !s.finished {
		s.finished = true
		s.resCred = cred
		s.resErr = err
		close(s.doneCh)
	}
	s.mu.Unlock()
}

func (s *GoogleUltraLoginSession) exchangeCode(ctx context.Context, code string) (GoogleUltraCredential, error) {
	codeHash := sha256.Sum256([]byte(code))
	jti := base64.RawURLEncoding.EncodeToString(codeHash[:])
	proof, err := createDPoPProof(s.dpopPriv, s.dpopJWK, s.client.tokenURL(), dpopProofClaims{
		JTI: jti,
		IAT: s.now().Unix(),
	})
	if err != nil {
		return GoogleUltraCredential{}, err
	}
	res, err := postGoogleToken(ctx, s.client, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {s.verifier},
		"redirect_uri":  {s.redirectURI},
	}, proof)
	if err != nil {
		return GoogleUltraCredential{}, fmt.Errorf("extract: Google sign-in token exchange: %w", err)
	}
	if res.status != http.StatusOK || res.body.AccessToken == "" || res.body.RefreshToken == "" {
		return GoogleUltraCredential{}, describeTokenError("extract: Google sign-in failed", res.status, res.body)
	}
	if !slices.Contains(strings.Fields(res.body.Scope), GoogleUltraQuotaScope) {
		return GoogleUltraCredential{}, errors.New("extract: Google did not grant access to the Google AI Ultra plan — try signing in again")
	}
	email, err := validateGoogleIDToken(res.body.IDToken, s.nonce, s.client.ClientID, s.now())
	if err != nil {
		return GoogleUltraCredential{}, err
	}
	expiresIn := res.body.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3599
	}
	cred := GoogleUltraCredential{
		Type:      "oauth",
		Access:    res.body.AccessToken,
		Refresh:   res.body.RefreshToken,
		ExpiresAt: s.now().Unix() + expiresIn,
		DPoPJWK:   s.dpopJWK,
		Email:     email,
	}
	if s.store != nil {
		raw, merr := json.Marshal(cred)
		if merr != nil {
			return GoogleUltraCredential{}, fmt.Errorf("extract: encode credential: %w", merr)
		}
		if serr := s.store.Save(googleUltraProviderID, raw); serr != nil {
			return GoogleUltraCredential{}, fmt.Errorf("extract: save credential: %w", serr)
		}
	}
	return cred, nil
}

// Wait blocks until the login completes, ctx is canceled, or the 10-minute
// consent timeout expires, and shuts down the loopback server before returning.
func (s *GoogleUltraLoginSession) Wait(ctx context.Context) (GoogleUltraCredential, error) {
	defer func() { _ = s.Close() }() //nolint:errcheck // best-effort shutdown after completion
	timer := time.NewTimer(GoogleUltraCallbackTimeout)
	defer timer.Stop()
	select {
	case <-s.doneCh:
		s.mu.Lock()
		cred, err := s.resCred, s.resErr
		s.mu.Unlock()
		return cred, err
	case <-ctx.Done():
		return GoogleUltraCredential{}, ctx.Err()
	case <-timer.C:
		return GoogleUltraCredential{}, errors.New("extract: Google sign-in timed out after 10 minutes")
	}
}

// Close shuts down the loopback server and waits for its goroutine to exit.
func (s *GoogleUltraLoginSession) Close() error {
	var err error
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		if !s.finished {
			s.finished = true
			s.resErr = context.Canceled
			close(s.doneCh)
		}
		s.mu.Unlock()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err = s.srv.Shutdown(shutCtx)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		s.wg.Wait()
	})
	return err
}

// GoogleUltraTokenSource resolves and refreshes Google AI Ultra access tokens
// safely across concurrent workers.
type GoogleUltraTokenSource struct {
	client GoogleUltraClient
	store  OAuthCredentialStore
	now    func() time.Time
	mu     sync.Mutex
}

// NewGoogleUltraTokenSource constructs a mutex-guarded token source backed by store.
func NewGoogleUltraTokenSource(client GoogleUltraClient, store OAuthCredentialStore) *GoogleUltraTokenSource {
	return &GoogleUltraTokenSource{
		client: client,
		store:  store,
		now:    time.Now,
	}
}

// Token returns a valid Bearer access token, refreshing automatically within
// 5 minutes of expiry and persisting updated tokens and DPoP nonce.
func (ts *GoogleUltraTokenSource) Token(ctx context.Context) (string, error) {
	if ts == nil || ts.store == nil {
		return "", ErrNotSignedIn
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()

	raw, err := ts.store.Load(googleUltraProviderID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotSignedIn
		}
		return "", fmt.Errorf("extract: load google-ai-ultra credential: %w", err)
	}
	cred, err := ParseGoogleUltraCredential(raw)
	if err != nil {
		return "", err
	}
	now := ts.now()
	if cred.ExpiresAt > now.Add(googleUltraRefreshLead).Unix() {
		return cred.Access, nil
	}
	client := ts.client
	if client.ClientID == "" || client.ClientSecret == "" {
		resolved, rerr := ResolveGoogleUltraClient()
		if rerr != nil {
			return "", rerr
		}
		client = resolved
	}
	refreshed, err := ts.refresh(ctx, client, cred)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(refreshed)
	if err != nil {
		return "", fmt.Errorf("extract: encode refreshed credential: %w", err)
	}
	if err := ts.store.Save(googleUltraProviderID, encoded); err != nil {
		return "", fmt.Errorf("extract: save refreshed credential: %w", err)
	}
	return refreshed.Access, nil
}

func (ts *GoogleUltraTokenSource) refresh(ctx context.Context, client GoogleUltraClient, cred GoogleUltraCredential) (GoogleUltraCredential, error) {
	priv, err := parseDPoPKey(cred.DPoPJWK)
	if err != nil {
		return GoogleUltraCredential{}, fmt.Errorf("%w: invalid DPoP key", ErrOAuthReauth)
	}
	nonce := cred.DPoPNonce
	var serverIAT int64

	send := func() (tokenHTTPResult, error) {
		jti, rerr := randomBase64URL(24)
		if rerr != nil {
			return tokenHTTPResult{}, rerr
		}
		iat := ts.now().Unix()
		if serverIAT != 0 {
			iat = serverIAT
		}
		proof, perr := createDPoPProof(priv, cred.DPoPJWK, client.tokenURL(), dpopProofClaims{
			JTI:   jti,
			Nonce: nonce,
			IAT:   iat,
		})
		if perr != nil {
			return tokenHTTPResult{}, perr
		}
		return postGoogleToken(ctx, client, url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {cred.Refresh},
		}, proof)
	}

	res, err := send()
	if err != nil {
		return GoogleUltraCredential{}, fmt.Errorf("extract: Google token refresh: %w", err)
	}
	for retry := 0; retry < 2; retry++ {
		if res.body.Error == "use_dpop_nonce" && res.nonce != "" && nonce != res.nonce {
			nonce = res.nonce
		} else if res.body.Error == "invalid_dpop_proof" && serverIAT == 0 && res.serverTime != 0 {
			serverIAT = res.serverTime
		} else {
			break
		}
		res, err = send()
		if err != nil {
			return GoogleUltraCredential{}, fmt.Errorf("extract: Google token refresh: %w", err)
		}
	}

	if res.status != http.StatusOK || res.body.AccessToken == "" {
		if res.body.Error == "invalid_grant" || res.body.Error == "unauthorized_client" {
			return GoogleUltraCredential{}, ErrOAuthReauth
		}
		return GoogleUltraCredential{}, describeTokenError("extract: Google token refresh failed", res.status, res.body)
	}
	expiresIn := res.body.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3599
	}
	updated := cred
	updated.Access = res.body.AccessToken
	if res.body.RefreshToken != "" {
		updated.Refresh = res.body.RefreshToken
	}
	updated.ExpiresAt = ts.now().Unix() + expiresIn
	if res.nonce != "" {
		updated.DPoPNonce = res.nonce
	} else if nonce != "" {
		updated.DPoPNonce = nonce
	}
	return updated, nil
}
