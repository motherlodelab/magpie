package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ErrEmbeddedGitCreds marks a git remote URL containing embedded credentials
// (e.g. https://user:pass@host/repo.git), which is refused to avoid leaking
// tokens via configs, argv, or logs.
var ErrEmbeddedGitCreds = errors.New("sync: embedded credentials in git remote URL are forbidden")

// ErrGitNotFound indicates the git CLI binary was not found on PATH.
var ErrGitNotFound = errors.New("sync: git binary not found in PATH")

const defaultGitTimeout = 60 * time.Second

// GitConfig configures the Git CLI workspace sync backend.
type GitConfig struct {
	Remote   string
	Branch   string
	CacheDir string
	Timeout  time.Duration
}

// GitBackend syncs workspace bundles using the local git CLI with
// GIT_TERMINAL_PROMPT=0 and bounded per-command timeouts.
type GitBackend struct {
	remote  string
	branch  string
	repoDir string
	gitBin  string
	timeout time.Duration
}

// ValidateGitRemote rejects empty remotes and any HTTP/HTTPS URL containing
// userinfo (user@ or user:pass@), or SSH URLs containing a password.
// SSH remotes using an agent/key (git@host:org/repo.git, ssh://git@host/...)
// and local filesystem paths are permitted.
func ValidateGitRemote(remote string) error {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return errors.New("sync: git remote is required")
	}
	if strings.ContainsAny(remote, "\r\n\x00") {
		return errors.New("sync: git remote contains invalid control characters")
	}
	if strings.HasPrefix(remote, "-") {
		return errors.New("sync: git remote must not start with '-'")
	}
	low := strings.ToLower(remote)
	if strings.HasPrefix(low, "ext::") || strings.HasPrefix(low, "fd::") {
		return errors.New("sync: unsafe git remote helper protocol is forbidden")
	}
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		u, err := url.Parse(remote)
		if err != nil {
			// Still inspect raw authority for '@' in case malformed userinfo broke parsing.
			afterScheme := remote[strings.Index(remote, "://")+3:]
			authority, _, _ := strings.Cut(afterScheme, "/")
			if strings.Contains(authority, "@") {
				return fmt.Errorf("%w: use SSH agent or git credential helper instead", ErrEmbeddedGitCreds)
			}
			return fmt.Errorf("sync: invalid git remote URL: %w", err)
		}
		if u.User != nil {
			return fmt.Errorf("%w: use SSH agent or git credential helper instead", ErrEmbeddedGitCreds)
		}
		if u.Host == "" {
			return errors.New("sync: git remote URL missing host")
		}
		return nil
	}
	if strings.HasPrefix(low, "ssh://") {
		u, err := url.Parse(remote)
		if err != nil {
			return fmt.Errorf("sync: invalid ssh git remote URL: %w", err)
		}
		if u.User != nil {
			if _, hasPass := u.User.Password(); hasPass {
				return fmt.Errorf("%w: password in ssh:// URL is forbidden", ErrEmbeddedGitCreds)
			}
		}
		return nil
	}
	if !strings.Contains(remote, "://") {
		if userPart, afterAt, hasAt := strings.Cut(remote, "@"); hasAt &&
			!strings.Contains(userPart, "/") &&
			strings.Contains(userPart, ":") &&
			strings.Contains(afterAt, ":") {
			return fmt.Errorf("%w: password in SCP-style git remote is forbidden", ErrEmbeddedGitCreds)
		}
	}
	return nil
}

// NewGitBackend validates cfg, verifies `git` is installed, and constructs a GitBackend.
func NewGitBackend(cfg GitConfig) (*GitBackend, error) {
	if err := ValidateGitRemote(cfg.Remote); err != nil {
		return nil, err
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("%w: install git to use --target git", ErrGitNotFound)
	}
	branch := strings.TrimSpace(cfg.Branch)
	if branch == "" {
		branch = "main"
	}
	if strings.HasPrefix(branch, "-") || strings.ContainsAny(branch, " \t\r\n~^:?*[\\") || strings.Contains(branch, "..") {
		return nil, fmt.Errorf("sync: invalid git branch %q", branch)
	}
	cacheDir := strings.TrimSpace(cfg.CacheDir)
	if cacheDir == "" {
		if d, err := os.UserCacheDir(); err == nil && d != "" {
			cacheDir = filepath.Join(d, "magpie")
		} else {
			cacheDir = filepath.Join(os.TempDir(), "magpie")
		}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultGitTimeout
	}

	remoteHash := sha256Hex([]byte(strings.TrimSpace(cfg.Remote)))[:16]
	repoDir := filepath.Join(cacheDir, "sync-git", remoteHash)

	return &GitBackend{
		remote:  strings.TrimSpace(cfg.Remote),
		branch:  branch,
		repoDir: repoDir,
		gitBin:  gitBin,
		timeout: timeout,
	}, nil
}

