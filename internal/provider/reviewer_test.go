package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

func TestReviewerConfigurationPrecedenceAndValidation(t *testing.T) {
	t.Run("defaults are unset and keep primary routing", func(t *testing.T) {
		clearProviderEnv(t)
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.ReviewerProvider != "" || cfg.ReviewerModel != "" || cfg.ReviewerConfigured() {
			t.Fatalf("reviewer should be unset by default: %+v", cfg)
		}
		if cfg.ReviewerIndependent() {
			t.Fatalf("unset reviewer must not be labeled independent")
		}
		reviewer, err := cfg.Binding(ProfileReviewer)
		if err != nil {
			t.Fatalf("reviewer binding: %v", err)
		}
		primary, err := cfg.Binding(ProfilePrimary)
		if err != nil {
			t.Fatalf("primary binding: %v", err)
		}
		if reviewer != primary {
			t.Fatalf("unset reviewer binding = %+v, want primary %+v", reviewer, primary)
		}
	})

	dotenv := "DETENT_REVIEWER_PROVIDER=claude\nDETENT_REVIEWER_MODEL=dotenv-review-model\n"

	t.Run("cli overrides environment and dotenv", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, dotenv)
		t.Setenv("DETENT_REVIEWER_PROVIDER", "ollama")
		t.Setenv("DETENT_REVIEWER_MODEL", "env-review-model")
		cfg := mustConfigForTest(t, dir, Overrides{ReviewerProvider: "claude", ReviewerModel: "cli-review-model"})
		if cfg.ReviewerProvider != ProviderClaude || cfg.ReviewerModel != "cli-review-model" {
			t.Fatalf("reviewer = %s/%s, want cli override", cfg.ReviewerProvider, cfg.ReviewerModel)
		}
	})

	t.Run("environment overrides dotenv", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, dotenv)
		t.Setenv("DETENT_REVIEWER_PROVIDER", "ollama")
		t.Setenv("DETENT_REVIEWER_MODEL", "env-review-model")
		cfg := mustConfigForTest(t, dir, Overrides{})
		if cfg.ReviewerProvider != ProviderOllama || cfg.ReviewerModel != "env-review-model" {
			t.Fatalf("reviewer = %s/%s, want environment override", cfg.ReviewerProvider, cfg.ReviewerModel)
		}
	})

	t.Run("dotenv overrides legacy ORCHESTRATOR variables", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, dotenv)
		t.Setenv("ORCHESTRATOR_REVIEWER_PROVIDER", "ollama")
		t.Setenv("ORCHESTRATOR_REVIEWER_MODEL", "legacy-review-model")
		cfg := mustConfigForTest(t, dir, Overrides{})
		if cfg.ReviewerProvider != ProviderClaude || cfg.ReviewerModel != "dotenv-review-model" {
			t.Fatalf("reviewer = %s/%s, want dotenv override", cfg.ReviewerProvider, cfg.ReviewerModel)
		}
	})

	t.Run("legacy reviewer settings use legacy role defaults", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_REVIEWER_PROVIDER", "ollama")
		t.Setenv("ORCHESTRATOR_REVIEWER_MODEL", "legacy-review-model")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.ReviewerProvider != ProviderOllama || cfg.ReviewerModel != "legacy-review-model" {
			t.Fatalf("reviewer = %s/%s, want legacy values", cfg.ReviewerProvider, cfg.ReviewerModel)
		}
		if cfg.PrimaryProvider != ProviderClaude || cfg.PrimaryModel != "sonnet" ||
			cfg.FallbackProvider != ProviderOllama || cfg.FallbackModel != DefaultPrimaryModel {
			t.Fatalf("legacy reviewer setting should select legacy role defaults: %+v", cfg)
		}
	})

	t.Run("invalid and partial settings fail validation", func(t *testing.T) {
		cases := []struct {
			name      string
			envKey    string
			envValue  string
			overrides Overrides
			want      string
		}{
			{"provider without model", "", "", Overrides{ReviewerProvider: ProviderOllama}, "reviewer model must be set"},
			{"model without provider", "", "", Overrides{ReviewerModel: "inkling-2-small:cloud"}, "reviewer provider must be set"},
			{"invalid provider", "", "", Overrides{ReviewerProvider: "bogus", ReviewerModel: "m"}, "reviewer"},
			{"invalid model with space", "", "", Overrides{ReviewerProvider: ProviderOllama, ReviewerModel: "bad model"}, "model"},
			{"invalid env provider", "DETENT_REVIEWER_PROVIDER", "bogus", Overrides{ReviewerModel: "m"}, "reviewer"},
			{"invalid legacy model", "ORCHESTRATOR_REVIEWER_MODEL", "-bad", Overrides{ReviewerProvider: ProviderOllama}, "model"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clearProviderEnv(t)
				if tc.envKey != "" {
					t.Setenv(tc.envKey, tc.envValue)
				}
				_, err := readConfigForTest(t, t.TempDir(), tc.overrides)
				if err == nil {
					t.Fatalf("expected validation error")
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %q does not mention %q", err, tc.want)
				}
			})
		}
	})
}

