package sync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

const testPipelineYAML = `version: 1
kind: pipeline
name: "Docs to RAG"
steps:
  - id: discover
    type: source
    config:
      mode: map
      url: "https://docs.example.com"
  - id: extract
    type: extract
    config:
      format: markdown
  - id: sink
    type: sink
    config:
      format: jsonl
      out: "./out/rag.jsonl"
`

const testSchemaYAML = `type: object
properties:
  title:
    type: string
  price:
    type: number
`

const testProjectsJSON = `[{"id":"proj-1","name":"Competitor Pricing"}]`

func seedWorkspace(t *testing.T, dir string) (*store.DB, string) {
	t.Helper()
	mustWrite := func(rel, content string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	// Secret / machine-private files that MUST NEVER be collected.
	mustWrite("keys.json", `{"anthropic":"sk-ant-never-sync-123456"}`)
	mustWrite("profiles.json", `{"work":{"cookies":"sid=secret"}}`)
	mustWrite("sessions.json", `{"cookies":[{"name":"auth","value":"xyz"}]}`)
	mustWrite("webhooks.json", `[{"url":"https://hook.test","secret":"whsec_never123456"}]`)
	mustWrite("desktop.json", `{"licence":"mgp_never123456"}`)
	mustWrite(".env", `ANTHROPIC_API_KEY=sk-ant-envsecret123456`)

	// Portable workspace files that SHOULD be collected.
	mustWrite("projects.json", testProjectsJSON)
	mustWrite("schemas/p.yaml", testSchemaYAML)
	mustWrite("pipelines/p.magpie.yaml", testPipelineYAML)

	datasetsDir := filepath.Join(dir, "datasets")
	if err := os.MkdirAll(datasetsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(datasetsDir, "prices.jsonl"), []byte(`{"sku":"A1","price":9.99}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "cache.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck // test teardown

	doc := selector.SelectorDoc{
		Domain:        "shop.example.com",
		SchemaHash:    "abc123def456",
		EngineVersion: 3,
		SamplesUsed:   4,
		SynthesizedAt: "2026-12-29T00:00:00Z",
		Fields: map[string]selector.FieldSelector{
			"title": {Type: "css", Expr: "h1.product-title"},
			"price": {Type: "css", Expr: ".price-value"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutSelectors(doc.Domain, doc.SchemaHash, string(raw), doc.SamplesUsed); err != nil {
		t.Fatalf("PutSelectors: %v", err)
	}
	return db, datasetsDir
}

func TestCollectWorkspace_AllowlistAndSecretTripwire(t *testing.T) {
	t.Parallel()

	wsA := t.TempDir()
	dbA, datasetsDir := seedWorkspace(t, wsA)

	bundle, err := CollectWorkspace(CollectOptions{
		ConfigDir:       wsA,
		DB:              dbA,
		DatasetsDir:     datasetsDir,
		IncludeDatasets: false,
		MagpieVersion:   "0.7.0",
	})
	if err != nil {
		t.Fatalf("CollectWorkspace: %v", err)
	}
	if bundle.Manifest.SchemaVersion != ManifestSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", bundle.Manifest.SchemaVersion, ManifestSchemaVersion)
	}

	gotPaths := make([]string, 0, len(bundle.Manifest.Entries))
	for _, e := range bundle.Manifest.Entries {
		gotPaths = append(gotPaths, e.RelPath)
	}
	wantPaths := []string{
		"packs/selectors.json",
		"pipelines/p.magpie.yaml",
		"projects.json",
		"schemas/p.yaml",
	}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("collected paths = %v, want %v", gotPaths, wantPaths)
	}

	// Verify datasets opt-in.
	withDS, err := CollectWorkspace(CollectOptions{
		ConfigDir:       wsA,
		DB:              dbA,
		DatasetsDir:     datasetsDir,
		IncludeDatasets: true,
		MagpieVersion:   "0.7.0",
	})
	if err != nil {
		t.Fatalf("CollectWorkspace(IncludeDatasets): %v", err)
	}
	if _, ok := withDS.Files["datasets/prices.jsonl"]; !ok {
		t.Fatalf("expected datasets/prices.jsonl when IncludeDatasets=true")
	}

	// Inject a secret token into an allowlisted schema -> must abort with ErrSecretRefused.
	leakedSchema := testSchemaYAML + "\ndescription: \"sk-ant-api03-leak\"\n"
	if err := os.WriteFile(filepath.Join(wsA, "schemas", "p.yaml"), []byte(leakedSchema), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = CollectWorkspace(CollectOptions{
		ConfigDir: wsA,
		DB:        dbA,
	})
	if !errors.Is(err, ErrSecretRefused) {
		t.Fatalf("CollectWorkspace with leaked secret err = %v, want ErrSecretRefused", err)
	}
}

func TestSync_DryRunZeroWrites(t *testing.T) {
	t.Parallel()

	wsA := t.TempDir()
	dbA, _ := seedWorkspace(t, wsA)

	bundle, err := CollectWorkspace(CollectOptions{
		ConfigDir:     wsA,
		DB:            dbA,
		MagpieVersion: "0.7.0",
	})
	if err != nil {
		t.Fatalf("CollectWorkspace: %v", err)
	}

	wsB := t.TempDir()
	dbB, err := store.Open(filepath.Join(wsB, "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbB.Close() }) //nolint:errcheck // test teardown

	// Dry-run into empty workspace B: reports all additions, writes 0 files & 0 DB rows.
	rep, err := ApplyBundle(bundle, ApplyOptions{
		ConfigDir: wsB,
		DB:        dbB,
		DryRun:    true,
	})
	if err != nil {
		t.Fatalf("ApplyBundle(dry-run): %v", err)
	}
	if len(rep.Added) != 4 {
		t.Fatalf("dry-run Added = %v (len %d), want 4", rep.Added, len(rep.Added))
	}
	for _, rel := range []string{"projects.json", "schemas/p.yaml", "pipelines/p.magpie.yaml"} {
		if _, err := os.Stat(filepath.Join(wsB, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("dry-run created %s on disk", rel)
		}
	}
	rows, err := dbB.ExportSelectors("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("dry-run imported %d selector rows, want 0", len(rows))
	}

	// Real apply restores everything byte-identically.
	rep, err = ApplyBundle(bundle, ApplyOptions{
		ConfigDir: wsB,
		DB:        dbB,
		DryRun:    false,
	})
	if err != nil {
		t.Fatalf("ApplyBundle(real): %v", err)
	}
	if len(rep.Added) != 4 {
		t.Fatalf("real apply Added = %v, want 4", rep.Added)
	}
	gotSchema, err := os.ReadFile(filepath.Join(wsB, "schemas", "p.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotSchema, []byte(testSchemaYAML)) {
		t.Fatalf("restored schema mismatch: %q", string(gotSchema))
	}
	rows, err = dbB.ExportSelectors("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Domain != "shop.example.com" {
		t.Fatalf("restored selectors = %+v, want 1 row for shop.example.com", rows)
	}

	// Re-apply identical bundle -> all Unchanged.
	rep2, err := ApplyBundle(bundle, ApplyOptions{
		ConfigDir: wsB,
		DB:        dbB,
	})
	if err != nil {
		t.Fatalf("ApplyBundle(unchanged): %v", err)
	}
	if len(rep2.Unchanged) != 4 || len(rep2.Added) != 0 || len(rep2.Updated) != 0 || len(rep2.Skipped) != 0 {
		t.Fatalf("re-apply report = %+v, want 4 unchanged", rep2)
	}

	// Local edit: Overwrite=false skips, Overwrite=true updates.
	if err := os.WriteFile(filepath.Join(wsB, "projects.json"), []byte(`[{"id":"local"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	repSkip, err := ApplyBundle(bundle, ApplyOptions{
		ConfigDir: wsB,
		DB:        dbB,
		Overwrite: false,
	})
	if err != nil {
		t.Fatalf("ApplyBundle(skip): %v", err)
	}
	if !slices.Contains(repSkip.Skipped, "projects.json") {
		t.Fatalf("expected projects.json skipped, got %+v", repSkip)
	}
	repOver, err := ApplyBundle(bundle, ApplyOptions{
		ConfigDir: wsB,
		DB:        dbB,
		Overwrite: true,
	})
	if err != nil {
		t.Fatalf("ApplyBundle(overwrite): %v", err)
	}
	if !slices.Contains(repOver.Updated, "projects.json") {
		t.Fatalf("expected projects.json updated, got %+v", repOver)
	}
}

func TestApplyBundle_RejectsTamperedAndForbiddenZeroWrites(t *testing.T) {
	t.Parallel()

	wsA := t.TempDir()
	dbA, _ := seedWorkspace(t, wsA)
	validBundle, err := CollectWorkspace(CollectOptions{ConfigDir: wsA, DB: dbA})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Tampered SHA256 -> fails with 0 writes.
	tampered := &Bundle{
		Manifest: validBundle.Manifest,
		Files:    make(map[string][]byte, len(validBundle.Files)),
	}
	for k, v := range validBundle.Files {
		tampered.Files[k] = append([]byte(nil), v...)
	}
	tampered.Files["projects.json"] = []byte(`[{"id":"evil"}]`)

	wsB := t.TempDir()
	if _, err := ApplyBundle(tampered, ApplyOptions{ConfigDir: wsB}); err == nil {
		t.Fatal("expected tampered bundle to fail SHA256 check")
	}
	entries, err := os.ReadDir(wsB)
	if err != nil {
		t.Fatalf("read wsB: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("tampered bundle wrote files: %v", entries)
	}

	// 2. Forbidden file injected into manifest -> ErrSecretRefused, 0 writes.
	badData := []byte(`{"secret":"nope"}`)
	sum := sha256.Sum256(badData)
	badBundle := &Bundle{
		Manifest: Manifest{
			SchemaVersion: ManifestSchemaVersion,
			PushedAt:      "2026-12-29T00:00:00Z",
			Entries: []BundleEntry{{
				RelPath:   "keys.json",
				Kind:      "projects",
				SHA256:    hex.EncodeToString(sum[:]),
				SizeBytes: int64(len(badData)),
			}},
		},
		Files: map[string][]byte{"keys.json": badData},
	}
	if _, err := ApplyBundle(badBundle, ApplyOptions{ConfigDir: wsB}); !errors.Is(err, ErrSecretRefused) {
		t.Fatalf("forbidden bundle err = %v, want ErrSecretRefused", err)
	}

	// 3. Entry count cap (>2000) -> ErrInvalidBundle.
	tooMany := &Bundle{
		Manifest: Manifest{
			SchemaVersion: ManifestSchemaVersion,
			Entries:       make([]BundleEntry, 2001),
		},
		Files: map[string][]byte{},
	}
	if err := ValidateBundle(tooMany); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("ValidateBundle(2001 entries) err = %v, want ErrInvalidBundle", err)
	}
}

func TestSync_S3PushPullRoundTrip(t *testing.T) {
	t.Parallel()

	srv := newMockS3(t, "workspace-bucket")
	backend, err := NewS3Backend(S3Config{
		Endpoint:   srv.server.URL,
		Region:     "auto",
		Bucket:     "workspace-bucket",
		Prefix:     "team-sync/",
		AccessKey:  "AKIA-TEST",
		SecretKey:  "SECRET-TEST",
		PathStyle:  true,
		HTTPClient: srv.server.Client(),
	})
	if err != nil {
		t.Fatalf("NewS3Backend: %v", err)
	}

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

	// Dry-run push writes 0 remote objects.
	dryRep, err := backend.Push(t.Context(), bundleA, true)
	if err != nil {
		t.Fatalf("S3.Push(dry-run): %v", err)
	}
	if len(dryRep.Uploaded) != 4 || srv.putCount.Load() != 0 {
		t.Fatalf("dry-run push: uploaded=%v, putCount=%d, want 4 uploaded and 0 PUTs", dryRep.Uploaded, srv.putCount.Load())
	}

	// Real push uploads only allowlisted artifacts + manifest.json (0 forbidden files).
	pushRep, err := backend.Push(t.Context(), bundleA, false)
	if err != nil {
		t.Fatalf("S3.Push: %v", err)
	}
	if len(pushRep.Uploaded) != 4 {
		t.Fatalf("S3.Push uploaded = %v, want 4", pushRep.Uploaded)
	}
	for _, k := range srv.keys() {
		rel := strings.TrimPrefix(k, "team-sync/")
		if rel == ManifestFilename {
			continue
		}
		if IsForbiddenPath(rel) {
			t.Fatalf("forbidden file leaked to S3: %q", k)
		}
	}

	// Pull into empty Workspace B and verify identical restore.
	pulled, err := backend.Pull(t.Context())
	if err != nil {
		t.Fatalf("S3.Pull: %v", err)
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
			t.Fatalf("%s mismatch between Workspace A and B", rel)
		}
	}
	rowsA, err := dbA.ExportSelectors("", "")
	if err != nil {
		t.Fatal(err)
	}
	rowsB, err := dbB.ExportSelectors("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsA) != len(rowsB) || len(rowsB) != 1 || rowsA[0].Domain != rowsB[0].Domain {
		t.Fatalf("selector cache mismatch: A=%+v B=%+v", rowsA, rowsB)
	}

	// Secret tripwire on push: bundle containing secret prefix makes 0 additional PUTs.
	putsBefore := srv.putCount.Load()
	leaked := []byte("type: object\ndescription: sk-ant-api03-leak\n")
	leakedSum := sha256Hex(leaked)
	badBundle := &Bundle{
		Manifest: Manifest{
			SchemaVersion: ManifestSchemaVersion,
			PushedAt:      "2026-12-29T00:00:00Z",
			Entries: []BundleEntry{{
				RelPath:   "schemas/leaked.yaml",
				Kind:      "schema",
				SHA256:    leakedSum,
				SizeBytes: int64(len(leaked)),
			}},
		},
		Files: map[string][]byte{"schemas/leaked.yaml": leaked},
	}
	if _, err := backend.Push(t.Context(), badBundle, false); !errors.Is(err, ErrSecretRefused) {
		t.Fatalf("S3.Push(leaked) err = %v, want ErrSecretRefused", err)
	}
	if srv.putCount.Load() != putsBefore {
		t.Fatalf("secret-blocked push made %d PUTs, want 0", srv.putCount.Load()-putsBefore)
	}
}

func TestSync_RejectsEmbeddedGitCreds(t *testing.T) {
	t.Parallel()

	badCredRemotes := []string{
		"https://user:pass@github.com/org/repo.git",
		"http://token@git.example.com/team/ws.git",
		"https://ghp_1234567890abcdef@github.com/org/repo.git",
		"https://user:secret@gitlab.com/org/repo.git",
		"ssh://git:password@github.com/org/repo.git",
		"user:pass@github.com:org/repo.git",
	}
	for _, remote := range badCredRemotes {
		err := ValidateGitRemote(remote)
		if !errors.Is(err, ErrEmbeddedGitCreds) {
			t.Errorf("ValidateGitRemote(%q) err = %v, want ErrEmbeddedGitCreds", remote, err)
		}
		if _, err := NewGitBackend(GitConfig{Remote: remote, CacheDir: t.TempDir()}); !errors.Is(err, ErrEmbeddedGitCreds) {
			t.Errorf("NewGitBackend(%q) err = %v, want ErrEmbeddedGitCreds", remote, err)
		}
	}

	unsafeRemotes := []string{
		"--upload-pack=evil",
		"-oProxyCommand=evil",
		"ext::sh -c id",
		"EXT::sh -c id",
		"fd::17/foo",
	}
	for _, remote := range unsafeRemotes {
		if err := ValidateGitRemote(remote); err == nil {
			t.Errorf("ValidateGitRemote(%q) = nil, want error", remote)
		}
		if _, err := NewGitBackend(GitConfig{Remote: remote, CacheDir: t.TempDir()}); err == nil {
			t.Errorf("NewGitBackend(%q) = nil, want error", remote)
		}
	}

	goodRemotes := []string{
		"https://github.com/org/repo.git",
		"git@github.com:org/repo.git",
		"ssh://git@github.com/org/repo.git",
		"/tmp/local-bare-repo.git",
		"file:///tmp/local-bare-repo.git",
	}
	for _, remote := range goodRemotes {
		if err := ValidateGitRemote(remote); err != nil {
			t.Errorf("ValidateGitRemote(%q) unexpected error: %v", remote, err)
		}
	}
}

func TestNewGitBackend_BranchValidation(t *testing.T) {
	t.Parallel()

	for _, okBranch := range []string{"main", "release/v1.0", "team/v2.3.4"} {
		if _, err := NewGitBackend(GitConfig{
			Remote:   "https://github.com/org/repo.git",
			Branch:   okBranch,
			CacheDir: t.TempDir(),
		}); err != nil {
			t.Errorf("NewGitBackend(branch=%q) unexpected error: %v", okBranch, err)
		}
	}
	for _, badBranch := range []string{"a..b", "-bad", "bad branch", "a~1", "a^2", "a:b", "a?b", "a*b", "a[0]", `a\b`} {
		if _, err := NewGitBackend(GitConfig{
			Remote:   "https://github.com/org/repo.git",
			Branch:   badBranch,
			CacheDir: t.TempDir(),
		}); err == nil {
			t.Errorf("NewGitBackend(branch=%q) = nil, want error", badBranch)
		}
	}
}
