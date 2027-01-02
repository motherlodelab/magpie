package extract_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/motherlodelab/magpie/extract"
)

// minimalPNG is a 1x1 transparent PNG.
var minimalPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func TestAnthropicAdapter_VisionPayload(t *testing.T) {
	t.Parallel()
	sch := simpleTitleSchema(t)
	var attempts atomic.Int32
	var captured []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if attempts.Add(1) == 1 {
			captured = body
			// Malformed first response triggers the repair loop.
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"content":[{"type":"text","text":"{}"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":5}}`)); err != nil {
				t.Errorf("write response: %v", err)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Invoice 42\"}"}],"stop_reason":"end_turn","usage":{"input_tokens":25,"output_tokens":8}}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	ad := &extract.AnthropicAdapter{BaseURL: srv.URL, APIKey: "sk-ant-test", Model: "claude-sonnet-5"}
	res, err := ad.Extract(t.Context(), extract.ExtractInput{
		Markdown: "ignored",
		Schema:   sch,
		Purpose:  "vision_extract",
		Images:   []extract.ImageInput{{MediaType: "image/png", Data: minimalPNG}},
	})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.Attempts != 2 {
		t.Fatalf("Attempts = %d, want 2 (repair loop retry)", res.Attempts)
	}
	if res.Record["title"] != "Invoice 42" {
		t.Fatalf("Record = %v, want title=Invoice 42", res.Record)
	}

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				Source *struct {
					Type      string `json:"type"`
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
				} `json:"source"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(captured, &req); err != nil {
		t.Fatalf("unmarshal captured body: %v (raw=%s)", err, string(captured))
	}
	if len(req.Messages) != 1 || len(req.Messages[0].Content) != 2 {
		t.Fatalf("messages[0].content len = %d, want 2 (image + text)", len(req.Messages[0].Content))
	}
	imgBlock := req.Messages[0].Content[0]
	if imgBlock.Type != "image" || imgBlock.Source == nil {
		t.Fatalf("block[0] = %+v, want type=image with source", imgBlock)
	}
	if imgBlock.Source.Type != "base64" || imgBlock.Source.MediaType != "image/png" {
		t.Fatalf("source = %+v, want base64 image/png", imgBlock.Source)
	}
	if imgBlock.Source.Data != base64.StdEncoding.EncodeToString(minimalPNG) {
		t.Errorf("image base64 mismatch")
	}
	if req.Messages[0].Content[1].Type != "text" || req.Messages[0].Content[1].Text == "" {
		t.Errorf("block[1] = %+v, want non-empty text block", req.Messages[0].Content[1])
	}
}

func TestOpenAIAdapter_VisionPayload(t *testing.T) {
	t.Parallel()
	sch := simpleTitleSchema(t)
	var captured []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		captured, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"OpenAI Vision\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":15,"completion_tokens":6}}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	ad := &extract.OpenAIAdapter{BaseURL: srv.URL, APIKey: "sk-test", Model: "gpt-4o-mini", HTTPClient: srv.Client()}
	res, err := ad.Extract(t.Context(), extract.ExtractInput{
		Markdown: "page text",
		Schema:   sch,
		Images:   []extract.ImageInput{{MediaType: "image/png", Data: minimalPNG}},
	})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.Record["title"] != "OpenAI Vision" {
		t.Fatalf("Record = %v, want title=OpenAI Vision", res.Record)
	}

	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(captured, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(req.Messages) != 2 {
		t.Fatalf("messages len = %d, want 2", len(req.Messages))
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(req.Messages[1].Content, &parts); err != nil {
		t.Fatalf("user content not array: %v (raw=%s)", err, string(req.Messages[1].Content))
	}
	if len(parts) != 2 {
		t.Fatalf("parts len = %d, want 2", len(parts))
	}
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(minimalPNG)
	if parts[0].Type != "image_url" || parts[0].ImageURL == nil || parts[0].ImageURL.URL != wantURL {
		t.Fatalf("parts[0] = %+v, want image_url %q", parts[0], wantURL)
	}
	if parts[1].Type != "text" || parts[1].Text == "" {
		t.Errorf("parts[1] = %+v, want non-empty text", parts[1])
	}
}

func TestBedrockAndVertex_VisionPayload(t *testing.T) {
	sch := simpleTitleSchema(t)
	wantB64 := base64.StdEncoding.EncodeToString(minimalPNG)

	t.Run("bedrock", func(t *testing.T) {
		t.Setenv("AWS_ACCESS_KEY_ID", "AKIAIOSFODNN7EXAMPLE")
		t.Setenv("AWS_SECRET_ACCESS_KEY", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY")

		var captured []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var err error
			captured, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"output":{"message":{"content":[{"text":"{\"title\":\"Bedrock Vision\"}"}]}},"stopReason":"end_turn","usage":{"inputTokens":12,"outputTokens":4}}`)); err != nil {
				t.Errorf("write response: %v", err)
			}
		}))
		t.Cleanup(srv.Close)

		ex, err := extract.BuildExtractorWith(extract.BuildOptions{
			Provider:         "bedrock",
			Model:            "anthropic.claude-3-5-sonnet-20241022-v2:0",
			Schema:           sch,
			BedrockRegion:    "us-east-1",
			EndpointOverride: srv.URL,
			HTTPClient:       srv.Client(),
		})
		if err != nil {
			t.Fatalf("BuildExtractorWith(bedrock): %v", err)
		}
		res, err := ex.Extract(t.Context(), extract.ExtractInput{
			Schema: sch,
			Images: []extract.ImageInput{{MediaType: "image/png", Data: minimalPNG}},
		})
		if err != nil {
			t.Fatalf("Extract(bedrock): %v", err)
		}
		if res.Record["title"] != "Bedrock Vision" {
			t.Fatalf("Record = %v, want Bedrock Vision", res.Record)
		}

		var req struct {
			Messages []struct {
				Content []struct {
					Text  string `json:"text"`
					Image *struct {
						Format string `json:"format"`
						Source struct {
							Bytes string `json:"bytes"`
						} `json:"source"`
					} `json:"image"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(captured, &req); err != nil {
			t.Fatalf("unmarshal bedrock req: %v", err)
		}
		if len(req.Messages) != 1 || len(req.Messages[0].Content) != 2 {
			t.Fatalf("bedrock content len = %d, want 2", len(req.Messages[0].Content))
		}
		img := req.Messages[0].Content[0].Image
		if img == nil || img.Format != "png" || img.Source.Bytes != wantB64 {
			t.Fatalf("bedrock image block = %+v, want format=png bytes=%s", img, wantB64)
		}
		if req.Messages[0].Content[1].Text == "" {
			t.Errorf("bedrock text block empty")
		}
	})

	t.Run("vertex", func(t *testing.T) {
		t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "ya29.test-vision-token")

		var captured []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var err error
			captured, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"title\":\"Vertex Vision\"}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":14,"candidatesTokenCount":5}}`)); err != nil {
				t.Errorf("write response: %v", err)
			}
		}))
		t.Cleanup(srv.Close)

		ex, err := extract.BuildExtractorWith(extract.BuildOptions{
			Provider:         "vertex",
			Model:            "gemini-2.5-flash",
			Schema:           sch,
			VertexProject:    "demo-proj",
			EndpointOverride: srv.URL,
			HTTPClient:       srv.Client(),
		})
		if err != nil {
			t.Fatalf("BuildExtractorWith(vertex): %v", err)
		}
		res, err := ex.Extract(t.Context(), extract.ExtractInput{
			Schema: sch,
			Images: []extract.ImageInput{{MediaType: "image/png", Data: minimalPNG}},
		})
		if err != nil {
			t.Fatalf("Extract(vertex): %v", err)
		}
		if res.Record["title"] != "Vertex Vision" {
			t.Fatalf("Record = %v, want Vertex Vision", res.Record)
		}

		var req struct {
			Contents []struct {
				Parts []struct {
					Text       string `json:"text"`
					InlineData *struct {
						MimeType string `json:"mimeType"`
						Data     string `json:"data"`
					} `json:"inlineData"`
				} `json:"parts"`
			} `json:"contents"`
		}
		if err := json.Unmarshal(captured, &req); err != nil {
			t.Fatalf("unmarshal vertex req: %v", err)
		}
		if len(req.Contents) != 1 || len(req.Contents[0].Parts) != 2 {
			t.Fatalf("vertex parts len = %d, want 2", len(req.Contents[0].Parts))
		}
		in := req.Contents[0].Parts[0].InlineData
		if in == nil || in.MimeType != "image/png" || in.Data != wantB64 {
			t.Fatalf("vertex inlineData = %+v, want image/png %s", in, wantB64)
		}
		if req.Contents[0].Parts[1].Text == "" {
			t.Errorf("vertex text part empty")
		}
	})
}

