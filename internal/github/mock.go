package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// MockComment is a pre-existing comment in an offline mock file.
type MockComment struct {
	ID   int64  `json:"id,omitempty"`
	Body string `json:"body"`
}

// MockIssue describes the single issue served by an offline mock file.
type MockIssue struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Title      string `json:"title"`
	Body       string `json:"body,omitempty"`
	State      string `json:"state,omitempty"`
	URL        string `json:"url,omitempty"`
}

// MockFile is the strict JSON format for offline GitHub issue and pull
// request mocks.
type MockFile struct {
	Issue        MockIssue         `json:"issue"`
	Comments     []MockComment     `json:"comments,omitempty"`
	PullRequests []MockPullRequest `json:"pull_requests,omitempty"`
	BranchRefs   map[string]string `json:"branch_refs,omitempty"`
}

// Mock is an offline, deterministic Tracker backed by one local JSON file. It
// serves exactly one issue and rejects any request for a different issue.
type Mock struct {
	mu             sync.Mutex
	path           string
	ref            Ref
	issue          Issue
	comments       []Comment
	nextID         int64
	pullRequests   []MockPullRequest
	nextPullNumber int
	branchRefs     map[string]string
}

// LoadMock loads an offline mock file. It performs no network access and needs
// no authentication token.
func LoadMock(path string) (*Mock, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("github mock: file path is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("github mock: read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var file MockFile
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("github mock: decode %s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("github mock: %s: trailing data after JSON object", path)
		}
		return nil, fmt.Errorf("github mock: %s: trailing data after JSON object: %w", path, err)
	}
	ref, err := NewRef(file.Issue.Repository, file.Issue.Number)
	if err != nil {
		return nil, fmt.Errorf("github mock: issue: %w", err)
	}
	if strings.TrimSpace(file.Issue.Title) == "" {
		return nil, fmt.Errorf("github mock: issue.title must not be empty")
	}
	state := strings.TrimSpace(file.Issue.State)
	if state == "" {
		state = "open"
	}
	if state != "open" && state != "closed" {
		return nil, fmt.Errorf("github mock: issue.state must be open or closed")
	}
	if file.Issue.URL != "" && file.Issue.URL != ref.URL() {
		return nil, fmt.Errorf("github mock: issue.url %q does not match %s", file.Issue.URL, ref.URL())
	}
	m := &Mock{
		path:  path,
		ref:   ref,
		issue: Issue{Ref: ref, Title: file.Issue.Title, Body: file.Issue.Body, State: state},
	}
	seen := map[int64]bool{}
	for i, c := range file.Comments {
		if strings.TrimSpace(c.Body) == "" {
			return nil, fmt.Errorf("github mock: comments[%d].body must not be empty", i)
		}
		id := c.ID
		if id <= 0 {
			id = m.nextID + 1
		}
		if seen[id] {
			return nil, fmt.Errorf("github mock: duplicate comment id %d", id)
		}
		seen[id] = true
		if id > m.nextID {
			m.nextID = id
		}
		m.comments = append(m.comments, Comment{ID: id, URL: fmt.Sprintf("%s#issuecomment-%d", ref.URL(), id), Body: c.Body})
	}
	branchRefs, err := normalizeMockBranchRefs(file.BranchRefs)
	if err != nil {
		return nil, fmt.Errorf("github mock: %w", err)
	}
	pullRequests, nextPullNumber, err := normalizeMockPullRequests(file.PullRequests)
	if err != nil {
		return nil, fmt.Errorf("github mock: %w", err)
	}
	m.branchRefs = branchRefs
	m.pullRequests = pullRequests
	m.nextPullNumber = nextPullNumber
	return m, nil
}

// Path returns the mock file path.
func (m *Mock) Path() string { return m.path }

func (m *Mock) checkRef(ref Ref) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	if !ref.Equal(m.ref) {
		return fmt.Errorf("github mock: requested issue %s does not match mock issue %s", ref, m.ref)
	}
	return nil
}

// GetIssue returns the mock issue only when the requested reference matches.
func (m *Mock) GetIssue(ctx context.Context, ref Ref) (Issue, error) {
	if err := ctx.Err(); err != nil {
		return Issue{}, err
	}
	if err := m.checkRef(ref); err != nil {
		return Issue{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	issue := m.issue
	issue.Ref = ref
	return issue, nil
}

// ListComments returns a copy of the mock issue's comments.
func (m *Mock) ListComments(ctx context.Context, ref Ref) ([]Comment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.checkRef(ref); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Comment(nil), m.comments...), nil
}

// CreateComment appends a comment in memory and returns it with a synthetic id.
func (m *Mock) CreateComment(ctx context.Context, ref Ref, body string) (Comment, error) {
	if err := ctx.Err(); err != nil {
		return Comment{}, err
	}
	if err := m.checkRef(ref); err != nil {
		return Comment{}, err
	}
	if strings.TrimSpace(body) == "" {
		return Comment{}, fmt.Errorf("github mock: comment body must not be empty")
	}
	if len(body) > maxCommentBytes {
		return Comment{}, fmt.Errorf("github mock: comment body exceeds %d bytes", maxCommentBytes)
	}
	if strings.ContainsRune(body, 0) {
		return Comment{}, fmt.Errorf("github mock: comment body contains a NUL byte")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	comment := Comment{ID: m.nextID, URL: fmt.Sprintf("%s#issuecomment-%d", m.ref.URL(), m.nextID), Body: body}
	m.comments = append(m.comments, comment)
	return comment, nil
}

var _ Tracker = (*Mock)(nil)
