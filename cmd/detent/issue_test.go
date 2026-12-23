package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeMinimalTargetConfig(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cfg := `{"verification":{"verify":["/bin/true"],"verify_all":["/bin/true"]},"authorized_write_scopes":["README.md"]}`
	if err := os.WriteFile(filepath.Join(root, "detent.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func clearIssueEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"DETENT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN",
		"DETENT_PRIMARY_PROVIDER", "DETENT_PRIMARY_MODEL",
		"DETENT_FALLBACK_PROVIDER", "DETENT_FALLBACK_MODEL",
		"DETENT_REVIEWER_PROVIDER", "DETENT_REVIEWER_MODEL",
		"DETENT_FALLBACK_ENABLED", "DETENT_CLAUDE_BIN", "DETENT_OLLAMA_BIN",
		"DETENT_TASK_TIMEOUT", "DETENT_MAX_TURNS",
		"DETENT_MAX_COOLDOWN", "DETENT_QUOTA_COOLDOWN",
	} {
		t.Setenv(key, "")
	}
}

func TestRunIssueFlagValidation(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing input", []string{"run"}, "--request or --issue is required"},
		{"both inputs", []string{"run", "--request", "x", "--issue", "imhttran/Detent#15"}, "mutually exclusive"},
		{"publish without issue", []string{"run", "--request", "x", "--issue-publish"}, "requires --issue"},
		{"mock without issue", []string{"run", "--request", "x", "--github-mock", "x.json"}, "requires --issue"},
		{"zero issue number", []string{"run", "--issue", "imhttran/Detent#0"}, "issue number"},
		{"pull request URL", []string{"run", "--issue", "https://github.com/imhttran/Detent/pulls/15"}, "issue URL"},
		{"traversal", []string{"run", "--issue", "../Detent#15"}, "invalid repository owner"},
	}
	for _, tc := range cases {
		_, errOut, code := captureOutput(t, func() int { return run(tc.args) })
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Fatalf("%s: code=%d stderr=%q (want substring %q)", tc.name, code, errOut, tc.want)
		}
	}
}

func TestRunIssueRequiresTokenBeforeWorkflowCreation(t *testing.T) {
	clearIssueEnv(t)
	detentRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_HOME", detentRoot)
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	target := writeMinimalTargetConfig(t)
	t.Chdir(target)
	_, errOut, code := captureOutput(t, func() int {
		return run([]string{
			"run", "--issue", "imhttran/Detent#15",
			"--provider", "mock", "--mock-script", filepath.Join(target, "mock.json"),
		})
	})
	if code != 1 || !strings.Contains(errOut, "DETENT_GITHUB_TOKEN") {
		t.Fatalf("missing token: code=%d stderr=%q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(target, "var", "workflows")); !os.IsNotExist(err) {
		t.Fatalf("workflow state created despite missing token: %v", err)
	}
}

func TestRunIssueOfflineMockFailuresLeaveNoWorkflowState(t *testing.T) {
	clearIssueEnv(t)
	detentRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_HOME", detentRoot)
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	target := writeMinimalTargetConfig(t)
	t.Chdir(target)
	mockPath := filepath.Join(t.TempDir(), "github-mock.json")
	if err := os.WriteFile(mockPath, []byte(`{"issue":{"repository":"imhttran/Detent","number":15,"title":"Issue","body":"Body"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runIssue := func(issue, mock string) (string, int) {
		_, errOut, code := captureOutput(t, func() int {
			return run([]string{
				"run", "--issue", issue, "--github-mock", mock,
				"--provider", "mock", "--mock-script", filepath.Join(target, "mock.json"),
			})
		})
		return errOut, code
	}
	errOut, code := runIssue("imhttran/Detent#16", mockPath)
	if code != 1 || !strings.Contains(errOut, "does not match") {
		t.Fatalf("mismatched mock: code=%d stderr=%q", code, errOut)
	}
	errOut, code = runIssue("imhttran/Detent#15", filepath.Join(t.TempDir(), "missing.json"))
	if code != 1 || !strings.Contains(errOut, "read") {
		t.Fatalf("missing mock file: code=%d stderr=%q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(target, "var", "workflows")); !os.IsNotExist(err) {
		t.Fatalf("workflow state created after offline mock failure: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "var", "workspaces")); !os.IsNotExist(err) {
		t.Fatalf("workspace created after offline mock failure: %v", err)
	}
}
