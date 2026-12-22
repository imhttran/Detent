package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSnapshotChangedPaths(t *testing.T) {
	repo := setupRepo(t)
	before, err := SourceSnapshot(repo)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := before.ChangedPaths(before); len(got) != 0 {
		t.Fatalf("identical snapshots changed: %v", got)
	}
	mustWrite(t, filepath.Join(repo, "README.md"), "changed\n", 0o644)
	mustWrite(t, filepath.Join(repo, "added.md"), "new\n", 0o644)
	if err := os.Remove(filepath.Join(repo, "script.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("added.md", filepath.Join(repo, "link.md")); err != nil {
		t.Fatal(err)
	}
	after, err := SourceSnapshot(repo)
	if err != nil {
		t.Fatalf("snapshot after: %v", err)
	}
	got := strings.Join(before.ChangedPaths(after), ",")
	want := "README.md,added.md,link.md,script.sh"
	if got != want {
		t.Fatalf("changed paths = %q, want %q", got, want)
	}
	// The manifest fingerprint must match the legacy whole-tree function.
	fp, err := SourceFingerprint(repo)
	if err != nil {
		t.Fatal(err)
	}
	if fp != after.Fingerprint() {
		t.Fatalf("SourceFingerprint = %s, snapshot = %s", fp, after.Fingerprint())
	}
}

func TestSourceBaselineWriteReadAndValidate(t *testing.T) {
	repo := setupRepo(t)
	snapshot, err := SourceSnapshot(repo)
	if err != nil {
		t.Fatal(err)
	}
	record := NewSourceBaseline("wf1", "workspace-baseline", snapshot, time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC))
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := WriteSourceBaseline(path, record); err != nil {
		t.Fatalf("write baseline: %v", err)
	}
	loaded, err := ReadSourceBaseline(path)
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}
	if err := loaded.Validate("wf1", record.Identity, "workspace-baseline"); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := loaded.Validate("other", record.Identity, "workspace-baseline"); err == nil {
		t.Fatal("owner mismatch accepted")
	}
	if err := loaded.Validate("wf1", "other-identity", "workspace-baseline"); err == nil {
		t.Fatal("identity mismatch accepted")
	}
	if err := loaded.Validate("wf1", record.Identity, "other-baseline"); err == nil {
		t.Fatal("workspace baseline mismatch accepted")
	}
	loaded.Entries["README.md"] = Entry{Kind: "file", Mode: 0o644, Size: 1, SHA256: strings.Repeat("0", 64)}
	if err := loaded.Validate("wf1", record.Identity, "workspace-baseline"); err == nil {
		t.Fatal("tampered manifest accepted")
	}

	data, err := json.Marshal(SourceBaseline{Version: SourceBaselineVersion, WorkflowID: "wf1", Identity: "x", WorkspaceBaseline: "b", Entries: map[string]Entry{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSourceBaseline(path); err == nil {
		t.Fatal("invalid baseline record accepted")
	}
}

func TestWorkspaceChangedPathsIncludesWorkingTreeAndStaged(t *testing.T) {
	repo := setupRepo(t)
	ws, err := Create(repo, t.TempDir(), "wf-changed")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(ws.Dir, "README.md"), "changed\n", 0o644)
	mustWrite(t, filepath.Join(ws.Dir, "added.md"), "new\n", 0o644)
	paths, err := ws.ChangedPaths()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths, ","); got != "README.md" {
		t.Fatalf("unstaged changed paths = %q, want tracked change only", got)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	paths, err = ws.ChangedPaths()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths, ","); got != "README.md,added.md" {
		t.Fatalf("staged changed paths = %q", got)
	}
	if _, err := ws.Checkpoint("checkpoint"); err != nil {
		t.Fatal(err)
	}
	paths, err = ws.ChangedPaths()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths, ","); got != "README.md,added.md" {
		t.Fatalf("committed changed paths = %q", got)
	}
}

func TestLockPathsReleasesInheritedDescriptor(t *testing.T) {
	varRoot := t.TempDir()
	unlock, err := LockPaths(varRoot, []string{"README.md"})
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(varRoot, "locks", "paths", PathLockKey("README.md")+".lock")
	dupFD, err := syscall.Dup(findOpenFD(t, lockPath))
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	defer syscall.Close(dupFD)
	unlock()
	again, err := LockPaths(varRoot, []string{"README.md"})
	if err != nil {
		t.Fatalf("path lock still held after unlock with inherited descriptor open: %v", err)
	}
	again()
}

func findOpenFD(t *testing.T, path string) int {
	t.Helper()
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	wantStat, ok := want.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("unsupported Stat_t for %s", path)
	}
	for fd := 3; fd < 1024; fd++ {
		var got syscall.Stat_t
		if err := syscall.Fstat(fd, &got); err != nil {
			continue
		}
		if got.Dev == wantStat.Dev && got.Ino == wantStat.Ino {
			return fd
		}
	}
	t.Fatalf("no open descriptor found for %s", path)
	return -1
}

func TestLockPathsIsPerPathAndNonBlocking(t *testing.T) {
	varRoot := t.TempDir()
	unlock, err := LockPaths(varRoot, []string{"README.md", "docs/a.md"})
	if err != nil {
		t.Fatalf("lock first: %v", err)
	}
	defer unlock()
	if _, err := LockPaths(varRoot, []string{"README.md"}); err == nil {
		t.Fatal("overlapping path lock succeeded")
	}
	if _, err := LockPaths(varRoot, []string{"readme.md"}); err == nil {
		t.Fatal("case-variant overlapping path lock succeeded")
	}
	// A failed multi-path acquisition must release any earlier locks.
	if _, err := LockPaths(varRoot, []string{"docs/a.md", "docs/unrelated.md"}); err == nil {
		t.Fatal("overlapping multi-path lock succeeded")
	}
	unrelated, err := LockPaths(varRoot, []string{"docs/unrelated.md"})
	if err != nil {
		t.Fatalf("unrelated path remained locked after failed acquisition: %v", err)
	}
	unrelated()
	unlock()
	again, err := LockPaths(varRoot, []string{"README.md"})
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
}
