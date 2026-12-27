package provider

import (
	"context"
	"strings"
	"testing"
)

func f64(v float64) *float64 { return &v }

func TestParseUsage(t *testing.T) {
	u := parseUsage(`{"uuid":"r1","total_cost_usd":0.25,"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3}}`)
	if u == nil || *u.InputTokens != 10 || *u.OutputTokens != 5 || *u.CacheReadInputTokens != 3 || u.CacheCreationInputTokens != nil || *u.CostUSD != 0.25 || u.ID != "r1" || u.Source != UsageSourceClaudeJSON {
		t.Fatalf("usage = %+v", u)
	}
	// Missing, invalid, or negative values are "not reported", never zero.
	for _, in := range []string{`{}`, `not json`, `{"usage":{}}`, `{"usage":{"input_tokens":-1},"total_cost_usd":-2}`} {
		if got := parseUsage(in); got != nil {
			t.Errorf("parseUsage(%q) = %+v, want nil", in, got)
		}
	}
	if u := parseUsage(`{"usage":{"input_tokens":0}}`); u == nil || *u.InputTokens != 0 {
		t.Errorf("a reported zero must be kept: %+v", u)
	}
}

func TestEstimateCostNeedsRatesForEveryReportedField(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	cfg := Config{Pricing: map[string]Price{"m": {InputPerMTok: f64(3), OutputPerMTok: f64(15)}}}
	got, ok := cfg.EstimateCost("m", Usage{InputTokens: i(1_000_000), OutputTokens: i(2_000_000)})
	if !ok || got != 33 {
		t.Fatalf("estimate = %v, %v", got, ok)
	}
	for name, u := range map[string]Usage{
		"cache tokens without a cache rate": {InputTokens: i(1), CacheReadInputTokens: i(1)},
		"no tokens":                         {CostUSD: f64(1)},
	} {
		if _, ok := cfg.EstimateCost("m", u); ok {
			t.Errorf("%s: estimated", name)
		}
	}
	if _, ok := cfg.EstimateCost("other", Usage{InputTokens: i(1)}); ok {
		t.Error("unpriced model estimated")
	}
}

func TestModelPricingConfiguration(t *testing.T) {
	clearProviderEnv(t)
	dir := t.TempDir()
	writeDotEnvFile(t, dir, `DETENT_MODEL_PRICING='{"dotenv-model":{"input_per_mtok":1}}'`+"\n")
	cfg := mustConfigForTest(t, dir, Overrides{})
	if p := cfg.Pricing["dotenv-model"]; p.InputPerMTok == nil || *p.InputPerMTok != 1 || p.OutputPerMTok != nil {
		t.Fatalf("dotenv pricing = %+v", cfg.Pricing)
	}
	t.Setenv("DETENT_MODEL_PRICING", `{"env-model":{"output_per_mtok":2}}`)
	cfg = mustConfigForTest(t, dir, Overrides{})
	if _, ok := cfg.Pricing["dotenv-model"]; ok || cfg.Pricing["env-model"].OutputPerMTok == nil {
		t.Fatalf("process env must win: %+v", cfg.Pricing)
	}
	for _, bad := range []string{`[]`, `{"m":{"input_per_mtok":-1}}`, `{"m":{"unknown":1}}`, `{"":{}}`} {
		if _, err := parsePricingSetting(bad); err == nil {
			t.Errorf("parsePricingSetting(%s) accepted", bad)
		}
	}
}

func TestClaudeReportsUsageOnSuccessAndFailure(t *testing.T) {
	secret := "ollama-secret-value-abcdef123456"
	t.Setenv("OLLAMA_API_KEY", secret)
	withUsage := strings.Replace(successEnvelope, `"permission_denials":[]`, `"permission_denials":[],"uuid":"resp-1","total_cost_usd":0.5,"usage":{"input_tokens":7,"output_tokens":2}`, 1)
	c := &Claude{Config: testConfig(t, makeFakeCLI(t, "cat >/dev/null\nprintf '%s\\n' '"+withUsage+"'\n"))}
	resp, err := c.RunTask(context.Background(), Request{TaskKey: "requirements", Skill: "requirements", Prompt: "x", WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1})
	if err != nil || resp.Usage == nil || *resp.Usage.InputTokens != 7 || *resp.Usage.CostUSD != 0.5 {
		t.Fatalf("success usage = %+v, %v", resp.Usage, err)
	}
	// A task that fails after the provider ran still spent its tokens.
	invalid := `{"type":"result","is_error":false,"result":"not a result","usage":{"input_tokens":4}}`
	c = &Claude{Config: testConfig(t, makeFakeCLI(t, "cat >/dev/null\nprintf '%s\\n' '"+invalid+"'\n"))}
	resp, err = c.RunTask(context.Background(), Request{TaskKey: "requirements", Skill: "requirements", Prompt: "x", WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1})
	if err == nil || resp.Usage == nil || *resp.Usage.InputTokens != 4 || resp.Usage.CostUSD != nil {
		t.Fatalf("failure usage = %+v, %v", resp.Usage, err)
	}
	// Output without usage reports none rather than zero.
	c = &Claude{Config: testConfig(t, makeFakeCLI(t, "cat >/dev/null\nprintf '%s\\n' '"+successEnvelope+"'\n"))}
	resp, err = c.RunTask(context.Background(), Request{TaskKey: "requirements", Skill: "requirements", Prompt: "x", WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1})
	if err != nil || resp.Usage != nil {
		t.Fatalf("missing usage = %+v, %v", resp.Usage, err)
	}
}

func TestMixedModelUsageIsNotPriced(t *testing.T) {
	u := parseUsage(`{"modelUsage":{"claude-sonnet-test":{},"claude-haiku-test":{}},"usage":{"input_tokens":10}}`)
	if u == nil || !u.Mixed {
		t.Fatalf("two models must be mixed: %+v", u)
	}
	if one := parseUsage(`{"modelUsage":{"claude-sonnet-test":{}},"usage":{"input_tokens":10}}`); one == nil || one.Mixed {
		t.Fatalf("one model is not mixed: %+v", one)
	}
	rate := 3.0
	cfg := Config{Pricing: map[string]Price{"claude-sonnet-test": {InputPerMTok: &rate}}}
	if _, ok := cfg.EstimateCost("claude-sonnet-test", *u); ok {
		t.Fatal("mixed usage was priced at one model's rates")
	}
	// A reported invocation-level cost is still the provider's own figure.
	u = parseUsage(`{"modelUsage":{"a":{},"b":{}},"total_cost_usd":1.5}`)
	if u == nil || !u.Mixed || *u.CostUSD != 1.5 {
		t.Fatalf("mixed reported cost = %+v", u)
	}
}
