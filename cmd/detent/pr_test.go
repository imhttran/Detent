package main

import (
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/workflow"
)

func TestPRFlagValidation(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing workflow", []string{"pr", "--base", "main"}, "usage: detent pr"},
		{"missing base", []string{"pr", "wf"}, "--base is required"},
		{"approve without subject", []string{"pr", "wf", "--base", "main", "--approve"}, "--approve requires --subject-hash"},
		{"subject without approve", []string{"pr", "wf", "--base", "main", "--subject-hash", "abc"}, "--subject-hash requires --approve"},
		{"invalid base", []string{"pr", "wf", "--base", "bad branch"}, "invalid base branch"},
		{"invalid head", []string{"pr", "wf", "--base", "main", "--head", "a..b"}, "invalid head branch"},
		{"same branches", []string{"pr", "wf", "--base", "main", "--head", "main"}, "--head must differ from --base"},
		{"invalid repository", []string{"pr", "wf", "--base", "main", "--repository", "bad"}, "repository"},
		{"too many args", []string{"pr", "wf", "extra", "--base", "main"}, "takes one workflow"},
	}
	for _, tc := range cases {
		_, errOut, code := captureOutput(t, func() int { return run(tc.args) })
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Fatalf("%s: code=%d stderr=%q (want substring %q)", tc.name, code, errOut, tc.want)
		}
	}
}

func TestPRStatusFlagValidation(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing workflow", []string{"pr-status"}, "usage: detent pr-status"},
		{"too many args", []string{"pr-status", "a", "b"}, "takes one workflow"},
		{"invalid repository", []string{"pr-status", "wf", "--repository", "bad"}, "repository"},
	} {
		_, errOut, code := captureOutput(t, func() int { return run(tc.args) })
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Fatalf("%s: code=%d stderr=%q (want substring %q)", tc.name, code, errOut, tc.want)
		}
	}
}

func TestPullRequestRerunCommandPreservesOfflineAndTitleFlags(t *testing.T) {
	t.Parallel()
	outcome := &workflow.PullRequestOutcome{
		WorkflowID: "wf-1", Repository: "imhttran/Detent", BaseBranch: "main", HeadBranch: "feat/pr",
		Title: "Custom title", SubjectHash: "abc123",
	}
	got := pullRequestRerunCommand(outcome, "/tmp/mock file.json")
	for _, want := range []string{"--repository imhttran/Detent", "--base main", "--head feat/pr", "--title 'Custom title'", "--github-mock '/tmp/mock file.json'", "--approve", "--subject-hash abc123"} {
		if !strings.Contains(got, want) {
			t.Fatalf("rerun command %q missing %q", got, want)
		}
	}
	defaultTitle := &workflow.PullRequestOutcome{WorkflowID: "wf-1", Repository: "imhttran/Detent", BaseBranch: "main", HeadBranch: "feat/pr", Title: "Detent workflow wf-1", SubjectHash: "abc"}
	if cmd := pullRequestRerunCommand(defaultTitle, ""); strings.Contains(cmd, "--title") || strings.Contains(cmd, "--github-mock") {
		t.Fatalf("default rerun command should omit title and mock flags: %q", cmd)
	}
}
