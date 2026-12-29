package provider

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

var providerEnvKeys = []string{
	"DETENT_PRIMARY_PROVIDER",
	"DETENT_PRIMARY_MODEL",
	"DETENT_FALLBACK_PROVIDER",
	"DETENT_FALLBACK_MODEL",
	"DETENT_REVIEWER_PROVIDER",
	"DETENT_REVIEWER_MODEL",
	"DETENT_FALLBACK_ENABLED",
	"DETENT_CLAUDE_BIN",
	"DETENT_OLLAMA_BIN",
	"DETENT_TASK_TIMEOUT",
	"DETENT_MAX_TURNS",
	"DETENT_MAX_COOLDOWN",
	"DETENT_QUOTA_COOLDOWN",
	"DETENT_PROVIDER_PROFILES",
	"DETENT_SKILL_OVERRIDES",
	"DETENT_TASK_OVERRIDES",
	"DETENT_MODEL_PRICING",
	"DETENT_CONFIG_DIR",
	"DETENT_HOME",
	"ORCHESTRATOR_PRIMARY_PROVIDER",
	"ORCHESTRATOR_PRIMARY_MODEL",
	"ORCHESTRATOR_FALLBACK_PROVIDER",
	"ORCHESTRATOR_FALLBACK_MODEL",
	"ORCHESTRATOR_REVIEWER_PROVIDER",
	"ORCHESTRATOR_REVIEWER_MODEL",
	"ORCHESTRATOR_FALLBACK_ENABLED",
	"ORCHESTRATOR_CLAUDE_BIN",
	"ORCHESTRATOR_OLLAMA_BIN",
	"ORCHESTRATOR_TASK_TIMEOUT",
	"ORCHESTRATOR_MAX_TURNS",
	"ORCHESTRATOR_MAX_COOLDOWN",
	"ORCHESTRATOR_QUOTA_COOLDOWN",
	"ORCHESTRATOR_PROVIDER_PROFILES",
	"ORCHESTRATOR_SKILL_OVERRIDES",
	"ORCHESTRATOR_TASK_OVERRIDES",
}

func clearProviderEnv(t *testing.T) {
	t.Helper()
	for _, key := range providerEnvKeys {
		t.Setenv(key, "")
	}
}

func readConfigForTest(t *testing.T, configDir string, overrides Overrides) (Config, error) {
	t.Helper()
	return LoadConfig(LoadOptions{
		Root:      t.TempDir(),
		VarRoot:   t.TempDir(),
		ConfigDir: configDir,
		Overrides: overrides,
	})
}

func mustConfigForTest(t *testing.T, configDir string, overrides Overrides) Config {
	t.Helper()
	cfg, err := readConfigForTest(t, configDir, overrides)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return cfg
}

func writeDotEnvFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTrackedEnvExampleMatchesDefaults(t *testing.T) {
	clearProviderEnv(t)
	data, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatalf("read .env.example: %v", err)
	}
	values, err := ParseDotEnv(data, ".env.example")
	if err != nil {
		t.Fatalf("ParseDotEnv(.env.example): %v", err)
	}
	want := map[string]string{
		"DETENT_PRIMARY_PROVIDER":  "ollama",
		"DETENT_PRIMARY_MODEL":     "deepseek-v4.1-flash:1214-cloud",
		"DETENT_FALLBACK_PROVIDER": "claude",
		"DETENT_FALLBACK_MODEL":    "sonnet",
		"DETENT_FALLBACK_ENABLED":  "true",
		"DETENT_CLAUDE_BIN":        "claude",
		"DETENT_OLLAMA_BIN":        "ollama",
		"DETENT_TASK_TIMEOUT":      "15m",
		"DETENT_MAX_TURNS":         "50",
		"DETENT_MAX_COOLDOWN":      "2m",
		"DETENT_QUOTA_COOLDOWN":    "30s",
	}
	for key, value := range want {
		if values[key] != value {
			t.Fatalf(".env.example %s = %q, want %q", key, values[key], value)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := mustConfigForTest(t, dir, Overrides{})
	if cfg.PrimaryProvider != DefaultPrimaryProvider || cfg.PrimaryModel != DefaultPrimaryModel ||
		cfg.FallbackProvider != DefaultFallbackProvider || cfg.FallbackModel != DefaultFallbackModel ||
		!cfg.FallbackEnabled || cfg.ClaudeBin != DefaultClaudeBin || cfg.OllamaBin != DefaultOllamaBin ||
		cfg.Timeout != DefaultTaskTimeout || cfg.MaxTurns != DefaultMaxTurns ||
		cfg.MaxCooldown != DefaultMaxCooldown || cfg.QuotaCooldown != DefaultQuotaCooldown {
		t.Fatalf(".env.example does not produce built-in defaults: %+v", cfg)
	}
	if cfg.ReviewerConfigured() || cfg.ReviewerProvider != "" || cfg.ReviewerModel != "" || cfg.ReviewerIndependent() {
		t.Fatalf(".env.example must leave reviewer settings unset by default: %+v", cfg)
	}
	if _, ok := values["DETENT_REVIEWER_PROVIDER"]; ok {
		t.Fatalf(".env.example must not set an active reviewer provider: %q", values["DETENT_REVIEWER_PROVIDER"])
	}
	if _, ok := values["DETENT_REVIEWER_MODEL"]; ok {
		t.Fatalf(".env.example must not set an active reviewer model: %q", values["DETENT_REVIEWER_MODEL"])
	}
}

func TestDefaultProviderConfiguration(t *testing.T) {
	clearProviderEnv(t)
	cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
	if cfg.PrimaryProvider != ProviderOllama || cfg.PrimaryModel != DefaultPrimaryModel {
		t.Fatalf("primary default = %s/%s, want ollama/%s", cfg.PrimaryProvider, cfg.PrimaryModel, DefaultPrimaryModel)
	}
	if cfg.FallbackProvider != ProviderClaude || cfg.FallbackModel != DefaultFallbackModel {
		t.Fatalf("fallback default = %s/%s, want claude/%s", cfg.FallbackProvider, cfg.FallbackModel, DefaultFallbackModel)
	}
	if !cfg.FallbackEnabled || cfg.ClaudeBin != "claude" || cfg.OllamaBin != "ollama" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.Timeout != 15*time.Minute || cfg.MaxTurns != 50 {
		t.Fatalf("unexpected timeout/turns: %v/%d", cfg.Timeout, cfg.MaxTurns)
	}
	if cfg.MaxCooldown != 2*time.Minute || cfg.QuotaCooldown != 30*time.Second {
		t.Fatalf("unexpected cooldowns: %v/%v", cfg.MaxCooldown, cfg.QuotaCooldown)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config failed validation: %v", err)
	}
	primary, err := cfg.Binding(ProfilePrimary)
	if err != nil || primary.Provider != ProviderOllama || primary.Model != DefaultPrimaryModel {
		t.Fatalf("primary binding = %+v, %v", primary, err)
	}
	fallback, err := cfg.Binding(ProfileFallback)
	if err != nil || fallback.Provider != ProviderClaude || fallback.Model != DefaultFallbackModel {
		t.Fatalf("fallback binding = %+v, %v", fallback, err)
	}

	primaryArgs := ArgsTemplate(cfg, ProfilePrimary, false)
	wantPrefix := []string{"launch", "claude", "--model", DefaultPrimaryModel, "--yes", "--", "-p"}
	if len(primaryArgs) < len(wantPrefix) {
		t.Fatalf("primary args too short: %v", primaryArgs)
	}
	for i, want := range wantPrefix {
		if primaryArgs[i] != want {
			t.Fatalf("primary args[%d] = %q, want %q (args=%v)", i, primaryArgs[i], want, primaryArgs)
		}
	}
	for _, a := range primaryArgs[len(wantPrefix):] {
		if a == "--model" {
			t.Fatalf("ollama-hosted claude args must not repeat --model: %v", primaryArgs)
		}
	}
	fallbackArgs := strings.Join(ArgsTemplate(cfg, ProfileFallback, false), " ")
	if !strings.HasPrefix(fallbackArgs, "--model sonnet -p ") {
		t.Fatalf("fallback args must invoke native claude with sonnet: %s", fallbackArgs)
	}
}

func TestDeepSeekPrimaryClaudeFallbackAndSwappedRoles(t *testing.T) {
	cases := []struct {
		name             string
		primaryProvider  string
		primaryModel     string
		fallbackProvider string
		fallbackModel    string
	}{
		{"deepseek primary and claude fallback", ProviderOllama, DefaultPrimaryModel, ProviderClaude, DefaultFallbackModel},
		{"claude primary and deepseek fallback", ProviderClaude, DefaultFallbackModel, ProviderOllama, DefaultPrimaryModel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			cfg := mustConfigForTest(t, t.TempDir(), Overrides{
				PrimaryProvider:  tc.primaryProvider,
				PrimaryModel:     tc.primaryModel,
				FallbackProvider: tc.fallbackProvider,
				FallbackModel:    tc.fallbackModel,
			})
			primary, err := cfg.Binding(ProfilePrimary)
			if err != nil {
				t.Fatal(err)
			}
			if primary.Provider != tc.primaryProvider || primary.Model != tc.primaryModel {
				t.Fatalf("primary binding = %+v", primary)
			}
			fallback, err := cfg.Binding(ProfileFallback)
			if err != nil {
				t.Fatal(err)
			}
			if fallback.Provider != tc.fallbackProvider || fallback.Model != tc.fallbackModel {
				t.Fatalf("fallback binding = %+v", fallback)
			}
			if tc.primaryProvider == ProviderOllama {
				args := strings.Join(ArgsTemplate(cfg, ProfilePrimary, false), " ")
				if !strings.HasPrefix(args, "launch claude --model "+tc.primaryModel+" --yes -- -p ") {
					t.Fatalf("ollama primary args: %s", args)
				}
				args = strings.Join(ArgsTemplate(cfg, ProfileFallback, false), " ")
				if !strings.HasPrefix(args, "--model "+tc.fallbackModel+" -p ") {
					t.Fatalf("claude fallback args: %s", args)
				}
			} else {
				args := strings.Join(ArgsTemplate(cfg, ProfilePrimary, false), " ")
				if !strings.HasPrefix(args, "--model "+tc.primaryModel+" -p ") {
					t.Fatalf("claude primary args: %s", args)
				}
				args = strings.Join(ArgsTemplate(cfg, ProfileFallback, false), " ")
				if !strings.HasPrefix(args, "launch claude --model "+tc.fallbackModel+" --yes -- -p ") {
					t.Fatalf("ollama fallback args: %s", args)
				}
			}
		})
	}
}

