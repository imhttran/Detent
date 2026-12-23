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

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	base := []string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "core.hooksPath=/dev/null"}
	cmd := exec.Command("git", append(base, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	mustWrite(t, filepath.Join(repo, "README.md"), "hello\n", 0o644)
	mustWrite(t, filepath.Join(repo, "script.sh"), "#!/bin/sh\necho hi\n", 0o755)
	mustWrite(t, filepath.Join(repo, ".gitignore"), "var/\nbuild/\nignored.txt\n", 0o644)
	mustWrite(t, filepath.Join(repo, "ignored.txt"), "ignored\n", 0o644)
	mustWrite(t, filepath.Join(repo, "var", "secret.txt"), "secret\n", 0o644)
	if err := os.Symlink("README.md", filepath.Join(repo, "link.md")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "initial")
	return repo
}

func mustWrite(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

func TestCreateCopiesAndIsolates(t *testing.T) {
	repo := setupRepo(t)
	varRoot := t.TempDir()
	before, err := SourceFingerprint(repo)
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	ws, err := Create(repo, varRoot, "wf1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if ws.Baseline == "" {
		t.Fatalf("missing baseline")
	}
	data, err := os.ReadFile(filepath.Join(ws.Dir, "README.md"))
	if err != nil || string(data) != "hello\n" {
		t.Fatalf("README copy: %q, %v", data, err)
	}
	info, err := os.Stat(filepath.Join(ws.Dir, "script.sh"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("script mode = %v, %v", info, err)
	}
	target, err := os.Readlink(filepath.Join(ws.Dir, "link.md"))
	if err != nil || target != "README.md" {
		t.Fatalf("symlink = %q, %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, "ignored.txt")); !os.IsNotExist(err) {
		t.Fatalf("ignored file should not be copied")
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, "var", "secret.txt")); !os.IsNotExist(err) {
		t.Fatalf("var file should not be copied")
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, ".git")); err != nil {
		t.Fatalf("workspace .git pointer missing: %v", err)
	}
	if _, err := Create(repo, varRoot, "wf1"); err == nil {
		t.Fatalf("expected duplicate workspace rejection")
	}
	// Main tree stays untouched until apply.
	mustWrite(t, filepath.Join(ws.Dir, "README.md"), "changed in workspace\n", 0o644)
	after, err := SourceFingerprint(repo)
	if err != nil {
		t.Fatalf("fingerprint after: %v", err)
	}
	if before != after {
		t.Fatalf("source fingerprint changed before apply")
	}
}

func TestCheckpointRollbackAndApply(t *testing.T) {
	repo := setupRepo(t)
	varRoot := t.TempDir()
	expected, err := SourceFingerprint(repo)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := Create(repo, varRoot, "wf2")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(ws.Dir, "README.md"), "workspace edit\n", 0o644)
	mustWrite(t, filepath.Join(ws.Dir, "new.txt"), "new file\n", 0o644)
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	paths, err := ws.StagedPaths()
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "README.md" || paths[1] != "new.txt" {
		t.Fatalf("paths = %v", paths)
	}
	diff, err := ws.StagedDiff()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(diff), "+workspace edit") || !strings.Contains(string(diff), "+new file") {
		t.Fatalf("diff missing changes: %s", diff)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := ws.Checkpoint("checkpoint: task")
	if err != nil {
		t.Fatal(err)
	}
	// Dirty edit after checkpoint is discarded by Clean.
	mustWrite(t, filepath.Join(ws.Dir, "README.md"), "bad edit\n", 0o644)
	dirty, err := ws.Dirty()
	if err != nil || !dirty {
		t.Fatalf("dirty = %v, %v", dirty, err)
	}
	if err := ws.Clean(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(ws.Dir, "README.md"))
	if string(data) != "workspace edit\n" {
		t.Fatalf("clean did not restore checkpoint: %q", data)
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, "new.txt")); err != nil {
		t.Fatalf("new.txt missing after clean: %v", err)
	}
	// Apply requires the matching fingerprint.
	if err := Apply(ws, "wrong-fingerprint"); err == nil {
		t.Fatalf("expected fingerprint mismatch to refuse apply")
	}
	if err := Apply(ws, expected); err != nil {
		t.Fatalf("apply: %v", err)
	}
	applied, _ := os.ReadFile(filepath.Join(repo, "README.md"))
	if string(applied) != "workspace edit\n" {
		t.Fatalf("repo README = %q", applied)
	}
	if _, err := os.Stat(filepath.Join(repo, "new.txt")); err != nil {
		t.Fatalf("new.txt not applied: %v", err)
	}
	// Applying again after source changed must be refused.
	if err := Apply(ws, expected); err == nil {
		t.Fatalf("expected apply to refuse after source changed")
	}
	if err := ws.ResetTo(ws.Baseline); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(ws.Dir, "README.md"))
	if string(data) != "hello\n" {
		t.Fatalf("reset to baseline failed: %q", data)
	}
	_ = checkpoint
}

