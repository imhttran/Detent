package provider

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func snapshotDiscoveryTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		out[rel] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertProjectOnlyDiscovery(t *testing.T, args []string) {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--setting-sources" && args[i+1] == "project" {
			return
		}
	}
	t.Fatalf("provider args %v do not restrict discovery to project settings", args)
}

func TestClaudeAndOllamaDiscoveryDoNotModifyGlobalConfig(t *testing.T) {
	clearProviderEnv(t)
	globalHome := t.TempDir()
	for _, rel := range []string{
		".claude/settings.json",
		".ollama/config.json",
		".claude/skills/implementation/SKILL.md",
	} {
		full := filepath.Join(globalHome, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("GLOBAL-DISCOVERY-SENTINEL "+rel+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", globalHome)
	before := snapshotDiscoveryTree(t, globalHome)

	stub := executableStub(t, "claude")
	cfg := Config{
		Root:             t.TempDir(),
		VarRoot:          t.TempDir(),
		PrimaryProvider:  ProviderClaude,
		PrimaryModel:     "sonnet",
		FallbackProvider: ProviderOllama,
		FallbackModel:    "deepseek",
		FallbackEnabled:  false,
		ClaudeBin:        stub,
		OllamaBin:        stub,
		LaunchPATH:       filepath.Dir(stub),
		Timeout:          time.Second,
		MaxTurns:         3,
	}
	workRoot := t.TempDir()
	cases := []struct {
		name             string
		profile          string
		provider         string
		isolatedFromHome bool
	}{
		{name: "claude", profile: ProfilePrimary, provider: ProviderClaude, isolatedFromHome: false},
		{name: "ollama-backed-claude", profile: ProfileFallback, provider: ProviderOllama, isolatedFromHome: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv, err := prepareInvocation(cfg, invokeOptions{
				Profile:      tc.profile,
				Mutating:     false,
				Schema:       "{}",
				Prompt:       "discovery probe",
				WorkspaceDir: t.TempDir(),
				WorkRoot:     workRoot,
			})
			if err != nil {
				t.Fatalf("prepareInvocation: %v", err)
			}
			defer inv.cleanup()
			assertProjectOnlyDiscovery(t, inv.args)
			env := envMap(inv.env)
			if tc.isolatedFromHome {
				if env["HOME"] == globalHome || !strings.HasPrefix(env["HOME"], workRoot) {
					t.Fatalf("Ollama HOME = %q, want isolated temporary home under %q", env["HOME"], workRoot)
				}
				if env["CLAUDE_CONFIG_DIR"] != filepath.Join(env["HOME"], ".claude") {
					t.Fatalf("Ollama CLAUDE_CONFIG_DIR = %q, want isolated config", env["CLAUDE_CONFIG_DIR"])
				}
			} else {
				if env["HOME"] != globalHome {
					t.Fatalf("native Claude HOME = %q, want %q for existing login", env["HOME"], globalHome)
				}
				if _, ok := env["CLAUDE_CONFIG_DIR"]; ok {
					t.Fatalf("native Claude must not override CLAUDE_CONFIG_DIR: %v", inv.env)
				}
			}
			if tc.provider == ProviderOllama {
				if len(inv.args) < 2 || inv.args[0] != "launch" || inv.args[1] != "claude" {
					t.Fatalf("Ollama invocation args = %v, want ollama launch claude prefix", inv.args)
				}
			}
		})
	}
	if after := snapshotDiscoveryTree(t, globalHome); !reflect.DeepEqual(before, after) {
		t.Fatalf("global Claude/Ollama configuration changed during provider discovery setup")
	}
}
