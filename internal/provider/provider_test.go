package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

func makeFakeCLI(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	script := "#!/bin/sh\n" + body
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func testConfig(t *testing.T, bin string) Config {
	t.Helper()
	return Config{
		Root:             t.TempDir(),
		VarRoot:          t.TempDir(),
		PrimaryProvider:  ProviderClaude,
		PrimaryModel:     "sonnet",
		FallbackProvider: ProviderOllama,
		FallbackModel:    "deepseek-v4.1-flash:1214-cloud",
		FallbackEnabled:  true,
		ClaudeBin:        bin,
		OllamaBin:        "ollama",
		LaunchPATH:       filepath.Dir(executableStub(t, "claude")),
		Timeout:          5 * time.Second,
		MaxTurns:         10,
	}
}

const successEnvelope = `{"type":"result","is_error":false,"structured_output":{"status":"COMPLETED","summary":"done","artifacts":[{"name":"req.md","content":"ok"}],"findings":[],"open_questions":[],"tasks":[]},"modelUsage":{"claude-sonnet-test":{}},"permission_denials":[]}`

func TestClaudeSuccessAndRawOutput(t *testing.T) {
	secret := "ollama-secret-value-abcdef123456"
	t.Setenv("OLLAMA_API_KEY", secret)
	bin := makeFakeCLI(t, `cat >/dev/null
printf '%s\n' '`+successEnvelope+`'
printf 'warning: `+secret+` sk-abcdefghijklmnopqrstuvwx\n' >&2
`)
	cfg := testConfig(t, bin)
	workspaceDir := t.TempDir()
	outputDir := t.TempDir()
	c := &Claude{Config: cfg}
	resp, err := c.RunTask(context.Background(), Request{
		TaskKey:      "requirements",
		Skill:        "requirements",
		Prompt:       "do it",
		WorkspaceDir: workspaceDir,
		WorkRoot:     t.TempDir(),
		OutputDir:    outputDir,
		Attempt:      1,
		Revision:     1,
	})
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if resp.Result.Status != "COMPLETED" || resp.Result.Summary != "done" {
		t.Fatalf("unexpected result: %+v", resp.Result)
	}
	if resp.Model != "claude-sonnet-test" || resp.Provider != ProviderClaude || resp.Profile != ProfilePrimary {
		t.Fatalf("unexpected metadata: %+v", resp)
	}
	if strings.Contains(resp.RawStderr, secret) {
		t.Fatalf("secret leaked in RawStderr: %q", resp.RawStderr)
	}
	if resp.StdoutPath == "" || resp.StderrPath == "" {
		t.Fatalf("raw output paths missing")
	}
	stderrData, err := os.ReadFile(resp.StderrPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stderrData), secret) || !strings.Contains(string(stderrData), "[REDACTED]") {
		t.Fatalf("stored stderr not redacted: %q", stderrData)
	}
	stdoutData, _ := os.ReadFile(resp.StdoutPath)
	if !strings.Contains(string(stdoutData), "structured_output") {
		t.Fatalf("stored stdout missing content")
	}
	// Fallback invocation path uses the ollama binary prefix and temp HOME.
	ollama := makeFakeCLI(t, `cat >/dev/null
printf '%s\n' '`+successEnvelope+`'
`)
	cfg.OllamaBin = ollama
	c = &Claude{Config: cfg}
	resp, err = c.RunTask(context.Background(), Request{
		TaskKey:      "requirements",
		Skill:        "requirements",
		Prompt:       "do it",
		WorkspaceDir: workspaceDir,
		WorkRoot:     t.TempDir(),
		Attempt:      1,
		Revision:     1,
		Profile:      ProfileFallback,
	})
	if err != nil {
		t.Fatalf("fallback RunTask: %v", err)
	}
	if resp.Profile != ProfileFallback || resp.Model == "" {
		t.Fatalf("unexpected fallback response: %+v", resp)
	}
}

