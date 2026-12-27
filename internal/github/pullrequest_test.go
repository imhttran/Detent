package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func shaOf(ch string) string {
	return strings.Repeat(ch, 40)
}

func TestRepositoryBranchAndTitleValidation(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"imhttran/Detent", "Owner-1/repo.name_2"} {
		repo, err := ParseRepository(raw)
		if err != nil || repo.String() != raw {
			t.Fatalf("ParseRepository(%q) = %v, %v", raw, repo, err)
		}
	}
	for _, raw := range []string{"", "imhttran", "owner/../repo", "bad owner/repo", "owner/repo/extra", "owner--bad/repo"} {
		if _, err := ParseRepository(raw); err == nil {
			t.Fatalf("ParseRepository(%q) unexpectedly succeeded", raw)
		}
	}
	for _, name := range []string{"main", "feat/16-github-pull-request-lifecycle", "detent/20261225-120000-abcd1234", "release/v1.2.3_final"} {
		if err := ValidateBranchName(name); err != nil {
			t.Fatalf("ValidateBranchName(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", "@", "-main", "/main", "main/", "main.", "main.lock", "a..b", "a//b", "a@{b}", "a b", "a:b", "a~b", "a?b", "a*b", "a[b", "a\\b", ".hidden/branch", "feat/.hidden"} {
		if err := ValidateBranchName(name); err == nil {
			t.Fatalf("ValidateBranchName(%q) unexpectedly succeeded", name)
		}
	}
	title, err := NormalizePullRequestTitle("  Detent workflow abc  ")
	if err != nil || title != "Detent workflow abc" {
		t.Fatalf("NormalizePullRequestTitle = %q, %v", title, err)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", maxPullRequestTitleRunes+1), "bad\nline", "bad\x00line"} {
		if _, err := NormalizePullRequestTitle(bad); err == nil {
			t.Fatalf("NormalizePullRequestTitle(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestClientCreateCommitBuildsTreeAndVerifiesBase(t *testing.T) {
	t.Parallel()
	repo := "imhttran/Detent"
	baseSHA := shaOf("a")
	baseTree := shaOf("b")
	blobSHA := shaOf("c")
	treeSHA := shaOf("d")
	commitSHA := shaOf("e")
	var requests []string
	var gotBlobContent string
	var gotCommitBody map[string]any
	c := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Fatalf("missing bearer auth on %s %s", r.Method, r.URL.Path)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/git/ref/heads/main":
			return testResponse(200, fmt.Sprintf(`{"object":{"sha":%q,"type":"commit"}}`, baseSHA), nil), nil
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/git/commits/"+baseSHA:
			return testResponse(200, fmt.Sprintf(`{"tree":{"sha":%q}}`, baseTree), nil), nil
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+repo+"/git/blobs":
			var payload struct {
				Content  string `json:"content"`
				Encoding string `json:"encoding"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode blob: %v", err)
			}
			if payload.Encoding != "base64" {
				t.Fatalf("blob encoding = %q", payload.Encoding)
			}
			data, err := base64.StdEncoding.DecodeString(payload.Content)
			if err != nil {
				t.Fatalf("decode blob content: %v", err)
			}
			gotBlobContent = string(data)
			return testResponse(201, fmt.Sprintf(`{"sha":%q}`, blobSHA), nil), nil
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+repo+"/git/trees":
			var payload struct {
				BaseTree string           `json:"base_tree"`
				Tree     []map[string]any `json:"tree"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode tree: %v", err)
			}
			if payload.BaseTree != baseTree || len(payload.Tree) != 2 {
				t.Fatalf("tree payload = %+v", payload)
			}
			if payload.Tree[0]["path"] != "README.md" || payload.Tree[0]["mode"] != "100755" || payload.Tree[0]["sha"] != blobSHA {
				t.Fatalf("modified tree entry = %+v", payload.Tree[0])
			}
			if payload.Tree[1]["path"] != "old.txt" {
				t.Fatalf("deleted tree entry = %+v", payload.Tree[1])
			}
			if sha, ok := payload.Tree[1]["sha"]; !ok || sha != nil {
				t.Fatalf("deleted tree entry sha = %v (present=%v), want null", sha, ok)
			}
			return testResponse(201, fmt.Sprintf(`{"sha":%q,"truncated":false}`, treeSHA), nil), nil
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+repo+"/git/commits":
			if err := json.NewDecoder(r.Body).Decode(&gotCommitBody); err != nil {
				t.Fatalf("decode commit: %v", err)
			}
			return testResponse(201, fmt.Sprintf(`{"sha":%q}`, commitSHA), nil), nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
			return nil, nil
		}
	}, Options{})
	got, err := c.CreateCommit(context.Background(), CreateCommitRequest{
		Repository: repo, BaseBranch: "main", ExpectedBaseSHA: baseSHA, Message: "detent: workflow wf",
		Changes: []FileChange{
			{Path: "old.txt", Mode: "100644", Deleted: true},
			{Path: "README.md", Mode: "100755", Content: []byte("changed\n")},
		},
	})
	if err != nil {
		t.Fatalf("CreateCommit: %v", err)
	}
	if got != commitSHA {
		t.Fatalf("commit = %q, want %q", got, commitSHA)
	}
	if gotBlobContent != "changed\n" {
		t.Fatalf("blob content = %q", gotBlobContent)
	}
	if gotCommitBody["message"] != "detent: workflow wf" || gotCommitBody["tree"] != treeSHA {
		t.Fatalf("commit body = %+v", gotCommitBody)
	}
	parents, ok := gotCommitBody["parents"].([]any)
	if !ok || len(parents) != 1 || parents[0] != baseSHA {
		t.Fatalf("commit parents = %+v", gotCommitBody["parents"])
	}
	if len(requests) != 5 {
		t.Fatalf("requests = %v, want 5", requests)
	}
}

func TestClientCreateCommitRejectsChangedBaseAndInvalidChanges(t *testing.T) {
	t.Parallel()
	repo := "imhttran/Detent"
	expected := shaOf("a")
	actual := shaOf("b")
	calls := 0
	c := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/repos/"+repo+"/git/ref/heads/main" {
			t.Fatalf("unexpected request after changed base: %s %s", r.Method, r.URL.Path)
		}
		return testResponse(200, fmt.Sprintf(`{"object":{"sha":%q,"type":"commit"}}`, actual), nil), nil
	}, Options{})
	_, err := c.CreateCommit(context.Background(), CreateCommitRequest{
		Repository: repo, BaseBranch: "main", ExpectedBaseSHA: expected, Message: "msg",
		Changes: []FileChange{{Path: "README.md", Mode: "100644", Content: []byte("x")}},
	})
	if !errors.Is(err, ErrBaseBranchChanged) || !strings.Contains(err.Error(), "start a fresh workflow") || calls != 1 {
		t.Fatalf("changed base error = %v, calls=%d", err, calls)
	}
	noCalls := 0
	c2 := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		noCalls++
		return nil, fmt.Errorf("network must not be called")
	}, Options{})
	for _, req := range []CreateCommitRequest{
		{Repository: repo, BaseBranch: "main", ExpectedBaseSHA: expected, Message: "msg"},
		{Repository: repo, BaseBranch: "main", ExpectedBaseSHA: "short", Message: "msg", Changes: []FileChange{{Path: "a", Mode: "100644"}}},
		{Repository: repo, BaseBranch: "main", ExpectedBaseSHA: expected, Message: "msg", Changes: []FileChange{{Path: "../escape", Mode: "100644"}}},
		{Repository: repo, BaseBranch: "main", ExpectedBaseSHA: expected, Message: "msg", Changes: []FileChange{{Path: "a", Mode: "160000"}}},
		{Repository: repo, BaseBranch: "main", ExpectedBaseSHA: expected, Message: "msg", Changes: []FileChange{{Path: "a", Mode: "100644"}, {Path: "a", Mode: "100644"}}},
	} {
		if _, err := c2.CreateCommit(context.Background(), req); err == nil {
			t.Fatalf("CreateCommit(%+v) unexpectedly succeeded", req)
		}
	}
	if noCalls != 0 {
		t.Fatalf("invalid requests made %d network calls", noCalls)
	}
}

