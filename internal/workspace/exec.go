package workspace

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

type Command struct {
	Name    string
	Args    []string
	Dir     string
	Env     []string
	Stdin   []byte
	Timeout time.Duration
}

type Result struct {
	PID      int
	ExitCode int
	Stdout   string
	Stderr   string
	TimedOut bool
	Canceled bool
	Duration time.Duration
}

type Runner interface {
	Run(ctx context.Context, cmd Command) (Result, error)
}

type ExecRunner struct{}

const maxCapture = 8 << 20

type capBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *capBuffer) Write(p []byte) (int, error) {
	orig := len(p)
	if b.buf.Len() < b.max {
		remain := b.max - b.buf.Len()
		if len(p) > remain {
			b.buf.Write(p[:remain])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else {
		b.truncated = true
	}
	return orig, nil
}

func (b *capBuffer) String() string {
	s := b.buf.String()
	if b.truncated {
		s += "\n[output truncated]"
	}
	return s
}

// Run executes a command in its own process group and kills the whole group on
// timeout or context cancellation.
func (r ExecRunner) Run(ctx context.Context, c Command) (Result, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.Command(c.Name, c.Args...)
	cmd.Dir = c.Dir
	if c.Env != nil {
		cmd.Env = c.Env
	}
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Bounds Wait when a detached descendant keeps the output pipes open.
	cmd.WaitDelay = 5 * time.Second
	stdout := &capBuffer{max: maxCapture}
	stderr := &capBuffer{max: maxCapture}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("exec: start %s: %w", c.Name, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	timedOut, canceled := false, false
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		if ctx.Err() == context.DeadlineExceeded {
			timedOut = true
		} else {
			canceled = true
		}
		killGroup(cmd.Process.Pid, syscall.SIGTERM)
		select {
		case waitErr = <-done:
		case <-time.After(2 * time.Second):
			killGroup(cmd.Process.Pid, syscall.SIGKILL)
			waitErr = <-done
		}
	}
	// Background descendants must not outlive the command and edit the
	// workspace after its checks.
	killGroupAndWait(cmd.Process.Pid, 5*time.Second)
	exitCode := 0
	// exec.ErrWaitDelay (a descendant still held the output pipes) stays a
	// failure: it may have left the process group and still be running.
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return Result{
		PID:      cmd.Process.Pid,
		ExitCode: exitCode,
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		TimedOut: timedOut,
		Canceled: canceled,
		Duration: time.Since(start),
	}, nil
}

func killGroup(pid int, sig syscall.Signal) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, sig)
}

