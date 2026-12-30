package cli

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/selector"
	msync "github.com/motherlodelab/magpie/sync"
	"github.com/zalando/go-keyring"
)

type cliMockS3 struct {
	mu       sync.Mutex
	objects  map[string][]byte
	putCount atomic.Int64
	server   *httptest.Server
}

func newCLIMockS3(t *testing.T, bucket string) *cliMockS3 {
	t.Helper()
	m := &cliMockS3{objects: make(map[string][]byte)}
	prefix := "/" + bucket
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=") {
			http.Error(w, "missing SigV4", http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.Error(w, "NoSuchBucket", http.StatusNotFound)
			return
		}
		key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, prefix), "/")

		if r.Method == http.MethodGet && key == "" && r.URL.Query().Get("list-type") == "2" {
			p := r.URL.Query().Get("prefix")
			m.mu.Lock()
			var matched []string
			for k := range m.objects {
				if strings.HasPrefix(k, p) {
					matched = append(matched, k)
				}
			}
			m.mu.Unlock()
			sort.Strings(matched)
			type content struct {
				Key string `xml:"Key"`
			}
			type res struct {
				XMLName  xml.Name  `xml:"ListBucketResult"`
				Contents []content `xml:"Contents"`
			}
			out := res{}
			for _, k := range matched {
				out.Contents = append(out.Contents, content{Key: k})
			}
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(out) //nolint:errcheck // httptest local response
			return
		}

		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.objects[key] = body
			m.mu.Unlock()
			m.putCount.Add(1)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			m.mu.Lock()
			data, ok := m.objects[key]
			m.mu.Unlock()
			if !ok {
				http.Error(w, "NoSuchKey", http.StatusNotFound)
				return
			}
			_, _ = w.Write(data) //nolint:errcheck // httptest local response
		case http.MethodDelete:
			m.mu.Lock()
			delete(m.objects, key)
			m.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *cliMockS3) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.objects))
	for k := range m.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func runSyncCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	t.Cleanup(resetGlobals)
	resetGlobals()
	root := rootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	code, _ := executeFor(root) //nolint:errcheck // error printed by exitFor; exit code asserted by caller
	return code, stdout.String(), stderr.String()
}