// Push validates b against the secret guard & allowlist, syncs the managed
// local git checkout, commits any changes, and pushes to origin/<branch>.
// When dryRun is true, computes the push diff without writing, committing, or pushing.
func (g *GitBackend) Push(ctx context.Context, b *Bundle, dryRun bool) (PushReport, error) {
	rep := PushReport{DryRun: dryRun}
	if err := ValidateBundle(b); err != nil {
		return rep, err
	}
	if err := g.ensureRepo(ctx); err != nil {
		return rep, err
	}

	remoteHashes := g.readExistingManifestHashes()
	for _, e := range b.Manifest.Entries {
		if remoteHashes[e.RelPath] == e.SHA256 {
			rep.Unchanged = append(rep.Unchanged, e.RelPath)
		} else {
			rep.Uploaded = append(rep.Uploaded, e.RelPath)
		}
	}
	if dryRun {
		return rep, nil
	}

	// Replace working tree contents (preserving .git) with strictly allowlisted files.
	if err := clearWorkingTree(g.repoDir); err != nil {
		return rep, err
	}
	for _, e := range b.Manifest.Entries {
		dest, err := safeTargetPath(g.repoDir, filepath.FromSlash(e.RelPath))
		if err != nil {
			return rep, err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return rep, fmt.Errorf("sync: git mkdir %s: %w", e.RelPath, err)
		}
		if err := writeFileAtomic(dest, b.Files[e.RelPath], 0o600); err != nil {
			return rep, fmt.Errorf("sync: git write %s: %w", e.RelPath, err)
		}
	}
	manifestBytes, err := json.MarshalIndent(b.Manifest, "", "  ")
	if err != nil {
		return rep, fmt.Errorf("sync: marshal manifest: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(g.repoDir, ManifestFilename), append(manifestBytes, '\n'), 0o600); err != nil {
		return rep, fmt.Errorf("sync: write git manifest: %w", err)
	}

	if _, err := g.runGit(ctx, g.repoDir, "add", "-A"); err != nil {
		return rep, fmt.Errorf("sync: git add: %w", err)
	}
	statusOut, err := g.runGit(ctx, g.repoDir, "status", "--porcelain")
	if err != nil {
		return rep, fmt.Errorf("sync: git status: %w", err)
	}
	if len(bytes.TrimSpace(statusOut)) > 0 {
		msg := "magpie sync: " + time.Now().UTC().Format(time.RFC3339)
		args := g.commitArgs(ctx, msg)
		if _, err := g.runGit(ctx, g.repoDir, args...); err != nil {
			return rep, fmt.Errorf("sync: git commit: %w", err)
		}
	}
	if _, err := g.runGit(ctx, g.repoDir, "push", "origin", "HEAD:"+g.branch); err != nil {
		return rep, fmt.Errorf("sync: git push: %w", err)
	}
	return rep, nil
}

// Pull fetches the remote branch and loads & validates the bundle from the
// managed checkout.
func (g *GitBackend) Pull(ctx context.Context) (*Bundle, error) {
	if err := g.ensureRepo(ctx); err != nil {
		return nil, err
	}
	manifestPath := filepath.Join(g.repoDir, ManifestFilename)
	rawManifest, _, ok, err := readBoundedRegularFile(g.repoDir, manifestPath)
	if err != nil {
		return nil, fmt.Errorf("sync: read git manifest: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("sync: remote git repo missing %s: %w", ManifestFilename, os.ErrNotExist)
	}
	var m Manifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		return nil, fmt.Errorf("%w: decode git manifest: %v", ErrInvalidBundle, err)
	}
	if m.SchemaVersion != ManifestSchemaVersion {
		return nil, fmt.Errorf("%w: unsupported git manifest schema_version %d", ErrInvalidBundle, m.SchemaVersion)
	}
	if len(m.Entries) > maxBundleEntries {
		return nil, fmt.Errorf("%w: git manifest has %d entries (max %d)", ErrInvalidBundle, len(m.Entries), maxBundleEntries)
	}

	b := &Bundle{
		Manifest: m,
		Files:    make(map[string][]byte, len(m.Entries)),
	}
	for _, e := range m.Entries {
		if IsForbiddenPath(e.RelPath) {
			return nil, fmt.Errorf("%w: git manifest references forbidden path %q", ErrSecretRefused, e.RelPath)
		}
		if _, ok := classifyAllowedPath(e.RelPath); !ok {
			return nil, fmt.Errorf("%w: git manifest references disallowed path %q", ErrInvalidBundle, e.RelPath)
		}
		fullPath, err := safeTargetPath(g.repoDir, filepath.FromSlash(e.RelPath))
		if err != nil {
			return nil, err
		}
		data, _, exists, err := readBoundedRegularFile(g.repoDir, fullPath)
		if err != nil {
			return nil, fmt.Errorf("sync: read git file %s: %w", e.RelPath, err)
		}
		if !exists {
			return nil, fmt.Errorf("%w: git file %s listed in manifest is missing", ErrInvalidBundle, e.RelPath)
		}
		b.Files[e.RelPath] = data
	}
	if err := ValidateBundle(b); err != nil {
		return nil, err
	}
	return b, nil
}

func (g *GitBackend) ensureRepo(ctx context.Context) error {
	gitDir := filepath.Join(g.repoDir, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(g.repoDir), 0o700); err != nil {
			return fmt.Errorf("sync: create git cache dir: %w", err)
		}
		if _, err := g.runGit(ctx, "", "clone", "--", g.remote, g.repoDir); err != nil {
			return fmt.Errorf("sync: git clone: %w", err)
		}
	} else {
		if _, err := g.runGit(ctx, g.repoDir, "remote", "set-url", "origin", "--", g.remote); err != nil {
			return fmt.Errorf("sync: git set-url: %w", err)
		}
		if _, err := g.runGit(ctx, g.repoDir, "fetch", "--prune", "origin"); err != nil {
			return fmt.Errorf("sync: git fetch: %w", err)
		}
	}

	// If origin/<branch> exists, reset branch to it; otherwise prepare unborn/local branch.
	if _, err := g.runGit(ctx, g.repoDir, "rev-parse", "--verify", "refs/remotes/origin/"+g.branch); err == nil {
		if _, err := g.runGit(ctx, g.repoDir, "checkout", "-B", g.branch, "origin/"+g.branch); err != nil {
			return fmt.Errorf("sync: git checkout %s: %w", g.branch, err)
		}
	} else {
		if _, err := g.runGit(ctx, g.repoDir, "checkout", "-B", g.branch); err != nil {
			return fmt.Errorf("sync: git checkout -B %s: %w", g.branch, err)
		}
	}
	return nil
}

