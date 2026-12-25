package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// MockCheckRun is a preconfigured check run in an offline mock file.
type MockCheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
}

// MockCommitStatus is a preconfigured commit status in an offline mock file.
type MockCommitStatus struct {
	Context string `json:"context"`
	State   string `json:"state"`
}

// MockReview is a preconfigured review in an offline mock file.
type MockReview struct {
	Author      string `json:"author,omitempty"`
	State       string `json:"state"`
	SubmittedAt string `json:"submitted_at,omitempty"`
}

// MockPullRequest is a preconfigured or in-memory pull request in the offline
// mock. Repository is always the mock issue repository.
type MockPullRequest struct {
	Number         int                `json:"number"`
	Title          string             `json:"title"`
	Body           string             `json:"body,omitempty"`
	State          string             `json:"state,omitempty"`
	Merged         bool               `json:"merged,omitempty"`
	Draft          bool               `json:"draft,omitempty"`
	HeadBranch     string             `json:"head_branch"`
	BaseBranch     string             `json:"base_branch"`
	HeadSHA        string             `json:"head_sha,omitempty"`
	BaseSHA        string             `json:"base_sha,omitempty"`
	Mergeable      *bool              `json:"mergeable,omitempty"`
	MergeableState string             `json:"mergeable_state,omitempty"`
	CheckRuns      []MockCheckRun     `json:"check_runs,omitempty"`
	Statuses       []MockCommitStatus `json:"statuses,omitempty"`
	Reviews        []MockReview       `json:"reviews,omitempty"`
}

func normalizeMockBranchRefs(refs map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for branch, sha := range refs {
		if err := ValidateBranchName(branch); err != nil {
			return nil, fmt.Errorf("branch_refs: %w", err)
		}
		if err := validateReturnedObjectID(sha); err != nil {
			return nil, fmt.Errorf("branch_refs[%s]: %w", branch, err)
		}
		out[branch] = sha
	}
	return out, nil
}

func normalizeMockPullRequests(prs []MockPullRequest) ([]MockPullRequest, int, error) {
	seen := map[int]bool{}
	next := 1
	out := make([]MockPullRequest, 0, len(prs))
	for i, pr := range prs {
		if pr.Number <= 0 {
			return nil, 0, fmt.Errorf("pull_requests[%d].number must be positive", i)
		}
		if seen[pr.Number] {
			return nil, 0, fmt.Errorf("pull_requests: duplicate number %d", pr.Number)
		}
		seen[pr.Number] = true
		if pr.Number >= next {
			next = pr.Number + 1
		}
		title, err := NormalizePullRequestTitle(pr.Title)
		if err != nil {
			return nil, 0, fmt.Errorf("pull_requests[%d]: %w", i, err)
		}
		pr.Title = title
		state := strings.TrimSpace(pr.State)
		if state == "" {
			state = "open"
		}
		if state != "open" && state != "closed" {
			return nil, 0, fmt.Errorf("pull_requests[%d].state must be open or closed", i)
		}
		pr.State = state
		if err := ValidateBranchName(pr.HeadBranch); err != nil {
			return nil, 0, fmt.Errorf("pull_requests[%d].head_branch: %w", i, err)
		}
		if err := ValidateBranchName(pr.BaseBranch); err != nil {
			return nil, 0, fmt.Errorf("pull_requests[%d].base_branch: %w", i, err)
		}
		if pr.HeadBranch == pr.BaseBranch {
			return nil, 0, fmt.Errorf("pull_requests[%d]: head and base branches must differ", i)
		}
		if pr.HeadSHA != "" {
			if err := validateReturnedObjectID(pr.HeadSHA); err != nil {
				return nil, 0, fmt.Errorf("pull_requests[%d].head_sha: %w", i, err)
			}
		}
		if pr.BaseSHA != "" {
			if err := validateReturnedObjectID(pr.BaseSHA); err != nil {
				return nil, 0, fmt.Errorf("pull_requests[%d].base_sha: %w", i, err)
			}
		}
		if len(pr.Body) > maxPullRequestBodyBytes || strings.ContainsRune(pr.Body, 0) {
			return nil, 0, fmt.Errorf("pull_requests[%d].body is invalid or too long", i)
		}
		for j, check := range pr.CheckRuns {
			if strings.TrimSpace(check.Name) == "" {
				return nil, 0, fmt.Errorf("pull_requests[%d].check_runs[%d].name must not be empty", i, j)
			}
		}
		for j, status := range pr.Statuses {
			if strings.TrimSpace(status.Context) == "" || strings.TrimSpace(status.State) == "" {
				return nil, 0, fmt.Errorf("pull_requests[%d].statuses[%d] requires context and state", i, j)
			}
		}
		for j, review := range pr.Reviews {
			if strings.TrimSpace(review.State) == "" {
				return nil, 0, fmt.Errorf("pull_requests[%d].reviews[%d].state must not be empty", i, j)
			}
		}
		out = append(out, pr)
	}
	return out, next, nil
}

