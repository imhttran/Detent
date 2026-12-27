package workspace

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxChangeFiles      = 1000
	maxChangeFileBytes  = 50 << 20
	maxChangeTotalBytes = 200 << 20
)

// Change is one baseline-to-HEAD file change in an isolated workspace. Content
// is the final file content (or symlink target) and is nil for a deletion.
type Change struct {
	Path    string
	Mode    string
	Content []byte
	Deleted bool
}

func validObjectID(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// SourceHead resolves the target repository's HEAD commit identity.
func SourceHead(repoRoot string) (string, error) {
	if err := checkTopLevel(repoRoot); err != nil {
		return "", err
	}
	cmd := exec.Command("git", "-C", repoRoot, "-c", "core.fsmonitor=false", "rev-parse", "--verify", "HEAD^{commit}")
	cmd.Env = gitBaseEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("workspace: resolve source HEAD: %w", err)
	}
	head := strings.TrimSpace(string(out))
	if !validObjectID(head) {
		return "", fmt.Errorf("workspace: invalid source HEAD %q", head)
	}
	return head, nil
}

func checkRelativeWorkspacePath(rel string) error {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return fmt.Errorf("workspace: invalid changed path %q", rel)
	}
	if path.IsAbs(rel) || path.Clean(rel) != rel || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("workspace: unsafe changed path %q", rel)
	}
	return nil
}

// ApprovedChanges returns the workspace's baseline-to-HEAD changes with final
// file content and Git mode so they can be delivered to a pull request.
func (w *Workspace) ApprovedChanges() ([]Change, error) {
	out, err := w.git("diff", "--name-status", "--no-renames", "-z", w.Baseline, "HEAD")
	if err != nil {
		return nil, err
	}
	out = strings.TrimSuffix(out, "\x00")
	if out == "" {
		return nil, nil
	}
	fields := strings.Split(out, "\x00")
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("workspace: malformed name-status output: %d fields", len(fields))
	}
	var changes []Change
	var total int64
	for i := 0; i < len(fields); i += 2 {
		status := fields[i]
		rel := fields[i+1]
		if err := checkRelativeWorkspacePath(rel); err != nil {
			return nil, err
		}
		if len(changes) >= maxChangeFiles {
			return nil, fmt.Errorf("workspace: change set exceeds %d files", maxChangeFiles)
		}
		change := Change{Path: rel}
		switch status {
		case "D":
			mode, err := w.baselineMode(rel)
			if err != nil {
				return nil, err
			}
			change.Mode = mode
			change.Deleted = true
		case "A", "M", "T":
			full := filepath.Join(w.Dir, filepath.FromSlash(rel))
			info, err := os.Lstat(full)
			if err != nil {
				return nil, fmt.Errorf("workspace: stat changed file %s: %w", rel, err)
			}
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				target, err := os.Readlink(full)
				if err != nil {
					return nil, fmt.Errorf("workspace: readlink changed file %s: %w", rel, err)
				}
				change.Mode = "120000"
				change.Content = []byte(target)
			case info.Mode().IsRegular():
				if info.Size() > maxChangeFileBytes {
					return nil, fmt.Errorf("workspace: changed file %s exceeds %d bytes", rel, maxChangeFileBytes)
				}
				data, err := os.ReadFile(full)
				if err != nil {
					return nil, fmt.Errorf("workspace: read changed file %s: %w", rel, err)
				}
				total += int64(len(data))
				if total > maxChangeTotalBytes {
					return nil, fmt.Errorf("workspace: change set exceeds %d bytes", maxChangeTotalBytes)
				}
				change.Mode = "100644"
				if info.Mode().Perm()&0o111 != 0 {
					change.Mode = "100755"
				}
				change.Content = data
			default:
				return nil, fmt.Errorf("workspace: unsupported changed file type for %s", rel)
			}
		default:
			return nil, fmt.Errorf("workspace: unsupported change status %q for %s", status, rel)
		}
		changes = append(changes, change)
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes, nil
}

type treeEntry struct {
	mode string
	typ  string
	sha  string
}

func (w *Workspace) baselineMode(rel string) (string, error) {
	entries, err := w.treeEntries(w.Baseline, []string{rel})
	if err != nil {
		return "", err
	}
	if entry, ok := entries[rel]; ok && entry.mode != "" {
		return entry.mode, nil
	}
	return "100644", nil
}

func parseTreeEntries(out string) (map[string]treeEntry, error) {
	entries := map[string]treeEntry{}
	for _, record := range strings.Split(out, "\x00") {
		if record == "" {
			continue
		}
		meta, rel, ok := strings.Cut(record, "\t")
		if !ok || rel == "" {
			return nil, fmt.Errorf("workspace: malformed ls-tree entry %q", record)
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return nil, fmt.Errorf("workspace: malformed ls-tree metadata %q", meta)
		}
		entries[rel] = treeEntry{mode: fields[0], typ: fields[1], sha: fields[2]}
	}
	return entries, nil
}

func chunkPaths(paths []string, size int) [][]string {
	var out [][]string
	for len(paths) > 0 {
		n := size
		if len(paths) < n {
			n = len(paths)
		}
		out = append(out, paths[:n])
		paths = paths[n:]
	}
	return out
}

