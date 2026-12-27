package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Sandbox runs verification commands inside the platform verification
// isolation boundary.
type Sandbox struct {
	WorkspaceDir string
	CacheDir     string
	TempDir      string
	Profile      string
	Runner       Runner
	JavaHome     string
}

// SandboxProfile returns the platform-specific sandbox policy for the given
// workspace, cache, and temp roots: a Seatbelt profile on macOS and an
// allowlist specification on Linux.
func SandboxProfile(workspaceDir, cacheDir, tempDir string) string {
	return sandboxProfileFor(workspaceDir, cacheDir, tempDir)
}

// SandboxProfileDigest hashes the platform backend and canonical policy
// template, independent of workflow-specific paths, for preflight keying.
func SandboxProfileDigest() string {
	return DiffHash([]byte(sandboxBackendID() + "\n" + SandboxProfile("/WORKSPACE", "/CACHE", "/TEMP")))
}

// SandboxSupported reports whether the current host can enforce the
// verification sandbox. Unsupported hosts and kernels fail closed with an
// actionable error.
func SandboxSupported() error {
	return sandboxSupported()
}

// SandboxCommandParts returns the sandbox profile and effective target command
// of a wrapped verification command.
func SandboxCommandParts(cmd Command) (profile, name string, args []string, err error) {
	return sandboxCommandParts(cmd)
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
	for _, pattern := range []string{"/Library/Java/JavaVirtualMachines/*21*/Contents/Home", "/usr/lib/jvm/*21*"} {
		matches, _ := filepath.Glob(pattern)
		for _, p := range matches {
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				return p
			}
		}
	}
	return ""
}

// CacheEnv returns the cleared, cache-isolated environment used for
// verification commands.
func (s *Sandbox) CacheEnv() []string {
	env := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin:/usr/local/bin:/usr/local/go/bin:/opt/homebrew/bin",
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
	cmd, err := sandboxWrappedCommand(s.Profile, s.CacheEnv(), name, args...)
	if err != nil {
		return Result{}, err
	}
	cmd.Dir = s.WorkspaceDir
	cmd.Timeout = timeout
	runner := s.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	return runner.Run(ctx, cmd)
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
