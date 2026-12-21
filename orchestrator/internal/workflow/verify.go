package workflow

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"assessment/orchestrator/internal/workspace"
)

// Verifier runs engine-owned deterministic verification commands.
type Verifier interface {
	Warm(ctx context.Context) error
	Baseline(ctx context.Context) (workspace.Result, error)
	Format(ctx context.Context) (workspace.Result, error)
	VerifyShortener(ctx context.Context) (workspace.Result, error)
	VerifyAll(ctx context.Context) (workspace.Result, error)
}

type sandboxVerifier struct {
	sb      *workspace.Sandbox
	timeout time.Duration
}

func NewSandboxVerifier(ws *workspace.Workspace, timeout time.Duration) (Verifier, error) {
	sb, err := workspace.NewSandbox(ws)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return &sandboxVerifier{sb: sb, timeout: timeout}, nil
}

func (v *sandboxVerifier) Warm(ctx context.Context) error {
	res, err := v.sb.Warm(ctx, v.timeout, filepath.Join(v.sb.CacheDir, "warm.log"))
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
	return v.sb.RunVerify(ctx, v.timeout,
		filepath.Join(v.sb.WorkspaceDir, "gradlew"),
		"--offline", "--no-daemon", ":shortener:spotlessApply",
	)
}

// Baseline proves the wrapper and a sandboxed shortener build work on a newly
// initialized workspace before any provider request is dispatched.
func (v *sandboxVerifier) Baseline(ctx context.Context) (workspace.Result, error) {
	wrapper, err := v.sb.RunVerify(ctx, v.timeout,
		filepath.Join(v.sb.WorkspaceDir, "gradlew"),
		"--offline", "--no-daemon", "--version",
	)
	if err != nil || wrapper.ExitCode != 0 || wrapper.TimedOut || wrapper.Canceled {
		return wrapper, err
	}
	return v.VerifyShortener(ctx)
}

func (v *sandboxVerifier) VerifyShortener(ctx context.Context) (workspace.Result, error) {
	return v.sb.RunVerify(ctx, v.timeout, "/usr/bin/make", "verify-module", "MODULE=shortener")
}

func (v *sandboxVerifier) VerifyAll(ctx context.Context) (workspace.Result, error) {
	return v.sb.RunVerify(ctx, v.timeout, "/usr/bin/make", "verify")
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

var infrastructurePatterns = []string{
	"could not find or load main class org.gradle.wrapper.gradlewrappermain",
	"classnotfoundexception: org.gradle.wrapper.gradlewrappermain",
	"unable to access jarfile",
	"gradle-wrapper.jar",
	"could not create parent directory for lock file",
	"could not connect to the gradle daemon",
	"could not install gradle distribution",
	"could not download gradle",
	"could not resolve all files for configuration",
	"no cached version",
}

// IsInfrastructureFailure classifies deterministic build-infrastructure
// failures (missing/unreadable Gradle wrapper, wrapper lock/cache/daemon
// failures, or runner start errors) separately from agent code failures so they
// are never retried or passed to provider fallback.
func IsInfrastructureFailure(res workspace.Result, err error) bool {
	if err != nil {
		return true
	}
	text := strings.ToLower(res.Stdout + "\n" + res.Stderr)
	for _, p := range infrastructurePatterns {
		if strings.Contains(text, p) {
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