func TestEnvironmentPrecedence(t *testing.T) {
	dotenv := `DETENT_PRIMARY_PROVIDER=claude
DETENT_PRIMARY_MODEL=dotenv-primary-model
DETENT_FALLBACK_PROVIDER=ollama
DETENT_FALLBACK_MODEL=dotenv-fallback-model
DETENT_FALLBACK_ENABLED=false
DETENT_CLAUDE_BIN=dotenv-claude
DETENT_OLLAMA_BIN=dotenv-ollama
DETENT_TASK_TIMEOUT=7m
DETENT_MAX_TURNS=7
DETENT_MAX_COOLDOWN=4m
DETENT_QUOTA_COOLDOWN=20s
`

	t.Run("cli overrides all sources", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, dotenv)
		t.Setenv("DETENT_PRIMARY_PROVIDER", "ollama")
		t.Setenv("DETENT_PRIMARY_MODEL", "env-primary-model")
		t.Setenv("DETENT_FALLBACK_PROVIDER", "claude")
		t.Setenv("DETENT_FALLBACK_MODEL", "env-fallback-model")
		t.Setenv("DETENT_FALLBACK_ENABLED", "true")
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-primary-model")
		t.Setenv("ORCHESTRATOR_FALLBACK_MODEL", "legacy-fallback-model")
		t.Setenv("ORCHESTRATOR_CLAUDE_BIN", "legacy-claude")
		t.Setenv("ORCHESTRATOR_OLLAMA_BIN", "legacy-ollama")
		t.Setenv("ORCHESTRATOR_TASK_TIMEOUT", "9m")
		t.Setenv("ORCHESTRATOR_MAX_TURNS", "9")
		falseVal := false
		timeout := 11 * time.Minute
		turns := 11
		cfg := mustConfigForTest(t, dir, Overrides{
			PrimaryProvider:  "ollama",
			PrimaryModel:     "cli-primary-model",
			FallbackProvider: "claude",
			FallbackModel:    "cli-fallback-model",
			FallbackEnabled:  &falseVal,
			ClaudeBin:        "cli-claude",
			OllamaBin:        "cli-ollama",
			Timeout:          &timeout,
			MaxTurns:         &turns,
		})
		if cfg.PrimaryProvider != "ollama" || cfg.PrimaryModel != "cli-primary-model" {
			t.Fatalf("primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
		if cfg.FallbackProvider != "claude" || cfg.FallbackModel != "cli-fallback-model" {
			t.Fatalf("fallback = %s/%s", cfg.FallbackProvider, cfg.FallbackModel)
		}
		if cfg.FallbackEnabled {
			t.Fatalf("fallback should be disabled by CLI override")
		}
		if cfg.ClaudeBin != "cli-claude" || cfg.OllamaBin != "cli-ollama" {
			t.Fatalf("bins = %s/%s", cfg.ClaudeBin, cfg.OllamaBin)
		}
		if cfg.Timeout != timeout || cfg.MaxTurns != turns {
			t.Fatalf("timeout/turns = %v/%d", cfg.Timeout, cfg.MaxTurns)
		}
	})

	t.Run("process environment over dotenv and legacy", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, dotenv)
		t.Setenv("DETENT_PRIMARY_PROVIDER", "ollama")
		t.Setenv("DETENT_PRIMARY_MODEL", "env-primary-model")
		t.Setenv("DETENT_FALLBACK_PROVIDER", "claude")
		t.Setenv("DETENT_FALLBACK_MODEL", "env-fallback-model")
		t.Setenv("DETENT_FALLBACK_ENABLED", "true")
		t.Setenv("DETENT_CLAUDE_BIN", "env-claude")
		t.Setenv("DETENT_OLLAMA_BIN", "env-ollama")
		t.Setenv("DETENT_TASK_TIMEOUT", "3m")
		t.Setenv("DETENT_MAX_TURNS", "3")
		t.Setenv("DETENT_MAX_COOLDOWN", "3m")
		t.Setenv("DETENT_QUOTA_COOLDOWN", "12s")
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-primary-model")
		t.Setenv("ORCHESTRATOR_FALLBACK_MODEL", "legacy-fallback-model")
		cfg := mustConfigForTest(t, dir, Overrides{})
		if cfg.PrimaryProvider != "ollama" || cfg.PrimaryModel != "env-primary-model" {
			t.Fatalf("primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
		if cfg.FallbackProvider != "claude" || cfg.FallbackModel != "env-fallback-model" || !cfg.FallbackEnabled {
			t.Fatalf("fallback = %+v", cfg)
		}
		if cfg.ClaudeBin != "env-claude" || cfg.OllamaBin != "env-ollama" {
			t.Fatalf("bins = %s/%s", cfg.ClaudeBin, cfg.OllamaBin)
		}
		if cfg.Timeout != 3*time.Minute || cfg.MaxTurns != 3 {
			t.Fatalf("timeout/turns = %v/%d", cfg.Timeout, cfg.MaxTurns)
		}
		if cfg.MaxCooldown != 3*time.Minute || cfg.QuotaCooldown != 12*time.Second {
			t.Fatalf("cooldowns = %v/%v", cfg.MaxCooldown, cfg.QuotaCooldown)
		}
	})

	t.Run("dotenv over legacy", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, dotenv)
		t.Setenv("ORCHESTRATOR_PRIMARY_PROVIDER", "ollama")
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-primary-model")
		t.Setenv("ORCHESTRATOR_FALLBACK_PROVIDER", "claude")
		t.Setenv("ORCHESTRATOR_FALLBACK_MODEL", "legacy-fallback-model")
		t.Setenv("ORCHESTRATOR_FALLBACK_ENABLED", "true")
		t.Setenv("ORCHESTRATOR_CLAUDE_BIN", "legacy-claude")
		t.Setenv("ORCHESTRATOR_OLLAMA_BIN", "legacy-ollama")
		t.Setenv("ORCHESTRATOR_TASK_TIMEOUT", "9m")
		t.Setenv("ORCHESTRATOR_MAX_TURNS", "9")
		t.Setenv("ORCHESTRATOR_MAX_COOLDOWN", "9m")
		t.Setenv("ORCHESTRATOR_QUOTA_COOLDOWN", "45s")
		cfg := mustConfigForTest(t, dir, Overrides{})
		if cfg.PrimaryProvider != "claude" || cfg.PrimaryModel != "dotenv-primary-model" {
			t.Fatalf("primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
		if cfg.FallbackProvider != "ollama" || cfg.FallbackModel != "dotenv-fallback-model" {
			t.Fatalf("fallback = %s/%s", cfg.FallbackProvider, cfg.FallbackModel)
		}
		if cfg.FallbackEnabled {
			t.Fatalf("fallback should be disabled by .env")
		}
		if cfg.ClaudeBin != "dotenv-claude" || cfg.OllamaBin != "dotenv-ollama" {
			t.Fatalf("bins = %s/%s", cfg.ClaudeBin, cfg.OllamaBin)
		}
		if cfg.Timeout != 7*time.Minute || cfg.MaxTurns != 7 {
			t.Fatalf("timeout/turns = %v/%d", cfg.Timeout, cfg.MaxTurns)
		}
		if cfg.MaxCooldown != 4*time.Minute || cfg.QuotaCooldown != 20*time.Second {
			t.Fatalf("cooldowns = %v/%v", cfg.MaxCooldown, cfg.QuotaCooldown)
		}
	})

	t.Run("legacy over defaults", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-primary-model")
		t.Setenv("ORCHESTRATOR_FALLBACK_MODEL", "legacy-fallback-model")
		t.Setenv("ORCHESTRATOR_CLAUDE_BIN", "legacy-claude")
		t.Setenv("ORCHESTRATOR_OLLAMA_BIN", "legacy-ollama")
		t.Setenv("ORCHESTRATOR_TASK_TIMEOUT", "9m")
		t.Setenv("ORCHESTRATOR_MAX_TURNS", "9")
		t.Setenv("ORCHESTRATOR_MAX_COOLDOWN", "9m")
		t.Setenv("ORCHESTRATOR_QUOTA_COOLDOWN", "45s")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.PrimaryProvider != ProviderClaude || cfg.PrimaryModel != "legacy-primary-model" {
			t.Fatalf("legacy primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
		if cfg.FallbackProvider != ProviderOllama || cfg.FallbackModel != "legacy-fallback-model" {
			t.Fatalf("legacy fallback = %s/%s", cfg.FallbackProvider, cfg.FallbackModel)
		}
		if cfg.ClaudeBin != "legacy-claude" || cfg.OllamaBin != "legacy-ollama" {
			t.Fatalf("legacy bins = %s/%s", cfg.ClaudeBin, cfg.OllamaBin)
		}
		if cfg.Timeout != 9*time.Minute || cfg.MaxTurns != 9 {
			t.Fatalf("legacy timeout/turns = %v/%d", cfg.Timeout, cfg.MaxTurns)
		}
		if cfg.MaxCooldown != 9*time.Minute || cfg.QuotaCooldown != 45*time.Second {
			t.Fatalf("legacy cooldowns = %v/%v", cfg.MaxCooldown, cfg.QuotaCooldown)
		}
	})

	t.Run("defaults when all sources absent", func(t *testing.T) {
		clearProviderEnv(t)
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.PrimaryProvider != ProviderOllama || cfg.PrimaryModel != DefaultPrimaryModel ||
			cfg.FallbackProvider != ProviderClaude || cfg.FallbackModel != DefaultFallbackModel ||
			!cfg.FallbackEnabled || cfg.Timeout != 15*time.Minute || cfg.MaxTurns != 50 ||
			cfg.MaxCooldown != DefaultMaxCooldown || cfg.QuotaCooldown != DefaultQuotaCooldown {
			t.Fatalf("unexpected defaults: %+v", cfg)
		}
	})
}

func TestQuotaCooldownClampedToMaxCooldown(t *testing.T) {
	clearProviderEnv(t)
	dir := t.TempDir()
	writeDotEnvFile(t, dir, "DETENT_MAX_COOLDOWN=10s\n")
	cfg := mustConfigForTest(t, dir, Overrides{})
	if cfg.MaxCooldown != 10*time.Second || cfg.QuotaCooldown != 10*time.Second {
		t.Fatalf("clamped cooldowns = %v/%v, want 10s/10s", cfg.MaxCooldown, cfg.QuotaCooldown)
	}
}

func TestLegacyConfigurationCompatibility(t *testing.T) {
	t.Run("legacy primary model preserves legacy role defaults", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-sonnet")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.PrimaryProvider != ProviderClaude || cfg.PrimaryModel != "legacy-sonnet" {
			t.Fatalf("primary = %s/%s, want claude/legacy-sonnet", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
		if cfg.FallbackProvider != ProviderOllama || cfg.FallbackModel != DefaultPrimaryModel {
			t.Fatalf("fallback should keep legacy defaults: %+v", cfg)
		}
	})

	t.Run("legacy fallback model preserves legacy role defaults", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_FALLBACK_MODEL", "legacy-deepseek")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.FallbackProvider != ProviderOllama || cfg.FallbackModel != "legacy-deepseek" {
			t.Fatalf("fallback = %s/%s, want ollama/legacy-deepseek", cfg.FallbackProvider, cfg.FallbackModel)
		}
		if cfg.PrimaryProvider != ProviderClaude || cfg.PrimaryModel != "sonnet" {
			t.Fatalf("primary should keep legacy defaults: %+v", cfg)
		}
	})

	t.Run("legacy secondary setting preserves legacy role defaults", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_CLAUDE_BIN", "legacy-claude")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.PrimaryProvider != ProviderClaude || cfg.PrimaryModel != "sonnet" ||
			cfg.FallbackProvider != ProviderOllama || cfg.FallbackModel != DefaultPrimaryModel {
			t.Fatalf("legacy bin settings should select legacy role defaults: %+v", cfg)
		}
	})

	t.Run("explicit legacy provider wins over legacy model inference", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_PRIMARY_PROVIDER", "ollama")
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-model")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.PrimaryProvider != ProviderOllama || cfg.PrimaryModel != "legacy-model" {
			t.Fatalf("primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
	})

	t.Run("canonical provider overrides legacy provider inference", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("DETENT_PRIMARY_PROVIDER", "ollama")
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-model")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.PrimaryProvider != ProviderOllama || cfg.PrimaryModel != "legacy-model" {
			t.Fatalf("primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
	})

	t.Run("canonical model overrides legacy model and inference", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("DETENT_PRIMARY_MODEL", "canonical-model")
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-model")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.PrimaryProvider != ProviderOllama || cfg.PrimaryModel != "canonical-model" {
			t.Fatalf("primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
	})

	t.Run("dotenv model overrides legacy model and inference", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, "DETENT_PRIMARY_MODEL=dotenv-model\n")
		t.Setenv("ORCHESTRATOR_PRIMARY_MODEL", "legacy-model")
		cfg := mustConfigForTest(t, dir, Overrides{})
		if cfg.PrimaryProvider != ProviderOllama || cfg.PrimaryModel != "dotenv-model" {
			t.Fatalf("primary = %s/%s", cfg.PrimaryProvider, cfg.PrimaryModel)
		}
	})

	t.Run("legacy fallback enabled is honored", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ORCHESTRATOR_FALLBACK_ENABLED", "false")
		cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
		if cfg.FallbackEnabled {
			t.Fatalf("legacy fallback disable was ignored")
		}
		if cfg.PrimaryProvider != ProviderClaude || cfg.PrimaryModel != "sonnet" ||
			cfg.FallbackProvider != ProviderOllama || cfg.FallbackModel != DefaultPrimaryModel {
			t.Fatalf("legacy fallback setting should select legacy role defaults: %+v", cfg)
		}
	})
}