func TestSyncCmd_PushPullAndSecretBlock(t *testing.T) {
	keyring.MockInit()
	t.Setenv(msync.EnvS3AccessKey, "")
	t.Setenv(msync.EnvS3SecretKey, "")
	if err := msync.SaveS3Credentials("AKIA-CLI-TEST", "SECRET-CLI-TEST"); err != nil {
		t.Fatalf("SaveS3Credentials: %v", err)
	}

	s3Srv := newCLIMockS3(t, "magpie-cli-sync")

	// Seed Workspace A.
	wsA := t.TempDir()
	cfgA := filepath.Join(wsA, "config.yaml")
	dbAPath := filepath.Join(wsA, "cache.db")
	mustWrite := func(base, rel, content string) {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Forbidden files (must NEVER be uploaded).
	mustWrite(wsA, "keys.json", `{"openai":"sk-never-upload-123456"}`)
	mustWrite(wsA, "profiles.json", `{"default":{"cookie":"sid=abc"}}`)
	mustWrite(wsA, "sessions.json", `{"cookies":[]}`)
	mustWrite(wsA, "webhooks.json", `[{"secret":"whsec_never123456"}]`)
	mustWrite(wsA, "desktop.json", `{"licence":"mgp_never123456"}`)
	mustWrite(wsA, ".env", `MAGPIE_API_KEY=sk-ant-never123456`)

	// Portable workspace artifacts.
	mustWrite(wsA, "projects.json", `[{"id":"p1","name":"Tracker"}]`)
	mustWrite(wsA, "schemas/product.yaml", "type: object\nproperties:\n  name:\n    type: string\n")
	mustWrite(wsA, "pipelines/crawl.magpie.yaml", "version: 1\nkind: pipeline\nname: Crawl\nsteps:\n  - id: src\n    type: source\n    config:\n      mode: map\n      url: https://example.com\n  - id: ext\n    type: extract\n    config:\n      format: markdown\n  - id: out\n    type: sink\n    config:\n      format: jsonl\n      out: ./out.jsonl\n")

	dbA := mustOpenDB(t, dbAPath)
	selDoc := selector.SelectorDoc{
		Domain:        "example.com",
		SchemaHash:    "hash001",
		EngineVersion: 3,
		SamplesUsed:   3,
		SynthesizedAt: "2026-12-29T00:00:00Z",
		Fields: map[string]selector.FieldSelector{
			"name": {Type: "css", Expr: "h1.title"},
		},
	}
	selRaw, err := json.Marshal(selDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbA.PutSelectors(selDoc.Domain, selDoc.SchemaHash, string(selRaw), selDoc.SamplesUsed); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run push: 0 PUTs to S3.
	code, out, _ := runSyncCLI(t,
		"--config", cfgA, "--cache-db", dbAPath,
		"sync", "push",
		"--target", "s3",
		"--bucket", "magpie-cli-sync",
		"--endpoint", s3Srv.server.URL,
		"--region", "auto",
		"--prefix", "ws/",
		"--path-style",
		"--dry-run",
		"--json",
	)
	if code != 0 {
		t.Fatalf("dry-run push exit = %d, want 0 (out=%s)", code, out)
	}
	if s3Srv.putCount.Load() != 0 {
		t.Fatalf("dry-run push made %d PUTs, want 0", s3Srv.putCount.Load())
	}

	// 2. Real push: uploads allowlisted entries, 0 forbidden files.
	code, out, _ = runSyncCLI(t,
		"--config", cfgA, "--cache-db", dbAPath,
		"sync", "push",
		"--target", "s3",
		"--bucket", "magpie-cli-sync",
		"--endpoint", s3Srv.server.URL,
		"--region", "auto",
		"--prefix", "ws/",
		"--path-style",
		"--json",
	)
	if code != 0 {
		t.Fatalf("push exit = %d, want 0 (out=%s)", code, out)
	}
	var pushRep msync.PushReport
	if err := json.Unmarshal([]byte(out), &pushRep); err != nil {
		t.Fatalf("unmarshal push JSON: %v (out=%q)", err, out)
	}
	if len(pushRep.Uploaded) != 4 {
		t.Fatalf("push uploaded = %v, want 4", pushRep.Uploaded)
	}
	for _, k := range s3Srv.keys() {
		rel := strings.TrimPrefix(k, "ws/")
		if rel != msync.ManifestFilename && msync.IsForbiddenPath(rel) {
			t.Fatalf("forbidden file uploaded to S3: %q", k)
		}
	}

	// 3. Status command reports recorded push & local entry count.
	code, out, _ = runSyncCLI(t,
		"--config", cfgA, "--cache-db", dbAPath,
		"sync", "status", "--json",
	)
	if code != 0 {
		t.Fatalf("status exit = %d, want 0 (out=%s)", code, out)
	}
	var statusObj map[string]any
	if err := json.Unmarshal([]byte(out), &statusObj); err != nil {
		t.Fatalf("unmarshal status JSON: %v (out=%q)", err, out)
	}
	if statusObj["target"] != "s3" || statusObj["last_push_at"] == "" {
		t.Fatalf("unexpected status JSON: %+v", statusObj)
	}

	// 4. Dry-run pull into Workspace B -> 0 writes.
	wsB := t.TempDir()
	cfgB := filepath.Join(wsB, "config.yaml")
	dbBPath := filepath.Join(wsB, "cache.db")
	code, out, _ = runSyncCLI(t,
		"--config", cfgB, "--cache-db", dbBPath,
		"sync", "pull",
		"--target", "s3",
		"--bucket", "magpie-cli-sync",
		"--endpoint", s3Srv.server.URL,
		"--region", "auto",
		"--prefix", "ws/",
		"--path-style",
		"--dry-run",
		"--json",
	)
	if code != 0 {
		t.Fatalf("dry-run pull exit = %d, want 0 (out=%s)", code, out)
	}
	if _, err := os.Stat(filepath.Join(wsB, "projects.json")); !os.IsNotExist(err) {
		t.Fatalf("dry-run pull wrote projects.json to Workspace B")
	}

	// 5. Real pull into Workspace B restores all files & selectors.
	code, out, _ = runSyncCLI(t,
		"--config", cfgB, "--cache-db", dbBPath,
		"sync", "pull",
		"--target", "s3",
		"--bucket", "magpie-cli-sync",
		"--endpoint", s3Srv.server.URL,
		"--region", "auto",
		"--prefix", "ws/",
		"--path-style",
		"--on-conflict", "overwrite",
		"--json",
	)
	if code != 0 {
		t.Fatalf("pull exit = %d, want 0 (out=%s)", code, out)
	}
	var pullRep msync.ApplyReport
	if err := json.Unmarshal([]byte(out), &pullRep); err != nil {
		t.Fatalf("unmarshal pull JSON: %v (out=%q)", err, out)
	}
	if len(pullRep.Added) != 4 {
		t.Fatalf("pull added = %v, want 4", pullRep.Added)
	}
	dbB := mustOpenDB(t, dbBPath)
	rowsB, err := dbB.ExportSelectors("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsB) != 1 || rowsB[0].Domain != "example.com" {
		t.Fatalf("Workspace B selectors = %+v, want example.com", rowsB)
	}

	// 6. Secret-prefix tripwire aborts push with exit 2 and 0 additional PUTs.
	putsBefore := s3Srv.putCount.Load()
	mustWrite(wsA, "schemas/product.yaml", "type: object\ndescription: sk-ant-testsecret123\n")
	code, _, _ = runSyncCLI(t,
		"--config", cfgA, "--cache-db", dbAPath,
		"sync", "push",
		"--target", "s3",
		"--bucket", "magpie-cli-sync",
		"--endpoint", s3Srv.server.URL,
		"--region", "auto",
		"--prefix", "ws/",
		"--path-style",
	)
	if code != 2 {
		t.Fatalf("secret-blocked push exit = %d, want 2", code)
	}
	if s3Srv.putCount.Load() != putsBefore {
		t.Fatalf("secret-blocked push made %d PUTs, want 0", s3Srv.putCount.Load()-putsBefore)
	}

	// 7. Embedded git credentials rejected with exit 2.
	code, _, _ = runSyncCLI(t,
		"--config", cfgA, "--cache-db", dbAPath,
		"sync", "push",
		"--target", "git",
		"--remote", "https://user:pass@github.com/org/repo.git",
	)
	if code != 2 {
		t.Fatalf("embedded git creds exit = %d, want 2", code)
	}
}
