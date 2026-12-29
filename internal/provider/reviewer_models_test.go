package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

func TestReviewerModelListConfigurationAndPrecedence(t *testing.T) {
	t.Run("dotenv ordered list trims entries and preserves duplicates", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, "DETENT_REVIEWER_PROVIDER=ollama\nDETENT_REVIEWER_MODEL= inkling-2-small:cloud, kimi-k3:cloud , inkling-2-small:cloud \n")
		cfg := mustConfigForTest(t, dir, Overrides{})
		got, err := cfg.ReviewerModelList()
		if err != nil {
			t.Fatalf("ReviewerModelList: %v", err)
		}
		want := "inkling-2-small:cloud,kimi-k3:cloud,inkling-2-small:cloud"
		if strings.Join(got, ",") != want {
			t.Fatalf("reviewer models = %q, want %q", strings.Join(got, ","), want)
		}
		bindings, err := cfg.ReviewerBindings()
		if err != nil {
			t.Fatalf("ReviewerBindings: %v", err)
		}
		if len(bindings) != 3 ||
			bindings[0] != (RoleBinding{Provider: ProviderOllama, Model: "inkling-2-small:cloud"}) ||
			bindings[1] != (RoleBinding{Provider: ProviderOllama, Model: "kimi-k3:cloud"}) ||
			bindings[2] != bindings[0] {
			t.Fatalf("reviewer bindings = %+v", bindings)
		}
		first, err := cfg.Binding(ProfileReviewer)
		if err != nil || first != bindings[0] {
			t.Fatalf("first reviewer binding = %+v, %v", first, err)
		}
	})

	t.Run("single value is a one-entry list", func(t *testing.T) {
		clearProviderEnv(t)
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{ReviewerProvider: ProviderOllama, ReviewerModel: "single:cloud"})
		got, err := cfg.ReviewerModelList()
		if err != nil || len(got) != 1 || got[0] != "single:cloud" {
			t.Fatalf("single reviewer models = %v, %v", got, err)
		}
		if !cfg.ReviewerConfigured() {
			t.Fatal("single reviewer model should be configured")
		}
	})

	t.Run("cli list overrides environment and dotenv", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, "DETENT_REVIEWER_PROVIDER=ollama\nDETENT_REVIEWER_MODEL=dotenv-a,dotenv-b\n")
		t.Setenv("DETENT_REVIEWER_PROVIDER", "ollama")
		t.Setenv("DETENT_REVIEWER_MODEL", "env-a,env-b")
		cfg := mustConfigForTest(t, dir, Overrides{ReviewerProvider: ProviderClaude, ReviewerModel: "cli-a, cli-b"})
		got, err := cfg.ReviewerModelList()
		if err != nil || cfg.ReviewerProvider != ProviderClaude || strings.Join(got, ",") != "cli-a,cli-b" {
			t.Fatalf("cli reviewer = %s/%v, %v", cfg.ReviewerProvider, got, err)
		}
	})

	t.Run("environment list overrides dotenv", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, "DETENT_REVIEWER_PROVIDER=ollama\nDETENT_REVIEWER_MODEL=dotenv-a,dotenv-b\n")
		t.Setenv("DETENT_REVIEWER_PROVIDER", "ollama")
		t.Setenv("DETENT_REVIEWER_MODEL", "env-a, env-b")
		cfg := mustConfigForTest(t, dir, Overrides{})
		got, err := cfg.ReviewerModelList()
		if err != nil || strings.Join(got, ",") != "env-a,env-b" {
			t.Fatalf("environment reviewer models = %v, %v", got, err)
		}
	})

	t.Run("legacy reviewer list works", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_REVIEWER_PROVIDER", "ollama")
		t.Setenv("ORCHESTRATOR_REVIEWER_MODEL", "legacy-a, legacy-b")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		got, err := cfg.ReviewerModelList()
		if err != nil || strings.Join(got, ",") != "legacy-a,legacy-b" {
			t.Fatalf("legacy reviewer models = %v, %v", got, err)
		}
	})

	t.Run("invalid and partial lists fail validation", func(t *testing.T) {
		cases := []struct {
			name      string
			overrides Overrides
			want      string
		}{
			{"provider without model", Overrides{ReviewerProvider: ProviderOllama}, "reviewer model must be set"},
			{"model without provider", Overrides{ReviewerModel: "a,b"}, "reviewer provider must be set"},
			{"empty middle entry", Overrides{ReviewerProvider: ProviderOllama, ReviewerModel: "a,,b"}, "empty entry"},
			{"trailing empty entry", Overrides{ReviewerProvider: ProviderOllama, ReviewerModel: "a,"}, "empty entry"},
			{"leading empty entry", Overrides{ReviewerProvider: ProviderOllama, ReviewerModel: ",a"}, "empty entry"},
			{"invalid model entry", Overrides{ReviewerProvider: ProviderOllama, ReviewerModel: "a,bad model"}, "model"},
			{"flag model entry", Overrides{ReviewerProvider: ProviderOllama, ReviewerModel: "a,-bad"}, "model"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clearProviderEnv(t)
				_, err := readConfigForTest(t, t.TempDir(), tc.overrides)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("LoadConfig error = %v, want %q", err, tc.want)
				}
			})
		}
	})
}

