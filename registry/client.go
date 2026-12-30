// Package registry fetches, verifies, and searches Magpie's static
// Git-backed community selector-pack and recipe registry (index.json v1).
// Pure Go (CGO_ENABLED=0), stdlib HTTP, fail-closed SHA256 verification.
package registry

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/motherlodelab/magpie/recipe"
	"github.com/motherlodelab/magpie/selector"
)

// DefaultIndexURL is the canonical static community registry index.
const DefaultIndexURL = "https://raw.githubusercontent.com/motherlodelab/magpie-registry/main/index.json"

// Supported schema version and hard download size caps.
const (
	SchemaVersion   = 1
	MaxIndexBytes   = 2 << 20 // 2 MiB
	MaxPackBytes    = selector.MaxPackBytes
	MaxRecipeBytes  = 1 << 20 // 1 MiB
	DefaultCacheTTL = 5 * time.Minute
	defaultTimeout  = 30 * time.Second
	maxRedirects    = 5
)

// Sentinel errors prefixed with "registry: ".
var (
	ErrDigestMismatch = errors.New("registry: sha256 digest mismatch")
	ErrNotFound       = errors.New("registry: entry not found")
	ErrInsecureURL    = errors.New("registry: insecure URL (https required)")
	ErrSizeExceeded   = errors.New("registry: response exceeds size limit")
	ErrInvalidIndex   = errors.New("registry: invalid index")
)

// Index is the v1 static community registry manifest (index.json).
type Index struct {
	SchemaVersion int           `json:"schema_version"`
	GeneratedAt   string        `json:"generated_at"`
	BaseURL       string        `json:"base_url,omitempty"`
	Packs         []PackEntry   `json:"packs"`
	Recipes       []RecipeEntry `json:"recipes"`
}

// PackEntry describes one audited selector pack in index.json.
type PackEntry struct {
	ID               string   `json:"id"`
	Domain           string   `json:"domain"`
	Title            string   `json:"title"`
	Description      string   `json:"description"`
	License          string   `json:"license"`
	Author           string   `json:"author"`
	Tags             []string `json:"tags,omitempty"`
	Path             string   `json:"path"`
	SHA256           string   `json:"sha256"`
	SizeBytes        int64    `json:"size_bytes"`
	EngineVersion    int      `json:"engine_version"`
	MagpieMinVersion string   `json:"magpie_min_version,omitempty"`
	UpdatedAt        string   `json:"updated_at,omitempty"`
}

// RecipeEntry describes one audited recipe/pipeline in index.json.
type RecipeEntry struct {
	ID               string   `json:"id"`
	Slug             string   `json:"slug"`
	Kind             string   `json:"kind"`
	Title            string   `json:"title"`
	Description      string   `json:"description"`
	License          string   `json:"license"`
	Author           string   `json:"author"`
	Tags             []string `json:"tags,omitempty"`
	Path             string   `json:"path"`
	SHA256           string   `json:"sha256"`
	SizeBytes        int64    `json:"size_bytes"`
	MagpieMinVersion string   `json:"magpie_min_version,omitempty"`
	UpdatedAt        string   `json:"updated_at,omitempty"`
}

// Client fetches and verifies artifacts from a static Magpie registry.
type Client struct {
	IndexURL          string
	HTTPClient        *http.Client
	AllowInsecureHTTP bool // test-only hook for hermetic httptest servers
	CacheTTL          time.Duration

	mu         sync.Mutex
	cachedIdx  *Index
	cachedETag string
	cachedAt   time.Time
}

// NewClient constructs a Client targeting indexURL (or DefaultIndexURL if empty)
// with default timeout and in-memory index cache TTL.
func NewClient(indexURL string) *Client {
	if strings.TrimSpace(indexURL) == "" {
		indexURL = DefaultIndexURL
	}
	return &Client{
		IndexURL: indexURL,
		CacheTTL: DefaultCacheTTL,
	}
}

var safeRegistryTransport = newSafeTransport()

func newSafeTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = safeDialContext
	return t
}

func safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid address %q: %v", ErrInsecureURL, addr, err)
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: no IP addresses resolved for %q", ErrInsecureURL, host)
	}
	for _, rawIP := range ips {
		ip := rawIP.Unmap()
		if isBlockedIP(ip) {
			return nil, fmt.Errorf("%w: private or non-public address %s for %q", ErrInsecureURL, ip, host)
		}
	}
	var d net.Dialer
	d.Timeout = 10 * time.Second
	d.KeepAlive = 30 * time.Second
	var lastErr error
	for _, rawIP := range ips {
		ip := rawIP.Unmap()
		conn, dialErr := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func isBlockedIP(ip netip.Addr) bool {
	return !ip.IsValid() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified()
}

func (c *Client) effectiveIndexURL() string {
	if strings.TrimSpace(c.IndexURL) != "" {
		return strings.TrimSpace(c.IndexURL)
	}
	return DefaultIndexURL
}

func (c *Client) baseHTTPClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	if !c.AllowInsecureHTTP {
		return &http.Client{
			Timeout:   defaultTimeout,
			Transport: safeRegistryTransport,
		}
	}
	return &http.Client{Timeout: defaultTimeout}
}

