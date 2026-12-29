package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/workspace"
)

const schemaPlaceholder = "<SCHEMA>"

type Claude struct {
	Config Config
	Runner workspace.Runner
}

func (c *Claude) runner() workspace.Runner {
	if c.Runner != nil {
		return c.Runner
	}
	return workspace.ExecRunner{}
}

func ToolList(mutating bool) string {
	if mutating {
		return "Read,Grep,Glob," + strings.Join(mutationTools, ",")
	}
	return "Read,Grep,Glob"
}

// permissionMode denies every call that no rule allows. acceptEdits would
// approve edits anywhere in the workspace, whatever the edit rules say.
const permissionMode = "dontAsk"

// claudeCLIArgs is the single runtime argument builder used by both execution
// and preflight keying. Native Claude receives --model directly; Ollama-hosted
// Claude receives the model on the `ollama launch claude` prefix instead.
// editRules comes from EditPermissionArgs and is empty for read-only tasks.
// --safe-mode stops Claude Code from loading CLAUDE.md and rule files, which it
// otherwise collects from every directory above the workspace, including the
// operator's private ones (D34).
func claudeCLIArgs(binding RoleBinding, mutating bool, editRules []string, schema, format string, maxTurns int, extra []string) []string {
	var args []string
	if binding.Provider == ProviderClaude {
		args = append(args, "--model", binding.Model)
	}
	args = append(args, "-p", "--output-format", format)
	if format == "stream-json" {
		args = append(args, "--verbose")
	}
	if schema != "" {
		args = append(args, "--json-schema", schema)
	}
	args = append(args,
		"--safe-mode",
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--tools", ToolList(mutating),
		"--permission-mode", permissionMode,
	)
	args = append(args, editRules...)
	args = append(args, "--no-session-persistence")
	if maxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(maxTurns))
	}
	args = append(args, extra...)
	return args
}

func argsTemplateForBinding(binding RoleBinding, mutating bool, maxTurns int) []string {
	var editRules []string
	if mutating {
		editRules, _ = EditPermissionArgs([]string{scopePlaceholder}, nil) // the constant scope is always valid
	}
	claudeArgs := claudeCLIArgs(binding, mutating, editRules, schemaPlaceholder, "json", maxTurns, nil)
	if binding.Provider == ProviderOllama {
		return append([]string{"launch", "claude", "--model", binding.Model, "--yes", "--"}, claudeArgs...)
	}
	return claudeArgs
}

// ArgsTemplate returns the provider argument template with a schema
// placeholder, used both at runtime and for preflight keying.
func ArgsTemplate(cfg Config, profile string, mutating bool) []string {
	cfg = cfg.WithDefaults()
	binding, err := cfg.Binding(profile)
	if err != nil {
		return nil
	}
	return argsTemplateForBinding(binding, mutating, cfg.MaxTurns)
}

type invokeOptions struct {
	Profile      string
	Mutating     bool
	WriteScope   []string // required when Mutating
	Protected    []string
	Schema       string
	Prompt       string
	WorkspaceDir string
	WorkRoot     string
	OutputFormat string // json (default) or stream-json
	Timeout      time.Duration
	MaxTurns     int
	ExtraArgs    []string
}

type preparedInvocation struct {
	name    string
	args    []string
	env     []string
	dir     string
	cleanup func()
}