func TestReviewerBindingsAndIndependenceForList(t *testing.T) {
	base := Config{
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
	cfg := base
	cfg.ReviewerProvider = ProviderOllama
	cfg.ReviewerModel = "r1, r2"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	bindings, err := cfg.ReviewerBindings()
	if err != nil || len(bindings) != 2 || bindings[0].Model != "r1" || bindings[1].Model != "r2" {
		t.Fatalf("reviewer bindings = %+v, %v", bindings, err)
	}
	if !cfg.ReviewerIndependent() {
		t.Fatal("distinct reviewer list should be independent")
	}
	first, err := cfg.Binding(ProfileReviewer)
	if err != nil || first != bindings[0] {
		t.Fatalf("reviewer binding = %+v, %v", first, err)
	}

	for name, tc := range map[string]struct {
		provider string
		models   string
	}{
		"same as primary":  {ProviderClaude, "r1, sonnet"},
		"same as fallback": {ProviderOllama, "r1, deepseek-test"},
	} {
		cfg := base
		cfg.ReviewerProvider = tc.provider
		cfg.ReviewerModel = tc.models
		if err := cfg.Validate(); err != nil {
			t.Fatalf("%s Validate: %v", name, err)
		}
		if cfg.ReviewerIndependent() {
			t.Fatalf("%s should not be independent", name)
		}
	}

	disabled := base
	disabled.FallbackEnabled = false
	disabled.ReviewerProvider = ProviderOllama
	disabled.ReviewerModel = "r1, deepseek-test"
	if err := disabled.Validate(); err != nil {
		t.Fatalf("disabled Validate: %v", err)
	}
	if !disabled.ReviewerIndependent() {
		t.Fatal("disabled fallback should leave the reviewer list independent")
	}
}

func TestReviewerModelListPreflightRequiresEveryModel(t *testing.T) {
	clearProviderEnv(t)
	ctx := context.Background()
	runner := workspace.ExecRunner{}
	claudeBin := makeFakeCLI(t, `echo "2.1.999 (Claude Code)"`)
	ollamaBin := makeFakeCLI(t, `echo ollama version 0.9.0`)
	cfg := testConfig(t, claudeBin)
	cfg.OllamaBin = ollamaBin
	cfg.ReviewerProvider = ProviderOllama
	cfg.ReviewerModel = "m1, m2"
	digest := workspace.SandboxProfileDigest()

	primaryVersion, err := ProviderVersion(ctx, runner, cfg, ProfilePrimary)
	if err != nil {
		t.Fatalf("primary version: %v", err)
	}
	if err := SavePreflight(cfg.VarRoot, Record{Profile: ProfilePrimary, Key: PreflightKey(cfg, ProfilePrimary, primaryVersion, digest), Passed: true}); err != nil {
		t.Fatal(err)
	}
	saveReviewer := func(model string, passed bool) {
		t.Helper()
		rc := cfg
		rc.ReviewerModel = model
		version, verr := ProviderVersion(ctx, runner, rc, ProfileReviewer)
		if verr != nil {
			t.Fatalf("reviewer version %s: %v", model, verr)
		}
		if serr := SavePreflight(cfg.VarRoot, Record{Profile: ProfileReviewer, Key: PreflightKey(rc, ProfileReviewer, version, digest), Passed: passed}); serr != nil {
			t.Fatal(serr)
		}
	}
	key1 := func() string {
		rc := cfg
		rc.ReviewerModel = "m1"
		version, verr := ProviderVersion(ctx, runner, rc, ProfileReviewer)
		if verr != nil {
			t.Fatal(verr)
		}
		return PreflightKey(rc, ProfileReviewer, version, digest)
	}()
	rc2 := cfg
	rc2.ReviewerModel = "m2"
	version2, err := ProviderVersion(ctx, runner, rc2, ProfileReviewer)
	if err != nil {
		t.Fatal(err)
	}
	key2 := PreflightKey(rc2, ProfileReviewer, version2, digest)
	if key1 == key2 {
		t.Fatal("reviewer preflight keys must distinguish models")
	}

	saveReviewer("m1", true)
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil || !strings.Contains(err.Error(), "reviewer record") || !strings.Contains(err.Error(), "m2") {
		t.Fatalf("missing second reviewer model error = %v", err)
	}
	saveReviewer("m2", false)
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil || !strings.Contains(err.Error(), "reviewer record") {
		t.Fatalf("failed second reviewer model error = %v", err)
	}
	saveReviewer("m2", true)
	fallback, err := RequirePreflight(ctx, runner, cfg)
	if err != nil {
		t.Fatalf("all reviewer records present: %v", err)
	}
	if fallback {
		t.Fatal("fallback should remain disabled without its record")
	}

	stale := cfg
	stale.ReviewerModel = "m1, m3"
	if _, err := RequirePreflight(ctx, runner, stale); err == nil || !strings.Contains(err.Error(), "reviewer record") || !strings.Contains(err.Error(), "m3") {
		t.Fatalf("stale reviewer model error = %v", err)
	}
}

func TestRunPreflightIncludesEveryReviewerModel(t *testing.T) {
	clearProviderEnv(t)
	cfg := Config{
		Root: t.TempDir(), VarRoot: t.TempDir(),
		PrimaryProvider: ProviderClaude, PrimaryModel: "sonnet",
		FallbackProvider: ProviderOllama, FallbackModel: "deepseek",
		ReviewerProvider: ProviderOllama, ReviewerModel: "m1, m2",
		FallbackEnabled: false, ClaudeBin: executableStub(t, "claude"), OllamaBin: executableStub(t, "ollama"),
		Timeout: time.Second, MaxTurns: 3,
	}
	file, err := RunPreflight(context.Background(), &versionThenFailRunner{}, cfg)
	if err == nil {
		t.Fatal("expected failing preflight to return an error")
	}
	var reviewers []Record
	for _, rec := range file.Records {
		if rec.Profile == ProfileReviewer {
			reviewers = append(reviewers, rec)
		}
	}
	if len(reviewers) != 2 || reviewers[0].Model != "m1" || reviewers[1].Model != "m2" {
		t.Fatalf("reviewer records = %+v", reviewers)
	}
	if reviewers[0].Key == reviewers[1].Key {
		t.Fatalf("reviewer records share a key: %+v", reviewers)
	}
	if !strings.Contains(strings.Join(reviewers[0].ArgsRead, " "), "--model m1") ||
		!strings.Contains(strings.Join(reviewers[1].ArgsRead, " "), "--model m2") {
		t.Fatalf("reviewer args = %+v / %+v", reviewers[0].ArgsRead, reviewers[1].ArgsRead)
	}
}

func TestClaudeRunTaskReviewerModelOverride(t *testing.T) {
	clearProviderEnv(t)
	envelope := strings.Replace(strings.Replace(successEnvelope, "claude-sonnet-test", "m2", 1), `"status":"COMPLETED"`, `"status":"APPROVED"`, 1)
	claudeBin := executableStub(t, "claude")
	cfg := testConfig(t, claudeBin)
	cfg.ReviewerProvider = ProviderClaude
	cfg.ReviewerModel = "m1, m2"
	runner := &recordingRunner{result: workspace.Result{ExitCode: 0, Stdout: envelope}}
	resp, err := (&Claude{Config: cfg, Runner: runner}).RunTask(context.Background(), Request{
		TaskKey: "review", Skill: "review", Prompt: "review it",
		WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
		Mutating: false, Profile: ProfileReviewer, ModelOverride: "m2",
	})
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if resp.Provider != ProviderClaude || resp.Profile != ProfileReviewer || resp.Model != "m2" {
		t.Fatalf("attribution = provider %q profile %q model %q", resp.Provider, resp.Profile, resp.Model)
	}
	if len(runner.commands) != 1 {
		t.Fatalf("commands = %d, want 1", len(runner.commands))
	}
	args := strings.Join(runner.commands[0].Args, " ")
	if !strings.HasPrefix(args, "--model m2 -p ") || strings.Contains(args, "--model m1") {
		t.Fatalf("reviewer override args = %q", args)
	}

	badRunner := &recordingRunner{result: workspace.Result{ExitCode: 0, Stdout: envelope}}
	if _, err := (&Claude{Config: cfg, Runner: badRunner}).RunTask(context.Background(), Request{
		TaskKey: "review", Skill: "review", Prompt: "review it",
		WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
		Profile: ProfileReviewer, ModelOverride: "bad model",
	}); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("invalid override error = %v", err)
	}
	if len(badRunner.commands) != 0 {
		t.Fatal("invalid override launched the provider")
	}
}
