package extract

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v5"
)

// GoogleUltraBaseURL is the default Interactions API base URL.
const GoogleUltraBaseURL = "https://generativelanguage.googleapis.com/v1beta"

// GoogleUltraAdapter calls Google's Interactions API (:createPerUserQuota)
// using an OAuth Bearer token from GoogleUltraTokenSource (no DPoP header
// on model calls).
type GoogleUltraAdapter struct {
	BaseURL    string
	Model      string
	UserAgent  string
	Log        func(purpose string, usage TokenUsage)
	Tokens     *GoogleUltraTokenSource
	HTTPClient *http.Client
	schema     *Schema
}

// NewGoogleUltra constructs a GoogleUltraAdapter. MAGPIE_BASE_URL overrides
// baseURL for hermetic tests, matching NewOpenAI/NewAnthropic.
func NewGoogleUltra(baseURL, model string, sch *Schema, tokens *GoogleUltraTokenSource) *GoogleUltraAdapter {
	if baseURL == "" {
		baseURL = GoogleUltraBaseURL
	}
	if v := os.Getenv("MAGPIE_BASE_URL"); v != "" {
		baseURL = v
	}
	return &GoogleUltraAdapter{
		BaseURL:   baseURL,
		Model:     model,
		UserAgent: "magpie/dev",
		Tokens:    tokens,
		schema:    sch,
	}
}

func (g *GoogleUltraAdapter) Name() string { return googleUltraProviderID }

func (g *GoogleUltraAdapter) Extract(ctx context.Context, in ExtractInput) (ExtractResult, error) {
	if len(in.Images) > 0 {
		return ExtractResult{}, fmt.Errorf("extract: provider %s: %w", g.Name(), ErrVisionUnsupported)
	}
	if in.Schema == nil {
		in.Schema = g.schema
	}
	if in.Schema == nil {
		return ExtractResult{}, fmt.Errorf("extract: nil schema")
	}
	doc, err := schemaDoc(in.Schema.Raw)
	if err != nil {
		return ExtractResult{}, err
	}
	call := func(ctx context.Context, system, user string) (string, TokenUsage, error) {
		return g.promptOnce(ctx, system, user, doc)
	}
	return runRepairLoop(ctx, call, g.Log, in, g.Name(), g.Model)
}

// PromptText is the schema-less plain-text path (Summarize, extract --prompt).
func (g *GoogleUltraAdapter) PromptText(ctx context.Context, system, user string) (string, TokenUsage, error) {
	return g.promptOnce(ctx, system, user, nil)
}

func (g *GoogleUltraAdapter) client() *http.Client {
	if g.HTTPClient != nil {
		return g.HTTPClient
	}
	return httpClient
}

// maxPerMinuteRetries bounds automatic retries on transient per-minute 429s.
const maxPerMinuteRetries = 3