func (m *Mock) checkRepository(repository string) (RepositoryRef, error) {
	repo, err := ParseRepository(repository)
	if err != nil {
		return RepositoryRef{}, err
	}
	if !strings.EqualFold(repo.Owner, m.ref.Owner) || !strings.EqualFold(repo.Repo, m.ref.Repo) {
		return RepositoryRef{}, fmt.Errorf("github mock: repository %s does not match mock repository %s", repo.String(), m.ref.Repository())
	}
	return repo, nil
}

func (m *Mock) mockPullRequest(repo RepositoryRef, mp MockPullRequest) PullRequest {
	state := mp.State
	if state == "" {
		state = "open"
	}
	return PullRequest{
		Repository:     repo.String(),
		Number:         mp.Number,
		URL:            canonicalPullRequestURL(repo, mp.Number),
		Title:          mp.Title,
		State:          state,
		Draft:          mp.Draft,
		Merged:         mp.Merged,
		HeadBranch:     mp.HeadBranch,
		BaseBranch:     mp.BaseBranch,
		HeadSHA:        mp.HeadSHA,
		BaseSHA:        mp.BaseSHA,
		Mergeable:      mp.Mergeable,
		MergeableState: mp.MergeableState,
		Body:           mp.Body,
	}
}

func (m *Mock) ListOpenPullRequests(ctx context.Context, repository, headBranch, baseBranch string) ([]PullRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	repo, err := m.checkRepository(repository)
	if err != nil {
		return nil, err
	}
	if err := ValidateBranchName(headBranch); err != nil {
		return nil, err
	}
	if err := ValidateBranchName(baseBranch); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []PullRequest{}
	for _, mp := range m.pullRequests {
		state := mp.State
		if state == "" {
			state = "open"
		}
		if state == "open" && mp.HeadBranch == headBranch && mp.BaseBranch == baseBranch {
			out = append(out, m.mockPullRequest(repo, mp))
		}
	}
	return out, nil
}

func (m *Mock) GetBranchRef(ctx context.Context, repository, branch string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := m.checkRepository(repository); err != nil {
		return "", err
	}
	if err := ValidateBranchName(branch); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sha, ok := m.branchRefs[branch]; ok {
		return sha, nil
	}
	return "", &APIError{Method: "GET", Path: "/mock/git/ref/heads/" + branch, StatusCode: 404, Message: "branch not found"}
}

