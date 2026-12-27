// Package loopback holds the HTTP guards a loopback-bound magpie server
// applies: the Origin check browsers need (cross-site requests to
// 127.0.0.1 carry a foreign Origin), and the DNS-rebinding Host check (a
// page that rebinds its name to 127.0.0.1 arrives with a non-loopback
// Host). cli/serve.go composes them for every subtree it mounts; the
// magpie-desktop imports the same functions for its in-app MCP mux, so
// the two servers cannot drift apart (task-log H1-T20).
//
// A leaf, stdlib only: no magpie package is imported here.
package loopback

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// IsLoopbackHost reports whether host is the loopback by name: "localhost"
// (any case) or a loopback IP literal. A host:port pair is NOT loopback —
// strip the port first (hostname).
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// hostname strips the port from a Host header value (host, host:port,
// [v6], [v6]:port); a value without a port is returned as is.
func hostname(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.Trim(hostport, "[]")
}

// OriginGuard lets a request through when it carries no Origin header
// (same-origin navigations and non-browser clients), exactly one Origin
// that is in allowOrigins, or exactly one loopback http(s) origin with no
// path, query, fragment or userinfo. Anything else — a foreign origin,
// "null", several Origin values, a malformed one — is 403, whatever
// credentials it carries.
func OriginGuard(allowOrigins []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origins := r.Header.Values("Origin")
			if len(origins) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			if len(origins) > 1 || origins[0] == "" {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			origin := origins[0]
			if slices.Contains(allowOrigins, origin) {
				next.ServeHTTP(w, r)
				return
			}
			if u, err := url.Parse(origin); err == nil &&
				(u.Scheme == "http" || u.Scheme == "https") &&
				u.User == nil &&
				u.Opaque == "" &&
				u.Path == "" &&
				u.RawQuery == "" &&
				u.Fragment == "" &&
				IsLoopbackHost(u.Hostname()) {
				next.ServeHTTP(w, r)
				return
			}
			http.Error(w, "forbidden origin", http.StatusForbidden)
		})
	}
}

// HostGuard refuses, with 403, a request that arrived on a loopback
// connection but names a non-loopback Host — the DNS-rebinding shape (the
// SDK applies the same rule inside the /mcp handler; this one covers every
// other path). It fires only on loopback arrivals: a token-protected bind
// on 0.0.0.0 keeps serving its LAN Hosts, and a request with no local
// address in its context passes untouched.
func HostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && local != nil &&
			IsLoopbackHost(hostname(local.String())) && !IsLoopbackHost(hostname(r.Host)) {
			http.Error(w, fmt.Sprintf("forbidden host %q", r.Host), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
