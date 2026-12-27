package workflow

import (
	"context"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
)

func TestUsageEventsRecordOnlyWhatProviderReported(t *testing.T) {
	repo := setupRepo(t)
	varRoot := t.TempDir()
	base := standardHandler(standardPlan(2, 2))
	i64 := func(v int64) *int64 { return &v }
	cost := 0.75
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		resp, err := base(ctx, req)
		switch req.Skill {
		case "requirements": // provider-reported cost
			resp.Usage = &provider.Usage{Source: provider.UsageSourceClaudeJSON, ID: "r-req", InputTokens: i64(100), OutputTokens: i64(10), CostUSD: &cost}
		case "architecture": // tokens only: priced by configuration
			resp.Usage = &provider.Usage{Source: provider.UsageSourceClaudeJSON, ID: "r-arch", InputTokens: i64(1_000_000), OutputTokens: i64(500_000)}
		case "planning": // tokens for a model without a configured price
			resp.Model = "unpriced-model"
			resp.Usage = &provider.Usage{Source: provider.UsageSourceClaudeJSON, ID: "r-plan", InputTokens: i64(5)}
		}
		return resp, err // every other skill reports nothing
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	in, out := 3.0, 15.0
	eng.Config.Pricing = map[string]provider.Price{"mock-model": {InputPerMTok: &in, OutputPerMTok: &out}}
	res, _ := eng.Run(context.Background(), mockRunOptions(varRoot))
	events := readEvents(t, varRoot, res.ID)

	byTask := map[string]state.Event{}
	for _, e := range events {
		if e.Type == state.EventUsage {
			byTask[e.Task] = e
		}
	}
	if len(byTask) != 3 {
		t.Fatalf("usage events for %d tasks, want 3 (silent tasks must record none): %v", len(byTask), byTask)
	}
	if d := byTask["requirements"].Detail; d["cost_kind"] != "reported" || d["cost_usd"] != 0.75 || d["usage_source"] != "claude_code_json" {
		t.Fatalf("reported = %v", d)
	}
	if d := byTask["architecture"].Detail; d["cost_kind"] != "estimated" || d["cost_usd"] != 10.5 || d["pricing_model"] != "mock-model" {
		t.Fatalf("estimated = %v", d)
	}
	if d := byTask["planning"].Detail; d["cost_kind"] != "unavailable" || d["cost_usd"] != nil || d["model"] != "unpriced-model" {
		t.Fatalf("unavailable = %v", d)
	}

	u := state.ComputeMetrics(events).Usage
	if u.Attempts != 3 || u.AttemptsWithoutUsage == 0 || u.ReportedCostUSD != 0.75 || u.EstimatedCostUSD != 10.5 || u.CostUnavailableAttempts != 1 {
		t.Fatalf("metrics usage = %+v", u)
	}
}

// A canceled workflow never processes its batch results, but the provider already
// spent the tokens.
func TestUsageRecordedWhenBatchIsCanceled(t *testing.T) {
	repo := setupRepo(t)
	varRoot := t.TempDir()
	base := standardHandler(standardPlan(2, 2))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tokens := int64(42)
	prov := &scriptedProvider{fn: func(c context.Context, req provider.Request) (provider.Response, error) {
		resp, err := base(c, req)
		resp.Usage = &provider.Usage{Source: provider.UsageSourceClaudeJSON, ID: "r-" + req.Skill, InputTokens: &tokens}
		cancel() // the run is canceled while this attempt's result is in flight
		return resp, err
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	res, _ := eng.Run(ctx, mockRunOptions(varRoot))
	var got int
	for _, e := range readEvents(t, varRoot, res.ID) {
		if e.Type == state.EventUsage && e.Task == "requirements" {
			got++
		}
	}
	if got != 1 {
		t.Fatalf("usage events for the canceled attempt = %d, want 1", got)
	}
}

func TestMixedModelUsageIsLabeledAndNotEstimated(t *testing.T) {
	repo := setupRepo(t)
	varRoot := t.TempDir()
	base := standardHandler(standardPlan(2, 2))
	tokens := int64(1_000_000)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		resp, err := base(ctx, req)
		if req.Skill == "requirements" {
			resp.Usage = &provider.Usage{Source: provider.UsageSourceClaudeJSON, ID: "r-mixed", InputTokens: &tokens, Mixed: true}
		}
		return resp, err
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
	rate := 3.0
	eng.Config.Pricing = map[string]provider.Price{"mock-model": {InputPerMTok: &rate}}
	res, _ := eng.Run(context.Background(), mockRunOptions(varRoot))
	events := readEvents(t, varRoot, res.ID)
	for _, e := range events {
		if e.Type == state.EventUsage {
			if e.Detail["model"] != provider.UsageModelMixed || e.Detail["cost_kind"] != "unavailable" || e.Detail["cost_usd"] != nil {
				t.Fatalf("mixed usage = %v", e.Detail)
			}
		}
	}
	if g := state.ComputeMetrics(events).Usage.ByProviderModel["mock/multiple"]; g == nil || g.InputTokens != 1_000_000 {
		t.Fatalf("by_provider_model = %+v", state.ComputeMetrics(events).Usage.ByProviderModel)
	}
}
