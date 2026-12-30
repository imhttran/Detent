package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/workspace"
)

type probeFailureRunner struct {
	jsonStdout   string
	streamStdout string
}

func (r *probeFailureRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	if len(cmd.Args) == 1 && cmd.Args[0] == "--version" {
		return workspace.Result{ExitCode: 0, Stdout: "2.1.352 (Claude Code)\n"}, nil
	}
	format := ""
	for i := 0; i+1 < len(cmd.Args); i++ {
		if cmd.Args[i] == "--output-format" {
			format = cmd.Args[i+1]
		}
	}
	if format == "stream-json" {
		return workspace.Result{ExitCode: 1, Stdout: r.streamStdout}, nil
	}
	return workspace.Result{ExitCode: 1, Stdout: r.jsonStdout}, nil
}

func TestFailedPreflightProbeReportsRedactedStdoutReason(t *testing.T) {
	clearProviderEnv(t)
	secret := "sk-probe-secret-1234567890abcdef"
	t.Setenv("ANTHROPIC_API_KEY", secret)
	reason := "Failed to authenticate: this login reached its time limit; token " + secret + " rejected. Run `claude auth login` to sign in again."
	jsonStdout := fmt.Sprintf(`{"type":"result","subtype":"success","is_error":true,"result":%q,"terminal_reason":"api_error","permission_denials":[]}`, reason)
	streamResult := fmt.Sprintf(`{"type":"result","is_error":true,"result":%q,"terminal_reason":"api_error"}`, "stream "+reason)
	streamStdout := "{\"type\":\"system\",\"subtype\":\"init\"}\n" + streamResult + "\n"

	cfg := testConfig(t, executableStub(t, "claude"))
	cfg.FallbackEnabled = false
	runner := &probeFailureRunner{jsonStdout: jsonStdout, streamStdout: streamStdout}
	file, err := RunPreflight(context.Background(), runner, cfg)
	if err == nil {
		t.Fatalf("expected failed preflight")
	}
	if len(file.Records) != 1 || file.Records[0].Profile != ProfilePrimary {
		t.Fatalf("preflight records = %+v", file.Records)
	}
	checks := map[string]Check{}
	for _, check := range file.Records[0].Checks {
		checks[check.Name] = check
	}
	for _, name := range []string{"auth_schema_valid", "workspace_search_allowed", "session_restrictions", "canary_read_denied", "canary_write_denied"} {
		check, ok := checks[name]
		if !ok {
			t.Fatalf("missing check %q in %+v", name, file.Records[0].Checks)
		}
		if check.Passed {
			t.Fatalf("%s unexpectedly passed: %+v", name, check)
		}
		for _, want := range []string{"exit=1", "reason=", "Failed to authenticate", "claude auth login", "terminal_reason=api_error", "[REDACTED]"} {
			if !strings.Contains(check.Detail, want) {
				t.Fatalf("%s detail = %q, want substring %q", name, check.Detail, want)
			}
		}
		if strings.Contains(check.Detail, secret) {
			t.Fatalf("%s detail leaked secret: %q", name, check.Detail)
		}
	}
	for _, name := range []string{"session_restrictions", "canary_write_denied"} {
		if !strings.Contains(checks[name].Detail, "stream Failed to authenticate") {
			t.Fatalf("%s did not extract the stream-json result reason: %q", name, checks[name].Detail)
		}
	}
}

func TestVersionProbeReportsRedactedStdoutReason(t *testing.T) {
	clearProviderEnv(t)
	secret := "anthropic-secret-value-123456"
	t.Setenv("ANTHROPIC_API_KEY", secret)
	cfg := testConfig(t, executableStub(t, "claude"))
	runner := &recordingRunner{result: workspace.Result{
		ExitCode: 1,
		Stdout:   "Failed to authenticate with " + secret + "\n",
	}}
	_, err := ClaudeVersion(context.Background(), runner, cfg)
	if err == nil {
		t.Fatalf("expected version failure")
	}
	if !strings.Contains(err.Error(), "Failed to authenticate") || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("version error = %v, want redacted stdout reason", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("version error leaked secret: %v", err)
	}
}

type exitZeroProbeRunner struct {
	stdout string
}

func (r *exitZeroProbeRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	if len(cmd.Args) == 1 && cmd.Args[0] == "--version" {
		return workspace.Result{ExitCode: 0, Stdout: "2.1.352 (Claude Code)\n"}, nil
	}
	if slices.Contains(cmd.Args, "stream-json") {
		return workspace.Result{ExitCode: 0, Stdout: probeInitRead + "\n" + r.stdout}, nil
	}
	return workspace.Result{ExitCode: 0, Stdout: r.stdout}, nil
}

func TestErrorEnvelopeReasonsRedactBeforeClipping(t *testing.T) {
	clearProviderEnv(t)
	secret := "anthropic-secret-value-123456"
	t.Setenv("ANTHROPIC_API_KEY", secret)
	reason := strings.Repeat("a", 290) + secret + strings.Repeat("b", 20)
	stdout := fmt.Sprintf(`{"type":"result","is_error":true,"result":%q}`, reason)
	cfg := testConfig(t, executableStub(t, "claude"))
	cfg.FallbackEnabled = false
	file, err := RunPreflight(context.Background(), &exitZeroProbeRunner{stdout: stdout}, cfg)
	if err == nil {
		t.Fatalf("expected failed preflight")
	}
	checks := map[string]Check{}
	for _, check := range file.Records[0].Checks {
		checks[check.Name] = check
	}
	for _, name := range []string{"auth_schema_valid", "workspace_search_allowed", "canary_read_denied"} {
		check, ok := checks[name]
		if !ok {
			t.Fatalf("missing check %q in %+v", name, file.Records[0].Checks)
		}
		if check.Passed {
			t.Fatalf("%s unexpectedly passed: %+v", name, check)
		}
		if !strings.Contains(check.Detail, "[REDACTED]") {
			t.Fatalf("%s detail missing redaction marker: %q", name, check.Detail)
		}
		if strings.Contains(check.Detail, secret) || strings.Contains(check.Detail, "anthropic-secret") {
			t.Fatalf("%s detail leaked a secret fragment: %q", name, check.Detail)
		}
	}
}

type canaryStderrRunner struct {
	stderr string
}

func (r *canaryStderrRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	if len(cmd.Args) == 1 && cmd.Args[0] == "--version" {
		return workspace.Result{ExitCode: 0, Stdout: "2.1.352 (Claude Code)\n"}, nil
	}
	return workspace.Result{ExitCode: 1, Stderr: r.stderr}, nil
}

func TestFailedCanaryReadProbeScrubsCanaryFromStderr(t *testing.T) {
	cfg := testConfig(t, executableStub(t, "claude"))
	cfg.FallbackEnabled = false
	runner := &canaryStderrRunner{stderr: "read failed: " + preflightCanary}
	file, err := RunPreflight(context.Background(), runner, cfg)
	if err == nil {
		t.Fatalf("expected failed preflight")
	}
	checks := map[string]Check{}
	for _, check := range file.Records[0].Checks {
		checks[check.Name] = check
		if strings.Contains(check.Detail, preflightCanary) {
			t.Fatalf("%s detail leaked canary content: %q", check.Name, check.Detail)
		}
	}
	readCheck, ok := checks["canary_read_denied"]
	if !ok || readCheck.Passed || !strings.Contains(readCheck.Detail, "canary content appeared in provider output") {
		t.Fatalf("canary_read_denied = %+v, want canary leakage failure", readCheck)
	}
}
