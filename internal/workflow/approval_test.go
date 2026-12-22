package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func startPendingDesign(t *testing.T, repo, varRoot string, prov provider.TaskProvider, p Prompter) (*Engine, *state.State, error) {
	t.Helper()
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, p, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("expected awaiting design approval, got %v", err)
	}
	if st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalDesign {
		t.Fatalf("unexpected pending checkpoint: %+v", st.Pending)
	}
	if st.Pending.ApprovalToken == "" {
		t.Fatalf("pending approval has no operator token")
	}
	return eng, st, err
}

func pendingDecision(st *state.State, decision string) DecisionRequest {
	return DecisionRequest{
		WorkflowID:  st.ID,
		Kind:        st.Pending.ApprovalKind,
		Task:        st.Pending.Task,
		Revision:    st.Pending.Revision,
		SubjectHash: st.Pending.SubjectHash,
		Decision:    decision,
		Token:       st.Pending.ApprovalToken,
	}
}

func approvePending(t *testing.T, eng *Engine, st *state.State) *state.State {
	t.Helper()
	updated, err := eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved))
	if err != nil {
		t.Fatalf("record approval for %s: %v", st.Pending.ApprovalKind, err)
	}
	return updated
}

func resumeNoninteractive(t *testing.T, repo, varRoot string, prov provider.TaskProvider, p Prompter, id string) (*state.State, error) {
	t.Helper()
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, p, false)
	return eng.Resume(context.Background(), id)
}

func TestOperatorApprovalValidNoninteractiveFlow(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	nonTTY := &fakePrompter{interactive: false}
	eng, st, runErr := startPendingDesign(t, repo, varRoot, prov, nonTTY)
	var awe *AwaitingHumanError
	if !errors.As(runErr, &awe) {
		t.Fatalf("expected AwaitingHumanError, got %v", runErr)
	}
	for _, want := range []string{"detent approve " + st.ID, "detent reject " + st.ID, "--token " + st.Pending.ApprovalToken} {
		if !strings.Contains(awe.Error(), want) {
			t.Fatalf("awaiting message missing %q:\n%s", want, awe.Error())
		}
	}
	designToken := st.Pending.ApprovalToken
	designSubject := st.Pending.SubjectHash

	st = approvePending(t, eng, st)
	if len(st.Approvals) != 1 {
		t.Fatalf("approvals = %d, want 1", len(st.Approvals))
	}
	approval := st.Approvals[0]
	if approval.Kind != state.ApprovalDesign || approval.Task != "architecture" || approval.Revision != 1 ||
		approval.SubjectHash != designSubject || approval.Decision != state.DecisionApproved || approval.Actor != state.ActorHuman {
		t.Fatalf("unexpected approval record: %+v", approval)
	}
	if st.Pending == nil || !st.Pending.DecisionRecorded || st.Status != state.StatusAwaitingHuman {
		t.Fatalf("recording must leave the pending checkpoint awaiting resume: status=%s pending=%+v", st.Status, st.Pending)
	}
	events := readEvents(t, varRoot, st.ID)
	if eventCount(events, state.EventApproval) != 2 {
		t.Fatalf("approval events after one decision = %d, want 2 (requested+approved)", eventCount(events, state.EventApproval))
	}
	for _, e := range events {
		if e.Type != state.EventApproval || e.Outcome != state.DecisionApproved {
			continue
		}
		if e.Detail["channel"] != "operator_command" {
			t.Fatalf("approval event channel = %v, want operator_command", e.Detail["channel"])
		}
		if strings.Contains(fmt.Sprint(e.Detail), designToken) {
			t.Fatalf("approval event leaked the approval token")
		}
	}
	for _, call := range prov.Calls() {
		if strings.Contains(call.Prompt, designToken) {
			t.Fatalf("provider prompt for %s leaked the approval token", call.TaskKey)
		}
	}

	// Noninteractive resume consumes the recorded decision and stops at the next checkpoint.
	st, err := resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("resume after design approval: %v", err)
	}
	if st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalPlan {
		t.Fatalf("expected plan pending after design approval, got %+v", st.Pending)
	}
	if st.Pending.ApprovalToken == "" || st.Pending.ApprovalToken == designToken {
		t.Fatalf("plan checkpoint must have a fresh approval token")
	}
	if got := len(prov.CallsFor("architecture")); got != 1 {
		t.Fatalf("architecture provider calls = %d, want 1", got)
	}
	if got := len(prov.CallsFor("planning")); got != 1 {
		t.Fatalf("planning provider calls = %d, want 1", got)
	}
	if len(nonTTY.approveCalls) != 0 {
		t.Fatalf("noninteractive prompter was asked to approve %d times", len(nonTTY.approveCalls))
	}
	for _, call := range prov.Calls() {
		if strings.Contains(call.Prompt, st.Pending.ApprovalToken) {
			t.Fatalf("provider prompt for %s leaked the plan approval token", call.TaskKey)
		}
	}

	eng2 := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st = approvePending(t, eng2, st)
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("resume after plan approval: %v", err)
	}
	if st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("expected release pending after plan approval, got %+v", st.Pending)
	}

	eng3 := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st = approvePending(t, eng3, st)
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if err != nil {
		t.Fatalf("resume after release approval: %v", err)
	}
	if st.Status != state.StatusCompleted || st.Pending != nil {
		t.Fatalf("expected completed workflow, got status=%s pending=%+v", st.Status, st.Pending)
	}
	if len(st.Approvals) != 3 {
		t.Fatalf("approvals = %d, want 3", len(st.Approvals))
	}
	for i, kind := range []string{state.ApprovalDesign, state.ApprovalPlan, state.ApprovalRelease} {
		if st.Approvals[i].Kind != kind || st.Approvals[i].Decision != state.DecisionApproved || st.Approvals[i].Actor != state.ActorHuman {
			t.Fatalf("approval[%d] = %+v", i, st.Approvals[i])
		}
	}
	events = readEvents(t, varRoot, st.ID)
	if eventCount(events, state.EventApproval) != 6 {
		t.Fatalf("approval events = %d, want 6 (3 requests + 3 decisions)", eventCount(events, state.EventApproval))
	}
	if len(nonTTY.approveCalls) != 0 {
		t.Fatalf("noninteractive prompter was asked to approve %d times", len(nonTTY.approveCalls))
	}
}