func TestClaudeFailureClassification(t *testing.T) {
	cases := []struct {
		name string
		body string
		kind string
	}{
		{"unavailable nonzero", `cat >/dev/null; echo 'Error: service unavailable' >&2; exit 1`, ErrUnavailable},
		{"quota nonzero", `cat >/dev/null; echo 'Error: rate limit exceeded' >&2; exit 1`, ErrQuota},
		{"policy nonzero", `cat >/dev/null; echo 'permission denied' >&2; exit 1`, ErrPolicy},
		{"generic nonzero", `cat >/dev/null; echo 'boom' >&2; exit 2`, ErrProvider},
		{"invalid json", `cat >/dev/null; printf 'not json'; exit 0`, ErrInvalidOutput},
		{"missing structured output", `cat >/dev/null; printf '%s' '{"type":"result","is_error":false,"result":"","permission_denials":[]}'`, ErrInvalidOutput},
		{"unknown field", `cat >/dev/null; printf '%s' '{"type":"result","is_error":false,"structured_output":{"status":"COMPLETED","summary":"done","artifacts":[],"findings":[],"open_questions":[],"tasks":[],"extra":true},"permission_denials":[]}'`, ErrInvalidOutput},
		{"permission denial", `cat >/dev/null; printf '%s' '{"type":"result","is_error":false,"structured_output":{"status":"COMPLETED","summary":"done","artifacts":[],"findings":[],"open_questions":[],"tasks":[]},"permission_denials":[{"tool_name":"Read","tool_input":{"file_path":"/etc/passwd"}}]}'`, ErrPolicy},
		{"api 429", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":429,"result":"usage limit reached","permission_denials":[]}'`, ErrQuota},
		{"api 429 string status", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":"429","result":"usage limit reached","permission_denials":[]}'`, ErrQuota},
		{"api 503", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":503,"result":"service unavailable","permission_denials":[]}'`, ErrUnavailable},
		{"api 401", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":401,"result":"unauthorized","permission_denials":[]}'`, ErrPolicy},
		{"policy beats quota text", `cat >/dev/null; echo 'permission denied while rate limit 429 exceeded' >&2; exit 1`, ErrPolicy},
		{"nonzero envelope permission denial", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":403,"result":"forbidden","permission_denials":[{"tool_name":"Read","tool_input":{"file_path":"/etc/passwd"}}]}'; exit 1`, ErrPolicy},
		{"nonzero envelope api 429", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":429,"result":"usage limit reached","permission_denials":[]}'; exit 1`, ErrQuota},
		{"nonzero envelope ignores duration substring", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"result":"ok","duration_ms":429,"permission_denials":[]}'; echo boom >&2; exit 1`, ErrProvider},
		{"nonzero envelope uses result text only", `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":null,"result":"usage limit reached","permission_denials":[]}'; exit 1`, ErrQuota},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := makeFakeCLI(t, tc.body)
			cfg := testConfig(t, bin)
			c := &Claude{Config: cfg}
			_, err := c.RunTask(context.Background(), Request{
				TaskKey: "requirements", Skill: "requirements", Prompt: "x",
				WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
			})
			var perr *Error
			if !errors.As(err, &perr) {
				t.Fatalf("expected provider error, got %v", err)
			}
			if perr.Kind != tc.kind {
				t.Fatalf("kind = %q, want %q (%v)", perr.Kind, tc.kind, perr)
			}
			if (tc.kind == ErrUnavailable || tc.kind == ErrQuota) && !perr.FallbackEligible() {
				t.Fatalf("unavailable/quota should be fallback eligible")
			}
			if tc.kind == ErrInvalidOutput && perr.FallbackEligible() {
				t.Fatalf("invalid output must not be fallback eligible")
			}
		})
	}
}

func TestClaudeQuotaRetryHints(t *testing.T) {
	reset := time.Date(2026, 12, 22, 15, 4, 5, 0, time.UTC)
	epoch := time.Unix(1766510000, 0).UTC()
	cases := []struct {
		name           string
		body           string
		kind           string
		retryAfter     time.Duration
		resetAt        time.Time
		sourceContains string
	}{
		{
			name:           "structured retry_after seconds",
			body:           `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":429,"retry_after":12,"result":"usage limit reached","permission_denials":[]}'`,
			kind:           ErrQuota,
			retryAfter:     12 * time.Second,
			sourceContains: "retry_after",
		},
		{
			name:           "structured retry_after_ms",
			body:           `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":429,"retry_after_ms":1500,"result":"usage limit reached","permission_denials":[]}'`,
			kind:           ErrQuota,
			retryAfter:     1500 * time.Millisecond,
			sourceContains: "retry_after_ms",
		},
		{
			name:           "result text resets at",
			body:           `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":429,"result":"usage limit reached; resets at 2026-12-22T15:04:05Z","permission_denials":[]}'`,
			kind:           ErrQuota,
			resetAt:        reset,
			sourceContains: "reset_at",
		},
		{
			name:           "claude usage limit epoch",
			body:           `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1766510000","permission_denials":[]}'`,
			kind:           ErrQuota,
			resetAt:        epoch,
			sourceContains: "reset_epoch",
		},
		{
			name:           "stderr retry-after header",
			body:           `cat >/dev/null; echo 'Error: too many requests' >&2; echo 'Retry-After: 45' >&2; exit 1`,
			kind:           ErrQuota,
			retryAfter:     45 * time.Second,
			sourceContains: "retry_after",
		},
		{
			name:           "try again in text",
			body:           `cat >/dev/null; printf '%s' '{"type":"result","is_error":true,"api_error_status":429,"result":"rate limit exceeded; please try again in 2 minutes","permission_denials":[]}'`,
			kind:           ErrQuota,
			retryAfter:     2 * time.Minute,
			sourceContains: "retry_after_text",
		},
		{
			name:           "transient 503 retry-after",
			body:           `cat >/dev/null; echo 'service unavailable' >&2; echo 'Retry-After: 20' >&2; exit 1`,
			kind:           ErrUnavailable,
			retryAfter:     20 * time.Second,
			sourceContains: "retry_after",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := makeFakeCLI(t, tc.body)
			cfg := testConfig(t, bin)
			_, err := (&Claude{Config: cfg}).RunTask(context.Background(), Request{
				TaskKey: "requirements", Skill: "requirements", Prompt: "x",
				WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
			})
			var perr *Error
			if !errors.As(err, &perr) {
				t.Fatalf("expected provider error, got %v", err)
			}
			if perr.Kind != tc.kind {
				t.Fatalf("kind = %q, want %q (%v)", perr.Kind, tc.kind, perr)
			}
			if perr.RetryAfter != tc.retryAfter {
				t.Fatalf("retry after = %v, want %v", perr.RetryAfter, tc.retryAfter)
			}
			if !perr.ResetAt.Equal(tc.resetAt) {
				t.Fatalf("reset at = %v, want %v", perr.ResetAt, tc.resetAt)
			}
			if !strings.Contains(perr.RetryAfterSource, tc.sourceContains) {
				t.Fatalf("retry source = %q, want substring %q", perr.RetryAfterSource, tc.sourceContains)
			}
		})
	}
}

func TestClaudeNonErrorProseIsNotClassified(t *testing.T) {
	bin := makeFakeCLI(t, `cat >/dev/null
printf '%s' '{"type":"result","is_error":false,"structured_output":{"status":"COMPLETED","summary":"Discussed 429 quota rate limit without error","artifacts":[],"findings":[],"open_questions":[],"tasks":[]},"permission_denials":[]}'`)
	cfg := testConfig(t, bin)
	resp, err := (&Claude{Config: cfg}).RunTask(context.Background(), Request{
		TaskKey: "requirements", Skill: "requirements", Prompt: "x",
		WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
	})
	if err != nil {
		t.Fatalf("successful result prose was classified as provider failure: %v", err)
	}
	if !strings.Contains(resp.Result.Summary, "429 quota") {
		t.Fatalf("summary = %q", resp.Result.Summary)
	}
}

func TestErrorCooldown(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	if got := (*Error)(nil).Cooldown(now); got != 0 {
		t.Fatalf("nil cooldown = %v", got)
	}
	e := &Error{Kind: ErrQuota, RetryAfter: 10 * time.Second}
	if got := e.Cooldown(now); got != 10*time.Second {
		t.Fatalf("retry-after cooldown = %v", got)
	}
	e.ResetAt = now.Add(20 * time.Second)
	if got := e.Cooldown(now); got != 20*time.Second {
		t.Fatalf("reset cooldown = %v", got)
	}
	e.ResetAt = now.Add(-time.Second)
	if got := e.Cooldown(now); got != 10*time.Second {
		t.Fatalf("expired reset cooldown = %v", got)
	}
	if !e.FallbackEligible() || (&Error{Kind: ErrProvider}).FallbackEligible() {
		t.Fatalf("fallback eligibility mismatch")
	}
}

func TestFirstModelPrefersNonHaiku(t *testing.T) {
	m := map[string]json.RawMessage{
		"claude-haiku-test":  []byte(`{}`),
		"claude-sonnet-test": []byte(`{}`),
	}
	if got := firstModel(m); got != "claude-sonnet-test" {
		t.Fatalf("firstModel = %q, want claude-sonnet-test", got)
	}
	if got := firstModel(map[string]json.RawMessage{"claude-haiku-test": []byte(`{}`)}); got != "claude-haiku-test" {
		t.Fatalf("firstModel fallback = %q", got)
	}
}

func TestRuntimeArgsUsePreflightBuilder(t *testing.T) {
	bin := makeFakeCLI(t, "exit 0")
	cfg := testConfig(t, bin)
	inv, err := prepareInvocation(cfg, invokeOptions{
		Profile: ProfilePrimary, Mutating: false, Schema: "{\"type\":\"object\"}",
		WorkspaceDir: t.TempDir(), OutputFormat: "json",
	})
	if err != nil {
		t.Fatalf("prepareInvocation: %v", err)
	}
	template := ArgsTemplate(cfg, ProfilePrimary, false)
	expected := make([]string, len(template))
	for i, a := range template {
		if a == schemaPlaceholder {
			a = "{\"type\":\"object\"}"
		}
		expected[i] = a
	}
	if strings.Join(inv.args, " ") != strings.Join(expected, " ") {
		t.Fatalf("runtime args differ from preflight template:\n got: %v\nwant: %v", inv.args, expected)
	}
}

func TestClaudeTimeoutAndCancel(t *testing.T) {
	bin := makeFakeCLI(t, `cat >/dev/null; sleep 5`)
	cfg := testConfig(t, bin)
	cfg.Timeout = 150 * time.Millisecond
	c := &Claude{Config: cfg}
	start := time.Now()
	_, err := c.RunTask(context.Background(), Request{
		TaskKey: "requirements", Skill: "requirements", Prompt: "x",
		WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
	})
	if time.Since(start) > 3*time.Second {
		t.Fatalf("timeout took too long: %s", time.Since(start))
	}
	var perr *Error
	if !errors.As(err, &perr) || perr.Kind != ErrTimeout {
		t.Fatalf("expected timeout error, got %v", err)
	}

	cfg.Timeout = 5 * time.Second
	c = &Claude{Config: cfg}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(120 * time.Millisecond)
		cancel()
	}()
	start = time.Now()
	_, err = c.RunTask(ctx, Request{
		TaskKey: "requirements", Skill: "requirements", Prompt: "x",
		WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
	})
	if time.Since(start) > 3*time.Second {
		t.Fatalf("cancel took too long: %s", time.Since(start))
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestMockProvider(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "mock.json")
	script := `{
	  "tasks": {
	    "requirements": [
	      {"result":{"status":"COMPLETED","summary":"mock done","artifacts":[{"name":"req.md","content":"requirements"}],"findings":[],"open_questions":[],"tasks":[]},
	       "writes":{"notes.txt":"written by mock"}},
	      {"error":"timeout","message":"simulated timeout"}
	    ],
	    "tests": [
	      {"error":"quota","message":"quota limited","retry_after":"12s","reset_at":"2026-12-22T15:04:05Z"}
	    ]
	  },
	  "skills": {
	    "architecture": [
	      {"result":{"status":"COMPLETED","summary":"arch","artifacts":[],"findings":[],"open_questions":[],"tasks":[]}}
	    ]
	  }
	}`
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	ms, err := LoadMockScript(scriptPath)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ws := t.TempDir()
	m := &Mock{Script: ms}
	resp, err := m.RunTask(context.Background(), Request{TaskKey: "requirements", Skill: "requirements", WorkspaceDir: ws, Attempt: 1})
	if err != nil {
		t.Fatalf("mock run: %v", err)
	}
	if resp.Result.Summary != "mock done" || resp.Provider != ProviderMock {
		t.Fatalf("unexpected response: %+v", resp)
	}
	data, err := os.ReadFile(filepath.Join(ws, "notes.txt"))
	if err != nil || string(data) != "written by mock" {
		t.Fatalf("mock write missing: %q, %v", data, err)
	}
	_, err = m.RunTask(context.Background(), Request{TaskKey: "requirements", Skill: "requirements", WorkspaceDir: ws, Attempt: 2})
	var perr *Error
	if !errors.As(err, &perr) || perr.Kind != ErrTimeout {
		t.Fatalf("expected timeout entry, got %v", err)
	}
	_, err = m.RunTask(context.Background(), Request{TaskKey: "tests", Skill: "testing", WorkspaceDir: ws, Attempt: 1})
	var quotaErr *Error
	if !errors.As(err, &quotaErr) || quotaErr.Kind != ErrQuota || quotaErr.RetryAfter != 12*time.Second || quotaErr.ResetAt.IsZero() {
		t.Fatalf("expected quota entry with retry hints, got %v", err)
	}
	resp, err = m.RunTask(context.Background(), Request{TaskKey: "architecture", Skill: "architecture", WorkspaceDir: ws, Attempt: 1})
	if err != nil || resp.Result.Summary != "arch" {
		t.Fatalf("skill fallback failed: %v %+v", err, resp)
	}
	_, err = m.RunTask(context.Background(), Request{TaskKey: "missing", Skill: "testing", WorkspaceDir: ws, Attempt: 1})
	if err == nil {
		t.Fatalf("expected missing mock response error")
	}

	badPath := filepath.Join(t.TempDir(), "bad.json")
	bad := `{"tasks":{"requirements":[{"result":{"status":"COMPLETED","summary":"x","artifacts":[],"findings":[],"open_questions":[],"tasks":[]},"writes":{"../escape":"x"}}]}}`
	if err := os.WriteFile(badPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMockScript(badPath); err == nil {
		t.Fatalf("expected mock path escape rejection")
	}
	badErr := filepath.Join(t.TempDir(), "baderr.json")
	if err := os.WriteFile(badErr, []byte(`{"tasks":{"x":[{"error":"bogus"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMockScript(badErr); err == nil {
		t.Fatalf("expected unknown mock error rejection")
	}
	badHint := filepath.Join(t.TempDir(), "badhint.json")
	if err := os.WriteFile(badHint, []byte(`{"tasks":{"x":[{"error":"quota","retry_after":"soon"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMockScript(badHint); err == nil {
		t.Fatalf("expected invalid mock retry_after rejection")
	}
	if _, err := LoadMockScript(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatalf("expected missing script error")
	}
}

func TestRedaction(t *testing.T) {
	secret := "ollama-secret-value-abcdef123456"
	out := RedactSecrets("key="+secret+" OLLAMA_API_KEY=othersecret123456 token sk-abcdefghijklmnopqrstuvwx", secret)
	if strings.Contains(out, secret) || strings.Contains(out, "othersecret123456") || strings.Contains(out, "sk-abcdefghijklmnopqrstuvwx") {
		t.Fatalf("redaction failed: %s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", out)
	}
}

func TestPreflightFailClosed(t *testing.T) {
	bin := makeFakeCLI(t, `echo '2.1.999 (Claude Code)'`)
	ollama := makeFakeCLI(t, `echo 'ollama version 0.9.0'`)
	cfg := testConfig(t, bin)
	cfg.OllamaBin = ollama
	runner := workspace.ExecRunner{}
	ctx := context.Background()
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil {
		t.Fatalf("expected missing preflight rejection")
	}
	version, err := ProviderVersion(ctx, runner, cfg, ProfilePrimary)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	digest := workspace.SandboxProfileDigest()
	primaryKey := PreflightKey(cfg, ProfilePrimary, version, digest)
	if err := SavePreflight(cfg.VarRoot, Record{Profile: ProfilePrimary, Key: primaryKey, Passed: true}); err != nil {
		t.Fatal(err)
	}
	fallback, err := RequirePreflight(ctx, runner, cfg)
	if err != nil {
		t.Fatalf("require with valid primary: %v", err)
	}
	if fallback {
		t.Fatalf("fallback should be disabled without its record")
	}
	fallbackVersion, err := ProviderVersion(ctx, runner, cfg, ProfileFallback)
	if err != nil {
		t.Fatalf("fallback version: %v", err)
	}
	fallbackKey := PreflightKey(cfg, ProfileFallback, fallbackVersion, digest)
	if err := SavePreflight(cfg.VarRoot, Record{Profile: ProfileFallback, Key: fallbackKey, Passed: true}); err != nil {
		t.Fatal(err)
	}
	fallback, err = RequirePreflight(ctx, runner, cfg)
	if err != nil || !fallback {
		t.Fatalf("fallback should be enabled: %v %v", fallback, err)
	}
	// A changed model makes the record stale.
	cfg.PrimaryModel = "other-model"
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil {
		t.Fatalf("expected stale preflight rejection after model change")
	}
	// Disabling fallback in configuration disables it even with a passing record.
	cfg.PrimaryModel = "sonnet"
	cfg.FallbackEnabled = false
	fallback, err = RequirePreflight(ctx, runner, cfg)
	if err != nil || fallback {
		t.Fatalf("disabled fallback should remain disabled: %v %v", fallback, err)
	}
	cfg.FallbackEnabled = true
	// Failed record never satisfies require.
	if err := SavePreflight(cfg.VarRoot, Record{Profile: ProfilePrimary, Key: primaryKey, Passed: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := RequirePreflight(ctx, runner, cfg); err == nil {
		t.Fatalf("expected failed preflight rejection")
	}
}

func TestArgsTemplateAndStreamParsing(t *testing.T) {
	cfg := Config{
		PrimaryProvider:  ProviderClaude,
		PrimaryModel:     "sonnet",
		FallbackProvider: ProviderOllama,
		FallbackModel:    "deepseek",
		MaxTurns:         12,
	}
	primary := strings.Join(ArgsTemplate(cfg, ProfilePrimary, false), " ")
	for _, want := range []string{"--model sonnet", "-p", "--output-format json", "--json-schema " + schemaPlaceholder, "--safe-mode --setting-sources project", "--strict-mcp-config", "--tools Read,Grep,Glob", "--permission-mode dontAsk", "--no-session-persistence", "--max-turns 12"} {
		if !strings.Contains(primary, want) {
			t.Fatalf("primary args missing %q: %s", want, primary)
		}
	}
	if strings.Contains(primary, "Edit") || strings.Contains(primary, "Bash") {
		t.Fatalf("read-only primary args expose mutating tools: %s", primary)
	}
	mutating := strings.Join(ArgsTemplate(cfg, ProfilePrimary, true), " ")
	if !strings.Contains(mutating, "--tools Read,Grep,Glob,Edit,Write") || !strings.Contains(mutating, "--permission-mode dontAsk --allowedTools Edit(/<SCOPE>/**) --disallowedTools ") {
		t.Fatalf("mutating args wrong: %s", mutating)
	}
	fallback := strings.Join(ArgsTemplate(cfg, ProfileFallback, false), " ")
	if !strings.HasPrefix(fallback, "launch claude --model deepseek --yes -- -p") || strings.Contains(fallback, "--model sonnet") {
		t.Fatalf("fallback args wrong: %s", fallback)
	}

	stream := `{"type":"system","subtype":"init","tools":["Glob","Grep","Read","StructuredOutput"],"mcp_servers":[],"plugins":[{"name":"p","path":"builtin","source":"p@builtin"}]}
{"type":"result","is_error":false,"permission_denials":[],"structured_output":{"ok":true}}`
	info, resultLine, err := parseStreamInit(stream)
	if err != nil {
		t.Fatalf("parseStreamInit: %v", err)
	}
	if len(info.Tools) != 4 || resultLine == "" {
		t.Fatalf("unexpected parse: %+v / %s", info, resultLine)
	}
	if p := checkInitRestrictions(info, false); len(p) != 0 {
		t.Fatalf("acceptable init reported problems: %v", p)
	}
	bad := info
	bad.Tools = append(append([]string{}, info.Tools...), "Bash")
	bad.MCPServers = []any{map[string]any{"name": "x"}}
	bad.Plugins = append(bad.Plugins, struct {
		Name   string `json:"name"`
		Path   string `json:"path"`
		Source string `json:"source"`
	}{Name: "evil", Path: "/tmp/evil", Source: "evil@market"})
	probs := checkInitRestrictions(bad, false)
	if len(probs) < 3 {
		t.Fatalf("expected tool/mcp/plugin problems, got %v", probs)
	}
	if _, _, err := parseStreamInit(`{"type":"result"}`); err == nil {
		t.Fatalf("expected missing init error")
	}
	if !structuredOK([]byte(`{"ok":true}`), nil, "ok") || structuredOK([]byte(`{"ok":false}`), nil, "ok") {
		t.Fatalf("structuredOK wrong")
	}
}

func TestClaudePermissionDenialReportsPathAndFailsClosed(t *testing.T) {
	bin := makeFakeCLI(t, `cat >/dev/null
printf '%s' '{"type":"result","is_error":false,"structured_output":{"status":"READY","summary":"ready","artifacts":[],"findings":[],"open_questions":[],"tasks":[]},"permission_denials":[{"tool_name":"Grep","tool_input":{"pattern":"x","path":"/Users/example/var"}},{"tool_name":"Glob","tool_input":{"pattern":"y","path":"/Users/example/var"}}]}'
`)
	cfg := testConfig(t, bin)
	c := &Claude{Config: cfg}
	_, err := c.RunTask(context.Background(), Request{
		TaskKey: "release", Skill: "release", Prompt: "x",
		WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
	})
	var perr *Error
	if !errors.As(err, &perr) {
		t.Fatalf("expected provider error, got %v", err)
	}
	if perr.Kind != ErrPolicy {
		t.Fatalf("kind = %q, want %q", perr.Kind, ErrPolicy)
	}
	if perr.FallbackEligible() {
		t.Fatalf("permission denial must not trigger fallback")
	}
	for _, want := range []string{"Grep", "Glob", "/Users/example/var"} {
		if !strings.Contains(perr.Message, want) {
			t.Fatalf("denial message missing %q: %s", want, perr.Message)
		}
	}
}
