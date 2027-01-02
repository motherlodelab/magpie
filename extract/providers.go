package extract

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Provider is one LLM backend name plus how it authenticates: per-call
// API keys (NeedsKey), browser OAuth (NeedsOAuth), or keyless local/CLI
// runtimes (ollama rides the local daemon, codex shells out to the user's
// logged-in CLI).
type Provider struct {
	Name       string
	NeedsKey   bool
	NeedsOAuth bool
}

// ErrUnknownProvider is wrapped by every unknown-provider error from
// BuildExtractor; callers match with errors.Is (cli maps it to a usage
// exit code, the bridge passes the message through verbatim).
var ErrUnknownProvider = errors.New("extract: unknown provider")

// DefaultOllamaBaseURL is the default OpenAI-compatible base URL for the
// local Ollama daemon.
const DefaultOllamaBaseURL = "http://127.0.0.1:11434/v1"

// ErrInvalidOllamaHost marks a malformed or path-carrying Ollama host URL.
var ErrInvalidOllamaHost = errors.New("extract: invalid ollama host")

// redactURL strips userinfo credentials before echoing a URL in an error.
func redactURL(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Redacted()
	}
	if i := strings.Index(raw, "://"); i >= 0 {
		rest := raw[i+3:]
		if at := strings.Index(rest, "@"); at >= 0 {
			return raw[:i+3] + "REDACTED@" + rest[at+1:]
		}
	}
	return raw
}

// NormalizeOllamaHost validates an Ollama host URL and normalises it to end
// in /v1. Empty input returns "", nil. Allowed paths are "", "/", "/v1",
// and "/v1/"; any other path is rejected with an error naming the path.
func NormalizeOllamaHost(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%w %q: must be an http:// or https:// URL with a host", ErrInvalidOllamaHost, redactURL(raw))
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: must not include userinfo credentials", ErrInvalidOllamaHost)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w %q: must not include a query or fragment", ErrInvalidOllamaHost, raw)
	}
	switch u.Path {
	case "", "/", "/v1", "/v1/":
		u.Path = "/v1"
		u.RawPath = ""
		return u.String(), nil
	default:
		return "", fmt.Errorf("%w %q: unexpected path %q (pass host root or /v1 only)", ErrInvalidOllamaHost, raw, u.Path)
	}
}

// providers is the canonical set, in ProviderHelp order: the same names
// every surface (cli flags, MCP, desktop Settings) must offer. Append new
// vendor families; sibling tiers of an existing vendor (gemini/google-ai-ultra,
// zai/zai-coding) sit adjacent to their sibling so users see them together.
var providers = []Provider{
	{Name: "anthropic", NeedsKey: true},
	{Name: "openai", NeedsKey: true},
	{Name: "ollama", NeedsKey: false},
	{Name: "openrouter", NeedsKey: true},
	{Name: "codex", NeedsKey: false},
	{Name: "opencode-go", NeedsKey: true},
	{Name: "opencode-zen", NeedsKey: true},
	{Name: "gemini", NeedsKey: true},
	// google-ai-ultra rides the Google AI Ultra third-party subscription
	// via Google OAuth + PKCE + DPoP on the Interactions API — flat-rate
	// sibling of `gemini`, kept adjacent to it.
	{Name: "google-ai-ultra", NeedsKey: false, NeedsOAuth: true},
	{Name: "deepseek", NeedsKey: true},
	{Name: "zai", NeedsKey: true},
	// zai-coding rides the GLM Coding Plan subscription (the Pi/Claude Code
	// tier) on its documented endpoint — a flat-rate sibling of `zai`, kept
	// adjacent to it and named so nobody lands on a plan-bound key by accident.
	{Name: "zai-coding", NeedsKey: true},
	{Name: "kimi", NeedsKey: true},
	{Name: "custom", NeedsKey: false},
	{Name: "groq", NeedsKey: true},
	{Name: "mistral", NeedsKey: true},
	{Name: "azure-openai", NeedsKey: true},
	{Name: "bedrock", NeedsKey: false},
	{Name: "vertex", NeedsKey: false},
}

