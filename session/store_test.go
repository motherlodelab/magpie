package session_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/session"
	"github.com/zalando/go-keyring"
)

// TestMain replaces the OS keyring with go-keyring's in-memory mock for the
// entire session test binary so real desktop keyrings are never touched.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

func sampleSession(domain string) session.Session {
	return session.Session{
		Domain: domain,
		Cookies: []session.Cookie{
			{
				Name:     "sid",
				Value:    "SENTINEL_COOKIE_ALPHA_9f3c",
				Domain:   "." + domain,
				Path:     "/",
				HTTPOnly: true,
			},
			{
				Name:   "csrf",
				Value:  "SENTINEL_COOKIE_BETA_7a1e",
				Domain: domain,
				Path:   "/",
			},
		},
		UserAgent:  "Mozilla/5.0 MagpieTest/1.0",
		CapturedAt: time.Now().UTC().Truncate(time.Second),
	}
}

func TestStore_RoundTripKeyringAndFile(t *testing.T) {
	t.Run("keyring primary", func(t *testing.T) {
		keyring.MockInit()
		dir := t.TempDir()
		st, err := session.Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		want := sampleSession("example.com")
		if err := st.Save(want); err != nil {
			t.Fatalf("Save: %v", err)
		}

		got, err := st.Get("example.com")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Domain != want.Domain || got.UserAgent != want.UserAgent || len(got.Cookies) != 2 {
			t.Fatalf("Get mismatch: got=%+v want=%+v", got, want)
		}
		if got.Cookies[0].Value != "SENTINEL_COOKIE_ALPHA_9f3c" || got.Cookies[1].Value != "SENTINEL_COOKIE_BETA_7a1e" {
			t.Fatalf("cookie values did not round-trip")
		}

		metas, err := st.List()
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(metas) != 1 || metas[0].Domain != "example.com" || metas[0].CookieCount != 2 || metas[0].Expired {
			t.Fatalf("List = %+v, want 1 active example.com entry with 2 cookies", metas)
		}

		if err := st.MarkExpired("example.com"); err != nil {
			t.Fatalf("MarkExpired: %v", err)
		}
		metas, err = st.List()
		if err != nil {
			t.Fatalf("List after MarkExpired: %v", err)
		}
		if len(metas) != 1 || !metas[0].Expired {
			t.Fatalf("List after MarkExpired = %+v, want Expired=true", metas)
		}

		if err := st.Delete("example.com"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, err := st.Get("example.com"); !errors.Is(err, session.ErrNoSession) {
			t.Fatalf("Get after Delete: err=%v, want ErrNoSession", err)
		}
		if err := st.Delete("example.com"); !errors.Is(err, session.ErrNoSession) {
			t.Fatalf("second Delete: err=%v, want ErrNoSession", err)
		}
	})

	t.Run("file fallback when keyring unavailable", func(t *testing.T) {
		keyring.MockInitWithError(errors.New("org.freedesktop.secrets not provided"))
		t.Cleanup(keyring.MockInit)

		dir := t.TempDir()
		st, err := session.Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		want := sampleSession("fallback.example")
		if err := st.Save(want); err != nil {
			t.Fatalf("Save: %v", err)
		}

		// Re-open fresh store on same dir to prove persistence on disk.
		st2, err := session.Open(dir)
		if err != nil {
			t.Fatalf("Open(2): %v", err)
		}
		got, err := st2.Get("fallback.example")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Domain != want.Domain || len(got.Cookies) != 2 || got.Cookies[0].Value != want.Cookies[0].Value {
			t.Fatalf("reopened session mismatch: got=%+v", got)
		}
		if err := st2.MarkExpired("fallback.example"); err != nil {
			t.Fatalf("MarkExpired: %v", err)
		}
		metas, err := st2.List()
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(metas) != 1 || !metas[0].Expired {
			t.Fatalf("List = %+v, want expired", metas)
		}
		if err := st2.Delete("fallback.example"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, err := st2.Get("fallback.example"); !errors.Is(err, session.ErrNoSession) {
			t.Fatalf("Get after Delete = %v, want ErrNoSession", err)
		}
	})
}

func TestStore_DesktopBlobCompat(t *testing.T) {
	// Seal a fixture built with Desktop's exact JSON tags (sessions_store.go)
	// and envelope shape into sessions.json, then verify session.Open decodes it.
	keyring.MockInitWithError(errors.New("keyring disabled for file compat test"))
	t.Cleanup(keyring.MockInit)

	mid, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		t.Skipf("no /etc/machine-id on this host: %v", err)
	}

	type desktopCookie struct {
		Name     string    `json:"name"`
		Value    string    `json:"value"`
		Domain   string    `json:"domain"`
		Path     string    `json:"path"`
		Expires  time.Time `json:"expires"`
		HTTPOnly bool      `json:"httpOnly"`
	}
	type desktopSession struct {
		Domain     string          `json:"domain"`
		Cookies    []desktopCookie `json:"cookies"`
		UserAgent  string          `json:"userAgent"`
		CapturedAt time.Time       `json:"capturedAt"`
		LastUsedAt time.Time       `json:"lastUsedAt"`
		ExpiredAt  time.Time       `json:"expiredAt,omitempty"`
	}

	captured := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	lastUsed := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	exp := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	ds := desktopSession{
		Domain: "compat.example",
		Cookies: []desktopCookie{
			{
				Name:     "auth",
				Value:    "desktop-sealed-token-xyz",
				Domain:   ".compat.example",
				Path:     "/",
				Expires:  exp,
				HTTPOnly: true,
			},
		},
		UserAgent:  "Desktop-UA/1.0",
		CapturedAt: captured,
		LastUsedAt: lastUsed,
	}
	plain, err := json.Marshal(ds)
	if err != nil {
		t.Fatal(err)
	}

	h := sha256.New()
	h.Write(mid)
	h.Write([]byte("magpie-sessions-v1"))
	block, err := aes.NewCipher(h.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	blob := base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, plain, nil))

	env := struct {
		Version  int               `json:"version"`
		Sessions map[string]string `json:"sessions"`
	}{
		Version:  1,
		Sessions: map[string]string{"compat.example": blob},
	}
	rawEnv, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sessions.json"), rawEnv, 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := session.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := st.Get("compat.example")
	if err != nil {
		t.Fatalf("Get desktop blob: %v", err)
	}
	if got.Domain != "compat.example" || got.UserAgent != "Desktop-UA/1.0" ||
		!got.CapturedAt.Equal(captured) || !got.LastUsedAt.Equal(lastUsed) ||
		len(got.Cookies) != 1 || got.Cookies[0].Name != "auth" ||
		got.Cookies[0].Value != "desktop-sealed-token-xyz" ||
		got.Cookies[0].Domain != ".compat.example" || !got.Cookies[0].HTTPOnly ||
		!got.Cookies[0].Expires.Equal(exp) {
		t.Fatalf("decoded desktop blob mismatch: %+v", got)
	}
}