func TestPolicyChecks(t *testing.T) {
	for _, bad := range []string{"", "/abs", "../x", "a/../b", "Makefile", "detent.json", "scripts/verify.sh", "config/settings", ".agents/skills/x"} {
		if err := ValidateScopeEntry(bad); err == nil {
			t.Fatalf("expected scope entry %q rejected", bad)
		}
	}
	for _, good := range []string{"README.md", "src/main/", "docs/PRD.md", "notes/changes.md"} {
		if err := ValidateScopeEntry(good); err != nil {
			t.Fatalf("scope entry %q rejected: %v", good, err)
		}
	}
	if !PathInScope("src/main/A.go", []string{"src/main/"}) {
		t.Fatalf("prefix scope mismatch")
	}
	if PathInScope("src/mainX/A.go", []string{"src/main/"}) {
		t.Fatalf("prefix scope false positive")
	}
	if !IsProtectedPath("Makefile") || !IsProtectedPath(".agents/skills/x") || !IsProtectedPath("detent.json") || IsProtectedPath("README.md") {
		t.Fatalf("protected path classification wrong")
	}
	policy := NewPolicy([]string{"notes/protected.md"}, []string{"src/", "README.md"})
	if err := policy.ValidateAuthorizedScopes(); err != nil {
		t.Fatalf("authorized scopes rejected: %v", err)
	}
	if err := NewPolicy(nil, []string{"Makefile"}).ValidateAuthorizedScopes(); err == nil {
		t.Fatalf("protected path accepted as authorized scope")
	}
	if !ScopeAuthorized("src/main/", []string{"src/"}) || !ScopeAuthorized("src/main/A.go", []string{"src/"}) {
		t.Fatalf("authorized scope containment wrong")
	}
	if ScopeAuthorized("srcX/", []string{"src/"}) || ScopeAuthorized("docs/", []string{"src/", "README.md"}) {
		t.Fatalf("unauthorized scope accepted")
	}
	if !ScopeCovers("fixtures/", "fixtures/data/a.json") || !ScopeCovers("fixtures/", "fixtures/") || !ScopeCovers("README.md", "README.md") {
		t.Fatalf("scope coverage rejected an included path")
	}
	if ScopeCovers("fixtures/", "fixturesX/a.json") || ScopeCovers("README.md", "notes/") || ScopeCovers("fixtures/data.json", "fixtures/") {
		t.Fatalf("scope coverage accepted an excluded path")
	}
	if !ScopesOverlap("fixtures/", "fixtures/data/a.json") || !ScopesOverlap("fixtures/data/a.json", "fixtures/") || ScopesOverlap("schema/", "fixtures/") {
		t.Fatalf("scope overlap classification wrong")
	}
	v := policy.CheckDiff([]string{"src/main/"}, true, []string{"Makefile", "README.md", "notes/protected.md"}, []byte("+hello\n"))
	if len(v) < 3 {
		t.Fatalf("expected protected, out-of-scope, unauthorized violations, got %v", v)
	}
	if auth := policy.CheckDiff([]string{"src/"}, true, []string{"docs/guide.md"}, nil); len(auth) < 2 {
		t.Fatalf("expected out-of-scope and unauthorized violations, got %v", auth)
	}
	ro := CheckDiff(nil, false, []string{"README.md"}, nil)
	if len(ro) == 0 {
		t.Fatalf("expected read-only violation")
	}
	secretDiff := []byte("+++ b/src/A.go\n+const x = \"AKIAIOSFODNN7EXAMPLE\";\n+// -----BEGIN RSA PRIVATE KEY-----\n")
	findings := SecretFindings(secretDiff)
	if len(findings) != 2 {
		t.Fatalf("secret findings = %v", findings)
	}
	for _, f := range findings {
		if strings.Contains(f, "AKIAIOSFODNN7EXAMPLE") {
			t.Fatalf("secret finding leaked value: %s", f)
		}
	}
	if len(SecretFindings([]byte("+normal := 1\n"))) != 0 {
		t.Fatalf("false positive secret scan")
	}
}

