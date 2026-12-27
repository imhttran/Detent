package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxRepositoryBytes        = 140
	maxBranchBytes            = 255
	maxPullRequestTitleRunes  = 256
	maxPullRequestBodyBytes   = 60000
	maxCommitMessageBytes     = 10000
	maxPullRequestFiles       = 1000
	maxPullRequestFileBytes   = 50 << 20
	maxPullRequestTotalBytes  = 200 << 20
	pullRequestsPerPage       = 100
	checkRunsPerPage          = 100
	commitStatusesPerPage     = 100
	pullRequestReviewsPerPage = 100
	maxPullRequestPages       = 10
	maxCheckRunPages          = 20
	maxCommitStatusPages      = 20
	maxReviewPages            = 20
)

// ErrBaseBranchChanged reports that the remote base branch no longer points to
// the applied source baseline recorded for the workflow.
var ErrBaseBranchChanged = errors.New("github: base branch changed since the applied source baseline")

// APIError is a non-2xx GitHub REST API response. Message is redacted and
// bounded before it is stored.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("GitHub API %s %s: HTTP %d: %s", e.Method, e.Path, e.StatusCode, e.Message)
}

// IsNotFound reports whether err is a GitHub 404 API error.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsPermissionDenied reports whether err is a GitHub 401 or 403 API error.
func IsPermissionDenied(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden)
}

// RepositoryRef is a validated GitHub owner/repo reference.
type RepositoryRef struct {
	Owner string
	Repo  string
}

// ParseRepository validates an owner/repo GitHub repository reference.
func ParseRepository(raw string) (RepositoryRef, error) {
	s := strings.TrimSpace(raw)
	if len(s) > maxRepositoryBytes {
		return RepositoryRef{}, fmt.Errorf("github: repository reference is too long")
	}
	parts := strings.Split(s, "/")
	if len(parts) != 2 {
		return RepositoryRef{}, fmt.Errorf("github: repository must be <owner>/<repo>")
	}
	if _, err := newRef(parts[0], parts[1], "1"); err != nil {
		return RepositoryRef{}, err
	}
	return RepositoryRef{Owner: parts[0], Repo: parts[1]}, nil
}

func (r RepositoryRef) String() string {
	return r.Owner + "/" + r.Repo
}

func (r RepositoryRef) APIPath() string {
	return "/repos/" + r.String()
}

// ValidateBranchName rejects branch names that are unsafe in Git refs, API
// paths, or query strings. It accepts a conservative ASCII subset of Git's
// branch naming rules.
func ValidateBranchName(name string) error {
	if name == "" {
		return fmt.Errorf("github: branch name is required")
	}
	if len(name) > maxBranchBytes {
		return fmt.Errorf("github: branch name %q is too long", name)
	}
	if name == "@" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") {
		return fmt.Errorf("github: invalid branch name %q", name)
	}
	if strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return fmt.Errorf("github: invalid branch name %q", name)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-', r == '/':
		default:
			return fmt.Errorf("github: branch name %q contains invalid character %q", name, r)
		}
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") || strings.HasSuffix(segment, ".lock") {
			return fmt.Errorf("github: invalid branch name %q", name)
		}
	}
	return nil
}

// NormalizePullRequestTitle validates and trims a pull request title.
func NormalizePullRequestTitle(title string) (string, error) {
	normalized := strings.TrimSpace(title)
	if normalized == "" {
		return "", fmt.Errorf("github: pull request title must not be empty")
	}
	if !utf8.ValidString(normalized) {
		return "", fmt.Errorf("github: pull request title must be valid UTF-8")
	}
	if utf8.RuneCountInString(normalized) > maxPullRequestTitleRunes {
		return "", fmt.Errorf("github: pull request title must be at most %d characters", maxPullRequestTitleRunes)
	}
	for _, r := range normalized {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return "", fmt.Errorf("github: pull request title must not contain control or formatting characters")
		}
	}
	return normalized, nil
}

func validateObjectID(id string) error {
	if len(id) != 40 && len(id) != 64 {
		return fmt.Errorf("github: object id must be 40 or 64 hexadecimal characters")
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return fmt.Errorf("github: object id must be lowercase hexadecimal")
		}
	}
	return nil
}