func prepareInvocation(cfg Config, opts invokeOptions) (preparedInvocation, error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return preparedInvocation{}, fmt.Errorf("provider: %w", err)
	}
	profile := opts.Profile
	if profile == "" {
		profile = ProfilePrimary
	}
	binding, err := cfg.Binding(profile)
	if err != nil {
		return preparedInvocation{}, err
	}
	format := opts.OutputFormat
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "stream-json" {
		return preparedInvocation{}, fmt.Errorf("provider: unknown output format %q", format)
	}
	maxTurns := cfg.MaxTurns
	if opts.MaxTurns > 0 {
		maxTurns = opts.MaxTurns
	}
	// Build the exact runtime flag list from the same builder used for preflight keying.
	var editRules []string
	if opts.Mutating {
		if editRules, err = EditPermissionArgs(opts.WriteScope, opts.Protected); err != nil {
			return preparedInvocation{}, fmt.Errorf("provider: refusing to launch: %w", err)
		}
	}
	claudeArgs := claudeCLIArgs(binding, opts.Mutating, editRules, opts.Schema, format, maxTurns, opts.ExtraArgs)

	cleanup := func() {}
	inv := preparedInvocation{dir: opts.WorkspaceDir, cleanup: cleanup}
	if binding.Provider == ProviderOllama {
		ollama, err := resolveBin(cfg.OllamaBin)
		if err != nil {
			return preparedInvocation{}, fmt.Errorf("provider: find %s: %w", cfg.OllamaBin, err)
		}
		if _, err := ollamaClaude(cfg); err != nil {
			return preparedInvocation{}, fmt.Errorf("provider: refusing to launch: %w", err)
		}
		workRoot := opts.WorkRoot
		if workRoot == "" {
			workRoot = os.TempDir()
		}
		if err := os.MkdirAll(workRoot, 0o700); err != nil {
			return preparedInvocation{}, fmt.Errorf("provider: create work root: %w", err)
		}
		tempHome, err := os.MkdirTemp(workRoot, "ollama-*")
		if err != nil {
			return preparedInvocation{}, fmt.Errorf("provider: temp home: %w", err)
		}
		if err := os.Chmod(tempHome, 0o700); err != nil {
			_ = os.RemoveAll(tempHome)
			return preparedInvocation{}, fmt.Errorf("provider: chmod temp home: %w", err)
		}
		if err := os.MkdirAll(filepath.Join(tempHome, ".claude"), 0o700); err != nil {
			_ = os.RemoveAll(tempHome)
			return preparedInvocation{}, fmt.Errorf("provider: temp claude config: %w", err)
		}
		if err := os.MkdirAll(filepath.Join(tempHome, "tmp"), 0o700); err != nil {
			_ = os.RemoveAll(tempHome)
			return preparedInvocation{}, fmt.Errorf("provider: temp dir: %w", err)
		}
		args := append([]string{"launch", "claude", "--model", binding.Model, "--yes", "--"}, claudeArgs...)
		inv.name = ollama
		inv.args = args
		inv.env = ollamaEnv(tempHome, cfg.LaunchPATH)
		inv.cleanup = func() { _ = os.RemoveAll(tempHome) }
		return inv, nil
	}
	claudeBin, err := resolveBin(cfg.ClaudeBin)
	if err != nil {
		return preparedInvocation{}, fmt.Errorf("provider: find %s: %w", cfg.ClaudeBin, err)
	}
	inv.name = claudeBin
	inv.args = claudeArgs
	inv.env = claudeEnv()
	inv.cleanup = cleanup
	return inv, nil
}

// InvokeRaw runs one provider invocation and returns the raw result. It is
// used by preflight probes and tests.
func InvokeRaw(ctx context.Context, runner workspace.Runner, cfg Config, opts invokeOptions) (workspace.Result, string, error) {
	cfg = cfg.WithDefaults()
	inv, err := prepareInvocation(cfg, opts)
	if err != nil {
		return workspace.Result{}, "", err
	}
	defer inv.cleanup()
	if runner == nil {
		runner = workspace.ExecRunner{}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = cfg.Timeout
	}
	prompt := opts.Prompt
	if !strings.HasSuffix(prompt, "\n") {
		prompt += "\n"
	}
	res, err := runner.Run(ctx, workspace.Command{
		Name:    inv.name,
		Args:    inv.args,
		Dir:     inv.dir,
		Env:     inv.env,
		Stdin:   []byte(prompt),
		Timeout: timeout,
	})
	return res, inv.name, err
}

