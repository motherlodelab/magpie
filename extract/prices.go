package extract

import (
	"slices"
	"strings"
)

// pricedModel is one row of the cost data; priceGroup is one vendor
// family's ordered catalogue — flagship first, the order a tooltip shows.
type pricedModel struct {
	model   string
	in, out float64
}

type priceGroup struct {
	name   string
	models []pricedModel
}

// priceGroups is the cost data: USD per 1M tokens in/out per model id,
// keyed by the id exactly as the adapter logs it (a date-stamped alias or
// any other spelling takes CostFor's warned fallback).
//
// Re-confirmed 2026-12-20 against each vendor's own pricing page:
//
//	OpenAI        developers.openai.com/api/docs/pricing   (Standard tier)
//	Anthropic     platform.claude.com/docs/en/about-claude/pricing
//	Google        aistudio.google.com/docs/pricing
//	DeepSeek      api-docs.deepseek.com/quick_start/pricing
//	z.ai          docs.z.ai/guides/overview/pricing
//	Kimi          platform.kimi.ai/docs/pricing/chat
//	OpenCode Zen  opencode.ai/zen (ids: opencode.ai/docs/zen)
//
// Booking rules, so a cap never under-counts:
//   - Time-based variance (DeepSeek peak vs off-peak, Google's promo end
//     dates, Zen's %-off list prices): the higher, list rate is booked.
//   - Prompt-size tiers (OpenAI >272K input, Gemini 3.1 Pro >200K, Haiku 5.5
//     >100K): the standard tier is booked — a magpie prompt is a page
//     (~3K tokens), far below every threshold. ponytail: a tier-aware row
//     is the upgrade if a research prompt ever crosses one.
//   - Speed tiers are not booked: magpie never requests one (Zen's *-fast
//     variants are separate ids with their own rows).
//   - An id several providers serve (Zen's discounts, OpenRouter's markup)
//     books the highest per-component list price — indexPrices applies it
//     wherever two groups carry the same id. OpenRouter's reported
//     usage.cost wins whenever it is present.
//   - Retired or limited-availability models (Claude Sonnet 4.5, Mythos,
//     Kimi K2) are not listed.
var priceGroups = []priceGroup{
	{name: "openai", models: []pricedModel{
		{"gpt-6.3-astra", 8.00, 40.00},
		{"gpt-6.2-astra", 8.00, 40.00},
		{"gpt-6-astra", 10.00, 50.00},
		{"gpt-6.2-sol", 2.00, 10.00},
		{"gpt-6.1-sol", 2.00, 10.00},
		{"gpt-6-sol", 2.00, 10.00},
		{"gpt-6.1-terra", 1.00, 5.00},
		{"gpt-6-luna", 0.10, 0.50},
		{"gpt-5.6-sol", 5.00, 30.00},
		{"gpt-5.6-terra", 2.00, 12.00},
		{"gpt-5.6-luna", 0.20, 1.20},
		{"gpt-5.5", 5.00, 30.00},
		{"gpt-5.5-pro", 30.00, 180.00},
		{"gpt-5.4", 2.50, 15.00},
		{"gpt-5.4-pro", 30.00, 180.00},
		{"gpt-5.4-mini", 0.75, 4.50},
		{"gpt-5.4-nano", 0.20, 1.25},
		{"gpt-5.2", 1.75, 14.00},
		{"gpt-5.2-pro", 21.00, 168.00},
		{"gpt-5.1", 1.25, 10.00},
		{"gpt-4.1", 2.00, 8.00},
		{"gpt-4.1-mini", 0.40, 1.60},
		{"gpt-4o", 2.50, 10.00},
		{"gpt-4o-mini", 0.15, 0.60},
		{"gpt-5-nano", 0.05, 0.40}, // deprecated at OpenAI; still listed by Zen
	}},
	// OpenAI codex ids — subscription-only at OpenAI (flat via `codex`),
	// pay-as-you-go on Zen, whose list prices these are.
	{name: "openai-codex", models: []pricedModel{
		{"gpt-5.3-codex", 1.75, 14.00},
		{"gpt-5.3-codex-spark", 1.75, 14.00},
		{"gpt-5.1-codex", 1.07, 8.50},
		{"gpt-5.1-codex-max", 1.25, 10.00},
		{"gpt-5.1-codex-mini", 0.25, 2.00},
		{"gpt-5", 1.07, 8.50},
		{"gpt-5-codex", 1.07, 8.50},
	}},
	{name: "anthropic", models: []pricedModel{
		{"claude-opus-5-5", 4.00, 20.00},
		{"claude-sonnet-5-5", 2.00, 10.00},
		{"claude-haiku-5-5", 0.10, 0.50}, // ≤100K-token prompts
		{"claude-fable-5-2", 8.00, 40.00},
		{"claude-fable-5-1", 10.00, 50.00},
		{"claude-fable-5", 10.00, 50.00},
		{"claude-opus-5", 5.00, 25.00},
		{"claude-opus-4-8", 5.00, 25.00},
		{"claude-opus-4-7", 5.00, 25.00},
		{"claude-opus-4-6", 5.00, 25.00},
		{"claude-opus-4-5", 5.00, 25.00},
		{"claude-sonnet-5", 2.00, 10.00},
		{"claude-sonnet-4-6", 3.00, 15.00},
		{"claude-haiku-4-5", 1.00, 5.00},
	}},
	// Google Gemini (AI Studio). The 3.x Flash promo (half price) ends
	// Dec 31 2026; the full rate is booked.
	{name: "google", models: []pricedModel{
		{"gemini-4-carbon", 4.00, 20.00},
		{"gemini-4-neon", 3.00, 15.00},
		{"gemini-4-hydrogen", 1.50, 7.50},
		{"gemini-helium", 1.50, 7.50},
		{"gemini-3.8-flash", 1.50, 7.50},
		{"gemini-3.6-flash", 1.50, 7.50},
		{"gemini-3.5-flash-lite", 0.30, 2.50},
		{"gemini-omni-1.2-flash", 1.50, 9.00},
		{"gemini-3.1-pro-preview", 2.00, 12.00}, // ≤200K-token prompts
		{"gemini-3.1-flash-lite", 0.25, 1.50},
		{"gemini-3-flash-preview", 0.50, 3.00},
		{"gemini-2.5-pro", 1.25, 10.00},
		{"gemini-2.5-flash", 0.30, 2.50},
		{"gemini-2.5-flash-lite", 0.10, 0.40},
	}},
	// DeepSeek — peak rates (off-peak is half).
	{name: "deepseek", models: []pricedModel{
		{"deepseek-flash", 0.30, 1.20},
		{"deepseek-v4-pro", 1.32, 3.96},
		{"deepseek-v4-flash", 0.30, 1.20}, // retired alias, served by deepseek-flash at its price
	}},
	// z.ai — pay-as-you-go list prices.
	{name: "zai", models: []pricedModel{
		{"glm-5.4", 1.40, 4.40},
		{"glm-5.3", 1.40, 4.40},
		{"glm-5.3-flashx", 0.37, 1.25},
		{"glm-5.3-flash", 0.15, 0.50},
		{"glm-5.2", 1.40, 4.40},
		{"glm-5.1", 1.40, 4.40},
		{"glm-5", 1.00, 3.20},
		{"glm-4.7", 0.60, 2.20},
		{"glm-4.6", 0.60, 2.20},
	}},
	// Kimi / Moonshot.
	{name: "kimi", models: []pricedModel{
		{"kimi-k3.1-pro", 2.00, 10.00},
		{"kimi-k3.1-pro-highspeed", 4.00, 20.00},
		{"kimi-k3", 3.00, 15.00},
	}},
	// OpenRouter — only the default: OpenRouter reports usage.cost, which
	// wins. The row is the fallback for when it is absent (OpenAI's rate).
	{name: "openrouter", models: []pricedModel{
		{"openai/gpt-4o-mini", 0.15, 0.60},
	}},
	// OpenCode Zen-only ids (list prices; Zen's current %-off is promo).
	{name: "zen", models: []pricedModel{
		{"deepseek-v4.1-flash", 0.30, 1.20},
		{"deepseek-v4.1-flash-fast", 0.60, 2.40},
		{"deepseek-v4.1-flash-ultra-fast", 1.20, 4.80},
		{"deepseek-v4-pro", 1.74, 3.48},
		{"glm-5.3-fast", 2.80, 8.80},
		{"kimi-k3.1-pro-fast", 4.00, 20.00},
		{"grok-4.7", 2.00, 6.00},
		{"grok-build-0.1", 1.00, 2.00},
		{"minimax-m3", 0.30, 1.20},
		{"mistral-large-4", 0.68, 2.09},
		{"muse-ember-1.1", 0.07, 0.35},
		{"muse-spark-1.3", 1.25, 4.25},
		{"muse-wonder-1.0", 4.00, 20.00},
		{"qwen3.6-plus", 0.50, 3.00},
		{"qwen3.8-flash", 0.15, 0.47},
		{"qwen3.8-max", 2.00, 6.00},
		{"qwen3.8-omni-flash", 0.113, 0.382},
		{"amazon-ergo-1.0", 1.10, 3.30},
	}},
	// Groq — hosted open-weights inference.
	{name: "groq", models: []pricedModel{
		{"llama-3.3-70b-versatile", 0.59, 0.79},
		{"llama-3.1-8b-instant", 0.05, 0.08},
	}},
	// Mistral AI — La Plateforme API.
	{name: "mistral", models: []pricedModel{
		{"mistral-large-latest", 2.00, 6.00},
		{"mistral-small-latest", 0.10, 0.30},
	}},
	// AWS Bedrock — Converse API model IDs.
	{name: "bedrock", models: []pricedModel{
		{"anthropic.claude-3-5-sonnet-20241022-v2:0", 3.00, 15.00},
		{"anthropic.claude-3-5-haiku-20241022-v1:0", 0.80, 4.00},
	}},
}