func (g *GitBackend) readExistingManifestHashes() map[string]string {
	hashes := make(map[string]string)
	raw, _, ok, err := readBoundedRegularFile(g.repoDir, filepath.Join(g.repoDir, ManifestFilename))
	if err != nil || !ok {
		return hashes
	}
	var m Manifest
	if json.Unmarshal(raw, &m) == nil && m.SchemaVersion == ManifestSchemaVersion {
		for _, e := range m.Entries {
			hashes[e.RelPath] = e.SHA256
		}
	}
	return hashes
}

func (g *GitBackend) commitArgs(ctx context.Context, msg string) []string {
	var args []string
	if os.Getenv("GIT_AUTHOR_NAME") == "" && os.Getenv("GIT_COMMITTER_NAME") == "" {
		if out, err := g.runGit(ctx, g.repoDir, "config", "user.name"); err != nil || len(bytes.TrimSpace(out)) == 0 {
			args = append(args, "-c", "user.name=Magpie Sync")
		}
	}
	if os.Getenv("GIT_AUTHOR_EMAIL") == "" && os.Getenv("GIT_COMMITTER_EMAIL") == "" {
		if out, err := g.runGit(ctx, g.repoDir, "config", "user.email"); err != nil || len(bytes.TrimSpace(out)) == 0 {
			args = append(args, "-c", "user.email=sync@magpie.local")
		}
	}
	return append(args, "commit", "-m", msg)
}

func (g *GitBackend) runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, g.gitBin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %s", err, msg)
	}
	return out, nil
}

func clearWorkingTree(repoDir string) error {
	entries, err := os.ReadDir(repoDir)
	if err != nil {
		return fmt.Errorf("sync: read git repo dir: %w", err)
	}
	for _, de := range entries {
		if de.Name() == ".git" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(repoDir, de.Name())); err != nil {
			return fmt.Errorf("sync: clean git working tree %s: %w", de.Name(), err)
		}
	}
	return nil
}
