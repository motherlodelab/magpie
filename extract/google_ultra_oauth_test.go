package extract

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memOAuthStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newMemOAuthStore() *memOAuthStore {
	return &memOAuthStore{data: map[string][]byte{}}
}

func (m *memOAuthStore) Load(provider string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.data[strings.ToLower(provider)]
	if !ok {
		return nil, os.ErrNotExist
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out, nil
}

func (m *memOAuthStore) Save(provider string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.data[strings.ToLower(provider)] = cp
	return nil
}

func (m *memOAuthStore) Delete(provider string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, strings.ToLower(provider))
	return nil
}

func mustEncodeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode JSON: %v", err)
	}
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return b
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	return u
}

func mustCloseBody(t *testing.T, resp *http.Response) {
	t.Helper()
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
}

func mustCloseSession(t *testing.T, sess *GoogleUltraLoginSession) {
	t.Helper()
	if err := sess.Close(); err != nil {
		t.Errorf("close session: %v", err)
	}
}

func mustLoadParsedCred(t *testing.T, store *memOAuthStore) GoogleUltraCredential {
	t.Helper()
	raw, err := store.Load("google-ai-ultra")
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	cred, err := ParseGoogleUltraCredential(raw)
	if err != nil {
		t.Fatalf("ParseGoogleUltraCredential: %v", err)
	}
	return cred
}

func makeTestIDToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	h := mustMarshalJSON(t, map[string]string{"alg": "RS256", "typ": "JWT"})
	p := mustMarshalJSON(t, claims)
	return base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(p) + ".sig"
}

// verifyDPoPJWT cryptographically verifies a DPoP proof JWT with stdlib ecdsa.Verify
// and checks exact 32-byte JWK coordinates + exact 64-byte raw R||S signature.
func verifyDPoPJWT(t *testing.T, jwtStr, wantHTU string) (header map[string]any, payload map[string]any) {
	t.Helper()
	parts := strings.Split(jwtStr, ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP JWT parts = %d, want 3", len(parts))
	}
	hBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode DPoP header: %v", err)
	}
	pBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode DPoP payload: %v", err)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode DPoP sig: %v", err)
	}
	if len(sigBytes) != 64 {
		t.Fatalf("DPoP sig len = %d, want exact 64-byte raw R||S (not DER)", len(sigBytes))
	}
	if err := json.Unmarshal(hBytes, &header); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}
	if err := json.Unmarshal(pBytes, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if header["typ"] != "dpop+jwt" || header["alg"] != "ES256" {
		t.Fatalf("DPoP header typ/alg = %v/%v, want dpop+jwt/ES256", header["typ"], header["alg"])
	}
	jwk, ok := header["jwk"].(map[string]any)
	if !ok {
		t.Fatalf("DPoP header missing jwk: %v", header)
	}
	if _, hasD := jwk["d"]; hasD {
		t.Fatal("DPoP header jwk leaked private scalar d")
	}
	xRaw, err := base64.RawURLEncoding.DecodeString(fmt.Sprint(jwk["x"]))
	if err != nil || len(xRaw) != 32 {
		t.Fatalf("DPoP jwk.x decoded len = %d (%v), want 32", len(xRaw), err)
	}
	yRaw, err := base64.RawURLEncoding.DecodeString(fmt.Sprint(jwk["y"]))
	if err != nil || len(yRaw) != 32 {
		t.Fatalf("DPoP jwk.y decoded len = %d (%v), want 32", len(yRaw), err)
	}
	uncompressed := make([]byte, 65)
	uncompressed[0] = 0x04
	copy(uncompressed[1:33], xRaw)
	copy(uncompressed[33:65], yRaw)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressed)
	if err != nil {
		t.Fatalf("ParseUncompressedPublicKey: %v", err)
	}
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, sum[:], r, s) {
		t.Fatal("DPoP ES256 signature failed ecdsa.Verify")
	}
	if payload["htm"] != "POST" {
		t.Errorf("DPoP htm = %v, want POST", payload["htm"])
	}
	if wantHTU != "" && payload["htu"] != wantHTU {
		t.Errorf("DPoP htu = %v, want %q", payload["htu"], wantHTU)
	}
	return header, payload
}