func (m *Mock) CreateCommit(ctx context.Context, req CreateCommitRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := m.checkRepository(req.Repository); err != nil {
		return "", err
	}
	_, changes, err := validateCreateCommitRequest(req)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.branchRefs == nil {
		m.branchRefs = map[string]string{}
	}
	if base, ok := m.branchRefs[req.BaseBranch]; ok && base != "" && base != req.ExpectedBaseSHA {
		return "", fmt.Errorf("%w: branch %q is at %s, expected %s", ErrBaseBranchChanged, req.BaseBranch, base, req.ExpectedBaseSHA)
	}
	if _, ok := m.branchRefs[req.BaseBranch]; !ok {
		m.branchRefs[req.BaseBranch] = req.ExpectedBaseSHA
	}
	h := sha256.New()
	fmt.Fprintf(h, "mock-commit\x00%s\x00%s\x00", req.ExpectedBaseSHA, req.Message)
	for _, change := range changes {
		fmt.Fprintf(h, "%s\x00%s\x00%t\x00", change.Path, change.Mode, change.Deleted)
		if !change.Deleted {
			fmt.Fprintf(h, "%d\x00%x\x00", len(change.Content), sha256.Sum256(change.Content))
		}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	return sum[:40], nil
}

func (m *Mock) CreateBranchRef(ctx context.Context, repository, branch, commitSHA string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := m.checkRepository(repository); err != nil {
		return err
	}
	if err := ValidateBranchName(branch); err != nil {
		return err
	}
	if err := validateReturnedObjectID(commitSHA); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.branchRefs == nil {
		m.branchRefs = map[string]string{}
	}
	if _, exists := m.branchRefs[branch]; exists {
		return &APIError{Method: "POST", Path: "/mock/git/refs", StatusCode: 422, Message: "Reference already exists"}
	}
	m.branchRefs[branch] = commitSHA
	return nil
}

func (m *Mock) CreatePullRequest(ctx context.Context, spec PullRequestSpec) (PullRequest, error) {
	if err := ctx.Err(); err != nil {
		return PullRequest{}, err
	}
	repo, err := validatePullRequestSpec(spec)
	if err != nil {
		return PullRequest{}, err
	}
	if _, err := m.checkRepository(spec.Repository); err != nil {
		return PullRequest{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mp := range m.pullRequests {
		state := mp.State
		if state == "" {
			state = "open"
		}
		if state == "open" && mp.HeadBranch == spec.HeadBranch && mp.BaseBranch == spec.BaseBranch {
			return PullRequest{}, &APIError{Method: "POST", Path: "/mock/pulls", StatusCode: 422, Message: "A pull request already exists for " + spec.HeadBranch}
		}
	}
	if m.nextPullNumber <= 0 {
		m.nextPullNumber = 1
	}
	mp := MockPullRequest{
		Number:     m.nextPullNumber,
		Title:      spec.Title,
		Body:       spec.Body,
		State:      "open",
		HeadBranch: spec.HeadBranch,
		BaseBranch: spec.BaseBranch,
		HeadSHA:    m.branchRefs[spec.HeadBranch],
		BaseSHA:    m.branchRefs[spec.BaseBranch],
	}
	m.nextPullNumber++
	m.pullRequests = append(m.pullRequests, mp)
	return m.mockPullRequest(repo, mp), nil
}

func (m *Mock) GetPullRequest(ctx context.Context, repository string, number int) (PullRequest, error) {
	if err := ctx.Err(); err != nil {
		return PullRequest{}, err
	}
	repo, err := m.checkRepository(repository)
	if err != nil {
		return PullRequest{}, err
	}
	if number <= 0 {
		return PullRequest{}, fmt.Errorf("github: pull request number must be positive")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mp := range m.pullRequests {
		if mp.Number == number {
			return m.mockPullRequest(repo, mp), nil
		}
	}
	return PullRequest{}, &APIError{Method: "GET", Path: fmt.Sprintf("/mock/pulls/%d", number), StatusCode: 404, Message: "Not Found"}
}

func (m *Mock) GetPullRequestStatus(ctx context.Context, repository string, number int) (PullRequestStatus, error) {
	if err := ctx.Err(); err != nil {
		return PullRequestStatus{}, err
	}
	repo, err := m.checkRepository(repository)
	if err != nil {
		return PullRequestStatus{}, err
	}
	if number <= 0 {
		return PullRequestStatus{}, fmt.Errorf("github: pull request number must be positive")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mp := range m.pullRequests {
		if mp.Number != number {
			continue
		}
		checkRuns := make([]CheckRun, 0, len(mp.CheckRuns))
		for _, check := range mp.CheckRuns {
			status := check.Status
			if status == "" {
				status = "completed"
			}
			checkRuns = append(checkRuns, CheckRun{Name: check.Name, Status: status, Conclusion: check.Conclusion})
		}
		statuses := make([]CommitStatus, 0, len(mp.Statuses))
		for _, status := range mp.Statuses {
			statuses = append(statuses, CommitStatus{Context: status.Context, State: status.State})
		}
		sort.SliceStable(checkRuns, func(i, j int) bool { return checkRuns[i].Name < checkRuns[j].Name })
		sort.SliceStable(statuses, func(i, j int) bool { return statuses[i].Context < statuses[j].Context })
		reviews := make([]Review, 0, len(mp.Reviews))
		for _, review := range mp.Reviews {
			reviews = append(reviews, Review{Author: review.Author, State: review.State, SubmittedAt: review.SubmittedAt})
		}
		return PullRequestStatus{
			PullRequest:   m.mockPullRequest(repo, mp),
			Checks:        SummarizeChecks(checkRuns, statuses),
			Reviews:       reviews,
			ReviewSummary: SummarizeReviews(reviews),
		}, nil
	}
	return PullRequestStatus{}, &APIError{Method: "GET", Path: fmt.Sprintf("/mock/pulls/%d", number), StatusCode: 404, Message: "Not Found"}
}

var _ PullRequestClient = (*Mock)(nil)
