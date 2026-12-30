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
}

type mockS3 struct {
	mu       stdsync.Mutex
	objects  map[string][]byte
	putCount atomic.Int64
	delCount atomic.Int64
	failPut  atomic.Bool
	maxKeys  int
	server   *httptest.Server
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

		// ListObjectsV2
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			token := r.URL.Query().Get("continuation-token")
			m.mu.Lock()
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