func TestSandboxProfileContainsDenials(t *testing.T) {
	p := SandboxProfile("/tmp/ws", "/tmp/cache", "/tmp/cache/tmp")
	for _, want := range []string{"(deny network-outbound)", "(deny file-read* (subpath \"/Users\")", "(deny file-write*)", "(subpath \"/tmp/ws\")", "(subpath \"/tmp/cache\")", "appleevent-send", "securityd", "(deny file-write* (literal \"/tmp/ws/.git\")"} {
		if !strings.Contains(p, want) {
			t.Fatalf("profile missing %q:\n%s", want, p)
		}
	}
}

type recordingRunner struct {
	cmd Command
}

func (r *recordingRunner) Run(_ context.Context, cmd Command) (Result, error) {
	r.cmd = cmd
	return Result{}, nil
}

func TestSandboxUsesInlineProfileAndNeverWritesIt(t *testing.T) {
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
	if _, err := sb.RunVerify(context.Background(), time.Second, "/bin/true"); err != nil {
		t.Fatalf("run verify: %v", err)
	}
	if rec.cmd.Name != "/usr/bin/sandbox-exec" {
		t.Fatalf("command = %q", rec.cmd.Name)
	}
	if len(rec.cmd.Args) < 3 || rec.cmd.Args[0] != "-p" || rec.cmd.Args[1] != sb.Profile || rec.cmd.Args[2] != "/bin/true" {
		t.Fatalf("unexpected sandbox args: %v", rec.cmd.Args)
	}
	for _, a := range rec.cmd.Args {
		if a == "-f" {
			t.Fatalf("sandbox must not reload a writable profile file: %v", rec.cmd.Args)
		}
	}
}

func TestWorkspaceGitIgnoresTamperedDotGitFile(t *testing.T) {
	repo := setupRepo(t)
	ws, err := Create(repo, t.TempDir(), "wf-git")
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws.Dir, ".git"), []byte("gitdir: /nonexistent/evil\n"), 0o644); err != nil {
		t.Fatalf("tamper .git: %v", err)
	}
	if _, err := ws.Dirty(); err != nil {
		t.Fatalf("workspace git must use the explicit git dir, not the workspace .git file: %v", err)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Checkpoint("checkpoint after tamper"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	for _, a := range ws.gitArgs("status") {
		if a == "-C" {
			t.Fatalf("workspace git must not resolve gitdir through .git: %v", ws.gitArgs("status"))
		}
	}
}

func TestSandboxProfileAncestorMetadata(t *testing.T) {
	p := SandboxProfile(
		"/Users/alice/project/var/workspaces/wf",
		"/Users/alice/project/var/cache/wf",
		"/Users/alice/project/var/cache/wf/tmp",
	)
	if !strings.Contains(p, `(deny file-read* (subpath "/Users") (subpath "/Volumes"))`) {
		t.Fatalf("profile must still deny file reads under /Users outside workspace/cache")
	}
	if !strings.Contains(p, `(allow file-read-metadata`) {
		t.Fatalf("profile missing ancestor metadata allowance:\n%s", p)
	}
	for _, want := range []string{
		`(literal "/Users")`,
		`(literal "/Users/alice")`,
		`(literal "/Users/alice/project")`,
		`(literal "/Users/alice/project/var")`,
		`(literal "/Users/alice/project/var/workspaces")`,
		`(literal "/Users/alice/project/var/workspaces/wf")`,
		`(literal "/Users/alice/project/var/cache/wf")`,
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("profile missing %s:\n%s", want, p)
		}
	}
}

func TestExecRunnerTimeoutAndProcessGroup(t *testing.T) {
	runner := ExecRunner{}
	res, err := runner.Run(context.Background(), Command{
		Name:    "/bin/sh",
		Args:    []string{"-c", "sleep 30 & wait"},
		Env:     []string{"PATH=/bin:/usr/bin"},
		Timeout: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected timeout, got %+v", res)
	}
	// Canceled context path.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	res2, err := runner.Run(ctx, Command{
		Name:    "/bin/sh",
		Args:    []string{"-c", "sleep 30"},
		Env:     []string{"PATH=/bin:/usr/bin"},
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("cancel run: %v", err)
	}
	if !res2.Canceled {
		t.Fatalf("expected canceled, got %+v", res2)
	}
}