func (w *Workspace) treeEntries(commit string, paths []string) (map[string]treeEntry, error) {
	entries := map[string]treeEntry{}
	for _, chunk := range chunkPaths(paths, 100) {
		args := append([]string{"--literal-pathspecs", "ls-tree", "-z", commit, "--"}, chunk...)
		out, err := w.git(args...)
		if err != nil {
			return nil, err
		}
		batch, err := parseTreeEntries(out)
		if err != nil {
			return nil, err
		}
		for rel, entry := range batch {
			entries[rel] = entry
		}
	}
	return entries, nil
}

func sourceTreeEntries(repoRoot, commit string, paths []string) (map[string]treeEntry, error) {
	entries := map[string]treeEntry{}
	for _, chunk := range chunkPaths(paths, 100) {
		args := []string{"-C", repoRoot, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "--literal-pathspecs", "ls-tree", "-z", commit, "--"}
		args = append(args, chunk...)
		cmd := exec.Command("git", args...)
		cmd.Env = gitBaseEnv()
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("workspace: list source tree: %w", err)
		}
		batch, err := parseTreeEntries(string(out))
		if err != nil {
			return nil, err
		}
		for rel, entry := range batch {
			entries[rel] = entry
		}
	}
	return entries, nil
}

func (w *Workspace) commitDiffPaths() ([]string, error) {
	out, err := w.git("diff", "--name-only", "--no-renames", "-z", w.Baseline, "HEAD")
	if err != nil {
		return nil, err
	}
	out = strings.TrimSuffix(out, "\x00")
	if out == "" {
		return nil, nil
	}
	paths := strings.Split(out, "\x00")
	for _, rel := range paths {
		if err := checkRelativeWorkspacePath(rel); err != nil {
			return nil, err
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// VerifyBaselineMatchesSource checks that the target repository HEAD has the
// same pre-change content as the workflow's owned baseline on every changed
// path. This guarantees a commit created from the workspace changes contains
// exactly the approved diff relative to the target baseline.
func (w *Workspace) VerifyBaselineMatchesSource(repoRoot string) error {
	if err := checkTopLevel(repoRoot); err != nil {
		return err
	}
	paths, err := w.commitDiffPaths()
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	baseline, err := w.treeEntries(w.Baseline, paths)
	if err != nil {
		return err
	}
	source, err := sourceTreeEntries(repoRoot, "HEAD", paths)
	if err != nil {
		return err
	}
	var mismatched []string
	for _, rel := range paths {
		if baseline[rel] != source[rel] {
			mismatched = append(mismatched, rel)
		}
	}
	sort.Strings(mismatched)
	if len(mismatched) > 0 {
		return fmt.Errorf("workspace: source HEAD differs from workflow baseline on changed paths %s; commit or discard pre-existing changes and start a fresh workflow", strings.Join(mismatched, ", "))
	}
	return nil
}

// RemoteRepository resolves the target repository's origin remote to a GitHub
// owner/repo identifier. It accepts credential-free HTTPS, SSH, and SCP-style
// GitHub URLs and rejects other hosts, credentials, and query strings.
func RemoteRepository(repoRoot string) (string, error) {
	list := exec.Command("git", "-C", repoRoot, "remote")
	list.Env = gitBaseEnv()
	out, err := list.Output()
	if err != nil {
		return "", fmt.Errorf("workspace: list remotes: %w", err)
	}
	hasOrigin := false
	for _, name := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.TrimSpace(name) == "origin" {
			hasOrigin = true
			break
		}
	}
	if !hasOrigin {
		return "", nil
	}
	cmd := exec.Command("git", "-C", repoRoot, "remote", "get-url", "origin")
	cmd.Env = gitBaseEnv()
	out, err = cmd.Output()
	if err != nil {
		return "", fmt.Errorf("workspace: resolve origin remote: %w", err)
	}
	return parseGitHubRemote(strings.TrimSpace(string(out)))
}

func parseGitHubRemote(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("workspace: origin remote is empty")
	}
	normalize := func(owner, repo string) (string, error) {
		repo = strings.TrimSuffix(repo, ".git")
		repo = strings.TrimSuffix(repo, "/")
		if owner == "" || repo == "" || strings.ContainsAny(owner, "/\\") || strings.ContainsAny(repo, "/\\") {
			return "", fmt.Errorf("workspace: unsupported GitHub origin remote")
		}
		return owner + "/" + repo, nil
	}
	if strings.HasPrefix(raw, "git@github.com:") {
		rest := strings.TrimPrefix(raw, "git@github.com:")
		parts := strings.Split(rest, "/")
		if len(parts) != 2 {
			return "", fmt.Errorf("workspace: unsupported GitHub origin remote")
		}
		return normalize(parts[0], parts[1])
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("workspace: unsupported origin remote")
	}
	if u.Host != "github.com" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("workspace: origin remote is not a GitHub URL")
	}
	if u.Scheme == "https" {
		if u.User != nil {
			return "", fmt.Errorf("workspace: origin remote must not contain credentials")
		}
	} else if u.Scheme == "ssh" {
		if u.User == nil || u.User.Username() != "git" {
			return "", fmt.Errorf("workspace: unsupported SSH origin remote user")
		}
		if _, hasPassword := u.User.Password(); hasPassword {
			return "", fmt.Errorf("workspace: origin remote must not contain credentials")
		}
	} else {
		return "", fmt.Errorf("workspace: origin remote must use HTTPS or SSH")
	}
	rest := strings.TrimPrefix(u.Path, "/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return "", fmt.Errorf("workspace: unsupported GitHub origin remote path")
	}
	return normalize(parts[0], parts[1])
}
