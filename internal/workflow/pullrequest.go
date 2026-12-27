package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/imhttran/Detent/internal/github"
	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

// PullRequestRequest configures operator-approved delivery of an applied
// workflow diff as a branch and GitHub pull request.
type PullRequestRequest struct {
	Repository  string
	BaseBranch  string
	HeadBranch  string
	Title       string
	Approve     bool
	SubjectHash string
}

// PullRequestOutcome describes a preview or completed pull request delivery.
type PullRequestOutcome struct {
	WorkflowID        string              `json:"workflow_id"`
	Repository        string              `json:"repository"`
	BaseBranch        string              `json:"base_branch"`
	HeadBranch        string              `json:"head_branch"`
	Title             string              `json:"title"`
	DiffHash          string              `json:"diff_hash"`
	SourceFingerprint string              `json:"source_fingerprint"`
	SourceHead        string              `json:"source_head"`
	SubjectHash       string              `json:"subject_hash"`
	Approved          bool                `json:"approved"`
	Existing          bool                `json:"existing,omitempty"`
	PullRequest       *github.PullRequest `json:"pull_request,omitempty"`
}

// PullRequestObservation is the live pull request, CI, and review state
// reported for a completed workflow.
type PullRequestObservation struct {
	WorkflowID    string               `json:"workflow_id"`
	PullRequest   github.PullRequest   `json:"pull_request"`
	Checks        github.CheckSummary  `json:"checks"`
	Reviews       []github.Review      `json:"reviews"`
	ReviewSummary github.ReviewSummary `json:"review_summary"`
}

// PullRequestSubjectHash binds a pull request approval to the applied diff,
// repository, target base branch, head branch, and applied source commit.
func PullRequestSubjectHash(diffHash, repository, baseBranch, headBranch, sourceHead string) string {
	h := sha256.New()
	fmt.Fprintf(h, "detent-pull-request-v1\x00diff=%s\x00repo=%s\x00base=%s\x00head=%s\x00source=%s\x00", diffHash, repository, baseBranch, headBranch, sourceHead)
	return hex.EncodeToString(h.Sum(nil))
}

func isObjectID(id string) bool {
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

func (e *Engine) readAppliedRecord(store *state.Store, st *state.State) (*AppliedRecord, error) {
	data, err := os.ReadFile(filepath.Join(store.Dir(), "applied.json"))
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("workflow %s has not been applied; run detent apply %s first", st.ID, st.ID)
	}
	if err != nil {
		return nil, fmt.Errorf("workflow %s: read applied record: %w", st.ID, err)
	}
	var rec AppliedRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("workflow %s: decode applied record: %w", st.ID, err)
	}
	if rec.WorkflowID != st.ID {
		return nil, fmt.Errorf("workflow %s applied record belongs to workflow %q", st.ID, rec.WorkflowID)
	}
	if rec.PlanRevision != st.PlanRevision {
		return nil, fmt.Errorf("workflow %s applied record is for plan revision %d, current revision is %d", st.ID, rec.PlanRevision, st.PlanRevision)
	}
	if rec.DiffHash == "" {
		return nil, fmt.Errorf("workflow %s applied record has no diff hash", st.ID)
	}
	if rec.SourceFingerprint == "" || rec.SourceFingerprint != st.SourceFingerprint {
		return nil, fmt.Errorf("workflow %s applied record does not match the workflow source baseline", st.ID)
	}
	if !isObjectID(rec.SourceHead) {
		return nil, fmt.Errorf("workflow %s applied record has no valid source HEAD; start a fresh workflow and apply it before creating a pull request", st.ID)
	}
	if rec.AppliedSourceFingerprint == "" {
		return nil, fmt.Errorf("workflow %s applied record has no post-apply source fingerprint; start a fresh workflow and apply it before creating a pull request", st.ID)
	}
	approval := st.FindApproval(state.ApprovalRelease, "", rec.DiffHash, st.PlanRevision)
	if approval == nil || approval.Decision != state.DecisionApproved {
		return nil, fmt.Errorf("workflow %s applied diff does not match a release approval; refusing to create a pull request", st.ID)
	}
	return &rec, nil
}

