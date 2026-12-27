package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

func TestProviderProfilesAndOverridesConfiguration(t *testing.T) {
	t.Run("trusted dotenv defines profiles and overrides", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, `DETENT_PROVIDER_PROFILES='{"fast":{"provider":"claude","model":"haiku"},"deep":{"provider":"ollama","model":"deepseek-v4.1-flash:1214-cloud"}}'
DETENT_SKILL_OVERRIDES='{"testing":{"primary":"fast","fallback":"primary"}}'
DETENT_TASK_OVERRIDES='{"impl":{"primary":"deep"}}'
`)
		cfg := mustConfigForTest(t, dir, Overrides{})
		if got := cfg.Profiles["fast"]; got.Provider != ProviderClaude || got.Model != "haiku" {
			t.Fatalf("fast profile = %+v", got)
		}
		if got := cfg.Profiles["deep"]; got.Provider != ProviderOllama || got.Model != "deepseek-v4.1-flash:1214-cloud" {
			t.Fatalf("deep profile = %+v", got)
		}
		if got := cfg.SkillOverrides["testing"]; got.Primary != "fast" || got.Fallback != "primary" {
			t.Fatalf("testing override = %+v", got)
		}
		if got := cfg.TaskOverrides["impl"]; got.Primary != "deep" || got.Fallback != "" {
			t.Fatalf("impl override = %+v", got)
		}
	})

	t.Run("process environment overrides trusted dotenv", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, `DETENT_PROVIDER_PROFILES='{"fast":{"provider":"claude","model":"haiku"}}'
DETENT_TASK_OVERRIDES='{"impl":{"primary":"fast"}}'
`)
		t.Setenv("DETENT_PROVIDER_PROFILES", `{"envfast":{"provider":"claude","model":"env-model"}}`)
		t.Setenv("DETENT_TASK_OVERRIDES", `{"impl":{"primary":"envfast"}}`)
		cfg := mustConfigForTest(t, dir, Overrides{})
		if _, ok := cfg.Profiles["fast"]; ok || cfg.Profiles["envfast"].Model != "env-model" {
			t.Fatalf("env profiles did not override dotenv: %+v", cfg.Profiles)
		}
		if cfg.TaskOverrides["impl"].Primary != "envfast" {
			t.Fatalf("env task override did not override dotenv: %+v", cfg.TaskOverrides)
		}
	})

	t.Run("empty objects are valid and empty settings keep defaults", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, "DETENT_PROVIDER_PROFILES={}\nDETENT_SKILL_OVERRIDES={}\nDETENT_TASK_OVERRIDES={}\n")
		cfg := mustConfigForTest(t, dir, Overrides{})
		if len(cfg.Profiles) != 0 || len(cfg.SkillOverrides) != 0 || len(cfg.TaskOverrides) != 0 {
			t.Fatalf("empty override objects should produce empty maps: %+v", cfg)
		}
		if route, err := cfg.Route("implementation", "impl"); err != nil || route != (TaskRoute{Primary: ProfilePrimary, Fallback: ProfileFallback}) {
			t.Fatalf("default route = %+v, %v", route, err)
		}
	})
}

func routingTestConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Root:             t.TempDir(),
		VarRoot:          t.TempDir(),
		PrimaryProvider:  ProviderClaude,
		PrimaryModel:     "sonnet",
		FallbackProvider: ProviderOllama,
		FallbackModel:    "deepseek-test",
		FallbackEnabled:  true,
		ClaudeBin:        "claude",
		OllamaBin:        "ollama",
		Timeout:          time.Second,
		MaxTurns:         3,
	}
}