// priceTable is the lookup view CostFor and EstimateCost use: every id
// across the groups; where two groups carry one id (deepseek-v4-pro at
// DeepSeek and at Zen), the higher rate per component wins.
var priceTable = indexPrices()

func indexPrices() map[string][2]float64 {
	n := 0
	for _, g := range priceGroups {
		n += len(g.models)
	}
	m := make(map[string][2]float64, n)
	for _, g := range priceGroups {
		for _, r := range g.models {
			cur := m[r.model]
			cur[0] = max(cur[0], r.in)
			cur[1] = max(cur[1], r.out)
			m[r.model] = cur
		}
	}
	return m
}

// Billing kinds (Pricing.Billing).
const (
	BillingMetered = "metered" // the price table books each call
	BillingUsage   = "usage"   // the provider reports each call's cost (OpenRouter usage.cost)
	BillingFlat    = "flat"    // subscription or plan: $0 booked, exempt from cost caps
	BillingLocal   = "local"   // keyless local daemon: free
)

// PricedModel is one model id with its rates, as a user reads it.
type PricedModel struct {
	Model string
	In    float64 // USD per 1M input tokens
	Out   float64 // USD per 1M output tokens
}

// Pricing is what a provider costs and which model ids have rates on file
// — the per-provider view of the cost data behind every "what does this
// provider cost" surface (desktop Settings tooltips, help text).
type Pricing struct {
	Billing     string        // BillingMetered | BillingUsage | BillingFlat | BillingLocal
	Note        string        // one line on how the bill works
	Models      []PricedModel // ordered, flagship first; nil unless metered or usage
	KnownModels []string      // model ids the provider is documented to serve when no per-token rate applies; nil for metered/usage providers, whose Models already lists them
}

