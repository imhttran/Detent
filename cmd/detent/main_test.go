package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
)

func seedPendingDesign(t *testing.T, root, id string) (*state.Store, *state.State) {
	t.Helper()
	varRoot := filepath.Join(root, "var")
	store := state.NewStore(varRoot, id)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := state.NewState(id, "request", "mock", state.OriginMock, now)
	st.Status = state.StatusAwaitingHuman
	st.Baseline = "baseline"
	st.PlanRevision = 1
	st.Tasks = append(st.Tasks, state.TaskState{
		Spec:             state.TaskSpec{Key: "architecture", Title: "Design", Skill: "architecture", Objective: "Design it", MaxAttempts: 2},
		Status:           state.TaskRunning,
		Attempts:         1,
		Revision:         1,
		LastArtifactHash: "subject-hash-1",
	})
	st.Pending = &state.Pending{
		Kind:          "approval",
		ApprovalKind:  state.ApprovalDesign,
		Task:          "architecture",
		SubjectHash:   "subject-hash-1",
		Revision:      1,
		Summary:       "Approve design",
		ApprovalToken: "token-123",
	}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(varRoot, "workspaces", id), 0o755); err != nil {
		t.Fatal(err)
	}
	return store, st
}

func seedPendingClarification(t *testing.T, root, id string) (*state.Store, *state.State) {
	t.Helper()
	varRoot := filepath.Join(root, "var")
	store := state.NewStore(varRoot, id)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := state.NewState(id, "request", "mock", state.OriginMock, now)
	st.Status = state.StatusAwaitingHuman
	st.Baseline = "baseline"
	st.PlanRevision = 1
	st.Tasks = append(st.Tasks, state.TaskState{
		Spec:     state.TaskSpec{Key: "requirements", Title: "Requirements", Skill: "requirements", Objective: "Capture requirements", MaxAttempts: 2},
		Status:   state.TaskPending,
		Revision: 1,
	})
	st.Pending = &state.Pending{
		Kind:               "clarification",
		Task:               "requirements",
		Revision:           1,
		Round:              1,
		Summary:            "clarification required for task \"requirements\"",
		Questions:          []string{"Which backend?", "Which TTL?"},
		QuestionIDs:        []string{"q1", "q2"},
		ClarificationToken: "answer-token-123",
	}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	return store, st
}

