package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const testToken = "ghp_testtoken1234567890abcdef"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testResponse(status int, body string, headers map[string]string) *http.Response {
	h := make(http.Header)
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newTestClient(t *testing.T, handler func(*http.Request) (*http.Response, error), opts Options) *Client {
	t.Helper()
	if opts.Token == "" {
		opts.Token = testToken
	}
	if opts.BaseURL == "" {
		opts.BaseURL = "https://api.github.test"
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Transport: roundTripFunc(handler)}
	}
	if opts.Sleep == nil {
		opts.Sleep = func(context.Context, time.Duration) error { return nil }
	}
	if opts.RetryDelay == 0 {
		opts.RetryDelay = time.Millisecond
	}
	c, err := NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func TestClientGetIssueSendsLeastPrivilegeRequest(t *testing.T) {
	t.Parallel()
	ref, err := ParseRef("imhttran/Detent#15")
	if err != nil {
		t.Fatal(err)
	}
	var gotMethod, gotURL, gotAuth, gotAccept, gotVersion, gotUA, gotContentType string
	c := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		gotMethod = r.Method
		gotURL = r.URL.String()
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		gotVersion = r.Header.Get("X-GitHub-Api-Version")
		gotUA = r.Header.Get("User-Agent")
		gotContentType = r.Header.Get("Content-Type")
		return testResponse(200, `{"number":15,"title":"Integrate GitHub Issues","body":"Body text","state":"open"}`, nil), nil
	}, Options{})
	issue, err := c.GetIssue(context.Background(), ref)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if issue.Title != "Integrate GitHub Issues" || issue.Body != "Body text" || issue.State != "open" || !issue.Ref.Equal(ref) {
		t.Fatalf("unexpected issue: %+v", issue)
	}
	if gotMethod != http.MethodGet || gotURL != "https://api.github.test/repos/imhttran/Detent/issues/15" {
		t.Fatalf("request = %s %s", gotMethod, gotURL)
	}
	if gotAuth != "Bearer "+testToken {
		t.Fatalf("Authorization header not set to bearer token")
	}
	if gotAccept != "application/vnd.github+json" || gotVersion != "2022-11-28" || gotUA != "detent" {
		t.Fatalf("unexpected GitHub headers: accept=%q version=%q ua=%q", gotAccept, gotVersion, gotUA)
	}
	if gotContentType != "" {
		t.Fatalf("GET unexpectedly set Content-Type %q", gotContentType)
	}
}

func TestClientGetIssueRejectsMismatchAndRedactsToken(t *testing.T) {
	t.Parallel()
	ref, _ := ParseRef("imhttran/Detent#15")
	c := newTestClient(t, func(*http.Request) (*http.Response, error) {
		return testResponse(200, `{"number":16,"title":"Wrong","body":"","state":"open"}`, nil), nil
	}, Options{})
	if _, err := c.GetIssue(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected number mismatch error, got %v", err)
	}
	c2 := newTestClient(t, func(*http.Request) (*http.Response, error) {
		return testResponse(404, `{"message":"bad token `+testToken+`"}`, nil), nil
	}, Options{})
	_, err := c2.GetIssue(context.Background(), ref)
	if err == nil {
		t.Fatalf("expected 404 error")
	}
	if strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "[REDACTED]") || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("error was not safely redacted: %v", err)
	}
}

func TestClientGetIssueRetriesTransientAndRateLimit(t *testing.T) {
	t.Parallel()
	ref, _ := ParseRef("imhttran/Detent#15")
	var sleeps []time.Duration
	attempts := 0
	c := newTestClient(t, func(*http.Request) (*http.Response, error) {
		attempts++
		switch attempts {
		case 1:
			return testResponse(500, `{"message":"server error"}`, nil), nil
		case 2:
			return testResponse(429, `{"message":"rate limited"}`, map[string]string{"Retry-After": "1"}), nil
		default:
			return testResponse(200, `{"number":15,"title":"T","body":"B","state":"open"}`, nil), nil
		}
	}, Options{
		MaxAttempts: 3,
		RetryDelay:  10 * time.Millisecond,
		Sleep: func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})
	if _, err := c.GetIssue(context.Background(), ref); err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if len(sleeps) != 2 || sleeps[0] != 10*time.Millisecond || sleeps[1] != time.Second {
		t.Fatalf("sleeps = %v, want [10ms 1s]", sleeps)
	}
}

