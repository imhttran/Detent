package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeMockFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "github-mock.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMockOfflineOperationsAndMarkerListing(t *testing.T) {
	t.Parallel()
	path := writeMockFile(t, `{
		"issue": {"repository": "imhttran/Detent", "number": 15, "title": "Integrate GitHub Issues", "body": "Body text", "state": "open"},
		"comments": [{"id": 4, "body": "<!-- detent:workflow=old update=progress:started -->"}]
	}`)
	mock, err := LoadMock(path)
	if err != nil {
		t.Fatalf("LoadMock: %v", err)
	}
	if mock.Path() != path {
		t.Fatalf("Path = %q, want %q", mock.Path(), path)
	}
	ref, _ := ParseRef("imhttran/Detent#15")
	issue, err := mock.GetIssue(context.Background(), ref)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if issue.Title != "Integrate GitHub Issues" || issue.Body != "Body text" || issue.State != "open" || !issue.Ref.Equal(ref) {
		t.Fatalf("unexpected issue: %+v", issue)
	}
	comments, err := mock.ListComments(context.Background(), ref)
	if err != nil || len(comments) != 1 || comments[0].ID != 4 || comments[0].URL != "https://github.com/imhttran/Detent/issues/15#issuecomment-4" {
		t.Fatalf("ListComments = %+v, %v", comments, err)
	}
	if !strings.Contains(comments[0].Body, "detent:workflow=old") {
		t.Fatalf("preloaded marker missing: %q", comments[0].Body)
	}
	created, err := mock.CreateComment(context.Background(), ref, "new update")
	if err != nil {
		t.Fatalf("CreateComment: %v", err)
	}
	if created.ID != 5 || created.URL != "https://github.com/imhttran/Detent/issues/15#issuecomment-5" || created.Body != "new update" {
		t.Fatalf("unexpected created comment: %+v", created)
	}
	comments, err = mock.ListComments(context.Background(), ref)
	if err != nil || len(comments) != 2 {
		t.Fatalf("comments after create = %d, %v", len(comments), err)
	}

	for _, other := range []string{"imhttran/Detent#16", "other/Detent#15"} {
		otherRef, _ := ParseRef(other)
		if _, err := mock.GetIssue(context.Background(), otherRef); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("GetIssue(%s) error = %v", other, err)
		}
		if _, err := mock.ListComments(context.Background(), otherRef); err == nil {
			t.Fatalf("ListComments(%s) unexpectedly succeeded", other)
		}
		if _, err := mock.CreateComment(context.Background(), otherRef, "x"); err == nil {
			t.Fatalf("CreateComment(%s) unexpectedly succeeded", other)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := mock.GetIssue(ctx, ref); err == nil {
		t.Fatalf("cancelled context succeeded")
	}
}

func TestLoadMockRejectsInvalidFiles(t *testing.T) {
	t.Parallel()
	valid := `{"issue":{"repository":"imhttran/Detent","number":15,"title":"Title"}}`
	cases := map[string]string{
		"unknown field": `{"issue":{"repository":"imhttran/Detent","number":15,"title":"Title","extra":1}}`,
		"trailing data": valid + `{}`,
		"missing title": `{"issue":{"repository":"imhttran/Detent","number":15,"title":"  "}}`,
		"invalid repo":  `{"issue":{"repository":"bad","number":15,"title":"Title"}}`,
		"zero number":   `{"issue":{"repository":"imhttran/Detent","number":0,"title":"Title"}}`,
		"invalid state": `{"issue":{"repository":"imhttran/Detent","number":15,"title":"Title","state":"weird"}}`,
		"url mismatch":  `{"issue":{"repository":"imhttran/Detent","number":15,"title":"Title","url":"https://github.com/imhttran/Detent/issues/16"}}`,
		"empty comment": `{"issue":{"repository":"imhttran/Detent","number":15,"title":"Title"},"comments":[{"id":1,"body":" "}]}`,
		"duplicate id":  `{"issue":{"repository":"imhttran/Detent","number":15,"title":"Title"},"comments":[{"id":1,"body":"a"},{"id":1,"body":"b"}]}`,
		"not JSON":      `not json`,
	}
	for name, content := range cases {
		path := writeMockFile(t, content)
		if _, err := LoadMock(path); err == nil {
			t.Fatalf("%s: LoadMock unexpectedly succeeded", name)
		}
	}
	if _, err := LoadMock(""); err == nil {
		t.Fatalf("LoadMock accepted empty path")
	}
	if _, err := LoadMock(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatalf("LoadMock accepted missing file")
	}
}
