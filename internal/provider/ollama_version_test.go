package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/workspace"
)

// An Ollama record is current only while both the Ollama CLI and the Claude
// Code it launches are unchanged (D32).
func TestOllamaPreflightTracksClaudeCodeVersion(t *testing.T) {
	clearProviderEnv(t)
	ctx := context.Background()
	runner := workspace.ExecRunner{}
	launch := t.TempDir()
	install := func(path, output string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho '"+output+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	claude := filepath.Join(launch, "claude")
	ollama := filepath.Join(t.TempDir(), "ollama")
	install(claude, "2.0.0 (Claude Code)")
	install(ollama, "ollama version 1.0")

	cfg := testConfig(t, makeFakeCLI(t, `echo 'native (Claude Code)'`))
	cfg.OllamaBin, cfg.LaunchPATH = ollama, launch
	cfg.PrimaryProvider, cfg.PrimaryModel = ProviderOllama, "p:cloud"
	cfg.FallbackProvider, cfg.FallbackModel = ProviderOllama, "f:cloud"
	cfg.ReviewerProvider, cfg.ReviewerModel = ProviderOllama, "r:cloud"
	cfg.Profiles = map[string]RoleBinding{"routed": {Provider: ProviderOllama, Model: "o:cloud"}}
	cfg.SkillOverrides = map[string]RouteOverride{"testing": {Primary: "routed"}}
	profiles := []string{ProfilePrimary, ProfileFallback, ProfileReviewer, "routed"}
	digest := workspace.SandboxProfileDigest()
	key := func(profile string) string {
		t.Helper()
		version, err := ProviderVersion(ctx, runner, cfg, profile)
		if err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		if !strings.Contains(version, "ollama version") || !strings.Contains(version, "(Claude Code)") {
			t.Fatalf("%s version %q does not show both", profile, version)
		}
		return PreflightKey(cfg, profile, version, digest)
	}
	before := map[string]string{}
	for _, profile := range profiles {
		before[profile] = key(profile)
		if err := SavePreflight(cfg.VarRoot, Record{Profile: profile, Key: before[profile], Passed: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RequirePreflight(ctx, runner, cfg); err != nil {
		t.Fatalf("current records rejected: %v", err)
	}
	for name, change := range map[string]func(){
		"claude": func() { install(claude, "2.0.1 (Claude Code)") },
		"ollama": func() { install(ollama, "ollama version 1.1") },
	} {
		install(claude, "2.0.0 (Claude Code)")
		install(ollama, "ollama version 1.0")
		change()
		for _, profile := range profiles {
			if key(profile) == before[profile] {
				t.Fatalf("%s change left the %s record current", name, profile)
			}
		}
		if _, err := RequirePreflight(ctx, runner, cfg); err == nil {
			t.Fatalf("%s change did not make the records stale", name)
		}
	}
}

func TestOllamaWithoutUsableClaudeCodeFailsClosed(t *testing.T) {
	clearProviderEnv(t)
	for name, body := range map[string]string{"missing": "", "failing": "#!/bin/sh\nexit 1\n", "silent": "#!/bin/sh\n"} {
		t.Run(name, func(t *testing.T) {
			launch := t.TempDir()
			if body != "" {
				if err := os.WriteFile(filepath.Join(launch, "claude"), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cfg := testConfig(t, makeFakeCLI(t, `echo 'native (Claude Code)'`))
			cfg.OllamaBin = makeFakeCLI(t, `echo 'ollama version 1.0'`)
			cfg.LaunchPATH = launch
			cfg.PrimaryProvider, cfg.PrimaryModel = ProviderOllama, "p:cloud"
			_, err := RequirePreflight(context.Background(), workspace.ExecRunner{}, cfg)
			if err == nil || !strings.Contains(err.Error(), "claude") && !strings.Contains(err.Error(), "Claude Code") {
				t.Fatalf("err = %v", err)
			}
			if _, err := RunPreflight(context.Background(), workspace.ExecRunner{}, cfg); err == nil {
				t.Fatal("preflight passed without a Claude Code version")
			}
			// A missing binary also refuses the launch itself: ollama would
			// otherwise install one.
			runner := &recordingRunner{}
			if body == "" {
				_, _, err = InvokeRaw(context.Background(), runner, cfg, invokeOptions{Profile: ProfilePrimary, WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir()})
				if err == nil || !strings.Contains(err.Error(), "refusing to launch") || len(runner.commands) != 0 {
					t.Fatalf("launch err=%v commands=%v", err, runner.commands)
				}
			}
		})
	}
}

func TestNativeClaudeVersionDoesNotNeedOllama(t *testing.T) {
	cfg := testConfig(t, makeFakeCLI(t, `echo 'native (Claude Code)'`))
	cfg.OllamaBin, cfg.LaunchPATH = "/nonexistent/ollama", t.TempDir()
	cfg.PrimaryProvider, cfg.PrimaryModel = ProviderClaude, "sonnet"
	version, err := ProviderVersion(context.Background(), workspace.ExecRunner{}, cfg, ProfilePrimary)
	if err != nil || version != "native (Claude Code)" {
		t.Fatalf("version=%q err=%v", version, err)
	}
}
