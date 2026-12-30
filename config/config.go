package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/zalando/go-keyring"
	"gopkg.in/yaml.v3"
)

// ErrInvalid marks a rejected configuration key or value (exit 2 at the CLI edge).
var ErrInvalid = errors.New("config: invalid setting")

const keyringService = "magpie"

// Config holds resolved CLI configuration.
// Precedence: flags > env (MAGPIE_) > file > defaults.
type Config struct {
	ExtractProvider string   `yaml:"extract_provider" json:"extract_provider"`
	Model           string   `yaml:"model" json:"model"`
	Render          string   `yaml:"render" json:"render"`
	Format          string   `yaml:"format" json:"format"`
	Out             string   `yaml:"out" json:"out"`
	Schema          string   `yaml:"schema" json:"schema"`
	CacheDB         string   `yaml:"cache_db" json:"cache_db"`
	MaxCost         float64  `yaml:"max_cost" json:"max_cost"`
	NoCache         bool     `yaml:"no_cache" json:"no_cache"`
	ServeTransport  string   `yaml:"serve_transport" json:"serve_transport"`
	ServeAddr       string   `yaml:"serve_addr" json:"serve_addr"`
	ExporterCmd     string   `yaml:"exporter_cmd" json:"exporter_cmd"`
	OllamaHost      string   `yaml:"ollama_host,omitempty" json:"ollama_host,omitempty"`
	WASMTransforms  []string `yaml:"wasm_transforms,omitempty" json:"wasm_transforms,omitempty"`
	EmbedProvider   string   `yaml:"embed_provider,omitempty" json:"embed_provider,omitempty"`
	EmbedModel      string   `yaml:"embed_model,omitempty" json:"embed_model,omitempty"`
	EmbedBaseURL    string   `yaml:"embed_base_url,omitempty" json:"embed_base_url,omitempty"`
	RegistryURL     string   `yaml:"registry_url,omitempty" json:"registry_url,omitempty"`

	// flag-provided API key (never persisted, never logged)
	APIKeyFlag string `yaml:"-" json:"-"`
	// file path actually loaded (for diagnostics)
	filePath string
}

// Defaults per provider.
func DefaultConfig() Config {
	return Config{
		ExtractProvider: "anthropic",
		Render:          "auto",
		Format:          "json",
		CacheDB:         DefaultDBPath(),
		ServeTransport:  "stdio",
		ServeAddr:       "127.0.0.1:8080",
	}
}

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

func DefaultModel(provider string) string {
	switch strings.ToLower(provider) {
	case "openai":
		return "gpt-4o-mini"
	case "ollama":
		return "llama3.1"
	case "openrouter":
		return "openai/gpt-4o-mini" // cheap sane default; any OpenRouter model id works
	case "codex":
		return "gpt-5.2"
	case "opencode-go":
		return "glm-5.3"
	case "opencode-zen":
		return "claude-sonnet-4-6"
	case "gemini":
		return "gemini-3.8-flash"
	case "google-ai-ultra":
		return "gemini-3.5-flash-lite"
	case "deepseek":
		return "deepseek-flash"
	case "zai":
		return "glm-5.4"
	case "kimi":
		return "kimi-k3.1-pro"
	case "zai-coding":
		return "glm-5.4" // every Coding Plan tier serves GLM-5.4, 5.3 and 5.3-Flash
	default:
		return "claude-sonnet-5"
	}
}

// Save applies mutate to the config file at path and writes it back.
// The file round-trips through yaml.Node so the operator's comments and
// unknown keys survive — a GUI writing this shared file must never
// clobber hand-edits. Missing or empty file → node built from
// DefaultConfig(), then mutated; a comments-only file is refused (the
// notes cannot round-trip into a mapping). Any allowlisted field changed
// by mutate is persisted in place with its typed YAML scalar. A mutate
// error (or a parse failure) aborts before any write: the file stays
// byte-identical.
func Save(path string, mutate func(*Config) error) error {
	return save(path, "", mutate)
}

var settableKeys = []string{
	"extract_provider",
	"model",
	"render",
	"format",
	"cache_db",
	"max_cost",
	"no_cache",
	"serve_transport",
	"serve_addr",
	"exporter_cmd",
	"ollama_host",
	"wasm_transforms",
	"embed_provider",
	"embed_model",
	"embed_base_url",
	"registry_url",
}

// SettableKeys returns a copy of the allowlisted config.yaml keys accepted by Set.
func SettableKeys() []string { return slices.Clone(settableKeys) }