func (g *GoogleUltraAdapter) promptOnce(ctx context.Context, system, user string, doc any) (string, TokenUsage, error) {
	if g.Tokens == nil {
		return "", TokenUsage{}, ErrNotSignedIn
	}
	if doc != nil {
		var err error
		if user, err = withSchemaInPrompt(user, doc); err != nil {
			return "", TokenUsage{}, err
		}
	}
	payload := map[string]any{
		"model":  g.Model,
		"store":  false,
		"stream": true,
		"input": []any{
			map[string]any{
				"type": "user_input",
				"content": []any{
					map[string]any{"type": "text", "text": user},
				},
			},
		},
	}
	if system != "" {
		payload["system_instruction"] = system
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", TokenUsage{}, fmt.Errorf("marshal interactions request: %w", err)
	}

	endpoint := strings.TrimRight(g.BaseURL, "/") + "/interactions:createPerUserQuota"
	ua := g.UserAgent
	if ua == "" {
		ua = "magpie/dev"
	}

	bo := backoff.NewExponentialBackOff()
	bo.InitialInterval = 100 * time.Millisecond
	bo.MaxInterval = 2 * time.Second
	bo.Reset()

	for attempt := 0; attempt < maxPerMinuteRetries; attempt++ {
		token, err := g.Tokens.Token(ctx)
		if err != nil {
			return "", TokenUsage{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
		if err != nil {
			return "", TokenUsage{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("User-Agent", ua)

		resp, err := g.client().Do(req)
		if err != nil {
			return "", TokenUsage{}, err
		}
		if resp.StatusCode/100 == 2 {
			text, usage, perr := parseInteractionsSSE(resp.Body)
			_ = resp.Body.Close() //nolint:errcheck // stream consumed; close error unactionable
			return text, usage, perr
		}

		// Read full error body (bounded at 1 MiB) instead of postJSON's 500-byte
		// truncation so google.rpc.Status details survive classification intact.
		errBody, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close() //nolint:errcheck // body read above
		if rerr != nil {
			return "", TokenUsage{}, rerr
		}
		classified := classifyGoogleInteractionsError(resp.StatusCode, resp.Header, errBody, g.Model)
		if classified.final || attempt == maxPerMinuteRetries-1 {
			return "", TokenUsage{}, classified.asError()
		}

		wait := bo.NextBackOff()
		if classified.retryAfter > 0 {
			wait = classified.retryAfter
		}
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline); rem <= 0 {
				return "", TokenUsage{}, ctx.Err()
			} else if wait > rem {
				wait = rem
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", TokenUsage{}, ctx.Err()
		case <-timer.C:
		}
	}
	return "", TokenUsage{}, errors.New("extract: google-ai-ultra retry loop exhausted")
}

type interactionsSSEEvent struct {
	EventType string `json:"event_type"`
	Index     int    `json:"index"`
	Step      struct {
		Type string `json:"type"`
	} `json:"step"`
	Delta struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"delta"`
	Interaction struct {
		Status string `json:"status"`
		Usage  *struct {
			TotalInputTokens   int `json:"total_input_tokens"`
			TotalOutputTokens  int `json:"total_output_tokens"`
			TotalThoughtTokens int `json:"total_thought_tokens"`
		} `json:"usage"`
	} `json:"interaction"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func parseInteractionsSSE(r io.Reader) (string, TokenUsage, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 10<<20)

	stepTypes := map[int]string{}
	var text strings.Builder
	var usage TokenUsage
	var status string
	var dataLines []string

	processEvent := func() (done bool, err error) {
		if len(dataLines) == 0 {
			return false, nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		payload = strings.TrimSpace(payload)
		if payload == "" || payload == "[DONE]" {
			return false, nil
		}
		var ev interactionsSSEEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return false, fmt.Errorf("decode google interactions event: %w", err)
		}
		switch ev.EventType {
		case "step.start":
			stepTypes[ev.Index] = ev.Step.Type
		case "step.delta":
			if stepTypes[ev.Index] == "model_output" && ev.Delta.Type == "text" {
				text.WriteString(ev.Delta.Text)
			}
		case "step.stop":
			delete(stepTypes, ev.Index)
		case "interaction.completed":
			status = ev.Interaction.Status
			if ev.Interaction.Usage != nil {
				usage.PromptTokens = ev.Interaction.Usage.TotalInputTokens
				usage.CompletionTokens = ev.Interaction.Usage.TotalOutputTokens + ev.Interaction.Usage.TotalThoughtTokens
				usage.USDEstimate = 0
			}
			return true, nil
		case "error":
			msg := "Google stream error"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			return false, errors.New(msg)
		}
		return false, nil
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			done, err := processEvent()
			if err != nil {
				return "", usage, err
			}
			if done {
				break
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // SSE comment / keepalive
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimPrefix(line[5:], " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return "", usage, fmt.Errorf("read google interactions stream: %w", err)
	}
	// Flush any trailing event not terminated by a blank line.
	if status == "" && len(dataLines) > 0 {
		if _, err := processEvent(); err != nil {
			return "", usage, err
		}
	}

	if status == "" {
		return "", usage, errors.New("extract: google stream ended before interaction.completed")
	}
	if status == "incomplete" {
		return "", usage, &truncError{"response truncated (status=incomplete)"}
	}
	if status != "completed" {
		return "", usage, fmt.Errorf("interaction ended with status %s", status)
	}
	return text.String(), usage, nil
}