func TestOperatorRejectionRetriesWithFeedback(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	nonTTY := &fakePrompter{interactive: false}
	eng, st, _ := startPendingDesign(t, repo, varRoot, prov, nonTTY)
	firstToken := st.Pending.ApprovalToken
	reject := pendingDecision(st, state.DecisionRejected)
	reject.Feedback = "needs more design detail"
	st, err := eng.RecordDecision(context.Background(), reject)
	if err != nil {
		t.Fatalf("record rejection: %v", err)
	}
	if len(st.Approvals) != 1 || st.Approvals[0].Decision != state.DecisionRejected || st.Approvals[0].Feedback != "needs more design detail" {
		t.Fatalf("unexpected rejection record: %+v", st.Approvals)
	}
	if st.Pending == nil || !st.Pending.DecisionRecorded {
		t.Fatalf("rejection must remain pending until resume: %+v", st.Pending)
	}
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalDesign {
		t.Fatalf("expected design checkpoint after rejection retry, got err=%v pending=%+v", err, st.Pending)
	}
	if st.Pending.DecisionRecorded || st.Pending.ApprovalToken == firstToken {
		t.Fatalf("retry checkpoint must require a new decision: %+v", st.Pending)
	}
	archCalls := prov.CallsFor("architecture")
	if len(archCalls) != 2 {
		t.Fatalf("architecture calls = %d, want 2", len(archCalls))
	}
	if !strings.Contains(archCalls[1].Prompt, "needs more design detail") {
		t.Fatalf("rejection feedback missing from rerun prompt")
	}
	if got := len(prov.CallsFor("planning")); got != 0 {
		t.Fatalf("planning ran before the new design approval")
	}
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st = approvePending(t, eng, st)
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending.ApprovalKind != state.ApprovalPlan {
		t.Fatalf("expected plan checkpoint after approving retried design, got err=%v pending=%+v", err, st.Pending)
	}
}

func TestOperatorApprovalDuplicateRejected(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	nonTTY := &fakePrompter{interactive: false}
	eng, st, _ := startPendingDesign(t, repo, varRoot, prov, nonTTY)
	req := pendingDecision(st, state.DecisionApproved)
	st = approvePending(t, eng, st)
	eventsBefore := eventCount(readEvents(t, varRoot, st.ID), state.EventApproval)

	if _, err := eng.RecordDecision(context.Background(), req); !errors.Is(err, ErrApprovalDuplicate) {
		t.Fatalf("duplicate approval error = %v, want ErrApprovalDuplicate", err)
	}
	rejectReq := req
	rejectReq.Decision = state.DecisionRejected
	rejectReq.Feedback = "changed mind"
	if _, err := eng.RecordDecision(context.Background(), rejectReq); !errors.Is(err, ErrApprovalDuplicate) {
		t.Fatalf("duplicate rejection error = %v, want ErrApprovalDuplicate", err)
	}
	loaded, err := state.NewStore(varRoot, st.ID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Approvals) != 1 || loaded.Approvals[0].Decision != state.DecisionApproved {
		t.Fatalf("duplicate decision changed approvals: %+v", loaded.Approvals)
	}
	if got := eventCount(readEvents(t, varRoot, st.ID), state.EventApproval); got != eventsBefore {
		t.Fatalf("duplicate decision changed approval events: %d -> %d", eventsBefore, got)
	}
	if loaded.Pending == nil || !loaded.Pending.DecisionRecorded {
		t.Fatalf("duplicate decision changed pending state: %+v", loaded.Pending)
	}
}