func TestReviewerBindingAndIndependenceLabels(t *testing.T) {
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
	cases := []struct {
		name        string
		provider    string
		model       string
		fallback    bool
		independent bool
	}{
		{"unset keeps primary routing", "", "", true, false},
		{"distinct reviewer is independent", ProviderOllama, "inkling-2-small:cloud", true, true},
		{"same as primary is not independent", ProviderClaude, "sonnet", true, false},
		{"same as enabled fallback is not independent", ProviderOllama, "deepseek-test", true, false},
		{"same as disabled fallback is independent", ProviderOllama, "deepseek-test", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.FallbackEnabled = tc.fallback
			cfg.ReviewerProvider = tc.provider
			cfg.ReviewerModel = tc.model
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if got := cfg.ReviewerConfigured(); got != (tc.provider != "" && tc.model != "") {
				t.Fatalf("ReviewerConfigured = %v", got)
			}
			if got := cfg.ReviewerIndependent(); got != tc.independent {
				t.Fatalf("ReviewerIndependent = %v, want %v", got, tc.independent)
			}
			reviewer, err := cfg.Binding(ProfileReviewer)
			if err != nil {
				t.Fatalf("reviewer binding: %v", err)
			}
			if tc.provider == "" {
				primary, _ := cfg.Binding(ProfilePrimary)
				if reviewer != primary {
					t.Fatalf("unset reviewer binding = %+v, want primary %+v", reviewer, primary)
				}
			} else if reviewer.Provider != tc.provider || reviewer.Model != tc.model {
				t.Fatalf("reviewer binding = %+v", reviewer)
			}
		})
	}
}

