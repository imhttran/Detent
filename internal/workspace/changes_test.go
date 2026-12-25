package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceHeadAndApprovedChanges(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	head, err := SourceHead(repo)
	if err != nil {
		t.Fatalf("SourceHead: %v", err)
	}
	if head != runGit(t, repo, "rev-parse", "HEAD") {
		t.Fatalf("SourceHead = %s, want current HEAD", head)
	}
	ws, err := Create(repo, varRoot, "wf-changes")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	mustWrite(t, filepath.Join(ws.Dir, "README.md"), "changed\n", 0o644)
	mustWrite(t, filepath.Join(ws.Dir, "new.txt"), "new file\n", 0o644)
	if err := os.Remove(filepath.Join(ws.Dir, "script.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("new.txt", filepath.Join(ws.Dir, "new-link")); err != nil {
		t.Fatal(err)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Checkpoint("test changes"); err != nil {
		t.Fatal(err)
	}
	changes, err := ws.ApprovedChanges()
	if err != nil {
		t.Fatalf("ApprovedChanges: %v", err)
	}
	if len(changes) != 4 {
		t.Fatalf("changes = %+v, want 4", changes)
	}
	byPath := map[string]Change{}
	for _, change := range changes {
		byPath[change.Path] = change
	}
	if c := byPath["README.md"]; c.Mode != "100644" || c.Deleted || string(c.Content) != "changed\n" {
		t.Fatalf("README change = %+v", c)
	}
	if c := byPath["new.txt"]; c.Mode != "100644" || c.Deleted || string(c.Content) != "new file\n" {
		t.Fatalf("new.txt change = %+v", c)
	}
	if c := byPath["new-link"]; c.Mode != "120000" || c.Deleted || string(c.Content) != "new.txt" {
		t.Fatalf("new-link change = %+v", c)
	}
	if c := byPath["script.sh"]; c.Mode != "100755" || !c.Deleted {
		t.Fatalf("script.sh change = %+v", c)
	}
	if err := ws.VerifyBaselineMatchesSource(repo); err != nil {
		t.Fatalf("baseline should match source HEAD: %v", err)
	}

	// A pre-existing source change on a workflow path makes the baseline stale.
	mustWrite(t, filepath.Join(repo, "README.md"), "different source content\n", 0o644)
	runGit(t, repo, "add", "README.md")
	runGit(t, repo, "commit", "-m", "conflicting source change")
	if err := ws.VerifyBaselineMatchesSource(repo); err == nil || !strings.Contains(err.Error(), "README.md") || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("VerifyBaselineMatchesSource error = %v, want README baseline mismatch", err)
	}
}

func TestParseGitHubRemote(t *testing.T) {
	t.Parallel()
	valid := map[string]string{
		"https://github.com/imhttran/Detent.git":     "imhttran/Detent",
		"https://github.com/imhttran/Detent":         "imhttran/Detent",
		"git@github.com:imhttran/Detent.git":         "imhttran/Detent",
		"ssh://git@github.com/imhttran/Detent.git":   "imhttran/Detent",
		"ssh://git@github.com/imhttran/Detent":       "imhttran/Detent",
		"  https://github.com/imhttran/Detent.git  ": "imhttran/Detent",
	}
	for raw, want := range valid {
		got, err := parseGitHubRemote(strings.TrimSpace(raw))
		if err != nil || got != want {
			t.Fatalf("parseGitHubRemote(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	invalid := []string{
		"", "https://gitlab.com/imhttran/Detent.git", "https://user:token@github.com/imhttran/Detent.git",
		"https://github.com/imhttran/Detent/issues", "git@gitlab.com:imhttran/Detent.git",
		"file:///tmp/remote.git", "https://github.com/imhttran/Detent.git?x=1",
	}
	for _, raw := range invalid {
		if got, err := parseGitHubRemote(raw); err == nil {
			t.Fatalf("parseGitHubRemote(%q) = %q, want error", raw, got)
		}
	}
}

func TestVerifyBaselineMatchesSourceUsesLiteralPathspecs(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	weird := ":(literal)file.md"
	mustWrite(t, filepath.Join(repo, weird), "base\n", 0o644)
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "add weird path")
	ws, err := Create(repo, t.TempDir(), "wf-literal")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	mustWrite(t, filepath.Join(ws.Dir, weird), "changed in workspace\n", 0o644)
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Checkpoint("change weird path"); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(repo, weird), "changed in source\n", 0o644)
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "conflicting weird path")
	if err := ws.VerifyBaselineMatchesSource(repo); err == nil || !strings.Contains(err.Error(), weird) {
		t.Fatalf("VerifyBaselineMatchesSource error = %v, want literal path mismatch", err)
	}
}
