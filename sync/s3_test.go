package sync

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSigV4_SigningVector(t *testing.T) {
	t.Parallel()

	const (
		accessKey = "AKIAIOSFODNN7EXAMPLE"
		secretKey = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
		region    = "us-east-1"
		service   = "s3"
	)
	ts := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)

	t.Run("GET Object", func(t *testing.T) {
		t.Parallel()
		req, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Range", "bytes=0-9")
		SignRequest(req, EmptyPayloadSHA256, accessKey, secretKey, region, service, ts)

		wantAuth := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
		if got := req.Header.Get("Authorization"); got != wantAuth {
			t.Fatalf("Authorization =\n  %s\nwant\n  %s", got, wantAuth)
		}
		if got := req.Header.Get("X-Amz-Date"); got != "20130524T000000Z" {
			t.Fatalf("X-Amz-Date = %q, want 20130524T000000Z", got)
		}
		if got := req.Header.Get("X-Amz-Content-Sha256"); got != EmptyPayloadSHA256 {
			t.Fatalf("X-Amz-Content-Sha256 = %q, want %q", got, EmptyPayloadSHA256)
		}
	})

	t.Run("PUT Object with special URI char", func(t *testing.T) {
		t.Parallel()
		body := []byte("Welcome to Amazon S3.")
		payloadHash := sha256Hex(body)
		req, err := http.NewRequest(http.MethodPut, "https://examplebucket.s3.amazonaws.com/test$file.text", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Date", "Fri, 24 May 2013 00:00:00 GMT")
		req.Header.Set("x-amz-storage-class", "REDUCED_REDUNDANCY")
		SignRequest(req, payloadHash, accessKey, secretKey, region, service, ts)

		wantAuth := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class, Signature=98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"
		if got := req.Header.Get("Authorization"); got != wantAuth {
			t.Fatalf("Authorization =\n  %s\nwant\n  %s", got, wantAuth)
		}
	})

	t.Run("GET Bucket ListObjects query params", func(t *testing.T) {
		t.Parallel()
		req, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J", nil)
		if err != nil {
			t.Fatal(err)
		}
		SignRequest(req, EmptyPayloadSHA256, accessKey, secretKey, region, service, ts)

		wantAuth := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"
		if got := req.Header.Get("Authorization"); got != wantAuth {
			t.Fatalf("Authorization =\n  %s\nwant\n  %s", got, wantAuth)
		}
	})

	t.Run("GET Object strips default port 443 and 80", func(t *testing.T) {
		t.Parallel()
		req443, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com:443/test.txt", nil)
		if err != nil {
			t.Fatal(err)
		}
		req443.Header.Set("Range", "bytes=0-9")
		SignRequest(req443, EmptyPayloadSHA256, accessKey, secretKey, region, service, ts)

		wantAuth := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
		if got := req443.Header.Get("Authorization"); got != wantAuth {
			t.Fatalf("https :443 Authorization =\n  %s\nwant\n  %s", got, wantAuth)
		}

		reqHTTP, err := http.NewRequest(http.MethodGet, "http://examplebucket.s3.amazonaws.com/test.txt", nil)
		if err != nil {
			t.Fatal(err)
		}
		reqHTTP80, err := http.NewRequest(http.MethodGet, "http://examplebucket.s3.amazonaws.com:80/test.txt", nil)
		if err != nil {
			t.Fatal(err)
		}
		SignRequest(reqHTTP, EmptyPayloadSHA256, accessKey, secretKey, region, service, ts)
		SignRequest(reqHTTP80, EmptyPayloadSHA256, accessKey, secretKey, region, service, ts)
		if reqHTTP80.Header.Get("Authorization") != reqHTTP.Header.Get("Authorization") {
			t.Fatalf("http :80 Authorization = %s, want %s", reqHTTP80.Header.Get("Authorization"), reqHTTP.Header.Get("Authorization"))
		}
	})
}