func (e *Engine) validatePullRequestWorkspace(st *state.State, rec *AppliedRecord) (*workspace.Workspace, []workspace.Change, error) {
	ws, err := workspace.Open(e.RepoRoot, e.VarRoot, st.ID, st.Baseline)
	if err != nil {
		return nil, nil, err
	}
	dirty, err := ws.Dirty()
	if err != nil {
		return nil, nil, err
	}
	if dirty {
		return nil, nil, fmt.Errorf("workflow %s workspace has unapproved changes; refusing to create a pull request", st.ID)
	}
	diff, err := ws.CumulativeDiff()
	if err != nil {
		return nil, nil, err
	}
	if workspace.DiffHash(diff) != rec.DiffHash {
		return nil, nil, fmt.Errorf("workflow %s workspace diff no longer matches the applied diff; start a fresh workflow", st.ID)
	}
	if len(bytes.TrimSpace(diff)) == 0 {
		return nil, nil, fmt.Errorf("workflow %s has no applied changes to deliver in a pull request", st.ID)
	}
	currentHead, err := workspace.SourceHead(e.RepoRoot)
	if err != nil {
		return nil, nil, err
	}
	if currentHead != rec.SourceHead {
		return nil, nil, fmt.Errorf("workflow %s source HEAD changed since apply (expected %s, found %s); start a fresh workflow and apply against the current source", st.ID, rec.SourceHead, currentHead)
	}
	fingerprint, err := workspace.SourceFingerprint(e.RepoRoot)
	if err != nil {
		return nil, nil, err
	}
	if fingerprint != rec.AppliedSourceFingerprint {
		return nil, nil, fmt.Errorf("workflow %s source repository changed since apply; start a fresh workflow and review against the updated source", st.ID)
	}
	if err := ws.VerifyBaselineMatchesSource(e.RepoRoot); err != nil {
		return nil, nil, fmt.Errorf("workflow %s: %w", st.ID, err)
	}
	changes, err := ws.ApprovedChanges()
	if err != nil {
		return nil, nil, err
	}
	if len(changes) == 0 {
		return nil, nil, fmt.Errorf("workflow %s has no applied changes to deliver in a pull request", st.ID)
	}
	return ws, changes, nil
}

func (e *Engine) resolvePullRequestRepository(st *state.State, raw string) (github.RepositoryRef, error) {
	if strings.TrimSpace(raw) != "" {
		return github.ParseRepository(raw)
	}
	remote, err := workspace.RemoteRepository(e.RepoRoot)
	if err != nil {
		return github.RepositoryRef{}, fmt.Errorf("workflow: resolve pull request repository from origin remote: %w", err)
	}
	if strings.TrimSpace(remote) != "" {
		return github.ParseRepository(remote)
	}
	if st != nil && st.Issue != nil {
		return github.ParseRepository(st.Issue.Repository)
	}
	return github.RepositoryRef{}, fmt.Errorf("workflow: pull request repository is required; pass --repository <owner>/<repo> or configure a GitHub origin remote")
}

func pullRequestIssueRef(st *state.State) (*github.Ref, error) {
	if st.Issue == nil {
		return nil, nil
	}
	ref, err := github.NewRef(st.Issue.Repository, st.Issue.Number)
	if err != nil {
		return nil, fmt.Errorf("workflow %s has an invalid linked GitHub issue: %w", st.ID, err)
	}
	return &ref, nil
}

func normalizePullRequestTitle(raw, workflowID string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = "Detent workflow " + workflowID
	}
	return github.NormalizePullRequestTitle(raw)
}

func pullRequestMarker(workflowID, subjectHash string) string {
	return fmt.Sprintf("<!-- detent:workflow=%s pull_request=%s -->", workflowID, subjectHash)
}

