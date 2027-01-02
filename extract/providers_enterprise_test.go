package extract_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

func simpleTitleSchema(t *testing.T) *extract.Schema {
	t.Helper()
	sch, err := extract.ParseSchema([]byte(`{
		"type": "object",
		"properties": {"title": {"type": "string"}},
		"required": ["title"],
		"additionalProperties": false
	}`))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	return sch
}

func TestCustomProvider_ScopedBaseURL(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "http://127.0.0.1:1/should-not-hit")
	t.Setenv("MAGPIE_CUSTOM_BASE_URL", "")

	// Missing CustomBaseURL fails loudly pre-I/O.
	if _, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider: "custom",
		Model:    "local-model",
		Schema:   simpleTitleSchema(t),
	}); err == nil {
		t.Fatal("custom without CustomBaseURL should fail pre-I/O")
	}

	var gotAuth atomic.Value
	var gotPath atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		gotPath.Store(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"Custom OK\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	sch := simpleTitleSchema(t)

	// Without API key — works and sends no Authorization header.
	exNoKey, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider:      "custom",
		Model:         "vllm-llama",
		Schema:        sch,
		CustomBaseURL: srv.URL + "/v1",
		HTTPClient:    srv.Client(),
	})
	if err != nil {
		t.Fatalf("BuildExtractorWith(custom, no key): %v", err)
	}
	res, err := exNoKey.Extract(t.Context(), extract.ExtractInput{Markdown: "# Hello", Schema: sch})
	if err != nil {
		t.Fatalf("Extract(custom, no key): %v", err)
	}
	if res.Record["title"] != "Custom OK" {
		t.Fatalf("Record = %v, want title=Custom OK", res.Record)
	}
	if res.Provider != "custom" {
		t.Fatalf("Provider = %q, want custom", res.Provider)
	}
	if got := gotAuth.Load().(string); got != "" {
		t.Fatalf("Authorization = %q, want empty when no key", got)
	}
	if got := gotPath.Load().(string); got != "/v1/chat/completions" {
		t.Fatalf("path = %q, want /v1/chat/completions", got)
	}

	// With API key — sends Bearer header; still isolated from MAGPIE_BASE_URL.
	exWithKey, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider:      "custom",
		APIKey:        "custom-secret-key",
		Model:         "vllm-llama",
		Schema:        sch,
		CustomBaseURL: srv.URL + "/v1/",
		HTTPClient:    srv.Client(),
	})
	if err != nil {
		t.Fatalf("BuildExtractorWith(custom, with key): %v", err)
	}
	if _, err := exWithKey.Extract(t.Context(), extract.ExtractInput{Markdown: "# Hello", Schema: sch}); err != nil {
		t.Fatalf("Extract(custom, with key): %v", err)
	}
	if got := gotAuth.Load().(string); got != "Bearer custom-secret-key" {
		t.Fatalf("Authorization = %q, want Bearer custom-secret-key", got)
	}

	// Concurrent openai adapter is unaffected by CustomBaseURL (still respects MAGPIE_BASE_URL).
	openaiEx, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider:      "openai",
		APIKey:        "oa-key",
		Model:         "gpt-4o-mini",
		CustomBaseURL: srv.URL + "/v1",
	})
	if err != nil {
		t.Fatalf("BuildExtractorWith(openai): %v", err)
	}
	oa := openaiEx.(*extract.OpenAIAdapter)
	if oa.BaseURL != "http://127.0.0.1:1/should-not-hit" {
		t.Fatalf("openai BaseURL = %q, want MAGPIE_BASE_URL intact", oa.BaseURL)
	}
}

