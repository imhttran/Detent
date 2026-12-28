package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type recordingRunner struct {
	cmd Command
}

func (r *recordingRunner) Run(_ context.Context, cmd Command) (Result, error) {
	r.cmd = cmd
	return Result{}, nil
}

func TestSandboxWrapsVerifyCommand(t *testing.T) {
	repo := setupRepo(t)
	ws, err := Create(repo, t.TempDir(), "wf-sandbox")
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws.CacheDir, "verify.sb")); !os.IsNotExist(err) {
		t.Fatalf("sandbox profile must not be written into writable cache: %v", err)
	}
	rec := &recordingRunner{}
	sb.Runner = rec
	if _, err := sb.RunVerify(context.Background(), time.Second, "/bin/true", "arg1"); err != nil {
		t.Fatalf("run verify: %v", err)
	}
	profile, name, args, err := SandboxCommandParts(rec.cmd)
	if err != nil {
		t.Fatalf("SandboxCommandParts: %v", err)
	}
	if profile != sb.Profile {
		t.Fatalf("profile mismatch: got %d bytes, want %d bytes", len(profile), len(sb.Profile))
	}
	if name != "/bin/true" || len(args) != 1 || args[0] != "arg1" {
		t.Fatalf("target = %q %v, want /bin/true [arg1]", name, args)
	}
	if rec.cmd.Dir != sb.WorkspaceDir {
		t.Fatalf("dir = %q, want %q", rec.cmd.Dir, sb.WorkspaceDir)
	}
	if rec.cmd.Timeout != time.Second {
		t.Fatalf("timeout = %v, want 1s", rec.cmd.Timeout)
	}
	if !envHasValue(rec.cmd.Env, "TMPDIR="+sb.TempDir) {
		t.Fatalf("sandbox env missing TMPDIR: %v", rec.cmd.Env)
	}
}

func envHasValue(env []string, want string) bool {
	for _, entry := range env {
		if entry == want {
			return true
		}
	}
	return false
}

func TestSandboxProfileDigestIsStable(t *testing.T) {
	a := SandboxProfileDigest()
	b := SandboxProfileDigest()
	if a == "" || a != b {
		t.Fatalf("digest = %q, %q", a, b)
	}
}
