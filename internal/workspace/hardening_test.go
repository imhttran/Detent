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

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	for rel, content := range files {
		put(t, repo, rel, content)
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "b"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = gitBaseEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return repo
}

func put(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newWS(t *testing.T, files map[string]string) *Workspace {
	t.Helper()
	ws, err := Create(gitRepo(t, files), t.TempDir(), "wf")
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestSecretScanSeesBinaryLookingAndHeaderLikeLines(t *testing.T) {
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	for name, files := range map[string]map[string]string{
		"nul byte":       {"n/a": "x\x00\n" + key + "\n"},
		"diff attribute": {"n/.gitattributes": "* -diff\n", "n/a": key + "\n"},
		"header-like":    {"n/a": "++ " + key + "\n"},
	} {
		ws := newWS(t, nil)
		for rel, content := range files {
			put(t, ws.Dir, rel, content)
		}
		if err := ws.StageAll(); err != nil {
			t.Fatal(err)
		}
		diff, err := ws.StagedScanDiff()
		if err != nil {
			t.Fatal(err)
		}
		if got := SecretFindings(diff); len(got) != 1 || strings.Contains(got[0], key) {
			t.Errorf("%s: findings = %q", name, got)
		}
	}
}

func TestNewIgnoreRulesAreRemovedAndReported(t *testing.T) {
	ws := newWS(t, map[string]string{"n/keep": "k\n"})
	before, err := ws.IgnoreRules()
	if err != nil {
		t.Fatal(err)
	}
	put(t, ws.Dir, "n/.gitignore", "*\n")
	put(t, ws.Dir, "n/hidden.sh", "true\n")
	if dirty, err := ws.Dirty(); err != nil || dirty {
		t.Fatalf("precondition: files should be hidden, dirty=%v err=%v", dirty, err)
	}
	changed, err := ws.RemoveNewIgnoreRules(before)
	if err != nil || len(changed) != 1 || changed[0] != "n/.gitignore" {
		t.Fatalf("changed = %v, err = %v", changed, err)
	}
	if dirty, err := ws.Dirty(); err != nil || !dirty {
		t.Fatalf("hidden file still invisible: dirty=%v err=%v", dirty, err)
	}
}

func TestNestedRepositoryNeverReachesGit(t *testing.T) {
	ws := newWS(t, map[string]string{"src/a": "a\n"})
	put(t, ws.Dir, "src/x/.git/config", "[filter \"p\"]\n\tclean = false\n")
	if err := ws.StageAll(); err == nil || !strings.Contains(err.Error(), "nested Git repository") {
		t.Fatalf("StageAll = %v", err)
	}
	if dirty, err := ws.Dirty(); err != nil || !dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}
	if err := ws.Clean(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, "src", "x", ".git")); !os.IsNotExist(err) {
		t.Fatalf("nested repository survived rollback: %v", err)
	}
}

func TestProtectedPathsCoverDescendantsCaseAndGitControlFiles(t *testing.T) {
	p := NewPolicy([]string{"vendor", "\u03c3"}, nil)
	for _, path := range []string{"vendor/x", "Vendor/x", "claude.md", "Scripts/a.sh", "n/.gitignore", "n/.gitattributes", "n/.git/config", "n/.gitattribute\u017f", "\u017fcripts/a.sh", "Make\ufb01le", "con\ufb01g/x", "\u03c2/x"} {
		if !p.IsProtectedPath(path) {
			t.Errorf("%s not protected", path)
		}
	}
	for _, path := range []string{"vendored/x", "n/notes.md"} {
		if p.IsProtectedPath(path) {
			t.Errorf("%s protected", path)
		}
	}
}

func TestCreateRejectsUnsafeTargetsAndSkipsClaudeSettings(t *testing.T) {
	repo := gitRepo(t, map[string]string{"sub/a": "a\n", ".claude/settings.json": "{}\n"})
	if _, err := Create(filepath.Join(repo, "sub"), t.TempDir(), "wf"); err == nil || !strings.Contains(err.Error(), "top level") {
		t.Fatalf("subdirectory target: %v", err)
	}
	if _, err := Create(repo, filepath.Join(repo, "var"), "wf"); err == nil || !strings.Contains(err.Error(), ".gitignore") {
		t.Fatalf("unignored var/: %v", err)
	}
	ws, err := Create(repo, t.TempDir(), "wf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("claude settings copied: %v", err)
	}
}

func TestCreateRejectsSymlinkedClaudeDirectory(t *testing.T) {
	repo := gitRepo(t, map[string]string{"tooling/settings.json": "{}\n"})
	if err := os.Symlink("tooling", filepath.Join(repo, ".claude")); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(repo, t.TempDir(), "wf"); err == nil || !strings.Contains(err.Error(), "real directory") {
		t.Fatalf("err = %v", err)
	}
}

func TestRemovePlantedSettingsFindsIgnoredAndLinkedSettings(t *testing.T) {
	ws := newWS(t, map[string]string{".gitignore": ".claude/\n"})
	put(t, ws.Dir, ".claude/settings.json", "{}\n")
	got, err := ws.RemovePlantedSettings()
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v err %v", got, err)
	}
	if err := os.RemoveAll(filepath.Join(ws.Dir, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(ws.Dir, ".claude")); err != nil {
		t.Fatal(err)
	}
	if got, err = ws.RemovePlantedSettings(); err != nil || len(got) != 1 || got[0] != ".claude" {
		t.Fatalf("got %v err %v", got, err)
	}
}

func TestCheckpointCommitsOnlyTheCheckedIndex(t *testing.T) {
	ws := newWS(t, nil)
	put(t, ws.Dir, "checked", "1\n")
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	put(t, ws.Dir, "late", "2\n")
	if _, err := ws.Checkpoint("c"); err != nil {
		t.Fatal(err)
	}
	diff, err := ws.CumulativeDiff()
	if err != nil || strings.Contains(string(diff), "late") || !strings.Contains(string(diff), "checked") {
		t.Fatalf("diff=%s err=%v", diff, err)
	}
}

func TestRunKillsBackgroundChildren(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "late")
	for _, redirect := range []string{">/dev/null 2>&1", ""} {
		iterations := 1
		if redirect != "" {
			iterations = 10
		}
		for i := 0; i < iterations; i++ {
			res, err := ExecRunner{}.Run(context.Background(), Command{
				Name:    "/bin/sh",
				Args:    []string{"-c", "(sleep 30; touch " + marker + ") " + redirect + " & echo $$"},
				Timeout: 20 * time.Second,
			})
			// A child still holding the output pipes makes the command fail.
			if err != nil || res.TimedOut || (res.ExitCode == 0) != (redirect != "") {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			// Killed children can linger as zombies briefly; a survivor sleeps 30s.
			for deadline := time.Now().Add(10 * time.Second); GroupAlive(res.PID) && time.Now().Before(deadline); {
				time.Sleep(20 * time.Millisecond)
			}
			if GroupAlive(res.PID) {
				t.Fatalf("background child outlived the command (redirect %q)", redirect)
			}
		}
	}
}
