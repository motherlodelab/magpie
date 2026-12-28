package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Saved credential profiles (Phase Z.5): a name → static
// cookies/headers map. Profiles are NOT sessions — nothing captures,
// refreshes, or logs in; they cover any site whose login reduces to a
// static session header.

var profileNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)

// Profile is one saved credential set.
type Profile struct {
	Cookies string   `json:"cookies,omitempty"`
	Headers []string `json:"headers,omitempty"`
}

var (
	profilesPathMu sync.RWMutex
	profilesPathFn = defaultProfilesPath
)

func defaultProfilesPath() string {
	return filepath.Join(DefaultConfigDir(), "profiles.json")
}

// ProfilesPath returns the path to the saved credential profiles file
// (`DefaultConfigDir()/profiles.json`, i.e. `~/.config/magpie/profiles.json`
// including `%USERPROFILE%\.config\magpie\profiles.json` on Windows to
// preserve existing CLI user paths).
func ProfilesPath() string {
	profilesPathMu.RLock()
	fn := profilesPathFn
	profilesPathMu.RUnlock()
	return fn()
}

// SetProfilesPathForTest overrides the profiles store path for tests and
// returns a restore function (intended for t.Cleanup). Passing nil
// restores the default path.
func SetProfilesPathForTest(fn func() string) func() {
	if fn == nil {
		fn = defaultProfilesPath
	}
	profilesPathMu.Lock()
	prev := profilesPathFn
	profilesPathFn = fn
	profilesPathMu.Unlock()
	return func() {
		profilesPathMu.Lock()
		profilesPathFn = prev
		profilesPathMu.Unlock()
	}
}

// ValidProfileName reports whether name matches the profile name pattern
// (`^[a-zA-Z0-9_-]{1,32}$`).
func ValidProfileName(name string) bool {
	return profileNameRe.MatchString(name)
}

// LoadProfiles reads ProfilesPath(); a missing file returns an empty map.
func LoadProfiles() (map[string]Profile, error) {
	path := ProfilesPath()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]Profile{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read profiles: %w", err)
	}
	m := map[string]Profile{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("profiles: parse %s: %w", path, err)
	}
	if m == nil {
		m = map[string]Profile{}
	}
	return m, nil
}

// SaveProfiles atomically persists m to ProfilesPath() (0700 dir, 0600 on
// create; existing file permissions are preserved and never widened).
func SaveProfiles(m map[string]Profile) error {
	if m == nil {
		m = map[string]Profile{}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	path := ProfilesPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("profiles: mkdir: %w", err)
	}
	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("profiles: write: %w", err)
	}
	return nil
}

// MaskSecret renders "first4…last4" in runes; ≤8 runes collapse to "…".
func MaskSecret(s string) string {
	r := []rune(s)
	if len(r) <= 8 {
		return "…"
	}
	return string(r[:4]) + "…" + string(r[len(r)-4:])
}

// MaskHeader masks the value portion of a "Name: value" header line.
func MaskHeader(h string) string {
	name, val, ok := strings.Cut(h, ":")
	if !ok {
		return MaskSecret(h)
	}
	return name + ": " + MaskSecret(strings.TrimSpace(val))
}

// ResolveProfile merges a named profile into explicit cookies/headers —
// explicit values win field-by-field. An unknown profile error lists
// known names in deterministic sorted order.
func ResolveProfile(name, cookies string, headers []string) (string, []string, error) {
	if name == "" {
		return cookies, headers, nil
	}
	if !ValidProfileName(name) {
		return "", nil, fmt.Errorf("profile name %q must match %s", name, profileNameRe)
	}
	profiles, err := LoadProfiles()
	if err != nil {
		return "", nil, err
	}
	p, ok := profiles[name]
	if !ok {
		names := make([]string, 0, len(profiles))
		for n := range profiles {
			names = append(names, n)
		}
		slices.Sort(names)
		return "", nil, fmt.Errorf("unknown profile %q (known: %s)", name, strings.Join(names, ", "))
	}
	if cookies == "" {
		cookies = p.Cookies
	}
	if len(headers) == 0 {
		headers = p.Headers
	}
	return cookies, headers, nil
}
