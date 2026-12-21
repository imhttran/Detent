// Package workspace manages the isolated Git-backed copy of the repository,
// deterministic policy checks, sandboxed verification, and approved apply.
package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type Workspace struct {
	RepoRoot string
	VarRoot  string
	ID       string
	Dir      string
	GitDir   string
	CacheDir string
	Baseline string
}

func pathsFor(varRoot, id string) (dir, gitDir, cacheDir string) {
	return filepath.Join(varRoot, "workspaces", id),
		filepath.Join(varRoot, "workspaces", id+".git"),
		filepath.Join(varRoot, "cache", id)
}

func Create(repoRoot, varRoot, id string) (*Workspace, error) {
	dir, gitDir, cacheDir := pathsFor(varRoot, id)
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("workspace: %s already exists", dir)
	}
	if err := checkTarget(repoRoot, varRoot); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("workspace: create dir: %w", err)
	}
	files, err := listSourceFiles(repoRoot)
	if err != nil {
		return nil, err
	}
	for _, rel := range files {
		// Target-committed Claude settings can declare hooks and permission
		// grants that would run outside provider confinement.
		if isClaudeSettings(rel) {
			continue
		}
		// Listed as an entry, .claude is a file or symlink that could smuggle
		// settings past the exclusion above.
		if strings.EqualFold(rel, ".claude") {
			return nil, fmt.Errorf("workspace: target .claude must be a real directory, not a file or symlink")
		}
		if err := copyEntry(repoRoot, dir, rel); err != nil {
			return nil, err
		}
	}
	w := &Workspace{RepoRoot: repoRoot, VarRoot: varRoot, ID: id, Dir: dir, GitDir: gitDir, CacheDir: cacheDir}
	if err := w.initGit(); err != nil {
		return nil, err
	}
	base, err := w.git("rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("workspace: baseline rev-parse: %w", err)
	}
	w.Baseline = strings.TrimSpace(base)
	return w, nil
}

func isClaudeSettings(rel string) bool {
	return strings.EqualFold(rel, ".claude/settings.json") || strings.EqualFold(rel, ".claude/settings.local.json")
}

// checkTopLevel rejects a target that is a subdirectory of a Git repository:
// `git apply` silently skips patch paths there.
func checkTopLevel(repoRoot string) error {
	cmd := exec.Command("git", "-C", repoRoot, "rev-parse", "--show-prefix")
	cmd.Env = gitBaseEnv()
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("workspace: %s is not a Git repository: %w", repoRoot, err)
	}
	if strings.TrimSpace(string(out)) != "" {
		return fmt.Errorf("workspace: %s must be the top level of its Git repository", repoRoot)
	}
	return nil
}

func checkTarget(repoRoot, varRoot string) error {
	if err := checkTopLevel(repoRoot); err != nil {
		return err
	}
	rel, err := filepath.Rel(repoRoot, varRoot)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil // runtime state lives outside the target
	}
	cmd := exec.Command("git", "-C", repoRoot, "check-ignore", "-q", filepath.Join(rel, "probe"))
	cmd.Env = gitBaseEnv()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("workspace: add %s/ to the target .gitignore; Detent writes runtime state there", filepath.ToSlash(rel))
	}
	return nil
}

func listSourceFiles(repoRoot string) ([]string, error) {
	cmd := exec.Command("git", "-C", repoRoot, "ls-files", "-co", "--exclude-standard", "-z")
	cmd.Env = gitBaseEnv()
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("workspace: list source files: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	raw := strings.Split(out.String(), "\x00")
	var files []string
	for _, p := range raw {
		if p == "" {
			continue
		}
		clean := filepath.Clean(filepath.FromSlash(p))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("workspace: unsafe source path %q", p)
		}
		files = append(files, p)
	}
	sort.Strings(files)
	return files, nil
}