func TestGroqAndMistral_OpenAICompat(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "")
	sch := simpleTitleSchema(t)

	for _, tc := range []struct {
		provider string
		wantBase string
		model    string
	}{
		{"groq", "https://api.groq.com/openai/v1", "llama-3.3-70b-versatile"},
		{"mistral", "https://api.mistral.ai/v1", "mistral-large-latest"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			ex, err := extract.BuildExtractorWith(extract.BuildOptions{
				Provider: tc.provider,
				APIKey:   "test-key",
				Model:    tc.model,
				Schema:   sch,
			})
			if err != nil {
				t.Fatalf("BuildExtractorWith(%s): %v", tc.provider, err)
			}
			oa, ok := ex.(*extract.OpenAIAdapter)
			if !ok {
				t.Fatalf("type = %T, want *extract.OpenAIAdapter", ex)
			}
			if oa.BaseURL != tc.wantBase {
				t.Errorf("BaseURL = %q, want %q", oa.BaseURL, tc.wantBase)
			}
			if oa.Name() != tc.provider {
				t.Errorf("Name() = %q, want %q", oa.Name(), tc.provider)
			}
			if !extract.NeedsAPIKey(tc.provider) {
				t.Errorf("NeedsAPIKey(%s) = false, want true", tc.provider)
			}

			// Verify CostFor pricing row is active (non-zero, priced).
			if in := extract.InputPrice(tc.model); in <= 0 {
				t.Errorf("InputPrice(%q) = %v, want > 0", tc.model, in)
			}
			cost := extract.CostFor(tc.provider, tc.model, extract.TokenUsage{PromptTokens: 1_000_000, CompletionTokens: 1_000_000})
			if cost <= 0 {
				t.Errorf("CostFor(%s, %s) = %v, want > 0", tc.provider, tc.model, cost)
			}

			// Verify Bearer round-trip against httptest server.
			var gotAuth string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				w.Header().Set("Content-Type", "application/json")
				if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"OK\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50}}`)); err != nil {
					t.Errorf("write response: %v", err)
				}
			}))
			t.Cleanup(srv.Close)

			oa.BaseURL = srv.URL
			oa.HTTPClient = srv.Client()
			res, err := oa.Extract(t.Context(), extract.ExtractInput{Markdown: "hi", Schema: sch})
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			if gotAuth != "Bearer test-key" {
				t.Errorf("Authorization = %q, want Bearer test-key", gotAuth)
			}
			if res.Usage.USDEstimate <= 0 {
				t.Errorf("USDEstimate = %v, want > 0", res.Usage.USDEstimate)
			}
		})
	}
}

func TestAzureOpenAI_APIKeyHeaderNoBearer(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_AZURE_ENDPOINT", "")
	t.Setenv("MAGPIE_AZURE_DEPLOYMENT", "")
	t.Setenv("MAGPIE_AZURE_API_VERSION", "")

	sch := simpleTitleSchema(t)

	// Missing endpoint/deployment fails pre-I/O.
	if _, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider: "azure-openai",
		APIKey:   "az-key",
		Model:    "gpt-4o-mini",
		Schema:   sch,
	}); err == nil {
		t.Fatal("azure-openai without endpoint/deployment should fail pre-I/O")
	}

	var gotPath, gotQuery, gotAPIKey, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAPIKey = r.Header.Get("api-key")
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"Azure OK\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":10}}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	ex, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider:        "azure-openai",
		APIKey:          "azure-secret-123",
		Model:           "gpt-4o-mini",
		Schema:          sch,
		AzureEndpoint:   srv.URL,
		AzureDeployment: "my-gpt4o-dep",
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("BuildExtractorWith(azure-openai): %v", err)
	}
	res, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "page", Schema: sch})
	if err != nil {
		t.Fatalf("Extract(azure-openai): %v", err)
	}
	if res.Record["title"] != "Azure OK" {
		t.Fatalf("Record = %v, want title=Azure OK", res.Record)
	}
	if gotPath != "/openai/deployments/my-gpt4o-dep/chat/completions" {
		t.Errorf("path = %q, want /openai/deployments/my-gpt4o-dep/chat/completions", gotPath)
	}
	if gotQuery != "api-version=2024-10-21" {
		t.Errorf("query = %q, want api-version=2024-10-21", gotQuery)
	}
	if gotAPIKey != "azure-secret-123" {
		t.Errorf("api-key header = %q, want azure-secret-123", gotAPIKey)
	}
	if gotAuth != "" {
		t.Errorf("Authorization header = %q, want empty (must omit Bearer)", gotAuth)
	}
}

