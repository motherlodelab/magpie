// Package sigv4 implements AWS Signature Version 4 (AWS4-HMAC-SHA256) request
// signing using only the Go standard library. It is a stdlib-only leaf package
// shared by sync (S3/R2) and extract (AWS Bedrock).
package sigv4

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// EmptyPayloadSHA256 is the lowercase hex SHA-256 digest of an empty body.
const EmptyPayloadSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// Params configures one AWS Signature Version 4 signing operation.
type Params struct {
	PayloadHash      string
	AccessKey        string
	SecretKey        string
	SessionToken     string
	Region           string
	Service          string
	DoubleEncodePath bool
	Now              time.Time
}

// SHA256Hex returns the lowercase hex SHA-256 digest of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SignRequest signs req in place using AWS Signature Version 4
// (AWS4-HMAC-SHA256). Pure function — deterministic for a given Now timestamp.
func SignRequest(req *http.Request, p Params) {
	payloadHash := p.PayloadHash
	if payloadHash == "" {
		payloadHash = EmptyPayloadSHA256
	}
	now := p.Now
	if now.IsZero() {
		now = time.Now()
	}
	utc := now.UTC()
	amzDate := utc.Format("20060102T150405Z")
	dateStamp := utc.Format("20060102")

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if p.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", p.SessionToken)
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	host = stripDefaultPort(host, req.URL.Scheme)

	canonURI := canonicalURIForURL(req.URL, p.DoubleEncodePath)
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

	credScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, p.Region, p.Service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credScope,
		SHA256Hex([]byte(canonReq)),
	}, "\n")

	signingKey := deriveSigningKey(p.SecretKey, dateStamp, p.Region, p.Service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		p.AccessKey, credScope, signedHeaders, signature)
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

func canonicalURIForURL(u *url.URL, doubleEncode bool) string {
	if !doubleEncode {
		return canonicalURI(u.Path, false)
	}
	ep := u.EscapedPath()
	if ep == "" {
		return "/"
	}
	if !strings.HasPrefix(ep, "/") {
		ep = "/" + ep
	}
	segs := strings.Split(ep, "/")
	for i, seg := range segs {
		if unesc, err := url.PathUnescape(seg); err == nil {
			seg = unesc
		}
		segs[i] = awsURIEncode(awsURIEncode(seg, true), true)
	}
	return strings.Join(segs, "/")
}

func canonicalURI(p string, doubleEncode bool) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	encoded := awsURIEncode(p, false)
	if doubleEncode {
		encoded = awsURIEncode(encoded, false)
	}
	return encoded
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
