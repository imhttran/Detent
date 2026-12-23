package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSandboxBaselineVerify is opt-in (RUN_SANDBOX_VERIFY=1) and verifies the
// real macOS sandbox profile against a minimal target repository workspace
// created under the repository var/ tree (under /Users, exercising ancestor
// metadata reads and configured verification commands).
func TestSandboxBaselineVerify(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run the sandboxed baseline verification integration test")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	varBase := filepath.Join(repo, "var")
	if err := os.MkdirAll(varBase, 0o755); err != nil {
		t.Fatal(err)
	}
	target, err := os.MkdirTemp(varBase, "sandbox-target-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(target)
	writeTargetFile(t, target, "README.md", "sandbox target\n", 0o644)
	writeTargetFile(t, target, ".gitignore", "var/\nreports/\n", 0o644)
	writeTargetFile(t, target, "scripts/verify.sh", "#!/bin/sh\nset -eu\nmkdir -p reports\nprintf verified > reports/verify.txt\n", 0o755)
	writeTargetFile(t, target, "scripts/verify-all.sh", "#!/bin/sh\nset -eu\n./scripts/verify.sh\n", 0o755)
	runGitIn(t, target, "init", "-b", "main")
	runGitIn(t, target, "add", "-A")
	runGitIn(t, target, "commit", "-m", "baseline")

	varRoot := filepath.Join(target, "var")
	ws, err := Create(target, varRoot, "sandbox-integration")
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	ctx := context.Background()
	if err := sb.ValidatePaths(); err != nil {
		t.Fatalf("validate sandbox paths: %v", err)
	}
	for _, p := range sb.RunContextProbes(ctx) {
		if !p.Passed {
			t.Fatalf("sandbox context probe %s failed: %s", p.Name, p.Detail)
		}
	}
	verify := filepath.Join(ws.Dir, "scripts", "verify.sh")
	resolved, err := sb.ResolveExecutable("./scripts/verify.sh")
	if err != nil || resolved != verify {
		t.Fatalf("resolve executable = %q, %v, want %q", resolved, err, verify)
	}
	if err := sb.CheckExecutable(ctx, resolved); err != nil {
		t.Fatalf("check executable in sandbox: %v", err)
	}
	verifyAll := filepath.Join(ws.Dir, "scripts", "verify-all.sh")
	warm, err := sb.Warm(ctx, 2*time.Minute, filepath.Join(ws.CacheDir, "warm.log"), []string{verifyAll})
	if err != nil {
		t.Fatalf("warm: %v", err)
	}
	if warm.ExitCode != 0 {
		t.Fatalf("warm verify failed (exit %d):\nSTDOUT:\n%s\nSTDERR:\n%s", warm.ExitCode, warm.Stdout, warm.Stderr)
	}
	res, err := sb.RunVerify(ctx, 2*time.Minute, verify)
	if err != nil {
		t.Fatalf("sandboxed verify: %v", err)
	}
	if res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("sandboxed verify failed (exit %d, timed_out=%v):\nSTDOUT:\n%s\nSTDERR:\n%s", res.ExitCode, res.TimedOut, res.Stdout, res.Stderr)
	}
	all, err := sb.RunVerify(ctx, 2*time.Minute, verifyAll)
	if err != nil {
		t.Fatalf("sandboxed verify-all: %v", err)
	}
	if all.ExitCode != 0 || all.TimedOut {
		t.Fatalf("sandboxed verify-all failed (exit %d, timed_out=%v):\nSTDOUT:\n%s\nSTDERR:\n%s", all.ExitCode, all.TimedOut, all.Stdout, all.Stderr)
	}
	data, err := os.ReadFile(filepath.Join(ws.Dir, "reports", "verify.txt"))
	if err != nil || string(data) != "verified" {
		t.Fatalf("sandboxed report = %q, %v", data, err)
	}
}

func writeTargetFile(t *testing.T, root, rel, content string, perm os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

func runGitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	base := []string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "core.hooksPath=/dev/null"}
	cmd := exec.Command("git", append(base, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, strings.TrimSpace(string(out)))
	}
}