func TestBedrock_ConverseRoundTrip(t *testing.T) {
	const (
		ak = "AKIA-BEDROCK-TEST-KEY"
		sk = "SUPER-SECRET-BEDROCK-KEY-999"
		st = "SESSION-TOKEN-XYZ"
	)
	t.Setenv("AWS_ACCESS_KEY_ID", ak)
	t.Setenv("AWS_SECRET_ACCESS_KEY", sk)
	t.Setenv("AWS_SESSION_TOKEN", st)
	t.Setenv("AWS_REGION", "")

	sch := simpleTitleSchema(t)

	var gotAuth, gotAmzDate, gotSecToken string
	var gotBody []byte
	var failMode atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAmzDate = r.Header.Get("X-Amz-Date")
		gotSecToken = r.Header.Get("X-Amz-Security-Token")
		var err error
		gotBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if failMode.Load() {
			http.Error(w, "AccessDeniedException", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{
			"output": {"message": {"role": "assistant", "content": [{"text": "{\"title\":\"Bedrock OK\"}"}]}},
			"stopReason": "end_turn",
			"usage": {"inputTokens": 120, "outputTokens": 45}
		}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	ex, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider:         "bedrock",
		Model:            "anthropic.claude-3-5-sonnet-20241022-v2:0",
		Schema:           sch,
		BedrockRegion:    "us-west-2",
		EndpointOverride: srv.URL + "/model/anthropic.claude-3-5-sonnet-20241022-v2%3A0/converse",
		HTTPClient:       srv.Client(),
	})
	if err != nil {
		t.Fatalf("BuildExtractorWith(bedrock): %v", err)
	}
	res, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "hello bedrock", Schema: sch})
	if err != nil {
		t.Fatalf("Extract(bedrock): %v", err)
	}
	if res.Record["title"] != "Bedrock OK" {
		t.Fatalf("Record = %v, want title=Bedrock OK", res.Record)
	}
	if res.Provider != "bedrock" {
		t.Errorf("Provider = %q, want bedrock", res.Provider)
	}
	if res.Usage.PromptTokens != 120 || res.Usage.CompletionTokens != 45 {
		t.Errorf("Usage = %+v, want 120/45", res.Usage)
	}
	if res.Usage.USDEstimate <= 0 {
		t.Errorf("USDEstimate = %v, want > 0", res.Usage.USDEstimate)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential="+ak+"/") || !strings.Contains(gotAuth, "/us-west-2/bedrock/aws4_request") {
		t.Errorf("Authorization = %q, want AWS4-HMAC-SHA256 with us-west-2/bedrock", gotAuth)
	}
	if gotAmzDate == "" || gotSecToken != st {
		t.Errorf("X-Amz-Date=%q X-Amz-Security-Token=%q", gotAmzDate, gotSecToken)
	}
	// Verify Converse JSON payload structure.
	var payload map[string]any
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("unmarshal bedrock request: %v", err)
	}
	if _, ok := payload["messages"]; !ok {
		t.Errorf("bedrock request missing messages: %s", string(gotBody))
	}
	if _, ok := payload["system"]; !ok {
		t.Errorf("bedrock request missing system: %s", string(gotBody))
	}

	// Error path must never leak AWS_SECRET_ACCESS_KEY or AWS_SESSION_TOKEN.
	failMode.Store(true)
	_, err = ex.Extract(t.Context(), extract.ExtractInput{Markdown: "hello", Schema: sch})
	if err == nil {
		t.Fatal("expected error on HTTP 403")
	}
	if strings.Contains(err.Error(), sk) || strings.Contains(err.Error(), st) {
		t.Fatalf("bedrock error leaked secret credentials: %v", err)
	}
}