// Set validates key and value against the allowlist and typed constraints,
// then persists the change via the comment-preserving YAML writer. Invalid
// keys (including api_key) or values return ErrInvalid without touching path.
func Set(path, key, value string) error {
	var probe Config
	if err := applyKey(&probe, key, value); err != nil {
		return err
	}
	return save(path, key, func(c *Config) error {
		return applyKey(c, key, value)
	})
}

func applyKey(c *Config, key, value string) error {
	switch key {
	case "extract_provider":
		p := strings.ToLower(strings.TrimSpace(value))
		if !isLLM(p) {
			return fmt.Errorf("%w: extract_provider %q must be one of %s", ErrInvalid, value, strings.Join(llmProviders, "|"))
		}
		c.ExtractProvider = p
	case "model":
		c.Model = value
	case "render":
		switch value {
		case "auto", "static", "browser":
			c.Render = value
		default:
			return fmt.Errorf("%w: render %q must be auto|static|browser", ErrInvalid, value)
		}
	case "format":
		switch value {
		case "json", "jsonl", "csv", "sqlite":
			c.Format = value
		default:
			return fmt.Errorf("%w: format %q must be json|jsonl|csv|sqlite", ErrInvalid, value)
		}
	case "cache_db":
		c.CacheDB = value
	case "max_cost":
		v, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return fmt.Errorf("%w: max_cost %q must be a non-negative number", ErrInvalid, value)
		}
		c.MaxCost = v
	case "no_cache":
		v, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("%w: no_cache %q must be true|false", ErrInvalid, value)
		}
		c.NoCache = v
	case "serve_transport":
		switch value {
		case "stdio", "http":
			c.ServeTransport = value
		default:
			return fmt.Errorf("%w: serve_transport %q must be stdio|http", ErrInvalid, value)
		}
	case "serve_addr":
		_, port, err := net.SplitHostPort(value)
		if err != nil {
			return fmt.Errorf("%w: serve_addr %q: %v", ErrInvalid, value, err)
		}
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 0 || p > 65535 {
			return fmt.Errorf("%w: serve_addr %q: port %q must be 0-65535", ErrInvalid, value, port)
		}
		c.ServeAddr = value
	case "exporter_cmd":
		c.ExporterCmd = value
	case "ollama_host":
		v := strings.TrimSpace(value)
		if v != "" {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("%w: ollama_host %q must be an http:// or https:// URL with a host", ErrInvalid, value)
			}
			if u.User != nil {
				return fmt.Errorf("%w: ollama_host must not include userinfo credentials", ErrInvalid)
			}
			if u.RawQuery != "" || u.Fragment != "" {
				return fmt.Errorf("%w: ollama_host %q must not include a query or fragment", ErrInvalid, value)
			}
			switch u.Path {
			case "", "/", "/v1", "/v1/":
			default:
				return fmt.Errorf("%w: ollama_host %q has unexpected path %q (pass host root or /v1 only)", ErrInvalid, value, u.Path)
			}
		}
		c.OllamaHost = v
	case "wasm_transforms":
		if strings.TrimSpace(value) == "" {
			c.WASMTransforms = nil
			return nil
		}
		var paths []string
		for _, part := range strings.Split(value, ",") {
			if p := strings.TrimSpace(part); p != "" {
				paths = append(paths, p)
			}
		}
		c.WASMTransforms = paths
	case "embed_provider":
		p := strings.ToLower(strings.TrimSpace(value))
		switch p {
		case "", "ollama", "openai", "openrouter":
			c.EmbedProvider = p
		default:
			return fmt.Errorf("%w: embed_provider %q must be ollama|openai|openrouter", ErrInvalid, value)
		}
	case "embed_model":
		c.EmbedModel = strings.TrimSpace(value)
	case "embed_base_url":
		v := strings.TrimSpace(value)
		if v != "" {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("%w: embed_base_url %q must be an http:// or https:// URL with a host", ErrInvalid, value)
			}
			if u.User != nil {
				return fmt.Errorf("%w: embed_base_url must not include userinfo credentials", ErrInvalid)
			}
			if u.RawQuery != "" || u.Fragment != "" {
				return fmt.Errorf("%w: embed_base_url %q must not include a query or fragment", ErrInvalid, value)
			}
		}
		c.EmbedBaseURL = v
	case "registry_url":
		v := strings.TrimSpace(value)
		if v != "" {
			u, err := url.Parse(v)
			if err != nil || u.Scheme != "https" || u.Host == "" {
				return fmt.Errorf("%w: registry_url %q must be an https:// URL with a host", ErrInvalid, value)
			}
			if u.User != nil {
				return fmt.Errorf("%w: registry_url must not include userinfo credentials", ErrInvalid)
			}
		}
		c.RegistryURL = v
	case "api_key":
		return fmt.Errorf("%w: api_key cannot be stored in config.yaml; use `magpie config set-key <provider>` or env vars", ErrInvalid)
	default:
		if strings.HasSuffix(key, "_api_key") {
			return fmt.Errorf("%w: %q cannot be stored in config.yaml; use `magpie config set-key <provider>` or env vars", ErrInvalid, key)
		}
		return fmt.Errorf("%w: unknown key %q (allowed: %s)", ErrInvalid, key, strings.Join(settableKeys, ", "))
	}
	return nil
}