// UsageMap shapes one TokenUsage for the JSON envelopes the CLI and MCP
// tool outputs share — one constructor so the agent-facing usage keys
// (provider, model, prompt_tokens, completion_tokens, usd_estimate)
// can never drift between surfaces.
func UsageMap(provider, model string, u TokenUsage) map[string]any {
	return map[string]any{
		"provider": provider, "model": model,
		"prompt_tokens":     u.PromptTokens,
		"completion_tokens": u.CompletionTokens,
		"usd_estimate":      u.USDEstimate,
	}
}

// Providers returns every supported LLM provider in canonical order.
// The one home for the provider list — derive help text, key checks and
// settings UIs from this, never from a hand-copied literal.
func Providers() []Provider {
	out := make([]Provider, len(providers))
	copy(out, providers)
	return out
}

// ProviderNames returns just the names, canonical order.
func ProviderNames() []string {
	out := make([]string, len(providers))
	for i, p := range providers {
		out[i] = p.Name
	}
	return out
}

// NeedsAPIKey reports whether provider requires an API key, derived from
// the registry (the Provider.NeedsKey field is the one home for the
// decision — hand-copied switches drift). "" stays keyless (scrape.Run's
// empty-provider path resolves the adapter later); unknown names fail
// closed (keyed) so a typo'd provider never spends silently.
func NeedsAPIKey(provider string) bool {
	if provider == "" {
		return false
	}
	for _, p := range providers {
		if p.Name == strings.ToLower(provider) {
			return p.NeedsKey
		}
	}
	return true
}

// NeedsOAuth reports whether provider authenticates via OAuth instead of
// an API key, derived from the registry.
func NeedsOAuth(provider string) bool {
	if provider == "" {
		return false
	}
	for _, p := range providers {
		if p.Name == strings.ToLower(provider) {
			return p.NeedsOAuth
		}
	}
	return false
}

// BuildOptions configures BuildExtractorWith. Callers that only need
// API-key providers can keep using BuildExtractor; OAuth providers (such
// as google-ai-ultra) receive their credential store, optional client
// override, and app User-Agent here.
type BuildOptions struct {
	Provider    string
	APIKey      string
	Model       string
	SessionID   string
	Schema      *Schema
	Log         func(string, TokenUsage)
	OAuthStore  OAuthCredentialStore
	UltraClient GoogleUltraClient
	UserAgent   string
	OllamaHost  string

	// Enterprise & custom OpenAI-compatible provider settings.
	CustomBaseURL   string
	AzureEndpoint   string
	AzureDeployment string
	AzureAPIVersion string
	BedrockRegion   string
	VertexProject   string
	VertexLocation  string

	// Hermetic test seams (never populated from user config).
	EndpointOverride string
	TokenURL         string
	HTTPClient       *http.Client
}

// BuildExtractor constructs the provider adapter for provider (case-
// insensitive). Adapters are lazy — construction dials nothing — except
// codex, whose Preflight shells out at build time so a broken CLI fails
// before any spend.
//
// sessionID is set as x-opencode-session on the Zen/Go adapters (their
// billing header). It is a parameter because SessionID lives on the
// concrete adapters, not on the Extractor interface; callers pass their
// run id.
func BuildExtractor(provider, apiKey, model, sessionID string, sch *Schema,
	log func(string, TokenUsage)) (Extractor, error) {
	return BuildExtractorWith(BuildOptions{
		Provider:  provider,
		APIKey:    apiKey,
		Model:     model,
		SessionID: sessionID,
		Schema:    sch,
		Log:       log,
	})
}

