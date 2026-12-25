package github

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestMockPullRequestLifecycle(t *testing.T) {
	t.Parallel()
	baseSHA := shaOf("a")
	path := writeMockFile(t, `{
		"issue": {"repository": "imhttran/Detent", "number": 15, "title": "Integrate GitHub Issues"},
		"branch_refs": {"main": "`+baseSHA+`"}
	}`)
	mock, err := LoadMock(path)
	if err != nil {
		t.Fatalf("LoadMock: %v", err)
	}
	ctx := context.Background()
	if _, err := mock.GetBranchRef(ctx, "imhttran/Detent", "feat/16-pr"); !IsNotFound(err) {
		t.Fatalf("missing branch error = %v, want not found", err)
	}
	if _, err := mock.GetBranchRef(ctx, "other/Detent", "main"); err == nil {
		t.Fatalf("mismatched mock repository accepted")
	}
	commit, err := mock.CreateCommit(ctx, CreateCommitRequest{
		Repository: "imhttran/Detent", BaseBranch: "main", ExpectedBaseSHA: shaOf("b"), Message: "msg",
		Changes: []FileChange{{Path: "README.md", Mode: "100644", Content: []byte("x")}},
	})
	if err == nil || !errors.Is(err, ErrBaseBranchChanged) {
		t.Fatalf("changed base commit error = %v", err)
	}
	commit, err = mock.CreateCommit(ctx, CreateCommitRequest{
		Repository: "imhttran/Detent", BaseBranch: "main", ExpectedBaseSHA: baseSHA, Message: "detent: workflow wf",
		Changes: []FileChange{{Path: "README.md", Mode: "100644", Content: []byte("x")}},
	})
	if err != nil || len(commit) != 40 {
		t.Fatalf("CreateCommit = %q, %v", commit, err)
	}
	if err := mock.CreateBranchRef(ctx, "imhttran/Detent", "feat/16-pr", commit); err != nil {
		t.Fatalf("CreateBranchRef: %v", err)
	}
	if err := mock.CreateBranchRef(ctx, "imhttran/Detent", "feat/16-pr", commit); err == nil {
		t.Fatalf("duplicate branch ref accepted")
	}
	ref, err := mock.GetBranchRef(ctx, "imhttran/Detent", "feat/16-pr")
	if err != nil || ref != commit {
		t.Fatalf("GetBranchRef = %q, %v", ref, err)
	}
	spec := PullRequestSpec{Repository: "imhttran/Detent", HeadBranch: "feat/16-pr", BaseBranch: "main", Title: "Detent workflow wf", Body: "<!-- marker -->"}
	pr, err := mock.CreatePullRequest(ctx, spec)
	if err != nil {
		t.Fatalf("CreatePullRequest: %v", err)
	}
	if pr.Number != 1 || pr.URL != "https://github.com/imhttran/Detent/pull/1" || pr.HeadSHA != commit || pr.BaseSHA != baseSHA || pr.Body != spec.Body {
		t.Fatalf("created PR = %+v", pr)
	}
	if _, err := mock.CreatePullRequest(ctx, spec); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate PR error = %v", err)
	}
	open, err := mock.ListOpenPullRequests(ctx, "imhttran/Detent", "feat/16-pr", "main")
	if err != nil || len(open) != 1 || open[0].Number != 1 {
		t.Fatalf("ListOpenPullRequests = %+v, %v", open, err)
	}
	got, err := mock.GetPullRequest(ctx, "imhttran/Detent", 1)
	if err != nil || got.Number != 1 || got.Title != "Detent workflow wf" {
		t.Fatalf("GetPullRequest = %+v, %v", got, err)
	}
	if _, err := mock.GetPullRequest(ctx, "imhttran/Detent", 2); !IsNotFound(err) {
		t.Fatalf("missing PR error = %v", err)
	}
	status, err := mock.GetPullRequestStatus(ctx, "imhttran/Detent", 1)
	if err != nil || status.Checks.State != "none" || status.PullRequest.Number != 1 {
		t.Fatalf("GetPullRequestStatus = %+v, %v", status, err)
	}
}

func TestMockPullRequestStatusAndValidation(t *testing.T) {
	t.Parallel()
	path := writeMockFile(t, `{
		"issue": {"repository": "imhttran/Detent", "number": 15, "title": "Integrate GitHub Issues"},
		"pull_requests": [{
			"number": 7,
			"title": "Detent workflow wf",
			"head_branch": "feat/16-pr",
			"base_branch": "main",
			"head_sha": "`+shaOf("9")+`",
			"check_runs": [
				{"name": "unit", "status": "completed", "conclusion": "success"},
				{"name": "integration", "status": "completed", "conclusion": "failure"}
			],
			"statuses": [{"context": "ci/lint", "state": "success"}],
			"reviews": [{"author": "alice", "state": "APPROVED"}, {"author": "bob", "state": "CHANGES_REQUESTED"}]
		}]
	}`)
	mock, err := LoadMock(path)
	if err != nil {
		t.Fatalf("LoadMock: %v", err)
	}
	status, err := mock.GetPullRequestStatus(context.Background(), "imhttran/Detent", 7)
	if err != nil {
		t.Fatalf("GetPullRequestStatus: %v", err)
	}
	if status.Checks.State != "failure" || len(status.Checks.CheckRuns) != 2 || status.ReviewSummary.Approved != 1 || status.ReviewSummary.ChangesRequested != 1 {
		t.Fatalf("mock status = %+v", status)
	}

	invalid := map[string]string{
		"duplicate pr": `{"issue":{"repository":"imhttran/Detent","number":15,"title":"T"},"pull_requests":[{"number":1,"title":"a","head_branch":"x","base_branch":"main"},{"number":1,"title":"b","head_branch":"y","base_branch":"main"}]}`,
		"same branch":  `{"issue":{"repository":"imhttran/Detent","number":15,"title":"T"},"pull_requests":[{"number":1,"title":"a","head_branch":"main","base_branch":"main"}]}`,
		"bad state":    `{"issue":{"repository":"imhttran/Detent","number":15,"title":"T"},"pull_requests":[{"number":1,"title":"a","state":"merged","head_branch":"x","base_branch":"main"}]}`,
		"bad branch":   `{"issue":{"repository":"imhttran/Detent","number":15,"title":"T"},"branch_refs":{"bad branch":"` + shaOf("a") + `"}}`,
		"empty check":  `{"issue":{"repository":"imhttran/Detent","number":15,"title":"T"},"pull_requests":[{"number":1,"title":"a","head_branch":"x","base_branch":"main","check_runs":[{"name":""}]}]}`,
	}
	for name, content := range invalid {
		if _, err := LoadMock(writeMockFile(t, content)); err == nil {
			t.Fatalf("%s: LoadMock unexpectedly succeeded", name)
		}
	}
}
