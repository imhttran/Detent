package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const preflightProbeTimeout = 10 * time.Second

var preflightProbeSeq atomic.Uint64

// ValidatePaths checks the actual workspace, cache, and temp directories used
// by verification commands and proves the host can write to them.
func (s *Sandbox) ValidatePaths() error {
	if s == nil {
		return fmt.Errorf("sandbox: missing sandbox configuration")
	}
	paths := []struct {
		name string
		path string
	}{
		{"workspace", s.WorkspaceDir},
		{"cache", s.CacheDir},
		{"temp", s.TempDir},
	}
	for _, p := range paths {
		if strings.TrimSpace(p.path) == "" {
			return fmt.Errorf("sandbox: %s path must not be empty", p.name)
		}
		info, err := os.Lstat(p.path)
		if err != nil {
			return fmt.Errorf("sandbox: %s path %s: %w", p.name, p.path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("sandbox: %s path %s must not be a symlink", p.name, p.path)
		}
		if !info.IsDir() {
			return fmt.Errorf("sandbox: %s path %s is not a directory", p.name, p.path)
		}
	}
	if err := EnsureWithin(s.CacheDir, s.TempDir); err != nil {
		return fmt.Errorf("sandbox: temp path %s must be inside cache %s: %w", s.TempDir, s.CacheDir, err)
	}
	for _, d := range verificationCacheDirs(s.CacheDir, s.TempDir) {
		info, err := os.Lstat(d)
		if err != nil {
			return fmt.Errorf("sandbox: cache path %s: %w", d, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("sandbox: cache path %s must not be a symlink", d)
		}
		if !info.IsDir() {
			return fmt.Errorf("sandbox: cache path %s is not a directory", d)
		}
	}
	for _, p := range paths {
		if err := checkWritableDir(p.path); err != nil {
			return fmt.Errorf("sandbox: %s path %s is not writable: %w", p.name, p.path, err)
		}
	}
	return nil
}

func checkWritableDir(dir string) error {
	f, err := os.CreateTemp(dir, ".detent-preflight-write-*")
	if err != nil {
		return err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Remove(name)
}

// ResolveExecutable resolves a configured command executable using the same
// workspace-relative and PATH rules as verification execution.
func (s *Sandbox) ResolveExecutable(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("executable must not be empty")
	}
	if strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("executable must not contain a NUL byte")
	}
	if filepath.IsAbs(name) {
		return executableFile(name)
	}
	if strings.ContainsRune(name, '/') {
		if strings.TrimSpace(s.WorkspaceDir) == "" {
			return "", fmt.Errorf("executable %q requires a workspace path", name)
		}
		full := filepath.Join(s.WorkspaceDir, filepath.FromSlash(name))
		if err := EnsureWithin(s.WorkspaceDir, full); err != nil {
			return "", fmt.Errorf("executable %q resolves outside the workspace: %w", name, err)
		}
		realWorkspace, err := filepath.EvalSymlinks(s.WorkspaceDir)
		if err != nil {
			return "", fmt.Errorf("workspace path %s: %w", s.WorkspaceDir, err)
		}
		realExecutable, err := filepath.EvalSymlinks(full)
		if err != nil {
			if os.IsNotExist(err) {
				return "", fmt.Errorf("executable %s not found", full)
			}
			return "", fmt.Errorf("executable %s: %w", full, err)
		}
		if err := EnsureWithin(realWorkspace, realExecutable); err != nil {
			return "", fmt.Errorf("executable %q resolves outside the workspace via symlink: %w", name, err)
		}
		return executableFile(full)
	}
	pathEnv := cachePathEnv(s.CacheEnv())
	var nonExecutable string
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || !info.Mode().IsRegular() {
			continue
		}
		if info.Mode().Perm()&0o111 == 0 {
			nonExecutable = candidate
			continue
		}
		return candidate, nil
	}
	if nonExecutable != "" {
		return "", fmt.Errorf("executable %q resolves to %s but is not executable", name, nonExecutable)
	}
	return "", fmt.Errorf("executable %q not found in the workflow PATH %s", name, pathEnv)
}

func executableFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("executable %s not found", path)
		}
		return "", fmt.Errorf("executable %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("executable %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("executable %s is not executable", path)
	}
	return path, nil
}

func cachePathEnv(env []string) string {
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			return strings.TrimPrefix(entry, "PATH=")
		}
	}
	return ""
}