func validateReturnedObjectID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || len(id) > 128 {
		return fmt.Errorf("github: response did not include a valid object id")
	}
	for _, r := range id {
		if r < 0x21 || r > 0x7e {
			return fmt.Errorf("github: response object id contains invalid characters")
		}
	}
	return nil
}

func validateChangePath(rel string) error {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return fmt.Errorf("github: invalid changed path %q", rel)
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("github: changed path contains a control character")
		}
	}
	if path.IsAbs(rel) || path.Clean(rel) != rel || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("github: unsafe changed path %q", rel)
	}
	return nil
}

// FileChange is one file addition, modification, mode change, or deletion in a
// pull request commit. Content is the final file content or symlink target and
// is ignored when Deleted is true.
type FileChange struct {
	Path    string
	Mode    string
	Content []byte
	Deleted bool
}

// CreateCommitRequest asks the GitHub client to create one commit on top of
// the expected base branch tip using the supplied workspace changes.
type CreateCommitRequest struct {
	Repository      string
	BaseBranch      string
	ExpectedBaseSHA string
	Message         string
	Changes         []FileChange
}

// PullRequestSpec asks the GitHub client to open one pull request.
type PullRequestSpec struct {
	Repository string
	HeadBranch string
	BaseBranch string
	Title      string
	Body       string
}

// PullRequest is a GitHub pull request observed from the REST API. Body is kept
// only for marker matching and is never serialized or persisted.
type PullRequest struct {
	Repository     string `json:"repository"`
	Number         int    `json:"number"`
	URL            string `json:"url"`
	Title          string `json:"title,omitempty"`
	State          string `json:"state,omitempty"`
	Draft          bool   `json:"draft"`
	Merged         bool   `json:"merged"`
	HeadBranch     string `json:"head_branch,omitempty"`
	BaseBranch     string `json:"base_branch,omitempty"`
	HeadSHA        string `json:"head_sha,omitempty"`
	BaseSHA        string `json:"base_sha,omitempty"`
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state,omitempty"`
	Body           string `json:"-"`
}

// CheckRun is one observed GitHub check run for a pull request head.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
}

// CommitStatus is one observed commit status context for a pull request head.
type CommitStatus struct {
	Context string `json:"context"`
	State   string `json:"state"`
}

// CheckSummary reports observed checks and commit statuses. State is success,
// failure, pending, unknown, or none; it is derived only from the observed
// GitHub check-run and commit-status data.
type CheckSummary struct {
	State     string         `json:"state"`
	CheckRuns []CheckRun     `json:"check_runs"`
	Statuses  []CommitStatus `json:"statuses"`
}

// Review is one observed pull request review without its untrusted body.
type Review struct {
	Author      string `json:"author,omitempty"`
	State       string `json:"state"`
	SubmittedAt string `json:"submitted_at,omitempty"`
}

// ReviewSummary counts observed review states.
type ReviewSummary struct {
	Approved         int `json:"approved"`
	ChangesRequested int `json:"changes_requested"`
	Commented        int `json:"commented"`
	Dismissed        int `json:"dismissed"`
	Pending          int `json:"pending"`
	Other            int `json:"other"`
}

// PullRequestStatus is the observed pull request, CI, and review state.
type PullRequestStatus struct {
	PullRequest   PullRequest   `json:"pull_request"`
	Checks        CheckSummary  `json:"checks"`
	Reviews       []Review      `json:"reviews"`
	ReviewSummary ReviewSummary `json:"review_summary"`
}

// PullRequestClient is the least-privilege GitHub pull request lifecycle
// surface. It never merges or enables auto-merge.
type PullRequestClient interface {
	ListOpenPullRequests(ctx context.Context, repository, headBranch, baseBranch string) ([]PullRequest, error)
	GetBranchRef(ctx context.Context, repository, branch string) (string, error)
	CreateCommit(ctx context.Context, req CreateCommitRequest) (string, error)
	CreateBranchRef(ctx context.Context, repository, branch, commitSHA string) error
	CreatePullRequest(ctx context.Context, spec PullRequestSpec) (PullRequest, error)
	GetPullRequest(ctx context.Context, repository string, number int) (PullRequest, error)
	GetPullRequestStatus(ctx context.Context, repository string, number int) (PullRequestStatus, error)
}