type claudeDenial struct {
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
}

type claudeEnvelope struct {
	Type              string                     `json:"type"`
	Subtype           string                     `json:"subtype"`
	IsError           bool                       `json:"is_error"`
	Result            json.RawMessage            `json:"result"`
	StructuredOutput  json.RawMessage            `json:"structured_output"`
	PermissionDenials []claudeDenial             `json:"permission_denials"`
	TerminalReason    string                     `json:"terminal_reason"`
	APIErrorStatus    any                        `json:"api_error_status"`
	RetryAfter        any                        `json:"retry_after"`
	RetryAfterSeconds any                        `json:"retry_after_seconds"`
	RetryAfterMS      any                        `json:"retry_after_ms"`
	ResetsAt          any                        `json:"resets_at"`
	ResetAt           any                        `json:"reset_at"`
	NumTurns          int                        `json:"num_turns"`
	DurationMS        int64                      `json:"duration_ms"`
	ModelUsage        map[string]json.RawMessage `json:"modelUsage"`
	TotalCostUSD      float64                    `json:"total_cost_usd"`
}

func resultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

func (c *Claude) RunTask(ctx context.Context, req Request) (Response, error) {
	if !skill.ValidName(req.Skill) {
		return Response{}, &Error{Kind: ErrProvider, Message: fmt.Sprintf("unknown skill %q", req.Skill)}
	}
	profile := req.Profile
	if profile == "" {
		profile = ProfilePrimary
	}
	cfg := c.Config.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return Response{}, &Error{Kind: ErrProvider, Message: err.Error()}
	}
	binding, berr := cfg.Binding(profile)
	if berr != nil {
		return Response{}, &Error{Kind: ErrProvider, Message: berr.Error()}
	}
	if req.ModelOverride != "" {
		if err := validateModel(profileLabel(profile), req.ModelOverride); err != nil {
			return Response{}, &Error{Kind: ErrProvider, Message: "provider: " + err.Error()}
		}
		binding.Model = req.ModelOverride
		cfg = cfg.withBinding(profile, binding)
	}
	if req.Mutating {
		if _, err := EditPermissionArgs(req.WriteScope, req.ProtectedPaths); err != nil {
			return Response{}, &Error{Kind: ErrPolicy, Message: "refusing to launch provider: " + err.Error()}
		}
	}
	inv := invokeOptions{
		Profile:      profile,
		Mutating:     req.Mutating,
		WriteScope:   req.WriteScope,
		Protected:    req.ProtectedPaths,
		Schema:       skill.SchemaForSkill(req.Skill),
		Prompt:       req.Prompt,
		WorkspaceDir: req.WorkspaceDir,
		WorkRoot:     req.WorkRoot,
		OutputFormat: "json",
		Timeout:      cfg.Timeout,
	}
	baseResp := Response{
		Provider: binding.Provider,
		Profile:  profile,
		Model:    binding.Model,
	}
	res, _, err := InvokeRaw(ctx, c.runner(), cfg, inv)
	if err != nil {
		return baseResp, &Error{Kind: ErrProvider, Message: RedactSecrets(err.Error(), secretEnvValues()...)}
	}
	redactedOut := RedactSecrets(res.Stdout, secretEnvValues()...)
	redactedErr := RedactSecrets(res.Stderr, secretEnvValues()...)
	resp := Response{
		Provider:  binding.Provider,
		Profile:   profile,
		Model:     binding.Model,
		Duration:  res.Duration.Milliseconds(),
		RawStdout: redactedOut,
		RawStderr: redactedErr,
	}
	resp.Usage = parseUsage(redactedOut) // tokens are spent even when the task then fails
	if env, eerr := decodeEnvelope(redactedOut); eerr == nil {
		resp.PermissionDenials = classifyDenials(env.PermissionDenials, req)
	}
	if req.OutputDir != "" {
		stdoutPath, stderrPath, werr := writeRawOutput(req.OutputDir, req.TaskKey, req.Revision, req.Attempt, profile, redactedOut, redactedErr)
		if werr != nil {
			return resp, &Error{Kind: ErrProvider, Message: fmt.Sprintf("store provider output: %v", werr)}
		}
		resp.StdoutPath, resp.StderrPath = stdoutPath, stderrPath
	}
	if res.Canceled || ctx.Err() != nil {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		return resp, context.Canceled
	}
	if res.TimedOut {
		return resp, &Error{Kind: ErrTimeout, Message: "provider invocation timed out"}
	}
	if res.ExitCode != 0 {
		return resp, classifyProviderExit(res.ExitCode, redactedOut, redactedErr, req)
	}
	parsed, model, perr := parseClaudeResult(redactedOut, req)
	if model != "" {
		resp.Model = model
	}
	if perr != nil {
		perr.ExitCode = res.ExitCode
		applyRetryHintsFromText(perr, redactedErr)
		return resp, perr
	}
	resp.Result = parsed
	return resp, nil
}