func TestFallbackDisabledConfiguration(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("DETENT_FALLBACK_ENABLED", "false")
	cfg := mustConfigForTest(t, t.TempDir(), Overrides{})
	if cfg.FallbackEnabled {
		t.Fatalf("fallback should be disabled")
	}
	if cfg.FallbackProvider != ProviderClaude || cfg.FallbackModel != DefaultFallbackModel {
		t.Fatalf("disabled fallback binding should still validate: %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	clearProviderEnv(t)
	t.Setenv("DETENT_FALLBACK_ENABLED", "not-a-bool")
	if _, err := readConfigForTest(t, t.TempDir(), Overrides{}); err == nil || !strings.Contains(err.Error(), "DETENT_FALLBACK_ENABLED") {
		t.Fatalf("invalid boolean should fail with actionable error, got %v", err)
	}
}

func TestInvalidProviderNamesAndModels(t *testing.T) {
	cases := []struct {
		name      string
		envKey    string
		envValue  string
		overrides Overrides
		want      string
	}{
		{"invalid primary provider env", "DETENT_PRIMARY_PROVIDER", "bogus", Overrides{}, "primary"},
		{"invalid fallback provider env", "DETENT_FALLBACK_PROVIDER", "mock", Overrides{}, "fallback"},
		{"invalid legacy provider", "ORCHESTRATOR_PRIMARY_PROVIDER", "nope", Overrides{}, "primary"},
		{"invalid primary provider override", "", "", Overrides{PrimaryProvider: "bogus"}, "primary"},
		{"invalid fallback provider override", "", "", Overrides{FallbackProvider: "bogus"}, "fallback"},
		{"invalid model with space", "", "", Overrides{PrimaryModel: "bad model"}, "model"},
		{"model starting with dash", "", "", Overrides{FallbackModel: "-bad"}, "model"},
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

	t.Run("invalid provider in dotenv", func(t *testing.T) {
		clearProviderEnv(t)
		dir := t.TempDir()
		writeDotEnvFile(t, dir, "DETENT_PRIMARY_PROVIDER=unknown\n")
		if _, err := readConfigForTest(t, dir, Overrides{}); err == nil || !strings.Contains(err.Error(), "primary") {
			t.Fatalf("dotenv invalid provider error = %v", err)
		}
	})

	t.Run("invalid provider rejected before dispatch", func(t *testing.T) {
		clearProviderEnv(t)
		cfg := Config{
			Root: t.TempDir(), VarRoot: t.TempDir(),
			PrimaryProvider: "invalid", PrimaryModel: DefaultPrimaryModel,
			FallbackProvider: ProviderClaude, FallbackModel: DefaultFallbackModel,
			FallbackEnabled: true, ClaudeBin: "claude", OllamaBin: "ollama",
			Timeout: time.Second, MaxTurns: 2,
		}
		if _, err := prepareInvocation(cfg, invokeOptions{Profile: ProfilePrimary, WorkspaceDir: t.TempDir(), OutputFormat: "json"}); err == nil {
			t.Fatalf("prepareInvocation accepted invalid provider")
		}
		claude := &Claude{Config: cfg}
		if _, err := claude.RunTask(context.Background(), Request{
			TaskKey: "requirements", Skill: "requirements", Prompt: "x",
			WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
		}); err == nil {
			t.Fatalf("RunTask accepted invalid provider")
		}
	})
}

func TestDotEnvParsing(t *testing.T) {
	t.Chdir(t.TempDir())
	content := "# comment\n" +
		"\n" +
		"export DETENT_PRIMARY_PROVIDER=claude\n" +
		"DETENT_PRIMARY_MODEL=\"model-value\"\n" +
		"SINGLE='literal $(touch marker)'\n" +
		"DOUBLE=\"quoted # not a comment\"\n" +
		"UNQUOTED=value # trailing comment\n" +
		"EMPTY=\n"
	values, err := ParseDotEnv([]byte(content), "test.env")
	if err != nil {
		t.Fatalf("ParseDotEnv: %v", err)
	}
	if values["DETENT_PRIMARY_PROVIDER"] != "claude" || values["DETENT_PRIMARY_MODEL"] != "model-value" {
		t.Fatalf("unexpected parsed values: %v", values)
	}
	if values["SINGLE"] != "literal $(touch marker)" {
		t.Fatalf("single-quoted value = %q", values["SINGLE"])
	}
	if values["DOUBLE"] != "quoted # not a comment" || values["UNQUOTED"] != "value" || values["EMPTY"] != "" {
		t.Fatalf("unexpected parsing: %v", values)
	}
	if _, err := os.Stat("marker"); err == nil {
		t.Fatalf(".env parsing executed shell syntax")
	}

	invalid := []string{
		"NO_EQUALS",
		"=value",
		"BAD KEY=value",
		"X=\"unterminated",
		"X='unterminated",
		"X=\"bad\\q\"",
		"X=\"value\" trailing",
	}
	for _, body := range invalid {
		if _, err := ParseDotEnv([]byte(body), "bad.env"); err == nil {
			t.Fatalf("expected parse error for %q", body)
		}
	}

	missing, err := LoadDotEnv(filepath.Join(t.TempDir(), "missing.env"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing .env = %v, %v", missing, err)
	}
}

func TestDotEnvLoadedOnlyFromTrustedDirectory(t *testing.T) {
	clearProviderEnv(t)
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, ".env"), []byte("DETENT_PRIMARY_MODEL=target-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trusted := t.TempDir()
	writeDotEnvFile(t, trusted, "DETENT_PRIMARY_MODEL=trusted-model\n")

	cfg := mustConfigForTest(t, trusted, Overrides{})
	if cfg.PrimaryModel != "trusted-model" {
		t.Fatalf("expected trusted .env model, got %q", cfg.PrimaryModel)
	}

	cfg = mustConfigForTest(t, t.TempDir(), Overrides{})
	if cfg.PrimaryModel != DefaultPrimaryModel {
		t.Fatalf("empty trusted dir should use defaults, got %q", cfg.PrimaryModel)
	}

	t.Chdir(target)
	cfg = mustConfigForTest(t, "", Overrides{})
	if cfg.PrimaryModel != DefaultPrimaryModel {
		t.Fatalf("target repository .env must never be loaded, got %q", cfg.PrimaryModel)
	}

	t.Setenv("DETENT_CONFIG_DIR", trusted)
	if got := ResolveConfigDir(); got != trusted {
		t.Fatalf("ResolveConfigDir = %q, want trusted dir %q", got, trusted)
	}
}

func executableStub(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho stub\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func envMap(env []string) map[string]string {
	out := map[string]string{}
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func TestProviderSpecificCommandConstruction(t *testing.T) {
	clearProviderEnv(t)
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("USER", "detent-test-user")
	t.Setenv("OLLAMA_API_KEY", "ollama-secret-value-123456")
	t.Setenv("ANTHROPIC_API_KEY", "anthropic-secret-value-123456")
	t.Setenv("UNRELATED_SECRET", "unrelated-secret-value-123456")
	claudeBin := executableStub(t, "claude")
	ollamaBin := executableStub(t, "ollama")

	cfg := Config{
		LaunchPATH: filepath.Dir(executableStub(t, "claude")),
		Root:       t.TempDir(), VarRoot: t.TempDir(),
		PrimaryProvider: ProviderOllama, PrimaryModel: DefaultPrimaryModel,
		FallbackProvider: ProviderClaude, FallbackModel: DefaultFallbackModel,
		FallbackEnabled: true, ClaudeBin: claudeBin, OllamaBin: ollamaBin,
		Timeout: 2 * time.Second, MaxTurns: 7,
	}
	workRoot := t.TempDir()

	ollamaInv, err := prepareInvocation(cfg, invokeOptions{
		Profile: ProfilePrimary, WorkspaceDir: t.TempDir(), WorkRoot: workRoot,
		OutputFormat: "json", Schema: "{}",
	})
	if err != nil {
		t.Fatalf("prepare ollama primary: %v", err)
	}
	if ollamaInv.name != ollamaBin {
		t.Fatalf("ollama name = %q, want %q", ollamaInv.name, ollamaBin)
	}
	wantOllamaPrefix := []string{"launch", "claude", "--model", DefaultPrimaryModel, "--yes", "--", "-p"}
	for i, want := range wantOllamaPrefix {
		if i >= len(ollamaInv.args) || ollamaInv.args[i] != want {
			t.Fatalf("ollama args = %v, want prefix %v", ollamaInv.args, wantOllamaPrefix)
		}
	}
	for _, a := range ollamaInv.args[len(wantOllamaPrefix):] {
		if a == "--model" {
			t.Fatalf("ollama-hosted claude args repeated --model: %v", ollamaInv.args)
		}
	}
	env := envMap(ollamaInv.env)
	if env["HOME"] == realHome || env["HOME"] == "" {
		t.Fatalf("ollama provider did not isolate HOME: %q", env["HOME"])
	}
	if !strings.HasPrefix(env["HOME"], workRoot) {
		t.Fatalf("ollama temp HOME = %q, want under %q", env["HOME"], workRoot)
	}
	if env["CLAUDE_CONFIG_DIR"] != filepath.Join(env["HOME"], ".claude") {
		t.Fatalf("ollama CLAUDE_CONFIG_DIR = %q", env["CLAUDE_CONFIG_DIR"])
	}
	if env["TMPDIR"] != filepath.Join(env["HOME"], "tmp") {
		t.Fatalf("ollama TMPDIR = %q", env["TMPDIR"])
	}
	if env["OLLAMA_API_KEY"] != "ollama-secret-value-123456" {
		t.Fatalf("ollama provider missing OLLAMA_API_KEY: %v", env)
	}
	for _, forbidden := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "UNRELATED_SECRET"} {
		if _, ok := env[forbidden]; ok {
			t.Fatalf("ollama env exposed %s: %v", forbidden, env)
		}
	}
	tempHome := env["HOME"]
	ollamaInv.cleanup()
	if _, err := os.Stat(tempHome); !os.IsNotExist(err) {
		t.Fatalf("ollama temp HOME was not cleaned up: %v", err)
	}

	claudeInv, err := prepareInvocation(cfg, invokeOptions{
		Profile: ProfileFallback, WorkspaceDir: t.TempDir(), WorkRoot: workRoot,
		OutputFormat: "json", Schema: "{}",
	})
	if err != nil {
		t.Fatalf("prepare claude fallback: %v", err)
	}
	if claudeInv.name != claudeBin {
		t.Fatalf("claude name = %q, want %q", claudeInv.name, claudeBin)
	}
	if len(claudeInv.args) < 3 || strings.Join(claudeInv.args[:3], " ") != "--model sonnet -p" {
		t.Fatalf("claude args = %v", claudeInv.args)
	}
	claudeEnvMap := envMap(claudeInv.env)
	if claudeEnvMap["HOME"] != realHome {
		t.Fatalf("claude HOME = %q, want %q", claudeEnvMap["HOME"], realHome)
	}
	if _, ok := claudeEnvMap["CLAUDE_CONFIG_DIR"]; ok {
		t.Fatalf("claude env should not override CLAUDE_CONFIG_DIR: %v", claudeEnvMap)
	}
	for _, forbidden := range []string{"OLLAMA_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "UNRELATED_SECRET"} {
		if _, ok := claudeEnvMap[forbidden]; ok {
			t.Fatalf("claude env exposed %s: %v", forbidden, claudeEnvMap)
		}
	}

	// Swapped roles must keep identity-based arguments and isolation.
	swapped := cfg
	swapped.PrimaryProvider, swapped.PrimaryModel = ProviderClaude, DefaultFallbackModel
	swapped.FallbackProvider, swapped.FallbackModel = ProviderOllama, DefaultPrimaryModel
	swappedPrimary, err := prepareInvocation(swapped, invokeOptions{
		Profile: ProfilePrimary, WorkspaceDir: t.TempDir(), WorkRoot: workRoot,
		OutputFormat: "json", Schema: "{}",
	})
	if err != nil {
		t.Fatalf("prepare swapped primary: %v", err)
	}
	if swappedPrimary.name != claudeBin || len(swappedPrimary.args) < 3 || strings.Join(swappedPrimary.args[:3], " ") != "--model sonnet -p" {
		t.Fatalf("swapped primary = %q %v", swappedPrimary.name, swappedPrimary.args)
	}
	swappedPrimaryEnv := envMap(swappedPrimary.env)
	if swappedPrimaryEnv["HOME"] != realHome {
		t.Fatalf("swapped claude primary HOME = %q", swappedPrimaryEnv["HOME"])
	}
	if _, ok := swappedPrimaryEnv["OLLAMA_API_KEY"]; ok {
		t.Fatalf("swapped claude primary leaked OLLAMA_API_KEY")
	}
	swappedFallback, err := prepareInvocation(swapped, invokeOptions{
		Profile: ProfileFallback, WorkspaceDir: t.TempDir(), WorkRoot: workRoot,
		OutputFormat: "json", Schema: "{}",
	})
	if err != nil {
		t.Fatalf("prepare swapped fallback: %v", err)
	}
	defer swappedFallback.cleanup()
	if swappedFallback.name != ollamaBin {
		t.Fatalf("swapped fallback name = %q, want %q", swappedFallback.name, ollamaBin)
	}
	if len(swappedFallback.args) < 7 || strings.Join(swappedFallback.args[:6], " ") != "launch claude --model "+DefaultPrimaryModel+" --yes --" {
		t.Fatalf("swapped fallback args = %v", swappedFallback.args)
	}
	swappedFallbackEnv := envMap(swappedFallback.env)
	if swappedFallbackEnv["HOME"] == realHome || swappedFallbackEnv["OLLAMA_API_KEY"] != "ollama-secret-value-123456" {
		t.Fatalf("swapped ollama fallback env = %v", swappedFallbackEnv)
	}
	if _, ok := swappedFallbackEnv["ANTHROPIC_API_KEY"]; ok {
		t.Fatalf("swapped ollama fallback leaked ANTHROPIC_API_KEY")
	}
}

func TestRoleIndependentResponseAttribution(t *testing.T) {
	const envelope = `{"type":"result","is_error":false,"structured_output":{"status":"COMPLETED","summary":"done","artifacts":[],"findings":[],"open_questions":[],"tasks":[]},"permission_denials":[]}`
	claudeBin := makeFakeCLI(t, "cat >/dev/null\nprintf '%s\\n' '"+envelope+"'\n")
	ollamaBin := makeFakeCLI(t, "cat >/dev/null\nprintf '%s\\n' '"+envelope+"'\n")
	cfg := Config{
		LaunchPATH: filepath.Dir(executableStub(t, "claude")),
		Root:       t.TempDir(), VarRoot: t.TempDir(),
		PrimaryProvider: ProviderOllama, PrimaryModel: DefaultPrimaryModel,
		FallbackProvider: ProviderClaude, FallbackModel: DefaultFallbackModel,
		FallbackEnabled: true, ClaudeBin: claudeBin, OllamaBin: ollamaBin,
		Timeout: 5 * time.Second, MaxTurns: 5,
	}
	for _, tc := range []struct {
		name     string
		cfg      Config
		profile  string
		provider string
		model    string
	}{
		{"deepseek primary", cfg, ProfilePrimary, ProviderOllama, DefaultPrimaryModel},
		{"claude fallback", cfg, ProfileFallback, ProviderClaude, DefaultFallbackModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := (&Claude{Config: tc.cfg}).RunTask(context.Background(), Request{
				TaskKey: "requirements", Skill: "requirements", Prompt: "do it",
				WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
				Profile: tc.profile,
			})
			if err != nil {
				t.Fatalf("RunTask: %v", err)
			}
			if resp.Provider != tc.provider || resp.Model != tc.model || resp.Profile != tc.profile {
				t.Fatalf("attribution = provider %q model %q profile %q", resp.Provider, resp.Model, resp.Profile)
			}
		})
	}

	swapped := cfg
	swapped.PrimaryProvider, swapped.PrimaryModel = ProviderClaude, DefaultFallbackModel
	swapped.FallbackProvider, swapped.FallbackModel = ProviderOllama, DefaultPrimaryModel
	for _, tc := range []struct {
		name     string
		profile  string
		provider string
		model    string
	}{
		{"claude primary", ProfilePrimary, ProviderClaude, DefaultFallbackModel},
		{"deepseek fallback", ProfileFallback, ProviderOllama, DefaultPrimaryModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := (&Claude{Config: swapped}).RunTask(context.Background(), Request{
				TaskKey: "requirements", Skill: "requirements", Prompt: "do it",
				WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
				Profile: tc.profile,
			})
			if err != nil {
				t.Fatalf("RunTask: %v", err)
			}
			if resp.Provider != tc.provider || resp.Model != tc.model {
				t.Fatalf("attribution = provider %q model %q", resp.Provider, resp.Model)
			}
		})
	}
}

func TestPreflightKeyIncludesProviderIdentity(t *testing.T) {
	base := Config{
		PrimaryProvider: ProviderClaude, PrimaryModel: "same-model",
		FallbackProvider: ProviderClaude, FallbackModel: "same-model",
		ClaudeBin: "claude", OllamaBin: "ollama", MaxTurns: 5,
	}
	other := base
	other.PrimaryProvider = ProviderOllama
	if PreflightKey(base, ProfilePrimary, "v1", "sandbox") == PreflightKey(other, ProfilePrimary, "v1", "sandbox") {
		t.Fatalf("preflight key must include provider identity")
	}
	changedModel := base
	changedModel.PrimaryModel = "other-model"
	if PreflightKey(base, ProfilePrimary, "v1", "sandbox") == PreflightKey(changedModel, ProfilePrimary, "v1", "sandbox") {
		t.Fatalf("preflight key must include model")
	}
	swapped := Config{
		PrimaryProvider: ProviderOllama, PrimaryModel: "m1",
		FallbackProvider: ProviderClaude, FallbackModel: "m2",
	}
	roleSwapped := Config{
		PrimaryProvider: ProviderClaude, PrimaryModel: "m2",
		FallbackProvider: ProviderOllama, FallbackModel: "m1",
	}
	if PreflightKey(swapped, ProfilePrimary, "v1", "sandbox") == PreflightKey(roleSwapped, ProfilePrimary, "v1", "sandbox") {
		t.Fatalf("preflight key must reflect role binding")
	}
}

type recordingRunner struct {
	commands []workspace.Command
	result   workspace.Result
	err      error
}

func (r *recordingRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	r.commands = append(r.commands, cmd)
	return r.result, r.err
}

type redactingPreflightRunner struct {
	calls  int
	secret string
}

func (r *redactingPreflightRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	r.calls++
	if r.calls == 1 {
		return workspace.Result{ExitCode: 0, Stdout: "1.0 " + r.secret + "\n"}, nil
	}
	return workspace.Result{ExitCode: 1, Stderr: "failed with " + r.secret + "\n"}, nil
}

func TestTrustedConfigDirRejectsTargetAndStatePaths(t *testing.T) {
	t.Run("explicit config dir equal target repository", func(t *testing.T) {
		clearProviderEnv(t)
		root := t.TempDir()
		writeDotEnvFile(t, root, "DETENT_PRIMARY_MODEL=target-leak\n")
		if _, err := LoadConfig(LoadOptions{Root: root, VarRoot: filepath.Join(root, "var"), ConfigDir: root}); err == nil || !strings.Contains(err.Error(), "target repository") {
			t.Fatalf("expected target repository rejection, got %v", err)
		}
	})

	t.Run("explicit config dir inside target repository", func(t *testing.T) {
		clearProviderEnv(t)
		root := t.TempDir()
		sub := filepath.Join(root, ".detent")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(LoadOptions{Root: root, VarRoot: filepath.Join(root, "var"), ConfigDir: sub}); err == nil || !strings.Contains(err.Error(), "target repository") {
			t.Fatalf("expected target repository rejection, got %v", err)
		}
	})

	t.Run("explicit config dir inside workspace state tree", func(t *testing.T) {
		clearProviderEnv(t)
		root := t.TempDir()
		varRoot := filepath.Join(root, "var")
		if err := os.MkdirAll(varRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(LoadOptions{Root: root, VarRoot: varRoot, ConfigDir: varRoot}); err == nil || !strings.Contains(err.Error(), "workspace state") {
			t.Fatalf("expected workspace state rejection, got %v", err)
		}
	})

	t.Run("symlink into target repository", func(t *testing.T) {
		clearProviderEnv(t)
		root := t.TempDir()
		linkParent := t.TempDir()
		link := filepath.Join(linkParent, "config")
		if err := os.Symlink(root, link); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(LoadOptions{Root: root, VarRoot: filepath.Join(root, "var"), ConfigDir: link}); err == nil || !strings.Contains(err.Error(), "target repository") {
			t.Fatalf("expected symlinked target rejection, got %v", err)
		}
	})

	t.Run("relative environment config dir", func(t *testing.T) {
		clearProviderEnv(t)
		root := t.TempDir()
		t.Chdir(root)
		t.Setenv("DETENT_CONFIG_DIR", ".")
		if _, err := LoadConfig(LoadOptions{Root: root, VarRoot: filepath.Join(root, "var")}); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Fatalf("expected absolute path requirement, got %v", err)
		}
	})

	t.Run("relative explicit config dir", func(t *testing.T) {
		clearProviderEnv(t)
		root := t.TempDir()
		if _, err := LoadConfig(LoadOptions{Root: root, VarRoot: filepath.Join(root, "var"), ConfigDir: "."}); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Fatalf("expected absolute path requirement, got %v", err)
		}
	})

	t.Run("discovered Detent home may equal self-checkout root", func(t *testing.T) {
		clearProviderEnv(t)
		root := t.TempDir()
		writeDotEnvFile(t, root, "DETENT_PRIMARY_MODEL=self-checkout-model\n")
		t.Setenv("DETENT_HOME", root)
		cfg, err := LoadConfig(LoadOptions{Root: root, VarRoot: filepath.Join(root, "var")})
		if err != nil {
			t.Fatalf("self-checkout config rejected: %v", err)
		}
		if cfg.PrimaryModel != "self-checkout-model" {
			t.Fatalf("self-checkout .env not loaded: %q", cfg.PrimaryModel)
		}
	})

	t.Run("symlinked .env rejected", func(t *testing.T) {
		clearProviderEnv(t)
		target := t.TempDir()
		writeDotEnvFile(t, target, "DETENT_PRIMARY_MODEL=target-model\n")
		trusted := t.TempDir()
		if err := os.Symlink(filepath.Join(target, ".env"), filepath.Join(trusted, ".env")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(LoadOptions{Root: target, VarRoot: filepath.Join(target, "var"), ConfigDir: trusted}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink refusal, got %v", err)
		}
	})
}

func TestRelativeAndTargetProviderBinariesRejected(t *testing.T) {
	clearProviderEnv(t)
	root := t.TempDir()
	inside := filepath.Join(root, "claude")
	if err := os.WriteFile(inside, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := Config{
		Root: root, VarRoot: filepath.Join(root, "var"),
		PrimaryProvider: ProviderClaude, PrimaryModel: DefaultFallbackModel,
		FallbackProvider: ProviderClaude, FallbackModel: DefaultFallbackModel,
		FallbackEnabled: true, ClaudeBin: "claude", OllamaBin: "ollama",
		Timeout: time.Second, MaxTurns: 2,
	}
	t.Run("relative claude binary", func(t *testing.T) {
		cfg := base
		cfg.ClaudeBin = "./claude"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Fatalf("expected absolute binary path error, got %v", err)
		}
	})
	t.Run("relative ollama binary", func(t *testing.T) {
		cfg := base
		cfg.OllamaBin = "bin/ollama"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Fatalf("expected absolute binary path error, got %v", err)
		}
	})
	t.Run("absolute binary inside target repository", func(t *testing.T) {
		cfg := base
		cfg.ClaudeBin = inside
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "target repository") {
			t.Fatalf("expected target binary rejection, got %v", err)
		}
	})
}

func TestOllamaVersionUsesIsolatedEnvironment(t *testing.T) {
	clearProviderEnv(t)
	secret := "ollama-secret-value-123456"
	t.Setenv("OLLAMA_API_KEY", secret)
	t.Setenv("ANTHROPIC_API_KEY", "anthropic-secret-value-123456")
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	ollamaBin := executableStub(t, "ollama")
	runner := &recordingRunner{result: workspace.Result{ExitCode: 0, Stdout: "ollama version 0.9.0\n"}}
	cfg := Config{
		LaunchPATH: filepath.Dir(executableStub(t, "claude")),
		Root:       t.TempDir(), VarRoot: t.TempDir(),
		PrimaryProvider: ProviderOllama, PrimaryModel: DefaultPrimaryModel,
		FallbackProvider: ProviderClaude, FallbackModel: DefaultFallbackModel,
		FallbackEnabled: true, ClaudeBin: executableStub(t, "claude"), OllamaBin: ollamaBin,
		Timeout: time.Second, MaxTurns: 2,
	}
	version, err := ProviderVersion(context.Background(), runner, cfg, ProfilePrimary)
	if err != nil {
		t.Fatalf("ProviderVersion: %v", err)
	}
	if version != "ollama version 0.9.0; Claude Code ollama version 0.9.0" {
		t.Fatalf("version = %q", version)
	}
	if len(runner.commands) != 2 {
		t.Fatalf("commands = %d, want 2", len(runner.commands))
	}
	// Claude Code is read in the same isolated environment as Ollama.
	if got := runner.commands[1]; got.Name != filepath.Join(cfg.LaunchPATH, "claude") || got.Dir != runner.commands[0].Dir || !slices.Equal(got.Env, runner.commands[0].Env) {
		t.Fatalf("unexpected Claude Code version command: %+v", got)
	}
	cmd := runner.commands[0]
	if cmd.Name != ollamaBin || len(cmd.Args) != 1 || cmd.Args[0] != "--version" {
		t.Fatalf("unexpected version command: %+v", cmd)
	}
	env := envMap(cmd.Env)
	home := env["HOME"]
	if home == "" || home == realHome {
		t.Fatalf("ollama version probe did not isolate HOME: %q", home)
	}
	if cmd.Dir != home {
		t.Fatalf("ollama version probe Dir = %q, want isolated HOME %q", cmd.Dir, home)
	}
	if env["CLAUDE_CONFIG_DIR"] != filepath.Join(home, ".claude") || env["TMPDIR"] != filepath.Join(home, "tmp") {
		t.Fatalf("ollama version probe env not isolated: %v", env)
	}
	if env["OLLAMA_API_KEY"] != secret {
		t.Fatalf("ollama version probe missing OLLAMA_API_KEY")
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Fatalf("ollama version probe exposed ANTHROPIC_API_KEY")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("ollama version temp HOME was not cleaned up: %v", err)
	}
}

func TestPreflightVersionAndRecordsRedactSecrets(t *testing.T) {
	clearProviderEnv(t)
	secret := "ollama-secret-value-123456"
	t.Setenv("OLLAMA_API_KEY", secret)
	printBin := makeFakeCLI(t, "printf '2.1.999 "+secret+"\\n'\n")
	cfg := testConfig(t, printBin)
	cfg.OllamaBin = executableStub(t, "ollama")
	version, err := ClaudeVersion(context.Background(), workspace.ExecRunner{}, cfg)
	if err != nil {
		t.Fatalf("ClaudeVersion: %v", err)
	}
	if strings.Contains(version, secret) || !strings.Contains(version, "[REDACTED]") {
		t.Fatalf("ClaudeVersion output was not redacted: %q", version)
	}

	failBin := makeFakeCLI(t, "echo 'version failed "+secret+"' >&2; exit 1\n")
	cfg.ClaudeBin = failBin
	if _, err := ClaudeVersion(context.Background(), workspace.ExecRunner{}, cfg); err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("ClaudeVersion error was not redacted: %v", err)
	}

	recordCfg := cfg
	recordCfg.PrimaryProvider, recordCfg.PrimaryModel = ProviderClaude, DefaultFallbackModel
	recordCfg.FallbackProvider, recordCfg.FallbackModel = ProviderClaude, DefaultFallbackModel
	recordCfg.FallbackEnabled = false
	recordCfg.VarRoot = t.TempDir()
	runner := &redactingPreflightRunner{secret: secret}
	file, err := RunPreflight(context.Background(), runner, recordCfg)
	if err == nil {
		t.Fatalf("expected failed preflight")
	}
	data, rerr := os.ReadFile(PreflightPath(recordCfg.VarRoot))
	if rerr != nil {
		t.Fatalf("read preflight records: %v", rerr)
	}
	if strings.Contains(string(data), secret) {
		t.Fatalf("preflight records leaked secret: %s", data)
	}
	if !strings.Contains(string(data), "[REDACTED]") {
		t.Fatalf("preflight records missing redaction marker: %s", data)
	}
	for _, rec := range file.Records {
		if strings.Contains(rec.ClaudeVersion, secret) {
			t.Fatalf("record version leaked secret: %+v", rec)
		}
		for _, check := range rec.Checks {
			if strings.Contains(check.Detail, secret) {
				t.Fatalf("record check leaked secret: %+v", check)
			}
		}
	}
}