// BuildExtractorWith is the options-based constructor behind BuildExtractor,
// supporting OAuth-backed providers alongside API-key and keyless providers.
func BuildExtractorWith(opts BuildOptions) (Extractor, error) {
	// Normalize once: adapters log this id into llm_calls, so raw input
	// casing must never fork the accounting.
	provider := strings.ToLower(opts.Provider)
	apiKey, model, sessionID, sch, log := opts.APIKey, opts.Model, opts.SessionID, opts.Schema, opts.Log
	switch provider {
	case "openai":
		a := NewOpenAI("", apiKey, model, sch)
		a.Log = log
		return a, nil
	case "ollama":
		// The local daemon's OpenAI-compatible endpoint. Without it the
		// adapter's api.openai.com default receives the page text.
		a := NewOpenAI(DefaultOllamaBaseURL, apiKey, model, sch)
		if host, err := NormalizeOllamaHost(opts.OllamaHost); err != nil {
			return nil, err
		} else if host != "" {
			// Set after NewOpenAI so MAGPIE_BASE_URL does not clobber an
			// explicit Ollama host (OllamaHost > MAGPIE_BASE_URL > default).
			a.BaseURL = host
		}
		a.Log = log
		return a, nil
	case "anthropic":
		a := NewAnthropic("", apiKey, model, sch)
		a.Log = log
		return a, nil
	case "openrouter":
		a := NewOpenAI("https://openrouter.ai/api/v1", apiKey, model, sch)
		a.Provider = provider
		a.Log = log
		a.ExtraHeaders = map[string]string{
			"HTTP-Referer": "https://github.com/motherlodelab/magpie",
			"X-Title":      "magpie",
		}
		// Hard schema routing: without require_parameters OpenRouter may
		// route to an upstream that treats the schema as a hint.
		a.BodyExtra = map[string]any{"provider": map[string]any{"require_parameters": true}}
		return a, nil
	case "opencode-go", "opencode-zen":
		return buildZenExtractor(provider, apiKey, model, sessionID, sch, log)
	case "gemini":
		// Google's OpenAI compatibility layer (AI Studio API key — a
		// Gemini Advanced / Google One subscription has no API surface).
		// json_schema is accepted in real-time mode, so the strict path rides.
		a := NewOpenAI("https://generativelanguage.googleapis.com/v1beta/openai", apiKey, model, sch)
		a.Provider, a.Log = provider, log
		return a, nil
	case "google-ai-ultra":
		client := opts.UltraClient
		if client.ClientID == "" && client.ClientSecret == "" {
			if resolved, err := ResolveGoogleUltraClient(); err == nil {
				client = resolved
			}
		}
		var tokens *GoogleUltraTokenSource
		if opts.OAuthStore != nil {
			tokens = NewGoogleUltraTokenSource(client, opts.OAuthStore)
		}
		a := NewGoogleUltra("", model, sch, tokens)
		a.Log = log
		if opts.UserAgent != "" {
			a.UserAgent = opts.UserAgent
		}
		return a, nil
	case "deepseek":
		a := NewOpenAI("https://api.deepseek.com", apiKey, model, sch)
		a.Provider, a.Log, a.JSONObjectOnly = provider, log, true
		return a, nil
	case "zai":
		// Pay-as-you-go endpoint; the GLM Coding Plan has its own base
		// (non-goal here). response_format is json_object on GLM-5.4/5.3.
		a := NewOpenAI("https://api.z.ai/api/paas/v4", apiKey, model, sch)
		a.Provider, a.Log, a.JSONObjectOnly = provider, log, true
		return a, nil
	case "kimi":
		// Moonshot's intl endpoint (the CN base is a non-goal); json_schema
		// strict output is documented on K3, so the strict path rides.
		a := NewOpenAI("https://api.moonshot.ai/v1", apiKey, model, sch)
		a.Provider, a.Log = provider, log
		return a, nil
	case "zai-coding":
		// z.ai's GLM Coding Plan endpoint (OpenAI-compatible; the same GLM-5.x
		// models and json_object-only response_format as `zai`, on a flat
		// subscription instead of per-token billing). z.ai limits the plan to
		// its listed tools — magpie is not on that list; the row is opt-in and
		// the README says so.
		a := NewOpenAI("https://api.z.ai/api/coding/paas/v4", apiKey, model, sch)
		a.Provider, a.Log, a.JSONObjectOnly = provider, log, true
		return a, nil
	case "codex":
		a := NewCodexExec(model, sch, log)
		if err := a.Preflight(); err != nil {
			return nil, err
		}
		return a, nil
	case "custom":
		base := strings.TrimSpace(opts.CustomBaseURL)
		if base == "" {
			base = strings.TrimSpace(os.Getenv("MAGPIE_CUSTOM_BASE_URL"))
		}
		if base == "" {
			return nil, errors.New("extract: custom provider requires custom_base_url (set via `magpie config set custom_base_url <url>` or MAGPIE_CUSTOM_BASE_URL)")
		}
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("extract: invalid custom_base_url %q: must be an http:// or https:// URL with a host", redactURL(base))
		}
		if u.User != nil {
			return nil, errors.New("extract: custom_base_url must not include userinfo credentials")
		}
		a := NewOpenAI("", apiKey, model, sch)
		// Set after NewOpenAI so MAGPIE_BASE_URL never clobbers custom_base_url.
		a.BaseURL = strings.TrimRight(base, "/")
		a.Provider, a.Log, a.HTTPClient = provider, log, opts.HTTPClient
		return a, nil
	case "groq":
		a := NewOpenAI("https://api.groq.com/openai/v1", apiKey, model, sch)
		a.Provider, a.Log, a.HTTPClient = provider, log, opts.HTTPClient
		return a, nil
	case "mistral":
		a := NewOpenAI("https://api.mistral.ai/v1", apiKey, model, sch)
		a.Provider, a.Log, a.HTTPClient = provider, log, opts.HTTPClient
		return a, nil
	case "azure-openai":
		targetURL := strings.TrimSpace(opts.EndpointOverride)
		if targetURL == "" {
			ep := strings.TrimSpace(opts.AzureEndpoint)
			if ep == "" {
				ep = strings.TrimSpace(os.Getenv("MAGPIE_AZURE_ENDPOINT"))
			}
			dep := strings.TrimSpace(opts.AzureDeployment)
			if dep == "" {
				dep = strings.TrimSpace(os.Getenv("MAGPIE_AZURE_DEPLOYMENT"))
			}
			ver := strings.TrimSpace(opts.AzureAPIVersion)
			if ver == "" {
				ver = strings.TrimSpace(os.Getenv("MAGPIE_AZURE_API_VERSION"))
			}
			if ver == "" {
				ver = "2024-10-21"
			}
			if ep == "" || dep == "" {
				return nil, errors.New("extract: azure-openai requires azure_endpoint and azure_deployment (set in config.yaml or MAGPIE_AZURE_ENDPOINT / MAGPIE_AZURE_DEPLOYMENT)")
			}
			u, err := url.Parse(ep)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, fmt.Errorf("extract: invalid azure_endpoint %q: must be an http:// or https:// URL with a host", redactURL(ep))
			}
			if u.User != nil {
				return nil, errors.New("extract: azure_endpoint must not include userinfo credentials")
			}
			targetURL = fmt.Sprintf("%s/openai/deployments/%s/chat/completions?api-version=%s",
				strings.TrimRight(ep, "/"), url.PathEscape(dep), url.QueryEscape(ver))
		}
		a := NewOpenAI("", apiKey, model, sch)
		a.Provider = provider
		a.Log = log
		a.AuthHeader = "api-key"
		a.EndpointURL = targetURL
		a.HTTPClient = opts.HTTPClient
		return a, nil
	case "bedrock":
		a := NewBedrock(opts.BedrockRegion, model, sch)
		a.Log = log
		a.EndpointOverride = opts.EndpointOverride
		a.HTTPClient = opts.HTTPClient
		return a, nil
	case "vertex":
		tokens := newVertexTokenSource(apiKey, opts.TokenURL, opts.HTTPClient)
		a := NewVertex(opts.VertexProject, opts.VertexLocation, model, sch, tokens)
		a.Log = log
		a.EndpointOverride = opts.EndpointOverride
		a.HTTPClient = opts.HTTPClient
		if a.EndpointOverride == "" && a.Project == "" {
			return nil, errors.New("extract: vertex requires vertex_project (set in config.yaml or GOOGLE_CLOUD_PROJECT)")
		}
		return a, nil
	default:
		return nil, fmt.Errorf("%w %q (want %s)", ErrUnknownProvider, provider, strings.Join(ProviderNames(), "|"))
	}
}

// buildZenExtractor builds the OpenCode Go/Zen adapter: base URL per
// billing (flat plan vs pay-as-you-go credits), adapter per model prefix,
// session + UA headers on every call.
func buildZenExtractor(provider, apiKey, model, sessionID string, sch *Schema,
	log func(string, TokenUsage)) (Extractor, error) {
	base := "https://opencode.ai/zen/v1"
	if provider == "opencode-go" {
		base = "https://opencode.ai/zen/go/v1"
	}
	headers := map[string]string{"User-Agent": MagpieUA}
	if ZenUsesMessages(model) {
		a := NewAnthropic(base, apiKey, model, sch)
		a.Provider, a.SessionID, a.ExtraHeaders, a.Log = provider, sessionID, headers, log
		return a, nil
	}
	a := NewOpenAI(base, apiKey, model, sch)
	a.Provider, a.SessionID, a.ExtraHeaders, a.Log = provider, sessionID, headers, log
	return a, nil
}