func TestVisionUnsupported_FailsLoud(t *testing.T) {
	t.Parallel()
	sch := simpleTitleSchema(t)
	in := extract.ExtractInput{
		Markdown: "hello",
		Schema:   sch,
		Images:   []extract.ImageInput{{MediaType: "image/png", Data: minimalPNG}},
	}

	codex := extract.NewCodexExec("gpt-5.2", sch, nil)
	if _, err := codex.Extract(t.Context(), in); !errors.Is(err, extract.ErrVisionUnsupported) {
		t.Errorf("CodexExecAdapter.Extract err = %v, want ErrVisionUnsupported", err)
	}

	ultra := &extract.GoogleUltraAdapter{BaseURL: "http://127.0.0.1:1", Model: "gemini-3.5-flash-lite"}
	if _, err := ultra.Extract(t.Context(), in); !errors.Is(err, extract.ErrVisionUnsupported) {
		t.Errorf("GoogleUltraAdapter.Extract err = %v, want ErrVisionUnsupported", err)
	}
}

func TestTextOnlyPath_Unchanged(t *testing.T) {
	t.Parallel()
	sch := simpleTitleSchema(t)

	t.Run("anthropic", func(t *testing.T) {
		t.Parallel()
		var captured []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var err error
			captured, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Plain\"}"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":3}}`)); err != nil {
				t.Errorf("write response: %v", err)
			}
		}))
		t.Cleanup(srv.Close)

		ad := &extract.AnthropicAdapter{BaseURL: srv.URL, APIKey: "sk-test", Model: "claude-sonnet-5"}
		if _, err := ad.Extract(t.Context(), extract.ExtractInput{Markdown: "plain text", Schema: sch}); err != nil {
			t.Fatalf("Extract: %v", err)
		}
		var req struct {
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(captured, &req); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var contentStr string
		if err := json.Unmarshal(req.Messages[0].Content, &contentStr); err != nil {
			t.Fatalf("expected string content when len(Images)==0, got: %s", string(req.Messages[0].Content))
		}
	})

	t.Run("openai", func(t *testing.T) {
		t.Parallel()
		var captured []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var err error
			captured, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"Plain\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":3}}`)); err != nil {
				t.Errorf("write response: %v", err)
			}
		}))
		t.Cleanup(srv.Close)

		ad := &extract.OpenAIAdapter{BaseURL: srv.URL, APIKey: "sk-test", Model: "gpt-4o-mini", HTTPClient: srv.Client()}
		if _, err := ad.Extract(t.Context(), extract.ExtractInput{Markdown: "plain text", Schema: sch}); err != nil {
			t.Fatalf("Extract: %v", err)
		}
		var req struct {
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(captured, &req); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var contentStr string
		if err := json.Unmarshal(req.Messages[1].Content, &contentStr); err != nil {
			t.Fatalf("expected string content when len(Images)==0, got: %s", string(req.Messages[1].Content))
		}
	})
}