type mockS3 struct {
	mu           stdsync.Mutex
	objects      map[string][]byte
	lastListPath string
	putCount     atomic.Int64
	delCount     atomic.Int64
	failPut      atomic.Bool
	maxKeys      int
	server       *httptest.Server
}

func newMockS3(t *testing.T, bucket string) *mockS3 {
	t.Helper()
	m := &mockS3{
		objects: make(map[string][]byte),
		maxKeys: 1000,
	}
	bucketPrefix := "/" + bucket
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify SigV4 headers are present on every request.
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=") || !strings.Contains(auth, "Signature=") {
			http.Error(w, "missing or invalid SigV4 Authorization", http.StatusForbidden)
			return
		}
		if r.Header.Get("X-Amz-Date") == "" || r.Header.Get("X-Amz-Content-Sha256") == "" {
			http.Error(w, "missing x-amz headers", http.StatusForbidden)
			return
		}

		if !strings.HasPrefix(r.URL.Path, bucketPrefix) {
			http.Error(w, "NoSuchBucket", http.StatusNotFound)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, bucketPrefix)
		key = strings.TrimPrefix(key, "/")

		// ListObjectsV2 — real S3 requires bucket root path (key == "").
		if r.Method == http.MethodGet && key == "" && r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			token := r.URL.Query().Get("continuation-token")
			m.mu.Lock()
			m.lastListPath = r.URL.Path
			var matched []string
			for k := range m.objects {
				if strings.HasPrefix(k, prefix) {
					matched = append(matched, k)
				}
			}
			m.mu.Unlock()
			sort.Strings(matched)

			start := 0
			if token != "" {
				for i, k := range matched {
					if k == token {
						start = i
						break
					}
				}
			}
			end := len(matched)
			truncated := false
			nextToken := ""
			if end-start > m.maxKeys {
				end = start + m.maxKeys
				truncated = true
				nextToken = matched[end]
			}
			type contentItem struct {
				Key string `xml:"Key"`
			}
			type listResult struct {
				XMLName               xml.Name      `xml:"ListBucketResult"`
				IsTruncated           bool          `xml:"IsTruncated"`
				NextContinuationToken string        `xml:"NextContinuationToken,omitempty"`
				Contents              []contentItem `xml:"Contents"`
			}
			res := listResult{
				IsTruncated:           truncated,
				NextContinuationToken: nextToken,
			}
			for _, k := range matched[start:end] {
				res.Contents = append(res.Contents, contentItem{Key: k})
			}
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(res) //nolint:errcheck // httptest local response
			return
		}

		switch r.Method {
		case http.MethodPut:
			if m.failPut.Load() {
				http.Error(w, "InternalError", http.StatusInternalServerError)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.objects[key] = data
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
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data) //nolint:errcheck // httptest local response

		case http.MethodDelete:
			m.mu.Lock()
			delete(m.objects, key)
			m.mu.Unlock()
			m.delCount.Add(1)
			w.WriteHeader(http.StatusNoContent)

		default:
			http.Error(w, "MethodNotAllowed", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockS3) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.objects))
	for k := range m.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestS3Backend_ListGetPutDelete(t *testing.T) {
	t.Parallel()

	srv := newMockS3(t, "magpie-test")
	srv.maxKeys = 2 // force ListObjectsV2 pagination

	const (
		ak = "AKIA-UNIT-ACCESS-999"
		sk = "SECRET-UNIT-KEY-999"
	)

	backend, err := NewS3Backend(S3Config{
		Endpoint:   srv.server.URL,
		Region:     "auto",
		Bucket:     "magpie-test",
		Prefix:     "ws-a",
		AccessKey:  ak,
		SecretKey:  sk,
		PathStyle:  true,
		HTTPClient: srv.server.Client(),
	})
	if err != nil {
		t.Fatalf("NewS3Backend: %v", err)
	}

	ctx := t.Context()
	// Verify Put + Get + paginated List + Delete.
	files := map[string]string{
		"projects.json":           `[{"id":"1"}]`,
		"schemas/p.yaml":          `type: object`,
		"pipelines/a.magpie.yaml": `version: 1`,
	}
	for k, v := range files {
		if err := backend.Put(ctx, k, []byte(v)); err != nil {
			t.Fatalf("Put(%s): %v", k, err)
		}
	}

	listed, err := backend.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	srv.mu.Lock()
	gotListPath := srv.lastListPath
	srv.mu.Unlock()
	if gotListPath != "/magpie-test" {
		t.Fatalf("List request path = %q, want /magpie-test (prefix must only be in query)", gotListPath)
	}
	wantListed := []string{"pipelines/a.magpie.yaml", "projects.json", "schemas/p.yaml"}
	if strings.Join(listed, ",") != strings.Join(wantListed, ",") {
		t.Fatalf("List() = %v, want %v", listed, wantListed)
	}

	got, err := backend.Get(ctx, "projects.json")
	if err != nil {
		t.Fatalf("Get(projects.json): %v", err)
	}
	if string(got) != files["projects.json"] {
		t.Fatalf("Get = %q, want %q", string(got), files["projects.json"])
	}

	if err := backend.Delete(ctx, "schemas/p.yaml"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := backend.Get(ctx, "schemas/p.yaml"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get(deleted) err = %v, want os.ErrNotExist", err)
	}

	// Error paths must NEVER embed AccessKey or SecretKey.
	srv.failPut.Store(true)
	err = backend.Put(ctx, "fail.json", []byte(`{}`))
	if err == nil {
		t.Fatal("expected Put error when server returns 500")
	}
	if strings.Contains(err.Error(), ak) || strings.Contains(err.Error(), sk) {
		t.Fatalf("S3 error leaked credentials: %v", err)
	}
}

func TestS3Backend_SecurityAndHardening(t *testing.T) {
	t.Parallel()

	t.Run("requires https for non-loopback endpoints", func(t *testing.T) {
		t.Parallel()
		if _, err := NewS3Backend(S3Config{
			Endpoint:  "http://s3.example.com",
			Bucket:    "b",
			AccessKey: "ak",
			SecretKey: "sk",
		}); err == nil {
			t.Fatal("expected error for non-loopback http:// endpoint")
		}
		for _, ep := range []string{
			"http://localhost:9000",
			"http://127.0.0.1:9000",
			"http://[::1]:9000",
			"https://s3.example.com",
		} {
			b, err := NewS3Backend(S3Config{
				Endpoint:  ep,
				Bucket:    "b",
				AccessKey: "ak",
				SecretKey: "sk",
			})
			if err != nil {
				t.Errorf("NewS3Backend(%q) unexpected error: %v", ep, err)
				continue
			}
			if b.client.CheckRedirect == nil {
				t.Errorf("NewS3Backend(%q) default client missing CheckRedirect", ep)
			} else if got := b.client.CheckRedirect(nil, nil); !errors.Is(got, http.ErrUseLastResponse) {
				t.Errorf("CheckRedirect = %v, want http.ErrUseLastResponse", got)
			}
		}
	})

	t.Run("List errors when still truncated after max pages", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken><Contents><Key>p/a.json</Key></Contents></ListBucketResult>`)) //nolint:errcheck // httptest local
		}))
		t.Cleanup(srv.Close)

		b, err := NewS3Backend(S3Config{
			Endpoint:   srv.URL,
			Bucket:     "b",
			Prefix:     "p/",
			AccessKey:  "ak",
			SecretKey:  "sk",
			PathStyle:  true,
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.List(t.Context()); err == nil {
			t.Fatal("List() = nil on permanently truncated listing, want error")
		}
	})

	t.Run("Push refuses corrupt or incompatible remote manifest", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			body string
		}{
			{"corrupt json", "{not-json"},
			{"future schema version", `{"schema_version":99,"entries":[]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := newMockS3(t, "b")
				srv.mu.Lock()
				srv.objects["ws/"+ManifestFilename] = []byte(tc.body)
				srv.mu.Unlock()

				b, err := NewS3Backend(S3Config{
					Endpoint:   srv.server.URL,
					Bucket:     "b",
					Prefix:     "ws/",
					AccessKey:  "ak",
					SecretKey:  "sk",
					PathStyle:  true,
					HTTPClient: srv.server.Client(),
				})
				if err != nil {
					t.Fatal(err)
				}
				data := []byte(`[{"id":"1"}]`)
				bundle := &Bundle{
					Manifest: Manifest{
						SchemaVersion: ManifestSchemaVersion,
						PushedAt:      "2026-12-30T00:00:00Z",
						Entries: []BundleEntry{{
							RelPath:   "projects.json",
							Kind:      "projects",
							SHA256:    sha256Hex(data),
							SizeBytes: int64(len(data)),
						}},
					},
					Files: map[string][]byte{"projects.json": data},
				}
				if _, err := b.Push(t.Context(), bundle, false); !errors.Is(err, ErrInvalidBundle) {
					t.Fatalf("Push err = %v, want ErrInvalidBundle", err)
				}
				if srv.putCount.Load() != 0 {
					t.Fatalf("Push overwrote remote with %d PUTs, want 0", srv.putCount.Load())
				}
			})
		}
	})

	t.Run("Pull rejects manifest exceeding maxBundleEntries", func(t *testing.T) {
		t.Parallel()
		srv := newMockS3(t, "b")
		entries := make([]BundleEntry, 2001)
		for i := range entries {
			entries[i] = BundleEntry{
				RelPath: "schemas/s.json",
				Kind:    "schema",
				SHA256:  EmptyPayloadSHA256,
			}
		}
		var buf bytes.Buffer
		buf.WriteString(`{"schema_version":1,"entries":[`)
		for i := range entries {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.WriteString(`{"rel_path":"schemas/s.json","kind":"schema","sha256":"` + EmptyPayloadSHA256 + `"}`)
		}
		buf.WriteString(`]}`)
		srv.mu.Lock()
		srv.objects["ws/"+ManifestFilename] = buf.Bytes()
		srv.mu.Unlock()

		b, err := NewS3Backend(S3Config{
			Endpoint:   srv.server.URL,
			Bucket:     "b",
			Prefix:     "ws/",
			AccessKey:  "ak",
			SecretKey:  "sk",
			PathStyle:  true,
			HTTPClient: srv.server.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Pull(t.Context()); !errors.Is(err, ErrInvalidBundle) {
			t.Fatalf("Pull(2001 entries) err = %v, want ErrInvalidBundle", err)
		}
	})

	t.Run("Pull rejects manifest exceeding maxBundleTotalBytes", func(t *testing.T) {
		t.Parallel()
		srv := newMockS3(t, "b")
		// 6 entries * 50 MiB = 300 MiB > 256 MiB total cap.
		var buf bytes.Buffer
		buf.WriteString(`{"schema_version":1,"entries":[`)
		for i := range 6 {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.WriteString(`{"rel_path":"schemas/s` + string(rune('0'+i)) + `.json","kind":"schema","sha256":"` + EmptyPayloadSHA256 + `","size_bytes":52428800}`)
		}
		buf.WriteString(`]}`)
		srv.mu.Lock()
		srv.objects["ws/"+ManifestFilename] = buf.Bytes()
		srv.mu.Unlock()

		b, err := NewS3Backend(S3Config{
			Endpoint:   srv.server.URL,
			Bucket:     "b",
			Prefix:     "ws/",
			AccessKey:  "ak",
			SecretKey:  "sk",
			PathStyle:  true,
			HTTPClient: srv.server.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Pull(t.Context()); !errors.Is(err, ErrInvalidBundle) {
			t.Fatalf("Pull(>256MiB) err = %v, want ErrInvalidBundle", err)
		}
	})
}
