package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/imhttran/Detent/internal/provider"
)

const (
	// DefaultBaseURL is the public GitHub REST API base URL.
	DefaultBaseURL = "https://api.github.com"

	defaultHTTPTimeout  = 20 * time.Second
	defaultMaxAttempts  = 3
	defaultRetryDelay   = 500 * time.Millisecond
	defaultMaxRetryWait = 30 * time.Second
	maxResponseBytes    = 1 << 20
	maxCommentBytes     = 60000
	maxCommentPages     = 50
	commentsPerPage     = 100
)

// Issue is the minimal issue data used as workflow input.
type Issue struct {
	Ref   Ref
	Title string
	Body  string
	State string
}

// Comment is an issue comment returned by the GitHub API.
type Comment struct {
	ID   int64
	URL  string
	Body string
}

// Tracker resolves issue input and publishes updates to one explicit issue.
type Tracker interface {
	GetIssue(ctx context.Context, ref Ref) (Issue, error)
	ListComments(ctx context.Context, ref Ref) ([]Comment, error)
	CreateComment(ctx context.Context, ref Ref, body string) (Comment, error)
}

// Options configures the GitHub REST client. Token is a secret and is never
// logged, persisted, or included in errors.
type Options struct {
	Token        string
	BaseURL      string
	HTTPClient   *http.Client
	MaxAttempts  int
	RetryDelay   time.Duration
	MaxRetryWait time.Duration
	Sleep        func(ctx context.Context, d time.Duration) error
}

// Client is a small least-privilege GitHub Issues and pull request REST client.
// Issue operations are limited to one explicit issue; pull request operations
// create commits/branches/PRs and observe checks and reviews without merging.
type Client struct {
	token        string
	baseURL      string
	httpClient   *http.Client
	maxAttempts  int
	retryDelay   time.Duration
	maxRetryWait time.Duration
	sleep        func(ctx context.Context, d time.Duration) error
}

func validateToken(token string) error {
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("github: authentication token is required; set DETENT_GITHUB_TOKEN in the trusted Detent configuration (fine-grained token with Issues read access, plus Issues write for --issue-publish and Contents/Pull requests write for detent pr), GH_TOKEN, or GITHUB_TOKEN")
	}
	if strings.TrimSpace(token) != token {
		return fmt.Errorf("github: authentication token must not have leading or trailing whitespace")
	}
	if len(token) > 4096 {
		return fmt.Errorf("github: authentication token is too long")
	}
	for _, r := range token {
		if r < 0x21 || r > 0x7e {
			return fmt.Errorf("github: authentication token contains invalid characters")
		}
	}
	return nil
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// NewClient validates options and creates a GitHub API client. Redirects are
// refused so the Authorization header is never forwarded to another host.
func NewClient(opts Options) (*Client, error) {
	if err := validateToken(opts.Token); err != nil {
		return nil, err
	}
	base := strings.TrimSpace(opts.BaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("github: invalid API base URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("github: API base URL must use https or http")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("github: API base URL must be a scheme and host without credentials, query, fragment, or path")
	}
	base = strings.TrimRight(u.String(), "/")

	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultHTTPTimeout}
	} else {
		copied := *hc
		hc = &copied
	}
	if hc.Timeout <= 0 {
		hc.Timeout = defaultHTTPTimeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	retryDelay := opts.RetryDelay
	if retryDelay <= 0 {
		retryDelay = defaultRetryDelay
	}
	maxRetryWait := opts.MaxRetryWait
	if maxRetryWait <= 0 {
		maxRetryWait = defaultMaxRetryWait
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = defaultSleep
	}
	return &Client{
		token:        opts.Token,
		baseURL:      base,
		httpClient:   hc,
		maxAttempts:  maxAttempts,
		retryDelay:   retryDelay,
		maxRetryWait: maxRetryWait,
		sleep:        sleep,
	}, nil
}

func (c *Client) redact(s string) string {
	if c.token != "" {
		s = strings.ReplaceAll(s, c.token, "[REDACTED]")
	}
	return provider.RedactSecrets(s)
}

func clipRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}

type retryHint struct {
	wait time.Duration
	has  bool
}

func githubErrorMessage(body []byte) string {
	var payload struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		return strings.TrimSpace(payload.Message)
	}
	return ""
}

func parseRetryAfter(raw string) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second, true
	}
	if when, err := http.ParseTime(raw); err == nil {
		d := time.Until(when)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

func parseRateReset(raw string) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	secs, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || secs <= 0 {
		return 0, false
	}
	d := time.Until(time.Unix(secs, 0))
	if d < 0 {
		d = 0
	}
	return d, true
}