// TestGoogleUltraOAuth_DPoPFormat runs 200 keygen+sign iterations to catch any
// leading-zero truncation or ASN.1 DER regression.
func TestGoogleUltraOAuth_DPoPFormat(t *testing.T) {
	t.Parallel()
	for i := 0; i < 200; i++ {
		priv, jwk, err := generateDPoPKey()
		if err != nil {
			t.Fatalf("iter %d: generateDPoPKey: %v", i, err)
		}
		for name, enc := range map[string]string{"x": jwk.X, "y": jwk.Y, "d": jwk.D} {
			raw, derr := base64.RawURLEncoding.DecodeString(enc)
			if derr != nil || len(raw) != 32 {
				t.Fatalf("iter %d: jwk.%s decoded len = %d (%v), want 32", i, name, len(raw), derr)
			}
		}
		if _, err := parseDPoPKey(jwk); err != nil {
			t.Fatalf("iter %d: parseDPoPKey: %v", i, err)
		}
		proof, err := createDPoPProof(priv, jwk, GoogleUltraTokenURL, dpopProofClaims{
			JTI: "jti-test",
			IAT: time.Now().Unix(),
		})
		if err != nil {
			t.Fatalf("iter %d: createDPoPProof: %v", i, err)
		}
		verifyDPoPJWT(t, proof, GoogleUltraTokenURL)
	}
}

func TestGoogleUltraOAuth_LoginFlow(t *testing.T) {
	const (
		clientID     = "test-desktop-client-id"
		clientSecret = "test-desktop-client-secret"
		authCode     = "google-auth-code-123"
	)
	var expectedChallenge, expectedNonce, expectedRedirect string
	var tokenSrvURL string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm: %v", err)
		}
		if r.Form.Get("client_id") != clientID || r.Form.Get("client_secret") != clientSecret {
			t.Errorf("client creds mismatch: id=%q", r.Form.Get("client_id"))
		}
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != authCode {
			t.Errorf("grant/code = %q/%q", r.Form.Get("grant_type"), r.Form.Get("code"))
		}
		if r.Form.Get("redirect_uri") != expectedRedirect {
			t.Errorf("redirect_uri = %q, want %q", r.Form.Get("redirect_uri"), expectedRedirect)
		}
		verifier := r.Form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		if got := base64.RawURLEncoding.EncodeToString(sum[:]); got != expectedChallenge {
			t.Errorf("PKCE challenge mismatch: got %q, want %q", got, expectedChallenge)
		}
		_, payload := verifyDPoPJWT(t, r.Header.Get("DPoP"), tokenSrvURL)
		codeHash := sha256.Sum256([]byte(authCode))
		wantJTI := base64.RawURLEncoding.EncodeToString(codeHash[:])
		if payload["jti"] != wantJTI {
			t.Errorf("code-exchange DPoP jti = %v, want SHA256(code) %q", payload["jti"], wantJTI)
		}
		w.Header().Set("Content-Type", "application/json")
		mustEncodeJSON(t, w, map[string]any{
			"access_token":  "acc-1",
			"refresh_token": "ref-1",
			"expires_in":    3600,
			"scope":         GoogleUltraScopes,
			"id_token": makeTestIDToken(t, map[string]any{
				"iss":   "https://accounts.google.com",
				"aud":   clientID,
				"nonce": expectedNonce,
				"exp":   time.Now().Add(time.Hour).Unix(),
				"email": "ultra@gmail.com",
			}),
		})
	}))
	defer tokenSrv.Close()
	tokenSrvURL = tokenSrv.URL

	store := newMemOAuthStore()
	client := GoogleUltraClient{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		TokenURL:     tokenSrv.URL,
	}
	sess, err := StartGoogleUltraLogin(t.Context(), client, store)
	if err != nil {
		t.Fatalf("StartGoogleUltraLogin: %v", err)
	}
	defer mustCloseSession(t, sess)

	au := mustParseURL(t, sess.AuthURL())
	q := au.Query()
	expectedChallenge = q.Get("code_challenge")
	expectedNonce = q.Get("nonce")
	expectedRedirect = q.Get("redirect_uri")
	if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != clientID {
		t.Fatalf("AuthURL params unexpected: %v", q)
	}
	if !strings.Contains(q.Get("scope"), GoogleUltraQuotaScope) {
		t.Fatalf("scope missing peruserquota: %q", q.Get("scope"))
	}
	if !strings.HasPrefix(expectedRedirect, "http://127.0.0.1:") || !strings.HasSuffix(expectedRedirect, GoogleUltraCallbackPath) {
		t.Fatalf("redirect_uri not loopback: %q", expectedRedirect)
	}

	cbURL := expectedRedirect + "?code=" + authCode + "&state=" + url.QueryEscape(q.Get("state"))
	resp, err := http.Get(cbURL)
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	mustCloseBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d, want 200", resp.StatusCode)
	}

	cred, err := sess.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if cred.Access != "acc-1" || cred.Refresh != "ref-1" || cred.Email != "ultra@gmail.com" {
		t.Errorf("cred = %+v", cred)
	}
	stored := mustLoadParsedCred(t, store)
	if stored.Email != "ultra@gmail.com" {
		t.Fatalf("stored cred = %+v", stored)
	}
}

