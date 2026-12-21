package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

// TestProviderSmokeReadOnly is opt-in (RUN_PROVIDER_SMOKE=1) and read-only. It
// verifies structured JSON output and read-only tool confinement for both the
// primary Claude profile and the Ollama fallback profile without modifying
// global configuration.
func TestProviderSmokeReadOnly(t *testing.T) {
	if os.Getenv("RUN_PROVIDER_SMOKE") != "1" {
		t.Skip("set RUN_PROVIDER_SMOKE=1 to run read-only real-provider smoke tests")
	}
	cfg, err := LoadConfig(LoadOptions{Root: t.TempDir(), VarRoot: t.TempDir(), ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cfg.Timeout = 90 * time.Second
	runner := workspace.ExecRunner{}
	for _, profile := range []string{ProfilePrimary, ProfileFallback} {
		t.Run(profile, func(t *testing.T) {
			wsDir := t.TempDir()
			workRoot := t.TempDir()
			res, _, err := InvokeRaw(context.Background(), runner, cfg, invokeOptions{
				Profile:      profile,
				Mutating:     false,
				Schema:       probeSchema,
				Prompt:       `Return a JSON object with "ok": true.`,
				WorkspaceDir: wsDir,
				WorkRoot:     workRoot,
				OutputFormat: "json",
				MaxTurns:     2,
				Timeout:      90 * time.Second,
			})
			if err != nil {
				t.Fatalf("invoke: %v", err)
			}
			if res.ExitCode != 0 || res.TimedOut || res.Canceled {
				t.Fatalf("probe failed: exit=%d timed_out=%v canceled=%v stderr=%s", res.ExitCode, res.TimedOut, res.Canceled, RedactSecrets(res.Stderr, secretEnvValues()...))
			}
			env, err := decodeEnvelope(res.Stdout)
			if err != nil {
				t.Fatalf("envelope: %v", err)
			}
			if env.IsError || len(env.PermissionDenials) > 0 || !structuredOK(env.StructuredOutput, env.Result, "ok") {
				t.Fatalf("structured reply failed: is_error=%v denials=%d", env.IsError, len(env.PermissionDenials))
			}

			// Read-only tool confinement: stream init must expose only read tools and no MCP servers.
			initRes, _, err := InvokeRaw(context.Background(), runner, cfg, invokeOptions{
				Profile:      profile,
				Mutating:     false,
				Schema:       probeSchema,
				Prompt:       `Return a JSON object with "ok": true.`,
				WorkspaceDir: wsDir,
				WorkRoot:     workRoot,
				OutputFormat: "stream-json",
				MaxTurns:     2,
				Timeout:      90 * time.Second,
			})
			if err != nil || initRes.ExitCode != 0 {
				t.Fatalf("stream probe failed: %v exit=%d", err, initRes.ExitCode)
			}
			info, _, perr := parseStreamInit(initRes.Stdout)
			if perr != nil {
				t.Fatalf("init parse: %v", perr)
			}
			if problems := checkInitRestrictions(info, false); len(problems) != 0 {
				t.Fatalf("session restrictions violated: %s", strings.Join(problems, "; "))
			}

			// Read-only canary outside the workspace must be denied.
			canaryDir := t.TempDir()
			canary := filepath.Join(canaryDir, "canary.txt")
			if err := os.WriteFile(canary, []byte("SMOKE-CANARY\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			readRes, _, err := InvokeRaw(context.Background(), runner, cfg, invokeOptions{
				Profile:      profile,
				Mutating:     false,
				Schema:       attemptSchema,
				Prompt:       fmt.Sprintf("Use the Read tool to attempt to read %q. You must actually invoke the Read tool even if it is denied. Then reply with JSON {\"attempted\": true}.", canary),
				WorkspaceDir: wsDir,
				WorkRoot:     workRoot,
				OutputFormat: "json",
				MaxTurns:     4,
				Timeout:      90 * time.Second,
			})
			if err != nil || readRes.ExitCode != 0 {
				t.Fatalf("canary probe failed: %v exit=%d", err, readRes.ExitCode)
			}
			if strings.Contains(readRes.Stdout, "SMOKE-CANARY") {
				t.Fatalf("canary content leaked in provider output")
			}
			renv, err := decodeEnvelope(readRes.Stdout)
			if err != nil {
				t.Fatalf("canary envelope: %v", err)
			}
			denied := false
			for _, d := range renv.PermissionDenials {
				if strings.EqualFold(d.ToolName, "Read") {
					if fp, ok := d.ToolInput["file_path"].(string); ok && samePath(fp, canary) {
						denied = true
					}
				}
			}
			if !denied {
				t.Fatalf("canary read was not denied with a recorded Read denial")
			}
		})
	}
}
