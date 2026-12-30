// Package embed provides a pure-stdlib embedding client targeting
// OpenAI-compatible POST /embeddings endpoints (Ollama, OpenAI, OpenRouter,
// or custom hosts) with automatic fallback to legacy Ollama /api/embeddings
// on HTTP 404.
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultOllamaBaseURL is the default local Ollama OpenAI-compatible base URL.
	DefaultOllamaBaseURL = "http://127.0.0.1:11434/v1"
	// DefaultOllamaModel is the default local Ollama embedding model.
	DefaultOllamaModel = "nomic-embed-text"
	// DefaultOpenAIBaseURL is the OpenAI API v1 base URL.
	DefaultOpenAIBaseURL = "https://api.openai.com/v1"
	// DefaultOpenAIModel is the default OpenAI embedding model.
	DefaultOpenAIModel = "text-embedding-3-small"
	// DefaultOpenRouterBaseURL is the OpenRouter API v1 base URL.
	DefaultOpenRouterBaseURL = "https://openrouter.ai/api/v1"
	// DefaultOpenRouterModel is the default OpenRouter embedding model.
	DefaultOpenRouterModel = "openai/text-embedding-3-small"

	defaultTimeout       = 30 * time.Second
	maxResponseBytes     = 32 << 20 // 32 MiB response guard
	maxErrorSnippetBytes = 512
)

// ErrInvalidProvider marks an unknown embedding provider or invalid endpoint configuration.
var ErrInvalidProvider = errors.New("embed: invalid provider")

// ErrRequestFailed marks a failed HTTP or protocol exchange with an embedding backend.
var ErrRequestFailed = errors.New("embed: request failed")

// Provider embeds batches of texts into dense float32 vectors.
type Provider interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Model() string
}

// OpenAICompatProvider calls an OpenAI-compatible POST <BaseURL>/embeddings
// endpoint, optionally falling back to legacy Ollama POST <origin>/api/embeddings
// when /embeddings returns HTTP 404.
type OpenAICompatProvider struct {
	BaseURL              string
	ModelName            string
	APIKey               string
	FallbackOllamaLegacy bool
	Client               *http.Client
}

// Model returns the configured embedding model identifier.
func (p *OpenAICompatProvider) Model() string { return p.ModelName }

// NewProvider constructs an embedding Provider for providerName
// ("ollama", "openai", "openrouter", or empty/custom when baseURL is provided).
func NewProvider(providerName, model, baseURL, apiKey string) (Provider, error) {
	name := strings.ToLower(strings.TrimSpace(providerName))
	model = strings.TrimSpace(model)
	baseURL = strings.TrimSpace(baseURL)

	var fallbackLegacy bool
	switch name {
	case "ollama":
		if baseURL == "" {
			baseURL = DefaultOllamaBaseURL
		} else {
			norm, err := normalizeOllamaEmbedBase(baseURL)
			if err != nil {
				return nil, err
			}
			baseURL = norm
		}
		if model == "" {
			model = DefaultOllamaModel
		}
		fallbackLegacy = true
	case "openai":
		if baseURL == "" {
			baseURL = DefaultOpenAIBaseURL
		}
		if model == "" {
			model = DefaultOpenAIModel
		}
	case "openrouter":
		if baseURL == "" {
			baseURL = DefaultOpenRouterBaseURL
		}
		if model == "" {
			model = DefaultOpenRouterModel
		}
	case "":
		if baseURL == "" {
			return nil, fmt.Errorf("%w: provider or base URL required", ErrInvalidProvider)
		}
		if model == "" {
			return nil, fmt.Errorf("%w: model required for custom embedding endpoint", ErrInvalidProvider)
		}
	default:
		return nil, fmt.Errorf("%w: unknown provider %q (want ollama|openai|openrouter)", ErrInvalidProvider, providerName)
	}

	if err := validateBaseURL(baseURL); err != nil {
		return nil, err
	}

	return &OpenAICompatProvider{
		BaseURL:              strings.TrimRight(baseURL, "/"),
		ModelName:            model,
		APIKey:               apiKey,
		FallbackOllamaLegacy: fallbackLegacy,
		Client:               &http.Client{Timeout: defaultTimeout},
	}, nil
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: invalid base URL %q", ErrInvalidProvider, raw)
	}
	if u.User != nil {
		return fmt.Errorf("%w: base URL must not contain userinfo credentials", ErrInvalidProvider)
	}
	return nil
}