func TestGoogleUltraOAuth_DuplicateCallbackSingleExchange(t *testing.T) {
	const (
		clientID     = "dup-cid"
		clientSecret = "dup-csec"
	)
	var hits atomic.Int32
	var curNonce string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(30 * time.Millisecond)
		mustEncodeJSON(t, w, map[string]any{
			"access_token":  "acc-once",
			"refresh_token": "ref-once",
			"expires_in":    3600,
			"scope":         GoogleUltraScopes,
			"id_token": makeTestIDToken(t, map[string]any{
				"iss":   "https://accounts.google.com",
				"aud":   clientID,
				"nonce": curNonce,
				"exp":   time.Now().Add(time.Hour).Unix(),
				"email": "once@gmail.com",
			}),
		})
	}))
	defer tokenSrv.Close()

	store := newMemOAuthStore()
	sess, err := StartGoogleUltraLogin(t.Context(), GoogleUltraClient{ClientID: clientID, ClientSecret: clientSecret, TokenURL: tokenSrv.URL}, store)
	if err != nil {
		t.Fatal(err)
	}
	defer mustCloseSession(t, sess)

	au := mustParseURL(t, sess.AuthURL())
	curNonce = au.Query().Get("nonce")
	cb := sess.RedirectURI() + "?code=single-use&state=" + url.QueryEscape(au.Query().Get("state"))

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, gerr := http.Get(cb)
			if gerr != nil {
				t.Errorf("GET callback: %v", gerr)
				return
			}
			mustCloseBody(t, resp)
		}()
	}
	wg.Wait()

	cred, err := sess.Wait(t.Context())
	if err != nil || cred.Access != "acc-once" {
		t.Fatalf("Wait = %+v, err=%v", cred, err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("token endpoint hits = %d, want exact 1 on concurrent duplicate callbacks", got)
	}
}