// FetchIndex downloads (or serves from in-memory TTL/ETag cache) and validates
// the registry index.json manifest.
func (c *Client) FetchIndex(ctx context.Context) (Index, error) {
	indexURL := c.effectiveIndexURL()
	if err := c.validateURL(indexURL); err != nil {
		return Index{}, err
	}

	c.mu.Lock()
	var cached *Index
	etag := c.cachedETag
	if c.cachedIdx != nil {
		cp := cloneIndex(*c.cachedIdx)
		cached = &cp
		if c.CacheTTL > 0 && time.Since(c.cachedAt) < c.CacheTTL {
			c.mu.Unlock()
			return *cached, nil
		}
	}
	c.mu.Unlock()

	raw, respETag, notModified, err := c.doGet(ctx, indexURL, MaxIndexBytes, etag)
	if err != nil {
		return Index{}, err
	}
	if notModified && cached != nil {
		c.mu.Lock()
		c.cachedAt = time.Now()
		c.mu.Unlock()
		return *cached, nil
	}

	var idx Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return Index{}, fmt.Errorf("%w: decode json: %v", ErrInvalidIndex, err)
	}
	if err := c.validateIndex(&idx); err != nil {
		return Index{}, err
	}

	stored := cloneIndex(idx)
	c.mu.Lock()
	c.cachedIdx = &stored
	if respETag != "" {
		c.cachedETag = respETag
	}
	c.cachedAt = time.Now()
	c.mu.Unlock()

	return idx, nil
}

// FetchAndVerifyPack downloads a pack artifact, verifies its SHA256 digest in
// constant time BEFORE parsing, and validates it with selector.ValidatePack.
func (c *Client) FetchAndVerifyPack(ctx context.Context, idx Index, entry PackEntry) (selector.Pack, []byte, error) {
	targetURL, err := c.resolveArtifactURL(idx.BaseURL, entry.Path)
	if err != nil {
		return selector.Pack{}, nil, err
	}
	raw, _, _, err := c.doGet(ctx, targetURL, MaxPackBytes, "")
	if err != nil {
		return selector.Pack{}, nil, err
	}
	if err := verifySHA256(raw, entry.SHA256); err != nil {
		return selector.Pack{}, nil, fmt.Errorf("pack %q: %w", entry.ID, err)
	}
	pack, err := selector.ValidatePack(raw)
	if err != nil {
		return selector.Pack{}, nil, fmt.Errorf("pack %q: %w", entry.ID, err)
	}
	return pack, raw, nil
}

// FetchAndVerifyRecipe downloads a recipe artifact, verifies its SHA256 digest
// in constant time BEFORE parsing, and runs recipe.Parse -> Substitute -> Validate.
func (c *Client) FetchAndVerifyRecipe(ctx context.Context, idx Index, entry RecipeEntry) (*recipe.Recipe, []byte, error) {
	targetURL, err := c.resolveArtifactURL(idx.BaseURL, entry.Path)
	if err != nil {
		return nil, nil, err
	}
	raw, _, _, err := c.doGet(ctx, targetURL, MaxRecipeBytes, "")
	if err != nil {
		return nil, nil, err
	}
	if err := verifySHA256(raw, entry.SHA256); err != nil {
		return nil, nil, fmt.Errorf("recipe %q: %w", entry.Slug, err)
	}
	r, err := recipe.Parse(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("recipe %q: %w", entry.Slug, err)
	}
	if err := r.Substitute(r.Vars); err != nil {
		return nil, nil, fmt.Errorf("recipe %q: %w", entry.Slug, err)
	}
	if err := r.Validate(); err != nil {
		return nil, nil, fmt.Errorf("recipe %q: %w", entry.Slug, err)
	}
	return r, raw, nil
}

// SearchPacks filters idx.Packs by case-insensitive substring match across ID,
// domain, title, description, and tags. An empty query returns all packs.
func SearchPacks(idx Index, query string) []PackEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]PackEntry, 0, len(idx.Packs))
	for _, p := range idx.Packs {
		if q == "" || matchesQuery(q, p.Tags, p.ID, p.Domain, p.Title, p.Description) {
			out = append(out, clonePackEntry(p))
		}
	}
	return out
}