func save(path, forceKey string, mutate func(*Config) error) error {
	if mutate == nil {
		mutate = func(*Config) error { return nil }
	}
	doc := &yaml.Node{}
	var existing []byte
	if data, err := os.ReadFile(path); err == nil {
		existing = data
		if err := yaml.Unmarshal(data, doc); err != nil {
			return fmt.Errorf("config: parse %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("config: read %s: %w", path, err)
	}
	if doc.Kind == 0 {
		if len(strings.TrimSpace(string(existing))) > 0 {
			// Comments/whitespace only: the operator's notes are content
			// we cannot round-trip into a mapping — refuse rather than
			// silently replace the file with defaults.
			return fmt.Errorf("config: %s holds no configuration keys (comments only); add the keys by hand", path)
		}
		// Missing or truly empty file → defaults as the base.
		def := DefaultConfig()
		if err := doc.Encode(&def); err != nil {
			return fmt.Errorf("config: encode defaults: %w", err)
		}
	}
	root := doc
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return fmt.Errorf("config: %s: empty document", path)
		}
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("config: %s: top level must be a mapping (got kind %v)", path, root.Kind)
	}
	cfg := Config{}
	if err := root.Decode(&cfg); err != nil {
		return fmt.Errorf("config: decode %s: %w", path, err)
	}
	before := cfg
	before.WASMTransforms = slices.Clone(cfg.WASMTransforms)
	if err := mutate(&cfg); err != nil {
		return fmt.Errorf("config: save %s: %w", path, err)
	}
	syncMappingFields(root, before, cfg, forceKey)
	out, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("config: encode %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { // QA §3: it holds keys; an existing dir keeps its mode
		return fmt.Errorf("config: mkdir %s: %w", filepath.Dir(path), err)
	}
	// QA ST4: atomic; 0600 only applies to fresh files (existing modes are
	// kept) — matches Load's group/world-readable warning threshold.
	if err := writeFileAtomic(path, out); err != nil {
		return fmt.Errorf("config: write %s: %w", path, err)
	}
	return nil
}

func syncMappingFields(root *yaml.Node, before, after Config, forceKey string) {
	if after.ExtractProvider != before.ExtractProvider || forceKey == "extract_provider" {
		setMappingScalar(root, "extract_provider", "!!str", after.ExtractProvider)
	}
	if after.Model != before.Model || forceKey == "model" {
		setMappingScalar(root, "model", "!!str", after.Model)
	}
	if after.Render != before.Render || forceKey == "render" {
		setMappingScalar(root, "render", "!!str", after.Render)
	}
	if after.Format != before.Format || forceKey == "format" {
		setMappingScalar(root, "format", "!!str", after.Format)
	}
	if after.CacheDB != before.CacheDB || forceKey == "cache_db" {
		setMappingScalar(root, "cache_db", "!!str", after.CacheDB)
	}
	if after.MaxCost != before.MaxCost || forceKey == "max_cost" {
		setMappingScalar(root, "max_cost", "", strconv.FormatFloat(after.MaxCost, 'g', -1, 64))
	}
	if after.NoCache != before.NoCache || forceKey == "no_cache" {
		setMappingScalar(root, "no_cache", "!!bool", strconv.FormatBool(after.NoCache))
	}
	if after.ServeTransport != before.ServeTransport || forceKey == "serve_transport" {
		setMappingScalar(root, "serve_transport", "!!str", after.ServeTransport)
	}
	if after.ServeAddr != before.ServeAddr || forceKey == "serve_addr" {
		setMappingScalar(root, "serve_addr", "!!str", after.ServeAddr)
	}
	if after.ExporterCmd != before.ExporterCmd || forceKey == "exporter_cmd" {
		setMappingScalar(root, "exporter_cmd", "!!str", after.ExporterCmd)
	}
	if after.OllamaHost != before.OllamaHost || forceKey == "ollama_host" {
		setMappingScalar(root, "ollama_host", "!!str", after.OllamaHost)
	}
	if !slices.Equal(after.WASMTransforms, before.WASMTransforms) || forceKey == "wasm_transforms" {
		setMappingSequence(root, "wasm_transforms", after.WASMTransforms)
	}
	if after.EmbedProvider != before.EmbedProvider || forceKey == "embed_provider" {
		setMappingScalar(root, "embed_provider", "!!str", after.EmbedProvider)
	}
	if after.EmbedModel != before.EmbedModel || forceKey == "embed_model" {
		setMappingScalar(root, "embed_model", "!!str", after.EmbedModel)
	}
	if after.EmbedBaseURL != before.EmbedBaseURL || forceKey == "embed_base_url" {
		setMappingScalar(root, "embed_base_url", "!!str", after.EmbedBaseURL)
	}
	if after.RegistryURL != before.RegistryURL || forceKey == "registry_url" {
		setMappingScalar(root, "registry_url", "!!str", after.RegistryURL)
	}
}