func copyEntry(repoRoot, destRoot, rel string) error {
	src := filepath.Join(repoRoot, filepath.FromSlash(rel))
	info, err := os.Lstat(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // deleted in the working tree
		}
		return fmt.Errorf("workspace: stat %s: %w", rel, err)
	}
	dst := filepath.Join(destRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("workspace: mkdir for %s: %w", rel, err)
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return fmt.Errorf("workspace: readlink %s: %w", rel, err)
		}
		if err := os.Symlink(target, dst); err != nil {
			return fmt.Errorf("workspace: symlink %s: %w", rel, err)
		}
	case info.IsDir():
		return nil
	case info.Mode().IsRegular():
		if err := copyFile(src, dst, info.Mode().Perm()); err != nil {
			return fmt.Errorf("workspace: copy %s: %w", rel, err)
		}
	default:
		return fmt.Errorf("workspace: unsupported file type for %s", rel)
	}
	return nil
}

func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, perm)
}

func gitBaseEnv() []string {
	return []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	}
}

func (w *Workspace) gitArgs(args ...string) []string {
	base := []string{
		"--git-dir=" + w.GitDir,
		"--work-tree=" + w.Dir,
		"-c", "user.name=detent",
		"-c", "user.email=detent@localhost",
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "commit.gpgsign=false",
		"-c", "core.autocrlf=false",
	}
	return append(base, args...)
}

func (w *Workspace) git(args ...string) (string, error) {
	// A nested repository carries its own config (for example clean filters)
	// that Git would execute outside the sandbox.
	_, nested, err := w.controlFiles()
	if err != nil {
		return "", err
	}
	if len(nested) > 0 {
		return "", fmt.Errorf("git %s: refusing to run with nested Git repository %s", strings.Join(args, " "), nested[0])
	}
	cmd := exec.Command("git", w.gitArgs(args...)...)
	cmd.Env = gitBaseEnv()
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// controlFiles walks the workspace for .gitignore files (path to content
// digest) and nested .git entries.
// ponytail: full walk before every Git command; cache if large trees get slow.
func (w *Workspace) controlFiles() (ignore map[string]string, nested []string, err error) {
	ignore = map[string]string{}
	err = filepath.WalkDir(w.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(w.Dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case strings.EqualFold(d.Name(), ".git"):
			if rel != ".git" {
				nested = append(nested, rel)
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
		case strings.EqualFold(d.Name(), ".gitignore") && !d.IsDir():
			var data []byte
			if d.Type()&fs.ModeSymlink != 0 {
				target, err := os.Readlink(p)
				if err != nil {
					return err
				}
				data = []byte("symlink:" + target)
			} else if data, err = os.ReadFile(p); err != nil {
				return err
			}
			ignore[rel] = DiffHash(data)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("workspace: scan: %w", err)
	}
	return ignore, nested, nil
}

// RemovePlantedSettings deletes Claude settings that appeared in the workspace
// (verification code can write them; Git ignore rules can hide them) and returns
// what it removed. Loading them would run hooks outside provider confinement.
func (w *Workspace) RemovePlantedSettings() ([]string, error) {
	candidates := []string{".claude/settings.json", ".claude/settings.local.json"}
	info, err := os.Lstat(filepath.Join(w.Dir, ".claude"))
	switch {
	case os.IsNotExist(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("workspace: inspect .claude: %w", err)
	case !info.IsDir():
		candidates = []string{".claude"}
	}
	var removed []string
	for _, rel := range candidates {
		full := filepath.Join(w.Dir, filepath.FromSlash(rel))
		if _, err := os.Lstat(full); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("workspace: inspect %s: %w", rel, err)
		}
		if err := os.RemoveAll(full); err != nil {
			return nil, fmt.Errorf("workspace: remove %s: %w", rel, err)
		}
		removed = append(removed, rel)
	}
	return removed, nil
}

// NestedRepos lists .git entries below the workspace root.
func (w *Workspace) NestedRepos() ([]string, error) {
	_, nested, err := w.controlFiles()
	return nested, err
}

// IgnoreRules snapshots every .gitignore file in the workspace.
func (w *Workspace) IgnoreRules() (map[string]string, error) {
	ignore, _, err := w.controlFiles()
	return ignore, err
}

// RemoveNewIgnoreRules deletes .gitignore files added or changed since the
// snapshot, so files they hid become visible to Git again, and returns them.
func (w *Workspace) RemoveNewIgnoreRules(before map[string]string) ([]string, error) {
	after, err := w.IgnoreRules()
	if err != nil {
		return nil, err
	}
	var changed []string
	for rel, digest := range after {
		if before[rel] == digest {
			continue
		}
		if err := os.Remove(filepath.Join(w.Dir, filepath.FromSlash(rel))); err != nil {
			return nil, fmt.Errorf("workspace: remove %s: %w", rel, err)
		}
		changed = append(changed, rel)
	}
	sort.Strings(changed)
	return changed, nil
}

// Open reattaches to an existing isolated workspace.
func Open(repoRoot, varRoot, id, baseline string) (*Workspace, error) {
	dir, gitDir, cacheDir := pathsFor(varRoot, id)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("workspace: open %s: %w", dir, err)
	}
	w := &Workspace{RepoRoot: repoRoot, VarRoot: varRoot, ID: id, Dir: dir, GitDir: gitDir, CacheDir: cacheDir, Baseline: baseline}
	if w.Baseline == "" {
		out, err := w.git("rev-list", "--max-parents=0", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("workspace: resolve baseline: %w", err)
		}
		w.Baseline = strings.TrimSpace(strings.Split(out, "\n")[0])
	}
	return w, nil
}

func (w *Workspace) TrackedFiles() ([]string, error) {
	out, err := w.git("ls-files", "-z")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			files = append(files, filepath.ToSlash(p))
		}
	}
	sort.Strings(files)
	return files, nil
}

