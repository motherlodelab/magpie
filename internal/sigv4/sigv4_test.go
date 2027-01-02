package sigv4

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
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
		SignRequest(req, Params{
			PayloadHash: EmptyPayloadSHA256,
			AccessKey:   accessKey,
			SecretKey:   secretKey,
			Region:      region,
			Service:     service,
			Now:         ts,
		})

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
		payloadHash := SHA256Hex(body)
		req, err := http.NewRequest(http.MethodPut, "https://examplebucket.s3.amazonaws.com/test$file.text", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Date", "Fri, 24 May 2013 00:00:00 GMT")
		req.Header.Set("x-amz-storage-class", "REDUCED_REDUNDANCY")
		SignRequest(req, Params{
			PayloadHash: payloadHash,
			AccessKey:   accessKey,
			SecretKey:   secretKey,
			Region:      region,
			Service:     service,
			Now:         ts,
		})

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
		SignRequest(req, Params{
			PayloadHash: EmptyPayloadSHA256,
			AccessKey:   accessKey,
			SecretKey:   secretKey,
			Region:      region,
			Service:     service,
			Now:         ts,
		})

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
		SignRequest(req443, Params{
			PayloadHash: EmptyPayloadSHA256,
			AccessKey:   accessKey,
			SecretKey:   secretKey,
			Region:      region,
			Service:     service,
			Now:         ts,
		})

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
		p := Params{
			PayloadHash: EmptyPayloadSHA256,
			AccessKey:   accessKey,
			SecretKey:   secretKey,
			Region:      region,
			Service:     service,
			Now:         ts,
		}
		SignRequest(reqHTTP, p)
		SignRequest(reqHTTP80, p)
		if reqHTTP80.Header.Get("Authorization") != reqHTTP.Header.Get("Authorization") {
			t.Fatalf("http :80 Authorization = %s, want %s", reqHTTP80.Header.Get("Authorization"), reqHTTP.Header.Get("Authorization"))
		}
	})
}

func TestSigV4_BedrockDoubleEncodeAndSessionToken(t *testing.T) {
	t.Parallel()

	const (
		accessKey    = "AKIAIOSFODNN7EXAMPLE"
		secretKey    = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
		sessionToken = "FwoGZXIvYXdzEBYaDExampleSessionToken"
		region       = "us-east-1"
		service      = "bedrock"
		path         = "/model/anthropic.claude-3-5-sonnet-20241022-v2:0/converse"
	)
	ts := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	// Verify double-encoding of ':' in canonical URI: ':' -> '%3A' -> '%253A'.
	if got := canonicalURI(path, false); got != "/model/anthropic.claude-3-5-sonnet-20241022-v2%3A0/converse" {
		t.Fatalf("canonicalURI(doubleEncode=false) = %q", got)
	}
	if got := canonicalURI(path, true); got != "/model/anthropic.claude-3-5-sonnet-20241022-v2%253A0/converse" {
		t.Fatalf("canonicalURI(doubleEncode=true) = %q", got)
	}

	body := []byte(`{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`)
	payloadHash := SHA256Hex(body)
	target := "https://bedrock-runtime.us-east-1.amazonaws.com/model/anthropic.claude-3-5-sonnet-20241022-v2%3A0/converse"

	reqDouble, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	reqDouble.Header.Set("Content-Type", "application/json")
	SignRequest(reqDouble, Params{
		PayloadHash:      payloadHash,
		AccessKey:        accessKey,
		SecretKey:        secretKey,
		SessionToken:     sessionToken,
		Region:           region,
		Service:          service,
		DoubleEncodePath: true,
		Now:              ts,
	})

	if got := reqDouble.Header.Get("X-Amz-Security-Token"); got != sessionToken {
		t.Fatalf("X-Amz-Security-Token = %q, want %q", got, sessionToken)
	}
	authDouble := reqDouble.Header.Get("Authorization")
	if !strings.Contains(authDouble, "SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date;x-amz-security-token") {
		t.Fatalf("Authorization missing x-amz-security-token in SignedHeaders:\n  %s", authDouble)
	}
	if !strings.Contains(authDouble, "Credential=AKIAIOSFODNN7EXAMPLE/20270102/us-east-1/bedrock/aws4_request") {
		t.Fatalf("Authorization wrong credential scope:\n  %s", authDouble)
	}

	// Single-encoded signature for the same request must differ because ':' is encoded once vs twice.
	reqSingle, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	reqSingle.Header.Set("Content-Type", "application/json")
	SignRequest(reqSingle, Params{
		PayloadHash:      payloadHash,
		AccessKey:        accessKey,
		SecretKey:        secretKey,
		SessionToken:     sessionToken,
		Region:           region,
		Service:          service,
		DoubleEncodePath: false,
		Now:              ts,
	})
	if reqSingle.Header.Get("Authorization") == authDouble {
		t.Fatal("double-encoded Bedrock signature matched single-encoded signature — doubleEncodePath had no effect")
	}
}

func TestSigV4_BedrockARNInferenceProfileDoubleEncode(t *testing.T) {
	t.Parallel()

	const arn = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-3-5-sonnet-20241022-v2:0"
	target := "https://bedrock-runtime.us-east-1.amazonaws.com/model/" + url.PathEscape(arn) + "/converse"
	req, err := http.NewRequest(http.MethodPost, target, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := canonicalURIForURL(req.URL, true)
	if !strings.Contains(got, "%252F") {
		t.Errorf("canonicalURIForURL missing %%252F for encoded slash in ARN: %q", got)
	}
	if !strings.Contains(got, "%253A") {
		t.Errorf("canonicalURIForURL missing %%253A for encoded colon in ARN: %q", got)
	}
	want := "/model/arn%253Aaws%253Abedrock%253Aus-east-1%253A123456789012%253Ainference-profile%252Fus.anthropic.claude-3-5-sonnet-20241022-v2%253A0/converse"
	if got != want {
		t.Fatalf("canonicalURIForURL =\n  %s\nwant\n  %s", got, want)
	}

	// Verify signing with DoubleEncodePath=true produces a deterministic signature different from false.
	ts := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	SignRequest(req, Params{
		PayloadHash:      EmptyPayloadSHA256,
		AccessKey:        "AKIAIOSFODNN7EXAMPLE",
		SecretKey:        "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Region:           "us-east-1",
		Service:          "bedrock",
		DoubleEncodePath: true,
		Now:              ts,
	})
	reqNoDouble, err := http.NewRequest(http.MethodPost, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	SignRequest(reqNoDouble, Params{
		PayloadHash:      EmptyPayloadSHA256,
		AccessKey:        "AKIAIOSFODNN7EXAMPLE",
		SecretKey:        "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Region:           "us-east-1",
		Service:          "bedrock",
		DoubleEncodePath: false,
		Now:              ts,
	})
	if req.Header.Get("Authorization") == reqNoDouble.Header.Get("Authorization") {
		t.Fatal("ARN double-encoded signature matched single-encoded signature")
	}
}
