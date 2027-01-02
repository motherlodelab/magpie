package extract

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultGoogleTokenURL = "https://oauth2.googleapis.com/token"
	vertexCloudScope      = "https://www.googleapis.com/auth/cloud-platform"
)

// vertexTokenSource resolves Google Application Default Credentials (ADC)
// bearer tokens using only the Go standard library:
//  1. Explicit bearer token (explicitToken or GOOGLE_OAUTH_ACCESS_TOKEN)
//  2. Service account JSON (RS256 JWT assertion exchange)
//  3. Authorized user JSON (OAuth2 refresh_token exchange)
type vertexTokenSource struct {
	explicitToken string
	tokenURL      string
	httpClient    *http.Client
	now           func() time.Time

	mu     sync.Mutex
	cached string
	expiry time.Time
}

func newVertexTokenSource(explicitToken, tokenURL string, client *http.Client) *vertexTokenSource {
	return &vertexTokenSource{
		explicitToken: strings.TrimSpace(explicitToken),
		tokenURL:      strings.TrimSpace(tokenURL),
		httpClient:    client,
		now:           time.Now,
	}
}

func (s *vertexTokenSource) Token(ctx context.Context) (string, error) {
	if s.explicitToken != "" {
		return s.explicitToken, nil
	}
	if v := strings.TrimSpace(os.Getenv("GOOGLE_OAUTH_ACCESS_TOKEN")); v != "" {
		return v, nil
	}

	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	s.mu.Lock()
	if s.cached != "" && now.Add(60*time.Second).Before(s.expiry) {
		tok := s.cached
		s.mu.Unlock()
		return tok, nil
	}
	s.mu.Unlock()

	raw, path, err := readADCFile()
	if err != nil {
		return "", err
	}
	var meta struct {
		Type         string `json:"type"`
		ClientEmail  string `json:"client_email"`
		PrivateKey   string `json:"private_key"`
		TokenURI     string `json:"token_uri"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", fmt.Errorf("vertex: parse ADC credentials %s: %w", path, err)
	}

	var tok string
	var expiresIn int
	switch meta.Type {
	case "service_account":
		tok, expiresIn, err = s.exchangeServiceAccount(ctx, meta.ClientEmail, meta.PrivateKey, meta.TokenURI, now)
	case "authorized_user":
		tok, expiresIn, err = s.exchangeAuthorizedUser(ctx, meta.ClientID, meta.ClientSecret, meta.RefreshToken)
	default:
		return "", fmt.Errorf("vertex: unsupported ADC credential type %q in %s (want service_account or authorized_user)", meta.Type, path)
	}
	if err != nil {
		return "", err
	}
	if expiresIn <= 0 {
		expiresIn = 3600
	}

	s.mu.Lock()
	s.cached = tok
	s.expiry = now.Add(time.Duration(expiresIn) * time.Second)
	s.mu.Unlock()
	return tok, nil
}

func readADCFile() ([]byte, string, error) {
	if p := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, p, fmt.Errorf("vertex: read GOOGLE_APPLICATION_CREDENTIALS (%s): %w", p, err)
		}
		return b, p, nil
	}
	p := wellKnownADCPath()
	if p != "" {
		if b, err := os.ReadFile(p); err == nil {
			return b, p, nil
		}
	}
	return nil, "", errors.New("vertex: no Google ADC credentials found (set GOOGLE_OAUTH_ACCESS_TOKEN, GOOGLE_APPLICATION_CREDENTIALS, or run `gcloud auth application-default login`)")
}

func wellKnownADCPath() string {
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "gcloud", "application_default_credentials.json")
		}
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")
	}
	return ""
}

func (s *vertexTokenSource) resolveTokenURL(fileTokenURI string) string {
	if s.tokenURL != "" {
		return s.tokenURL
	}
	if v := strings.TrimSpace(fileTokenURI); v != "" {
		return v
	}
	return defaultGoogleTokenURL
}

func (s *vertexTokenSource) exchangeServiceAccount(ctx context.Context, clientEmail, privateKeyPEM, fileTokenURI string, now time.Time) (string, int, error) {
	if clientEmail == "" || privateKeyPEM == "" {
		return "", 0, errors.New("vertex: service_account credentials missing client_email or private_key")
	}
	privKey, err := parseRSAPrivateKey(privateKeyPEM)
	if err != nil {
		return "", 0, fmt.Errorf("vertex: parse service_account private_key: %w", err)
	}
	tokenURL := s.resolveTokenURL(fileTokenURI)
	iat := now.Unix()
	assertion, err := signRS256JWT(privKey, clientEmail, tokenURL, iat, iat+3600)
	if err != nil {
		return "", 0, fmt.Errorf("vertex: sign service_account JWT: %w", err)
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	return s.postTokenForm(ctx, tokenURL, form)
}

func (s *vertexTokenSource) exchangeAuthorizedUser(ctx context.Context, clientID, clientSecret, refreshToken string) (string, int, error) {
	if clientID == "" || clientSecret == "" || refreshToken == "" {
		return "", 0, errors.New("vertex: authorized_user credentials missing client_id, client_secret, or refresh_token")
	}
	tokenURL := s.resolveTokenURL("")
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"refresh_token": {refreshToken},
	}
	return s.postTokenForm(ctx, tokenURL, form)
}

func (s *vertexTokenSource) postTokenForm(ctx context.Context, tokenURL string, form url.Values) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("vertex: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := s.httpClient
	if client == nil {
		client = httpClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("vertex: token exchange failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // body fully read below; close error unactionable

	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", 0, fmt.Errorf("vertex: read token response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", 0, fmt.Errorf("vertex: token exchange returned HTTP %d", resp.StatusCode)
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(out, &tr); err != nil {
		return "", 0, fmt.Errorf("vertex: decode token response: %w", err)
	}
	if tr.AccessToken == "" {
		return "", 0, errors.New("vertex: token response missing access_token")
	}
	return tr.AccessToken, tr.ExpiresIn, nil
}

func parseRSAPrivateKey(pemStr string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("invalid PEM block")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("private key is not RSA")
		}
		return rsaKey, nil
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}

func signRS256JWT(priv *rsa.PrivateKey, iss, aud string, iat, exp int64) (string, error) {
	headerJSON := `{"alg":"RS256","typ":"JWT"}`
	claims, err := json.Marshal(map[string]any{
		"iss":   iss,
		"scope": vertexCloudScope,
		"aud":   aud,
		"iat":   iat,
		"exp":   exp,
	})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString([]byte(headerJSON)) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}
