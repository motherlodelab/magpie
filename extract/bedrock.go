package extract

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/internal/sigv4"
)

const (
	defaultBedrockRegion = "us-east-1"
	defaultBedrockModel  = "anthropic.claude-3-5-sonnet-20241022-v2:0"
)

// BedrockAdapter calls the AWS Bedrock Converse API using pure-stdlib SigV4
// signing (internal/sigv4) with AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY and
// optional AWS_SESSION_TOKEN.
type BedrockAdapter struct {
	Region           string
	Model            string
	EndpointOverride string
	HTTPClient       *http.Client
	Log              func(purpose string, usage TokenUsage)
	now              func() time.Time
	schema           *Schema
}

// NewBedrock constructs a BedrockAdapter with region and model defaults.
func NewBedrock(region, model string, sch *Schema) *BedrockAdapter {
	region = strings.TrimSpace(region)
	if region == "" {
		if v := strings.TrimSpace(os.Getenv("AWS_REGION")); v != "" {
			region = v
		} else if v := strings.TrimSpace(os.Getenv("AWS_DEFAULT_REGION")); v != "" {
			region = v
		} else {
			region = defaultBedrockRegion
		}
	}
	model = strings.TrimSpace(model)
	if model == "" {
		model = defaultBedrockModel
	}
	return &BedrockAdapter{
		Region: region,
		Model:  model,
		now:    time.Now,
		schema: sch,
	}
}

func (b *BedrockAdapter) Name() string { return "bedrock" }

func (b *BedrockAdapter) Extract(ctx context.Context, in ExtractInput) (ExtractResult, error) {
	if in.Schema == nil {
		in.Schema = b.schema
	}
	if in.Schema == nil {
		return ExtractResult{}, errors.New("extract: nil schema")
	}
	doc, err := schemaDoc(in.Schema.Raw)
	if err != nil {
		return ExtractResult{}, err
	}
	call := func(ctx context.Context, system, user string) (string, TokenUsage, error) {
		return b.promptOnce(ctx, system, user, doc, in.Images)
	}
	return runRepairLoop(ctx, call, b.Log, in, b.Name(), b.Model)
}

func (b *BedrockAdapter) PromptText(ctx context.Context, system, user string) (string, TokenUsage, error) {
	return b.promptOnce(ctx, system, user, nil, nil)
}

func (b *BedrockAdapter) endpoint() string {
	if b.EndpointOverride != "" {
		return b.EndpointOverride
	}
	return fmt.Sprintf("https://bedrock-runtime.%s.amazonaws.com/model/%s/converse",
		b.Region, url.PathEscape(b.Model))
}

func bedrockImageFormat(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "image/jpeg", "image/jpg":
		return "jpeg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	default:
		return "png"
	}
}

func (b *BedrockAdapter) promptOnce(ctx context.Context, system, user string, doc any, images []ImageInput) (string, TokenUsage, error) {
	accessKey := strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID"))
	secretKey := strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY"))
	sessionToken := strings.TrimSpace(os.Getenv("AWS_SESSION_TOKEN"))
	if accessKey == "" || secretKey == "" {
		return "", TokenUsage{}, errors.New("bedrock: missing AWS credentials (set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY)")
	}

	if doc != nil {
		var err error
		if user, err = withSchemaInPrompt(user, doc); err != nil {
			return "", TokenUsage{}, err
		}
	}

	content := make([]any, 0, len(images)+1)
	for _, img := range images {
		content = append(content, map[string]any{
			"image": map[string]any{
				"format": bedrockImageFormat(img.MediaType),
				"source": map[string]any{
					"bytes": base64.StdEncoding.EncodeToString(img.Data),
				},
			},
		})
	}
	content = append(content, map[string]any{"text": user})

	payload := map[string]any{
		"messages": []any{
			map[string]any{
				"role":    "user",
				"content": content,
			},
		},
	}
	if system != "" {
		payload["system"] = []any{map[string]any{"text": system}}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return "", TokenUsage{}, fmt.Errorf("bedrock: marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint(), bytes.NewReader(raw))
	if err != nil {
		return "", TokenUsage{}, fmt.Errorf("bedrock: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	nowFn := b.now
	if nowFn == nil {
		nowFn = time.Now
	}
	sigv4.SignRequest(req, sigv4.Params{
		PayloadHash:      sigv4.SHA256Hex(raw),
		AccessKey:        accessKey,
		SecretKey:        secretKey,
		SessionToken:     sessionToken,
		Region:           b.Region,
		Service:          "bedrock",
		DoubleEncodePath: true,
		Now:              nowFn(),
	})

	client := b.HTTPClient
	if client == nil {
		client = httpClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", TokenUsage{}, fmt.Errorf("bedrock: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // body fully read below; close error unactionable

	out, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return "", TokenUsage{}, fmt.Errorf("bedrock: read response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", TokenUsage{}, fmt.Errorf("bedrock: HTTP %d: %s", resp.StatusCode, truncate(out, 500))
	}

	var env struct {
		Output struct {
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		} `json:"output"`
		StopReason string `json:"stopReason"`
		Usage      struct {
			InputTokens  int `json:"inputTokens"`
			OutputTokens int `json:"outputTokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return "", TokenUsage{}, fmt.Errorf("bedrock: decode converse response: %w", err)
	}

	usage := TokenUsage{
		PromptTokens:     env.Usage.InputTokens,
		CompletionTokens: env.Usage.OutputTokens,
	}
	if env.StopReason == "max_tokens" {
		return "", usage, &truncError{"response truncated (stopReason=max_tokens)"}
	}
	var sb strings.Builder
	for _, block := range env.Output.Message.Content {
		sb.WriteString(block.Text)
	}
	if sb.Len() == 0 {
		return "", usage, errors.New("bedrock: empty content in converse response")
	}
	return sb.String(), usage, nil
}