func pullRequestURL(repo github.RepositoryRef, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo.String(), number)
}

func buildPullRequestBody(st *state.State, rec *AppliedRecord, repo github.RepositoryRef, baseBranch, headBranch string, issueRef *github.Ref, marker string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Detent workflow `%s` (plan revision `%d`) delivered applied diff `%s`.\n\n", st.ID, st.PlanRevision, rec.DiffHash)
	fmt.Fprintf(&b, "- Repository: `%s`\n", repo.String())
	fmt.Fprintf(&b, "- Target branch: `%s`\n", baseBranch)
	fmt.Fprintf(&b, "- Head branch: `%s`\n", headBranch)
	fmt.Fprintf(&b, "- Source baseline: `%s`\n", rec.SourceFingerprint)
	fmt.Fprintf(&b, "- Applied source commit: `%s`\n", rec.SourceHead)
	if issueRef != nil {
		fmt.Fprintf(&b, "- Related issue: %s\n", issueRef.URL())
	}
	b.WriteString("\nThis pull request was created from an operator-approved applied workflow diff. Detent does not merge pull requests or bypass repository rules.\n\n")
	b.WriteString(marker)
	b.WriteString("\n")
	return b.String()
}

func buildPullRequestCommitMessage(st *state.State, rec *AppliedRecord, issueRef *github.Ref) string {
	var b strings.Builder
	fmt.Fprintf(&b, "detent: workflow %s plan revision %d\n\n", st.ID, st.PlanRevision)
	fmt.Fprintf(&b, "Detent-Workflow: %s\n", st.ID)
	fmt.Fprintf(&b, "Applied-Diff-SHA256: %s\n", rec.DiffHash)
	if issueRef != nil {
		fmt.Fprintf(&b, "Related-Issue: %s\n", issueRef.URL())
	}
	return strings.TrimRight(b.String(), "\n")
}

func pullRequestFromLink(link *state.PullRequestLink) github.PullRequest {
	return github.PullRequest{
		Repository: link.Repository,
		Number:     link.Number,
		URL:        link.URL,
		Title:      link.Title,
		State:      link.State,
		HeadBranch: link.HeadBranch,
		BaseBranch: link.BaseBranch,
		HeadSHA:    link.HeadSHA,
		BaseSHA:    link.BaseSHA,
	}
}

func ensurePullRequestBranch(ctx context.Context, client github.PullRequestClient, repository, branch, commitSHA string) error {
	ref, err := client.GetBranchRef(ctx, repository, branch)
	if err == nil {
		if ref != commitSHA {
			return fmt.Errorf("branch %q already exists at %s, expected %s; refusing to overwrite", branch, ref, commitSHA)
		}
		return nil
	}
	if !github.IsNotFound(err) {
		return err
	}
	if cerr := client.CreateBranchRef(ctx, repository, branch, commitSHA); cerr != nil {
		if ref2, gerr := client.GetBranchRef(ctx, repository, branch); gerr == nil && ref2 == commitSHA {
			return nil
		}
		return cerr
	}
	return nil
}

func (e *Engine) listMarkedPullRequests(ctx context.Context, repository, headBranch, baseBranch, marker string) ([]github.PullRequest, error) {
	open, err := e.Pulls.ListOpenPullRequests(ctx, repository, headBranch, baseBranch)
	if err != nil {
		return nil, err
	}
	var marked []github.PullRequest
	for _, pr := range open {
		if strings.Contains(pr.Body, marker) {
			marked = append(marked, pr)
		}
	}
	return marked, nil
}

