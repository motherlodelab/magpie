// Package sync implements BYO-storage workspace synchronization over S3/R2
// (zero-dependency pure-Go AWS SigV4) and Git CLI with a strict default-deny
// secret-exclusion allowlist.
package sync

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrSecretRefused marks a sync operation aborted because a forbidden path or
// secret token pattern was encountered.
var ErrSecretRefused = errors.New("sync: secret content or forbidden file refused")

var forbiddenBasenames = map[string]bool{
	"keys.json":     true,
	"profiles.json": true,
	"sessions.json": true,
	"webhooks.json": true,
	"desktop.json":  true,
	"config.yaml":   true,
	"config.yml":    true,
	"cache.db":      true,
	".env":          true,
	"id_rsa":        true,
	"id_ed25519":    true,
}

var forbiddenSuffixes = []string{
	".env",
	".pem",
	".key",
	".p12",
	".pfx",
	".jks",
}

type secretPattern struct {
	name string
	re   *regexp.Regexp
}

var secretPatterns = []secretPattern{
	{name: "anthropic-key", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_])sk-ant-[A-Za-z0-9_-]{6,}`)},
	{name: "sk-key", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_])sk-[A-Za-z0-9_-]{8,}`)},
	{name: "magpie-key", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_])mgp_[A-Za-z0-9_-]{6,}`)},
	{name: "webhook-secret", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_])whsec_[A-Za-z0-9_-]{6,}`)},
	{name: "aws-access-key", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_])AKIA[0-9A-Z]{16}`)},
	{name: "github-token", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_])ghp_[A-Za-z0-9]{10,}`)},
	{name: "github-pat", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_])github_pat_[A-Za-z0-9_]{10,}`)},
}

// IsForbiddenPath reports whether relPath is a secret/machine-private file,
// uses path traversal, is absolute, or contains forbidden path patterns.
func IsForbiddenPath(relPath string) bool {
	if relPath == "" {
		return true
	}
	if strings.ContainsRune(relPath, '\x00') {
		return true
	}
	if strings.Contains(relPath, `\`) {
		return true
	}
	if strings.HasPrefix(relPath, "/") || strings.HasSuffix(relPath, "/") {
		return true
	}
	if filepath.IsAbs(relPath) {
		return true
	}
	// Reject Windows drive-letter prefixes like "C:foo" even on Unix.
	if len(relPath) >= 2 && relPath[1] == ':' {
		return true
	}
	if path.Clean(relPath) != relPath {
		return true
	}
	segments := strings.Split(relPath, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return true
		}
		low := strings.ToLower(seg)
		if forbiddenBasenames[low] {
			return true
		}
		if strings.HasPrefix(low, ".env.") {
			return true
		}
		for _, sfx := range forbiddenSuffixes {
			if strings.HasSuffix(low, sfx) {
				return true
			}
		}
		if strings.Contains(low, "secret") || strings.Contains(low, "token") {
			return true
		}
	}
	return false
}

// ScanContentForSecrets checks both relPath and payload bytes against the
// forbidden path list and secret token prefix tripwire. Returned errors wrap
// ErrSecretRefused and never echo matched secret values.
func ScanContentForSecrets(relPath string, data []byte) error {
	if IsForbiddenPath(relPath) {
		return fmt.Errorf("%w: forbidden path %q", ErrSecretRefused, relPath)
	}
	for _, pat := range secretPatterns {
		if pat.re.Match(data) {
			return fmt.Errorf("%w: %q matched secret pattern %s", ErrSecretRefused, relPath, pat.name)
		}
	}
	return nil
}