func TestClientPullRequestListCreateGetAndRetries(t *testing.T) {
	t.Parallel()
	repo := "imhttran/Detent"
	var postCalls, getPullsCalls int
	var posted map[string]any
	c := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/pulls":
			getPullsCalls++
			q := r.URL.Query()
			if q.Get("state") != "open" || q.Get("head") != "imhttran:feat/16-pr" || q.Get("base") != "main" || q.Get("per_page") != "100" {
				t.Fatalf("unexpected list query: %v", q)
			}
			if q.Get("page") == "1" {
				return testResponse(200, fmt.Sprintf(`[
					{"number":7,"title":"Detent workflow wf","state":"open","body":"<!-- detent:workflow=wf pull_request=abc -->","head":{"ref":"feat/16-pr","sha":%q},"base":{"ref":"main","sha":%q}},
					{"number":8,"title":"Other","state":"open","body":"other","head":{"ref":"other","sha":%q},"base":{"ref":"main","sha":%q}}
				]`, shaOf("1"), shaOf("2"), shaOf("3"), shaOf("4")), nil), nil
			}
			return testResponse(200, `[]`, nil), nil
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+repo+"/pulls":
			postCalls++
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Fatalf("decode create PR: %v", err)
			}
			if postCalls == 1 {
				return testResponse(500, `{"message":"temporary create failure `+testToken+`"}`, nil), nil
			}
			return testResponse(201, fmt.Sprintf(`{"number":42,"title":"Detent workflow wf","state":"open","body":"body","head":{"ref":"feat/16-pr","sha":%q},"base":{"ref":"main","sha":%q}}`, shaOf("5"), shaOf("6")), nil), nil
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/pulls/42":
			return testResponse(200, fmt.Sprintf(`{"number":42,"title":"Detent workflow wf","state":"open","draft":false,"merged":false,"mergeable":true,"mergeable_state":"clean","head":{"ref":"feat/16-pr","sha":%q},"base":{"ref":"main","sha":%q}}`, shaOf("5"), shaOf("6")), nil), nil
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/pulls/404":
			return testResponse(404, `{"message":"Not Found"}`, nil), nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
			return nil, nil
		}
	}, Options{MaxAttempts: 3, RetryDelay: time.Millisecond, Sleep: func(context.Context, time.Duration) error { return nil }})

	list, err := c.ListOpenPullRequests(context.Background(), repo, "feat/16-pr", "main")
	if err != nil {
		t.Fatalf("ListOpenPullRequests: %v", err)
	}
	if getPullsCalls != 1 || len(list) != 1 || list[0].Number != 7 || list[0].URL != "https://github.com/imhttran/Detent/pull/7" || list[0].Body == "" {
		t.Fatalf("open PRs = %+v, calls=%d", list, getPullsCalls)
	}
	_, err = c.CreatePullRequest(context.Background(), PullRequestSpec{Repository: repo, HeadBranch: "feat/16-pr", BaseBranch: "main", Title: "Detent workflow wf", Body: "body"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || postCalls != 1 {
		t.Fatalf("non-idempotent create should fail once: calls=%d err=%v", postCalls, err)
	}
	if strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("create error leaked token: %v", err)
	}
	pr, err := c.CreatePullRequest(context.Background(), PullRequestSpec{Repository: repo, HeadBranch: "feat/16-pr", BaseBranch: "main", Title: "Detent workflow wf", Body: "body"})
	if err != nil {
		t.Fatalf("CreatePullRequest retry: %v", err)
	}
	if pr.Number != 42 || pr.URL != "https://github.com/imhttran/Detent/pull/42" || pr.HeadBranch != "feat/16-pr" || pr.BaseBranch != "main" {
		t.Fatalf("created PR = %+v", pr)
	}
	if posted["title"] != "Detent workflow wf" || posted["head"] != "feat/16-pr" || posted["base"] != "main" || posted["body"] != "body" || posted["draft"] != false {
		t.Fatalf("posted PR payload = %+v", posted)
	}
	got, err := c.GetPullRequest(context.Background(), repo, 42)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if got.Number != 42 || got.Mergeable == nil || !*got.Mergeable || got.MergeableState != "clean" || got.Merged {
		t.Fatalf("GetPullRequest = %+v", got)
	}
	if _, err := c.GetPullRequest(context.Background(), repo, 404); !IsNotFound(err) {
		t.Fatalf("missing PR error = %v, want not found", err)
	}
}

