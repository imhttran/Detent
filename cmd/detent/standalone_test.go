package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/state"
)

// TestStandaloneCLIWorkflowExample drives the standalone CLI against a copy of
// the minimal example target repository using the deterministic mock provider.
// It exercises configuration loading, bundled skill discovery, approvals,
// retry/rollback, verification, isolation, application, events, and metrics.
func TestStandaloneCLIWorkflowExample(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("real verification sandbox requires macOS sandbox-exec")
	}
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		t.Skip("macOS sandbox-exec not available")
	}
	detentRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_HOME", detentRoot)
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	source := filepath.Join(detentRoot, "examples", "target-repo")
	target := t.TempDir()
	if err := copyTree(source, target); err != nil {
		t.Fatal(err)
	}
	standaloneGit(t, target, "init", "-b", "main")
	standaloneGit(t, target, "add", "-A")
	standaloneGit(t, target, "commit", "-m", "baseline")
	beforeHead := standaloneGit(t, target, "rev-parse", "HEAD")

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	origStdin := os.Stdin
	os.Stdin = devNull
	defer func() { os.Stdin = origStdin }()

	t.Chdir(target)
	varRoot := filepath.Join(target, "var")
	mockScript := filepath.Join(detentRoot, "examples", "mock-script.json")

	if code := run([]string{
		"run", "--provider", "mock", "--mock-script", mockScript,
		"--reviewer-provider", "ollama", "--reviewer-model", "inkling-2-small:cloud",
		"--request", "Update the example README and record a change note.",
		"--inject-fault", "implementation:1:verify_fail",
	}); code != 0 {
		t.Fatalf("run exit code = %d", code)
	}
	id := singleWorkflowID(t, varRoot)
	st := loadWorkflow(t, varRoot, id)
	if st.Status != state.StatusAwaitingHuman || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalDesign || st.Pending.ApprovalToken == "" {
		t.Fatalf("unexpected initial design checkpoint: status=%s pending=%+v", st.Status, st.Pending)
	}
	if !st.ReviewerConfigured || st.ReviewerProvider != "ollama" || st.ReviewerModel != "inkling-2-small:cloud" {
		t.Fatalf("reviewer binding not persisted: %+v", st)
	}
	if st.Task("requirements") == nil || st.Task("requirements").Status != state.TaskDone {
		t.Fatalf("requirements did not complete before design checkpoint")
	}
	if st.Task("planning") == nil || st.Task("planning").Status != state.TaskPending || st.Task("planning").Attempts != 0 {
		t.Fatalf("planning ran before design approval: %+v", st.Task("planning"))
	}

	// Noninteractive resume must stop at the same approval without bypassing it.
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume before approval exit code = %d", code)
	}
	st = loadWorkflow(t, varRoot, id)
	if st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalDesign || len(st.Approvals) != 0 {
		t.Fatalf("approval was bypassed: pending=%+v approvals=%d", st.Pending, len(st.Approvals))
	}
	// A wrong operator token must be rejected without changing state.
	if code := run([]string{
		"approve", id, "--kind", st.Pending.ApprovalKind, "--revision", strconv.Itoa(st.Pending.Revision),
		"--subject-hash", st.Pending.SubjectHash, "--task", st.Pending.Task, "--token", "wrong-token",
	}); code == 0 {
		t.Fatalf("wrong-token approval unexpectedly succeeded")
	}
	approvePendingCLI(t, varRoot, id, "design")
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume after design approval exit code = %d", code)
	}
	st = loadWorkflow(t, varRoot, id)
	if st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalPlan {
		t.Fatalf("expected plan approval checkpoint, pending=%+v", st.Pending)
	}
	if len(st.CandidatePlan) != 6 {
		t.Fatalf("candidate plan = %d tasks, want 6", len(st.CandidatePlan))
	}
	approvePendingCLI(t, varRoot, id, "plan")
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume after plan approval exit code = %d", code)
	}
	st = loadWorkflow(t, varRoot, id)
	if st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("expected release approval checkpoint, pending=%+v", st.Pending)
	}
	impl := st.Task("impl")
	if impl == nil || impl.Status != state.TaskDone || impl.Attempts != 2 {
		t.Fatalf("implementation retry state = %+v", impl)
	}
	for _, key := range []string{"tests", "docs", "review-a", "review-b"} {
		task := st.Task(key)
		if task == nil || task.Status != state.TaskDone {
			t.Fatalf("task %s not done: %+v", key, task)
		}
	}
	for _, key := range []string{"review-a", "review-b"} {
		if task := st.Task(key); task.ReviewIndependent == nil || !*task.ReviewIndependent {
			t.Fatalf("task %s should be labeled independent: %+v", key, task.ReviewIndependent)
		}
	}
	if release := st.Task("release"); release == nil || release.ResultStatus != "READY" {
		t.Fatalf("release task not awaiting approval with READY result: %+v", release)
	}
	// Workspace isolation: source tree is untouched until apply.
	if data, _ := os.ReadFile(filepath.Join(target, "README.md")); !strings.Contains(string(data), "minimal language-independent") {
		t.Fatalf("source README changed before apply: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(target, "notes", "changes.md")); !strings.Contains(string(data), "Initial baseline note") {
		t.Fatalf("source notes changed before apply: %q", data)
	}
	evs := readWorkflowEvents(t, varRoot, id)
	for _, want := range []struct{ typ, outcome string }{
		{state.EventWorkflowStarted, "started"},
		{state.EventVerification, "failed"},
		{state.EventRollback, "rolled_back"},
		{state.EventRetry, "scheduled"},
		{state.EventVerification, "passed"},
		{state.EventApproval, state.DecisionApproved},
	} {
		if !hasWorkflowEvent(evs, want.typ, want.outcome) {
			t.Fatalf("missing event %s/%s", want.typ, want.outcome)
		}
	}
	if !hasWorkflowEventForTask(evs, "review-a", state.EventTaskCompleted) || !hasWorkflowEventForTask(evs, "review-b", state.EventTaskCompleted) {
		t.Fatalf("parallel review tasks did not both complete")
	}
	for _, key := range []string{"review-a", "review-b"} {
		var sawReviewerStart bool
		for _, e := range evs {
			if e.Type == state.EventTaskStarted && e.Task == key {
				if e.Detail["profile"] != "reviewer" || e.Detail["review_independent"] != true {
					t.Fatalf("review task %s started with wrong reviewer labels: %+v", key, e.Detail)
				}
				sawReviewerStart = true
			}
		}
		if !sawReviewerStart {
			t.Fatalf("missing reviewer task_started event for %s", key)
		}
	}
	var approvals int
	for _, e := range evs {
		if e.Type == state.EventApproval {
			approvals++
		}
	}
	if approvals < 5 {
		t.Fatalf("approval events = %d, want design/plan request+decision and release request", approvals)
	}

	approvePendingCLI(t, varRoot, id, "release")
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume after release approval exit code = %d", code)
	}
	st = loadWorkflow(t, varRoot, id)
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	if release := st.Task("release"); release == nil || release.Status != state.TaskDone {
		t.Fatalf("release task not done: %+v", release)
	}
	finalEvents := readWorkflowEvents(t, varRoot, id)
	var finalApprovals int
	for _, e := range finalEvents {
		if e.Type == state.EventApproval {
			finalApprovals++
		}
	}
	if finalApprovals < 6 {
		t.Fatalf("final approval events = %d, want at least 6", finalApprovals)
	}
	if code := run([]string{"apply", id}); code != 0 {
		t.Fatalf("apply exit code = %d", code)
	}
	if data, _ := os.ReadFile(filepath.Join(target, "README.md")); !strings.Contains(string(data), "Updated by the Detent orchestration example") {
		t.Fatalf("approved README not applied: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(target, "notes", "changes.md")); !strings.Contains(string(data), "Updated README.md through Detent") {
		t.Fatalf("approved notes not applied: %q", data)
	}
	if afterHead := standaloneGit(t, target, "rev-parse", "HEAD"); afterHead != beforeHead {
		t.Fatalf("apply must not commit to the source repository")
	}
	if code := run([]string{"status", id}); code != 0 {
		t.Fatalf("status exit code = %d", code)
	}
	if code := run([]string{"metrics"}); code != 0 {
		t.Fatalf("metrics exit code = %d", code)
	}
	metricsEvents, err := state.ScanWorkflowEvents(varRoot)
	if err != nil {
		t.Fatal(err)
	}
	m := state.ComputeMetrics(metricsEvents)
	if m.Workflows != 1 || m.CompletedWorkflows != 1 || m.RetryEvents != 1 || m.RollbackEvents < 1 {
		t.Fatalf("unexpected metrics: %+v", m)
	}
	if m.AttemptsByProvider["mock"] == 0 || m.AttemptsByModel["mock"] == 0 {
		t.Fatalf("missing mock provider attribution in metrics: %+v", m)
	}
	if m.ReviewerAttempts < 2 || m.ReviewerAttemptsByProvider["mock"] < 2 || m.ReviewerAttemptsByOrigin[state.OriginMock] < 2 {
		t.Fatalf("missing mock reviewer attribution in metrics: %+v", m)
	}
	if m.ReviewerOutcomes["APPROVED"] < 2 {
		t.Fatalf("missing reviewer outcomes in metrics: %+v", m.ReviewerOutcomes)
	}
}

