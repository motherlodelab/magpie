// Package magpie provides a high-level Go library façade for fetching,
// cleaning, scraping, crawling, mapping, and extracting structured data from
// web pages without wiring internal store, config, or scrape dependencies by
// hand.
//
// Construct a [Client] with [New] and release its SQLite store and compiled
// WASM transform plugins with [Client.Close]. By default, scraping and corpus
// crawling run with zero LLM calls; pass [WithProvider] (or [WithExtractor] in
// tests) and a schema from [extract.ParseSchema] to enable structured
// extraction.
package magpie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/extract"
	"github.com/motherlodelab/magpie/scrape"
	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

// ErrClosed is returned when an operation is invoked on a closed [Client].
var ErrClosed = errors.New("magpie: client closed")

func resolveConfig(o clientOptions) (config.Config, error) {
	switch {
	case o.hasConfig:
		cfg := o.cfg
		if cfg.ExtractProvider == "" {
			cfg.ExtractProvider = "anthropic"
		}
		if cfg.Render == "" {
			cfg.Render = "auto"
		}
		if cfg.Format == "" {
			cfg.Format = "json"
		}
		return cfg, nil
	case o.configPath != "":
		return config.Load(o.configPath)
	case o.tempDB:
		return config.Config{
			ExtractProvider: "anthropic",
			Model:           config.DefaultModel("anthropic"),
			Render:          "auto",
			Format:          "json",
		}, nil
	default:
		return config.Load("")
	}
}

func (c *Client) scrapeDeps() scrape.Deps {
	return scrape.Deps{
		DB:             c.db,
		ExtractorFor:   c.extractorFor,
		APIKeyFor:      c.apiKeyFor,
		OAuthPreflight: c.oauthPreflight,
	}
}

func (c *Client) apiKeyFor(provider string) string {
	if c.extractor != nil {
		if c.cfg.APIKeyFlag != "" {
			return c.cfg.APIKeyFlag
		}
		return "custom"
	}
	if c.tempDB {
		isLLM := slices.Contains(config.LLMProviders(), strings.ToLower(provider))
		if c.cfg.APIKeyFlag != "" && isLLM {
			return c.cfg.APIKeyFlag
		}
		if v := os.Getenv(config.KeyEnvVar(provider)); v != "" {
			return v
		}
		if v := os.Getenv("MAGPIE_API_KEY"); v != "" && isLLM {
			return v
		}
		return ""
	}
	return c.cfg.APIKey(provider)
}

func (c *Client) oauthPreflight(provider string) error {
	if c.extractor != nil || c.tempDB {
		return nil
	}
	return extract.PreflightOAuth(extract.GoogleUltraClient{}, config.KeyringOAuthStore{}, provider)
}

// extractorFor mirrors cli/shared.go's provider wiring (LLM call logging,
// Ollama host resolution, OAuth store, and extract.BuildExtractorWith) without
// importing package cli.
func (c *Client) extractorFor(provider, key, model string, sch *extract.Schema, runID string) (extract.Extractor, error) {
	if c.extractor != nil {
		return c.extractor, nil
	}
	provider = strings.ToLower(provider)
	var ollamaHost string
	if provider == "ollama" {
		var err error
		ollamaHost, err = scrape.ResolveOllamaHost(c.cfg.OllamaHost)
		if err != nil {
			return nil, err
		}
	}
	logFn := func(purpose string, u extract.TokenUsage) {
		if err := c.db.LogLLMCall(runID, store.LLMCall{
			Provider:         provider,
			Model:            model,
			PromptTokens:     u.PromptTokens,
			CompletionTokens: u.CompletionTokens,
			USDEstimate:      u.USDEstimate,
			Purpose:          purpose,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: log llm call: %v\n", err)
		}
	}
	var oauthStore extract.OAuthCredentialStore
	if !c.tempDB {
		oauthStore = config.KeyringOAuthStore{}
	}
	return extract.BuildExtractorWith(extract.BuildOptions{
		Provider:        provider,
		APIKey:          key,
		Model:           model,
		SessionID:       runID,
		Schema:          sch,
		Log:             logFn,
		OAuthStore:      oauthStore,
		UserAgent:       extract.MagpieUA,
		OllamaHost:      ollamaHost,
		CustomBaseURL:   c.cfg.CustomBaseURL,
		AzureEndpoint:   c.cfg.AzureEndpoint,
		AzureDeployment: c.cfg.AzureDeployment,
		AzureAPIVersion: c.cfg.AzureAPIVersion,
		BedrockRegion:   c.cfg.BedrockRegion,
		VertexProject:   c.cfg.VertexProject,
		VertexLocation:  c.cfg.VertexLocation,
	})
}

func (c *Client) proposeFor(provider, key, model, runID string, maxCost float64) selector.ProposeFunc {
	return func(pctx context.Context, fields []string, trimmed string) (map[string]string, error) {
		props := make(map[string]any, len(fields))
		for _, f := range fields {
			props[f] = map[string]any{"type": "string"}
		}
		raw, err := json.Marshal(map[string]any{
			"type":                 "object",
			"properties":           props,
			"required":             fields,
			"additionalProperties": false,
		})
		if err != nil {
			return nil, err
		}
		asch, err := extract.ParseSchema(raw)
		if err != nil {
			return nil, err
		}
		pex, err := c.extractorFor(provider, key, model, asch, runID)
		if err != nil {
			return nil, err
		}
		if err := scrape.CheckCostCeiling(c.db, runID, provider, model, trimmed, maxCost); err != nil {
			return nil, err
		}
		res, err := pex.Extract(pctx, extract.ExtractInput{
			Markdown: "Propose one CSS selector per required field that extracts its value from the page below.\n\n" + trimmed,
			Schema:   asch,
			Purpose:  "synth",
		})
		if err != nil {
			return nil, err
		}
		out := make(map[string]string, len(fields))
		for _, f := range fields {
			if v, ok := res.Record[f].(string); ok && v != "" {
				out[f] = v
			}
		}
		return out, nil
	}
}
