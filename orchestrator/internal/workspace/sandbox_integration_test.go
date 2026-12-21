package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSandboxBaselineVerify is opt-in (RUN_SANDBOX_VERIFY=1) and verifies the
// real macOS sandbox profile against an initialized workspace under the
// repository var/ tree (under /Users, where the wrapper regression occurred).
func TestSandboxBaselineVerify(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run the sandboxed baseline verification integration test")
	}
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	varBase := filepath.Join(repo, "var")
	if err := os.MkdirAll(varBase, 0o755); err != nil {
		t.Fatal(err)
	}
	varRoot, err := os.MkdirTemp(varBase, "sandbox-regression-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(varRoot)
	ws, err := Create(repo, varRoot, "sandbox-integration")
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	ctx := context.Background()
	warm, err := sb.Warm(ctx, 10*time.Minute, filepath.Join(ws.CacheDir, "warm.log"))
	if err != nil {
		t.Fatalf("warm: %v", err)
	}
	if warm.ExitCode != 0 {
		t.Fatalf("warm verify failed (exit %d):\nSTDOUT:\n%s\nSTDERR:\n%s", warm.ExitCode, warm.Stdout, warm.Stderr)
	}
	wrapper, err := sb.RunVerify(ctx, 2*time.Minute, filepath.Join(ws.Dir, "gradlew"), "--offline", "--no-daemon", "--version")
	if err != nil {
		t.Fatalf("sandboxed wrapper: %v", err)
	}
	if wrapper.ExitCode != 0 || wrapper.TimedOut {
		t.Fatalf("sandboxed wrapper failed (exit %d, timed_out=%v):\nSTDOUT:\n%s\nSTDERR:\n%s", wrapper.ExitCode, wrapper.TimedOut, wrapper.Stdout, wrapper.Stderr)
	}
	if !strings.Contains(wrapper.Stdout, "Gradle") {
		t.Fatalf("sandboxed wrapper output missing Gradle version: %q", wrapper.Stdout)
	}
	res, err := sb.RunVerify(ctx, 10*time.Minute, "/usr/bin/make", "verify-module", "MODULE=shortener")
	if err != nil {
		t.Fatalf("sandboxed verify: %v", err)
	}
	if res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("sandboxed verify failed (exit %d, timed_out=%v):\nSTDOUT:\n%s\nSTDERR:\n%s", res.ExitCode, res.TimedOut, res.Stdout, res.Stderr)
	}
	all, err := sb.RunVerify(ctx, 15*time.Minute, "/usr/bin/make", "verify")
	if err != nil {
		t.Fatalf("sandboxed make verify: %v", err)
	}
	if all.ExitCode != 0 || all.TimedOut {
		t.Fatalf("sandboxed make verify failed (exit %d, timed_out=%v):\nSTDOUT:\n%s\nSTDERR:\n%s", all.ExitCode, all.TimedOut, all.Stdout, all.Stderr)
	}
}