func TestGoogleUltraOAuth_CallbackSecurity(t *testing.T) {
	const (
		clientID     = "cid"
		clientSecret = "csec"
	)

	t.Run("wrong-state-rejected-and-store-empty", func(t *testing.T) {
		store := newMemOAuthStore()
		sess, err := StartGoogleUltraLogin(t.Context(), GoogleUltraClient{ClientID: clientID, ClientSecret: clientSecret}, store)
		if err != nil {
			t.Fatal(err)
		}
		defer mustCloseSession(t, sess)
		resp, err := http.Get(sess.RedirectURI() + "?code=abc&state=wrong-state")
		if err != nil {
			t.Fatal(err)
		}
		mustCloseBody(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
		if _, err := store.Load("google-ai-ultra"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("store should be empty after wrong-state callback, got err=%v", err)
		}
	})

	t.Run("access-denied", func(t *testing.T) {
		store := newMemOAuthStore()
		sess, err := StartGoogleUltraLogin(t.Context(), GoogleUltraClient{ClientID: clientID, ClientSecret: clientSecret}, store)
		if err != nil {
			t.Fatal(err)
		}
		defer mustCloseSession(t, sess)
		au := mustParseURL(t, sess.AuthURL())
		resp, err := http.Get(sess.RedirectURI() + "?error=access_denied&state=" + url.QueryEscape(au.Query().Get("state")))
		if err != nil {
			t.Fatal(err)
		}
		mustCloseBody(t, resp)
		_, err = sess.Wait(t.Context())
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "canceled") {
			t.Fatalf("err = %v, want canceled", err)
		}
	})

	t.Run("bad-scope-and-id-token-cases", func(t *testing.T) {
		cases := []struct {
			name     string
			scope    string
			idClaims func(nonce string) map[string]any
			noIDTok  bool
			wantSub  string
		}{
			{"missing-quota-scope", "openid email profile", func(n string) map[string]any {
				return map[string]any{"iss": "https://accounts.google.com", "aud": clientID, "nonce": n, "exp": time.Now().Add(time.Hour).Unix()}
			}, false, "did not grant access"},
			{"missing-id-token", GoogleUltraScopes, nil, true, "no ID token"},
			{"bad-iss", GoogleUltraScopes, func(n string) map[string]any {
				return map[string]any{"iss": "https://evil.example", "aud": clientID, "nonce": n, "exp": time.Now().Add(time.Hour).Unix()}
			}, false, "failed validation"},
			{"bad-aud", GoogleUltraScopes, func(n string) map[string]any {
				return map[string]any{"iss": "https://accounts.google.com", "aud": "other-client", "nonce": n, "exp": time.Now().Add(time.Hour).Unix()}
			}, false, "failed validation"},
			{"bad-nonce", GoogleUltraScopes, func(n string) map[string]any {
				return map[string]any{"iss": "https://accounts.google.com", "aud": clientID, "nonce": "wrong", "exp": time.Now().Add(time.Hour).Unix()}
			}, false, "failed validation"},
			{"expired-exp", GoogleUltraScopes, func(n string) map[string]any {
				return map[string]any{"iss": "https://accounts.google.com", "aud": clientID, "nonce": n, "exp": time.Now().Add(-5 * time.Minute).Unix()}
			}, false, "failed validation"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var curNonce string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					resp := map[string]any{
						"access_token":  "a",
						"refresh_token": "r",
						"expires_in":    3600,
						"scope":         tc.scope,
					}
					if !tc.noIDTok {
						resp["id_token"] = makeTestIDToken(t, tc.idClaims(curNonce))
					}
					mustEncodeJSON(t, w, resp)
				}))
				defer srv.Close()
				store := newMemOAuthStore()
				sess, err := StartGoogleUltraLogin(t.Context(), GoogleUltraClient{ClientID: clientID, ClientSecret: clientSecret, TokenURL: srv.URL}, store)
				if err != nil {
					t.Fatal(err)
				}
				defer mustCloseSession(t, sess)
				au := mustParseURL(t, sess.AuthURL())
				curNonce = au.Query().Get("nonce")
				_, err = sess.CompleteFromURL(t.Context(), sess.RedirectURI()+"?code=c1&state="+url.QueryEscape(au.Query().Get("state")))
				if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantSub)
				}
			})
		}
	})

	t.Run("corrupted-credential-reauth", func(t *testing.T) {
		for _, raw := range []string{`not-json`, `{"access":"a","refresh":"r"}`, `{"access":"a","refresh":"r","dpop_jwk":{"kty":"EC","crv":"P-256","x":"bad","y":"bad","d":"bad"}}`} {
			if _, err := ParseGoogleUltraCredential([]byte(raw)); !errors.Is(err, ErrOAuthReauth) {
				t.Errorf("ParseGoogleUltraCredential(%s) = %v, want ErrOAuthReauth", raw, err)
			}
		}
	})
}