func (w *Workspace) LogSummary() (string, error) {
	return w.git("log", "--oneline", "--no-decorate", w.Baseline+"..HEAD")
}

func (w *Workspace) DiffStat() (string, error) {
	return w.git("diff", "--stat", w.Baseline, "HEAD")
}

func (w *Workspace) initGit() error {
	if err := os.MkdirAll(filepath.Dir(w.GitDir), 0o755); err != nil {
		return fmt.Errorf("workspace: create git parent: %w", err)
	}
	cmd := exec.Command("git", "init", "-b", "main", "--separate-git-dir", w.GitDir, w.Dir)
	cmd.Env = gitBaseEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("workspace: git init: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if _, err := w.git("add", "-A"); err != nil {
		return fmt.Errorf("workspace: stage baseline: %w", err)
	}
	if _, err := w.git("commit", "--allow-empty", "-m", "baseline"); err != nil {
		return fmt.Errorf("workspace: baseline commit: %w", err)
	}
	return nil
}

func (w *Workspace) GitDirPathExists() bool {
	_, err := os.Stat(w.GitDir)
	return err == nil
}

// Clean restores the workspace to its last checkpoint and removes untracked
// non-ignored files.
func (w *Workspace) Clean() error {
	if err := w.removeNestedRepos(); err != nil {
		return err
	}
	if _, err := w.git("reset", "--hard", "HEAD"); err != nil {
		return err
	}
	if _, err := w.git("clean", "-fd"); err != nil {
		return err
	}
	return nil
}