func TestProviderRoutingPrecedence(t *testing.T) {
	cfg := routingTestConfig(t)
	cfg.ReviewerProvider = ProviderOllama
	cfg.ReviewerModel = "reviewer-model"
	cfg.Profiles = map[string]RoleBinding{
		"fast":       {Provider: ProviderClaude, Model: "haiku"},
		"deep":       {Provider: ProviderOllama, Model: "deep-model"},
		"reviewdeep": {Provider: ProviderClaude, Model: "opus"},
	}
	cfg.SkillOverrides = map[string]RouteOverride{
		"implementation": {Primary: "fast"},
		"testing":        {Primary: "fast", Fallback: "primary"},
		"review":         {Primary: "reviewdeep"},
		"documentation":  {Fallback: "deep"},
	}
	cfg.TaskOverrides = map[string]RouteOverride{
		"impl":   {Primary: "deep"},
		"review": {Primary: "fast"},
		"docs":   {Fallback: "primary"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	cases := []struct {
		name  string
		skill string
		task  string
		want  TaskRoute
	}{
		{"default non-review", "architecture", "architecture", TaskRoute{Primary: ProfilePrimary, Fallback: ProfileFallback}},
		{"skill primary override", "implementation", "other-impl", TaskRoute{Primary: "fast", Fallback: ProfileFallback}},
		{"task primary override beats skill", "implementation", "impl", TaskRoute{Primary: "deep", Fallback: ProfileFallback}},
		{"skill fallback override keeps default primary", "documentation", "other-docs", TaskRoute{Primary: ProfilePrimary, Fallback: "deep"}},
		{"task fallback override beats skill", "documentation", "docs", TaskRoute{Primary: ProfilePrimary, Fallback: ProfilePrimary}},
		{"skill fallback override", "testing", "tests", TaskRoute{Primary: "fast", Fallback: ProfilePrimary}},
		{"review skill override replaces reviewer default", "review", "other-review", TaskRoute{Primary: "reviewdeep"}},
		{"review task override beats skill", "review", "review", TaskRoute{Primary: "fast"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cfg.Route(tc.skill, tc.task)
			if err != nil {
				t.Fatalf("Route: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Route(%s,%s) = %+v, want %+v", tc.skill, tc.task, got, tc.want)
			}
		})
	}

	t.Run("review default uses configured reviewer and never fallback", func(t *testing.T) {
		got, err := routingTestConfig(t).Route("review", "review")
		if err != nil {
			t.Fatalf("Route: %v", err)
		}
		if got != (TaskRoute{Primary: ProfilePrimary}) {
			t.Fatalf("unconfigured reviewer review route = %+v", got)
		}
		withReviewer := routingTestConfig(t)
		withReviewer.ReviewerProvider = ProviderOllama
		withReviewer.ReviewerModel = "reviewer-model"
		got, err = withReviewer.Route("review", "review")
		if err != nil {
			t.Fatalf("Route: %v", err)
		}
		if got != (TaskRoute{Primary: ProfileReviewer}) {
			t.Fatalf("configured reviewer review route = %+v", got)
		}
	})

	t.Run("review task override fallback fails closed", func(t *testing.T) {
		review := routingTestConfig(t)
		review.Profiles = map[string]RoleBinding{"backup": {Provider: ProviderOllama, Model: "backup-model"}}
		review.TaskOverrides = map[string]RouteOverride{"review": {Fallback: "backup"}}
		if err := review.Validate(); err != nil {
			t.Fatalf("static Validate should accept task override before skill is known: %v", err)
		}
		if _, err := review.Route("review", "review"); err == nil || !strings.Contains(err.Error(), "never fall back") {
			t.Fatalf("expected review fallback rejection, got %v", err)
		}
	})

	t.Run("invalid route inputs fail", func(t *testing.T) {
		if _, err := cfg.Route("unknown", "task"); err == nil {
			t.Fatalf("expected unknown skill rejection")
		}
		if _, err := cfg.Route("implementation", "bad key"); err == nil {
			t.Fatalf("expected invalid task key rejection")
		}
	})
}

func TestProviderProfileAndOverrideValidation(t *testing.T) {
	valid := func() Config {
		cfg := routingTestConfig(t)
		cfg.Profiles = map[string]RoleBinding{"fast": {Provider: ProviderClaude, Model: "haiku"}}
		cfg.SkillOverrides = map[string]RouteOverride{"testing": {Primary: "fast"}}
		cfg.TaskOverrides = map[string]RouteOverride{"impl": {Primary: "fast", Fallback: ProfileFallback}}
		return cfg
	}
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid routing config rejected: %v", err)
	}
	if b, err := valid().Binding("fast"); err != nil || b != (RoleBinding{Provider: ProviderClaude, Model: "haiku"}) {
		t.Fatalf("fast binding = %+v, %v", b, err)
	}
	if _, err := valid().Binding("missing"); err == nil || !strings.Contains(err.Error(), "unknown profile") {
		t.Fatalf("unknown profile binding error = %v", err)
	}
	args := strings.Join(ArgsTemplate(valid(), "fast", false), " ")
	if !strings.HasPrefix(args, "--model haiku -p ") || strings.Contains(args, "--dangerously-skip-permissions") {
		t.Fatalf("custom profile args = %q", args)
	}
	ollama := valid()
	ollama.Profiles["deep"] = RoleBinding{Provider: ProviderOllama, Model: "deep-model"}
	ollamaArgs := strings.Join(ArgsTemplate(ollama, "deep", true), " ")
	if !strings.HasPrefix(ollamaArgs, "launch claude --model deep-model --yes -- -p ") {
		t.Fatalf("custom ollama profile args = %q", ollamaArgs)
	}

	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"uppercase profile name", func(c *Config) { c.Profiles["Fast"] = RoleBinding{Provider: ProviderClaude, Model: "haiku"} }, "invalid profile name"},
		{"digit profile name", func(c *Config) { c.Profiles["1fast"] = RoleBinding{Provider: ProviderClaude, Model: "haiku"} }, "invalid profile name"},
		{"reserved profile name", func(c *Config) { c.Profiles[ProfilePrimary] = RoleBinding{Provider: ProviderClaude, Model: "haiku"} }, "reserved"},
		{"reserved adapter profile name", func(c *Config) { c.Profiles[ProviderMock] = RoleBinding{Provider: ProviderClaude, Model: "haiku"} }, "reserved"},
		{"path profile name", func(c *Config) { c.Profiles["../escape"] = RoleBinding{Provider: ProviderClaude, Model: "haiku"} }, "invalid profile name"},
		{"long profile name", func(c *Config) {
			c.Profiles[strings.Repeat("a", 33)] = RoleBinding{Provider: ProviderClaude, Model: "haiku"}
		}, "invalid profile name"},
		{"unsupported profile provider", func(c *Config) { c.Profiles["fast"] = RoleBinding{Provider: "codex", Model: "m"} }, "unsupported provider"},
		{"empty profile model", func(c *Config) { c.Profiles["fast"] = RoleBinding{Provider: ProviderClaude, Model: ""} }, "must not be empty"},
		{"dash profile model", func(c *Config) {
			c.Profiles["fast"] = RoleBinding{Provider: ProviderClaude, Model: "--dangerously-skip-permissions"}
		}, "must not start with '-'"},
		{"space profile model", func(c *Config) {
			c.Profiles["fast"] = RoleBinding{Provider: ProviderClaude, Model: "sonnet --dangerously-skip-permissions"}
		}, "invalid character"},
		{"unknown skill override", func(c *Config) { c.SkillOverrides["unknown"] = RouteOverride{Primary: "fast"} }, "unknown skill"},
		{"invalid task key override", func(c *Config) { c.TaskOverrides["bad key"] = RouteOverride{Primary: "fast"} }, "invalid task key"},
		{"empty override", func(c *Config) { c.TaskOverrides["impl"] = RouteOverride{} }, "must set primary, fallback, or both"},
		{"unknown profile reference", func(c *Config) { c.SkillOverrides["testing"] = RouteOverride{Primary: "missing"} }, "unknown profile"},
		{"shell profile reference", func(c *Config) { c.TaskOverrides["impl"] = RouteOverride{Primary: "fast;rm -rf /"} }, "unknown or invalid profile"},
		{"flag profile reference", func(c *Config) { c.TaskOverrides["impl"] = RouteOverride{Primary: "--dangerously-skip-permissions"} }, "unknown or invalid profile"},
		{"adapter profile reference", func(c *Config) { c.TaskOverrides["impl"] = RouteOverride{Primary: ProviderMock} }, "unknown or invalid profile"},
		{"unconfigured reviewer reference", func(c *Config) { c.SkillOverrides["testing"] = RouteOverride{Primary: ProfileReviewer} }, "reviewer provider/model are not configured"},
		{"review skill fallback override", func(c *Config) { c.SkillOverrides["review"] = RouteOverride{Fallback: ProfileFallback} }, "never fall back"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid()
			tc.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProviderRoutingSettingsRejectInvalidJSON(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
		want  string
	}{
		{"invalid json", "DETENT_PROVIDER_PROFILES", `{"fast":`, "unexpected EOF"},
		{"unknown profile field", "DETENT_PROVIDER_PROFILES", `{"fast":{"provider":"claude","model":"haiku","command":"/bin/sh"}}`, "unknown field"},
		{"profile args injection", "DETENT_PROVIDER_PROFILES", `{"fast":{"provider":"claude","model":"haiku","args":["--dangerously-skip-permissions"]}}`, "unknown field"},
		{"trailing data", "DETENT_PROVIDER_PROFILES", `{} {}`, "trailing data"},
		{"null profiles", "DETENT_PROVIDER_PROFILES", `null`, "expected a JSON object"},
		{"array profiles", "DETENT_PROVIDER_PROFILES", `[]`, "cannot unmarshal"},
		{"unknown override field", "DETENT_TASK_OVERRIDES", `{"impl":{"profile":"fast","args":["--x"]}}`, "unknown field"},
		{"null overrides", "DETENT_SKILL_OVERRIDES", `null`, "expected a JSON object"},
		{"invalid skill override name", "DETENT_SKILL_OVERRIDES", `{"unknown":{"primary":"primary"}}`, "unknown skill"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv(tc.key, tc.value)
			_, err := readConfigForTest(t, t.TempDir(), Overrides{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPreflightRequiresOverrideProfiles(t *testing.T) {
	clearProviderEnv(t)
	ctx := context.Background()
	claudeBin := makeFakeCLI(t, `echo '2.1.999 (Claude Code)'`)
	ollamaBin := makeFakeCLI(t, `echo 'ollama version 0.9.0'`)
	runner := workspace.ExecRunner{}
	cfg := testConfig(t, claudeBin)
	cfg.OllamaBin = ollamaBin
	cfg.Profiles = map[string]RoleBinding{
		"fast":   {Provider: ProviderClaude, Model: "haiku"},
		"backup": {Provider: ProviderOllama, Model: "backup-model"},
	}
	cfg.SkillOverrides = map[string]RouteOverride{
		"testing": {Primary: "fast", Fallback: "backup"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	digest := workspace.SandboxProfileDigest()
	save := func(c Config, profile string) {
		t.Helper()
		version, err := ProviderVersion(ctx, runner, c, profile)
		if err != nil {
			t.Fatalf("version %s: %v", profile, err)
		}
		if err := SavePreflight(c.VarRoot, Record{Profile: profile, Key: PreflightKey(c, profile, version, digest), Passed: true}); err != nil {
			t.Fatal(err)
		}
	}
	save(cfg, ProfilePrimary)
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil || !strings.Contains(err.Error(), "fast record") {
		t.Fatalf("missing override primary record error = %v", err)
	}
	save(cfg, "fast")
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil || !strings.Contains(err.Error(), "backup record") {
		t.Fatalf("missing explicit fallback override record error = %v", err)
	}
	save(cfg, "backup")
	fb, err := RequirePreflight(ctx, runner, cfg)
	if err != nil || fb {
		t.Fatalf("fallback=%v err=%v, want disabled without default fallback record", fb, err)
	}
	save(cfg, ProfileFallback)
	fb, err = RequirePreflight(ctx, runner, cfg)
	if err != nil || !fb {
		t.Fatalf("fallback=%v err=%v, want enabled with all records", fb, err)
	}

	if PreflightKey(cfg, "fast", "v1", digest) == PreflightKey(cfg, ProfilePrimary, "v1", digest) {
		t.Fatalf("custom profile preflight key must differ from primary")
	}

	explicitFallback := testConfig(t, claudeBin)
	explicitFallback.OllamaBin = ollamaBin
	explicitFallback.SkillOverrides = map[string]RouteOverride{"testing": {Fallback: ProfileFallback}}
	if err := explicitFallback.Validate(); err != nil {
		t.Fatalf("explicit fallback Validate: %v", err)
	}
	save(explicitFallback, ProfilePrimary)
	if _, err := RequirePreflight(ctx, runner, explicitFallback); err == nil || !strings.Contains(err.Error(), "fallback record") {
		t.Fatalf("explicit default fallback override should require its record, got %v", err)
	}
}

func TestRunPreflightIncludesOverrideProfiles(t *testing.T) {
	clearProviderEnv(t)
	cfg := Config{
		Root: t.TempDir(), VarRoot: t.TempDir(),
		PrimaryProvider: ProviderClaude, PrimaryModel: "sonnet",
		FallbackProvider: ProviderOllama, FallbackModel: "deepseek",
		FallbackEnabled: false,
		ClaudeBin:       executableStub(t, "claude"),
		OllamaBin:       executableStub(t, "ollama"),
		Timeout:         time.Second, MaxTurns: 3,
		Profiles: map[string]RoleBinding{
			"fast": {Provider: ProviderClaude, Model: "haiku"},
		},
		SkillOverrides: map[string]RouteOverride{
			"testing": {Primary: "fast"},
		},
	}
	file, err := RunPreflight(context.Background(), &versionThenFailRunner{}, cfg)
	if err == nil {
		t.Fatalf("expected failing preflight to return an error")
	}
	var fast *Record
	for i := range file.Records {
		if file.Records[i].Profile == "fast" {
			fast = &file.Records[i]
		}
	}
	if fast == nil {
		t.Fatalf("preflight did not run override profile: %+v", file.Records)
	}
	if fast.Provider != ProviderClaude || fast.Model != "haiku" {
		t.Fatalf("override preflight record = %+v", fast)
	}
	args := strings.Join(fast.ArgsRead, " ")
	if !strings.HasPrefix(args, "--model haiku -p ") || !strings.Contains(args, "--tools Read,Grep,Glob") {
		t.Fatalf("override preflight args = %q", args)
	}
}
