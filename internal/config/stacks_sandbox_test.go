package config

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

// TestStackExamplesInSandbox is opt-in (RUN_STACK_VERIFY=1) because it
// needs the real toolchains: each example's configured argv must resolve, pass,
// fail on a deliberate defect, and time out inside the real verification
// sandbox. A stack whose toolchain is not installed is skipped, not passed.
func TestStackExamplesInSandbox(t *testing.T) {
	if os.Getenv("RUN_STACK_VERIFY") != "1" {
		t.Skip("set RUN_STACK_VERIFY=1 to run target-stack verification in the sandbox")
	}
	if err := workspace.SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	// The defect turns the example's a + b into a - b so its own test fails.
	defect := map[string]string{"go": "calc.go", "java": "Calc.java", "rust": "src/lib.rs", "python": "calc.py"}
	for stack, file := range defect {
		t.Run(stack, func(t *testing.T) {
			example := filepath.Join("..", "..", "examples", "stacks", stack)
			target, err := Load(example)
			if err != nil {
				t.Fatal(err)
			}
			// Under the repository var/ tree, like the other sandbox integration tests.
			varBase, _ := filepath.Abs(filepath.Join("..", "..", "var"))
			if err := os.MkdirAll(varBase, 0o755); err != nil {
				t.Fatal(err)
			}
			repo, err := os.MkdirTemp(varBase, "stack-"+stack+"-*")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(repo)
			if out, err := exec.Command("cp", "-R", example+"/.", repo).CombinedOutput(); err != nil {
				t.Fatalf("copy example: %v: %s", err, out)
			}
			for _, args := range [][]string{{"init", "-b", "main"}, {"add", "-A"}, {"commit", "-m", "baseline"}} {
				cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.hooksPath=/dev/null"}, args...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			ws, err := workspace.Create(repo, filepath.Join(repo, "var"), "stack")
			if err != nil {
				t.Fatal(err)
			}
			sb, err := workspace.NewSandbox(ws)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			argv := target.Verification.Verify
			exe, err := sb.ResolveExecutable(argv[0])
			if err != nil {
				// Toolchains installed under /Users (rustup, jenv shims) are unreadable
				// in the sandbox and are documented as unsupported, not failures.
				t.Skipf("%s is not on the sandbox PATH: %v", argv[0], err)
			}
			if err := sb.CheckExecutable(ctx, exe); err != nil {
				t.Fatalf("executable not runnable in sandbox: %v", err)
			}
			run := func(timeout time.Duration) workspace.Result {
				res, err := sb.RunVerify(ctx, timeout, exe, argv[1:]...)
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			if res := run(5 * time.Minute); res.ExitCode != 0 || res.TimedOut {
				t.Fatalf("pass case: exit %d timed_out=%v\nSTDOUT:\n%s\nSTDERR:\n%s", res.ExitCode, res.TimedOut, res.Stdout, res.Stderr)
			}
			if res := run(time.Millisecond); !res.TimedOut {
				t.Fatalf("timeout case: exit %d timed_out=%v", res.ExitCode, res.TimedOut)
			}
			path := filepath.Join(ws.Dir, filepath.FromSlash(file))
			src, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(src), "a + b") {
				t.Fatalf("defect target %s: %v", file, err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(src), "a + b", "a - b", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			if res := run(5 * time.Minute); res.ExitCode == 0 || res.TimedOut {
				t.Fatalf("failure case: exit %d timed_out=%v\nSTDOUT:\n%s", res.ExitCode, res.TimedOut, res.Stdout)
			}
		})
	}
}