func TestReviewerInvocationUsesConfiguredProviderAndReadOnlyTools(t *testing.T) {
	clearProviderEnv(t)
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OLLAMA_API_KEY", "ollama-secret-value-123456")
	envelope := strings.Replace(strings.Replace(successEnvelope, "claude-sonnet-test", "inkling-2-small:cloud", 1), `"status":"COMPLETED"`, `"status":"APPROVED"`, 1)

	t.Run("ollama reviewer identity", func(t *testing.T) {
		ollamaBin := executableStub(t, "ollama")
		cfg := testConfig(t, executableStub(t, "claude"))
		cfg.OllamaBin = ollamaBin
		cfg.ReviewerProvider = ProviderOllama
		cfg.ReviewerModel = "inkling-2-small:cloud"
		runner := &recordingRunner{result: workspace.Result{ExitCode: 0, Stdout: envelope}}
		resp, err := (&Claude{Config: cfg, Runner: runner}).RunTask(context.Background(), Request{
			TaskKey: "review", Skill: "review", Prompt: "review it",
			WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
			Mutating: false, Profile: ProfileReviewer,
		})
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		if resp.Provider != ProviderOllama || resp.Profile != ProfileReviewer || resp.Model != "inkling-2-small:cloud" {
			t.Fatalf("attribution = provider %q profile %q model %q", resp.Provider, resp.Profile, resp.Model)
		}
		if len(runner.commands) != 1 {
			t.Fatalf("commands = %d, want 1", len(runner.commands))
		}
		cmd := runner.commands[0]
		if cmd.Name != ollamaBin {
			t.Fatalf("command name = %q, want %q", cmd.Name, ollamaBin)
		}
		args := strings.Join(cmd.Args, " ")
		wantPrefix := "launch claude --model inkling-2-small:cloud --yes -- -p "
		if !strings.HasPrefix(args, wantPrefix) {
			t.Fatalf("reviewer args = %q, want prefix %q", args, wantPrefix)
		}
		if strings.Contains(args, "--model sonnet") || strings.Contains(args, "deepseek") {
			t.Fatalf("reviewer args used implementation model: %q", args)
		}
		if !strings.Contains(args, "--tools Read,Grep,Glob") || !strings.Contains(args, "--permission-mode dontAsk") || strings.Contains(args, "Edit") {
			t.Fatalf("review must use read-only tools: %q", args)
		}
		env := envMap(cmd.Env)
		if env["HOME"] == "" || env["HOME"] == realHome || env["CLAUDE_CONFIG_DIR"] != filepath.Join(env["HOME"], ".claude") {
			t.Fatalf("ollama reviewer identity did not isolate HOME/config: %v", env)
		}
		if env["OLLAMA_API_KEY"] != "ollama-secret-value-123456" {
			t.Fatalf("ollama reviewer identity missing OLLAMA_API_KEY")
		}
		if _, ok := env["ANTHROPIC_API_KEY"]; ok {
			t.Fatalf("ollama reviewer identity exposed ANTHROPIC_API_KEY")
		}
	})

	t.Run("native claude reviewer identity", func(t *testing.T) {
		envelope := strings.Replace(strings.Replace(successEnvelope, "claude-sonnet-test", "opus-review", 1), `"status":"COMPLETED"`, `"status":"APPROVED"`, 1)
		claudeBin := executableStub(t, "claude")
		cfg := testConfig(t, claudeBin)
		cfg.ReviewerProvider = ProviderClaude
		cfg.ReviewerModel = "opus-review"
		runner := &recordingRunner{result: workspace.Result{ExitCode: 0, Stdout: envelope}}
		resp, err := (&Claude{Config: cfg, Runner: runner}).RunTask(context.Background(), Request{
			TaskKey: "review", Skill: "review", Prompt: "review it",
			WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
			Mutating: false, Profile: ProfileReviewer,
		})
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		if resp.Provider != ProviderClaude || resp.Profile != ProfileReviewer || resp.Model != "opus-review" {
			t.Fatalf("attribution = provider %q profile %q model %q", resp.Provider, resp.Profile, resp.Model)
		}
		cmd := runner.commands[0]
		args := strings.Join(cmd.Args, " ")
		if cmd.Name != claudeBin || !strings.HasPrefix(args, "--model opus-review -p ") {
			t.Fatalf("native reviewer command = %q %q", cmd.Name, args)
		}
		if !strings.Contains(args, "--tools Read,Grep,Glob") || strings.Contains(args, "Edit") {
			t.Fatalf("native reviewer must use read-only tools: %q", args)
		}
	})

	t.Run("args template uses reviewer binding", func(t *testing.T) {
		cfg := Config{
			PrimaryProvider: ProviderClaude, PrimaryModel: "sonnet",
			FallbackProvider: ProviderOllama, FallbackModel: "deepseek",
			ReviewerProvider: ProviderOllama, ReviewerModel: "inkling-2-small:cloud",
			MaxTurns: 9,
		}
		args := strings.Join(ArgsTemplate(cfg, ProfileReviewer, false), " ")
		if !strings.HasPrefix(args, "launch claude --model inkling-2-small:cloud --yes -- -p ") {
			t.Fatalf("reviewer args template = %q", args)
		}
		if !strings.Contains(args, "--tools Read,Grep,Glob") || !strings.Contains(args, "--max-turns 9") {
			t.Fatalf("reviewer args template missing read-only flags: %q", args)
		}
		if PreflightKey(cfg, ProfileReviewer, "v1", "sandbox") == PreflightKey(cfg, ProfilePrimary, "v1", "sandbox") {
			t.Fatalf("reviewer preflight key must be distinct from primary")
		}
	})
}

