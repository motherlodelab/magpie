//go:build integration

package sync

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/motherlodelab/magpie/store"
)

func TestSync_GitPushPullRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not installed")
	}

	// Deterministic author/committer identity independent of user global gitconfig.
	t.Setenv("GIT_AUTHOR_NAME", "Magpie Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@magpie.local")
	t.Setenv("GIT_COMMITTER_NAME", "Magpie Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@magpie.local")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	bareDir := filepath.Join(t.TempDir(), "remote.git")
	initCmd := exec.CommandContext(t.Context(), "git", "init", "--bare", bareDir)
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, string(out))
	}

	// Seed Workspace A with both secret files (must be excluded) and portable workspace artifacts.
	wsA := t.TempDir()
	dbA, _ := seedWorkspace(t, wsA)

	bundleA, err := CollectWorkspace(CollectOptions{
		ConfigDir:     wsA,
		DB:            dbA,
		MagpieVersion: "0.7.0",
	})
	if err != nil {
		t.Fatalf("CollectWorkspace: %v", err)
	}

	cacheA := t.TempDir()
	gitA, err := NewGitBackend(GitConfig{
		Remote:   bareDir,
		Branch:   "main",
		CacheDir: cacheA,
	})
	if err != nil {
		t.Fatalf("NewGitBackend(A): %v", err)
	}

	// Dry-run push must not create any commit in the bare remote.
	dryRep, err := gitA.Push(t.Context(), bundleA, true)
	if err != nil {
		t.Fatalf("Git.Push(dry-run): %v", err)
	}
	if len(dryRep.Uploaded) != 4 {
		t.Fatalf("dry-run uploaded = %v, want 4", dryRep.Uploaded)
	}
	checkRefs := exec.CommandContext(t.Context(), "git", "--git-dir", bareDir, "for-each-ref")
	refOut, err := checkRefs.CombinedOutput()
	if err != nil {
		t.Fatalf("git for-each-ref: %v", err)
	}
	if len(bytes.TrimSpace(refOut)) != 0 {
		t.Fatalf("dry-run pushed refs to bare repo: %s", string(refOut))
	}

	// Real push to bare repo.
	pushRep, err := gitA.Push(t.Context(), bundleA, false)
	if err != nil {
		t.Fatalf("Git.Push: %v", err)
	}
	if len(pushRep.Uploaded) != 4 {
		t.Fatalf("Git.Push uploaded = %v, want 4", pushRep.Uploaded)
	}

	// Inspect committed tree in bare repo: 0 forbidden files!
	lsTree := exec.CommandContext(t.Context(), "git", "--git-dir", bareDir, "ls-tree", "-r", "--name-only", "main")
	treeOut, err := lsTree.CombinedOutput()
	if err != nil {
		t.Fatalf("git ls-tree: %v\n%s", err, string(treeOut))
	}
	for _, line := range bytes.Split(bytes.TrimSpace(treeOut), []byte("\n")) {
		rel := string(line)
		if rel == "" || rel == ManifestFilename {
			continue
		}
		if IsForbiddenPath(rel) {
			t.Fatalf("forbidden file committed to git remote: %q", rel)
		}
	}

	// Pull from bare repo into a fresh clone cache & empty Workspace B.
	cacheB := t.TempDir()
	gitB, err := NewGitBackend(GitConfig{
		Remote:   bareDir,
		Branch:   "main",
		CacheDir: cacheB,
	})
	if err != nil {
		t.Fatalf("NewGitBackend(B): %v", err)
	}
	pulled, err := gitB.Pull(t.Context())
	if err != nil {
		t.Fatalf("Git.Pull: %v", err)
	}

	wsB := t.TempDir()
	dbB, err := store.Open(filepath.Join(wsB, "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbB.Close() }) //nolint:errcheck // test teardown

	applyRep, err := ApplyBundle(pulled, ApplyOptions{
		ConfigDir: wsB,
		DB:        dbB,
		Overwrite: true,
	})
	if err != nil {
		t.Fatalf("ApplyBundle: %v", err)
	}
	if len(applyRep.Added) != 4 {
		t.Fatalf("ApplyBundle Added = %v, want 4", applyRep.Added)
	}
	for _, rel := range []string{"projects.json", "schemas/p.yaml", "pipelines/p.magpie.yaml"} {
		aBytes, err := os.ReadFile(filepath.Join(wsA, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		bBytes, err := os.ReadFile(filepath.Join(wsB, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(aBytes, bBytes) {
			t.Fatalf("%s mismatch after git round-trip", rel)
		}
	}
	rowsB, err := dbB.ExportSelectors("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsB) != 1 || rowsB[0].Domain != "shop.example.com" {
		t.Fatalf("selectors after git round-trip = %+v, want 1 row for shop.example.com", rowsB)
	}

	// Secret-guard tripwire on git push -> ErrSecretRefused, zero new commits.
	leaked := []byte("type: object\ndescription: sk-ant-testsecret123\n")
	badBundle := &Bundle{
		Manifest: Manifest{
			SchemaVersion: ManifestSchemaVersion,
			PushedAt:      "2026-12-29T00:00:00Z",
			Entries: []BundleEntry{{
				RelPath:   "schemas/bad.yaml",
				Kind:      "schema",
				SHA256:    sha256Hex(leaked),
				SizeBytes: int64(len(leaked)),
			}},
		},
		Files: map[string][]byte{"schemas/bad.yaml": leaked},
	}
	if _, err := gitA.Push(t.Context(), badBundle, false); !errors.Is(err, ErrSecretRefused) {
		t.Fatalf("Git.Push(leaked) err = %v, want ErrSecretRefused", err)
	}
}
