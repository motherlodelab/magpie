package extract

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
)

// OpenAIAdapter serves OpenAI, Ollama, OpenRouter, OpenCode Zen/Go, Gemini,
// DeepSeek, z.ai and Kimi chat models (base-URL switch) via the
// chat-completions response_format path.
type OpenAIAdapter struct {
	BaseURL string
	APIKey  string
	Model   string
	Log     func(purpose string, usage TokenUsage)
	// Provider overrides Name() so reused adapters log their own id
	// (usage.provider rows); empty defaults to "openai".
	Provider string
	// ExtraHeaders merge into every request (Referer, session UA, ...).
	ExtraHeaders map[string]string
	// BodyExtra merges into the top-level request body (e.g. OpenRouter
	// provider routing, which headers alone cannot express).
	BodyExtra map[string]any
	// SessionID sets x-opencode-session when non-empty (Zen/Go require it).
	SessionID string
	// JSONObjectOnly downgrades the schema path for providers whose
	// chat-completions API documents response_format {"type":"json_object"}
	// but not json_schema (DeepSeek, z.ai). Two effects, both guarded on a
	// schema doc being present, so PromptText is untouched: the wire
	// response_format carries no schema, and the schema doc rides the user
	// prompt instead (json_object promises "is JSON", not "which JSON";
	// both vendors require the shape spelled out in the prompt). It is a
	// softer guarantee than json_schema — DeepSeek even returns blank
	// content for output it cannot read as JSON — so the validator + repair
	// loop stay the enforcement. Not expressible via BodyExtra: that merges
	// unconditionally and would force json_object onto plain-text calls.
	JSONObjectOnly bool
	// AuthHeader overrides the default "Authorization: Bearer <APIKey>" header
	// when non-empty (e.g. "api-key" for Azure OpenAI, which rejects Bearer).
	AuthHeader string
	// EndpointURL overrides BaseURL+"/chat/completions" when non-empty (e.g.
	// Azure OpenAI's deployment-scoped URL with api-version query param).
	EndpointURL string
	// HTTPClient overrides the package default http.Client when non-nil.
	HTTPClient *http.Client
	schema     *Schema
}

func NewOpenAI(baseURL, apiKey, model string, sch *Schema) *OpenAIAdapter {
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	// Test-only env override for base URL — no test hooks beyond env config.
	if v := os.Getenv("MAGPIE_BASE_URL"); v != "" {
		baseURL = v
	}
	return &OpenAIAdapter{BaseURL: baseURL, APIKey: apiKey, Model: model, schema: sch}
}

func (o *OpenAIAdapter) Name() string {
	if o.Provider != "" {
		return o.Provider
	}
	return "openai"
}

func (o *OpenAIAdapter) Extract(ctx context.Context, in ExtractInput) (ExtractResult, error) {
	if in.Schema == nil {
		in.Schema = o.schema
	}
	if in.Schema == nil {
		return ExtractResult{}, fmt.Errorf("extract: nil schema")
	}
	doc, err := schemaDoc(in.Schema.Raw)
	if err != nil {
		return ExtractResult{}, err
	}
	call := func(ctx context.Context, system, user string) (string, TokenUsage, error) {
		return o.promptOnce(ctx, system, user, doc, in.Images)
	}
	return runRepairLoop(ctx, call, o.Log, in, o.Name(), o.Model)
}

// PromptText is the schema-less text path: the same chat-completions call
// with no response_format, so the model returns plain text. See Prompter
// for the caller-logs attribution contract.
func (o *OpenAIAdapter) PromptText(ctx context.Context, system, user string) (string, TokenUsage, error) {
	return o.promptOnce(ctx, system, user, nil, nil)
}

// strictOK reports whether OpenAI's strict structured outputs accept doc:
// every object schema closes with "additionalProperties": false and lists
// each of its properties in "required". Any other schema (a hand-written
// one with optional fields, an edited draft) is sent non-strict, so the
// model treats it as guidance and the validator + repair loop enforce it,
// instead of every call failing with HTTP 400 "additionalProperties is
// required to be supplied and to be false". A false negative only costs
// strictness, never a call.
func strictOK(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		props, hasProps := t["properties"].(map[string]any)
		if hasProps || t["type"] == "object" {
			if t["additionalProperties"] != false {
				return false
			}
			req, _ := t["required"].([]any)
			if len(req) != len(props) {
				return false
			}
			for _, r := range req {
				if k, ok := r.(string); !ok || props[k] == nil {
					return false
				}
			}
		}
		for _, c := range t {
			if !strictOK(c) {
				return false
			}
		}
	case []any:
		for _, c := range t {
			if !strictOK(c) {
				return false
			}
		}
	}
	return true
}