// writeFileAtomic replaces path via a same-dir temp + rename, so a crash
// leaves the old file or the new one, never half. An existing file keeps
// its mode (new files get 0600), and a symlinked path (a dotfiles setup)
// is written through, not replaced.
// ponytail: a DANGLING symlink can't be resolved (EvalSymlinks fails on
// the missing target), so the rename replaces the link with a regular
// file — os.WriteFile used to create the target. Upgrade: os.Readlink the
// path when Lstat says symlink, if a dotfiles user ever hits it.
func writeFileAtomic(path string, b []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	perm := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() //nolint:errcheck // no-op after the rename
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(perm), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// setMappingScalar sets key to a typed YAML scalar in a mapping node,
// appending the pair when absent. Existing comments on the key and its
// value nodes are kept (only Value/Tag/Kind/Style are touched).
func setMappingScalar(m *yaml.Node, key, tag, val string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			v.Kind, v.Tag, v.Value, v.Style = yaml.ScalarNode, tag, val, 0
			return
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: val})
}

// setMappingSequence sets key to a YAML string sequence in a mapping node,
// preserving existing comments on the key/value nodes when updating in place.
func setMappingSequence(m *yaml.Node, key string, vals []string) {
	items := make([]*yaml.Node, 0, len(vals))
	for _, s := range vals {
		items = append(items, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s})
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			v.Kind, v.Tag, v.Value, v.Style, v.Content = yaml.SequenceNode, "!!seq", "", 0, items
			return
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: items})
}

// Load reads file (if present) then overlays MAGPIE_ env vars.
func Load(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		path = DefaultConfigPath()
	}
	cfg.filePath = path
	if data, err := os.ReadFile(path); err == nil {
		// Warn when the file holds a key but is group/world-readable.
		if fi, serr := os.Stat(path); serr == nil && fi.Mode().Perm()&0o077 != 0 && strings.Contains(string(data), "api_key") {
			fmt.Fprintln(os.Stderr, "warning: config file holds a key and is readable by others; chmod 0600")
		}
		var fileCfg Config
		if err := yaml.Unmarshal(data, &fileCfg); err != nil {
			return cfg, fmt.Errorf("config: parse %s: %w", path, err)
		}
		cfg.overlay(fileCfg)
	} else if !os.IsNotExist(err) {
		return cfg, fmt.Errorf("config: read %s: %w", path, err)
	}
	cfg.overlayEnv()
	if cfg.Model == "" {
		cfg.Model = DefaultModel(cfg.ExtractProvider)
	}
	return cfg, nil
}

