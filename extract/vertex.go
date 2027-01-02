package extract

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const (
	defaultVertexLocation = "us-central1"
	defaultVertexModel    = "gemini-2.5-flash"
)

// VertexAdapter calls Google Cloud Vertex AI Gemini :generateContent using
// pure-stdlib Google ADC OAuth2 bearer tokens (vertex_auth.go).
type VertexAdapter struct {
	Project          string
	Location         string
	Model            string
	EndpointOverride string
	HTTPClient       *http.Client
	Log              func(purpose string, usage TokenUsage)
	tokens           *vertexTokenSource
	schema           *Schema
}

// NewVertex constructs a VertexAdapter with project, location, and model
// resolution. Project is required unless EndpointOverride is supplied.
func NewVertex(project, location, model string, sch *Schema, tokens *vertexTokenSource) *VertexAdapter {
	project = strings.TrimSpace(project)
	if project == "" {
		if v := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")); v != "" {
			project = v
		} else if v := strings.TrimSpace(os.Getenv("GCLOUD_PROJECT")); v != "" {
			project = v
		}
	}
	location = strings.TrimSpace(location)
	if location == "" {
		if v := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_LOCATION")); v != "" {
			location = v
		} else {
			location = defaultVertexLocation
		}
	}
	model = strings.TrimSpace(model)
	if model == "" {
		model = defaultVertexModel
	}
	return &VertexAdapter{
		Project:  project,
		Location: location,
		Model:    model,
		tokens:   tokens,
		schema:   sch,
	}
}

func (v *VertexAdapter) Name() string { return "vertex" }

func (v *VertexAdapter) Extract(ctx context.Context, in ExtractInput) (ExtractResult, error) {
	if in.Schema == nil {
		in.Schema = v.schema
	}
	if in.Schema == nil {
		return ExtractResult{}, errors.New("extract: nil schema")
	}
	doc, err := schemaDoc(in.Schema.Raw)
	if err != nil {
		return ExtractResult{}, err
	}
	call := func(ctx context.Context, system, user string) (string, TokenUsage, error) {
		return v.promptOnce(ctx, system, user, doc, in.Images)
	}
	return runRepairLoop(ctx, call, v.Log, in, v.Name(), v.Model)
}

func (v *VertexAdapter) PromptText(ctx context.Context, system, user string) (string, TokenUsage, error) {
	return v.promptOnce(ctx, system, user, nil, nil)
}

func (v *VertexAdapter) endpoint() (string, error) {
	if v.EndpointOverride != "" {
		return v.EndpointOverride, nil
	}
	if v.Project == "" {
		return "", errors.New("vertex: project is required (set vertex_project in config.yaml or GOOGLE_CLOUD_PROJECT)")
	}
	host := fmt.Sprintf("%s-aiplatform.googleapis.com", url.PathEscape(v.Location))
	if strings.EqualFold(v.Location, "global") {
		host = "aiplatform.googleapis.com"
	}
	return fmt.Sprintf("https://%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
		host, url.PathEscape(v.Project), url.PathEscape(v.Location), url.PathEscape(v.Model)), nil
}

func (v *VertexAdapter) promptOnce(ctx context.Context, system, user string, doc any, images []ImageInput) (string, TokenUsage, error) {
	ep, err := v.endpoint()
	if err != nil {
		return "", TokenUsage{}, err
	}
	if v.tokens == nil {
		return "", TokenUsage{}, errors.New("vertex: token source not configured")
	}
	tok, err := v.tokens.Token(ctx)
	if err != nil {
		return "", TokenUsage{}, err
	}

	if doc != nil {
		if user, err = withSchemaInPrompt(user, doc); err != nil {
			return "", TokenUsage{}, err
		}
	}

	parts := make([]any, 0, len(images)+1)
	for _, img := range images {
		mt := img.MediaType
		if mt == "" {
			mt = "image/png"
		}
		parts = append(parts, map[string]any{
			"inlineData": map[string]any{
				"mimeType": mt,
				"data":     base64.StdEncoding.EncodeToString(img.Data),
			},
		})
	}
	parts = append(parts, map[string]any{"text": user})

	body := map[string]any{
		"contents": []any{
			map[string]any{
				"role":  "user",
				"parts": parts,
			},
		},
	}
	if system != "" {
		body["systemInstruction"] = map[string]any{
			"parts": []any{map[string]any{"text": system}},
		}
	}
	if doc != nil {
		body["generationConfig"] = map[string]any{
			"responseMimeType": "application/json",
		}
	}

	headers := map[string]string{
		"Authorization": "Bearer " + tok,
	}
	out, err := postJSONWithClient(ctx, v.HTTPClient, ep, headers, body)
	if err != nil {
		return "", TokenUsage{}, fmt.Errorf("vertex: %w", err)
	}

	var env struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return "", TokenUsage{}, fmt.Errorf("vertex: decode generateContent response: %w", err)
	}
	usage := TokenUsage{
		PromptTokens:     env.UsageMetadata.PromptTokenCount,
		CompletionTokens: env.UsageMetadata.CandidatesTokenCount,
	}
	if len(env.Candidates) == 0 {
		return "", usage, errors.New("vertex: empty candidates in generateContent response")
	}
	if env.Candidates[0].FinishReason == "MAX_TOKENS" {
		return "", usage, &truncError{"response truncated (finishReason=MAX_TOKENS)"}
	}
	var sb strings.Builder
	for _, p := range env.Candidates[0].Content.Parts {
		sb.WriteString(p.Text)
	}
	if sb.Len() == 0 {
		return "", usage, errors.New("vertex: empty text in generateContent response")
	}
	return sb.String(), usage, nil
}
