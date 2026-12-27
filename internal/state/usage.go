package state

import "strconv"

// UsageTotals sums provider-reported usage. Token fields add only the values a
// provider reported; cost is split by how it was obtained so reported,
// estimated and unavailable figures are never mixed.
type UsageTotals struct {
	Attempts                 int     `json:"attempts"`
	InputTokens              int64   `json:"input_tokens"`
	OutputTokens             int64   `json:"output_tokens"`
	CacheCreationInputTokens int64   `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64   `json:"cache_read_input_tokens"`
	ReportedCostUSD          float64 `json:"reported_cost_usd"`
	EstimatedCostUSD         float64 `json:"estimated_cost_usd"`
	CostReportedAttempts     int     `json:"cost_reported_attempts"`
	CostEstimatedAttempts    int     `json:"cost_estimated_attempts"`
	CostUnavailableAttempts  int     `json:"cost_unavailable_attempts"`
}

// Usage is the per-workflow or aggregate usage view. AttemptsWithoutUsage
// counts attempts for which the provider reported nothing (mock, controlled
// fault, or a provider that omits usage); their usage and cost are unavailable,
// not zero.
type Usage struct {
	UsageTotals
	AttemptsWithoutUsage int                     `json:"attempts_without_usage"`
	ByProviderModel      map[string]*UsageTotals `json:"by_provider_model,omitempty"`
}

func (t *UsageTotals) add(o UsageTotals) {
	t.Attempts += o.Attempts
	t.InputTokens += o.InputTokens
	t.OutputTokens += o.OutputTokens
	t.CacheCreationInputTokens += o.CacheCreationInputTokens
	t.CacheReadInputTokens += o.CacheReadInputTokens
	t.ReportedCostUSD += o.ReportedCostUSD
	t.EstimatedCostUSD += o.EstimatedCostUSD
	t.CostReportedAttempts += o.CostReportedAttempts
	t.CostEstimatedAttempts += o.CostEstimatedAttempts
	t.CostUnavailableAttempts += o.CostUnavailableAttempts
}

func (u *Usage) add(o Usage) {
	u.UsageTotals.add(o.UsageTotals)
	u.AttemptsWithoutUsage += o.AttemptsWithoutUsage
	for k, t := range o.ByProviderModel {
		if u.ByProviderModel == nil {
			u.ByProviderModel = map[string]*UsageTotals{}
		}
		if u.ByProviderModel[k] == nil {
			u.ByProviderModel[k] = &UsageTotals{}
		}
		u.ByProviderModel[k].add(*t)
	}
}

func detailFloat(e Event, key string) float64 {
	switch v := e.Detail[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return 0
}

// computeUsage totals one workflow's usage events. A record repeating a
// provider response id counts once; records without an id are all counted,
// because an attempt can legitimately be invoked again (for example after a
// clarification). Usage is attributed to the provider and model that actually
// ran the attempt, so a fallback's tokens are not charged to the primary.
func computeUsage(events []Event) Usage {
	var u Usage
	seenID := map[string]bool{}
	attempts := map[string]bool{}
	byAttempt := map[string]map[string]bool{} // provider/model -> attempt keys
	for _, e := range events {
		if e.Type != EventUsage {
			continue
		}
		if id := detailString(e, "usage_id"); id != "" {
			if seenID[id] {
				continue
			}
			seenID[id] = true
		}
		key := e.Task + "|" + strconv.Itoa(eventPlanRevision(e)) + "|" + strconv.Itoa(e.Attempt)
		attempts[key] = true
		group := detailString(e, "provider") + "/" + detailString(e, "model")
		var t UsageTotals
		t.InputTokens = jsonNumberDetail(e, "input_tokens")
		t.OutputTokens = jsonNumberDetail(e, "output_tokens")
		t.CacheCreationInputTokens = jsonNumberDetail(e, "cache_creation_input_tokens")
		t.CacheReadInputTokens = jsonNumberDetail(e, "cache_read_input_tokens")
		switch detailString(e, "cost_kind") {
		case "reported":
			t.ReportedCostUSD, t.CostReportedAttempts = detailFloat(e, "cost_usd"), 1
		case "estimated":
			t.EstimatedCostUSD, t.CostEstimatedAttempts = detailFloat(e, "cost_usd"), 1
		default:
			t.CostUnavailableAttempts = 1
		}
		u.UsageTotals.add(t)
		if u.ByProviderModel == nil {
			u.ByProviderModel = map[string]*UsageTotals{}
		}
		if u.ByProviderModel[group] == nil {
			u.ByProviderModel[group] = &UsageTotals{}
			byAttempt[group] = map[string]bool{}
		}
		u.ByProviderModel[group].add(t)
		byAttempt[group][key] = true
	}
	// Attempts are distinct attempts, not records.
	u.Attempts = len(attempts)
	for g, t := range u.ByProviderModel {
		t.Attempts = len(byAttempt[g])
	}
	return u
}