func parseClaudeResult(stdout string, req Request) (skill.Result, string, *Error) {
	var env claudeEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		return skill.Result{}, "", &Error{Kind: ErrInvalidOutput, Message: fmt.Sprintf("provider output is not valid JSON: %v", err)}
	}
	model := firstModel(env.ModelUsage)
	if denials := fatalDenials(env.PermissionDenials, req); len(denials) > 0 {
		return skill.Result{}, model, &Error{
			Kind:              ErrPolicy,
			Message:           "provider permission denial during task: " + strings.Join(denials, "; "),
			PermissionDenials: denials,
		}
	}
	if env.IsError {
		text := strings.TrimSpace(resultText(env.Result) + "\n" + env.Subtype)
		if status, ok := numericStatus(env.APIErrorStatus); ok {
			if status == 429 {
				return skill.Result{}, model, failureError(ErrQuota, fmt.Sprintf("provider API status %d: %s", status, trimMessage(text)), 0, &env, text)
			}
			if status >= 500 {
				return skill.Result{}, model, failureError(ErrUnavailable, fmt.Sprintf("provider API status %d: %s", status, trimMessage(text)), 0, &env, text)
			}
			if status == 401 || status == 403 {
				return skill.Result{}, model, &Error{Kind: ErrPolicy, Message: fmt.Sprintf("provider API status %d: %s", status, trimMessage(text))}
			}
		}
		kind := classifyTextKind(text)
		return skill.Result{}, model, failureError(kind, trimMessage(text), 0, &env, text)
	}
	var data []byte
	if len(env.StructuredOutput) > 0 && strings.TrimSpace(string(env.StructuredOutput)) != "null" {
		data = []byte(env.StructuredOutput)
	} else if len(env.Result) > 0 {
		var s string
		if err := json.Unmarshal(env.Result, &s); err == nil {
			data = []byte(s)
		} else {
			data = []byte(env.Result)
		}
	}
	if len(data) == 0 {
		return skill.Result{}, model, &Error{Kind: ErrInvalidOutput, Message: "provider returned no structured output"}
	}
	parsed, err := skill.ParseStrict(data)
	if err != nil {
		return skill.Result{}, model, &Error{Kind: ErrInvalidOutput, Message: err.Error()}
	}
	if err := skill.ValidateResult(req.Skill, parsed, req.Skill == "planning"); err != nil {
		return skill.Result{}, model, &Error{Kind: ErrInvalidOutput, Message: err.Error()}
	}
	return parsed, model, nil
}

func denialStrings(denials []claudeDenial) []string {
	out := make([]string, 0, len(denials))
	for _, d := range denials {
		out = append(out, PermissionDenial{Tool: d.ToolName, Path: denialPath(d)}.String())
	}
	return out
}