// overlay copies non-zero file values over c.
func (c *Config) overlay(o Config) {
	if o.ExtractProvider != "" {
		c.ExtractProvider = o.ExtractProvider
	}
	if o.Model != "" {
		c.Model = o.Model
	}
	if o.Render != "" {
		c.Render = o.Render
	}
	if o.Format != "" {
		c.Format = o.Format
	}
	if o.Out != "" {
		c.Out = o.Out
	}
	if o.Schema != "" {
		c.Schema = o.Schema
	}
	if o.CacheDB != "" {
		c.CacheDB = o.CacheDB
	}
	if o.MaxCost != 0 {
		c.MaxCost = o.MaxCost
	}
	if o.NoCache {
		c.NoCache = o.NoCache
	}
	if o.ServeTransport != "" {
		c.ServeTransport = o.ServeTransport
	}
	if o.ServeAddr != "" {
		c.ServeAddr = o.ServeAddr
	}
	if o.ExporterCmd != "" {
		c.ExporterCmd = o.ExporterCmd
	}
	if o.OllamaHost != "" {
		c.OllamaHost = o.OllamaHost
	}
	if len(o.WASMTransforms) > 0 {
		c.WASMTransforms = slices.Clone(o.WASMTransforms)
	}
	if o.EmbedProvider != "" {
		c.EmbedProvider = o.EmbedProvider
	}
	if o.EmbedModel != "" {
		c.EmbedModel = o.EmbedModel
	}
	if o.EmbedBaseURL != "" {
		c.EmbedBaseURL = o.EmbedBaseURL
	}
	if o.RegistryURL != "" {
		c.RegistryURL = o.RegistryURL
	}
}

func (c *Config) overlayEnv() {
	if v := os.Getenv("MAGPIE_EXTRACT_PROVIDER"); v != "" {
		c.ExtractProvider = v
	}
	if v := os.Getenv("MAGPIE_PROVIDER"); v != "" {
		c.ExtractProvider = v
	}
	if v := os.Getenv("MAGPIE_MODEL"); v != "" {
		c.Model = v
	}
	if v := os.Getenv("MAGPIE_RENDER"); v != "" {
		c.Render = v
	}
	if v := os.Getenv("MAGPIE_FORMAT"); v != "" {
		c.Format = v
	}
	if v := os.Getenv("MAGPIE_OUT"); v != "" {
		c.Out = v
	}
	if v := os.Getenv("MAGPIE_SCHEMA"); v != "" {
		c.Schema = v
	}
	if v := os.Getenv("MAGPIE_CACHE_DB"); v != "" {
		c.CacheDB = v
	}
	if v := os.Getenv("MAGPIE_SERVE_TRANSPORT"); v != "" {
		c.ServeTransport = v
	}
	if v := os.Getenv("MAGPIE_SERVE_ADDR"); v != "" {
		c.ServeAddr = v
	}
	if v := os.Getenv("MAGPIE_EXPORTER_CMD"); v != "" {
		c.ExporterCmd = v
	}
	if v := os.Getenv("MAGPIE_EMBED_PROVIDER"); v != "" {
		c.EmbedProvider = v
	}
	if v := os.Getenv("MAGPIE_EMBED_MODEL"); v != "" {
		c.EmbedModel = v
	}
	if v := os.Getenv("MAGPIE_EMBED_BASE_URL"); v != "" {
		c.EmbedBaseURL = v
	}
	if v := os.Getenv("MAGPIE_REGISTRY_URL"); v != "" {
		c.RegistryURL = v
	}
	if v := os.Getenv("MAGPIE_MAX_COST"); v != "" {
		var f float64
		if _, err := fmt.Sscanf(v, "%g", &f); err != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid MAGPIE_MAX_COST %q\n", v)
		} else {
			c.MaxCost = f
		}
	}
}

// ApplyFlags overlays explicit cobra flag values (only when changed).
func (c *Config) ApplyFlags(f Flags) {
	if f.ProviderChanged {
		c.ExtractProvider = f.Provider
	}
	if f.ModelChanged {
		c.Model = f.Model
	}
	if f.RenderChanged {
		c.Render = f.Render
	}
	if f.FormatChanged {
		c.Format = f.Format
	}
	if f.OutChanged {
		c.Out = f.Out
	}
	if f.SchemaChanged {
		c.Schema = f.Schema
	}
	if f.CacheDBChanged {
		c.CacheDB = f.CacheDB
	}
	if f.MaxCostChanged {
		c.MaxCost = f.MaxCost
	}
	if f.NoCacheChanged {
		c.NoCache = f.NoCache
	}
	if f.APIKeyChanged {
		c.APIKeyFlag = f.APIKey
	}
	if f.ServeTransportChanged {
		c.ServeTransport = f.ServeTransport
	}
	if f.ServeAddrChanged {
		c.ServeAddr = f.ServeAddr
	}
	if f.ExporterCmdChanged {
		c.ExporterCmd = f.ExporterCmd
	}
	if c.Model == "" {
		c.Model = DefaultModel(c.ExtractProvider)
	}
}