// PullRequest previews or explicitly approves and delivers an applied workflow
// diff as a branch and pull request. Without Approve it performs no mutation
// and returns the subject hash required for the explicit approval invocation.
func (e *Engine) PullRequest(ctx context.Context, id string, req PullRequestRequest) (*PullRequestOutcome, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("workflow: pull request requires a workflow id")
	}
	req.Repository = strings.TrimSpace(req.Repository)
	req.BaseBranch = strings.TrimSpace(req.BaseBranch)
	req.HeadBranch = strings.TrimSpace(req.HeadBranch)
	req.Title = strings.TrimSpace(req.Title)
	req.SubjectHash = strings.TrimSpace(req.SubjectHash)
	if req.BaseBranch == "" {
		return nil, fmt.Errorf("workflow: pull request target base branch is required")
	}
	if err := github.ValidateBranchName(req.BaseBranch); err != nil {
		return nil, fmt.Errorf("workflow: invalid pull request base branch: %w", err)
	}
	if req.HeadBranch == "" {
		req.HeadBranch = "detent/" + id
	}
	if err := github.ValidateBranchName(req.HeadBranch); err != nil {
		return nil, fmt.Errorf("workflow: invalid pull request head branch: %w", err)
	}
	if req.BaseBranch == req.HeadBranch {
		return nil, fmt.Errorf("workflow: pull request head branch %q must differ from base branch", req.HeadBranch)
	}
	if req.Approve {
		if req.SubjectHash == "" {
			return nil, fmt.Errorf("workflow: pull request approval requires the subject hash printed by a preview invocation")
		}
	} else if req.SubjectHash != "" {
		return nil, fmt.Errorf("workflow: pull request subject hash requires --approve")
	}
	title, err := normalizePullRequestTitle(req.Title, id)
	if err != nil {
		return nil, fmt.Errorf("workflow: invalid pull request title: %w", err)
	}

	store := state.NewStore(e.VarRoot, id)
	if req.Approve {
		unlock, lerr := lockExisting(store)
		if lerr != nil {
			return nil, lerr
		}
		defer unlock()
	}
	st, err := store.Load()
	if err != nil {
		return nil, err
	}
	if st.Status != state.StatusCompleted {
		return nil, fmt.Errorf("workflow %s is %s, not completed; pull request delivery requires a completed and applied workflow", id, st.Status)
	}
	rec, err := e.readAppliedRecord(store, st)
	if err != nil {
		return nil, err
	}
	repo, err := e.resolvePullRequestRepository(st, req.Repository)
	if err != nil {
		return nil, err
	}
	issueRef, err := pullRequestIssueRef(st)
	if err != nil {
		return nil, err
	}
	subject := PullRequestSubjectHash(rec.DiffHash, repo.String(), req.BaseBranch, req.HeadBranch, rec.SourceHead)
	if req.Approve && req.SubjectHash != subject {
		return nil, fmt.Errorf("workflow: pull request approval is stale or mismatched: subject hash %q does not match the current applied diff and target branch %q (expected %s); rerun without --approve for a fresh preview", req.SubjectHash, req.BaseBranch, subject)
	}
	if st.PullRequest != nil {
		if st.PullRequest.Number > 0 {
			if st.PullRequest.SubjectHash != subject || !strings.EqualFold(st.PullRequest.Repository, repo.String()) ||
				st.PullRequest.BaseBranch != req.BaseBranch || st.PullRequest.HeadBranch != req.HeadBranch {
				return nil, fmt.Errorf("workflow %s already has pull request #%d linked for different approved inputs; refusing to create another pull request", id, st.PullRequest.Number)
			}
			pr := pullRequestFromLink(st.PullRequest)
			outTitle := st.PullRequest.Title
			if outTitle == "" {
				outTitle = title
			}
			return &PullRequestOutcome{
				WorkflowID: id, Repository: repo.String(), BaseBranch: req.BaseBranch, HeadBranch: req.HeadBranch,
				Title: outTitle, DiffHash: rec.DiffHash, SourceFingerprint: rec.SourceFingerprint, SourceHead: rec.SourceHead,
				SubjectHash: subject, Approved: req.Approve, Existing: true, PullRequest: &pr,
			}, nil
		}
		if st.PullRequest.SubjectHash != "" && st.PullRequest.SubjectHash != subject {
			return nil, fmt.Errorf("workflow %s has an incomplete pull request delivery for a different approval subject; inspect state before retrying", id)
		}
	}

	ws, changes, err := e.validatePullRequestWorkspace(st, rec)
	if err != nil {
		return nil, err
	}
	if !req.Approve {
		return &PullRequestOutcome{
			WorkflowID: id, Repository: repo.String(), BaseBranch: req.BaseBranch, HeadBranch: req.HeadBranch,
			Title: title, DiffHash: rec.DiffHash, SourceFingerprint: rec.SourceFingerprint, SourceHead: rec.SourceHead,
			SubjectHash: subject, Approved: false,
		}, nil
	}
	if e.Pulls == nil {
		return nil, fmt.Errorf("workflow: GitHub pull request client is not configured for workflow %s", id)
	}
	ev, err := state.OpenEvents(store.EventsPath(), e.Clock)
	if err != nil {
		return nil, err
	}
	defer ev.Close()
	policy, err := parsePersistedApprovalPolicy(st)
	if err != nil {
		return nil, err
	}
	s := &session{e: e, store: store, ws: ws, st: st, ev: ev, policy: policy, now: e.now}
	now := e.now()
	approval := st.FindApproval(state.ApprovalPullRequest, "", subject, st.PlanRevision)
	if approval != nil && approval.Decision != state.DecisionApproved {
		return nil, fmt.Errorf("workflow %s pull request approval for this applied diff and target branch was rejected; choose different inputs or start a fresh workflow", id)
	}
	if approval == nil {
		st.Approvals = append(st.Approvals, state.Approval{
			Kind: state.ApprovalPullRequest, SubjectHash: subject, Revision: st.PlanRevision,
			Decision: state.DecisionApproved, Actor: state.ActorHuman, Policy: policy.String(), At: now,
		})
		s.emit(state.ActorHuman, "", 0, state.EventApproval, state.DecisionApproved, "", map[string]any{
			"kind": state.ApprovalPullRequest, "revision": st.PlanRevision, "subject_hash": subject,
			"channel": "operator_command", "policy": policy.String(),
		})
	}
	if s.auditErr != nil {
		return nil, s.auditErr
	}
	if st.PullRequest == nil {
		st.PullRequest = &state.PullRequestLink{
			Repository: repo.String(), BaseBranch: req.BaseBranch, HeadBranch: req.HeadBranch,
			Title: title, SubjectHash: subject, CreatedAt: now, UpdatedAt: now,
		}
	}
	st.PullRequest.Repository = repo.String()
	st.PullRequest.BaseBranch = req.BaseBranch
	st.PullRequest.HeadBranch = req.HeadBranch
	st.PullRequest.Title = title
	st.PullRequest.SubjectHash = subject
	st.PullRequest.Error = ""
	st.PullRequest.Attempts++
	st.PullRequest.UpdatedAt = now
	if err := s.save(); err != nil {
		return nil, err
	}

	marker := pullRequestMarker(id, subject)
	body := buildPullRequestBody(st, rec, repo, req.BaseBranch, req.HeadBranch, issueRef, marker)
	commitMessage := buildPullRequestCommitMessage(st, rec, issueRef)

	open, err := e.Pulls.ListOpenPullRequests(ctx, repo.String(), req.HeadBranch, req.BaseBranch)
	if err != nil {
		return nil, s.failPullRequest(err)
	}
	var marked []github.PullRequest
	for _, pr := range open {
		if strings.Contains(pr.Body, marker) {
			marked = append(marked, pr)
		}
	}
	if len(marked) > 1 {
		return nil, s.failPullRequest(fmt.Errorf("multiple open pull requests match workflow %s and approval subject %s", id, subject))
	}
	if len(marked) == 1 {
		return s.adoptPullRequest(&marked[0], rec, repo, req.BaseBranch, req.HeadBranch, title, subject)
	}
	if len(open) > 0 {
		return nil, s.failPullRequest(fmt.Errorf("branch %q already has an open pull request for %q that is not owned by workflow %s; refusing to create a duplicate", req.HeadBranch, req.BaseBranch, id))
	}

	headSHA := st.PullRequest.HeadSHA
	if headSHA == "" {
		githubChanges := make([]github.FileChange, 0, len(changes))
		for _, change := range changes {
			githubChanges = append(githubChanges, github.FileChange{
				Path: change.Path, Mode: change.Mode, Content: change.Content, Deleted: change.Deleted,
			})
		}
		created, cerr := e.Pulls.CreateCommit(ctx, github.CreateCommitRequest{
			Repository: repo.String(), BaseBranch: req.BaseBranch, ExpectedBaseSHA: rec.SourceHead,
			Message: commitMessage, Changes: githubChanges,
		})
		if cerr != nil {
			return nil, s.failPullRequest(cerr)
		}
		headSHA = created
		st.PullRequest.HeadSHA = headSHA
		st.PullRequest.BaseSHA = rec.SourceHead
		st.PullRequest.UpdatedAt = e.now()
		if err := s.save(); err != nil {
			return nil, err
		}
	}
	baseRef, err := e.Pulls.GetBranchRef(ctx, repo.String(), req.BaseBranch)
	if err != nil {
		return nil, s.failPullRequest(err)
	}
	if baseRef != rec.SourceHead {
		return nil, s.failPullRequest(fmt.Errorf("%w: branch %q is at %s, expected %s; start a fresh workflow and review against the updated source", github.ErrBaseBranchChanged, req.BaseBranch, baseRef, rec.SourceHead))
	}
	if err := ensurePullRequestBranch(ctx, e.Pulls, repo.String(), req.HeadBranch, headSHA); err != nil {
		return nil, s.failPullRequest(err)
	}
	pr, err := e.Pulls.CreatePullRequest(ctx, github.PullRequestSpec{
		Repository: repo.String(), HeadBranch: req.HeadBranch, BaseBranch: req.BaseBranch, Title: title, Body: body,
	})
	if err != nil {
		recovered, rerr := e.listMarkedPullRequests(ctx, repo.String(), req.HeadBranch, req.BaseBranch, marker)
		if rerr == nil {
			if len(recovered) == 1 {
				return s.adoptPullRequest(&recovered[0], rec, repo, req.BaseBranch, req.HeadBranch, title, subject)
			}
			if len(recovered) > 1 {
				return nil, s.failPullRequest(fmt.Errorf("multiple open pull requests match workflow %s after an ambiguous create response", id))
			}
		}
		return nil, s.failPullRequest(err)
	}
	return s.recordCreatedPullRequest(&pr, rec, repo, req.BaseBranch, req.HeadBranch, title, subject, headSHA)
}

