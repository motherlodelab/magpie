package sync

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// EmptyPayloadSHA256 is the lowercase hex SHA-256 digest of an empty body.
const EmptyPayloadSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

const (
	s3ServiceName  = "s3"
	maxS3ListPages = 1000
)

// Backend is the low-level object storage seam for workspace sync backends.
type Backend interface {
	List(ctx context.Context) ([]string, error)
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, data []byte) error
	Delete(ctx context.Context, key string) error
}

// S3Config configures the zero-dependency SigV4 S3/R2 backend.
type S3Config struct {
	Endpoint   string
	Region     string
	Bucket     string
	Prefix     string
	AccessKey  string
	SecretKey  string
	PathStyle  bool
	HTTPClient *http.Client
}

// S3Backend syncs workspace bundles against AWS S3, Cloudflare R2, MinIO,
// Backblaze B2, or any S3-compatible object store using stdlib net/http + SigV4.
type S3Backend struct {
	cfg      S3Config
	endpoint *url.URL
	client   *http.Client
	now      func() time.Time
}

var _ Backend = (*S3Backend)(nil)

// NewS3Backend validates cfg and constructs an S3Backend.
func NewS3Backend(cfg S3Config) (*S3Backend, error) {
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	if cfg.Bucket == "" {
		return nil, errors.New("sync: s3 bucket is required")
	}
	if strings.ContainsAny(cfg.Bucket, "/\\ \t\r\n") {
		return nil, fmt.Errorf("sync: invalid s3 bucket name %q", cfg.Bucket)
	}
	cfg.AccessKey = strings.TrimSpace(cfg.AccessKey)
	cfg.SecretKey = strings.TrimSpace(cfg.SecretKey)
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, fmt.Errorf("%w: set %s/%s or store in OS keyring", ErrMissingS3Credentials, EnvS3AccessKey, EnvS3SecretKey)
	}
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.Region = strings.TrimSpace(cfg.Region)
	if cfg.Region == "" {
		if strings.Contains(strings.ToLower(cfg.Endpoint), "r2.cloudflarestorage.com") {
			cfg.Region = "auto"
		} else {
			cfg.Region = "us-east-1"
		}
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = fmt.Sprintf("https://s3.%s.amazonaws.com", cfg.Region)
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("sync: invalid s3 endpoint %q", cfg.Endpoint)
	}
	if u.User != nil {
		return nil, errors.New("sync: s3 endpoint must not contain embedded userinfo")
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return nil, fmt.Errorf("sync: s3 endpoint %q requires https for non-loopback hosts", cfg.Endpoint)
	}
	u.Path = strings.TrimRight(u.Path, "/")

	cfg.Prefix = strings.TrimLeft(strings.TrimSpace(cfg.Prefix), "/")
	if cfg.Prefix != "" && !strings.HasSuffix(cfg.Prefix, "/") {
		cfg.Prefix += "/"
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	return &S3Backend{
		cfg:      cfg,
		endpoint: u,
		client:   client,
		now:      time.Now,
	}, nil
}

// SignRequest signs req in place using AWS Signature Version 4
// (AWS4-HMAC-SHA256). Pure function — deterministic for a given now timestamp.
func SignRequest(req *http.Request, payloadHash, accessKey, secretKey, region, service string, now time.Time) {
	if payloadHash == "" {
		payloadHash = EmptyPayloadSHA256
	}
	utc := now.UTC()
	amzDate := utc.Format("20060102T150405Z")
	dateStamp := utc.Format("20060102")

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	host = stripDefaultPort(host, req.URL.Scheme)

	canonURI := canonicalURI(req.URL.Path)
	canonQuery := canonicalQueryString(req.URL.RawQuery)
	canonHeaders, signedHeaders := canonicalHeadersAndSigned(req.Header, host)

	canonReq := strings.Join([]string{
		req.Method,
		canonURI,
		canonQuery,
		canonHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	credScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credScope,
		sha256Hex([]byte(canonReq)),
	}, "\n")

	signingKey := deriveSigningKey(secretKey, dateStamp, region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, credScope, signedHeaders, signature)
	req.Header.Set("Authorization", auth)
}

func deriveSigningKey(secretKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretKey), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(msg)
	return mac.Sum(nil)
}

func canonicalURI(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return awsURIEncode(p, false)
}