// killGroupAndWait repeats SIGKILL until the group is empty: one signal can miss
// a child that was still being forked.
func killGroupAndWait(pid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(-pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// GroupAlive reports whether any process remains in the process group.
func GroupAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil || err == syscall.EPERM
}

type Sandbox struct {
	WorkspaceDir string
	CacheDir     string
	TempDir      string
	Profile      string
	Runner       Runner
	JavaHome     string
}

func profileEsc(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`)
}

// SandboxProfile returns the allow-by-default sandbox profile with targeted
// denials for verification commands.
func SandboxProfile(workspaceDir, cacheDir, tempDir string) string {
	ws := canonicalPath(workspaceDir)
	cache := canonicalPath(cacheDir)
	temp := canonicalPath(tempDir)
	var b strings.Builder
	fmt.Fprintf(&b, "(version 1)\n")
	fmt.Fprintf(&b, "(allow default)\n")
	fmt.Fprintf(&b, "(deny network-outbound)\n")
	fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:*\"))\n")
	for _, d := range jvmAttachTempDirs() {
		fmt.Fprintf(&b, "(allow network-outbound (regex #\"^%s/\\.java_pid[0-9]+$\"))\n", regexp.QuoteMeta(d))
	}
	fmt.Fprintf(&b, "(deny network-outbound (remote ip \"localhost:11434\") (with no-log))\n")
	fmt.Fprintf(&b, "(deny appleevent-send)\n")
	fmt.Fprintf(&b, "(deny mach-lookup (global-name-regex #\"^com\\.apple\\.(securityd|SecurityServer|trustd|secd).*\"))\n")
	fmt.Fprintf(&b, "(deny file-read* (subpath \"/Users\") (subpath \"/Volumes\"))\n")
	fmt.Fprintf(&b, "(allow file-read* (subpath %q) (subpath %q) (subpath %q))\n", profileEsc(ws), profileEsc(cache), profileEsc(temp))
	fmt.Fprintf(&b, "(allow file-read-metadata")
	for _, p := range metadataAncestorPaths(ws, cache, temp) {
		fmt.Fprintf(&b, " (literal %q)", profileEsc(p))
	}
	fmt.Fprintf(&b, ")\n")
	fmt.Fprintf(&b, "(deny file-write*)\n")
	fmt.Fprintf(&b, "(allow file-write* (subpath %q) (subpath %q) (subpath %q))\n", profileEsc(ws), profileEsc(cache), profileEsc(temp))
	fmt.Fprintf(&b, "(deny file-write* (literal %q) (subpath %q))\n", profileEsc(filepath.Join(ws, ".git")), profileEsc(filepath.Join(ws, ".git")))
	claude := profileEsc(filepath.Join(ws, ".claude"))
	fmt.Fprintf(&b, "(deny file-write* (literal %q) (subpath %q))\n", claude, claude)
	fmt.Fprintf(&b, "(allow file-read* file-write* (literal \"/dev/null\"))\n")
	for _, d := range jvmAttachTempDirs() {
		fmt.Fprintf(&b, "(allow file-read* file-write* (regex #\"^%s/\\.(java_pid|attach_pid)[0-9]+(\\.tmp)?$\"))\n", regexp.QuoteMeta(d))
	}
	fmt.Fprintf(&b, "(allow file-read* file-write* (regex #\"^/private/tmp/\\.(java_pid|attach_pid)[0-9]+(\\.tmp)?$\") (regex #\"^/tmp/\\.(java_pid|attach_pid)[0-9]+(\\.tmp)?$\"))\n")
	return b.String()
}

func jvmAttachTempDirs() []string {
	dirs := []string{"/private/tmp"}
	if out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output(); err == nil {
		raw := strings.TrimSuffix(strings.TrimSpace(string(out)), "/")
		if raw != "" && strings.HasPrefix(raw, "/") {
			dirs = append(dirs, raw, canonicalPath(raw))
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// metadataAncestorPaths returns the allowed paths and their ancestors. Build
// tools canonicalize classpath entries by reading metadata of every ancestor
// directory, so a deny on /Users would otherwise make workspace files
// unreadable even though the workspace subtree itself is readable.
func metadataAncestorPaths(paths ...string) []string {
	seen := map[string]bool{}
	for _, p := range paths {
		abs := canonicalPath(p)
		for {
			if abs == "" {
				break
			}
			seen[abs] = true
			parent := filepath.Dir(abs)
			if parent == abs {
				break
			}
			abs = parent
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// SandboxProfileDigest hashes the canonical profile template, independent of
// workflow-specific paths, for preflight keying.
func SandboxProfileDigest() string {
	return DiffHash([]byte(SandboxProfile("/WORKSPACE", "/CACHE", "/TEMP")))
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func NewSandbox(w *Workspace) (*Sandbox, error) {
	cacheDir := w.CacheDir
	tempDir := filepath.Join(cacheDir, "tmp")
	for _, d := range verificationCacheDirs(cacheDir, tempDir) {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("sandbox: mkdir %s: %w", d, err)
		}
	}
	profile := SandboxProfile(w.Dir, cacheDir, tempDir)
	return &Sandbox{
		WorkspaceDir: w.Dir,
		CacheDir:     cacheDir,
		TempDir:      tempDir,
		Profile:      profile,
		Runner:       ExecRunner{},
		JavaHome:     DetectJavaHome(),
	}, nil
}

func verificationCacheDirs(cacheDir, tempDir string) []string {
	return []string{
		cacheDir,
		tempDir,
		filepath.Join(cacheDir, "home"),
		filepath.Join(cacheDir, "home", ".config"),
		filepath.Join(cacheDir, "go-build"),
		filepath.Join(cacheDir, "go-mod"),
		filepath.Join(cacheDir, "go"),
		filepath.Join(cacheDir, "xdg-cache"),
	}
}

func DetectJavaHome() string {
	if h := os.Getenv("DETENT_JAVA_HOME"); h != "" {
		return h
	}
	if h := os.Getenv("ORCHESTRATOR_JAVA_HOME"); h != "" {
		return h
	}
	cmd := exec.Command("/usr/libexec/java_home", "-v", "21")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/tmp"}
	if out, err := cmd.Output(); err == nil {
		p := strings.TrimSpace(string(out))
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
	}
	matches, _ := filepath.Glob("/Library/Java/JavaVirtualMachines/*21*/Contents/Home")
	if len(matches) > 0 {
		return matches[0]
	}
	return ""
}

// CacheEnv returns the cleared, cache-isolated environment used for
// verification commands.
func (s *Sandbox) CacheEnv() []string {
	env := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin:/usr/local/bin:/opt/homebrew/bin",
		"HOME=" + filepath.Join(s.CacheDir, "home"),
		"TMPDIR=" + s.TempDir,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"JAVA_TOOL_OPTIONS=-Djava.io.tmpdir=" + s.TempDir,
		"GOCACHE=" + filepath.Join(s.CacheDir, "go-build"),
		"GOMODCACHE=" + filepath.Join(s.CacheDir, "go-mod"),
		"GOPATH=" + filepath.Join(s.CacheDir, "go"),
		"GOTOOLCHAIN=local",
		"GOPROXY=off",
		"GOSUMDB=off",
		"XDG_CACHE_HOME=" + filepath.Join(s.CacheDir, "xdg-cache"),
		"XDG_CONFIG_HOME=" + filepath.Join(s.CacheDir, "home", ".config"),
	}
	if s.JavaHome != "" {
		env = append(env, "JAVA_HOME="+s.JavaHome)
	}
	return env
}

// RunVerify runs a verification command inside the OS sandbox with a cleared,
// cache-isolated environment.
func (s *Sandbox) RunVerify(ctx context.Context, timeout time.Duration, name string, args ...string) (Result, error) {
	cmdArgs := append([]string{"-p", s.Profile, name}, args...)
	runner := s.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	return runner.Run(ctx, Command{
		Name:    "/usr/bin/sandbox-exec",
		Args:    cmdArgs,
		Dir:     s.WorkspaceDir,
		Env:     s.CacheEnv(),
		Timeout: timeout,
	})
}

// Warm runs the configured warm-up command once, unsandboxed, on the
// unmodified baseline workspace.
func (s *Sandbox) Warm(ctx context.Context, timeout time.Duration, logPath string, argv []string) (Result, error) {
	if len(argv) == 0 {
		return Result{ExitCode: 0}, nil
	}
	cmd := Command{
		Name:    argv[0],
		Args:    argv[1:],
		Dir:     s.WorkspaceDir,
		Env:     s.CacheEnv(),
		Timeout: timeout,
	}
	runner := s.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	res, err := runner.Run(ctx, cmd)
	if err != nil {
		return res, err
	}
	if logPath != "" {
		_ = os.WriteFile(logPath, []byte("STDOUT:\n"+res.Stdout+"\nSTDERR:\n"+res.Stderr), 0o600)
	}
	return res, nil
}

func EnsureWithin(base, target string) error {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("path %q escapes %q", target, base)
	}
	return nil
}

var _ io.Writer = (*capBuffer)(nil)