// SearchRecipes filters idx.Recipes by case-insensitive substring match across
// ID, slug, title, description, and tags. An empty query returns all recipes.
func SearchRecipes(idx Index, query string) []RecipeEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]RecipeEntry, 0, len(idx.Recipes))
	for _, r := range idx.Recipes {
		if q == "" || matchesQuery(q, r.Tags, r.ID, r.Slug, r.Title, r.Description) {
			out = append(out, cloneRecipeEntry(r))
		}
	}
	return out
}

// FindPack locates a pack entry by exact (case-insensitive) ID or domain.
func FindPack(idx Index, idOrDomain string) (PackEntry, error) {
	needle := strings.TrimSpace(idOrDomain)
	if needle == "" {
		return PackEntry{}, fmt.Errorf("%w: empty pack identifier", ErrNotFound)
	}
	for _, p := range idx.Packs {
		if strings.EqualFold(p.ID, needle) || strings.EqualFold(p.Domain, needle) {
			return clonePackEntry(p), nil
		}
	}
	return PackEntry{}, fmt.Errorf("%w: pack %q", ErrNotFound, needle)
}

// FindRecipe locates a recipe entry by exact (case-insensitive) slug or ID.
func FindRecipe(idx Index, slugOrID string) (RecipeEntry, error) {
	needle := strings.TrimSpace(slugOrID)
	if needle == "" {
		return RecipeEntry{}, fmt.Errorf("%w: empty recipe identifier", ErrNotFound)
	}
	for _, r := range idx.Recipes {
		if strings.EqualFold(r.Slug, needle) || strings.EqualFold(r.ID, needle) {
			return cloneRecipeEntry(r), nil
		}
	}
	return RecipeEntry{}, fmt.Errorf("%w: recipe %q", ErrNotFound, needle)
}

func matchesQuery(q string, tags []string, fields ...string) bool {
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	for _, t := range tags {
		if strings.Contains(strings.ToLower(t), q) {
			return true
		}
	}
	return false
}

func (c *Client) validateURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: invalid URL %q", ErrInsecureURL, rawURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w: URL must not include userinfo", ErrInsecureURL)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if c.AllowInsecureHTTP {
			return nil
		}
		return fmt.Errorf("%w: %q", ErrInsecureURL, rawURL)
	default:
		return fmt.Errorf("%w: unsupported scheme %q", ErrInsecureURL, u.Scheme)
	}
}