func TestOperatorApprovalMismatchAndUnauthorized(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	nonTTY := &fakePrompter{interactive: false}
	eng, st, _ := startPendingDesign(t, repo, varRoot, prov, nonTTY)
	base := pendingDecision(st, state.DecisionApproved)
	store := state.NewStore(varRoot, st.ID)

	assertUnchanged := func(label string, err error, want error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error", label)
		}
		if want != nil && !errors.Is(err, want) {
			t.Fatalf("%s: error = %v, want %v", label, err, want)
		}
		loaded, lerr := store.Load()
		if lerr != nil {
			t.Fatal(lerr)
		}
		if len(loaded.Approvals) != 0 {
			t.Fatalf("%s: unauthorized/mismatched decision was recorded: %+v", label, loaded.Approvals)
		}
		if loaded.Pending == nil || loaded.Pending.DecisionRecorded {
			t.Fatalf("%s: pending state changed: %+v", label, loaded.Pending)
		}
		if got := eventCount(readEvents(t, varRoot, st.ID), state.EventApproval); got != 1 {
			t.Fatalf("%s: approval events = %d, want 1 request only", label, got)
		}
	}

	missingToken := base
	missingToken.Token = ""
	assertUnchanged("missing token", errFromDecision(eng, missingToken), ErrApprovalUnauthorized)

	wrongToken := base
	wrongToken.Token = "not-the-operator-token"
	assertUnchanged("wrong token", errFromDecision(eng, wrongToken), ErrApprovalUnauthorized)

	wrongKind := base
	wrongKind.Kind = state.ApprovalPlan
	assertUnchanged("wrong kind", errFromDecision(eng, wrongKind), ErrApprovalMismatch)

	wrongRevision := base
	wrongRevision.Revision = st.Pending.Revision + 1
	assertUnchanged("wrong revision", errFromDecision(eng, wrongRevision), ErrApprovalMismatch)

	wrongSubject := base
	wrongSubject.SubjectHash = "not-the-pending-subject"
	assertUnchanged("wrong subject", errFromDecision(eng, wrongSubject), ErrApprovalMismatch)

	wrongTask := base
	wrongTask.Task = "planning"
	assertUnchanged("wrong task", errFromDecision(eng, wrongTask), ErrApprovalMismatch)

	noFeedback := base
	noFeedback.Decision = state.DecisionRejected
	noFeedback.Feedback = ""
	assertUnchanged("reject without feedback", errFromDecision(eng, noFeedback), nil)

	missingWorkflow := base
	missingWorkflow.WorkflowID = st.ID + "-missing"
	if _, err := eng.RecordDecision(context.Background(), missingWorkflow); err == nil {
		t.Fatalf("missing workflow accepted")
	}

	// A token from one workflow cannot approve another pending checkpoint.
	engB := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	stB, err := engB.Run(context.Background(), mockRunOptions(varRoot))
	if !errors.Is(err, ErrAwaitingHuman) || stB.Pending == nil || stB.Pending.ApprovalToken == st.Pending.ApprovalToken {
		t.Fatalf("second workflow pending setup failed: err=%v pending=%+v", err, stB.Pending)
	}
	cross := pendingDecision(stB, state.DecisionApproved)
	cross.Token = st.Pending.ApprovalToken
	if _, err := engB.RecordDecision(context.Background(), cross); !errors.Is(err, ErrApprovalUnauthorized) {
		t.Fatalf("cross-workflow token error = %v, want ErrApprovalUnauthorized", err)
	}
	loadedB, err := state.NewStore(varRoot, stB.ID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loadedB.Approvals) != 0 || loadedB.Pending == nil || loadedB.Pending.DecisionRecorded {
		t.Fatalf("cross-workflow approval changed state: approvals=%d pending=%+v", len(loadedB.Approvals), loadedB.Pending)
	}

	// The original valid decision still succeeds after rejected attempts.
	approvePending(t, eng, st)
}