func (s *session) adoptPullRequest(pr *github.PullRequest, rec *AppliedRecord, repo github.RepositoryRef, baseBranch, headBranch, title, subject string) (*PullRequestOutcome, error) {
	if pr == nil || pr.Number <= 0 {
		return nil, s.failPullRequest(fmt.Errorf("GitHub returned a pull request without a positive number"))
	}
	if pr.Repository != "" && !strings.EqualFold(pr.Repository, repo.String()) {
		return nil, s.failPullRequest(fmt.Errorf("pull request repository %q does not match %q", pr.Repository, repo.String()))
	}
	if pr.HeadBranch != "" && pr.HeadBranch != headBranch {
		return nil, s.failPullRequest(fmt.Errorf("pull request head branch %q does not match %q", pr.HeadBranch, headBranch))
	}
	if pr.BaseBranch != "" && pr.BaseBranch != baseBranch {
		return nil, s.failPullRequest(fmt.Errorf("pull request base branch %q does not match %q", pr.BaseBranch, baseBranch))
	}
	if s.st.PullRequest == nil {
		s.st.PullRequest = &state.PullRequestLink{CreatedAt: s.now()}
	}
	link := s.st.PullRequest
	if pr.Title != "" {
		title = pr.Title
	}
	link.Repository = repo.String()
	link.Number = pr.Number
	link.URL = pullRequestURL(repo, pr.Number)
	link.Title = title
	link.State = pr.State
	if link.State == "" {
		link.State = "open"
	}
	link.BaseBranch = baseBranch
	link.HeadBranch = headBranch
	link.BaseSHA = pr.BaseSHA
	if link.BaseSHA == "" {
		link.BaseSHA = rec.SourceHead
	}
	if pr.HeadSHA != "" {
		link.HeadSHA = pr.HeadSHA
	}
	link.SubjectHash = subject
	link.Error = ""
	link.UpdatedAt = s.now()
	if err := s.save(); err != nil {
		return nil, err
	}
	observed := pullRequestFromLink(link)
	s.emit(state.ActorEngine, "", 0, state.EventPullRequest, "deduplicated", "", map[string]any{
		"repository": repo.String(), "pull_request_number": link.Number, "pull_request_url": link.URL,
		"head_branch": headBranch, "base_branch": baseBranch, "head_sha": link.HeadSHA, "base_sha": link.BaseSHA,
	})
	if s.auditErr != nil {
		return nil, fmt.Errorf("workflow %s: audit log failed: %w", s.st.ID, s.auditErr)
	}
	return &PullRequestOutcome{
		WorkflowID: s.st.ID, Repository: repo.String(), BaseBranch: baseBranch, HeadBranch: headBranch,
		Title: title, DiffHash: rec.DiffHash, SourceFingerprint: rec.SourceFingerprint, SourceHead: rec.SourceHead,
		SubjectHash: subject, Approved: true, Existing: true, PullRequest: &observed,
	}, nil
}