func validateEntryPath(p string) error {
	if p == "" {
		return fmt.Errorf("%w: empty entry path", ErrInvalidIndex)
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, `\`) || strings.Contains(p, ":") || strings.ContainsAny(p, "?#%\x00") {
		return fmt.Errorf("%w: unsafe entry path %q", ErrInvalidIndex, p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: path traversal or empty segment in %q", ErrInvalidIndex, p)
		}
	}
	return nil
}

func (c *Client) checkSameOriginAsIndex(candidate string) error {
	idxURL := c.effectiveIndexURL()
	iu, err := url.Parse(idxURL)
	if err != nil || iu.Host == "" {
		return fmt.Errorf("%w: invalid index URL %q", ErrInsecureURL, idxURL)
	}
	cu, err := url.Parse(strings.TrimSpace(candidate))
	if err != nil || cu.Host == "" {
		return fmt.Errorf("%w: invalid URL %q", ErrInsecureURL, candidate)
	}
	if !strings.EqualFold(cu.Scheme, iu.Scheme) || !strings.EqualFold(cu.Host, iu.Host) {
		return fmt.Errorf("%w: cross-origin base_url %q (index origin %s://%s)", ErrInsecureURL, candidate, iu.Scheme, iu.Host)
	}
	return nil
}

func (c *Client) validateIndex(idx *Index) error {
	if idx.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %d (want %d)", ErrInvalidIndex, idx.SchemaVersion, SchemaVersion)
	}
	if strings.TrimSpace(idx.BaseURL) != "" {
		if err := c.validateURL(idx.BaseURL); err != nil {
			return fmt.Errorf("%w: base_url: %w", ErrInvalidIndex, err)
		}
		if err := c.checkSameOriginAsIndex(idx.BaseURL); err != nil {
			return fmt.Errorf("%w: base_url: %w", ErrInvalidIndex, err)
		}
	}
	for i, p := range idx.Packs {
		if err := validateEntryPath(p.Path); err != nil {
			return fmt.Errorf("pack[%d] %q: %w", i, p.ID, err)
		}
	}
	for i, r := range idx.Recipes {
		if err := validateEntryPath(r.Path); err != nil {
			return fmt.Errorf("recipe[%d] %q: %w", i, r.Slug, err)
		}
	}
	return nil
}

func (c *Client) resolveArtifactURL(baseURL, entryPath string) (string, error) {
	if err := validateEntryPath(entryPath); err != nil {
		return "", err
	}
	base := strings.TrimSpace(baseURL)
	if base != "" {
		if err := c.validateURL(base); err != nil {
			return "", err
		}
		if err := c.checkSameOriginAsIndex(base); err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidIndex, err)
		}
		bu, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("%w: parse base url: %v", ErrInsecureURL, err)
		}
		bu.Path = strings.TrimRight(bu.Path, "/") + "/" + entryPath
		bu.RawPath = ""
		bu.RawQuery = ""
		bu.Fragment = ""
		resolved := bu.String()
		if err := c.validateURL(resolved); err != nil {
			return "", err
		}
		return resolved, nil
	}
	idxURL := c.effectiveIndexURL()
	if err := c.validateURL(idxURL); err != nil {
		return "", err
	}
	u, err := url.Parse(idxURL)
	if err != nil {
		return "", fmt.Errorf("%w: parse index url: %v", ErrInsecureURL, err)
	}
	dir := path.Dir(u.Path)
	if dir == "." || dir == "/" {
		u.Path = "/" + entryPath
	} else {
		u.Path = strings.TrimRight(dir, "/") + "/" + entryPath
	}
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	resolved := u.String()
	if err := c.validateURL(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func (c *Client) doGet(ctx context.Context, targetURL string, maxBytes int64, etag string) ([]byte, string, bool, error) {
	if err := c.validateURL(targetURL); err != nil {
		return nil, "", false, err
	}
	origURL, err := url.Parse(targetURL)
	if err != nil {
		return nil, "", false, fmt.Errorf("%w: %v", ErrInsecureURL, err)
	}

	base := c.baseHTTPClient()
	hc := *base
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("registry: stopped after %d redirects", maxRedirects)
		}
		if err := c.validateURL(req.URL.String()); err != nil {
			return err
		}
		if !strings.EqualFold(req.URL.Scheme, origURL.Scheme) || !strings.EqualFold(req.URL.Host, origURL.Host) {
			return fmt.Errorf("%w: cross-origin redirect from %s to %s", ErrInsecureURL, origURL.Host, req.URL.Host)
		}
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", false, fmt.Errorf("registry: build request: %w", err)
	}
	req.Header.Set("User-Agent", "magpie-registry/1")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", false, fmt.Errorf("registry: fetch %s: %w", targetURL, err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // close unactionable

	if resp.StatusCode == http.StatusNotModified {
		return nil, resp.Header.Get("ETag"), true, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", false, fmt.Errorf("%w: HTTP 404 for %s", ErrNotFound, targetURL)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, fmt.Errorf("registry: HTTP %d for %s", resp.StatusCode, targetURL)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", false, fmt.Errorf("registry: read %s: %w", targetURL, err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, "", false, fmt.Errorf("%w: %s exceeds %d bytes", ErrSizeExceeded, targetURL, maxBytes)
	}
	return raw, resp.Header.Get("ETag"), false, nil
}

func verifySHA256(raw []byte, expectedHex string) error {
	expected, err := hex.DecodeString(strings.TrimSpace(expectedHex))
	if err != nil || len(expected) != sha256.Size {
		return fmt.Errorf("%w: invalid expected sha256 %q", ErrDigestMismatch, expectedHex)
	}
	sum := sha256.Sum256(raw)
	if subtle.ConstantTimeCompare(sum[:], expected) != 1 {
		return fmt.Errorf("%w: got %x, want %x", ErrDigestMismatch, sum[:], expected)
	}
	return nil
}

func cloneIndex(idx Index) Index {
	out := idx
	if idx.Packs != nil {
		out.Packs = make([]PackEntry, len(idx.Packs))
		for i, p := range idx.Packs {
			out.Packs[i] = clonePackEntry(p)
		}
	}
	if idx.Recipes != nil {
		out.Recipes = make([]RecipeEntry, len(idx.Recipes))
		for i, r := range idx.Recipes {
			out.Recipes[i] = cloneRecipeEntry(r)
		}
	}
	return out
}

func clonePackEntry(p PackEntry) PackEntry {
	p.Tags = slices.Clone(p.Tags)
	return p
}

func cloneRecipeEntry(r RecipeEntry) RecipeEntry {
	r.Tags = slices.Clone(r.Tags)
	return r
}
