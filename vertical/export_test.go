package vertical

import (
	"context"
	"maps"
	"net"
	"slices"
	"testing"
)

// AmazonSiteAllowlist returns a copy of the fixture-backed Amazon TLD allowlist
// (tld → fixture filename) so external tests can assert every enabled TLD has
// a recorded fixture.
func AmazonSiteAllowlist() map[string]string {
	return maps.Clone(amazonAllowedSites)
}

// OverrideRedditEndpoints points the token POST and the oauth .json GETs
// at test servers. Returns a restore func — call as: defer restore().
func OverrideRedditEndpoints(tokenURL, oauthHost string) func() {
	oldT, oldH := redditTokenURL, redditOAuthHost
	redditTokenURL, redditOAuthHost = tokenURL, oauthHost
	return func() { redditTokenURL, redditOAuthHost = oldT, oldH }
}

// SaveRegistry snapshots the package-global registry and returns its
// restore — call as: t.Cleanup(SaveRegistry()), so a test that Registers
// leaves only the built-ins behind and -count=N reruns stay clean.
func SaveRegistry() func() {
	saved := slices.Clone(registry)
	return func() { registry = saved }
}

// DNSLookupTest is the exported test seam for mocking stdlib net.Resolver.
type DNSLookupTest interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupNS(ctx context.Context, name string) ([]*net.NS, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// SetDNSLookupForTest swaps the package DNS resolver for the duration of t.
func SetDNSLookupForTest(t *testing.T, l DNSLookupTest) {
	t.Helper()
	old := defaultDNSLookup
	defaultDNSLookup = l
	t.Cleanup(func() { defaultDNSLookup = old })
}

// ResetRDAPCacheForTest clears the IANA RDAP bootstrap cache before and after t.
func ResetRDAPCacheForTest(t *testing.T) {
	t.Helper()
	resetRDAPBootstrapCache()
	t.Cleanup(resetRDAPBootstrapCache)
}

// NormalizeDomainInputForTest exposes normalizeDomainInput for table tests.
func NormalizeDomainInputForTest(raw string) (string, bool) {
	return normalizeDomainInput(raw)
}