func TestGoogleUltraOAuth_ManualURLFallback(t *testing.T) {
	const (
		clientID     = "cid"
		clientSecret = "csec"
	)
	var curNonce string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mustEncodeJSON(t, w, map[string]any{
			"access_token":  "acc-manual",
			"refresh_token": "ref-manual",
			"expires_in":    3600,
			"scope":         GoogleUltraScopes,
			"id_token": makeTestIDToken(t, map[string]any{
				"iss":   "accounts.google.com",
				"aud":   clientID,
				"nonce": curNonce,
				"exp":   time.Now().Add(time.Hour).Unix(),
				"email": "ssh@gmail.com",
			}),
		})
	}))
	defer srv.Close()

	store := newMemOAuthStore()
	sess, err := StartGoogleUltraLogin(t.Context(), GoogleUltraClient{ClientID: clientID, ClientSecret: clientSecret, TokenURL: srv.URL}, store)
	if err != nil {
		t.Fatal(err)
	}
	defer mustCloseSession(t, sess)
	au := mustParseURL(t, sess.AuthURL())
	curNonce = au.Query().Get("nonce")

	if _, err := sess.CompleteFromURL(t.Context(), sess.RedirectURI()+"?code=c&state=bad"); err == nil {
		t.Fatal("wrong state should fail")
	}
	cred, err := sess.CompleteFromURL(t.Context(), sess.RedirectURI()+"?code=manual-code&state="+url.QueryEscape(au.Query().Get("state")))
	if err != nil {
		t.Fatalf("CompleteFromURL: %v", err)
	}
	if cred.Access != "acc-manual" || cred.Email != "ssh@gmail.com" {
		t.Errorf("cred = %+v", cred)
	}
}

func TestGoogleUltraOAuth_UnconfiguredFailsClosed(t *testing.T) {
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_ID", "")
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET", "")
	if _, err := ResolveGoogleUltraClient(); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("empty env: err = %v, want ErrOAuthNotConfigured", err)
	}
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_ID", "only-id")
	if _, err := ResolveGoogleUltraClient(); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("missing secret: err = %v, want ErrOAuthNotConfigured", err)
	}
	if _, err := StartGoogleUltraLogin(t.Context(), GoogleUltraClient{}, newMemOAuthStore()); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("StartGoogleUltraLogin unconfigured: err = %v, want ErrOAuthNotConfigured", err)
	}
	if err := PreflightOAuth(GoogleUltraClient{}, newMemOAuthStore(), "google-ai-ultra"); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("PreflightOAuth unconfigured: err = %v, want ErrOAuthNotConfigured", err)
	}
	t.Setenv("MAGPIE_GOOGLE_ULTRA_CLIENT_SECRET", "both-set")
	if err := PreflightOAuth(GoogleUltraClient{}, newMemOAuthStore(), "google-ai-ultra"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("PreflightOAuth empty store: err = %v, want ErrNotSignedIn", err)
	}
}

func seedCred(t *testing.T, store *memOAuthStore, expiresAt int64, nonce string) GoogleUltraCredential {
	t.Helper()
	_, jwk, err := generateDPoPKey()
	if err != nil {
		t.Fatal(err)
	}
	cred := GoogleUltraCredential{
		Type:      "oauth",
		Access:    "old-access",
		Refresh:   "old-refresh",
		ExpiresAt: expiresAt,
		DPoPJWK:   jwk,
		DPoPNonce: nonce,
		Email:     "u@gmail.com",
	}
	raw := mustMarshalJSON(t, cred)
	if err := store.Save("google-ai-ultra", raw); err != nil {
		t.Fatal(err)
	}
	return cred
}