// Flags mirrors the CLI surface so config stays cobra-free.
type Flags struct {
	Provider              string
	Model                 string
	Render                string
	Format                string
	Out                   string
	Schema                string
	CacheDB               string
	MaxCost               float64
	NoCache               bool
	APIKey                string
	ServeTransport        string
	ServeAddr             string
	ExporterCmd           string
	ProviderChanged       bool
	ModelChanged          bool
	RenderChanged         bool
	FormatChanged         bool
	OutChanged            bool
	SchemaChanged         bool
	CacheDBChanged        bool
	MaxCostChanged        bool
	NoCacheChanged        bool
	APIKeyChanged         bool
	ServeTransportChanged bool
	ServeAddrChanged      bool
	ExporterCmdChanged    bool
}

// keyEnvName maps a provider id to its env-var middle: opencode-go → OPENCODE_GO.
// Ids are [a-z-] only — a dot ("z.ai") would corrupt the name.
func keyEnvName(provider string) string {
	return strings.ToUpper(strings.ReplaceAll(provider, "-", "_"))
}

// KeyEnvVar is the env var APIKey reads for a provider (or search engine):
// opencode-go → MAGPIE_OPENCODE_GO_API_KEY. The one home for the name —
// every surface that tells a user where to put a key (set-key's fallback
// message, the CLI's exit-7 hint, the desktop Keys card) spells this, so a
// message can never name a variable the lookup does not read.
func KeyEnvVar(provider string) string {
	return "MAGPIE_" + keyEnvName(provider) + "_API_KEY"
}

// llmProviders are the names the generic key tiers (--api-key,
// MAGPIE_API_KEY) may reach — an allowlist, so a new non-LLM slot fails
// closed. config is a leaf and can't import extract: config_test's
// TestLLMProvidersMatchExtract keeps this in step with extract.ProviderNames().
var llmProviders = []string{"anthropic", "openai", "ollama", "openrouter", "codex", "opencode-go", "opencode-zen", "gemini", "google-ai-ultra", "deepseek", "zai", "zai-coding", "kimi"}

// LLMProviders returns a copy of the generic key's allowlist.
func LLMProviders() []string { return slices.Clone(llmProviders) }

func isLLM(provider string) bool { return slices.Contains(llmProviders, strings.ToLower(provider)) }

// APIKey resolves flag (LLM providers) > MAGPIE_<P>_API_KEY > MAGPIE_API_KEY
// (LLM providers) > keyring; no file keys, "" when absent. The generic
// tiers are LLM keys: they never reach a search vendor (QA ST9, S2b N1).
func (c Config) APIKey(provider string) string {
	if c.APIKeyFlag != "" && isLLM(provider) {
		return c.APIKeyFlag
	}
	if v := os.Getenv(KeyEnvVar(provider)); v != "" {
		return v
	}
	if v := os.Getenv("MAGPIE_API_KEY"); v != "" && isLLM(provider) {
		return v
	}
	if k, err := keyring.Get(keyringService, strings.ToLower(provider)); err == nil && k != "" {
		return k
	}
	return ""
}

// SetKey stores provider key in the OS keyring.
func SetKey(provider, key string) error {
	if err := keyring.Set(keyringService, strings.ToLower(provider), key); err != nil {
		return fmt.Errorf("no secret service; export %s instead: %w", KeyEnvVar(provider), err)
	}
	return nil
}

// Redacted returns a copy safe for `config show`.
func (c Config) Redacted() map[string]any {
	key := "***redacted***"
	if c.APIKey(c.ExtractProvider) == "" {
		key = "(not set)"
	}
	return map[string]any{
		"extract_provider": c.ExtractProvider,
		"model":            c.Model,
		"render":           c.Render,
		"format":           c.Format,
		"cache_db":         c.CacheDB,
		"max_cost":         c.MaxCost,
		"no_cache":         c.NoCache,
		"serve_transport":  c.ServeTransport,
		"serve_addr":       c.ServeAddr,
		"exporter_cmd":     c.ExporterCmd,
		"ollama_host":      c.OllamaHost,
		"wasm_transforms":  slices.Clone(c.WASMTransforms),
		"embed_provider":   c.EmbedProvider,
		"embed_model":      c.EmbedModel,
		"embed_base_url":   c.EmbedBaseURL,
		"registry_url":     c.RegistryURL,
		"api_key":          key,
		"config_file":      c.filePath,
	}
}
