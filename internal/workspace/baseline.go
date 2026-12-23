package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// SourceBaselineVersion is the current persisted baseline-record schema.
const SourceBaselineVersion = 1

// Entry describes one non-ignored path in a source baseline snapshot.
type Entry struct {
	Kind   string `json:"kind"` // file, symlink, or other
	Mode   uint32 `json:"mode,omitempty"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Link   string `json:"link,omitempty"`
}

// Snapshot is the immutable manifest of the target source tree captured when
// a workflow starts. Its fingerprint is the workflow's baseline identity.
type Snapshot struct {
	Entries map[string]Entry
}

// SourceBaseline is the per-workflow baseline record persisted outside the
// mutable workspace. WorkflowID owns the record and its snapshot.
type SourceBaseline struct {
	Version           int              `json:"version"`
	WorkflowID        string           `json:"workflow_id"`
	Identity          string           `json:"identity"`
	WorkspaceBaseline string           `json:"workspace_baseline"`
	CreatedAt         time.Time        `json:"created_at"`
	Entries           map[string]Entry `json:"entries"`
}

// SourceSnapshot captures all non-ignored working-tree files and symlinks in
// the source repository. Deleted tracked paths are omitted, matching the
// existing fingerprint semantics.
func SourceSnapshot(repoRoot string) (Snapshot, error) {
	files, err := listSourceFiles(repoRoot)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w", err)
	}
	entries := make(map[string]Entry, len(files))
	for _, rel := range files {
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return Snapshot{}, fmt.Errorf("snapshot: stat %s: %w", rel, err)
		}
		var entry Entry
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return Snapshot{}, fmt.Errorf("snapshot: readlink %s: %w", rel, err)
			}
			entry = Entry{Kind: "symlink", Link: target}
		case info.Mode().IsRegular():
			data, err := os.ReadFile(full)
			if err != nil {
				return Snapshot{}, fmt.Errorf("snapshot: read %s: %w", rel, err)
			}
			sum := sha256.Sum256(data)
			entry = Entry{
				Kind:   "file",
				Mode:   uint32(info.Mode().Perm()),
				Size:   int64(len(data)),
				SHA256: hex.EncodeToString(sum[:]),
			}
		default:
			entry = Entry{Kind: "other", Mode: uint32(info.Mode())}
		}
		entries[rel] = entry
	}
	return Snapshot{Entries: entries}, nil
}

// Fingerprint returns the canonical SHA-256 identity of the snapshot. It is
// byte-compatible with the previous whole-tree SourceFingerprint format so
// legacy states keep their recorded identity.
func (s Snapshot) Fingerprint() string {
	paths := make([]string, 0, len(s.Entries))
	for rel := range s.Entries {
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, rel := range paths {
		e := s.Entries[rel]
		fmt.Fprintf(h, "path\x00%s\x00", rel)
		switch e.Kind {
		case "symlink":
			fmt.Fprintf(h, "link\x00%s\x00", e.Link)
		case "file":
			fmt.Fprintf(h, "file\x00%o\x00%d\x00%s\x00", fs.FileMode(e.Mode), e.Size, e.SHA256)
		case "other":
			fmt.Fprintf(h, "other\x00%o\x00", fs.FileMode(e.Mode))
		default:
			fmt.Fprintf(h, "invalid\x00%s\x00%o\x00%d\x00%s\x00%s\x00", e.Kind, fs.FileMode(e.Mode), e.Size, e.SHA256, e.Link)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ChangedPaths returns sorted paths whose presence, type, mode, size, or
// content differs between s and other.
func (s Snapshot) ChangedPaths(other Snapshot) []string {
	seen := make(map[string]struct{}, len(s.Entries)+len(other.Entries))
	for rel := range s.Entries {
		seen[rel] = struct{}{}
	}
	for rel := range other.Entries {
		seen[rel] = struct{}{}
	}
	var changed []string
	for rel := range seen {
		if s.Entries[rel] != other.Entries[rel] {
			changed = append(changed, rel)
		}
	}
	sort.Strings(changed)
	return changed
}

// NewSourceBaseline builds an owned baseline record for a workflow.
func NewSourceBaseline(workflowID, workspaceBaseline string, snapshot Snapshot, now time.Time) SourceBaseline {
	return SourceBaseline{
		Version:           SourceBaselineVersion,
		WorkflowID:        workflowID,
		Identity:          snapshot.Fingerprint(),
		WorkspaceBaseline: workspaceBaseline,
		CreatedAt:         now.UTC(),
		Entries:           snapshot.Entries,
	}
}

// Snapshot returns the baseline manifest as a comparable SourceSnapshot.
func (b SourceBaseline) Snapshot() Snapshot {
	return Snapshot{Entries: b.Entries}
}

// Validate checks the record's schema, ownership, identity, and manifest
// integrity. Any mismatch fails closed.
func (b SourceBaseline) Validate(workflowID, identity, workspaceBaseline string) error {
	if b.Version != SourceBaselineVersion {
		return fmt.Errorf("baseline: unsupported schema version %d", b.Version)
	}
	if b.WorkflowID == "" || b.WorkflowID != workflowID {
		return fmt.Errorf("baseline: owner %q does not match workflow %q", b.WorkflowID, workflowID)
	}
	if b.Identity == "" || b.Identity != identity {
		return fmt.Errorf("baseline: identity %q does not match saved source fingerprint %q", b.Identity, identity)
	}
	if b.WorkspaceBaseline == "" || b.WorkspaceBaseline != workspaceBaseline {
		return fmt.Errorf("baseline: workspace baseline %q does not match saved baseline %q", b.WorkspaceBaseline, workspaceBaseline)
	}
	if b.Entries == nil {
		return fmt.Errorf("baseline: missing entry manifest")
	}
	for rel, entry := range b.Entries {
		if rel == "" || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "/") || path.IsAbs(rel) {
			return fmt.Errorf("baseline: invalid source path %q", rel)
		}
		clean := path.Clean(rel)
		if clean != rel || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("baseline: invalid source path %q", rel)
		}
		switch entry.Kind {
		case "file":
			if len(entry.SHA256) != sha256.Size*2 {
				return fmt.Errorf("baseline: invalid file digest for %s", rel)
			}
		case "symlink", "other":
		default:
			return fmt.Errorf("baseline: invalid entry kind %q for %s", entry.Kind, rel)
		}
	}
	if got := b.Snapshot().Fingerprint(); got != b.Identity {
		return fmt.Errorf("baseline: manifest fingerprint %s does not match identity %s", got, b.Identity)
	}
	return nil
}

// WriteSourceBaseline atomically writes a baseline record with owner-only
// permissions.
func WriteSourceBaseline(path string, b SourceBaseline) error {
	if err := b.Validate(b.WorkflowID, b.Identity, b.WorkspaceBaseline); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("baseline: create dir: %w", err)
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return fmt.Errorf("baseline: marshal: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".baseline-*.tmp")
	if err != nil {
		return fmt.Errorf("baseline: temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("baseline: chmod temp: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("baseline: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("baseline: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("baseline: close temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("baseline: rename: %w", err)
	}
	return nil
}

// ReadSourceBaseline reads and structurally validates a baseline record.
// Callers must still verify that the record matches the loaded workflow state.
func ReadSourceBaseline(path string) (*SourceBaseline, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("baseline: read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var b SourceBaseline
	if err := dec.Decode(&b); err != nil {
		return nil, fmt.Errorf("baseline: decode %s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("baseline: %s has trailing data", path)
		}
		return nil, fmt.Errorf("baseline: %s has trailing data: %w", path, err)
	}
	if err := b.Validate(b.WorkflowID, b.Identity, b.WorkspaceBaseline); err != nil {
		return nil, fmt.Errorf("baseline: %s: %w", path, err)
	}
	return &b, nil
}

// PathKey returns a case-folded key for source path matching, consistent with
// the protected-path comparison rules.
func PathKey(p string) string {
	clean := path.Clean(filepath.ToSlash(p))
	return strings.ToLower(asciiFolds.Replace(clean))
}

// PathLockKey returns the stable lock-file key for a repository path.
func PathLockKey(p string) string {
	sum := sha256.Sum256([]byte(PathKey(p)))
	return hex.EncodeToString(sum[:])
}

// LockPaths acquires non-blocking exclusive locks for only the given repository
// paths. Disjoint path sets proceed concurrently; no repository-wide lock is
// taken. Lock files live under var/locks/paths and are harmless to leave on
// disk because flock state is owned by the process.
func LockPaths(varRoot string, paths []string) (func(), error) {
	byKey := make(map[string]string, len(paths))
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		key := PathLockKey(p)
		if _, ok := byKey[key]; !ok {
			byKey[key] = p
		}
	}
	if len(byKey) == 0 {
		return func() {}, nil
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	dir := filepath.Join(varRoot, "locks", "paths")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("lock paths: create dir: %w", err)
	}
	var files []*os.File
	release := func() {
		for i := len(files) - 1; i >= 0; i-- {
			// Release explicitly so an inherited descriptor in a concurrently
			// forked child cannot keep the path locked until it execs.
			_ = syscall.Flock(int(files[i].Fd()), syscall.LOCK_UN)
			_ = files[i].Close()
		}
	}
	for _, key := range keys {
		f, err := os.OpenFile(filepath.Join(dir, key+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			release()
			return nil, fmt.Errorf("lock path %s: %w", byKey[key], err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			release()
			return nil, fmt.Errorf("path %s is locked by another apply; retry after it completes", byKey[key])
		}
		files = append(files, f)
	}
	return release, nil
}