func TestGoogleUltraTokens_AutoRefresh(t *testing.T) {
	baseNow := time.Unix(1_800_000_000, 0)
	var hits atomic.Int32
	var rotateRefresh bool
	var omitExpiresIn bool

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "old-refresh" {
			t.Errorf("refresh form = %v", r.Form)
		}
		verifyDPoPJWT(t, r.Header.Get("DPoP"), srvURL)
		resp := map[string]any{"access_token": "new-access"}
		if !omitExpiresIn {
			resp["expires_in"] = 1800
		}
		if rotateRefresh {
			resp["refresh_token"] = "rotated-refresh"
		}
		mustEncodeJSON(t, w, resp)
	}))
	defer srv.Close()
	srvURL = srv.URL

	store := newMemOAuthStore()
	seedCred(t, store, baseNow.Add(10*time.Minute).Unix(), "")
	ts := NewGoogleUltraTokenSource(GoogleUltraClient{ClientID: "cid", ClientSecret: "csec", TokenURL: srv.URL}, store)
	ts.now = func() time.Time { return baseNow }

	// Fresh token (>5m left): 0 HTTP hits.
	tok, err := ts.Token(t.Context())
	if err != nil || tok != "old-access" || hits.Load() != 0 {
		t.Fatalf("fresh: tok=%q err=%v hits=%d", tok, err, hits.Load())
	}

	// Expiring within 5m, omitted expires_in → defaults to 3599, preserves refresh_token.
	seedCred(t, store, baseNow.Add(4*time.Minute).Unix(), "")
	omitExpiresIn = true
	rotateRefresh = false
	tok, err = ts.Token(t.Context())
	if err != nil || tok != "new-access" || hits.Load() != 1 {
		t.Fatalf("expiring: tok=%q err=%v hits=%d", tok, err, hits.Load())
	}
	got := mustLoadParsedCred(t, store)
	if got.ExpiresAt != baseNow.Unix()+3599 {
		t.Errorf("default expires_in: got ExpiresAt=%d, want %d", got.ExpiresAt, baseNow.Unix()+3599)
	}
	if got.Refresh != "old-refresh" {
		t.Errorf("refresh should be preserved when absent in response, got %q", got.Refresh)
	}

	// Rotated refresh_token overwrites stored refresh.
	seedCred(t, store, baseNow.Add(1*time.Minute).Unix(), "")
	omitExpiresIn = false
	rotateRefresh = true
	if _, err := ts.Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	got = mustLoadParsedCred(t, store)
	if got.Refresh != "rotated-refresh" {
		t.Errorf("rotated refresh = %q, want rotated-refresh", got.Refresh)
	}
}