func (s *session) recordCreatedPullRequest(pr *github.PullRequest, rec *AppliedRecord, repo github.RepositoryRef, baseBranch, headBranch, title, subject, headSHA string) (*PullRequestOutcome, error) {
	if pr == nil || pr.Number <= 0 {
		return nil, s.failPullRequest(fmt.Errorf("GitHub returned a pull request without a positive number"))
	}
	if pr.Repository != "" && !strings.EqualFold(pr.Repository, repo.String()) {
		return nil, s.failPullRequest(fmt.Errorf("pull request repository %q does not match %q", pr.Repository, repo.String()))
	}
	if pr.HeadBranch != "" && pr.HeadBranch != headBranch {
		return nil, s.failPullRequest(fmt.Errorf("pull request head branch %q does not match %q", pr.HeadBranch, headBranch))
	}
	if pr.BaseBranch != "" && pr.BaseBranch != baseBranch {
		return nil, s.failPullRequest(fmt.Errorf("pull request base branch %q does not match %q", pr.BaseBranch, baseBranch))
	}
	if s.st.PullRequest == nil {
		s.st.PullRequest = &state.PullRequestLink{CreatedAt: s.now()}
	}
	link := s.st.PullRequest
	if pr.Title != "" {
		title = pr.Title
	}
	if pr.HeadSHA == "" {
		pr.HeadSHA = headSHA
	}
	if pr.BaseSHA == "" {
		pr.BaseSHA = rec.SourceHead
	}
	pr.Repository = repo.String()
	pr.URL = pullRequestURL(repo, pr.Number)
	pr.Title = title
	if pr.State == "" {
		pr.State = "open"
	}
	link.Repository = repo.String()
	link.Number = pr.Number
	link.URL = pr.URL
	link.Title = title
	link.State = pr.State
	link.BaseBranch = baseBranch
	link.HeadBranch = headBranch
	link.BaseSHA = pr.BaseSHA
	link.HeadSHA = pr.HeadSHA
	link.SubjectHash = subject
	link.Error = ""
	link.UpdatedAt = s.now()
	if err := s.save(); err != nil {
		return nil, err
	}
	observed := pullRequestFromLink(link)
	s.emit(state.ActorEngine, "", 0, state.EventPullRequest, "created", "", map[string]any{
		"repository": repo.String(), "pull_request_number": link.Number, "pull_request_url": link.URL,
		"head_branch": headBranch, "base_branch": baseBranch, "head_sha": link.HeadSHA, "base_sha": link.BaseSHA,
	})
	if s.auditErr != nil {
		return nil, fmt.Errorf("workflow %s: audit log failed: %w", s.st.ID, s.auditErr)
	}
	return &PullRequestOutcome{
		WorkflowID: s.st.ID, Repository: repo.String(), BaseBranch: baseBranch, HeadBranch: headBranch,
		Title: title, DiffHash: rec.DiffHash, SourceFingerprint: rec.SourceFingerprint, SourceHead: rec.SourceHead,
		SubjectHash: subject, Approved: true, Existing: false, PullRequest: &observed,
	}, nil
}

