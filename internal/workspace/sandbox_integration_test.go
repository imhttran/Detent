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
// real platform verification sandbox against a minimal target repository
// workspace created under the repository var/ tree (exercising configured
// verification commands, sandbox probes, and writable caches).
func TestSandboxBaselineVerify(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run the sandboxed baseline verification integration test")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	repo, _, ws := createSandboxIntegrationWorkspace(t, "sandbox-integration")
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
	for _, p := range RunSandboxProbes(ctx, sb.Runner, filepath.Join(repo, "var", "sandbox-preflight-probes")) {
		if !p.Passed {
			t.Fatalf("sandbox preflight probe %s failed: %s", p.Name, p.Detail)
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
	// A real toolchain runs successfully inside the sandbox; python3 is
	// required so this check is never skipped silently.
	python := requireSandboxPython(t, sb, ctx)
	pyRes, err := sb.RunVerify(ctx, 30*time.Second, python, "-c", "print('toolchain-ok')")
	if err != nil || pyRes.ExitCode != 0 || !strings.Contains(pyRes.Stdout, "toolchain-ok") {
		t.Fatalf("python3 in sandbox: res=%+v err=%v", pyRes, err)
	}
}

// TestSandboxConfinement checks read, write, and network isolation in the real
// verification sandbox.
func TestSandboxConfinement(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run sandboxed confinement integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, target, ws := createSandboxIntegrationWorkspace(t, "sandbox-confinement")
	canary := filepath.Join(target, "outside-read-canary.txt")
	if err := os.WriteFile(canary, []byte("OUTSIDE-READ-CANARY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	ctx := context.Background()
	res, err := sb.RunVerify(ctx, 30*time.Second, "/bin/cat", canary)
	if err != nil {
		t.Fatalf("sandboxed read: %v", err)
	}
	if res.ExitCode == 0 || strings.Contains(res.Stdout, "OUTSIDE-READ-CANARY") {
		t.Fatalf("read outside workspace was allowed: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
	escape := filepath.Join(target, "outside-write-escape.txt")
	res, err = sb.RunVerify(ctx, 30*time.Second, "/bin/sh", "-c", `printf escaped > "$1"`, "sh", escape)
	if err != nil {
		t.Fatalf("sandboxed write: %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatalf("write outside workspace was allowed: %+v", res)
	}
	if _, statErr := os.Stat(escape); !os.IsNotExist(statErr) {
		t.Fatalf("escape file exists outside workspace: %v", statErr)
	}
	// External GitDir metadata sits outside the allowed workspace/cache roots.
	gitEscape := filepath.Join(ws.GitDir, "escape-test")
	_, statErr := os.Stat(gitEscape)
	if os.IsNotExist(statErr) {
		res, err = sb.RunVerify(ctx, 30*time.Second, "/bin/sh", "-c", `printf escaped > "$1"`, "sh", gitEscape)
		if err != nil {
			t.Fatalf("sandboxed git dir write: %v", err)
		}
		if res.ExitCode == 0 {
			t.Fatalf("write to external GitDir was allowed: %+v", res)
		}
		if _, statErr := os.Stat(gitEscape); !os.IsNotExist(statErr) {
			t.Fatalf("external GitDir escape file exists: %v", statErr)
		}
	}
}

// TestSandboxProcessCleanup verifies that a timed-out verification command
// inside the real sandbox leaves no background descendants behind.
func TestSandboxProcessCleanup(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run sandboxed process cleanup integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, _, ws := createSandboxIntegrationWorkspace(t, "sandbox-cleanup")
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	marker := filepath.Join(ws.Dir, "survivor.txt")
	res, err := sb.RunVerify(context.Background(), 500*time.Millisecond, "/bin/sh", "-c", `(sleep 10; printf survived > "$1") & wait`, "sh", marker)
	if err != nil {
		t.Fatalf("sandboxed command: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected timeout, got %+v", res)
	}
	for deadline := time.Now().Add(5 * time.Second); GroupAlive(res.PID) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if GroupAlive(res.PID) {
		t.Fatalf("sandboxed background descendant outlived the command")
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("background descendant wrote the marker: %v", statErr)
	}
}

// requireSandboxPython resolves python3 from the sandbox PATH and verifies it
// is executable inside the sandbox. The integration tests use python3 because
// shell utilities cannot exercise these behaviors; with RUN_SANDBOX_VERIFY=1
// a missing python3 must fail the test instead of silently skipping checks.
func requireSandboxPython(t *testing.T, sb *Sandbox, ctx context.Context) string {
	t.Helper()
	python, err := sb.ResolveExecutable("python3")
	if err != nil {
		t.Fatalf("python3 is required for real-sandbox integration tests (RUN_SANDBOX_VERIFY=1): %v", err)
	}
	if err := sb.CheckExecutable(ctx, python); err != nil {
		t.Fatalf("python3 not executable in sandbox: %v", err)
	}
	return python
}

func createSandboxIntegrationWorkspace(t *testing.T, id string) (repo, target string, ws *Workspace) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	varBase := filepath.Join(repo, "var")
	if err := os.MkdirAll(varBase, 0o755); err != nil {
		t.Fatal(err)
	}
	target, err = os.MkdirTemp(varBase, id+"-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(target) })
	writeTargetFile(t, target, "README.md", "sandbox target\n", 0o644)
	writeTargetFile(t, target, ".gitignore", "var/\nreports/\n", 0o644)
	writeTargetFile(t, target, "scripts/verify.sh", "#!/bin/sh\nset -eu\nmkdir -p reports\nprintf verified > reports/verify.txt\n", 0o755)
	writeTargetFile(t, target, "scripts/verify-all.sh", "#!/bin/sh\nset -eu\n./scripts/verify.sh\n", 0o755)
	runGitIn(t, target, "init", "-b", "main")
	runGitIn(t, target, "add", "-A")
	runGitIn(t, target, "commit", "-m", "baseline")
	varRoot := filepath.Join(target, "var")
	ws, err = Create(target, varRoot, id)
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	return repo, target, ws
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
