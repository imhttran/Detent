package github

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clearGithubTokenEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"DETENT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "DETENT_CONFIG_DIR", "DETENT_HOME"} {
		t.Setenv(key, "")
	}
}

func TestResolveTokenPrecedence(t *testing.T) {
	clearGithubTokenEnv(t)
	root := t.TempDir()
	varRoot := filepath.Join(root, "var")
	configDir := t.TempDir()
	t.Setenv("DETENT_HOME", t.TempDir())
	t.Setenv("DETENT_CONFIG_DIR", configDir)
	envPath := filepath.Join(configDir, ".env")
	if err := os.WriteFile(envPath, []byte("DETENT_GITHUB_TOKEN=dotenv-token-123456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN", "gh-token-123456")
	t.Setenv("GITHUB_TOKEN", "github-token-123456")

	cfg, err := ResolveToken(root, varRoot)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if cfg.Token != "dotenv-token-123456" || !strings.Contains(cfg.Source, ".env") {
		t.Fatalf("expected trusted .env token, got source=%q", cfg.Source)
	}

	t.Setenv("DETENT_GITHUB_TOKEN", "process-token-123456")
	cfg, err = ResolveToken(root, varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "process-token-123456" || !strings.Contains(cfg.Source, "DETENT_GITHUB_TOKEN") {
		t.Fatalf("expected process env token, got source=%q", cfg.Source)
	}

	t.Setenv("DETENT_GITHUB_TOKEN", "")
	if err := os.Remove(envPath); err != nil {
		t.Fatal(err)
	}
	cfg, err = ResolveToken(root, varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "gh-token-123456" || cfg.Source != "GH_TOKEN environment variable" {
		t.Fatalf("expected GH_TOKEN fallback, got source=%q", cfg.Source)
	}

	t.Setenv("GH_TOKEN", "")
	cfg, err = ResolveToken(root, varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "github-token-123456" || cfg.Source != "GITHUB_TOKEN environment variable" {
		t.Fatalf("expected GITHUB_TOKEN fallback, got source=%q", cfg.Source)
	}

	t.Setenv("GITHUB_TOKEN", "")
	_, err = ResolveToken(root, varRoot)
	if err == nil || !strings.Contains(err.Error(), "DETENT_GITHUB_TOKEN") {
		t.Fatalf("missing token error = %v", err)
	}
	for _, secret := range []string{"dotenv-token-123456", "process-token-123456", "gh-token-123456", "github-token-123456"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("missing token error leaked secret: %v", err)
		}
	}
}

func TestResolveTokenRejectsTargetConfigDirAndInvalidTokens(t *testing.T) {
	clearGithubTokenEnv(t)
	root := t.TempDir()
	t.Setenv("DETENT_HOME", t.TempDir())
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, ".env"), []byte("DETENT_GITHUB_TOKEN=target-token-123456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_CONFIG_DIR", configDir)
	_, err := ResolveToken(root, filepath.Join(root, "var"))
	if err == nil || !strings.Contains(err.Error(), "target repository") {
		t.Fatalf("expected target config dir rejection, got %v", err)
	}
	if strings.Contains(err.Error(), "target-token-123456") {
		t.Fatalf("error leaked token: %v", err)
	}

	goodDir := t.TempDir()
	t.Setenv("DETENT_CONFIG_DIR", goodDir)
	if err := os.WriteFile(filepath.Join(goodDir, ".env"), []byte("DETENT_GITHUB_TOKEN=' spaced-token-123456 '\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = ResolveToken(root, filepath.Join(root, "var"))
	if err == nil || !strings.Contains(err.Error(), "whitespace") {
		t.Fatalf("expected whitespace token rejection, got %v", err)
	}
	if strings.Contains(err.Error(), "spaced-token-123456") {
		t.Fatalf("error leaked token: %v", err)
	}
}