func TestPreflightRequiresPassingReviewerRecord(t *testing.T) {
	clearProviderEnv(t)
	ctx := context.Background()
	runner := workspace.ExecRunner{}
	claudeBin := makeFakeCLI(t, `echo '2.1.999 (Claude Code)'`)
	ollamaBin := makeFakeCLI(t, `echo 'ollama version 0.9.0'`)
	cfg := testConfig(t, claudeBin)
	cfg.OllamaBin = ollamaBin
	cfg.ReviewerProvider = ProviderOllama
	cfg.ReviewerModel = "inkling-2-small:cloud"
	digest := workspace.SandboxProfileDigest()

	version, err := ProviderVersion(ctx, runner, cfg, ProfilePrimary)
	if err != nil {
		t.Fatalf("primary version: %v", err)
	}
	if err := SavePreflight(cfg.VarRoot, Record{Profile: ProfilePrimary, Key: PreflightKey(cfg, ProfilePrimary, version, digest), Passed: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil || !strings.Contains(err.Error(), "reviewer record") {
		t.Fatalf("expected missing reviewer record rejection, got %v", err)
	}
	reviewerVersion, err := ProviderVersion(ctx, runner, cfg, ProfileReviewer)
	if err != nil {
		t.Fatalf("reviewer version: %v", err)
	}
	reviewerKey := PreflightKey(cfg, ProfileReviewer, reviewerVersion, digest)
	if err := SavePreflight(cfg.VarRoot, Record{Profile: ProfileReviewer, Key: reviewerKey, Passed: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil || !strings.Contains(err.Error(), "reviewer record") {
		t.Fatalf("expected failed reviewer record rejection, got %v", err)
	}
	if err := SavePreflight(cfg.VarRoot, Record{Profile: ProfileReviewer, Key: reviewerKey, Passed: true}); err != nil {
		t.Fatal(err)
	}
	fallback, err := RequirePreflight(ctx, runner, cfg)
	if err != nil {
		t.Fatalf("require with primary and reviewer records: %v", err)
	}
	if fallback {
		t.Fatalf("fallback should remain disabled without its record")
	}

	stale := cfg
	stale.ReviewerModel = "other-reviewer-model"
	if _, err := RequirePreflight(ctx, runner, stale); err == nil || !strings.Contains(err.Error(), "reviewer record") {
		t.Fatalf("expected stale reviewer record rejection, got %v", err)
	}

	unavailable := cfg
	unavailable.OllamaBin = "/nonexistent/detent-reviewer-ollama"
	if _, err := RequirePreflight(ctx, runner, unavailable); err == nil || !strings.Contains(err.Error(), "reviewer provider unavailable") {
		t.Fatalf("expected unavailable reviewer provider rejection, got %v", err)
	}
}

type versionThenFailRunner struct{}

func (r *versionThenFailRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	if len(cmd.Args) == 1 && cmd.Args[0] == "--version" {
		return workspace.Result{ExitCode: 0, Stdout: "1.0.0\n"}, nil
	}
	return workspace.Result{ExitCode: 1, Stderr: "probe failed"}, nil
}

func TestRunPreflightIncludesConfiguredReviewerProfile(t *testing.T) {
	clearProviderEnv(t)
	cfg := Config{
		Root: t.TempDir(), VarRoot: t.TempDir(),
		PrimaryProvider: ProviderClaude, PrimaryModel: "sonnet",
		FallbackProvider: ProviderOllama, FallbackModel: "deepseek",
		ReviewerProvider: ProviderOllama, ReviewerModel: "inkling-2-small:cloud",
		FallbackEnabled: false, ClaudeBin: executableStub(t, "claude"), OllamaBin: executableStub(t, "ollama"),
		Timeout: time.Second, MaxTurns: 3,
	}
	file, err := RunPreflight(context.Background(), &versionThenFailRunner{}, cfg)
	if err == nil {
		t.Fatalf("expected failing preflight to return an error")
	}
	var reviewer *Record
	for i := range file.Records {
		if file.Records[i].Profile == ProfileReviewer {
			reviewer = &file.Records[i]
		}
	}
	if reviewer == nil {
		t.Fatalf("preflight did not run reviewer profile: %+v", file.Records)
	}
	if reviewer.Provider != ProviderOllama || reviewer.Model != "inkling-2-small:cloud" {
		t.Fatalf("reviewer preflight record = %+v", reviewer)
	}
	args := strings.Join(reviewer.ArgsRead, " ")
	if !strings.HasPrefix(args, "launch claude --model inkling-2-small:cloud --yes -- -p ") || !strings.Contains(args, "--tools Read,Grep,Glob") {
		t.Fatalf("reviewer preflight args = %q", args)
	}
	if reviewer.Passed {
		t.Fatalf("reviewer preflight should record failed checks with failing runner")
	}
}