func TestClientPullRequestStatusAndDeniedPermissions(t *testing.T) {
	t.Parallel()
	repo := "imhttran/Detent"
	headSHA := shaOf("9")
	checkCalls := 0
	c := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/pulls/7":
			return testResponse(200, fmt.Sprintf(`{"number":7,"title":"Detent workflow wf","state":"open","draft":false,"merged":false,"mergeable":true,"mergeable_state":"clean","body":"untrusted","head":{"ref":"feat/16-pr","sha":%q},"base":{"ref":"main","sha":%q}}`, headSHA, shaOf("a")), nil), nil
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/commits/"+headSHA+"/check-runs":
			checkCalls++
			if checkCalls == 1 {
				return testResponse(500, `{"message":"try again"}`, nil), nil
			}
			return testResponse(200, `{"total_count":2,"check_runs":[{"name":"unit","status":"completed","conclusion":"success"},{"name":"integration","status":"in_progress","conclusion":null}]}`, nil), nil
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/commits/"+headSHA+"/statuses":
			return testResponse(200, `[{"context":"ci/lint","state":"success"},{"context":"ci/lint","state":"failure"},{"context":"ci/build","state":"pending"}]`, nil), nil
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/pulls/7/reviews":
			return testResponse(200, `[{"user":{"login":"alice"},"state":"APPROVED","submitted_at":"2026-12-25T00:00:00Z","body":"approved text"},{"user":{"login":"bob"},"state":"CHANGES_REQUESTED","submitted_at":"2026-12-25T01:00:00Z"}]`, nil), nil
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/pulls/8":
			return testResponse(403, `{"message":"Resource not accessible by token `+testToken+`"}`, nil), nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
			return nil, nil
		}
	}, Options{MaxAttempts: 3, RetryDelay: time.Millisecond, Sleep: func(context.Context, time.Duration) error { return nil }})

	status, err := c.GetPullRequestStatus(context.Background(), repo, 7)
	if err != nil {
		t.Fatalf("GetPullRequestStatus: %v", err)
	}
	if checkCalls != 2 {
		t.Fatalf("check-run calls = %d, want 2 (retried transient failure)", checkCalls)
	}
	if status.Checks.State != "pending" || len(status.Checks.CheckRuns) != 2 || len(status.Checks.Statuses) != 2 {
		t.Fatalf("checks = %+v", status.Checks)
	}
	if status.Checks.Statuses[0].Context != "ci/build" || status.Checks.Statuses[1].State != "success" {
		t.Fatalf("latest commit statuses = %+v", status.Checks.Statuses)
	}
	if len(status.Reviews) != 2 || status.Reviews[0].Author != "alice" || status.Reviews[0].State != "APPROVED" || status.Reviews[1].Author != "bob" {
		t.Fatalf("reviews = %+v", status.Reviews)
	}
	if status.ReviewSummary.Approved != 1 || status.ReviewSummary.ChangesRequested != 1 || status.ReviewSummary.Commented != 0 {
		t.Fatalf("review summary = %+v", status.ReviewSummary)
	}
	if status.PullRequest.Number != 7 || status.PullRequest.URL != "https://github.com/imhttran/Detent/pull/7" || status.PullRequest.Body != "untrusted" {
		t.Fatalf("pull request = %+v", status.PullRequest)
	}

	_, err = c.GetPullRequestStatus(context.Background(), repo, 8)
	if err == nil || !IsPermissionDenied(err) || !strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("denied permission error = %v", err)
	}
}

func TestSummarizeChecks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		checks   []CheckRun
		statuses []CommitStatus
		want     string
	}{
		{"none", nil, nil, "none"},
		{"success", []CheckRun{{Name: "a", Status: "completed", Conclusion: "success"}}, []CommitStatus{{Context: "ci", State: "success"}}, "success"},
		{"pending", []CheckRun{{Name: "a", Status: "in_progress"}}, []CommitStatus{{Context: "ci", State: "success"}}, "pending"},
		{"failure", []CheckRun{{Name: "a", Status: "completed", Conclusion: "failure"}}, []CommitStatus{{Context: "ci", State: "success"}}, "failure"},
		{"status failure", nil, []CommitStatus{{Context: "ci", State: "error"}}, "failure"},
		{"unknown", []CheckRun{{Name: "a", Status: "completed", Conclusion: "mystery"}}, nil, "unknown"},
		{"neutral", []CheckRun{{Name: "a", Status: "completed", Conclusion: "skipped"}}, nil, "success"},
	}
	for _, tc := range cases {
		if got := SummarizeChecks(tc.checks, tc.statuses).State; got != tc.want {
			t.Fatalf("%s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
}
