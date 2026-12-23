package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/imhttran/Detent/internal/config"
	"github.com/imhttran/Detent/internal/workspace"
)

// Verifier runs engine-owned deterministic verification commands.
type Verifier interface {
	Preflight(ctx context.Context) error
	Warm(ctx context.Context) error
	Baseline(ctx context.Context) (workspace.Result, error)
	Format(ctx context.Context) (workspace.Result, error)
	VerifyTask(ctx context.Context) (workspace.Result, error)
	VerifyAll(ctx context.Context) (workspace.Result, error)
}

type sandboxVerifier struct {
	sb      *workspace.Sandbox
	timeout time.Duration
	cfg     config.Verification
}

// NewSandboxVerifier builds a verifier for the target repository's configured
// commands. Commands are executed directly without a shell.
func NewSandboxVerifier(ws *workspace.Workspace, timeout time.Duration, cfg config.Verification) (Verifier, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("verification config: %w", err)
	}
	sb, err := workspace.NewSandbox(ws)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return &sandboxVerifier{sb: sb, timeout: timeout, cfg: cfg}, nil
}

func resolveArgv(wsDir string, argv []string) []string {
	out := append([]string{}, argv...)
	if len(out) > 0 && strings.Contains(out[0], "/") && !filepath.IsAbs(out[0]) {
		out[0] = filepath.Join(wsDir, filepath.FromSlash(out[0]))
	}
	return out
}

func commandString(argv []string) string {
	return strings.Join(argv, " ")
}

func (v *sandboxVerifier) run(ctx context.Context, argv []string) (workspace.Result, error) {
	if len(argv) == 0 {
		return workspace.Result{ExitCode: 0}, nil
	}
	resolved := resolveArgv(v.sb.WorkspaceDir, argv)
	return v.sb.RunVerify(ctx, v.timeout, resolved[0], resolved[1:]...)
}

// Preflight validates the verification configuration, target workspace paths,
// configured command toolchains, sandbox, and writable cache using the same
// execution context as workflow verification.
func (v *sandboxVerifier) Preflight(ctx context.Context) error {
	if err := v.cfg.Validate(); err != nil {
		return fmt.Errorf("verification config: %w", err)
	}
	if err := v.sb.ValidatePaths(); err != nil {
		return err
	}
	type configuredCommand struct {
		stage     string
		argv      []string
		sandboxed bool
	}
	commands := []configuredCommand{
		{"warm", v.cfg.WarmCommand(), false},
		{"baseline", v.cfg.BaselineCommand(), true},
	}
	if len(v.cfg.Format) > 0 {
		commands = append(commands, configuredCommand{"format", v.cfg.Format, true})
	}
	commands = append(commands,
		configuredCommand{"verify", v.cfg.Verify, true},
		configuredCommand{"verify_all", v.cfg.VerifyAll, true},
	)
	type resolvedCommand struct {
		stage     string
		path      string
		sandboxed bool
	}
	resolved := make([]resolvedCommand, 0, len(commands))
	for _, c := range commands {
		if len(c.argv) == 0 {
			return fmt.Errorf("verification.%s must be a non-empty argv array", c.stage)
		}
		path, err := v.sb.ResolveExecutable(c.argv[0])
		if err != nil {
			return fmt.Errorf("verification.%s (%s): %w", c.stage, commandString(c.argv), err)
		}
		resolved = append(resolved, resolvedCommand{stage: c.stage, path: path, sandboxed: c.sandboxed})
	}
	var problems []string
	for _, p := range v.sb.RunContextProbes(ctx) {
		if ctx.Err() != nil {
			return context.Canceled
		}
		if !p.Passed {
			problems = append(problems, p.Name+": "+p.Detail)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("sandbox preflight failed: %s", strings.Join(problems, "; "))
	}
	seen := map[string]bool{}
	for _, c := range resolved {
		if !c.sandboxed || seen[c.path] {
			continue
		}
		seen[c.path] = true
		if err := v.sb.CheckExecutable(ctx, c.path); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return context.Canceled
			}
			return fmt.Errorf("configured command %s (%s): %w", c.stage, c.path, err)
		}
	}
	return nil
}

func (v *sandboxVerifier) Warm(ctx context.Context) error {
	command := v.cfg.WarmCommand()
	if len(command) == 0 {
		return fmt.Errorf("warm verification: verification.warm must not be empty")
	}
	executable, err := v.sb.ResolveExecutable(command[0])
	if err != nil {
		return fmt.Errorf("warm verification: %w", err)
	}
	argv := append([]string{executable}, command[1:]...)
	res, err := v.sb.Warm(ctx, v.timeout, filepath.Join(v.sb.CacheDir, "warm.log"), argv)
	if err != nil {
		return fmt.Errorf("warm verification: %w", err)
	}
	if res.Canceled {
		return context.Canceled
	}
	if res.TimedOut {
		return fmt.Errorf("warm verification timed out")
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("warm verification failed (exit %d): %s", res.ExitCode, tailOutput(res.Stdout, res.Stderr))
	}
	return nil
}

func (v *sandboxVerifier) Format(ctx context.Context) (workspace.Result, error) {
	if len(v.cfg.Format) == 0 {
		return workspace.Result{ExitCode: 0}, nil
	}
	return v.run(ctx, v.cfg.Format)
}

// Baseline proves the configured baseline verification works on a newly
// initialized workspace before any provider request is dispatched.
func (v *sandboxVerifier) Baseline(ctx context.Context) (workspace.Result, error) {
	return v.run(ctx, v.cfg.BaselineCommand())
}

func (v *sandboxVerifier) VerifyTask(ctx context.Context) (workspace.Result, error) {
	return v.run(ctx, v.cfg.Verify)
}

func (v *sandboxVerifier) VerifyAll(ctx context.Context) (workspace.Result, error) {
	return v.run(ctx, v.cfg.VerifyAll)
}

func tailOutput(stdout, stderr string) string {
	s := strings.TrimSpace(stderr)
	if s == "" {
		s = strings.TrimSpace(stdout)
	}
	if len(s) > 2000 {
		return s[len(s)-2000:]
	}
	return s
}

// IsInfrastructureFailure classifies runner failures and configured
// infrastructure output patterns separately from agent code failures so they
// are never retried or passed to provider fallback.
func IsInfrastructureFailure(res workspace.Result, err error, patterns ...string) bool {
	if err != nil {
		return true
	}
	text := strings.ToLower(res.Stdout + "\n" + res.Stderr)
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" && strings.Contains(text, p) {
			return true
		}
	}
	return false
}

func verificationFailureMessage(stage string, res workspace.Result, err error) string {
	if err != nil {
		return stage + " failed: " + err.Error()
	}
	return stage + " failed: " + tailOutput(res.Stdout, res.Stderr)
}