func denialPath(d claudeDenial) string {
	for _, key := range []string{"file_path", "path"} {
		if v, ok := d.ToolInput[key]; ok {
			return fmt.Sprint(v)
		}
	}
	return ""
}

func firstModel(m map[string]json.RawMessage) string {
	best := ""
	for k := range m {
		if strings.Contains(strings.ToLower(k), "haiku") {
			continue
		}
		if best == "" || k < best {
			best = k
		}
	}
	if best != "" {
		return best
	}
	for k := range m {
		if best == "" || k < best {
			best = k
		}
	}
	return best
}

func numericStatus(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case string:
		if status, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return status, true
		}
	}
	return 0, false
}

var (
	policyPatterns = []string{
		"permission denied", "not allowed", "authentication", "unauthorized",
		"invalid api key", "not logged in", "login required", "forbidden",
		"policy violation", "access denied", "could not authenticate",
	}
	quotaPatterns = []string{
		"rate limit", "rate_limit", "too many requests", "429",
		"quota", "usage limit", "credit balance", "billing hard limit",
		"insufficient quota", "exceeded your current quota",
	}
	unavailablePatterns = []string{
		"overloaded", "service unavailable", "temporarily unavailable",
		"connection refused", "connection reset", "network error", "econn",
		"no such host", "timed out", "timeout", "502", "503", "504", "529",
	}
)

func classifyTextKind(text string) string {
	lower := strings.ToLower(text)
	for _, p := range policyPatterns {
		if strings.Contains(lower, p) {
			return ErrPolicy
		}
	}
	for _, p := range quotaPatterns {
		if strings.Contains(lower, p) {
			return ErrQuota
		}
	}
	for _, p := range unavailablePatterns {
		if strings.Contains(lower, p) {
			return ErrUnavailable
		}
	}
	return ErrProvider
}

func classifyProviderFailure(exitCode int, text string) *Error {
	kind := classifyTextKind(text)
	err := &Error{Kind: kind, Message: fmt.Sprintf("provider exited with code %d: %s", exitCode, trimMessage(text)), ExitCode: exitCode}
	applyRetryHintsFromText(err, text)
	return err
}

func classifyProviderExit(exitCode int, stdout, stderr string, req Request) *Error {
	var env claudeEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err == nil && env.Type != "" {
		if denials := fatalDenials(env.PermissionDenials, req); len(denials) > 0 {
			return &Error{
				Kind:              ErrPolicy,
				Message:           fmt.Sprintf("provider exited with code %d: permission denial during task: %s", exitCode, strings.Join(denials, "; ")),
				ExitCode:          exitCode,
				PermissionDenials: denials,
			}
		}
		if env.IsError || env.APIErrorStatus != nil {
			text := strings.TrimSpace(resultText(env.Result) + "\n" + env.Subtype)
			if status, ok := numericStatus(env.APIErrorStatus); ok {
				if status == 429 {
					return failureError(ErrQuota, fmt.Sprintf("provider exited with code %d: provider API status %d: %s", exitCode, status, trimMessage(text)), exitCode, &env, text, stderr)
				}
				if status >= 500 {
					return failureError(ErrUnavailable, fmt.Sprintf("provider exited with code %d: provider API status %d: %s", exitCode, status, trimMessage(text)), exitCode, &env, text, stderr)
				}
				if status == 401 || status == 403 {
					return &Error{Kind: ErrPolicy, Message: fmt.Sprintf("provider exited with code %d: provider API status %d: %s", exitCode, status, trimMessage(text)), ExitCode: exitCode}
				}
			}
			kind := classifyTextKind(text)
			return failureError(kind, fmt.Sprintf("provider exited with code %d: %s", exitCode, trimMessage(text)), exitCode, &env, text, stderr)
		}
		text := strings.TrimSpace(resultText(env.Result) + "\n" + env.Subtype)
		if text == "" {
			text = strings.TrimSpace(stderr)
		}
		kind := classifyTextKind(text)
		return failureError(kind, fmt.Sprintf("provider exited with code %d: %s", exitCode, trimMessage(text)), exitCode, &env, text, stderr)
	}
	err := classifyProviderFailure(exitCode, stderr)
	err.ExitCode = exitCode
	return err
}