// TestStandaloneCLIGitHubIssueMockExample drives the standalone CLI with an
// offline GitHub issue mock and authorized issue updates using the mock
// provider and real macOS verification sandbox.
func TestStandaloneCLIGitHubIssueMockExample(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("real verification sandbox requires macOS sandbox-exec")
	}
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		t.Skip("macOS sandbox-exec not available")
	}
	detentRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_HOME", detentRoot)
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	for _, key := range []string{"DETENT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(key, "")
	}
	source := filepath.Join(detentRoot, "examples", "target-repo")
	target := t.TempDir()
	if err := copyTree(source, target); err != nil {
		t.Fatal(err)
	}
	standaloneGit(t, target, "init", "-b", "main")
	standaloneGit(t, target, "add", "-A")
	standaloneGit(t, target, "commit", "-m", "baseline")

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	origStdin := os.Stdin
	os.Stdin = devNull
	defer func() { os.Stdin = origStdin }()

	t.Chdir(target)
	varRoot := filepath.Join(target, "var")
	mockScript := filepath.Join(detentRoot, "examples", "mock-script.json")
	githubMock := filepath.Join(detentRoot, "examples", "github-issue-mock.json")
	if code := run([]string{
		"run", "--provider", "mock", "--mock-script", mockScript,
		"--issue", "imhttran/Detent#15", "--github-mock", githubMock, "--issue-publish",
	}); code != 0 {
		t.Fatalf("run exit code = %d", code)
	}
	id := singleWorkflowID(t, varRoot)
	st := loadWorkflow(t, varRoot, id)
	if st.Status != state.StatusAwaitingHuman || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalDesign {
		t.Fatalf("unexpected initial state: status=%s pending=%+v", st.Status, st.Pending)
	}
	if st.Issue == nil || st.Issue.Repository != "imhttran/Detent" || st.Issue.Number != 15 || st.Issue.URL != "https://github.com/imhttran/Detent/issues/15" || !st.Issue.Publish || st.Issue.MockFile != githubMock {
		t.Fatalf("unexpected issue link: %+v", st.Issue)
	}
	evs := readWorkflowEvents(t, varRoot, id)
	if !hasWorkflowEvent(evs, state.EventIssueLinked, "linked") || !hasWorkflowEvent(evs, state.EventIssueUpdate, "published") {
		t.Fatalf("missing issue integration events")
	}
	if len(st.IssueUpdates) != 2 {
		t.Fatalf("initial issue updates = %+v, want started and waiting design", st.IssueUpdates)
	}

	// A duplicate noninteractive resume must not duplicate published updates.
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume exit code = %d", code)
	}
	st = loadWorkflow(t, varRoot, id)
	if len(st.IssueUpdates) != 2 {
		t.Fatalf("duplicate resume changed issue updates: %+v", st.IssueUpdates)
	}

	approvePendingCLI(t, varRoot, id, "design")
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume after design approval exit code = %d", code)
	}
	approvePendingCLI(t, varRoot, id, "plan")
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume after plan approval exit code = %d", code)
	}
	approvePendingCLI(t, varRoot, id, "release")
	if code := run([]string{"resume", id}); code != 0 {
		t.Fatalf("resume after release approval exit code = %d", code)
	}
	st = loadWorkflow(t, varRoot, id)
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	var completed bool
	for _, update := range st.IssueUpdates {
		if !update.Published || update.CommentURL == "" || update.Error != "" {
			t.Fatalf("unpublished issue update: %+v", update)
		}
		if update.Key == "result:completed:r1" && update.Kind == "result" {
			completed = true
		}
		for _, forbidden := range []string{"Allow an issue to be used as workflow input", "Updated by the Detent orchestration example"} {
			if strings.Contains(update.CommentURL, forbidden) {
				t.Fatalf("issue update leaked content: %+v", update)
			}
		}
	}
	if !completed {
		t.Fatalf("missing completed result update: %+v", st.IssueUpdates)
	}
	if len(st.IssueUpdates) < 5 {
		t.Fatalf("issue updates = %d, want at least 5", len(st.IssueUpdates))
	}
	events := readWorkflowEvents(t, varRoot, id)
	if !hasWorkflowEvent(events, state.EventWorkflowCompleted, "completed") {
		t.Fatalf("missing workflow completion event")
	}
	if code := run([]string{"apply", id}); code != 0 {
		t.Fatalf("apply exit code = %d", code)
	}
	previewOut, previewErr, previewCode := captureOutput(t, func() int {
		return run([]string{"pr", id, "--base", "main"})
	})
	if previewCode != 0 || previewErr != "" {
		t.Fatalf("pr preview: code=%d stderr=%q", previewCode, previewErr)
	}
	idx := strings.Index(previewOut, "subject=")
	if idx < 0 {
		t.Fatalf("pr preview did not print subject hash: %q", previewOut)
	}
	subject := strings.Fields(previewOut[idx+len("subject="):])[0]
	prOut, prErr, prCode := captureOutput(t, func() int {
		return run([]string{"pr", id, "--base", "main", "--approve", "--subject-hash", subject})
	})
	if prCode != 0 || prErr != "" || !strings.Contains(prOut, "created pull request #1: https://github.com/imhttran/Detent/pull/1") {
		t.Fatalf("pr approve: code=%d stdout=%q stderr=%q", prCode, prOut, prErr)
	}
	st = loadWorkflow(t, varRoot, id)
	if st.PullRequest == nil || st.PullRequest.Number != 1 || st.PullRequest.Repository != "imhttran/Detent" || st.PullRequest.HeadSHA == "" {
		t.Fatalf("linked pull request = %+v", st.PullRequest)
	}
	if !hasWorkflowEvent(readWorkflowEvents(t, varRoot, id), state.EventPullRequest, "created") {
		t.Fatalf("missing pull_request created event")
	}
	statusMock := filepath.Join(t.TempDir(), "github-pr-status-mock.json")
	if err := os.WriteFile(statusMock, []byte(`{
		"issue": {"repository": "imhttran/Detent", "number": 15, "title": "Integrate GitHub Issues"},
		"pull_requests": [{
			"number": 1,
			"title": "Detent workflow `+id+`",
			"state": "open",
			"head_branch": "detent/`+id+`",
			"base_branch": "main",
			"head_sha": "`+st.PullRequest.HeadSHA+`",
			"check_runs": [{"name": "unit", "status": "completed", "conclusion": "success"}],
			"reviews": [{"author": "alice", "state": "APPROVED"}]
		}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	statusOut, statusErr, statusCode := captureOutput(t, func() int {
		return run([]string{"pr-status", id, "--github-mock", statusMock})
	})
	if statusCode != 0 || statusErr != "" || !strings.Contains(statusOut, `"checks"`) || !strings.Contains(statusOut, `"state": "success"`) || !strings.Contains(statusOut, `"approved": 1`) {
		t.Fatalf("pr-status: code=%d stdout=%q stderr=%q", statusCode, statusOut, statusErr)
	}
}

func approvePendingCLI(t *testing.T, varRoot, id, kind string) {
	t.Helper()
	st := loadWorkflow(t, varRoot, id)
	if st.Pending == nil || st.Pending.ApprovalKind != kind {
		t.Fatalf("no pending %s approval: %+v", kind, st.Pending)
	}
	args := []string{
		"approve", id, "--kind", st.Pending.ApprovalKind,
		"--revision", strconv.Itoa(st.Pending.Revision),
		"--subject-hash", st.Pending.SubjectHash,
		"--token", st.Pending.ApprovalToken,
	}
	if st.Pending.Task != "" {
		args = append(args, "--task", st.Pending.Task)
	}
	if code := run(args); code != 0 {
		t.Fatalf("approve %s exit code = %d", kind, code)
	}
}

func singleWorkflowID(t *testing.T, varRoot string) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(varRoot, "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("workflow directories = %d, want 1", len(entries))
	}
	return entries[0].Name()
}

func loadWorkflow(t *testing.T, varRoot, id string) *state.State {
	t.Helper()
	st, err := state.NewStore(varRoot, id).Load()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func readWorkflowEvents(t *testing.T, varRoot, id string) []state.Event {
	t.Helper()
	evs, err := state.ReadEvents(state.NewStore(varRoot, id).EventsPath())
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func hasWorkflowEvent(evs []state.Event, typ, outcome string) bool {
	for _, e := range evs {
		if e.Type == typ && (outcome == "" || e.Outcome == outcome) {
			return true
		}
	}
	return false
}

func hasWorkflowEventForTask(evs []state.Event, task, typ string) bool {
	for _, e := range evs {
		if e.Task == task && e.Type == typ {
			return true
		}
	}
	return false
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		return os.Chmod(target, info.Mode().Perm())
	})
}

func standaloneGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	base := []string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "core.hooksPath=/dev/null"}
	cmd := exec.Command("git", append(base, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}