func TestStore_BlobNeverPlaintext(t *testing.T) {
	keyring.MockInitWithError(errors.New("force file store"))
	t.Cleanup(keyring.MockInit)

	dir := t.TempDir()
	st, err := session.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const (
		sentinelA = "SENTINEL_COOKIE_ALPHA_9f3c"
		sentinelB = "SENTINEL_COOKIE_BETA_7a1e"
	)
	if err := st.Save(sampleSession("secret.example")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Vacuity guard: in-memory Get has BOTH sentinel cookie values.
	got, err := st.Get("secret.example")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Cookies) != 2 || got.Cookies[0].Value != sentinelA || got.Cookies[1].Value != sentinelB {
		t.Fatalf("vacuity guard failed: in-memory session does not hold both sentinels")
	}

	// Scan sealed file on disk: 0 occurrences of either sentinel.
	raw, err := os.ReadFile(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatalf("ReadFile sessions.json: %v", err)
	}
	for _, s := range []string{sentinelA, sentinelB} {
		if strings.Contains(string(raw), s) {
			t.Errorf("sealed sessions.json contains plaintext sentinel %q", s)
		}
	}

	// §5.7.1 invariant: String() and List() output NEVER contain cookie values.
	for _, s := range []string{sentinelA, sentinelB} {
		if strings.Contains(got.String(), s) {
			t.Errorf("Session.String() leaks sentinel %q: %s", s, got.String())
		}
		for _, c := range got.Cookies {
			if strings.Contains(c.String(), s) {
				t.Errorf("Cookie.String() leaks sentinel %q: %s", s, c.String())
			}
		}
	}
	metas, err := st.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	metaJSON, err := json.Marshal(metas)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{sentinelA, sentinelB} {
		if strings.Contains(string(metaJSON), s) {
			t.Errorf("List() JSON leaks sentinel %q: %s", s, metaJSON)
		}
	}
}