func (o *OpenAIAdapter) promptOnce(ctx context.Context, system, user string, doc any, images []ImageInput) (string, TokenUsage, error) {
	var responseFormat map[string]any
	if doc != nil {
		if o.JSONObjectOnly {
			responseFormat = map[string]any{"type": "json_object"}
			var err error
			if user, err = withSchemaInPrompt(user, doc); err != nil {
				return "", TokenUsage{}, err
			}
		} else {
			responseFormat = map[string]any{
				"type": "json_schema",
				"json_schema": map[string]any{
					"name":   "magpie",
					"strict": strictOK(doc),
					"schema": doc,
				},
			}
		}
	}
	var userContent any = user
	if len(images) > 0 {
		parts := make([]any, 0, len(images)+1)
		for _, img := range images {
			mt := img.MediaType
			if mt == "" {
				mt = "image/png"
			}
			parts = append(parts, map[string]any{
				"type": "image_url",
				"image_url": map[string]any{
					"url": "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
				},
			})
		}
		parts = append(parts, map[string]any{"type": "text", "text": user})
		userContent = parts
	}
	body := map[string]any{
		"model": o.Model,
		"messages": []any{
			map[string]any{"role": "system", "content": system},
			map[string]any{"role": "user", "content": userContent},
		},
	}
	if responseFormat != nil {
		body["response_format"] = responseFormat
	}
	for k, v := range o.BodyExtra {
		body[k] = v
	}
	headers := map[string]string{}
	if o.APIKey != "" {
		if o.AuthHeader != "" {
			headers[o.AuthHeader] = o.APIKey
		} else {
			headers["Authorization"] = "Bearer " + o.APIKey
		}
	}
	if o.SessionID != "" {
		headers[SessionHeader] = o.SessionID
	}
	for k, v := range o.ExtraHeaders {
		headers[k] = v
	}
	targetURL := o.BaseURL + "/chat/completions"
	if o.EndpointURL != "" {
		targetURL = o.EndpointURL
	}
	out, err := postJSONWithClient(ctx, o.HTTPClient, targetURL, headers, body)
	if err != nil {
		return "", TokenUsage{}, err
	}
	var env struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int      `json:"prompt_tokens"`
			CompletionTokens int      `json:"completion_tokens"`
			Cost             *float64 `json:"cost"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return "", TokenUsage{}, fmt.Errorf("decode chat-completions: %w", err)
	}
	if len(env.Choices) == 0 {
		return "", TokenUsage{}, fmt.Errorf("empty choices")
	}
	usage := TokenUsage{
		PromptTokens:     env.Usage.PromptTokens,
		CompletionTokens: env.Usage.CompletionTokens,
	}
	if env.Usage.Cost != nil {
		// OpenRouter reports provider-computed cost; canonical, no table.
		usage.USDEstimate = *env.Usage.Cost
	}
	if env.Choices[0].FinishReason == "length" {
		return "", usage, &truncError{"response truncated (finish_reason=length)"}
	}
	return env.Choices[0].Message.Content, usage, nil
}

// withSchemaInPrompt appends the schema doc to the user prompt for
// JSONObjectOnly adapters. Compact JSON — every call (first attempt and
// each repair) carries it, so it costs the fewest tokens that still spell
// out every field name and type. The system prompt already says "JSON",
// which DeepSeek's and z.ai's json_object mode require.
// ponytail: the doc goes in as-is, x-magpie hints and $schema included, the
// same document the json_schema wire path sends; strip them here if a live
// smoke shows a model echoing the hints or the tokens mattering.
func withSchemaInPrompt(user string, doc any) (string, error) {
	b, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("extract: marshal schema for prompt: %w", err)
	}
	return user + "\n\nJSON schema — emit ONLY one JSON object that validates against it:\n" + string(b), nil
}
