package config

import (
	"os"
	"path/filepath"
	"runtime"
)

func DefaultConfigDir() string {
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return filepath.Join(v, "magpie")
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".config", "magpie")
	}
	return "."
}

func DefaultConfigPath() string {
	if appdata := os.Getenv("APPDATA"); appdata != "" {
		return filepath.Join(appdata, "magpie", "config.yaml")
	}
	return filepath.Join(DefaultConfigDir(), "config.yaml")
}

// SchemaDir is the shared schema library: plain .json/.yaml/.yml files
// beside config.yaml, so a schema saved by the desktop app is a
// --schema <name> for the CLI and vice versa. Derived from
// DefaultConfigPath, never DefaultConfigDir — on Windows those differ
// (%APPDATA% vs XDG) and the library must sit where config.yaml does.
func SchemaDir() string {
	return filepath.Join(filepath.Dir(DefaultConfigPath()), "schemas")
}

// PipelinesDir is the shared pipeline/recipe library beside config.yaml.
func PipelinesDir() string {
	return filepath.Join(filepath.Dir(DefaultConfigPath()), "pipelines")
}

// DefaultDBPath is where history, snapshots and records live. An existing
// store under the cache dir keeps working (it is never moved — QA §4: a move
// races the CLI and loses WAL/records on a cross-volume rename); a new
// install gets the OS's data dir, which cache cleaners leave alone.
func DefaultDBPath() string {
	legacy := LegacyDBPath()
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	if d := DataDBPath(); d != "" {
		return d
	}
	return legacy
}

// DataDBPath is where a new install's store goes ("" when the OS data dir
// is unknown). With LegacyDBPath, it lets an embedder tell a user whose
// store still sits in the cache dir where to move it.
func DataDBPath() string {
	if d := dataDir(); d != "" {
		return filepath.Join(d, "magpie", "cache.db")
	}
	return ""
}

// LegacyDBPath is the pre-v0.1.30 location on every OS.
func LegacyDBPath() string {
	if v := os.Getenv("XDG_CACHE_HOME"); v != "" {
		return filepath.Join(v, "magpie", "cache.db")
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".cache", "magpie", "cache.db")
	}
	return filepath.Join(".", "cache.db")
}

// dataDir is the per-user, non-roaming data dir ("" when unknown): a
// multi-GB store must not roam (Windows) or sit where cleaners look.
func dataDir() string {
	switch runtime.GOOS {
	case "darwin":
		if d, err := os.UserConfigDir(); err == nil { // ~/Library/Application Support
			return d
		}
		return ""
	case "windows":
		if v := os.Getenv("LOCALAPPDATA"); v != "" {
			return v
		}
		if d, err := os.UserCacheDir(); err == nil { // %LocalAppData% too
			return d
		}
		return ""
	}
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return v
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".local", "share")
	}
	return ""
}
