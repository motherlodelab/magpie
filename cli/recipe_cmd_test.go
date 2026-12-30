package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/registry"
)

const testRegistryRecipeV1 = `version: 1
kind: pipeline
name: Docs to RAG Corpus
description: Map docs and output markdown JSONL.
vars:
  site: https://docs.example.com
steps:
  - id: discover
    type: source
    config:
      mode: map
      url: ${site}
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: sink
    type: sink
    config:
      format: jsonl
      out: docs.jsonl
`

const testRegistryRecipeV2 = `version: 1
kind: pipeline
name: Docs to RAG Corpus v2
description: Updated pipeline version.
vars:
  site: https://docs.example.com/v2
steps:
  - id: discover
    type: source
    config:
      mode: map
      url: ${site}
  - id: extract
    type: extract
    config:
      format: markdown
      render: static
  - id: sink
    type: sink
    config:
      format: jsonl
      out: docs-v2.jsonl
`

func newTestRecipeRegistry(t *testing.T, slug string, body []byte, expectedSHA string) string {
	t.Helper()
	if expectedSHA == "" {
		expectedSHA = testSHA256Hex(body)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			idx := registry.Index{
				SchemaVersion: 1,
				GeneratedAt:   "2026-12-29T00:00:00Z",
				BaseURL:       srv.URL,
				Recipes: []registry.RecipeEntry{
					{
						ID:               slug,
						Slug:             slug,
						Kind:             "pipeline",
						Title:            "Docs to RAG Corpus",
						Description:      "Map documentation and chunk Markdown to JSONL.",
						License:          "MIT",
						Author:           "motherlodelab",
						Tags:             []string{"rag", "docs"},
						Path:             "recipes/" + slug + ".magpie.yaml",
						SHA256:           expectedSHA,
						SizeBytes:        int64(len(body)),
						MagpieMinVersion: "0.6.0",
						UpdatedAt:        "2026-12-29T00:00:00Z",
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(idx) //nolint:errcheck // httptest local
		case "/recipes/" + slug + ".magpie.yaml":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write(body) //nolint:errcheck // httptest local
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/index.json"
}

func TestRecipeCmd_SearchAndInstall(t *testing.T) {
	t.Cleanup(resetGlobals)
	enableInsecureRegistryForTest(t)

	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", "")

	body := []byte(testRegistryRecipeV1)
	indexURL := newTestRecipeRegistry(t, "docs-to-rag", body, "")

	// Search --json
	resetGlobals()
	root := rootCmd()
	var searchOut bytes.Buffer
	root.SetOut(&searchOut)
	root.SetArgs([]string{"recipe", "search", "rag", "--registry", indexURL, "--json"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("recipe search failed: code=%d err=%v", code, err)
	}
	var found []registry.RecipeEntry
	if err := json.Unmarshal(searchOut.Bytes(), &found); err != nil {
		t.Fatalf("unmarshal recipe search json: %v\nraw=%s", err, searchOut.String())
	}
	if len(found) != 1 || found[0].Slug != "docs-to-rag" {
		t.Fatalf("recipe search = %+v, want docs-to-rag", found)
	}

	// Install into default <configDir>/pipelines/<slug>.magpie.yaml
	resetGlobals()
	root = rootCmd()
	var installOut bytes.Buffer
	root.SetOut(&installOut)
	root.SetArgs([]string{"recipe", "install", "docs-to-rag", "--registry", indexURL, "--json"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("recipe install failed: code=%d err=%v", code, err)
	}
	var res struct {
		Slug   string `json:"slug"`
		Kind   string `json:"kind"`
		Path   string `json:"path"`
		Bytes  int    `json:"bytes"`
		DryRun bool   `json:"dry_run"`
	}
	if err := json.Unmarshal(installOut.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal recipe install json: %v\nraw=%s", err, installOut.String())
	}
	wantPath := filepath.Join(dir, "magpie", "pipelines", "docs-to-rag.magpie.yaml")
	if res.Slug != "docs-to-rag" || res.Kind != "pipeline" || res.Path != wantPath || res.Bytes != len(body) || res.DryRun {
		t.Errorf("recipe install result = %+v, want path=%s bytes=%d", res, wantPath, len(body))
	}
	gotBytes, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read installed recipe: %v", err)
	}
	if !bytes.Equal(gotBytes, body) {
		t.Errorf("installed recipe bytes mismatch")
	}

	// Tampered recipe writes 0 files.
	tampered := append([]byte(nil), body...)
	tampered[len(tampered)-3] ^= 0x01
	tamperedURL := newTestRecipeRegistry(t, "tampered-rag", tampered, testSHA256Hex(body))
	tamperedOut := filepath.Join(dir, "tampered.magpie.yaml")

	resetGlobals()
	root = rootCmd()
	root.SetArgs([]string{"recipe", "install", "tampered-rag", "--registry", tamperedURL, "--out", tamperedOut})
	code, err := executeFor(root)
	if !errors.Is(err, registry.ErrDigestMismatch) || code == 0 {
		t.Fatalf("tampered recipe install = code %d err %v, want ErrDigestMismatch", code, err)
	}
	if _, statErr := os.Stat(tamperedOut); !os.IsNotExist(statErr) {
		t.Fatalf("tampered recipe created file at %s", tamperedOut)
	}
}

func TestRecipeInstall_AtomicAndNoOverwrite(t *testing.T) {
	t.Cleanup(resetGlobals)
	enableInsecureRegistryForTest(t)

	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", "")

	outPath := filepath.Join(dir, "custom", "docs-to-rag.magpie.yaml")
	v1 := []byte(testRegistryRecipeV1)
	v2 := []byte(testRegistryRecipeV2)

	urlV1 := newTestRecipeRegistry(t, "docs-to-rag", v1, "")
	urlV2 := newTestRecipeRegistry(t, "docs-to-rag", v2, "")

	// First install creates file with 0o600 permissions.
	resetGlobals()
	root := rootCmd()
	root.SetArgs([]string{"recipe", "install", "docs-to-rag", "--registry", urlV1, "--out", outPath})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("initial recipe install failed: code=%d err=%v", code, err)
	}
	fi, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("stat installed recipe: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("installed recipe perm = %04o, want 0600", fi.Mode().Perm())
	}

	// Second install without --force must refuse overwrite and keep v1 intact.
	resetGlobals()
	root = rootCmd()
	root.SetArgs([]string{"recipe", "install", "docs-to-rag", "--registry", urlV2, "--out", outPath})
	code, err := executeFor(root)
	if err == nil || code != 2 || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("overwrite without --force = code %d err %v, want exit 2 already exists", code, err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read after refused overwrite: %v", err)
	}
	if !bytes.Equal(got, v1) {
		t.Fatal("refused overwrite mutated existing file")
	}

	// Third install with --force overwrites atomically with v2 and keeps 0o600.
	resetGlobals()
	root = rootCmd()
	root.SetArgs([]string{"recipe", "install", "docs-to-rag", "--registry", urlV2, "--out", outPath, "--force"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("forced recipe install failed: code=%d err=%v", code, err)
	}
	got, err = os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read after forced overwrite: %v", err)
	}
	if !bytes.Equal(got, v2) {
		t.Fatal("forced overwrite did not update content to v2")
	}
	fi, err = os.Stat(outPath)
	if err != nil {
		t.Fatalf("stat after forced overwrite: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("overwritten recipe perm = %04o, want 0600", fi.Mode().Perm())
	}
}

func TestRecipeInstall_DryRunZeroWrites(t *testing.T) {
	t.Cleanup(resetGlobals)
	enableInsecureRegistryForTest(t)

	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", "")

	outPath := filepath.Join(dir, "never-created", "docs-to-rag.magpie.yaml")
	body := []byte(testRegistryRecipeV1)
	indexURL := newTestRecipeRegistry(t, "docs-to-rag", body, "")

	resetGlobals()
	root := rootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"recipe", "install", "docs-to-rag", "--registry", indexURL, "--out", outPath, "--dry-run"})
	if code, err := executeFor(root); err != nil || code != 0 {
		t.Fatalf("recipe install --dry-run failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(out.String(), "dry-run") || !strings.Contains(out.String(), outPath) {
		t.Errorf("dry-run output = %q, want dry-run and %s", out.String(), outPath)
	}
	if _, err := os.Stat(filepath.Dir(outPath)); !os.IsNotExist(err) {
		t.Fatalf("--dry-run created parent directory %s", filepath.Dir(outPath))
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("--dry-run created file %s", outPath)
	}
}

func TestValidRecipeSlug_RejectsLeadingDot(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", ".", "..", ".hidden", ".env", "..foo"} {
		if validRecipeSlug(bad) {
			t.Errorf("validRecipeSlug(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"docs-to-rag", "shop.example", "v1_2.3"} {
		if !validRecipeSlug(good) {
			t.Errorf("validRecipeSlug(%q) = false, want true", good)
		}
	}
}