func TestVertex_ADCRoundTrip(t *testing.T) {
	sch := simpleTitleSchema(t)

	// Shared Vertex generateContent mock server.
	var lastAuth atomic.Value
	var lastBody atomic.Value
	var failVertex atomic.Bool
	vertexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth.Store(r.Header.Get("Authorization"))
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		lastBody.Store(string(b))
		if failVertex.Load() {
			http.Error(w, "PERMISSION_DENIED", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{
			"candidates": [{"content": {"parts": [{"text": "{\"title\":\"Vertex OK\"}"}]}, "finishReason": "STOP"}],
			"usageMetadata": {"promptTokenCount": 80, "candidatesTokenCount": 25}
		}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(vertexSrv.Close)

	t.Run("explicit token", func(t *testing.T) {
		const tok = "explicit-vertex-bearer-secret"
		t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", tok)
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")

		ex, err := extract.BuildExtractorWith(extract.BuildOptions{
			Provider:         "vertex",
			Model:            "gemini-2.5-flash",
			Schema:           sch,
			VertexProject:    "demo-proj",
			VertexLocation:   "us-central1",
			EndpointOverride: vertexSrv.URL + "/v1/projects/demo-proj/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent",
			HTTPClient:       vertexSrv.Client(),
		})
		if err != nil {
			t.Fatalf("BuildExtractorWith(vertex explicit): %v", err)
		}
		res, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "hi vertex", Schema: sch})
		if err != nil {
			t.Fatalf("Extract: %v", err)
		}
		if res.Record["title"] != "Vertex OK" {
			t.Fatalf("Record = %v", res.Record)
		}
		if res.Usage.PromptTokens != 80 || res.Usage.CompletionTokens != 25 || res.Usage.USDEstimate <= 0 {
			t.Errorf("Usage = %+v, want 80/25 with USDEstimate > 0", res.Usage)
		}
		if got := lastAuth.Load().(string); got != "Bearer "+tok {
			t.Errorf("Authorization = %q, want Bearer %s", got, tok)
		}
		// Verify generateContent payload shape.
		var reqObj map[string]any
		if err := json.Unmarshal([]byte(lastBody.Load().(string)), &reqObj); err != nil {
			t.Fatalf("unmarshal vertex request: %v", err)
		}
		if _, ok := reqObj["contents"]; !ok {
			t.Errorf("vertex request missing contents")
		}

		// Error must never leak the bearer token.
		failVertex.Store(true)
		defer failVertex.Store(false)
		_, err = ex.Extract(t.Context(), extract.ExtractInput{Markdown: "hi", Schema: sch})
		if err == nil {
			t.Fatal("expected error on 403")
		}
		if strings.Contains(err.Error(), tok) {
			t.Fatalf("vertex error leaked bearer token: %v", err)
		}
	})

	t.Run("service account JWT exchange", func(t *testing.T) {
		t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "")
		priv, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})

		var gotGrant, gotAssertion string
		tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("ParseForm: %v", err)
			}
			gotGrant = r.FormValue("grant_type")
			gotAssertion = r.FormValue("assertion")
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"access_token":"sa-minted-token","expires_in":3600,"token_type":"Bearer"}`)); err != nil {
				t.Errorf("write response: %v", err)
			}
		}))
		t.Cleanup(tokenSrv.Close)

		credPath := filepath.Join(t.TempDir(), "sa.json")
		saJSON, err := json.Marshal(map[string]string{
			"type":         "service_account",
			"client_email": "magpie@demo-proj.iam.gserviceaccount.com",
			"private_key":  string(pemBytes),
			"token_uri":    tokenSrv.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(credPath, saJSON, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)

		ex, err := extract.BuildExtractorWith(extract.BuildOptions{
			Provider:         "vertex",
			Model:            "gemini-2.5-flash",
			Schema:           sch,
			VertexProject:    "demo-proj",
			EndpointOverride: vertexSrv.URL,
			TokenURL:         tokenSrv.URL,
			HTTPClient:       vertexSrv.Client(),
		})
		if err != nil {
			t.Fatalf("BuildExtractorWith(vertex sa): %v", err)
		}
		if _, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "hi", Schema: sch}); err != nil {
			t.Fatalf("Extract(vertex sa): %v", err)
		}
		if gotGrant != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Errorf("grant_type = %q", gotGrant)
		}
		if strings.Count(gotAssertion, ".") != 2 {
			t.Errorf("assertion = %q, want 3-segment JWT", gotAssertion)
		}
		if got := lastAuth.Load().(string); got != "Bearer sa-minted-token" {
			t.Errorf("Authorization = %q, want Bearer sa-minted-token", got)
		}
	})

	t.Run("authorized_user refresh flow", func(t *testing.T) {
		t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "")
		var gotGrant, gotRefresh string
		tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("ParseForm: %v", err)
			}
			gotGrant = r.FormValue("grant_type")
			gotRefresh = r.FormValue("refresh_token")
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"access_token":"au-refreshed-token","expires_in":3600,"token_type":"Bearer"}`)); err != nil {
				t.Errorf("write response: %v", err)
			}
		}))
		t.Cleanup(tokenSrv.Close)

		credPath := filepath.Join(t.TempDir(), "adc.json")
		auJSON, err := json.Marshal(map[string]string{
			"type":          "authorized_user",
			"client_id":     "cid-123",
			"client_secret": "csec-456",
			"refresh_token": "rtok-789",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(credPath, auJSON, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)

		ex, err := extract.BuildExtractorWith(extract.BuildOptions{
			Provider:         "vertex",
			Model:            "gemini-2.5-flash",
			Schema:           sch,
			VertexProject:    "demo-proj",
			EndpointOverride: vertexSrv.URL,
			TokenURL:         tokenSrv.URL,
			HTTPClient:       vertexSrv.Client(),
		})
		if err != nil {
			t.Fatalf("BuildExtractorWith(vertex au): %v", err)
		}
		if _, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "hi", Schema: sch}); err != nil {
			t.Fatalf("Extract(vertex au): %v", err)
		}
		if gotGrant != "refresh_token" || gotRefresh != "rtok-789" {
			t.Errorf("grant=%q refresh=%q", gotGrant, gotRefresh)
		}
		if got := lastAuth.Load().(string); got != "Bearer au-refreshed-token" {
			t.Errorf("Authorization = %q, want Bearer au-refreshed-token", got)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVertex_GlobalLocationEndpoint(t *testing.T) {
	t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "ya29.global-test")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")

	sch := simpleTitleSchema(t)
	var gotURL string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotURL = r.URL.String()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{
					"candidates": [{"content": {"parts": [{"text": "{\"title\":\"Global OK\"}"}]}, "finishReason": "STOP"}],
					"usageMetadata": {"promptTokenCount": 10, "candidatesTokenCount": 5}
				}`)),
			}, nil
		}),
	}

	ex, err := extract.BuildExtractorWith(extract.BuildOptions{
		Provider:       "vertex",
		Model:          "gemini-2.5-flash",
		Schema:         sch,
		VertexProject:  "demo-proj",
		VertexLocation: "global",
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("BuildExtractorWith(vertex global): %v", err)
	}
	res, err := ex.Extract(t.Context(), extract.ExtractInput{Markdown: "hi", Schema: sch})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.Record["title"] != "Global OK" {
		t.Fatalf("Record = %v, want Global OK", res.Record)
	}
	want := "https://aiplatform.googleapis.com/v1/projects/demo-proj/locations/global/publishers/google/models/gemini-2.5-flash:generateContent"
	if gotURL != want {
		t.Fatalf("request URL = %q, want %q", gotURL, want)
	}
}

func TestExtractPackage_NoDomainImports(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("go", "list", "-f", "{{range .Imports}}{{.}}\n{{end}}", ".")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const prefix = "github.com/motherlodelab/magpie/"
	const allowed = "github.com/motherlodelab/magpie/internal/sigv4"
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		imp := strings.TrimSpace(line)
		if strings.HasPrefix(imp, prefix) && imp != allowed {
			t.Errorf("extract imports forbidden magpie domain package %q (only %s is allowed)", imp, allowed)
		}
	}
}