func TestClientRetryBoundsAndNonRetryableErrors(t *testing.T) {
	t.Parallel()
	ref, _ := ParseRef("imhttran/Detent#15")

	serverErrAttempts := 0
	c := newTestClient(t, func(*http.Request) (*http.Response, error) {
		serverErrAttempts++
		return testResponse(500, `{"message":"down"}`, nil), nil
	}, Options{MaxAttempts: 2})
	_, err := c.GetIssue(context.Background(), ref)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || serverErrAttempts != 2 {
		t.Fatalf("5xx retry: attempts=%d err=%v", serverErrAttempts, err)
	}

	notFoundAttempts := 0
	c2 := newTestClient(t, func(*http.Request) (*http.Response, error) {
		notFoundAttempts++
		return testResponse(404, `{"message":"Not Found"}`, nil), nil
	}, Options{MaxAttempts: 3})
	if _, err := c2.GetIssue(context.Background(), ref); err == nil || notFoundAttempts != 1 {
		t.Fatalf("404 should not retry: attempts=%d err=%v", notFoundAttempts, err)
	}

	sleeps := 0
	c3 := newTestClient(t, func(*http.Request) (*http.Response, error) {
		return testResponse(429, `{"message":"slow down"}`, map[string]string{"Retry-After": "60"}), nil
	}, Options{MaxAttempts: 3, MaxRetryWait: 5 * time.Second, Sleep: func(context.Context, time.Duration) error {
		sleeps++
		return nil
	}})
	_, err = c3.GetIssue(context.Background(), ref)
	if err == nil || !strings.Contains(err.Error(), "exceeds") || sleeps != 0 {
		t.Fatalf("bounded retry-after: sleeps=%d err=%v", sleeps, err)
	}
}

func TestClientRefusesRedirectsAndInvalidOptions(t *testing.T) {
	t.Parallel()
	ref, _ := ParseRef("imhttran/Detent#15")
	attempts := 0
	c := newTestClient(t, func(*http.Request) (*http.Response, error) {
		attempts++
		return testResponse(302, "", map[string]string{"Location": "https://evil.test/steal"}), nil
	}, Options{})
	if _, err := c.GetIssue(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "redirect refused") || attempts != 1 {
		t.Fatalf("redirect handling: attempts=%d err=%v", attempts, err)
	}

	if _, err := NewClient(Options{Token: ""}); err == nil || !strings.Contains(err.Error(), "DETENT_GITHUB_TOKEN") {
		t.Fatalf("missing token error = %v", err)
	}
	if _, err := NewClient(Options{Token: " " + testToken}); err == nil {
		t.Fatalf("token with whitespace accepted")
	}
	if _, err := NewClient(Options{Token: testToken, BaseURL: "https://user:pass@api.github.test"}); err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("base URL with credentials error = %v", err)
	}
	if _, err := NewClient(Options{Token: testToken, BaseURL: "https://api.github.test/prefix"}); err == nil {
		t.Fatalf("base URL with path accepted")
	}
	if _, err := NewClient(Options{Token: testToken, BaseURL: "ftp://api.github.test"}); err == nil {
		t.Fatalf("base URL with unsupported scheme accepted")
	}
}