func (s *session) failPullRequest(err error) error {
	reason := clipIssueRunes(provider.RedactSecrets(strings.TrimSpace(err.Error())), maxIssueErrorRunes)
	if reason == "" {
		reason = "unknown pull request error"
	}
	if s.st.PullRequest != nil {
		s.st.PullRequest.Error = reason
		s.st.PullRequest.UpdatedAt = s.now()
		if serr := s.save(); serr != nil && s.auditErr == nil {
			s.auditErr = serr
		}
	}
	detail := map[string]any{"reason": reason}
	if s.st.PullRequest != nil {
		detail["repository"] = s.st.PullRequest.Repository
		detail["base_branch"] = s.st.PullRequest.BaseBranch
		detail["head_branch"] = s.st.PullRequest.HeadBranch
	}
	s.emit(state.ActorEngine, "", 0, state.EventPullRequest, "failed", "", detail)
	if s.auditErr != nil {
		return fmt.Errorf("workflow: pull request failed: %s; audit log failed: %w", reason, s.auditErr)
	}
	return fmt.Errorf("workflow: pull request failed: %s", reason)
}

// PullRequestStatus fetches live pull request, CI, and review status for a
// workflow's recorded pull request without mutating repository or GitHub state.
func (e *Engine) PullRequestStatus(ctx context.Context, id, repository string) (*PullRequestObservation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("workflow: pull request status requires a workflow id")
	}
	if e.Pulls == nil {
		return nil, fmt.Errorf("workflow: GitHub pull request client is not configured")
	}
	st, err := state.NewStore(e.VarRoot, id).Load()
	if err != nil {
		return nil, err
	}
	if st.PullRequest == nil || st.PullRequest.Number <= 0 {
		return nil, fmt.Errorf("workflow %s has no linked pull request; create one with detent pr", id)
	}
	recorded, err := github.ParseRepository(st.PullRequest.Repository)
	if err != nil {
		return nil, fmt.Errorf("workflow %s has an invalid recorded pull request repository: %w", id, err)
	}
	repo := recorded
	if strings.TrimSpace(repository) != "" {
		parsed, perr := github.ParseRepository(repository)
		if perr != nil {
			return nil, perr
		}
		if !strings.EqualFold(parsed.Owner, recorded.Owner) || !strings.EqualFold(parsed.Repo, recorded.Repo) {
			return nil, fmt.Errorf("workflow %s pull request repository is %s, not %s", id, recorded.String(), parsed.String())
		}
		repo = parsed
	}
	status, err := e.Pulls.GetPullRequestStatus(ctx, repo.String(), st.PullRequest.Number)
	if err != nil {
		return nil, err
	}
	if status.PullRequest.Number != st.PullRequest.Number {
		return nil, fmt.Errorf("GitHub returned pull request #%d for workflow %s#%d", status.PullRequest.Number, id, st.PullRequest.Number)
	}
	return &PullRequestObservation{
		WorkflowID:    id,
		PullRequest:   status.PullRequest,
		Checks:        status.Checks,
		Reviews:       status.Reviews,
		ReviewSummary: status.ReviewSummary,
	}, nil
}
