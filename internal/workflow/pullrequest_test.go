package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/imhttran/Detent/internal/github"
	"github.com/imhttran/Detent/internal/state"
)

type fakePullRequestBranchCall struct {
	repository string
	branch     string
	sha        string
}

type fakePullRequests struct {
	mu sync.Mutex

	listFn         func(repository, head, base string) ([]github.PullRequest, error)
	branchRefFn    func(repository, branch string) (string, error)
	createCommitFn func(github.CreateCommitRequest) (string, error)
	createBranchFn func(repository, branch, sha string) error
	createPRFn     func(github.PullRequestSpec) (github.PullRequest, error)
	getPRFn        func(repository string, number int) (github.PullRequest, error)
	getStatusFn    func(repository string, number int) (github.PullRequestStatus, error)
	open           []github.PullRequest
	branchRefs     map[string]string
	prs            map[int]github.PullRequest
	statuses       map[int]github.PullRequestStatus
	nextNumber     int
	commitCalls    []github.CreateCommitRequest
	branchCalls    []fakePullRequestBranchCall
	createCalls    []github.PullRequestSpec
	listCalls      int
}

func newFakePullRequests() *fakePullRequests {
	return &fakePullRequests{
		branchRefs: map[string]string{},
		prs:        map[int]github.PullRequest{},
		statuses:   map[int]github.PullRequestStatus{},
		nextNumber: 1,
	}
}

func (f *fakePullRequests) ListOpenPullRequests(ctx context.Context, repository, head, base string) ([]github.PullRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.listCalls++
	listFn := f.listFn
	open := append([]github.PullRequest(nil), f.open...)
	f.mu.Unlock()
	if listFn != nil {
		return listFn(repository, head, base)
	}
	return open, nil
}