func TestClientCommentsTargetOnlyLinkedIssue(t *testing.T) {
	t.Parallel()
	ref, _ := ParseRef("imhttran/Detent#15")
	var requests []string
	var postedBody string
	nextID := int64(9)
	c := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.String())
		if r.Method == http.MethodGet {
			return testResponse(200, `[{"id":7,"body":"old comment"}]`, nil), nil
		}
		var payload struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		postedBody = payload.Body
		nextID++
		return testResponse(201, fmt.Sprintf(`{"id":%d}`, nextID), nil), nil
	}, Options{})
	comments, err := c.ListComments(context.Background(), ref)
	if err != nil {
		t.Fatalf("ListComments: %v", err)
	}
	if len(comments) != 1 || comments[0].ID != 7 || comments[0].Body != "old comment" ||
		comments[0].URL != "https://github.com/imhttran/Detent/issues/15#issuecomment-7" {
		t.Fatalf("unexpected comments: %+v", comments)
	}
	created, err := c.CreateComment(context.Background(), ref, "**update**")
	if err != nil {
		t.Fatalf("CreateComment: %v", err)
	}
	if created.ID != 10 || created.URL != "https://github.com/imhttran/Detent/issues/15#issuecomment-10" || postedBody != "**update**" {
		t.Fatalf("unexpected created comment: %+v body=%q", created, postedBody)
	}
	want := []string{
		"GET https://api.github.test/repos/imhttran/Detent/issues/15/comments?per_page=100&page=1",
		"POST https://api.github.test/repos/imhttran/Detent/issues/15/comments",
	}
	if len(requests) != len(want) || requests[0] != want[0] || requests[1] != want[1] {
		t.Fatalf("requests = %v, want %v", requests, want)
	}
}

func TestClientListCommentsPaginatesWithBound(t *testing.T) {
	t.Parallel()
	ref, _ := ParseRef("imhttran/Detent#15")
	var queries []string
	c := newTestClient(t, func(r *http.Request) (*http.Response, error) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Get("page") == "1" {
			items := make([]map[string]any, commentsPerPage)
			for i := range items {
				items[i] = map[string]any{"id": i + 1, "body": "c"}
			}
			data, _ := json.Marshal(items)
			return testResponse(200, string(data), nil), nil
		}
		return testResponse(200, `[{"id":101,"body":"last"}]`, nil), nil
	}, Options{})
	comments, err := c.ListComments(context.Background(), ref)
	if err != nil {
		t.Fatalf("ListComments: %v", err)
	}
	if len(comments) != commentsPerPage+1 || comments[len(comments)-1].ID != 101 {
		t.Fatalf("comments = %d, last=%+v", len(comments), comments[len(comments)-1])
	}
	if len(queries) != 2 || queries[0] != "per_page=100&page=1" || queries[1] != "per_page=100&page=2" {
		t.Fatalf("queries = %v", queries)
	}
}

func TestClientCreateCommentDoesNotRetryAndValidatesBody(t *testing.T) {
	t.Parallel()
	ref, _ := ParseRef("imhttran/Detent#15")
	attempts := 0
	c := newTestClient(t, func(*http.Request) (*http.Response, error) {
		attempts++
		return testResponse(500, `{"message":"down"}`, nil), nil
	}, Options{MaxAttempts: 3})
	if _, err := c.CreateComment(context.Background(), ref, "body"); err == nil || attempts != 1 {
		t.Fatalf("POST retry behavior: attempts=%d err=%v", attempts, err)
	}
	calls := 0
	c2 := newTestClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		return testResponse(201, `{"id":1}`, nil), nil
	}, Options{})
	for _, bad := range []string{"", "   ", "nul\x00byte", strings.Repeat("x", maxCommentBytes+1)} {
		if _, err := c2.CreateComment(context.Background(), ref, bad); err == nil {
			t.Fatalf("CreateComment accepted invalid body of len %d", len(bad))
		}
	}
	if calls != 0 {
		t.Fatalf("invalid bodies triggered %d HTTP calls", calls)
	}
}
