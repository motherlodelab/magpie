package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/config"
)

func withProfilesFile(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(config.SetProfilesPathForTest(func() string { return path }))
}

func TestLoadProfiles_MissingIsEmpty(t *testing.T) {
	p := filepath.Join(t.TempDir(), "does-not-exist", "profiles.json")
	withProfilesFile(t, p)

	if got := config.ProfilesPath(); got != p {
		t.Fatalf("ProfilesPath() = %q, want %q", got, p)
	}
	m, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles(missing): %v", err)
	}
	if len(m) != 0 {
		t.Errorf("LoadProfiles(missing) = %#v, want empty map", m)
	}
}

func TestSaveProfiles_Perms0600NeverWidens(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg")
	p := filepath.Join(dir, "profiles.json")
	withProfilesFile(t, p)

	want := map[string]config.Profile{
		"work": {Cookies: "sid=secretvalue123", Headers: []string{"X-Api: token987654321"}},
	}
	if err := config.SaveProfiles(want); err != nil {
		t.Fatalf("SaveProfiles(create): %v", err)
	}
	got, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	if got["work"].Cookies != want["work"].Cookies || !slices.Equal(got["work"].Headers, want["work"].Headers) {
		t.Fatalf("round-trip mismatch: got %#v, want %#v", got, want)
	}

	if runtime.GOOS == "windows" {
		return
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Errorf("dir perm = %04o, want 0700", perm)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("new file perm = %04o, want 0600", perm)
	}

	// Re-saving preserves existing permissions: 0600 and 0400 are never widened,
	// and an operator-chosen 0644 is preserved as-is.
	for _, mode := range []os.FileMode{0o600, 0o400, 0o644} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatalf("chmod %04o: %v", mode, err)
		}
		if err := config.SaveProfiles(want); err != nil {
			t.Fatalf("SaveProfiles(existing %04o): %v", mode, err)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if gotPerm := fi.Mode().Perm(); gotPerm != mode {
			t.Errorf("after SaveProfiles on %04o file: perm = %04o, want %04o", mode, gotPerm, mode)
		}
	}
}

func TestMaskSecret_MaskHeader(t *testing.T) {
	t.Parallel()
	secretCases := []struct {
		in, want string
	}{
		{"abcdefghijkl", "abcd…ijkl"},
		{"123456789", "1234…6789"},
		{"12345678", "…"},
		{"short", "…"},
		{"", "…"},
		{"αβγδεζηθικλμ", "αβγδ…ικλμ"},
	}
	for _, tc := range secretCases {
		if got := config.MaskSecret(tc.in); got != tc.want {
			t.Errorf("MaskSecret(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	headerCases := []struct {
		in, want string
	}{
		{"Cookie: abcdefghijkl", "Cookie: abcd…ijkl"},
		{"Cookie: session=abcdefghijkl", "Cookie: sess…ijkl"},
		{"Authorization: Bearer supersecrettoken", "Authorization: Bear…oken"},
		{"X-Key: tiny", "X-Key: …"},
		{"noseparator123", "nose…r123"},
	}
	for _, tc := range headerCases {
		if got := config.MaskHeader(tc.in); got != tc.want {
			t.Errorf("MaskHeader(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestValidProfileName(t *testing.T) {
	t.Parallel()
	for _, good := range []string{"a", "work", "my-profile_1", strings.Repeat("a", 32)} {
		if !config.ValidProfileName(good) {
			t.Errorf("ValidProfileName(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "with space", "bad!", "a/b", "../x", strings.Repeat("x", 33)} {
		if config.ValidProfileName(bad) {
			t.Errorf("ValidProfileName(%q) = true, want false", bad)
		}
	}
}

func TestResolveProfile_ExplicitWinsAndSortedKnown(t *testing.T) {
	p := filepath.Join(t.TempDir(), "profiles.json")
	withProfilesFile(t, p)

	if err := config.SaveProfiles(map[string]config.Profile{
		"zeta":  {Cookies: "z=1"},
		"alpha": {Cookies: "a=1", Headers: []string{"X-From: alpha", "X-Extra: yes"}},
		"mid":   {Cookies: "m=1"},
	}); err != nil {
		t.Fatal(err)
	}

	// Empty name is a pass-through.
	c, h, err := config.ResolveProfile("", "c=0", []string{"X-A: 1"})
	if err != nil || c != "c=0" || !slices.Equal(h, []string{"X-A: 1"}) {
		t.Fatalf("empty name = (%q, %v, %v), want pass-through", c, h, err)
	}

	// Profile fills both when explicit is empty.
	c, h, err = config.ResolveProfile("alpha", "", nil)
	if err != nil {
		t.Fatalf("ResolveProfile(alpha): %v", err)
	}
	if c != "a=1" || !slices.Equal(h, []string{"X-From: alpha", "X-Extra: yes"}) {
		t.Errorf("got (%q, %v), want profile defaults", c, h)
	}

	// Explicit cookies win; profile headers fill.
	c, h, err = config.ResolveProfile("alpha", "explicit=1", nil)
	if err != nil {
		t.Fatalf("ResolveProfile(explicit cookies): %v", err)
	}
	if c != "explicit=1" || !slices.Equal(h, []string{"X-From: alpha", "X-Extra: yes"}) {
		t.Errorf("got (%q, %v), want explicit cookies + profile headers", c, h)
	}

	// Explicit headers win; profile cookies fill.
	c, h, err = config.ResolveProfile("alpha", "", []string{"X-From: flag"})
	if err != nil {
		t.Fatalf("ResolveProfile(explicit headers): %v", err)
	}
	if c != "a=1" || !slices.Equal(h, []string{"X-From: flag"}) {
		t.Errorf("got (%q, %v), want profile cookies + explicit headers", c, h)
	}

	// Invalid profile name is rejected.
	if _, _, err := config.ResolveProfile("Bad Name!", "", nil); err == nil {
		t.Error("invalid profile name returned nil error")
	}

	// Unknown profile error lists known names in deterministic sorted order.
	_, _, err = config.ResolveProfile("missing", "", nil)
	if err == nil {
		t.Fatal("unknown profile returned nil error")
	}
	const wantKnown = "known: alpha, mid, zeta"
	if !strings.Contains(err.Error(), wantKnown) {
		t.Errorf("unknown profile err = %q, want substring %q", err.Error(), wantKnown)
	}
}

func TestSaveProfiles_NilAndLoadNullReturnNonNilMap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "profiles.json")
	withProfilesFile(t, p)

	if err := config.SaveProfiles(nil); err != nil {
		t.Fatalf("SaveProfiles(nil): %v", err)
	}
	m, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles after SaveProfiles(nil): %v", err)
	}
	if m == nil {
		t.Fatal("LoadProfiles returned nil map after SaveProfiles(nil)")
	}
	m["ok"] = config.Profile{Cookies: "a=1"}

	// Also guard an existing file containing literal JSON "null".
	if err := os.WriteFile(p, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m2, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles(null): %v", err)
	}
	if m2 == nil {
		t.Fatal("LoadProfiles returned nil map for JSON null")
	}
	m2["ok"] = config.Profile{Cookies: "b=2"}
}