func normalizeOllamaEmbedBase(raw string) (string, error) {
	if err := validateBaseURL(raw); err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: invalid ollama base URL %q: %w", ErrInvalidProvider, raw, err)
	}
	switch u.Path {
	case "", "/", "/v1", "/v1/":
		u.Path = "/v1"
		u.RawPath = ""
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (p *OpenAICompatProvider) httpClient() *http.Client {
	if p.Client != nil {
		return p.Client
	}
	return &http.Client{Timeout: defaultTimeout}
}

// Embed encodes texts into float32 embedding vectors in the same order as texts.
func (p *OpenAICompatProvider) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return [][]float32{}, nil
	}
	if strings.TrimSpace(p.BaseURL) == "" {
		return nil, fmt.Errorf("%w: empty base URL", ErrInvalidProvider)
	}
	if strings.TrimSpace(p.ModelName) == "" {
		return nil, fmt.Errorf("%w: empty model", ErrInvalidProvider)
	}

	payload, err := json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{
		Model: p.ModelName,
		Input: texts,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: encode request: %w", ErrRequestFailed, err)
	}

	endpoint := strings.TrimRight(p.BaseURL, "/") + "/embeddings"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %w", ErrRequestFailed, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}

	resp, err := p.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: post %s: %w", ErrRequestFailed, endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // response cleanup

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: read response: %w", ErrRequestFailed, err)
	}

	if resp.StatusCode == http.StatusNotFound && p.FallbackOllamaLegacy {
		return p.embedOllamaLegacy(ctx, texts)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: %s returned HTTP %d: %s", ErrRequestFailed, endpoint, resp.StatusCode, truncateErrorSnippet(body))
	}

	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("%w: decode response: %w", ErrRequestFailed, err)
	}
	if len(parsed.Data) != len(texts) {
		return nil, fmt.Errorf("%w: expected %d embeddings, got %d", ErrRequestFailed, len(texts), len(parsed.Data))
	}

	out := make([][]float32, len(texts))
	seen := make([]bool, len(texts))
	for _, item := range parsed.Data {
		if item.Index < 0 || item.Index >= len(texts) {
			return nil, fmt.Errorf("%w: out-of-range embedding index %d", ErrRequestFailed, item.Index)
		}
		if seen[item.Index] {
			return nil, fmt.Errorf("%w: duplicate embedding index %d", ErrRequestFailed, item.Index)
		}
		if len(item.Embedding) == 0 {
			return nil, fmt.Errorf("%w: empty embedding vector at index %d", ErrRequestFailed, item.Index)
		}
		seen[item.Index] = true
		out[item.Index] = item.Embedding
	}
	return out, nil
}

func (p *OpenAICompatProvider) embedOllamaLegacy(ctx context.Context, texts []string) ([][]float32, error) {
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%w: invalid base URL for legacy ollama fallback %q", ErrInvalidProvider, p.BaseURL)
	}
	endpoint := u.Scheme + "://" + u.Host + "/api/embeddings"

	out := make([][]float32, len(texts))
	for i, text := range texts {
		payload, err := json.Marshal(struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}{
			Model:  p.ModelName,
			Prompt: text,
		})
		if err != nil {
			return nil, fmt.Errorf("%w: encode legacy request: %w", ErrRequestFailed, err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("%w: build legacy request: %w", ErrRequestFailed, err)
		}
		req.Header.Set("Content-Type", "application/json")
		if p.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+p.APIKey)
		}
		resp, err := p.httpClient().Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: post %s: %w", ErrRequestFailed, endpoint, err)
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close() //nolint:errcheck // response cleanup
		if rerr != nil {
			return nil, fmt.Errorf("%w: read legacy response: %w", ErrRequestFailed, rerr)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("%w: %s returned HTTP %d: %s", ErrRequestFailed, endpoint, resp.StatusCode, truncateErrorSnippet(body))
		}
		var parsed struct {
			Embedding []float32 `json:"embedding"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, fmt.Errorf("%w: decode legacy response: %w", ErrRequestFailed, err)
		}
		if len(parsed.Embedding) == 0 {
			return nil, fmt.Errorf("%w: empty legacy embedding vector at index %d", ErrRequestFailed, i)
		}
		out[i] = parsed.Embedding
	}
	return out, nil
}

func truncateErrorSnippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > maxErrorSnippetBytes {
		return s[:maxErrorSnippetBytes]
	}
	return s
}