func TestEngineForHonorsTrustedConfigDir(t *testing.T) {
	for _, key := range []string{
		"DETENT_PRIMARY_PROVIDER", "DETENT_PRIMARY_MODEL",
		"DETENT_FALLBACK_PROVIDER", "DETENT_FALLBACK_MODEL",
		"DETENT_REVIEWER_PROVIDER", "DETENT_REVIEWER_MODEL",
		"DETENT_FALLBACK_ENABLED", "DETENT_CLAUDE_BIN", "DETENT_OLLAMA_BIN",
		"DETENT_TASK_TIMEOUT", "DETENT_MAX_TURNS",
		"DETENT_MAX_COOLDOWN", "DETENT_QUOTA_COOLDOWN",
	} {
		t.Setenv(key, "")
	}
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, ".env"), []byte("DETENT_PRIMARY_PROVIDER=claude\nDETENT_PRIMARY_MODEL=config-dir-model\nDETENT_REVIEWER_PROVIDER=ollama\nDETENT_REVIEWER_MODEL=config-dir-reviewer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_CONFIG_DIR", configDir)
	detentRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_HOME", detentRoot)
	target := t.TempDir()
	targetConfig := `{"verification":{"verify":["/bin/true"],"verify_all":["/bin/true"]},"authorized_write_scopes":["README.md"]}`
	if err := os.WriteFile(filepath.Join(target, "detent.json"), []byte(targetConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(target)
	eng, err := engineFor(provider.Overrides{})
	if err != nil {
		t.Fatalf("engineFor: %v", err)
	}
	if eng.Config.PrimaryProvider != provider.ProviderClaude || eng.Config.PrimaryModel != "config-dir-model" {
		t.Fatalf("engine did not honor DETENT_CONFIG_DIR: %+v", eng.Config)
	}
	if eng.Config.ReviewerProvider != provider.ProviderOllama || eng.Config.ReviewerModel != "config-dir-reviewer" || !eng.Config.ReviewerConfigured() {
		t.Fatalf("engine did not honor reviewer configuration: %+v", eng.Config)
	}
}

func TestPreflightRejectsInvalidProviderOverride(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	t.Setenv("DETENT_REVIEWER_PROVIDER", "")
	t.Setenv("DETENT_REVIEWER_MODEL", "")
	t.Chdir(t.TempDir())
	if code := run([]string{"preflight", "--primary-provider", "bogus"}); code == 0 {
		t.Fatalf("preflight accepted invalid provider override")
	}
	if code := run([]string{"preflight", "--primary-provider", "claude", "--primary-model", "bad model"}); code == 0 {
		t.Fatalf("preflight accepted invalid model override")
	}
	if code := run([]string{"preflight", "--reviewer-provider", "bogus", "--reviewer-model", "m"}); code == 0 {
		t.Fatalf("preflight accepted invalid reviewer provider override")
	}
	if code := run([]string{"preflight", "--reviewer-provider", "ollama"}); code == 0 {
		t.Fatalf("preflight accepted partial reviewer configuration")
	}
	if code := run([]string{"preflight", "--reviewer-provider", "ollama", "--reviewer-model", "bad model"}); code == 0 {
		t.Fatalf("preflight accepted invalid reviewer model override")
	}
}

func TestDecisionDoesNotDependOnProviderConfig(t *testing.T) {
	t.Setenv("DETENT_PRIMARY_PROVIDER", "typo")
	t.Setenv("DETENT_FALLBACK_ENABLED", "not-a-bool")
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, ".env"), []byte("DETENT_PRIMARY_PROVIDER=typo\nDETENT_FALLBACK_ENABLED=not-a-bool\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_CONFIG_DIR", configDir)
	root := t.TempDir()
	t.Chdir(root)
	seedPendingDesign(t, root, "wf-invalid-config")
	base := []string{"approve", "wf-invalid-config", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123"}
	if code := run(base); code != 0 {
		t.Fatalf("approve with invalid provider config exit code = %d, want 0", code)
	}
}

func TestApproveAndRejectCommands(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	store, _ := seedPendingDesign(t, root, "wf-approve")
	base := []string{"approve", "wf-approve", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123"}

	if code := run(base); code != 0 {
		t.Fatalf("approve exit code = %d, want 0", code)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Approvals) != 1 || loaded.Approvals[0].Decision != state.DecisionApproved || loaded.Approvals[0].Actor != state.ActorHuman {
		t.Fatalf("unexpected approvals: %+v", loaded.Approvals)
	}
	if loaded.ApprovalPolicy != "standard" || loaded.Approvals[0].Policy != "standard" {
		t.Fatalf("legacy state did not persist the standard approval policy: state=%q approval=%q", loaded.ApprovalPolicy, loaded.Approvals[0].Policy)
	}
	if loaded.Pending == nil || !loaded.Pending.DecisionRecorded {
		t.Fatalf("pending decision not recorded: %+v", loaded.Pending)
	}
	if code := run(base); code == 0 {
		t.Fatalf("duplicate approve command unexpectedly succeeded")
	}
	wrongToken := append([]string{}, base...)
	wrongToken[len(wrongToken)-1] = "wrong-token"
	if code := run(wrongToken); code == 0 {
		t.Fatalf("wrong-token approve command unexpectedly succeeded")
	}

	rejectStore, _ := seedPendingDesign(t, root, "wf-reject")
	if code := run([]string{"reject", "wf-reject", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123"}); code == 0 {
		t.Fatalf("reject without feedback unexpectedly succeeded")
	}
	if code := run([]string{"reject", "wf-reject", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123", "--feedback", "needs detail"}); code != 0 {
		t.Fatalf("reject exit code = %d, want 0", code)
	}
	rejected, err := rejectStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(rejected.Approvals) != 1 || rejected.Approvals[0].Decision != state.DecisionRejected || rejected.Approvals[0].Feedback != "needs detail" {
		t.Fatalf("unexpected rejection approvals: %+v", rejected.Approvals)
	}
}

func TestAnswerCommand(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	store, _ := seedPendingClarification(t, root, "wf-answer")
	base := []string{"answer", "wf-answer", "--revision", "1", "--task", "requirements", "--round", "1", "--token", "answer-token-123", "--answer", "q2=30 days", "--answer", "q1=JSON file"}

	out, errOut, code := captureOutput(t, func() int { return run(base) })
	if code != 0 {
		t.Fatalf("answer exit code = %d stdout=%s stderr=%s", code, out, errOut)
	}
	if strings.Contains(out, "answer-token-123") || strings.Contains(errOut, "answer-token-123") {
		t.Fatalf("answer output echoed the token: stdout=%s stderr=%s", out, errOut)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Clarifications) != 1 {
		t.Fatalf("clarifications = %d, want 1", len(loaded.Clarifications))
	}
	c := loaded.Clarifications[0]
	if c.Actor != state.ActorHuman || len(c.Answers) != 2 || c.Answers[0] != "JSON file" || c.Answers[1] != "30 days" {
		t.Fatalf("clarification answers not mapped: %+v", c)
	}
	if len(c.QuestionIDs) != 2 || c.QuestionIDs[0] != "q1" || c.QuestionIDs[1] != "q2" {
		t.Fatalf("clarification question identities missing: %+v", c)
	}
	if loaded.Pending == nil || !loaded.Pending.AnswersRecorded {
		t.Fatalf("pending answers not recorded: %+v", loaded.Pending)
	}
	events, err := state.ReadEvents(store.EventsPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != state.EventClarification || events[0].Outcome != "answered" || events[0].Actor != state.ActorHuman {
		t.Fatalf("unexpected clarification events: %+v", events)
	}

	if _, _, code := captureOutput(t, func() int { return run(base) }); code == 0 {
		t.Fatalf("duplicate answer command unexpectedly succeeded")
	}

	for _, args := range [][]string{
		{"answer"},
		{"answer", "wf-answer", "--revision", "1", "--task", "requirements", "--round", "1", "--token", "answer-token-123"},
		{"answer", "wf-answer", "--revision", "1", "--task", "requirements", "--round", "1", "--token", "answer-token-123", "--answer", "q1"},
		{"answer", "wf-answer", "--revision", "0", "--task", "requirements", "--round", "1", "--token", "answer-token-123", "--answer", "q1=x"},
	} {
		if _, _, code := captureOutput(t, func() int { return run(args) }); code != 2 {
			t.Fatalf("answer args %v exit code = %d, want 2", args, code)
		}
	}

	seedPendingClarification(t, root, "wf-answer-wrong-token")
	wrongToken := []string{"answer", "wf-answer-wrong-token", "--revision", "1", "--task", "requirements", "--round", "1", "--token", "wrong-token", "--answer", "q1=x", "--answer", "q2=y"}
	_, errOut, code = captureOutput(t, func() int { return run(wrongToken) })
	if code == 0 || !strings.Contains(errOut, "authorization") {
		t.Fatalf("wrong token answer exit code = %d stderr=%s, want authorization error", code, errOut)
	}

	byNameStore, byNameState := seedPendingClarification(t, root, "wf-answer-by-name")
	byNameState.Name = "Clarify me"
	if err := byNameStore.Save(byNameState); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := captureOutput(t, func() int {
		return run([]string{"answer", "Clarify me", "--revision", "1", "--task", "requirements", "--round", "1", "--token", "answer-token-123", "--answer", "q1=A", "--answer", "q2=B"})
	}); code != 0 {
		t.Fatalf("answer by name exit code = %d stderr=%s", code, errOut)
	}
}

func TestListStatusMetricsExposeWorkflowNames(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	varRoot := filepath.Join(root, "var")

	seedPendingDesign(t, root, "wf-legacy")
	uniqueStore, uniqueState := seedPendingDesign(t, root, "wf-unique")
	uniqueState.Name = "Release 🚀 / café"
	if err := uniqueStore.Save(uniqueState); err != nil {
		t.Fatal(err)
	}
	dupAStore, dupA := seedPendingDesign(t, root, "wf-dup-a")
	dupA.Name = "Duplicate name"
	if err := dupAStore.Save(dupA); err != nil {
		t.Fatal(err)
	}
	dupBStore, dupB := seedPendingDesign(t, root, "wf-dup-b")
	dupB.Name = "Duplicate name"
	if err := dupBStore.Save(dupB); err != nil {
		t.Fatal(err)
	}
	appendStartEvent(t, varRoot, "wf-unique", "Release 🚀 / café")
	appendStartEvent(t, varRoot, "wf-legacy", "")

	out, errOut, code := captureOutput(t, func() int { return run([]string{"list"}) })
	if code != 0 {
		t.Fatalf("list exit code = %d stderr=%s", code, errOut)
	}
	var infos []state.WorkflowInfo
	if err := json.Unmarshal([]byte(out), &infos); err != nil {
		t.Fatalf("list output is not JSON: %v: %s", err, out)
	}
	if len(infos) != 4 {
		t.Fatalf("list returned %d workflows, want 4: %s", len(infos), out)
	}
	byID := map[string]state.WorkflowInfo{}
	for _, info := range infos {
		byID[info.ID] = info
	}
	if byID["wf-legacy"].Name != "" || byID["wf-unique"].Name != "Release 🚀 / café" || byID["wf-dup-a"].Name != "Duplicate name" || byID["wf-dup-b"].Name != "Duplicate name" {
		t.Fatalf("list names = %+v", byID)
	}

	statusOut, statusErr, code := captureOutput(t, func() int {
		return run([]string{"status", "Release 🚀 / café"})
	})
	if code != 0 {
		t.Fatalf("status by name exit code = %d stderr=%s", code, statusErr)
	}
	var statusByName state.State
	if err := json.Unmarshal([]byte(statusOut), &statusByName); err != nil {
		t.Fatalf("status output is not JSON: %v: %s", err, statusOut)
	}
	if statusByName.ID != "wf-unique" || statusByName.Name != "Release 🚀 / café" {
		t.Fatalf("status by name = id %q name %q", statusByName.ID, statusByName.Name)
	}
	statusByIDOut, _, code := captureOutput(t, func() int { return run([]string{"status", "wf-unique"}) })
	if code != 0 {
		t.Fatalf("status by id exit code = %d", code)
	}
	var statusByID state.State
	if err := json.Unmarshal([]byte(statusByIDOut), &statusByID); err != nil {
		t.Fatalf("status by id output is not JSON: %v: %s", err, statusByIDOut)
	}
	if statusByID.ID != statusByName.ID || statusByID.Name != statusByName.Name {
		t.Fatalf("status by id = id %q name %q", statusByID.ID, statusByID.Name)
	}

	_, ambiguousErr, code := captureOutput(t, func() int { return run([]string{"status", "Duplicate name"}) })
	if code == 0 || !strings.Contains(ambiguousErr, "ambiguous") {
		t.Fatalf("ambiguous status exit code = %d stderr=%s, want ambiguity error", code, ambiguousErr)
	}

	metricsOut, metricsErr, code := captureOutput(t, func() int { return run([]string{"metrics"}) })
	if code != 0 {
		t.Fatalf("metrics exit code = %d stderr=%s", code, metricsErr)
	}
	var m state.Metrics
	if err := json.Unmarshal([]byte(metricsOut), &m); err != nil {
		t.Fatalf("metrics output is not JSON: %v: %s", err, metricsOut)
	}
	names := map[string]string{}
	for _, ws := range m.WorkflowDetails {
		names[ws.ID] = ws.Name
	}
	if names["wf-unique"] != "Release 🚀 / café" || names["wf-legacy"] != "" {
		t.Fatalf("metrics workflow names = %+v", names)
	}

	_, resumeErr, code := captureOutput(t, func() int { return run([]string{"resume", "Duplicate name"}) })
	if code == 0 || !strings.Contains(resumeErr, "ambiguous") {
		t.Fatalf("ambiguous resume exit code = %d stderr=%s, want ambiguity error", code, resumeErr)
	}
	_, applyErr, code := captureOutput(t, func() int { return run([]string{"apply", "Duplicate name"}) })
	if code == 0 || !strings.Contains(applyErr, "ambiguous") {
		t.Fatalf("ambiguous apply exit code = %d stderr=%s, want ambiguity error", code, applyErr)
	}
	if _, _, code := captureOutput(t, func() int { return run([]string{"list", "extra"}) }); code != 2 {
		t.Fatalf("list with argument exit code = %d, want 2", code)
	}
}

func TestApproveByNameResolvesUniqueWorkflow(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	store, st := seedPendingDesign(t, root, "wf-approve-by-name")
	st.Name = "Design review"
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := captureOutput(t, func() int {
		return run([]string{"approve", "Design review", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123"})
	})
	if code != 0 {
		t.Fatalf("approve by name exit code = %d stderr=%s", code, errOut)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Approvals) != 1 || loaded.Approvals[0].Decision != state.DecisionApproved {
		t.Fatalf("approval by name not recorded: %+v", loaded.Approvals)
	}
}

func TestRunRejectsInvalidNameBeforeLoadingConfig(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	for _, name := range []string{"   ", "line\nbreak", "bidi\u202eoverride"} {
		_, errOut, code := captureOutput(t, func() int {
			return run([]string{"run", "--request", "x", "--name", name, "--provider", "mock", "--mock-script", "unused"})
		})
		if code != 2 {
			t.Fatalf("run with invalid name %q exit code = %d stderr=%s, want 2", name, code, errOut)
		}
		if !strings.Contains(errOut, "workflow name") {
			t.Fatalf("run with invalid name %q stderr = %q, want workflow name error", name, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "var", "workflows")); !os.IsNotExist(err) {
		t.Fatalf("invalid run name created workflow state: %v", err)
	}
}

func TestRunRejectsInvalidApprovalPolicyBeforeLoadingConfig(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	_, errOut, code := captureOutput(t, func() int {
		return run([]string{"run", "--request", "x", "--approval-policy", "relaxed", "--provider", "mock", "--mock-script", "unused"})
	})
	if code != 2 {
		t.Fatalf("run with invalid approval policy exit code = %d stderr=%s, want 2", code, errOut)
	}
	if !strings.Contains(errOut, "approval policy") {
		t.Fatalf("run with invalid approval policy stderr = %q, want approval policy error", errOut)
	}
	if _, err := os.Stat(filepath.Join(root, "var", "workflows")); !os.IsNotExist(err) {
		t.Fatalf("invalid approval policy created workflow state: %v", err)
	}
}

func captureOutput(t *testing.T, fn func() int) (stdout, stderr string, code int) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		t.Fatal(err)
	}
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	defer func() {
		os.Stdout, os.Stderr = origOut, origErr
	}()
	code = fn()
	os.Stdout, os.Stderr = origOut, origErr
	if err := outW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errW.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(outR)
	if err != nil {
		t.Fatal(err)
	}
	errData, err := io.ReadAll(errR)
	if err != nil {
		t.Fatal(err)
	}
	outR.Close()
	errR.Close()
	return string(out), string(errData), code
}

func appendStartEvent(t *testing.T, varRoot, id, name string) {
	t.Helper()
	ev, err := state.OpenEvents(state.NewStore(varRoot, id).EventsPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ev.Close()
	detail := map[string]any{"provider": "mock", "plan_revision": 1}
	if name != "" {
		detail["name"] = name
	}
	if _, err := ev.Append(state.Event{
		Workflow: id,
		Type:     state.EventWorkflowStarted,
		Outcome:  "started",
		Origin:   state.OriginMock,
		Detail:   detail,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTimelineCommand(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	seedPendingDesign(t, root, "wf-timeline")
	appendStartEvent(t, filepath.Join(root, "var"), "wf-timeline", "")

	out, errOut, code := captureOutput(t, func() int { return run([]string{"timeline", "wf-timeline"}) })
	var entries []state.TimelineEntry
	if err := json.Unmarshal([]byte(out), &entries); code != 0 || err != nil || len(entries) != 1 {
		t.Fatalf("timeline code=%d err=%v stderr=%s out=%s", code, err, errOut, out)
	}
	out, _, code = captureOutput(t, func() int { return run([]string{"timeline", "--task", "none", "wf-timeline"}) })
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("filtered code=%d out=%s", code, out)
	}
	for _, args := range [][]string{{"timeline"}, {"timeline", "a", "b"}} {
		if _, _, code := captureOutput(t, func() int { return run(args) }); code != 2 {
			t.Fatalf("%v exit code = %d", args, code)
		}
	}
}

func TestReportCommand(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	seedPendingDesign(t, root, "wf-report")
	appendStartEvent(t, filepath.Join(root, "var"), "wf-report", "")

	out, errOut, code := captureOutput(t, func() int { return run([]string{"report", "wf-report", "--format", "json"}) })
	var rep state.Report
	if err := json.Unmarshal([]byte(out), &rep); code != 0 || err != nil || rep.Workflow.ID != "wf-report" {
		t.Fatalf("json code=%d err=%v stderr=%s out=%s", code, err, errOut, out)
	}
	out, _, code = captureOutput(t, func() int { return run([]string{"report", "wf-report"}) })
	if code != 0 || !strings.HasPrefix(out, "# Workflow report: wf-report") {
		t.Fatalf("markdown code=%d out=%s", code, out)
	}
	// An unprefixed provider key in the environment must not reach either format.
	t.Setenv("OLLAMA_API_KEY", "plainsecretvalue123")
	st, err := state.NewStore(filepath.Join(root, "var"), "wf-report").Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Request, st.Name = "use plainsecretvalue123", "n-plainsecretvalue123"
	if err := state.NewStore(filepath.Join(root, "var"), "wf-report").Save(st); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"markdown", "json"} {
		out, _, code := captureOutput(t, func() int { return run([]string{"report", "wf-report", "--format", format}) })
		if code != 0 || strings.Contains(out, "plainsecretvalue123") || !strings.Contains(out, "REDACTED") {
			t.Fatalf("%s code=%d out=%s", format, code, out)
		}
	}
	for _, args := range [][]string{{"report"}, {"report", "wf-report", "--format", "xml"}} {
		if _, _, code := captureOutput(t, func() int { return run(args) }); code != 2 {
			t.Fatalf("%v exit code = %d", args, code)
		}
	}
}

func TestReportOutcomeFailurePrintsRecovery(t *testing.T) {
	failedTask := func(key string, attempts, maxAttempts int, unrecoverable bool) state.TaskState {
		return state.TaskState{
			Spec:          state.TaskSpec{Key: key, MaxAttempts: maxAttempts},
			Status:        state.TaskFailed,
			Attempts:      attempts,
			Unrecoverable: unrecoverable,
		}
	}
	tests := []struct {
		name    string
		status  state.Status
		tasks   []state.TaskState
		want    []string
		notWant []string
	}{
		{
			name:    "recoverable with attempts left",
			tasks:   []state.TaskState{failedTask("impl", 1, 2, false)},
			want:    []string{"detent timeline wf-1", "detent status wf-1", "detent resume wf-1"},
			notWant: []string{"start a new workflow", "cannot resume"},
		},
		{
			name:    "unrecoverable with attempts left",
			tasks:   []state.TaskState{failedTask("impl-strict-store-validation", 1, 2, true)},
			want:    []string{"detent timeline wf-1", "detent status wf-1", "non-recoverable", "start a new workflow"},
			notWant: []string{"detent resume wf-1"},
		},
		{
			name:    "attempts used up",
			tasks:   []state.TaskState{failedTask("impl", 2, 2, false)},
			want:    []string{"detent timeline wf-1", "detent status wf-1", "exhausted its attempt budget (2/2)", "start a new workflow"},
			notWant: []string{"detent resume wf-1"},
		},
		{
			name: "no failed task",
			tasks: []state.TaskState{
				{Spec: state.TaskSpec{Key: "impl", MaxAttempts: 2}, Status: state.TaskDone, Attempts: 1},
			},
			want:    []string{"detent timeline wf-1", "detent status wf-1", "without a recoverable task", "start a new workflow"},
			notWant: []string{"detent resume wf-1"},
		},
		{
			name: "several failed tasks with one unrecoverable",
			tasks: []state.TaskState{
				failedTask("impl", 1, 2, false),
				failedTask("release", 1, 2, true),
			},
			want:    []string{"detent timeline wf-1", "detent status wf-1", "task release failed a non-recoverable", "start a new workflow"},
			notWant: []string{"detent resume wf-1"},
		},
		{
			name:    "completed workflow does not suggest resume",
			status:  state.StatusCompleted,
			want:    []string{"detent timeline wf-1", "detent status wf-1"},
			notWant: []string{"detent resume wf-1", "start a new workflow"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.status
			if status == "" {
				status = state.StatusFailed
			}
			st := &state.State{ID: "wf-1", Status: status, Tasks: tc.tasks}
			_, errOut, code := captureOutput(t, func() int {
				return reportOutcome(st, errors.New("boom"), "run")
			})
			if code != 1 {
				t.Fatalf("code=%d stderr=%q", code, errOut)
			}
			for _, want := range tc.want {
				if !strings.Contains(errOut, want) {
					t.Fatalf("stderr missing %q: %q", want, errOut)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(errOut, notWant) {
					t.Fatalf("stderr unexpectedly contains %q: %q", notWant, errOut)
				}
			}
		})
	}
}

func TestVersionCommand(t *testing.T) {
	old := version
	version = "v1.2.3"
	defer func() { version = old }()
	for _, arg := range []string{"version", "--version"} {
		out, _, code := captureOutput(t, func() int { return run([]string{arg}) })
		if code != 0 || !strings.HasPrefix(out, "detent v1.2.3 (go") || !strings.Contains(out, runtime.GOOS+"/"+runtime.GOARCH) {
			t.Fatalf("%s: code=%d out=%q", arg, code, out)
		}
	}
}