func (c *Client) request(ctx context.Context, method, path string, reqBody []byte, idempotent bool) ([]byte, error) {
	attempts := 1
	if idempotent {
		attempts = c.maxAttempts
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		var reader io.Reader
		if reqBody != nil {
			reader = bytes.NewReader(reqBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
		if err != nil {
			return nil, fmt.Errorf("GitHub API %s %s: build request: %s", method, path, c.redact(err.Error()))
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("User-Agent", "detent")
		if reqBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("GitHub API %s %s: %s", method, path, c.redact(err.Error()))
			if attempt == attempts {
				return nil, lastErr
			}
			if serr := c.sleep(ctx, c.backoff(attempt)); serr != nil {
				return nil, serr
			}
			continue
		}
		body, readErr := readLimited(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("GitHub API %s %s: read response: %s", method, path, c.redact(readErr.Error()))
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return body, nil
		}
		apiErr, hint, retryable := c.statusError(method, path, resp, body)
		lastErr = apiErr
		if !idempotent || !retryable || attempt == attempts {
			return nil, lastErr
		}
		wait := c.backoff(attempt)
		if hint != nil && hint.has {
			if hint.wait > c.maxRetryWait {
				return nil, fmt.Errorf("%s (retry wait %s exceeds the %s bound)", apiErr.Error(), hint.wait, c.maxRetryWait)
			}
			wait = hint.wait
		}
		if wait > c.maxRetryWait {
			wait = c.maxRetryWait
		}
		if serr := c.sleep(ctx, wait); serr != nil {
			return nil, serr
		}
	}
	return nil, lastErr
}

func (c *Client) backoff(attempt int) time.Duration {
	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 10 {
		shift = 10
	}
	d := c.retryDelay * time.Duration(1<<shift)
	if d > c.maxRetryWait {
		d = c.maxRetryWait
	}
	return d
}

func (c *Client) statusError(method, path string, resp *http.Response, body []byte) (error, *retryHint, bool) {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("GitHub API %s %s: HTTP %d redirect refused", method, path, resp.StatusCode), nil, false
	}
	msg := githubErrorMessage(body)
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	apiErr := &APIError{Method: method, Path: path, StatusCode: resp.StatusCode, Message: c.redact(clipRunes(msg, 300))}
	if resp.StatusCode == http.StatusTooManyRequests {
		hint := &retryHint{}
		if d, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
			hint.wait, hint.has = d, true
		} else if d, ok := parseRateReset(resp.Header.Get("X-RateLimit-Reset")); ok {
			hint.wait, hint.has = d, true
		}
		return apiErr, hint, true
	}
	if resp.StatusCode == http.StatusForbidden && (resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0") {
		hint := &retryHint{}
		if d, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
			hint.wait, hint.has = d, true
		} else if d, ok := parseRateReset(resp.Header.Get("X-RateLimit-Reset")); ok {
			hint.wait, hint.has = d, true
		}
		return apiErr, hint, true
	}
	return apiErr, nil, resp.StatusCode >= 500
}

func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("response exceeds %d bytes", maxResponseBytes)
	}
	return data, nil
}

// GetIssue fetches one explicit issue. The response number must match the
// requested reference.
func (c *Client) GetIssue(ctx context.Context, ref Ref) (Issue, error) {
	if err := ref.Validate(); err != nil {
		return Issue{}, err
	}
	data, err := c.request(ctx, http.MethodGet, ref.APIPath(), nil, true)
	if err != nil {
		return Issue{}, err
	}
	var payload struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		State  string `json:"state"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return Issue{}, fmt.Errorf("GitHub API GET %s: decode response: %s", ref.APIPath(), c.redact(err.Error()))
	}
	if payload.Number != ref.Number {
		return Issue{}, fmt.Errorf("GitHub API GET %s: response issue number %d does not match requested %d", ref.APIPath(), payload.Number, ref.Number)
	}
	return Issue{Ref: ref, Title: payload.Title, Body: payload.Body, State: payload.State}, nil
}

// ListComments lists comments on one explicit issue, bounded by a page limit.
func (c *Client) ListComments(ctx context.Context, ref Ref) ([]Comment, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	var out []Comment
	for page := 1; page <= maxCommentPages; page++ {
		path := fmt.Sprintf("%s/comments?per_page=%d&page=%d", ref.APIPath(), commentsPerPage, page)
		data, err := c.request(ctx, http.MethodGet, path, nil, true)
		if err != nil {
			return nil, err
		}
		var payload []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return nil, fmt.Errorf("GitHub API GET %s: decode response: %s", path, c.redact(err.Error()))
		}
		for _, item := range payload {
			out = append(out, Comment{ID: item.ID, URL: fmt.Sprintf("%s#issuecomment-%d", ref.URL(), item.ID), Body: item.Body})
		}
		if len(payload) < commentsPerPage {
			return out, nil
		}
	}
	return nil, fmt.Errorf("GitHub API GET %s/comments: comment listing exceeded %d pages", ref.APIPath(), maxCommentPages)
}

// CreateComment creates a comment on one explicit issue. It is a single
// attempt so a lost response cannot silently duplicate the comment.
func (c *Client) CreateComment(ctx context.Context, ref Ref, body string) (Comment, error) {
	if err := ref.Validate(); err != nil {
		return Comment{}, err
	}
	if strings.TrimSpace(body) == "" {
		return Comment{}, fmt.Errorf("github: comment body must not be empty")
	}
	if len(body) > maxCommentBytes {
		return Comment{}, fmt.Errorf("github: comment body exceeds %d bytes", maxCommentBytes)
	}
	if strings.ContainsRune(body, 0) {
		return Comment{}, fmt.Errorf("github: comment body contains a NUL byte")
	}
	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return Comment{}, fmt.Errorf("github: encode comment: %s", c.redact(err.Error()))
	}
	data, err := c.request(ctx, http.MethodPost, ref.APIPath()+"/comments", payload, false)
	if err != nil {
		return Comment{}, err
	}
	var resp struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return Comment{}, fmt.Errorf("GitHub API POST %s/comments: decode response: %s", ref.APIPath(), c.redact(err.Error()))
	}
	if resp.ID <= 0 {
		return Comment{}, fmt.Errorf("GitHub API POST %s/comments: response did not include a comment id", ref.APIPath())
	}
	return Comment{ID: resp.ID, URL: fmt.Sprintf("%s#issuecomment-%d", ref.URL(), resp.ID), Body: body}, nil
}