func normalizeChanges(changes []FileChange) ([]FileChange, error) {
	if len(changes) == 0 {
		return nil, fmt.Errorf("github: pull request commit requires at least one changed file")
	}
	if len(changes) > maxPullRequestFiles {
		return nil, fmt.Errorf("github: pull request commit exceeds %d changed files", maxPullRequestFiles)
	}
	seen := make(map[string]bool, len(changes))
	out := make([]FileChange, len(changes))
	var total int64
	for i, change := range changes {
		if err := validateChangePath(change.Path); err != nil {
			return nil, err
		}
		if seen[change.Path] {
			return nil, fmt.Errorf("github: duplicate changed path %q", change.Path)
		}
		seen[change.Path] = true
		switch change.Mode {
		case "100644", "100755", "120000":
		default:
			return nil, fmt.Errorf("github: unsupported Git mode %q for %s", change.Mode, change.Path)
		}
		if !change.Deleted {
			if len(change.Content) > maxPullRequestFileBytes {
				return nil, fmt.Errorf("github: changed file %s exceeds %d bytes", change.Path, maxPullRequestFileBytes)
			}
			total += int64(len(change.Content))
			if total > maxPullRequestTotalBytes {
				return nil, fmt.Errorf("github: pull request commit exceeds %d bytes", maxPullRequestTotalBytes)
			}
		}
		out[i] = change
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func validateCreateCommitRequest(req CreateCommitRequest) (RepositoryRef, []FileChange, error) {
	repo, err := ParseRepository(req.Repository)
	if err != nil {
		return RepositoryRef{}, nil, err
	}
	if err := ValidateBranchName(req.BaseBranch); err != nil {
		return RepositoryRef{}, nil, err
	}
	if err := validateObjectID(req.ExpectedBaseSHA); err != nil {
		return RepositoryRef{}, nil, err
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return RepositoryRef{}, nil, fmt.Errorf("github: commit message must not be empty")
	}
	if len(req.Message) > maxCommitMessageBytes || strings.ContainsRune(req.Message, 0) {
		return RepositoryRef{}, nil, fmt.Errorf("github: commit message is invalid or too long")
	}
	changes, err := normalizeChanges(req.Changes)
	if err != nil {
		return RepositoryRef{}, nil, err
	}
	return repo, changes, nil
}

func validatePullRequestSpec(spec PullRequestSpec) (RepositoryRef, error) {
	repo, err := ParseRepository(spec.Repository)
	if err != nil {
		return RepositoryRef{}, err
	}
	if err := ValidateBranchName(spec.HeadBranch); err != nil {
		return RepositoryRef{}, fmt.Errorf("github: invalid head branch: %w", err)
	}
	if err := ValidateBranchName(spec.BaseBranch); err != nil {
		return RepositoryRef{}, fmt.Errorf("github: invalid base branch: %w", err)
	}
	if spec.HeadBranch == spec.BaseBranch {
		return RepositoryRef{}, fmt.Errorf("github: head branch and base branch must differ")
	}
	if _, err := NormalizePullRequestTitle(spec.Title); err != nil {
		return RepositoryRef{}, err
	}
	if len(spec.Body) > maxPullRequestBodyBytes || strings.ContainsRune(spec.Body, 0) {
		return RepositoryRef{}, fmt.Errorf("github: pull request body is invalid or too long")
	}
	return repo, nil
}

func canonicalPullRequestURL(repo RepositoryRef, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo.String(), number)
}

// GetBranchRef resolves a branch tip on the repository.
func (c *Client) GetBranchRef(ctx context.Context, repository, branch string) (string, error) {
	repo, err := ParseRepository(repository)
	if err != nil {
		return "", err
	}
	if err := ValidateBranchName(branch); err != nil {
		return "", err
	}
	apiPath := repo.APIPath() + "/git/ref/heads/" + branch
	data, err := c.request(ctx, http.MethodGet, apiPath, nil, true)
	if err != nil {
		return "", err
	}
	var payload struct {
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", fmt.Errorf("GitHub API GET %s: decode response: %s", apiPath, c.redact(err.Error()))
	}
	if err := validateReturnedObjectID(payload.Object.SHA); err != nil {
		return "", fmt.Errorf("GitHub API GET %s: %s", apiPath, err.Error())
	}
	if payload.Object.Type != "" && payload.Object.Type != "commit" {
		return "", fmt.Errorf("GitHub API GET %s: ref points to %s, not a commit", apiPath, payload.Object.Type)
	}
	return payload.Object.SHA, nil
}

// CreateCommit creates blobs, a tree based on the expected base branch tip,
// and a commit containing exactly the supplied file changes. The remote base
// branch must still point to ExpectedBaseSHA so a stale baseline can never be
// committed over silently.
func (c *Client) CreateCommit(ctx context.Context, req CreateCommitRequest) (string, error) {
	repo, changes, err := validateCreateCommitRequest(req)
	if err != nil {
		return "", err
	}
	baseSHA, err := c.GetBranchRef(ctx, repo.String(), req.BaseBranch)
	if err != nil {
		return "", err
	}
	if baseSHA != req.ExpectedBaseSHA {
		return "", fmt.Errorf("%w: branch %q is at %s, expected %s; start a fresh workflow and review against the updated source", ErrBaseBranchChanged, req.BaseBranch, baseSHA, req.ExpectedBaseSHA)
	}
	commitPath := repo.APIPath() + "/git/commits/" + req.ExpectedBaseSHA
	data, err := c.request(ctx, http.MethodGet, commitPath, nil, true)
	if err != nil {
		return "", err
	}
	var baseCommit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(data, &baseCommit); err != nil {
		return "", fmt.Errorf("GitHub API GET %s: decode response: %s", commitPath, c.redact(err.Error()))
	}
	if err := validateReturnedObjectID(baseCommit.Tree.SHA); err != nil {
		return "", fmt.Errorf("GitHub API GET %s: base commit tree: %s", commitPath, err.Error())
	}

	treeEntries := make([]map[string]any, 0, len(changes))
	for _, change := range changes {
		entry := map[string]any{
			"path": change.Path,
			"mode": change.Mode,
			"type": "blob",
		}
		if change.Deleted {
			entry["sha"] = nil
		} else {
			blobPayload, merr := json.Marshal(map[string]string{
				"content":  base64.StdEncoding.EncodeToString(change.Content),
				"encoding": "base64",
			})
			if merr != nil {
				return "", fmt.Errorf("github: encode blob for %s: %s", change.Path, c.redact(merr.Error()))
			}
			blobPath := repo.APIPath() + "/git/blobs"
			blobData, berr := c.request(ctx, http.MethodPost, blobPath, blobPayload, true)
			if berr != nil {
				return "", berr
			}
			var blob struct {
				SHA string `json:"sha"`
			}
			if uerr := json.Unmarshal(blobData, &blob); uerr != nil {
				return "", fmt.Errorf("GitHub API POST %s: decode response: %s", blobPath, c.redact(uerr.Error()))
			}
			if verr := validateReturnedObjectID(blob.SHA); verr != nil {
				return "", fmt.Errorf("GitHub API POST %s: %s", blobPath, verr.Error())
			}
			entry["sha"] = blob.SHA
		}
		treeEntries = append(treeEntries, entry)
	}
	treePayload, err := json.Marshal(map[string]any{
		"base_tree": baseCommit.Tree.SHA,
		"tree":      treeEntries,
	})
	if err != nil {
		return "", fmt.Errorf("github: encode tree: %s", c.redact(err.Error()))
	}
	treePath := repo.APIPath() + "/git/trees"
	treeData, err := c.request(ctx, http.MethodPost, treePath, treePayload, true)
	if err != nil {
		return "", err
	}
	var tree struct {
		SHA       string `json:"sha"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(treeData, &tree); err != nil {
		return "", fmt.Errorf("GitHub API POST %s: decode response: %s", treePath, c.redact(err.Error()))
	}
	if tree.Truncated {
		return "", fmt.Errorf("GitHub API POST %s: tree response was truncated; refusing to create a partial commit", treePath)
	}
	if err := validateReturnedObjectID(tree.SHA); err != nil {
		return "", fmt.Errorf("GitHub API POST %s: %s", treePath, err.Error())
	}
	commitPayload, err := json.Marshal(map[string]any{
		"message": req.Message,
		"tree":    tree.SHA,
		"parents": []string{req.ExpectedBaseSHA},
	})
	if err != nil {
		return "", fmt.Errorf("github: encode commit: %s", c.redact(err.Error()))
	}
	newCommitPath := repo.APIPath() + "/git/commits"
	newCommitData, err := c.request(ctx, http.MethodPost, newCommitPath, commitPayload, true)
	if err != nil {
		return "", err
	}
	var newCommit struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(newCommitData, &newCommit); err != nil {
		return "", fmt.Errorf("GitHub API POST %s: decode response: %s", newCommitPath, c.redact(err.Error()))
	}
	if err := validateReturnedObjectID(newCommit.SHA); err != nil {
		return "", fmt.Errorf("GitHub API POST %s: %s", newCommitPath, err.Error())
	}
	return newCommit.SHA, nil
}

// CreateBranchRef creates a new branch ref. It is a single-attempt request so
// a lost response can never overwrite an existing branch; callers verify
// whether the ref exists before retrying.
func (c *Client) CreateBranchRef(ctx context.Context, repository, branch, commitSHA string) error {
	repo, err := ParseRepository(repository)
	if err != nil {
		return err
	}
	if err := ValidateBranchName(branch); err != nil {
		return err
	}
	if err := validateObjectID(commitSHA); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{
		"ref": "refs/heads/" + branch,
		"sha": commitSHA,
	})
	if err != nil {
		return fmt.Errorf("github: encode branch ref: %s", c.redact(err.Error()))
	}
	_, err = c.request(ctx, http.MethodPost, repo.APIPath()+"/git/refs", payload, false)
	return err
}

type pullRequestPayload struct {
	Number         int     `json:"number"`
	Title          string  `json:"title"`
	State          string  `json:"state"`
	Draft          bool    `json:"draft"`
	Merged         bool    `json:"merged"`
	MergedAt       *string `json:"merged_at"`
	Body           string  `json:"body"`
	Mergeable      *bool   `json:"mergeable"`
	MergeableState string  `json:"mergeable_state"`
	Head           struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"base"`
}

func (p pullRequestPayload) toPullRequest(repo RepositoryRef) (PullRequest, error) {
	if p.Number <= 0 {
		return PullRequest{}, fmt.Errorf("GitHub API: response did not include a valid pull request number")
	}
	state := strings.TrimSpace(p.State)
	if state == "" {
		state = "open"
	}
	return PullRequest{
		Repository:     repo.String(),
		Number:         p.Number,
		URL:            canonicalPullRequestURL(repo, p.Number),
		Title:          p.Title,
		State:          state,
		Draft:          p.Draft,
		Merged:         p.Merged || p.MergedAt != nil,
		HeadBranch:     p.Head.Ref,
		BaseBranch:     p.Base.Ref,
		HeadSHA:        p.Head.SHA,
		BaseSHA:        p.Base.SHA,
		Mergeable:      p.Mergeable,
		MergeableState: p.MergeableState,
		Body:           p.Body,
	}, nil
}

// ListOpenPullRequests lists open pull requests for one head/base pair. Results
// are filtered locally to the exact branch names as a defense against server
// filter ambiguity, and pagination is bounded.
func (c *Client) ListOpenPullRequests(ctx context.Context, repository, headBranch, baseBranch string) ([]PullRequest, error) {
	repo, err := ParseRepository(repository)
	if err != nil {
		return nil, err
	}
	if err := ValidateBranchName(headBranch); err != nil {
		return nil, err
	}
	if err := ValidateBranchName(baseBranch); err != nil {
		return nil, err
	}
	var out []PullRequest
	for page := 1; page <= maxPullRequestPages; page++ {
		q := url.Values{}
		q.Set("state", "open")
		q.Set("head", repo.Owner+":"+headBranch)
		q.Set("base", baseBranch)
		q.Set("per_page", strconv.Itoa(pullRequestsPerPage))
		q.Set("page", strconv.Itoa(page))
		apiPath := repo.APIPath() + "/pulls?" + q.Encode()
		data, err := c.request(ctx, http.MethodGet, apiPath, nil, true)
		if err != nil {
			return nil, err
		}
		var payload []pullRequestPayload
		if err := json.Unmarshal(data, &payload); err != nil {
			return nil, fmt.Errorf("GitHub API GET %s: decode response: %s", apiPath, c.redact(err.Error()))
		}
		for _, item := range payload {
			pr, perr := item.toPullRequest(repo)
			if perr != nil {
				return nil, fmt.Errorf("GitHub API GET %s: %s", apiPath, perr.Error())
			}
			if pr.HeadBranch != headBranch || pr.BaseBranch != baseBranch || pr.State != "open" {
				continue
			}
			out = append(out, pr)
		}
		if len(payload) < pullRequestsPerPage {
			return out, nil
		}
	}
	return nil, fmt.Errorf("GitHub API GET %s/pulls: pull request listing exceeded %d pages", repo.APIPath(), maxPullRequestPages)
}

// CreatePullRequest opens one pull request. It is a single-attempt request so
// a lost response cannot silently create duplicates; callers reconcile by
// listing matching open pull requests before retrying.
func (c *Client) CreatePullRequest(ctx context.Context, spec PullRequestSpec) (PullRequest, error) {
	repo, err := validatePullRequestSpec(spec)
	if err != nil {
		return PullRequest{}, err
	}
	payload, err := json.Marshal(map[string]any{
		"title": spec.Title,
		"head":  spec.HeadBranch,
		"base":  spec.BaseBranch,
		"body":  spec.Body,
		"draft": false,
	})
	if err != nil {
		return PullRequest{}, fmt.Errorf("github: encode pull request: %s", c.redact(err.Error()))
	}
	apiPath := repo.APIPath() + "/pulls"
	data, err := c.request(ctx, http.MethodPost, apiPath, payload, false)
	if err != nil {
		return PullRequest{}, err
	}
	var payloadPR pullRequestPayload
	if err := json.Unmarshal(data, &payloadPR); err != nil {
		return PullRequest{}, fmt.Errorf("GitHub API POST %s: decode response: %s", apiPath, c.redact(err.Error()))
	}
	pr, err := payloadPR.toPullRequest(repo)
	if err != nil {
		return PullRequest{}, fmt.Errorf("GitHub API POST %s: %s", apiPath, err.Error())
	}
	if payloadPR.Head.Ref != "" && payloadPR.Head.Ref != spec.HeadBranch {
		return PullRequest{}, fmt.Errorf("GitHub API POST %s: response head branch %q does not match requested %q", apiPath, payloadPR.Head.Ref, spec.HeadBranch)
	}
	if payloadPR.Base.Ref != "" && payloadPR.Base.Ref != spec.BaseBranch {
		return PullRequest{}, fmt.Errorf("GitHub API POST %s: response base branch %q does not match requested %q", apiPath, payloadPR.Base.Ref, spec.BaseBranch)
	}
	if pr.HeadBranch == "" {
		pr.HeadBranch = spec.HeadBranch
	}
	if pr.BaseBranch == "" {
		pr.BaseBranch = spec.BaseBranch
	}
	return pr, nil
}

// GetPullRequest fetches one pull request by number.
func (c *Client) GetPullRequest(ctx context.Context, repository string, number int) (PullRequest, error) {
	repo, err := ParseRepository(repository)
	if err != nil {
		return PullRequest{}, err
	}
	if number <= 0 {
		return PullRequest{}, fmt.Errorf("github: pull request number must be positive")
	}
	apiPath := fmt.Sprintf("%s/pulls/%d", repo.APIPath(), number)
	data, err := c.request(ctx, http.MethodGet, apiPath, nil, true)
	if err != nil {
		return PullRequest{}, err
	}
	var payload pullRequestPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return PullRequest{}, fmt.Errorf("GitHub API GET %s: decode response: %s", apiPath, c.redact(err.Error()))
	}
	if payload.Number != number {
		return PullRequest{}, fmt.Errorf("GitHub API GET %s: response pull request number %d does not match requested %d", apiPath, payload.Number, number)
	}
	pr, err := payload.toPullRequest(repo)
	if err != nil {
		return PullRequest{}, fmt.Errorf("GitHub API GET %s: %s", apiPath, err.Error())
	}
	return pr, nil
}

func (c *Client) listCheckRuns(ctx context.Context, repo RepositoryRef, sha string) ([]CheckRun, error) {
	var out []CheckRun
	for page := 1; page <= maxCheckRunPages; page++ {
		q := url.Values{}
		q.Set("per_page", strconv.Itoa(checkRunsPerPage))
		q.Set("page", strconv.Itoa(page))
		apiPath := fmt.Sprintf("%s/commits/%s/check-runs?%s", repo.APIPath(), sha, q.Encode())
		data, err := c.request(ctx, http.MethodGet, apiPath, nil, true)
		if err != nil {
			return nil, err
		}
		var payload struct {
			TotalCount int `json:"total_count"`
			CheckRuns  []struct {
				Name       string  `json:"name"`
				Status     string  `json:"status"`
				Conclusion *string `json:"conclusion"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return nil, fmt.Errorf("GitHub API GET %s: decode response: %s", apiPath, c.redact(err.Error()))
		}
		for _, check := range payload.CheckRuns {
			conclusion := ""
			if check.Conclusion != nil {
				conclusion = *check.Conclusion
			}
			out = append(out, CheckRun{Name: check.Name, Status: check.Status, Conclusion: conclusion})
		}
		if len(payload.CheckRuns) < checkRunsPerPage || (payload.TotalCount > 0 && len(out) >= payload.TotalCount) {
			if payload.TotalCount > len(out) {
				return nil, fmt.Errorf("GitHub API GET %s: check run listing was incomplete (%d of %d)", apiPath, len(out), payload.TotalCount)
			}
			sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out, nil
		}
	}
	return nil, fmt.Errorf("GitHub API GET %s/commits/%s/check-runs: check run listing exceeded %d pages", repo.APIPath(), sha, maxCheckRunPages)
}

type latestCommitStatus struct {
	status    CommitStatus
	createdAt time.Time
	id        int64
}

func (c *Client) listCommitStatuses(ctx context.Context, repo RepositoryRef, sha string) ([]CommitStatus, error) {
	latest := map[string]latestCommitStatus{}
	for page := 1; page <= maxCommitStatusPages; page++ {
		q := url.Values{}
		q.Set("per_page", strconv.Itoa(commitStatusesPerPage))
		q.Set("page", strconv.Itoa(page))
		apiPath := fmt.Sprintf("%s/commits/%s/statuses?%s", repo.APIPath(), sha, q.Encode())
		data, err := c.request(ctx, http.MethodGet, apiPath, nil, true)
		if err != nil {
			return nil, err
		}
		var payload []struct {
			ID        int64   `json:"id"`
			Context   string  `json:"context"`
			State     string  `json:"state"`
			CreatedAt *string `json:"created_at"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return nil, fmt.Errorf("GitHub API GET %s: decode response: %s", apiPath, c.redact(err.Error()))
		}
		for _, status := range payload {
			var created time.Time
			if status.CreatedAt != nil {
				if parsed, perr := time.Parse(time.RFC3339Nano, *status.CreatedAt); perr == nil {
					created = parsed
				}
			}
			entry := latest[status.Context]
			replace := false
			if _, seen := latest[status.Context]; !seen {
				replace = true
			} else if created.After(entry.createdAt) || (created.Equal(entry.createdAt) && status.ID > entry.id) {
				replace = true
			}
			if replace {
				latest[status.Context] = latestCommitStatus{
					status:    CommitStatus{Context: status.Context, State: status.State},
					createdAt: created,
					id:        status.ID,
				}
			}
		}
		if len(payload) < commitStatusesPerPage {
			out := make([]CommitStatus, 0, len(latest))
			for _, entry := range latest {
				out = append(out, entry.status)
			}
			sort.SliceStable(out, func(i, j int) bool { return out[i].Context < out[j].Context })
			return out, nil
		}
	}
	return nil, fmt.Errorf("GitHub API GET %s/commits/%s/statuses: commit status listing exceeded %d pages", repo.APIPath(), sha, maxCommitStatusPages)
}

func (c *Client) listReviews(ctx context.Context, repo RepositoryRef, number int) ([]Review, error) {
	var out []Review
	for page := 1; page <= maxReviewPages; page++ {
		q := url.Values{}
		q.Set("per_page", strconv.Itoa(pullRequestReviewsPerPage))
		q.Set("page", strconv.Itoa(page))
		apiPath := fmt.Sprintf("%s/pulls/%d/reviews?%s", repo.APIPath(), number, q.Encode())
		data, err := c.request(ctx, http.MethodGet, apiPath, nil, true)
		if err != nil {
			return nil, err
		}
		var payload []struct {
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			State       string  `json:"state"`
			SubmittedAt *string `json:"submitted_at"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return nil, fmt.Errorf("GitHub API GET %s: decode response: %s", apiPath, c.redact(err.Error()))
		}
		for _, review := range payload {
			submitted := ""
			if review.SubmittedAt != nil {
				submitted = *review.SubmittedAt
			}
			out = append(out, Review{Author: review.User.Login, State: review.State, SubmittedAt: submitted})
		}
		if len(payload) < pullRequestReviewsPerPage {
			return out, nil
		}
	}
	return nil, fmt.Errorf("GitHub API GET %s/pulls/%d/reviews: review listing exceeded %d pages", repo.APIPath(), number, maxReviewPages)
}

// SummarizeChecks derives an overall state from observed check runs and commit
// statuses without assuming unobserved checks passed.
func SummarizeChecks(checkRuns []CheckRun, statuses []CommitStatus) CheckSummary {
	summary := CheckSummary{
		State:     "none",
		CheckRuns: append([]CheckRun{}, checkRuns...),
		Statuses:  append([]CommitStatus{}, statuses...),
	}
	failure := false
	pending := false
	unknown := false
	success := false
	record := func(outcome string) {
		switch outcome {
		case "failure":
			failure = true
		case "pending":
			pending = true
		case "success":
			success = true
		default:
			unknown = true
		}
	}
	for _, check := range checkRuns {
		status := strings.ToLower(strings.TrimSpace(check.Status))
		if status != "completed" {
			record("pending")
			continue
		}
		switch strings.ToLower(strings.TrimSpace(check.Conclusion)) {
		case "success", "neutral", "skipped":
			record("success")
		case "failure", "cancelled", "timed_out", "action_required", "startup_failure":
			record("failure")
		default:
			record("unknown")
		}
	}
	for _, status := range statuses {
		switch strings.ToLower(strings.TrimSpace(status.State)) {
		case "success":
			record("success")
		case "failure", "error":
			record("failure")
		case "pending", "expected":
			record("pending")
		default:
			record("unknown")
		}
	}
	switch {
	case failure:
		summary.State = "failure"
	case pending:
		summary.State = "pending"
	case unknown:
		summary.State = "unknown"
	case success:
		summary.State = "success"
	default:
		summary.State = "none"
	}
	return summary
}

// SummarizeReviews counts observed review states.
func SummarizeReviews(reviews []Review) ReviewSummary {
	var summary ReviewSummary
	for _, review := range reviews {
		switch strings.ToUpper(strings.TrimSpace(review.State)) {
		case "APPROVED":
			summary.Approved++
		case "CHANGES_REQUESTED":
			summary.ChangesRequested++
		case "COMMENTED":
			summary.Commented++
		case "DISMISSED":
			summary.Dismissed++
		case "PENDING":
			summary.Pending++
		default:
			summary.Other++
		}
	}
	return summary
}

// GetPullRequestStatus fetches the current pull request state plus its CI
// checks, commit statuses, and reviews. It never merges or mutates the PR.
func (c *Client) GetPullRequestStatus(ctx context.Context, repository string, number int) (PullRequestStatus, error) {
	repo, err := ParseRepository(repository)
	if err != nil {
		return PullRequestStatus{}, err
	}
	pr, err := c.GetPullRequest(ctx, repo.String(), number)
	if err != nil {
		return PullRequestStatus{}, err
	}
	if err := validateReturnedObjectID(pr.HeadSHA); err != nil {
		return PullRequestStatus{}, fmt.Errorf("GitHub API GET %s/pulls/%d: pull request has no valid head commit: %s", repo.APIPath(), number, err.Error())
	}
	checkRuns, err := c.listCheckRuns(ctx, repo, pr.HeadSHA)
	if err != nil {
		return PullRequestStatus{}, err
	}
	statuses, err := c.listCommitStatuses(ctx, repo, pr.HeadSHA)
	if err != nil {
		return PullRequestStatus{}, err
	}
	reviews, err := c.listReviews(ctx, repo, number)
	if err != nil {
		return PullRequestStatus{}, err
	}
	return PullRequestStatus{
		PullRequest:   pr,
		Checks:        SummarizeChecks(checkRuns, statuses),
		Reviews:       reviews,
		ReviewSummary: SummarizeReviews(reviews),
	}, nil
}