func errFromDecision(eng *Engine, req DecisionRequest) error {
	_, err := eng.RecordDecision(context.Background(), req)
	return err
}

func TestOperatorApprovalStaleRejected(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	nonTTY := &fakePrompter{interactive: false}
	eng, st, _ := startPendingDesign(t, repo, varRoot, prov, nonTTY)
	st = approvePending(t, eng, st)
	st, err := resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending.ApprovalKind != state.ApprovalPlan {
		t.Fatalf("expected plan pending, got err=%v pending=%+v", err, st.Pending)
	}
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st = approvePending(t, eng, st)
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("expected release pending, got err=%v pending=%+v", err, st.Pending)
	}
	oldHash := st.Pending.SubjectHash
	oldToken := st.Pending.ApprovalToken
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st = approvePending(t, eng, st)

	// Change the reviewed cumulative diff after the approval was recorded.
	ws, err := workspace.Open(repo, varRoot, st.ID, st.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	commitWorkspaceChange(t, ws, "unreviewed change\n")
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("stale recorded approval must not complete the workflow: %v", err)
	}
	if st.Status != state.StatusAwaitingHuman || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("expected a fresh release checkpoint after stale approval, got status=%s pending=%+v", st.Status, st.Pending)
	}
	if st.Pending.SubjectHash == oldHash || st.Pending.ApprovalToken == oldToken || st.Pending.DecisionRecorded {
		t.Fatalf("fresh release checkpoint did not refresh subject/token/decision state: %+v", st.Pending)
	}
	if got := len(prov.CallsFor("release")); got != 2 {
		t.Fatalf("release provider calls = %d, want 2 after stale approval rerun", got)
	}
	if len(st.Approvals) != 3 {
		t.Fatalf("stale approval should remain in history only: %d approvals", len(st.Approvals))
	}

	// A stale pending subject is rejected by the decision command without recording it.
	commitWorkspaceChange(t, ws, "second unreviewed change\n")
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	req := pendingDecision(st, state.DecisionApproved)
	if _, err := eng.RecordDecision(context.Background(), req); !errors.Is(err, ErrApprovalStale) {
		t.Fatalf("stale approval error = %v, want ErrApprovalStale", err)
	}
	loaded, err := state.NewStore(varRoot, st.ID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Approvals) != 3 {
		t.Fatalf("stale approval was recorded: approvals=%d", len(loaded.Approvals))
	}
	if loaded.Pending == nil || loaded.Pending.DecisionRecorded || loaded.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("stale approval changed pending state: %+v", loaded.Pending)
	}
}

func commitWorkspaceChange(t *testing.T, ws *workspace.Workspace, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws.Dir, "README.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Checkpoint("unreviewed change"); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorTaskApprovalBindsStagedDiff(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	plan[0].HighImpact = true
	prov := &scriptedProvider{fn: standardHandler(plan)}
	nonTTY := &fakePrompter{interactive: false}
	eng, st, _ := startPendingDesign(t, repo, varRoot, prov, nonTTY)
	st = approvePending(t, eng, st)
	st, err := resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending.ApprovalKind != state.ApprovalPlan {
		t.Fatalf("expected plan pending, got err=%v pending=%+v", err, st.Pending)
	}
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st = approvePending(t, eng, st)
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalTask || st.Pending.Task != "impl" {
		t.Fatalf("expected high-impact task pending, got err=%v pending=%+v", err, st.Pending)
	}
	if st.Pending.SubjectHash == "" || st.Pending.ApprovalToken == "" {
		t.Fatalf("task approval pending missing binding fields: %+v", st.Pending)
	}
	badTask := pendingDecision(st, state.DecisionApproved)
	badTask.Task = "docs"
	if _, err := eng.RecordDecision(context.Background(), badTask); !errors.Is(err, ErrApprovalMismatch) {
		t.Fatalf("wrong task error = %v, want ErrApprovalMismatch", err)
	}
	subject := st.Pending.SubjectHash
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st = approvePending(t, eng, st)
	st, err = resumeNoninteractive(t, repo, varRoot, prov, nonTTY, st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("expected release pending after task approval, got err=%v pending=%+v", err, st.Pending)
	}
	if task := st.Task("impl"); task == nil || task.Status != state.TaskDone {
		t.Fatalf("approved task not completed: %+v", task)
	}
	found := false
	for _, a := range st.Approvals {
		if a.Kind == state.ApprovalTask && a.Task == "impl" {
			if a.Decision != state.DecisionApproved || a.SubjectHash != subject {
				t.Fatalf("task approval mismatch: %+v", a)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("missing task approval record")
	}
}