func (w *Workspace) removeNestedRepos() error {
	nested, err := w.NestedRepos()
	if err != nil {
		return err
	}
	for _, rel := range nested {
		if err := os.RemoveAll(filepath.Join(w.Dir, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("workspace: remove nested repository %s: %w", rel, err)
		}
	}
	return nil
}

// Dirty reports whether the workspace has non-ignored changes. A nested
// repository counts as dirty without running Git.
func (w *Workspace) Dirty() (bool, error) {
	nested, err := w.NestedRepos()
	if err != nil {
		return false, err
	}
	if len(nested) > 0 {
		return true, nil
	}
	out, err := w.git("status", "--porcelain=v1", "-z")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(strings.ReplaceAll(out, "\x00", "")) != "", nil
}

// StageAll stages all non-ignored changes including untracked files.
func (w *Workspace) StageAll() error {
	_, err := w.git("add", "-A")
	return err
}

// StagedPaths returns changed paths with renames disabled.
func (w *Workspace) StagedPaths() ([]string, error) {
	out, err := w.git("diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, filepath.ToSlash(p))
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// StagedDiff returns the staged patch.
func (w *Workspace) StagedDiff() ([]byte, error) {
	out, err := w.git("diff", "--cached", "--binary", "--no-renames", "--no-color")
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// StagedScanDiff renders every staged change as text so binary-looking files
// cannot hide content from the secret scan.
func (w *Workspace) StagedScanDiff() ([]byte, error) {
	out, err := w.git("diff", "--cached", "--text", "--no-textconv", "--no-ext-diff", "--no-renames", "--no-color")
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// CumulativeDiff returns the baseline-to-HEAD patch.
func (w *Workspace) CumulativeDiff() ([]byte, error) {
	out, err := w.git("diff", "--binary", "--no-renames", "--no-color", w.Baseline, "HEAD")
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// Checkpoint commits exactly the staged (already policy-checked) index and
// returns the new commit hash. It never stages.
func (w *Workspace) Checkpoint(message string) (string, error) {
	if _, err := w.git("commit", "--allow-empty", "-m", message); err != nil {
		return "", err
	}
	out, err := w.git("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ResetTo restores the workspace to a specific commit, discarding tracked and
// untracked non-ignored changes.
func (w *Workspace) ResetTo(commit string) error {
	if err := w.removeNestedRepos(); err != nil {
		return err
	}
	if _, err := w.git("reset", "--hard", commit); err != nil {
		return err
	}
	if _, err := w.git("clean", "-fd"); err != nil {
		return err
	}
	return nil
}

// DiffHash hashes a patch deterministically.
func DiffHash(diff []byte) string {
	sum := sha256.Sum256(diff)
	return hex.EncodeToString(sum[:])
}

// SourceFingerprint hashes all non-ignored working-tree files and symlinks in
// the source repository.
func SourceFingerprint(repoRoot string) (string, error) {
	files, err := listSourceFiles(repoRoot)
	if err != nil {
		return "", fmt.Errorf("fingerprint: %w", err)
	}
	h := sha256.New()
	for _, rel := range files {
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", fmt.Errorf("fingerprint: stat %s: %w", rel, err)
		}
		fmt.Fprintf(h, "path\x00%s\x00", rel)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return "", fmt.Errorf("fingerprint: readlink %s: %w", rel, err)
			}
			fmt.Fprintf(h, "link\x00%s\x00", target)
		case info.Mode().IsRegular():
			data, err := os.ReadFile(full)
			if err != nil {
				return "", fmt.Errorf("fingerprint: read %s: %w", rel, err)
			}
			sum := sha256.Sum256(data)
			fmt.Fprintf(h, "file\x00%o\x00%d\x00%s\x00", info.Mode().Perm(), len(data), hex.EncodeToString(sum[:]))
		default:
			fmt.Fprintf(h, "other\x00%o\x00", info.Mode())
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Apply applies the baseline-to-HEAD patch to the source repository without
// committing or staging. It refuses when the source has changed since start.
func Apply(w *Workspace, expectedFingerprint string) error {
	if err := checkTopLevel(w.RepoRoot); err != nil {
		return err
	}
	current, err := SourceFingerprint(w.RepoRoot)
	if err != nil {
		return err
	}
	if expectedFingerprint != "" && current != expectedFingerprint {
		return fmt.Errorf("apply: source repository changed since workflow start; refusing to apply")
	}
	patch, err := w.CumulativeDiff()
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(patch)) == 0 {
		return nil
	}
	if err := gitApply(w.RepoRoot, patch, true); err != nil {
		return fmt.Errorf("apply: patch does not apply cleanly: %w", err)
	}
	if err := gitApply(w.RepoRoot, patch, false); err != nil {
		return fmt.Errorf("apply: git apply failed: %w", err)
	}
	return nil
}

func gitApply(repoRoot string, patch []byte, checkOnly bool) error {
	args := []string{"-C", repoRoot, "apply", "--whitespace=nowarn", "--binary"}
	if checkOnly {
		args = append(args, "--check")
	}
	args = append(args, "-")
	cmd := exec.Command("git", args...)
	cmd.Env = gitBaseEnv()
	cmd.Stdin = bytes.NewReader(patch)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