func failureError(kind, message string, exitCode int, env *claudeEnvelope, texts ...string) *Error {
	err := &Error{Kind: kind, Message: message, ExitCode: exitCode}
	applyRetryHints(err, env, texts...)
	return err
}

func applyRetryHintsFromText(err *Error, text string) {
	if err == nil || !FallbackEligibleKind(err.Kind) || err.RetryAfter > 0 || !err.ResetAt.IsZero() {
		return
	}
	if d, reset, source := retryHintFromText(text); d > 0 || !reset.IsZero() {
		err.RetryAfter = d
		err.ResetAt = reset
		err.RetryAfterSource = "stderr:" + source
	}
}

func applyRetryHints(err *Error, env *claudeEnvelope, texts ...string) {
	if err == nil || !FallbackEligibleKind(err.Kind) {
		return
	}
	var delay time.Duration
	var reset time.Time
	var source string
	applyReset := func(t time.Time, name string) {
		if !reset.IsZero() && !t.After(reset) {
			return
		}
		reset = t
		if source == "" {
			source = name
		}
	}
	applyDelay := func(unit time.Duration, value any, name string) {
		if d, ok := parseDelayValue(value, unit); ok {
			if d > delay {
				delay = d
				source = name
			}
			return
		}
		if t, ok := parseResetValue(value); ok {
			applyReset(t, name)
		}
	}
	applyResetValue := func(value any, name string) {
		if t, ok := parseResetValue(value); ok {
			applyReset(t, name)
		}
	}
	if env != nil {
		applyDelay(time.Second, env.RetryAfter, "retry_after")
		applyDelay(time.Second, env.RetryAfterSeconds, "retry_after_seconds")
		applyDelay(time.Millisecond, env.RetryAfterMS, "retry_after_ms")
		applyResetValue(env.ResetsAt, "resets_at")
		applyResetValue(env.ResetAt, "reset_at")
	}
	for _, text := range texts {
		d, t, src := retryHintFromText(text)
		if d > delay {
			delay = d
			source = src
		}
		if !t.IsZero() {
			applyReset(t, src)
		}
	}
	if delay > 0 || !reset.IsZero() {
		err.RetryAfter = delay
		err.ResetAt = reset
		err.RetryAfterSource = source
	}
}

var (
	retryAfterHTTPDateRE = regexp.MustCompile(`(?i)retry[-_ ]?after\s*[:=]\s*([A-Z][a-z]{2}, \d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}:\d{2} GMT)`)
	retryAfterDateRE     = regexp.MustCompile(`(?i)retry[-_ ]?after\s*[:=]\s*([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(?:Z|[+-][0-9:]+))`)
	unixResetRE          = regexp.MustCompile(`(?i)(?:x-ratelimit-reset|resets?[_-]?at|reset[_-]?at|usage limit reached\s*\|)\s*[:=]?\s*(\d{10,13})`)
	resetAtTextRE        = regexp.MustCompile(`(?i)(?:resets?|reset)\s+(?:at|@|=|:)\s*([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(?:Z|[+-][0-9:]+))`)
	retryAfterDurationRE = regexp.MustCompile(`(?i)retry[-_ ]?after\s*[:=]?\s*(\d+(?:\.\d+)?)\s*(milliseconds?|ms|seconds?|secs?|s|minutes?|mins?|m|hours?|hrs?|h)?\b`)
	tryAgainRE           = regexp.MustCompile(`(?i)(?:try again|retry|available|resets?|reset)\s+(?:in|after)\s+(\d+(?:\.\d+)?)\s*(milliseconds?|ms|seconds?|secs?|s|minutes?|mins?|m|hours?|hrs?|h)\b`)
)

