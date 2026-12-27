package provider

import (
	"encoding/json"
	"fmt"
	"math"
)

// UsageSourceClaudeJSON names where usage came from: the Claude Code JSON
// result envelope (also used by Ollama-hosted Claude).
const UsageSourceClaudeJSON = "claude_code_json"

// Usage is what a provider reported for one invocation. A nil field was not
// reported; it is never inferred or defaulted to zero.
type Usage struct {
	Source                   string
	ID                       string // provider response id, used to drop duplicate records
	InputTokens              *int64
	OutputTokens             *int64
	CacheCreationInputTokens *int64
	CacheReadInputTokens     *int64
	// Mixed is true when the invocation used more than one model. The token
	// counts and cost then cover all of them and belong to none in particular.
	Mixed bool
	// CostUSD is the cost the provider itself reported. For a subscription
	// login it is an API-equivalent figure, not a charge.
	CostUSD *float64
}

// UsageModelMixed labels usage that spans several models.
const UsageModelMixed = "multiple"

type usageEnvelope struct {
	UUID         string                     `json:"uuid"`
	ModelUsage   map[string]json.RawMessage `json:"modelUsage"`
	TotalCostUSD *float64                   `json:"total_cost_usd"`
	Usage        *struct {
		Input         *int64 `json:"input_tokens"`
		Output        *int64 `json:"output_tokens"`
		CacheCreation *int64 `json:"cache_creation_input_tokens"`
		CacheRead     *int64 `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

// parseUsage extracts reported usage from a provider result envelope. It
// returns nil when the output is not JSON or reports nothing; negative or
// non-finite values are treated as not reported.
func parseUsage(stdout string) *Usage {
	var env usageEnvelope
	if json.Unmarshal([]byte(stdout), &env) != nil {
		return nil
	}
	u := &Usage{Source: UsageSourceClaudeJSON, ID: env.UUID, Mixed: len(env.ModelUsage) > 1}
	if env.Usage != nil {
		u.InputTokens, u.OutputTokens = nonNegative(env.Usage.Input), nonNegative(env.Usage.Output)
		u.CacheCreationInputTokens, u.CacheReadInputTokens = nonNegative(env.Usage.CacheCreation), nonNegative(env.Usage.CacheRead)
	}
	if c := env.TotalCostUSD; c != nil && *c >= 0 && !math.IsNaN(*c) && !math.IsInf(*c, 0) {
		u.CostUSD = c
	}
	if u.InputTokens == nil && u.OutputTokens == nil && u.CacheCreationInputTokens == nil && u.CacheReadInputTokens == nil && u.CostUSD == nil {
		return nil
	}
	return u
}

func nonNegative(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	return v
}

// Price is an operator-configured rate in USD per million tokens. Every field
// is optional; a token kind without a rate cannot be estimated.
type Price struct {
	InputPerMTok         *float64 `json:"input_per_mtok"`
	OutputPerMTok        *float64 `json:"output_per_mtok"`
	CacheReadPerMTok     *float64 `json:"cache_read_per_mtok"`
	CacheCreationPerMTok *float64 `json:"cache_creation_per_mtok"`
}

// EstimateCost prices reported tokens with the configured rate for model. It
// reports false for mixed-model usage, and unless at least one token field was reported and every
// reported token field has a configured rate.
func (c Config) EstimateCost(model string, u Usage) (float64, bool) {
	p, ok := c.Pricing[model]
	if !ok || u.Mixed { // one model's rates cannot price another model's tokens
		return 0, false
	}
	var total float64
	var any bool
	for _, f := range []struct {
		tokens *int64
		rate   *float64
	}{
		{u.InputTokens, p.InputPerMTok}, {u.OutputTokens, p.OutputPerMTok},
		{u.CacheReadInputTokens, p.CacheReadPerMTok}, {u.CacheCreationInputTokens, p.CacheCreationPerMTok},
	} {
		if f.tokens == nil {
			continue
		}
		if f.rate == nil {
			return 0, false
		}
		total += float64(*f.tokens) * *f.rate / 1e6
		any = true
	}
	return total, any
}

func parsePricingSetting(raw string) (map[string]Price, error) {
	if raw == "" {
		return nil, nil
	}
	var pricing map[string]Price
	if err := decodeStrictJSON(raw, &pricing); err != nil {
		return nil, err
	}
	if pricing == nil {
		return nil, fmt.Errorf("expected a JSON object of model prices")
	}
	for model, p := range pricing {
		if model == "" {
			return nil, fmt.Errorf("model name must not be empty")
		}
		for name, rate := range map[string]*float64{"input_per_mtok": p.InputPerMTok, "output_per_mtok": p.OutputPerMTok, "cache_read_per_mtok": p.CacheReadPerMTok, "cache_creation_per_mtok": p.CacheCreationPerMTok} {
			if rate != nil && (*rate < 0 || math.IsNaN(*rate) || math.IsInf(*rate, 0)) {
				return nil, fmt.Errorf("model %q: %s must be a non-negative number", model, name)
			}
		}
	}
	return pricing, nil
}