func TestStore_Perms0600NeverWidens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file mode bits are not enforced on Windows")
	}
	keyring.MockInitWithError(errors.New("force file store"))
	t.Cleanup(keyring.MockInit)

	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	st, err := session.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Save(sampleSession("perms.example")); err != nil {
		t.Fatalf("Save(1): %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(1): %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("initial mode = %04o, want 0600", got)
	}

	// Simulate external permission drift (0644) and prove Save tightens back to 0600.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(sampleSession("perms2.example")); err != nil {
		t.Fatalf("Save(2): %v", err)
	}
	fi, err = os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(2): %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode after rewrite = %04o, want 0600 (never widens)", got)
	}
}

func TestStore_MalformedBlob(t *testing.T) {
	keyring.MockInitWithError(errors.New("force file store"))
	t.Cleanup(keyring.MockInit)

	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	st, err := session.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Save(sampleSession("good.example")); err != nil {
		t.Fatalf("Save good: %v", err)
	}
	if err := st.Save(sampleSession("bad.example")); err != nil {
		t.Fatalf("Save bad: %v", err)
	}

	// Corrupt bad.example's sealed blob on disk.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Version  int               `json:"version"`
		Sessions map[string]string `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	blobBytes, err := base64.StdEncoding.DecodeString(env.Sessions["bad.example"])
	if err != nil {
		t.Fatal(err)
	}
	blobBytes[len(blobBytes)-1] ^= 0xFF
	env.Sessions["bad.example"] = base64.StdEncoding.EncodeToString(blobBytes)
	corrupted, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, corrupted, 0o600); err != nil {
		t.Fatal(err)
	}

	// Get on corrupt blob returns a non-ErrNoSession decrypt error.
	if _, err := st.Get("bad.example"); err == nil || errors.Is(err, session.ErrNoSession) {
		t.Fatalf("Get(bad.example) = %v, want decrypt error", err)
	}
	// List skips corrupt entries and keeps healthy ones.
	metas, err := st.List()
	if err != nil {
		t.Fatalf("List with corrupt entry: %v", err)
	}
	if len(metas) != 1 || metas[0].Domain != "good.example" {
		t.Fatalf("List = %+v, want only good.example", metas)
	}

	// Malformed JSON envelope fails loudly without overwriting file bytes.
	brokenDir := t.TempDir()
	brokenPath := filepath.Join(brokenDir, "sessions.json")
	brokenContent := []byte(`{"version":1,"sessions": "not-a-map"}`)
	if err := os.WriteFile(brokenPath, brokenContent, 0o600); err != nil {
		t.Fatal(err)
	}
	stBroken, err := session.Open(brokenDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := stBroken.Save(sampleSession("new.example")); err == nil {
		t.Fatal("Save into malformed sessions.json succeeded, want error")
	}
	after, err := os.ReadFile(brokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(brokenContent) {
		t.Fatalf("refused write modified sessions.json: got %q, want %q", after, brokenContent)
	}
}