func retryHintFromText(text string) (time.Duration, time.Time, string) {
	if strings.TrimSpace(text) == "" {
		return 0, time.Time{}, ""
	}
	if m := retryAfterHTTPDateRE.FindStringSubmatch(text); len(m) == 2 {
		if t, err := http.ParseTime(m[1]); err == nil {
			return 0, t.UTC(), "retry_after_http_date"
		}
	}
	if m := retryAfterDateRE.FindStringSubmatch(text); len(m) == 2 {
		if t, ok := parseResetTime(m[1]); ok {
			return 0, t, "retry_after_date"
		}
	}
	if m := unixResetRE.FindStringSubmatch(text); len(m) == 2 {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return 0, unixResetTime(n), "reset_epoch"
		}
	}
	if m := resetAtTextRE.FindStringSubmatch(text); len(m) == 2 {
		if t, ok := parseResetTime(m[1]); ok {
			return 0, t, "reset_at"
		}
	}
	if m := retryAfterDurationRE.FindStringSubmatch(text); len(m) == 3 {
		if d, ok := durationFromParts(m[1], m[2]); ok {
			return d, time.Time{}, "retry_after"
		}
	}
	if m := tryAgainRE.FindStringSubmatch(text); len(m) == 3 {
		if d, ok := durationFromParts(m[1], m[2]); ok {
			return d, time.Time{}, "retry_after_text"
		}
	}
	return 0, time.Time{}, ""
}

func durationFromParts(num, unit string) (time.Duration, bool) {
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	mult := time.Second
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "ms", "millisecond", "milliseconds":
		mult = time.Millisecond
	case "s", "sec", "secs", "second", "seconds":
		mult = time.Second
	case "m", "min", "mins", "minute", "minutes":
		mult = time.Minute
	case "h", "hr", "hrs", "hour", "hours":
		mult = time.Hour
	}
	d := time.Duration(f * float64(mult))
	if d <= 0 {
		return 0, false
	}
	return d, true
}

func parseDelayValue(v any, unit time.Duration) (time.Duration, bool) {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return time.Duration(n * float64(unit)), true
		}
	case int:
		if n > 0 {
			return time.Duration(n) * unit, true
		}
	case int64:
		if n > 0 {
			return time.Duration(n) * unit, true
		}
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0, false
		}
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
			return time.Duration(f * float64(unit)), true
		}
	}
	return 0, false
}

func parseResetValue(v any) (time.Time, bool) {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return unixResetTime(int64(n)), true
		}
	case int:
		if n > 0 {
			return unixResetTime(int64(n)), true
		}
	case int64:
		if n > 0 {
			return unixResetTime(n), true
		}
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return time.Time{}, false
		}
		if t, ok := parseResetTime(s); ok {
			return t, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
			return unixResetTime(int64(f)), true
		}
	}
	return time.Time{}, false
}

func parseResetTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, time.RFC1123, time.RFC1123Z, time.RFC850, time.ANSIC} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	if t, err := http.ParseTime(s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func unixResetTime(n int64) time.Time {
	if n >= 1_000_000_000_000 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}

func trimMessage(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1200 {
		return s[len(s)-1200:]
	}
	return s
}

var unsafeFilePart = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func writeRawOutput(dir, task string, revision, attempt int, profile, stdout, stderr string) (string, string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	safeTask := unsafeFilePart.ReplaceAllString(task, "_")
	if safeTask == "" {
		safeTask = "task"
	}
	base := fmt.Sprintf("%s-r%d-a%d-%s", safeTask, revision, attempt, profile)
	stdoutPath := filepath.Join(dir, base+".stdout.json")
	stderrPath := filepath.Join(dir, base+".stderr.txt")
	if err := os.WriteFile(stdoutPath, []byte(stdout), 0o600); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(stderrPath, []byte(stderr), 0o600); err != nil {
		return "", "", err
	}
	return stdoutPath, stderrPath, nil
}