// providerPricing maps each registry provider to the vendor groups whose
// models it serves per token. OpenCode Zen also serves the anthropic,
// google, openai, openai-codex, kimi and zai (glm-5.3) families at their
// list prices; its own group holds only the ids the direct vendors don't.
var providerPricing = map[string]Pricing{
	"anthropic": {Billing: BillingMetered, Note: "API key, metered per token at the rates below.", Models: groupModels("anthropic")},
	"openai": {Billing: BillingMetered,
		Note:   "API key, metered per token — Standard tier, prompts up to 272K. The gpt-*-codex ids bill through the codex provider's subscription instead.",
		Models: groupModels("openai")},
	"gemini": {Billing: BillingMetered, Note: "AI Studio API key, metered per token at the rates below (the Flash promo ends Dec 31 2026).", Models: groupModels("google")},
	"google-ai-ultra": {
		Billing:     BillingFlat,
		Note:        "Google AI Ultra subscription via Google sign-in — nothing is booked per call and cost caps don't apply. Requests follow Google's Unpaid Services terms (prompts and responses may be logged and reviewed). Models: gemini-3.5-flash-lite, gemini-4-hydrogen, gemini-4-neon, gemini-4-carbon.",
		KnownModels: []string{"gemini-3.5-flash-lite", "gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon"},
	},
	"deepseek": {Billing: BillingMetered, Note: "API key, metered per token — peak rates (off-peak is half).", Models: groupModels("deepseek")},
	"zai":      {Billing: BillingMetered, Note: "API key, pay-as-you-go, metered per token at the rates below.", Models: groupModels("zai")},
	"zai-coding": {
		Billing:     BillingFlat,
		Note:        "Use your GLM Coding Plan key — the one Pi or Claude Code uses; plan keys and pay-as-you-go keys are not interchangeable. Nothing is booked per call and cost caps don't apply. z.ai limits the plan to its listed tools; magpie is not on that list, so use is at your own risk. Models: glm-5.4, glm-5.3, glm-5.3-flash.",
		KnownModels: []string{"glm-5.4", "glm-5.3", "glm-5.3-flash"},
	},
	"kimi": {Billing: BillingMetered, Note: "API key, pay-as-you-go, metered per token at the rates below. K3.1 Pro always reasons; reasoning tokens bill as output.", Models: groupModels("kimi")},
	"openrouter": {Billing: BillingUsage,
		Note:   "Any catalogue model (vendor/model). The provider-reported cost of each call is booked; the row below is only the fallback when it is absent.",
		Models: groupModels("openrouter")},
	"opencode-zen": {Billing: BillingMetered,
		Note:   "Pay-as-you-go credits. Also serves the anthropic, gemini, openai, kimi and zai (glm-5.3) models at their list prices — see those providers for rates; the Zen-only ids are below.",
		Models: groupModels("zen")},
	"codex":       {Billing: BillingFlat, Note: "Your Codex CLI subscription — nothing is booked per call and cost caps don't apply. Models are whatever the logged-in CLI serves."},
	"opencode-go": {Billing: BillingFlat, Note: "The OpenCode Go plan — nothing is booked per call and cost caps don't apply."},
	"ollama":      {Billing: BillingLocal, Note: "The local daemon — free. Models are whatever it has pulled."},
	"custom":      {Billing: BillingLocal, Note: "Your own OpenAI-compatible gateway (vLLM, LiteLLM, LM Studio, etc.) — nothing is booked per call."},
	"groq":        {Billing: BillingMetered, Note: "API key, metered per token at the rates below.", Models: groupModels("groq")},
	"mistral":     {Billing: BillingMetered, Note: "API key, metered per token at the rates below.", Models: groupModels("mistral")},
	"azure-openai": {
		Billing: BillingMetered,
		Note:    "Azure OpenAI deployment (api-key header), metered per token at OpenAI Standard rates.",
		Models:  groupModels("openai"),
	},
	"bedrock": {
		Billing: BillingMetered,
		Note:    "AWS Bedrock Converse API (SigV4 via AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY), metered per token at the rates below.",
		Models:  groupModels("bedrock"),
	},
	"vertex": {
		Billing: BillingMetered,
		Note:    "Google Cloud Vertex AI Gemini (ADC OAuth2 bearer token), metered per token at the rates below.",
		Models:  groupModels("google"),
	},
}

// ProviderPricing returns the pricing view for a registry provider
// (case-insensitive); an unknown name reports Billing "unknown". The
// Models and KnownModels slices are copies.
func ProviderPricing(provider string) Pricing {
	p, ok := providerPricing[strings.ToLower(provider)]
	if !ok {
		return Pricing{Billing: "unknown", Note: "not a registry provider"}
	}
	p.Models = slices.Clone(p.Models)
	p.KnownModels = slices.Clone(p.KnownModels)
	return p
}

// groupModels concatenates the named groups' rows in call order, at the
// rate the run books: priceTable, so an id two groups share shows the same
// per-component max here that CostFor charges.
func groupModels(names ...string) []PricedModel {
	var out []PricedModel
	for _, name := range names {
		for _, g := range priceGroups {
			if g.name != name {
				continue
			}
			for _, r := range g.models {
				booked := priceTable[r.model]
				out = append(out, PricedModel{Model: r.model, In: booked[0], Out: booked[1]})
			}
		}
	}
	return out
}