func canonicalQueryString(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	parsed, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	type kv struct{ k, v string }
	var pairs []kv
	for k, vals := range parsed {
		ek := awsURIEncode(k, true)
		if len(vals) == 0 {
			pairs = append(pairs, kv{ek, ""})
			continue
		}
		for _, v := range vals {
			pairs = append(pairs, kv{ek, awsURIEncode(v, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

func canonicalHeadersAndSigned(h http.Header, host string) (string, string) {
	collected := make(map[string][]string, len(h)+1)
	collected["host"] = []string{collapseSpaces(host)}
	for k, vals := range h {
		lk := strings.ToLower(k)
		if lk == "authorization" || lk == "host" {
			continue
		}
		cleaned := make([]string, len(vals))
		for i, v := range vals {
			cleaned[i] = collapseSpaces(v)
		}
		collected[lk] = append(collected[lk], cleaned...)
	}
	names := make([]string, 0, len(collected))
	for k := range collected {
		names = append(names, k)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(strings.Join(collected[name], ","))
		b.WriteByte('\n')
	}
	return b.String(), strings.Join(names, ";")
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func awsURIEncode(s string, encodeSlash bool) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		isUnreserved := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~'
		if isUnreserved || (!encodeSlash && c == '/') {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexChars[c>>4])
		b.WriteByte(hexChars[c&0x0F])
	}
	return b.String()
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func stripDefaultPort(host, scheme string) string {
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		return host
	}
	if (strings.EqualFold(scheme, "https") && port == "443") ||
		(strings.EqualFold(scheme, "http") && port == "80") {
		if strings.Contains(h, ":") {
			return "[" + h + "]"
		}
		return h
	}
	return host
}

func (s *S3Backend) buildBucketURL(query url.Values) string {
	u := *s.endpoint
	if s.cfg.PathStyle {
		u.Path = u.Path + "/" + s.cfg.Bucket
	} else {
		u.Host = s.cfg.Bucket + "." + u.Host
		if u.Path == "" {
			u.Path = "/"
		}
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String()
}

func (s *S3Backend) buildURL(objectKey string, query url.Values) string {
	u := *s.endpoint
	fullKey := s.cfg.Prefix + strings.TrimLeft(objectKey, "/")
	if s.cfg.PathStyle {
		p := u.Path + "/" + s.cfg.Bucket
		if fullKey != "" {
			p += "/" + fullKey
		}
		u.Path = p
	} else {
		u.Host = s.cfg.Bucket + "." + u.Host
		if fullKey != "" {
			u.Path = u.Path + "/" + fullKey
		} else if u.Path == "" {
			u.Path = "/"
		}
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String()
}

func (s *S3Backend) doSigned(ctx context.Context, method, targetURL string, body []byte) (*http.Response, error) {
	var r io.Reader
	payloadHash := EmptyPayloadSHA256
	if len(body) > 0 {
		r = bytes.NewReader(body)
		payloadHash = sha256Hex(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, r)
	if err != nil {
		return nil, fmt.Errorf("sync: build s3 %s request: %w", method, err)
	}
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}
	SignRequest(req, payloadHash, s.cfg.AccessKey, s.cfg.SecretKey, s.cfg.Region, s3ServiceName, s.now())
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sync: s3 %s failed: %w", method, err)
	}
	return resp, nil
}

type listBucketResult struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

// List returns all object keys under the configured prefix (prefix stripped).
func (s *S3Backend) List(ctx context.Context) ([]string, error) {
	var keys []string
	token := ""
	truncated := false
	for range maxS3ListPages {
		q := url.Values{}
		q.Set("list-type", "2")
		if s.cfg.Prefix != "" {
			q.Set("prefix", s.cfg.Prefix)
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := s.doSigned(ctx, http.MethodGet, s.buildBucketURL(q), nil)
		if err != nil {
			return nil, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close() //nolint:errcheck // close after read
		if rerr != nil {
			return nil, fmt.Errorf("sync: read s3 list response: %w", rerr)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("sync: s3 list returned HTTP %d", resp.StatusCode)
		}
		var parsed listBucketResult
		if err := xml.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("sync: parse s3 list XML: %w", err)
		}
		for _, item := range parsed.Contents {
			rel := strings.TrimPrefix(item.Key, s.cfg.Prefix)
			if rel != "" {
				keys = append(keys, rel)
			}
		}
		if !parsed.IsTruncated {
			truncated = false
			break
		}
		truncated = true
		if parsed.NextContinuationToken == "" {
			return nil, errors.New("sync: s3 list truncated without continuation token")
		}
		token = parsed.NextContinuationToken
	}
	if truncated {
		return nil, fmt.Errorf("sync: s3 list exceeded max pages (%d)", maxS3ListPages)
	}
	sort.Strings(keys)
	return keys, nil
}

// Get downloads one object by relative key. Returns os.ErrNotExist on 404.
func (s *S3Backend) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := s.doSigned(ctx, http.MethodGet, s.buildURL(key, nil), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // close after read
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("sync: s3 object %q: %w", key, os.ErrNotExist)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sync: s3 get %q returned HTTP %d", key, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBundleFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("sync: read s3 object %q: %w", key, err)
	}
	if int64(len(data)) > MaxBundleFileBytes {
		return nil, fmt.Errorf("%w: s3 object %q exceeds %d bytes", ErrInvalidBundle, key, MaxBundleFileBytes)
	}
	return data, nil
}

// Put uploads data to key.
func (s *S3Backend) Put(ctx context.Context, key string, data []byte) error {
	resp, err := s.doSigned(ctx, http.MethodPut, s.buildURL(key, nil), data)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // close after status check
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("sync: s3 put %q returned HTTP %d", key, resp.StatusCode)
	}
	return nil
}

// Delete removes key from S3 (404 treated as idempotent success).
func (s *S3Backend) Delete(ctx context.Context, key string) error {
	resp, err := s.doSigned(ctx, http.MethodDelete, s.buildURL(key, nil), nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // close after status check
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("sync: s3 delete %q returned HTTP %d", key, resp.StatusCode)
	}
	return nil
}

// Push validates b against the secret guard & allowlist, diffs against the
// remote manifest if present, and uploads changed entries followed by
// manifest.json. When dryRun is true, makes zero remote writes.
func (s *S3Backend) Push(ctx context.Context, b *Bundle, dryRun bool) (PushReport, error) {
	rep := PushReport{DryRun: dryRun}
	if err := ValidateBundle(b); err != nil {
		return rep, err
	}

	remoteHashes := make(map[string]string)
	if rawManifest, err := s.Get(ctx, ManifestFilename); err == nil {
		var rm Manifest
		if err := json.Unmarshal(rawManifest, &rm); err != nil {
			return rep, fmt.Errorf("%w: decode remote manifest: %v", ErrInvalidBundle, err)
		}
		if rm.SchemaVersion != ManifestSchemaVersion {
			return rep, fmt.Errorf("%w: unsupported remote schema_version %d", ErrInvalidBundle, rm.SchemaVersion)
		}
		for _, e := range rm.Entries {
			remoteHashes[e.RelPath] = e.SHA256
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return rep, err
	}

	for _, e := range b.Manifest.Entries {
		if remoteHashes[e.RelPath] == e.SHA256 {
			rep.Unchanged = append(rep.Unchanged, e.RelPath)
			continue
		}
		rep.Uploaded = append(rep.Uploaded, e.RelPath)
		if dryRun {
			continue
		}
		if err := s.Put(ctx, e.RelPath, b.Files[e.RelPath]); err != nil {
			return rep, err
		}
	}

	if !dryRun {
		manifestBytes, err := json.MarshalIndent(b.Manifest, "", "  ")
		if err != nil {
			return rep, fmt.Errorf("sync: marshal manifest: %w", err)
		}
		if err := s.Put(ctx, ManifestFilename, append(manifestBytes, '\n')); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// Pull downloads manifest.json and every allowlisted file referenced by it,
// validating paths against the secret guard before downloading any object.
func (s *S3Backend) Pull(ctx context.Context) (*Bundle, error) {
	rawManifest, err := s.Get(ctx, ManifestFilename)
	if err != nil {
		return nil, fmt.Errorf("sync: fetch remote manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		return nil, fmt.Errorf("%w: decode remote manifest: %v", ErrInvalidBundle, err)
	}
	if m.SchemaVersion != ManifestSchemaVersion {
		return nil, fmt.Errorf("%w: unsupported remote schema_version %d", ErrInvalidBundle, m.SchemaVersion)
	}

	if len(m.Entries) > maxBundleEntries {
		return nil, fmt.Errorf("%w: remote manifest has %d entries (max %d)", ErrInvalidBundle, len(m.Entries), maxBundleEntries)
	}

	var declaredTotal int64
	for _, e := range m.Entries {
		if IsForbiddenPath(e.RelPath) {
			return nil, fmt.Errorf("%w: remote manifest references forbidden path %q", ErrSecretRefused, e.RelPath)
		}
		if _, ok := classifyAllowedPath(e.RelPath); !ok {
			return nil, fmt.Errorf("%w: remote manifest references disallowed path %q", ErrInvalidBundle, e.RelPath)
		}
		if e.SizeBytes > MaxBundleFileBytes {
			return nil, fmt.Errorf("%w: remote entry %q exceeds max size %d bytes", ErrInvalidBundle, e.RelPath, MaxBundleFileBytes)
		}
		if e.SizeBytes > 0 {
			declaredTotal += e.SizeBytes
			if declaredTotal > maxBundleTotalBytes {
				return nil, fmt.Errorf("%w: remote bundle exceeds max total size %d bytes", ErrInvalidBundle, maxBundleTotalBytes)
			}
		}
	}

	b := &Bundle{
		Manifest: m,
		Files:    make(map[string][]byte, len(m.Entries)),
	}
	var totalBytes int64
	for _, e := range m.Entries {
		data, err := s.Get(ctx, e.RelPath)
		if err != nil {
			return nil, err
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleTotalBytes {
			return nil, fmt.Errorf("%w: remote bundle exceeds max total size %d bytes", ErrInvalidBundle, maxBundleTotalBytes)
		}
		b.Files[e.RelPath] = data
	}
	if err := ValidateBundle(b); err != nil {
		return nil, err
	}
	return b, nil
}
