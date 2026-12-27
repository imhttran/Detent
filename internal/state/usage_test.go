package state

import (
	"strings"
	"testing"
)

func usageEvent(seq int64, task string, attempt int, id, provider, model string, detail map[string]any) Event {
	d := map[string]any{"provider": provider, "model": model, "plan_revision": 1, "usage_source": "claude_code_json"}
	if id != "" {
		d["usage_id"] = id
	}
	for k, v := range detail {
		d[k] = v
	}
	return Event{Seq: seq, Workflow: "w", Task: task, Attempt: attempt, Type: EventUsage, Outcome: "reported", Detail: d}
}

func TestComputeUsage(t *testing.T) {
	start := func(seq int64, task string, attempt int) Event {
		return Event{Seq: seq, Workflow: "w", Type: EventTaskStarted, Task: task, Attempt: attempt, Detail: map[string]any{"plan_revision": 1}}
	}
	events := []Event{
		{Seq: 1, Workflow: "w", Type: EventWorkflowStarted},
		start(2, "a", 1), start(3, "b", 1), start(4, "b", 2), start(5, "c", 1), // c reports nothing
		usageEvent(10, "a", 1, "r1", "claude", "m1", map[string]any{"input_tokens": 100, "output_tokens": 10, "cost_kind": "reported", "cost_usd": 0.5}),
		// The same provider response recorded twice counts once.
		usageEvent(11, "a", 1, "r1", "claude", "m1", map[string]any{"input_tokens": 100, "output_tokens": 10, "cost_kind": "reported", "cost_usd": 0.5}),
		// Failed primary attempt, then the fallback's own attempt: attributed separately.
		usageEvent(12, "b", 1, "r2", "claude", "m1", map[string]any{"input_tokens": 20, "cost_kind": "estimated", "cost_usd": 0.125, "pricing_model": "m1"}),
		usageEvent(13, "b", 2, "r3", "ollama", "m2", map[string]any{"output_tokens": 7, "cache_read_input_tokens": 3, "cost_kind": "unavailable"}),
		// No response id: not deduplicated, so a re-invoked attempt is not lost.
		usageEvent(14, "b", 2, "", "ollama", "m2", map[string]any{"output_tokens": 1, "cost_kind": "unavailable"}),
	}
	m := ComputeMetrics(events)
	u := m.Usage
	if u.Attempts != 2+1 || u.AttemptsWithoutUsage != 1 {
		t.Fatalf("attempts with/without usage = %d/%d, want 3/1", u.Attempts, u.AttemptsWithoutUsage)
	}
	if u.InputTokens != 120 || u.OutputTokens != 18 || u.CacheReadInputTokens != 3 || u.CacheCreationInputTokens != 0 {
		t.Fatalf("tokens = %+v", u.UsageTotals)
	}
	// Reported, estimated and unavailable cost stay separate.
	if u.ReportedCostUSD != 0.5 || u.EstimatedCostUSD != 0.125 || u.CostReportedAttempts != 1 || u.CostEstimatedAttempts != 1 || u.CostUnavailableAttempts != 2 {
		t.Fatalf("cost = %+v", u.UsageTotals)
	}
	if g := u.ByProviderModel["ollama/m2"]; g == nil || g.OutputTokens != 8 || g.Attempts != 1 || g.InputTokens != 0 {
		t.Fatalf("fallback attribution = %+v", g)
	}
	if g := u.ByProviderModel["claude/m1"]; g == nil || g.InputTokens != 120 || g.Attempts != 2 {
		t.Fatalf("primary attribution = %+v", g)
	}
	if len(m.WorkflowDetails) != 1 || m.WorkflowDetails[0].Usage.Attempts != u.Attempts {
		t.Fatalf("per-workflow usage = %+v", m.WorkflowDetails)
	}
	// A workflow that reports nothing has unavailable, not zero-cost, usage.
	none := ComputeMetrics([]Event{start(1, "a", 1)}).Usage
	if none.Attempts != 0 || none.AttemptsWithoutUsage != 1 || none.CostReportedAttempts+none.CostEstimatedAttempts != 0 {
		t.Fatalf("empty usage = %+v", none)
	}
}

func TestTimelineShowsUsageWithoutLeakingIDs(t *testing.T) {
	e := usageEvent(1, "a", 1, "resp-uuid", "claude", "m-SECRET", map[string]any{"input_tokens": 5, "cost_kind": "reported", "cost_usd": 0.1})
	got := Timeline([]Event{e}, "", func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") })
	d := got[0].Detail
	if d["model"] != "m-[REDACTED]" {
		t.Fatalf("model not redacted: %v", d["model"])
	}
	if d["input_tokens"] != 5 || d["cost_kind"] != "reported" || d["usage_source"] != "claude_code_json" {
		t.Fatalf("usage detail = %v", d)
	}
	if _, ok := d["usage_id"]; ok {
		t.Fatalf("usage_id must not be exposed: %v", d)
	}
}