func (f *fakePullRequests) GetBranchRef(ctx context.Context, repository, branch string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.mu.Lock()
	fn := f.branchRefFn
	f.mu.Unlock()
	if fn != nil {
		return fn(repository, branch)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := repository + "|" + branch
	if sha, ok := f.branchRefs[key]; ok {
		return sha, nil
	}
	return "", &github.APIError{Method: "GET", Path: "/fake/ref/heads/" + branch, StatusCode: 404, Message: "branch not found"}
}

func (f *fakePullRequests) CreateCommit(ctx context.Context, req github.CreateCommitRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.mu.Lock()
	f.commitCalls = append(f.commitCalls, req)
	fn := f.createCommitFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	f.mu.Lock()
	key := req.Repository + "|" + req.BaseBranch
	if _, ok := f.branchRefs[key]; !ok {
		f.branchRefs[key] = req.ExpectedBaseSHA
	}
	f.mu.Unlock()
	return strings.Repeat("c", 40), nil
}

func (f *fakePullRequests) CreateBranchRef(ctx context.Context, repository, branch, sha string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.branchCalls = append(f.branchCalls, fakePullRequestBranchCall{repository: repository, branch: branch, sha: sha})
	fn := f.createBranchFn
	f.mu.Unlock()
	if fn != nil {
		return fn(repository, branch, sha)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := repository + "|" + branch
	if _, exists := f.branchRefs[key]; exists {
		return &github.APIError{Method: "POST", Path: "/fake/refs", StatusCode: 422, Message: "Reference already exists"}
	}
	f.branchRefs[key] = sha
	return nil
}

func (f *fakePullRequests) CreatePullRequest(ctx context.Context, spec github.PullRequestSpec) (github.PullRequest, error) {
	if err := ctx.Err(); err != nil {
		return github.PullRequest{}, err
	}
	f.mu.Lock()
	f.createCalls = append(f.createCalls, spec)
	fn := f.createPRFn
	f.mu.Unlock()
	if fn != nil {
		return fn(spec)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	number := f.nextNumber
	f.nextNumber++
	pr := github.PullRequest{
		Repository: spec.Repository, Number: number,
		URL:   fmt.Sprintf("https://github.com/%s/pull/%d", spec.Repository, number),
		Title: spec.Title, State: "open", HeadBranch: spec.HeadBranch, BaseBranch: spec.BaseBranch,
		HeadSHA: f.branchRefs[spec.Repository+"|"+spec.HeadBranch],
		Body:    spec.Body,
	}
	f.prs[number] = pr
	return pr, nil
}

func (f *fakePullRequests) GetPullRequest(ctx context.Context, repository string, number int) (github.PullRequest, error) {
	if err := ctx.Err(); err != nil {
		return github.PullRequest{}, err
	}
	f.mu.Lock()
	fn := f.getPRFn
	f.mu.Unlock()
	if fn != nil {
		return fn(repository, number)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[number]
	if !ok {
		return github.PullRequest{}, &github.APIError{Method: "GET", Path: fmt.Sprintf("/fake/pulls/%d", number), StatusCode: 404, Message: "Not Found"}
	}
	return pr, nil
}

func (f *fakePullRequests) GetPullRequestStatus(ctx context.Context, repository string, number int) (github.PullRequestStatus, error) {
	if err := ctx.Err(); err != nil {
		return github.PullRequestStatus{}, err
	}
	f.mu.Lock()
	fn := f.getStatusFn
	status, ok := f.statuses[number]
	pr, prOK := f.prs[number]
	f.mu.Unlock()
	if fn != nil {
		return fn(repository, number)
	}
	if !ok || !prOK {
		return github.PullRequestStatus{}, &github.APIError{Method: "GET", Path: fmt.Sprintf("/fake/pulls/%d", number), StatusCode: 404, Message: "Not Found"}
	}
	status.PullRequest = pr
	return status, nil
}

func completedAppliedWorkflow(t *testing.T, withIssue bool) (*Engine, string, string) {
	t.Helper()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	nonTTY := &fakePrompter{interactive: false}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	opts := mockRunOptions(varRoot)
	if withIssue {
		ref := issueTestRef(t)
		eng.Issues = &fakeIssueTracker{issue: github.Issue{Ref: ref, Title: "Issue title", Body: "Issue body", State: "open"}}
		opts = issueRunOptions(varRoot, ref, false)
	}
	st, err := eng.Run(context.Background(), opts)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("Run: %v", err)
	}
	st = completeNonInteractiveApprovals(t, repo, varRoot, prov, nonTTY, st.ID)
	applier := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	if _, err := applier.Apply(st.ID); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return applier, repo, st.ID
}

func TestPullRequestExplicitApprovalCreateDuplicateAndStatus(t *testing.T) {
	t.Parallel()
	eng, _, id := completedAppliedWorkflow(t, true)
	pulls := newFakePullRequests()
	eng.Pulls = pulls
	ctx := context.Background()

	preview, err := eng.PullRequest(ctx, id, PullRequestRequest{BaseBranch: "main"})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.Approved || preview.Existing || preview.SubjectHash == "" || preview.Repository != "imhttran/Detent" {
		t.Fatalf("preview outcome = %+v", preview)
	}
	if preview.HeadBranch != "detent/"+id || preview.Title != "Detent workflow "+id {
		t.Fatalf("preview defaults = %+v", preview)
	}
	if len(pulls.commitCalls) != 0 || len(pulls.branchCalls) != 0 || len(pulls.createCalls) != 0 || pulls.listCalls != 0 {
		t.Fatalf("preview called GitHub client: %+v", pulls)
	}
	st, err := state.NewStore(eng.VarRoot, id).Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.PullRequest != nil || len(st.Approvals) == 0 {
		t.Fatalf("preview mutated state: %+v", st)
	}
	approvalsBefore := len(st.Approvals)
	for _, e := range readEvents(t, eng.VarRoot, id) {
		if e.Type == state.EventPullRequest || (e.Type == state.EventApproval && e.Detail["kind"] == state.ApprovalPullRequest) {
			t.Fatalf("preview emitted event %+v", e)
		}
	}

	if _, err := eng.PullRequest(ctx, id, PullRequestRequest{BaseBranch: "main", Approve: true, SubjectHash: "wrong-hash"}); err == nil || !strings.Contains(err.Error(), "stale or mismatched") {
		t.Fatalf("wrong subject error = %v", err)
	}
	if len(pulls.commitCalls) != 0 || len(pulls.createCalls) != 0 {
		t.Fatalf("stale approval reached GitHub client")
	}

	approved, err := eng.PullRequest(ctx, id, PullRequestRequest{BaseBranch: "main", Approve: true, SubjectHash: preview.SubjectHash})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if !approved.Approved || approved.Existing || approved.PullRequest == nil || approved.PullRequest.Number != 1 {
		t.Fatalf("approved outcome = %+v", approved)
	}
	if approved.PullRequest.URL != "https://github.com/imhttran/Detent/pull/1" {
		t.Fatalf("pull request URL = %q", approved.PullRequest.URL)
	}
	if len(pulls.commitCalls) != 1 || len(pulls.branchCalls) != 1 || len(pulls.createCalls) != 1 {
		t.Fatalf("client calls: commit=%d branch=%d create=%d", len(pulls.commitCalls), len(pulls.branchCalls), len(pulls.createCalls))
	}
	commit := pulls.commitCalls[0]
	if commit.Repository != "imhttran/Detent" || commit.BaseBranch != "main" || commit.ExpectedBaseSHA != preview.SourceHead {
		t.Fatalf("commit request = %+v", commit)
	}
	if len(commit.Changes) != 1 || commit.Changes[0].Path != "README.md" || string(commit.Changes[0].Content) != "documented change\n" {
		t.Fatalf("commit changes = %+v", commit.Changes)
	}
	if !strings.Contains(commit.Message, "Detent-Workflow: "+id) || !strings.Contains(commit.Message, "Related-Issue: https://github.com/imhttran/Detent/issues/15") {
		t.Fatalf("commit message = %q", commit.Message)
	}
	spec := pulls.createCalls[0]
	if spec.HeadBranch != "detent/"+id || spec.BaseBranch != "main" || !strings.Contains(spec.Body, "https://github.com/imhttran/Detent/issues/15") || !strings.Contains(spec.Body, "<!-- detent:workflow="+id+" pull_request="+preview.SubjectHash+" -->") {
		t.Fatalf("pull request spec = %+v", spec)
	}
	for _, forbidden := range []string{"Issue title", "Issue body", "documented change"} {
		if strings.Contains(spec.Body, forbidden) {
			t.Fatalf("pull request body leaked %q: %s", forbidden, spec.Body)
		}
	}

	st, err = state.NewStore(eng.VarRoot, id).Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.PullRequest == nil || st.PullRequest.Number != 1 || st.PullRequest.HeadSHA != strings.Repeat("c", 40) || st.PullRequest.URL != approved.PullRequest.URL {
		t.Fatalf("linked pull request = %+v", st.PullRequest)
	}
	if len(st.Approvals) != approvalsBefore+1 {
		t.Fatalf("approvals = %d, want %d", len(st.Approvals), approvalsBefore+1)
	}
	approval := st.Approvals[len(st.Approvals)-1]
	if approval.Kind != state.ApprovalPullRequest || approval.Decision != state.DecisionApproved || approval.Actor != state.ActorHuman || approval.SubjectHash != preview.SubjectHash {
		t.Fatalf("pull request approval = %+v", approval)
	}
	if countEvents(readEvents(t, eng.VarRoot, id), state.EventPullRequest, "created") != 1 {
		t.Fatalf("missing pull_request created event")
	}

	// Repeating the same approved delivery returns the linked PR, never duplicates.
	duplicate, err := eng.PullRequest(ctx, id, PullRequestRequest{BaseBranch: "main", Approve: true, SubjectHash: preview.SubjectHash})
	if err != nil {
		t.Fatalf("duplicate approve: %v", err)
	}
	if !duplicate.Existing || duplicate.PullRequest == nil || duplicate.PullRequest.Number != 1 {
		t.Fatalf("duplicate outcome = %+v", duplicate)
	}
	if len(pulls.commitCalls) != 1 || len(pulls.branchCalls) != 1 || len(pulls.createCalls) != 1 {
		t.Fatalf("duplicate delivery called GitHub client again: commit=%d branch=%d create=%d", len(pulls.commitCalls), len(pulls.branchCalls), len(pulls.createCalls))
	}

	// Different approved inputs cannot create a second pull request for the workflow.
	otherSubject := PullRequestSubjectHash(preview.DiffHash, preview.Repository, "develop", preview.HeadBranch, preview.SourceHead)
	if _, err := eng.PullRequest(ctx, id, PullRequestRequest{BaseBranch: "develop", Approve: true, SubjectHash: otherSubject}); err == nil || !strings.Contains(err.Error(), "different approved inputs") {
		t.Fatalf("different base error = %v", err)
	}
	if _, err := eng.PullRequest(ctx, id, PullRequestRequest{BaseBranch: "develop"}); err == nil || !strings.Contains(err.Error(), "different approved inputs") {
		t.Fatalf("different base preview error = %v", err)
	}

	pulls.mu.Lock()
	pulls.statuses[1] = github.PullRequestStatus{
		PullRequest:   github.PullRequest{Number: 1},
		Checks:        github.CheckSummary{State: "pending", CheckRuns: []github.CheckRun{{Name: "unit", Status: "in_progress"}}},
		Reviews:       []github.Review{{Author: "alice", State: "APPROVED"}},
		ReviewSummary: github.ReviewSummary{Approved: 1},
	}
	pulls.mu.Unlock()
	observation, err := eng.PullRequestStatus(ctx, id, "")
	if err != nil {
		t.Fatalf("PullRequestStatus: %v", err)
	}
	if observation.WorkflowID != id || observation.PullRequest.Number != 1 || observation.Checks.State != "pending" || observation.ReviewSummary.Approved != 1 {
		t.Fatalf("observation = %+v", observation)
	}
	if _, err := eng.PullRequestStatus(ctx, id, "other/Detent"); err == nil || !strings.Contains(err.Error(), "not other/Detent") {
		t.Fatalf("mismatched status repository error = %v", err)
	}
}

func TestPullRequestAdoptsExistingMarkerAndRefusesConflict(t *testing.T) {
	t.Parallel()
	eng, _, id := completedAppliedWorkflow(t, false)
	pulls := newFakePullRequests()
	eng.Pulls = pulls
	ctx := context.Background()
	preview, err := eng.PullRequest(ctx, id, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main"})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	marker := "<!-- detent:workflow=" + id + " pull_request=" + preview.SubjectHash + " -->"
	pulls.open = []github.PullRequest{{
		Repository: "imhttran/Detent", Number: 7, URL: "https://github.com/imhttran/Detent/pull/7",
		Title: "Existing Detent PR", State: "open", HeadBranch: preview.HeadBranch, BaseBranch: "main",
		HeadSHA: strings.Repeat("d", 40), BaseSHA: preview.SourceHead, Body: "body\n" + marker + "\n",
	}}
	out, err := eng.PullRequest(ctx, id, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview.SubjectHash})
	if err != nil {
		t.Fatalf("adopt existing PR: %v", err)
	}
	if !out.Existing || out.PullRequest == nil || out.PullRequest.Number != 7 {
		t.Fatalf("adopt outcome = %+v", out)
	}
	if len(pulls.commitCalls) != 0 || len(pulls.branchCalls) != 0 || len(pulls.createCalls) != 0 {
		t.Fatalf("adoption created new remote state")
	}
	if countEvents(readEvents(t, eng.VarRoot, id), state.EventPullRequest, "deduplicated") != 1 {
		t.Fatalf("missing pull_request deduplicated event")
	}

	eng2, _, id2 := completedAppliedWorkflow(t, false)
	pulls2 := newFakePullRequests()
	eng2.Pulls = pulls2
	preview2, err := eng2.PullRequest(ctx, id2, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main"})
	if err != nil {
		t.Fatalf("second preview: %v", err)
	}
	pulls2.open = []github.PullRequest{{
		Repository: "imhttran/Detent", Number: 9, Title: "Someone else PR", State: "open",
		HeadBranch: preview2.HeadBranch, BaseBranch: "main", Body: "unrelated body",
	}}
	if _, err := eng2.PullRequest(ctx, id2, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview2.SubjectHash}); err == nil || !strings.Contains(err.Error(), "not owned") {
		t.Fatalf("conflicting open PR error = %v", err)
	}
	if len(pulls2.createCalls) != 0 || len(pulls2.commitCalls) != 0 {
		t.Fatalf("conflicting PR was overwritten")
	}
	st2, err := state.NewStore(eng2.VarRoot, id2).Load()
	if err != nil {
		t.Fatal(err)
	}
	if st2.PullRequest == nil || st2.PullRequest.Number != 0 || st2.PullRequest.Error == "" {
		t.Fatalf("pending conflict state = %+v", st2.PullRequest)
	}
	if countEvents(readEvents(t, eng2.VarRoot, id2), state.EventPullRequest, "failed") != 1 {
		t.Fatalf("missing pull_request failed event")
	}
}

func TestPullRequestRejectsChangedSourceBaseline(t *testing.T) {
	t.Parallel()
	eng, repo, id := completedAppliedWorkflow(t, false)
	pulls := newFakePullRequests()
	eng.Pulls = pulls
	ctx := context.Background()
	req := PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main"}
	preview, err := eng.PullRequest(ctx, id, req)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	writeRepoFile(t, repo, "README.md", "changed after apply\n")
	if _, err := eng.PullRequest(ctx, id, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview.SubjectHash}); err == nil || !strings.Contains(err.Error(), "source") {
		t.Fatalf("changed source error = %v", err)
	}
	if len(pulls.commitCalls) != 0 || len(pulls.createCalls) != 0 {
		t.Fatalf("changed source reached GitHub client")
	}

	eng2, _, id2 := completedAppliedWorkflow(t, false)
	pulls2 := newFakePullRequests()
	pulls2.createCommitFn = func(github.CreateCommitRequest) (string, error) {
		return "", fmt.Errorf("%w: branch \"main\" moved", github.ErrBaseBranchChanged)
	}
	eng2.Pulls = pulls2
	preview2, err := eng2.PullRequest(ctx, id2, req)
	if err != nil {
		t.Fatalf("second preview: %v", err)
	}
	if _, err := eng2.PullRequest(ctx, id2, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview2.SubjectHash}); err == nil || !strings.Contains(err.Error(), "base branch changed") {
		t.Fatalf("changed remote base error = %v", err)
	}
	if len(pulls2.branchCalls) != 0 || len(pulls2.createCalls) != 0 {
		t.Fatalf("changed remote base created branch/PR")
	}
	st, err := state.NewStore(eng2.VarRoot, id2).Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.PullRequest == nil || st.PullRequest.Error == "" || st.PullRequest.Number != 0 {
		t.Fatalf("changed remote base state = %+v", st.PullRequest)
	}
}

func TestPullRequestRetriesPartialFailureAndDeniedPermission(t *testing.T) {
	t.Parallel()
	eng, _, id := completedAppliedWorkflow(t, false)
	pulls := newFakePullRequests()
	createAttempts := 0
	pulls.createPRFn = func(spec github.PullRequestSpec) (github.PullRequest, error) {
		createAttempts++
		if createAttempts == 1 {
			return github.PullRequest{}, &github.APIError{Method: "POST", Path: "/repos/imhttran/Detent/pulls", StatusCode: 503, Message: "temporarily unavailable"}
		}
		return github.PullRequest{
			Repository: spec.Repository, Number: 3, URL: "https://github.com/imhttran/Detent/pull/3",
			Title: spec.Title, State: "open", HeadBranch: spec.HeadBranch, BaseBranch: spec.BaseBranch,
		}, nil
	}
	eng.Pulls = pulls
	ctx := context.Background()
	preview, err := eng.PullRequest(ctx, id, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main"})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := eng.PullRequest(ctx, id, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview.SubjectHash}); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("first create error = %v", err)
	}
	st, err := state.NewStore(eng.VarRoot, id).Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.PullRequest == nil || st.PullRequest.Number != 0 || st.PullRequest.HeadSHA == "" || st.PullRequest.Error == "" {
		t.Fatalf("partial failure state = %+v", st.PullRequest)
	}
	if len(pulls.commitCalls) != 1 || len(pulls.branchCalls) != 1 || len(pulls.createCalls) == 0 {
		t.Fatalf("first attempt calls: commit=%d branch=%d create=%d", len(pulls.commitCalls), len(pulls.branchCalls), len(pulls.createCalls))
	}
	out, err := eng.PullRequest(ctx, id, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview.SubjectHash})
	if err != nil {
		t.Fatalf("retry approve: %v", err)
	}
	if out.Existing || out.PullRequest == nil || out.PullRequest.Number != 3 {
		t.Fatalf("retry outcome = %+v", out)
	}
	if len(pulls.commitCalls) != 1 {
		t.Fatalf("retry created a second commit: %d", len(pulls.commitCalls))
	}
	st, err = state.NewStore(eng.VarRoot, id).Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.PullRequest.Number != 3 || st.PullRequest.Error != "" {
		t.Fatalf("final linked PR = %+v", st.PullRequest)
	}

	// A lost create response is reconciled by finding the marker PR; no duplicate is made.
	eng2, _, id2 := completedAppliedWorkflow(t, false)
	pulls2 := newFakePullRequests()
	pulls2.createPRFn = func(spec github.PullRequestSpec) (github.PullRequest, error) {
		pr := github.PullRequest{
			Repository: spec.Repository, Number: 11, URL: "https://github.com/imhttran/Detent/pull/11",
			Title: spec.Title, State: "open", HeadBranch: spec.HeadBranch, BaseBranch: spec.BaseBranch, Body: spec.Body,
		}
		pulls2.mu.Lock()
		pulls2.open = append(pulls2.open, pr)
		pulls2.mu.Unlock()
		return github.PullRequest{}, errors.New("connection reset after create")
	}
	eng2.Pulls = pulls2
	preview2, err := eng2.PullRequest(ctx, id2, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main"})
	if err != nil {
		t.Fatalf("second workflow preview: %v", err)
	}
	adopted, err := eng2.PullRequest(ctx, id2, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview2.SubjectHash})
	if err != nil || !adopted.Existing || adopted.PullRequest == nil || adopted.PullRequest.Number != 11 {
		t.Fatalf("lost response reconciliation = %+v, %v", adopted, err)
	}
	if len(pulls2.createCalls) != 1 {
		t.Fatalf("lost response created duplicate PR calls = %d", len(pulls2.createCalls))
	}

	// Denied permission fails closed and stores a redacted reason.
	eng3, _, id3 := completedAppliedWorkflow(t, false)
	pulls3 := newFakePullRequests()
	secret := "ghp_secretToken1234567890abcdef"
	pulls3.createCommitFn = func(github.CreateCommitRequest) (string, error) {
		return "", &github.APIError{Method: "POST", Path: "/repos/imhttran/Detent/git/blobs", StatusCode: 403, Message: "Resource not accessible by token " + secret}
	}
	eng3.Pulls = pulls3
	preview3, err := eng3.PullRequest(ctx, id3, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main"})
	if err != nil {
		t.Fatalf("third workflow preview: %v", err)
	}
	if _, err := eng3.PullRequest(ctx, id3, PullRequestRequest{Repository: "imhttran/Detent", BaseBranch: "main", Approve: true, SubjectHash: preview3.SubjectHash}); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("denied permission error = %v", err)
	}
	st3, err := state.NewStore(eng3.VarRoot, id3).Load()
	if err != nil {
		t.Fatal(err)
	}
	if st3.PullRequest == nil || !strings.Contains(st3.PullRequest.Error, "HTTP 403") || strings.Contains(st3.PullRequest.Error, secret) || !strings.Contains(st3.PullRequest.Error, "[REDACTED]") {
		t.Fatalf("denied permission state error = %q", st3.PullRequest.Error)
	}
	if countEvents(readEvents(t, eng3.VarRoot, id3), state.EventPullRequest, "failed") != 1 {
		t.Fatalf("missing pull_request failed event")
	}
}