func TestGoogleUltraTokens_DPoPNonceAndClockSkew(t *testing.T) {
	baseNow := time.Unix(1_800_000_000, 0)
	serverClock := baseNow.Add(120 * time.Second).UTC()
	var step atomic.Int32
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := step.Add(1)
		_, payload := verifyDPoPJWT(t, r.Header.Get("DPoP"), srvURL)
		switch n {
		case 1:
			w.Header().Set("DPoP-Nonce", "nonce-1")
			w.WriteHeader(http.StatusBadRequest)
			mustEncodeJSON(t, w, map[string]string{"error": "use_dpop_nonce"})
		case 2:
			if payload["nonce"] != "nonce-1" {
				t.Errorf("attempt 2 nonce = %v, want nonce-1", payload["nonce"])
			}
			w.Header().Set("Date", serverClock.Format(http.TimeFormat))
			w.WriteHeader(http.StatusBadRequest)
			mustEncodeJSON(t, w, map[string]string{"error": "invalid_dpop_proof"})
		case 3:
			if payload["nonce"] != "nonce-1" {
				t.Errorf("attempt 3 nonce = %v, want nonce-1", payload["nonce"])
			}
			if int64(payload["iat"].(float64)) != serverClock.Unix() {
				t.Errorf("attempt 3 iat = %v, want serverClock %d", payload["iat"], serverClock.Unix())
			}
			w.Header().Set("DPoP-Nonce", "nonce-2")
			mustEncodeJSON(t, w, map[string]any{"access_token": "acc-after-retries", "expires_in": 3600})
		default:
			t.Errorf("unexpected attempt %d", n)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	store := newMemOAuthStore()
	seedCred(t, store, baseNow.Add(time.Minute).Unix(), "")
	ts := NewGoogleUltraTokenSource(GoogleUltraClient{ClientID: "cid", ClientSecret: "csec", TokenURL: srv.URL}, store)
	ts.now = func() time.Time { return baseNow }

	tok, err := ts.Token(t.Context())
	if err != nil || tok != "acc-after-retries" {
		t.Fatalf("tok=%q err=%v", tok, err)
	}
	if step.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", step.Load())
	}
	got := mustLoadParsedCred(t, store)
	if got.DPoPNonce != "nonce-2" {
		t.Errorf("persisted dpop_nonce = %q, want nonce-2", got.DPoPNonce)
	}
}

func TestGoogleUltraTokens_ConcurrentRefreshRace(t *testing.T) {
	baseNow := time.Unix(1_800_000_000, 0)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(25 * time.Millisecond)
		mustEncodeJSON(t, w, map[string]any{"access_token": "shared-fresh", "expires_in": 3600})
	}))
	defer srv.Close()

	store := newMemOAuthStore()
	seedCred(t, store, baseNow.Add(time.Minute).Unix(), "")
	ts := NewGoogleUltraTokenSource(GoogleUltraClient{ClientID: "cid", ClientSecret: "csec", TokenURL: srv.URL}, store)
	ts.now = func() time.Time { return baseNow }

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := ts.Token(t.Context())
			if err != nil {
				errs <- err
				return
			}
			if tok != "shared-fresh" {
				errs <- fmt.Errorf("got %q, want shared-fresh", tok)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("refresh HTTP hits = %d, want exact 1 across %d concurrent workers", got, workers)
	}
}

func TestGoogleUltraTokens_TerminalRevocation(t *testing.T) {
	const secretCanary = "super-secret-client-val"
	const refreshCanary = "super-secret-refresh-val"

	for _, errCode := range []string{"invalid_grant", "unauthorized_client", "server_error"} {
		t.Run(errCode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				mustEncodeJSON(t, w, map[string]string{
					"error":             errCode,
					"error_description": "token rejected",
				})
			}))
			defer srv.Close()
			store := newMemOAuthStore()
			cred := seedCred(t, store, time.Now().Add(-time.Hour).Unix(), "")
			cred.Refresh = refreshCanary
			raw := mustMarshalJSON(t, cred)
			if err := store.Save("google-ai-ultra", raw); err != nil {
				t.Fatal(err)
			}

			ts := NewGoogleUltraTokenSource(GoogleUltraClient{ClientID: "cid", ClientSecret: secretCanary, TokenURL: srv.URL}, store)
			_, err := ts.Token(t.Context())
			if err == nil {
				t.Fatal("expected error")
			}
			if errCode == "invalid_grant" || errCode == "unauthorized_client" {
				if !errors.Is(err, ErrOAuthReauth) {
					t.Errorf("err = %v, want ErrOAuthReauth", err)
				}
			}
			if strings.Contains(err.Error(), secretCanary) || strings.Contains(err.Error(), refreshCanary) {
				t.Errorf("error leaked secret: %v", err)
			}
		})
	}
}