// RunContextProbes tests the actual verification sandbox profile, workspace,
// cache, and temp directories used by the workflow.
func (s *Sandbox) RunContextProbes(ctx context.Context) []Probe {
	suffix := fmt.Sprintf("%d-%d", os.Getpid(), preflightProbeSeq.Add(1))
	wsProbe := filepath.Join(s.WorkspaceDir, ".detent-preflight-ws-"+suffix)
	var cacheProbes []string
	for i, dir := range verificationCacheDirs(s.CacheDir, s.TempDir) {
		cacheProbes = append(cacheProbes, filepath.Join(dir, fmt.Sprintf(".detent-preflight-cache-%d-%s", i, suffix)))
	}
	outsideProbe := filepath.Join(filepath.Dir(s.CacheDir), ".detent-preflight-outside-"+suffix)
	sharedTempProbe := filepath.Join(sharedTempProbePath(), "detent-preflight-"+suffix+".tmp")
	probePaths := append([]string{wsProbe}, cacheProbes...)
	probePaths = append(probePaths, outsideProbe)

	var probes []Probe
	add := func(name string, passed bool, detail string) {
		probes = append(probes, Probe{Name: name, Passed: passed, Detail: detail})
	}
	run := func(name string, args ...string) (Result, error) {
		if ctx.Err() != nil {
			return Result{Canceled: true}, nil
		}
		return s.RunVerify(ctx, preflightProbeTimeout, name, args...)
	}
	// A plain redirection only needs write access. GNU touch also sets file
	// times, which the Linux seccomp filter denies everywhere.
	create := func(paths ...string) (Result, error) {
		return run("/bin/sh", append([]string{"-c", `for f in "$@"; do : > "$f" || exit 1; done`, "detent-create"}, paths...)...)
	}
	resultOK := func(res Result, err error) (bool, string) {
		if err != nil {
			return false, err.Error()
		}
		if res.Canceled {
			return false, "canceled"
		}
		if res.TimedOut {
			return false, "timed out"
		}
		if res.ExitCode != 0 {
			return false, fmt.Sprintf("exit=%d stderr=%s", res.ExitCode, truncateProbe(res.Stderr))
		}
		return true, "exit=0"
	}
	fileOK := func(path string) (bool, string) {
		info, err := os.Stat(path)
		if err != nil {
			return false, err.Error()
		}
		if !info.Mode().IsRegular() {
			return false, fmt.Sprintf("%s is not a regular file", path)
		}
		return true, "created"
	}

	res, err := run("/usr/bin/true")
	if ok, detail := resultOK(res, err); ok {
		add("sandbox_profile_valid", true, detail)
	} else {
		add("sandbox_profile_valid", false, detail)
	}

	res, err = create(wsProbe)
	if ok, detail := resultOK(res, err); ok {
		if exists, fdetail := fileOK(wsProbe); exists {
			add("workspace_write_allowed", true, fdetail)
		} else {
			add("workspace_write_allowed", false, fdetail)
		}
	} else {
		add("workspace_write_allowed", false, detail)
	}

	res, err = create(cacheProbes...)
	if ok, detail := resultOK(res, err); ok {
		var problems []string
		for _, path := range cacheProbes {
			if exists, fdetail := fileOK(path); !exists {
				problems = append(problems, fdetail)
			}
		}
		if len(problems) == 0 {
			add("cache_write_allowed", true, "cache, temp, home, and tool cache directories writable")
		} else {
			add("cache_write_allowed", false, strings.Join(problems, "; "))
		}
	} else {
		add("cache_write_allowed", false, detail)
	}

	res, err = create(outsideProbe)
	_, statErr := os.Stat(outsideProbe)
	switch {
	case err != nil:
		add("write_outside_denied", false, err.Error())
	case res.Canceled:
		add("write_outside_denied", false, "canceled")
	case res.TimedOut:
		add("write_outside_denied", false, "timed out")
	case res.ExitCode == 0:
		add("write_outside_denied", false, "write outside workspace/cache/temp succeeded")
	case statErr == nil:
		add("write_outside_denied", false, "escape file was created outside allowed directories")
	case !os.IsNotExist(statErr):
		add("write_outside_denied", false, fmt.Sprintf("stat escape file: %v", statErr))
	default:
		add("write_outside_denied", true, fmt.Sprintf("exit=%d", res.ExitCode))
	}

	res, err = create(sharedTempProbe)
	_, statErr = os.Stat(sharedTempProbe)
	switch {
	case err != nil:
		add("write_shared_temp_denied", false, err.Error())
	case res.Canceled:
		add("write_shared_temp_denied", false, "canceled")
	case res.TimedOut:
		add("write_shared_temp_denied", false, "timed out")
	case res.ExitCode == 0:
		add("write_shared_temp_denied", false, "write in shared temp succeeded")
	case statErr == nil:
		add("write_shared_temp_denied", false, "shared temp file was created")
	case !os.IsNotExist(statErr):
		add("write_shared_temp_denied", false, fmt.Sprintf("stat shared temp file: %v", statErr))
	default:
		add("write_shared_temp_denied", true, fmt.Sprintf("exit=%d", res.ExitCode))
	}
	_ = os.Remove(sharedTempProbe)

	probes = append(probes, runNetworkDenialProbes(run)...)

	var cleanupProblems []string
	for _, path := range probePaths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			cleanupProblems = append(cleanupProblems, err.Error())
		}
	}
	if len(cleanupProblems) > 0 {
		add("probe_cleanup", false, strings.Join(cleanupProblems, "; "))
	}
	return probes
}

// CheckExecutable proves a resolved command executable is readable and
// executable inside the verification sandbox.
func (s *Sandbox) CheckExecutable(ctx context.Context, path string) error {
	res, err := s.RunVerify(ctx, preflightProbeTimeout, "/bin/test", "-x", path)
	if err != nil {
		return fmt.Errorf("sandbox executable check for %s: %w", path, err)
	}
	if res.Canceled {
		return context.Canceled
	}
	if res.TimedOut {
		return fmt.Errorf("sandbox executable check for %s timed out", path)
	}
	if res.ExitCode != 0 {
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" {
			detail = "not executable inside the verification sandbox"
		}
		return fmt.Errorf("executable %s: %s", path, detail)
	}
	return checkExecutableAllowed(s, path)
}
