package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func newReviewerEngine(t *testing.T, repo, varRoot string, prov provider.TaskProvider, fv *fakeVerifier, p Prompter, fallback bool, reviewerProvider, reviewerModel string) *Engine {
	t.Helper()
	eng := newTestEngine(t, repo, varRoot, prov, fv, p, fallback)
	eng.Config.ReviewerProvider = reviewerProvider
	eng.Config.ReviewerModel = reviewerModel
	return eng
}

func standardWithDuration(plan []state.TaskSpec, durationMS int64) func(context.Context, provider.Request) (provider.Response, error) {
	std := standardHandler(plan)
	return func(ctx context.Context, req provider.Request) (provider.Response, error) {
		resp, err := std(ctx, req)
		if err == nil {
			resp.Duration = durationMS
		}
		return resp, err
	}
}

func reviewEvent(t *testing.T, evs []state.Event, typ, task string, match func(state.Event) bool) state.Event {
	t.Helper()
	for _, e := range evs {
		if e.Type == typ && e.Task == task && (match == nil || match(e)) {
			return e
		}
	}
	t.Fatalf("event %s for task %s not found", typ, task)
	return state.Event{}
}

func TestReviewUsesConfiguredReviewerBindingAndTelemetry(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardWithDuration(plan, 1234)}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "inkling-2-small:cloud")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	if !st.ReviewerConfigured || st.ReviewerProvider != provider.ProviderOllama || st.ReviewerModel != "inkling-2-small:cloud" {
		t.Fatalf("reviewer binding not persisted: %+v", st)
	}
	reviewTask := st.Task("review")
	if reviewTask == nil || reviewTask.Status != state.TaskDone || reviewTask.ResultStatus != "APPROVED" {
		t.Fatalf("review task = %+v", reviewTask)
	}
	if reviewTask.ReviewIndependent == nil || !*reviewTask.ReviewIndependent {
		t.Fatalf("review task independence label = %v, want true", reviewTask.ReviewIndependent)
	}
	if reviewTask.Provider != "mock" || reviewTask.Model != "mock-model" || reviewTask.Origin != state.OriginMock {
		t.Fatalf("review task attribution = %+v", reviewTask)
	}

	reviewReqs := prov.CallsFor("review")
	if len(reviewReqs) != 1 {
		t.Fatalf("review calls = %d, want 1", len(reviewReqs))
	}
	if reviewReqs[0].Profile != provider.ProfileReviewer || reviewReqs[0].Mutating {
		t.Fatalf("review request = profile %q mutating %t, want reviewer read-only", reviewReqs[0].Profile, reviewReqs[0].Mutating)
	}
	for _, call := range prov.Calls() {
		if call.Skill == "review" {
			continue
		}
		if call.Profile != provider.ProfilePrimary {
			t.Fatalf("non-review task %s used profile %q, want primary", call.TaskKey, call.Profile)
		}
	}

	evs := readEvents(t, varRoot, st.ID)
	started := reviewEvent(t, evs, state.EventTaskStarted, "review", nil)
	if started.Detail["profile"] != provider.ProfileReviewer || started.Detail["skill"] != "review" {
		t.Fatalf("review task_started detail = %+v", started.Detail)
	}
	if started.Detail["provider"] != "mock" || started.Detail["model"] != "mock" {
		t.Fatalf("review task_started attribution = %+v", started.Detail)
	}
	if started.Detail["review_independent"] != true {
		t.Fatalf("review task_started independence = %+v", started.Detail)
	}
	completed := reviewEvent(t, evs, state.EventTaskCompleted, "review", nil)
	if completed.Outcome != "APPROVED" || completed.Detail["review_independent"] != true {
		t.Fatalf("review task_completed = %+v", completed)
	}
	if completed.Detail["provider"] != "mock" || completed.Detail["model"] != "mock-model" {
		t.Fatalf("review task_completed attribution = %+v", completed.Detail)
	}
	if completed.Detail["duration_ms"] != float64(1234) {
		t.Fatalf("review task_completed duration_ms = %v, want 1234", completed.Detail["duration_ms"])
	}

	m := state.ComputeMetrics(evs)
	if m.ReviewerAttempts != 1 || m.ReviewerAttemptsByOrigin[state.OriginMock] != 1 ||
		m.ReviewerAttemptsByProvider["mock"] != 1 || m.ReviewerAttemptsByModel["mock"] != 1 {
		t.Fatalf("reviewer attempt metrics = %+v", m)
	}
	if m.ReviewerOutcomes["APPROVED"] != 1 || m.ReviewerDurationMS != 1234 {
		t.Fatalf("reviewer outcome metrics = outcomes %v duration %d", m.ReviewerOutcomes, m.ReviewerDurationMS)
	}
}

func TestReviewWithoutReviewerSettingsKeepsPrimaryRouting(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.ReviewerConfigured || st.ReviewerProvider != "" || st.ReviewerModel != "" {
		t.Fatalf("reviewer should remain unset: %+v", st)
	}
	reviewReqs := prov.CallsFor("review")
	if len(reviewReqs) != 1 || reviewReqs[0].Profile != provider.ProfilePrimary {
		t.Fatalf("unset reviewer review request = %+v, want primary routing", reviewReqs)
	}
	reviewTask := st.Task("review")
	if reviewTask == nil || reviewTask.ReviewIndependent == nil || *reviewTask.ReviewIndependent {
		t.Fatalf("review should be labeled not independent: %+v", reviewTask)
	}
	evs := readEvents(t, varRoot, st.ID)
	started := reviewEvent(t, evs, state.EventTaskStarted, "review", nil)
	if started.Detail["profile"] != provider.ProfilePrimary || started.Detail["review_independent"] != false {
		t.Fatalf("review task_started = %+v", started.Detail)
	}
	completed := reviewEvent(t, evs, state.EventTaskCompleted, "review", nil)
	if completed.Detail["review_independent"] != false {
		t.Fatalf("review task_completed = %+v", completed.Detail)
	}
	m := state.ComputeMetrics(evs)
	if m.ReviewerAttempts != 1 || m.ReviewerOutcomes["APPROVED"] != 1 {
		t.Fatalf("review metrics = %+v", m)
	}
}

func TestReviewerSameAsImplementationIsLabeledNotIndependent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		reviewerProvider string
		reviewerModel    string
	}{
		{"same as primary", provider.ProviderClaude, "sonnet"},
		{"same as enabled fallback", provider.ProviderOllama, "deepseek-test"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := setupRepo(t)
			varRoot := t.TempDir()
			plan := standardPlan(2, 2)
			prov := &scriptedProvider{fn: standardHandler(plan)}
			eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, tc.reviewerProvider, tc.reviewerModel)
			st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			reviewReqs := prov.CallsFor("review")
			if len(reviewReqs) != 1 || reviewReqs[0].Profile != provider.ProfileReviewer {
				t.Fatalf("configured reviewer profile request = %+v", reviewReqs)
			}
			reviewTask := st.Task("review")
			if reviewTask == nil || reviewTask.ReviewIndependent == nil || *reviewTask.ReviewIndependent {
				t.Fatalf("review should be labeled not independent: %+v", reviewTask)
			}
			completed := reviewEvent(t, readEvents(t, varRoot, st.ID), state.EventTaskCompleted, "review", nil)
			if completed.Detail["review_independent"] != false {
				t.Fatalf("review task_completed = %+v", completed.Detail)
			}
		})
	}
}

func TestReviewerFailureModesFailClosedWithoutFallback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		kind string
	}{
		{"unavailable", provider.ErrUnavailable},
		{"timeout", provider.ErrTimeout},
		{"invalid output", provider.ErrInvalidOutput},
		{"provider error", provider.ErrProvider},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := setupRepo(t)
			varRoot := t.TempDir()
			plan := standardPlan(2, 2)
			std := standardHandler(plan)
			prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
				if req.Skill == "review" {
					return provider.Response{Duration: 750}, &provider.Error{Kind: tc.kind, Message: "reviewer failure"}
				}
				return std(ctx, req)
			}}
			eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, true, provider.ProviderOllama, "inkling-2-small:cloud")
			st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
			if err == nil {
				t.Fatalf("expected review failure to fail the workflow")
			}
			var wfErr *WorkflowFailedError
			if !errors.As(err, &wfErr) {
				t.Fatalf("expected WorkflowFailedError, got %v", err)
			}
			if st == nil || st.Status != state.StatusFailed {
				t.Fatalf("workflow status = %+v", st)
			}
			reviewReqs := prov.CallsFor("review")
			if len(reviewReqs) != 2 {
				t.Fatalf("review calls = %d, want 2 within the unchanged attempt budget", len(reviewReqs))
			}
			for _, req := range reviewReqs {
				if req.Profile != provider.ProfileReviewer || req.Mutating {
					t.Fatalf("review request profile=%q mutating=%t, want reviewer read-only", req.Profile, req.Mutating)
				}
			}
			for _, call := range prov.Calls() {
				if call.Profile == provider.ProfileFallback {
					t.Fatalf("review failure fell back to implementation fallback: %+v", call)
				}
			}
			evs := readEvents(t, varRoot, st.ID)
			if hasEvent(evs, state.EventFallback, "") {
				t.Fatalf("review failure scheduled fallback event")
			}
			failed := reviewEvent(t, evs, state.EventTaskFailed, "review", func(e state.Event) bool { return e.Outcome == tc.kind })
			if failed.Detail["review_independent"] != true || failed.Detail["duration_ms"] != float64(750) {
				t.Fatalf("review task_failed detail = %+v", failed.Detail)
			}
			reviewTask := st.Task("review")
			if reviewTask == nil || reviewTask.Status != state.TaskFailed || reviewTask.Attempts != 2 {
				t.Fatalf("review task state = %+v", reviewTask)
			}
			if reviewTask.ReviewIndependent == nil || !*reviewTask.ReviewIndependent {
				t.Fatalf("review independence not persisted on failure: %+v", reviewTask)
			}
			m := state.ComputeMetrics(evs)
			if m.ReviewerAttempts != 2 || m.ReviewerOutcomes[tc.kind] != 1 || m.ReviewerDurationMS != 1500 {
				t.Fatalf("review failure metrics = %+v", m)
			}
		})
	}
}

func TestInvalidReviewerConfigurationFailsBeforeDispatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		reviewerProvider string
		reviewerModel    string
		want             string
	}{
		{"missing model", provider.ProviderOllama, "", "reviewer model must be set"},
		{"missing provider", "", "inkling-2-small:cloud", "reviewer provider must be set"},
		{"invalid provider", "bogus", "m", "reviewer"},
		{"invalid model", provider.ProviderOllama, "bad model", "model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := setupRepo(t)
			varRoot := t.TempDir()
			plan := standardPlan(2, 2)
			prov := &scriptedProvider{fn: standardHandler(plan)}
			eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, tc.reviewerProvider, tc.reviewerModel)
			st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
			if err == nil || st != nil {
				t.Fatalf("expected configuration error, got state=%v err=%v", st, err)
			}
			if got := err.Error(); !strings.Contains(got, tc.want) {
				t.Fatalf("error %q does not mention %q", got, tc.want)
			}
			if len(prov.Calls()) != 0 {
				t.Fatalf("provider dispatched despite invalid reviewer config: %d calls", len(prov.Calls()))
			}
		})
	}
}

func TestReviewLegacyScheduledFallbackFailsClosed(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	eng := newReviewerEngine(t, repo, varRoot, &scriptedProvider{}, &fakeVerifier{}, nil, false, provider.ProviderOllama, "inkling-2-small:cloud")
	st := state.NewState("wf-review-fallback", "Build it.", provider.ProviderMock, state.OriginMock, time.Now().UTC())
	st.Status = state.StatusRunning
	st.Baseline = "baseline"
	st.PlanRevision = 1
	st.ReviewerProvider = provider.ProviderOllama
	st.ReviewerModel = "inkling-2-small:cloud"
	st.ReviewerConfigured = true
	st.Tasks = []state.TaskState{{
		Spec:   state.TaskSpec{Key: "review", Title: "Review", Skill: "review", Objective: "do it", MaxAttempts: 2},
		Status: state.TaskPending, Attempts: 2, FallbackUsed: true, Revision: 1,
	}}
	store := state.NewStore(varRoot, st.ID)
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	ev, err := state.OpenEvents(store.EventsPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ev.Close()
	s := &session{e: eng, store: store, st: st, ev: ev, now: func() time.Time { return time.Now().UTC() }}
	if _, err := s.prepareBatch([]*state.TaskState{&st.Tasks[0]}); err == nil || !strings.Contains(err.Error(), "review task cannot use fallback") {
		t.Fatalf("expected review fallback rejection, got %v", err)
	}
	if st.Tasks[0].Status != state.TaskFailed {
		t.Fatalf("task status = %s, want failed", st.Tasks[0].Status)
	}
}

func TestReviewerFollowUpAfterReplanKeepsBinding(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var reviewCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.Skill == "review" {
			n := atomic.AddInt32(&reviewCalls, 1)
			if n == 1 {
				res := skill.Result{
					Status:        "CHANGES_REQUIRED",
					Summary:       "changes required",
					Artifacts:     []skill.ArtifactContent{},
					Findings:      []string{"BLOCKING: fix the issue"},
					OpenQuestions: []string{},
					Tasks:         []state.TaskSpec{},
				}
				return respWith(res, req.Profile), nil
			}
		}
		return std(ctx, req)
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "inkling-2-small:cloud")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted || st.PlanRevision != 2 {
		t.Fatalf("state = status %s revision %d, want completed revision 2", st.Status, st.PlanRevision)
	}
	reviewReqs := prov.CallsFor("review")
	if len(reviewReqs) != 2 {
		t.Fatalf("review calls = %d, want 2 (initial and follow-up)", len(reviewReqs))
	}
	for i, req := range reviewReqs {
		if req.Profile != provider.ProfileReviewer || req.Mutating {
			t.Fatalf("review call %d profile=%q mutating=%t, want reviewer read-only", i, req.Profile, req.Mutating)
		}
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventReplan, "scheduled") {
		t.Fatalf("missing replan event")
	}
	var followUpStarted bool
	for _, e := range evs {
		if e.Type == state.EventTaskStarted && e.Task == "review" && e.Detail["plan_revision"] == float64(2) {
			if e.Detail["profile"] != provider.ProfileReviewer || e.Detail["review_independent"] != true {
				t.Fatalf("follow-up review task_started = %+v", e.Detail)
			}
			followUpStarted = true
		}
		if e.Type == state.EventTaskCompleted && e.Task == "review" && e.Detail["review_independent"] != true {
			t.Fatalf("review completion lost independence label: %+v", e.Detail)
		}
	}
	if !followUpStarted {
		t.Fatalf("follow-up review did not start in plan revision 2")
	}
	if reviewTask := st.Task("review"); reviewTask == nil || reviewTask.ReviewIndependent == nil || !*reviewTask.ReviewIndependent {
		t.Fatalf("final review task independence = %+v", reviewTask)
	}
}

func TestReviewerControlledFaultAndMockLabels(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "inkling-2-small:cloud")
	faults := []state.FaultSpec{{Skill: "review", Attempt: 1, Fault: "changes_required"}}
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot, faults...))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	evs := readEvents(t, varRoot, st.ID)
	var controlled, mockReview bool
	for _, e := range evs {
		if e.Type != state.EventTaskStarted || e.Task != "review" {
			continue
		}
		switch e.Origin {
		case state.OriginControlledFault:
			controlled = true
			if e.Detail["provider"] != "controlled_fault" || e.Detail["model"] != "controlled_fault" || e.Detail["review_independent"] != true {
				t.Fatalf("controlled fault review label = %+v", e.Detail)
			}
		case state.OriginMock:
			mockReview = true
			if e.Detail["provider"] != "mock" || e.Detail["model"] != "mock" || e.Detail["review_independent"] != true || e.Detail["profile"] != provider.ProfileReviewer {
				t.Fatalf("mock review label = %+v", e.Detail)
			}
		}
	}
	if !controlled || !mockReview {
		t.Fatalf("review origins controlled=%t mock=%t, want both", controlled, mockReview)
	}
	m := state.ComputeMetrics(evs)
	if m.ReviewerAttemptsByOrigin[state.OriginControlledFault] != 1 || m.ReviewerAttemptsByOrigin[state.OriginMock] < 1 {
		t.Fatalf("reviewer origin metrics = %v", m.ReviewerAttemptsByOrigin)
	}
	if m.ReviewerAttemptsByProvider["controlled_fault"] != 1 || m.ReviewerAttemptsByProvider["mock"] < 1 {
		t.Fatalf("reviewer provider metrics = %v", m.ReviewerAttemptsByProvider)
	}
	if m.ReviewerOutcomes["CHANGES_REQUIRED"] != 1 || m.ReviewerOutcomes["APPROVED"] != 1 {
		t.Fatalf("reviewer outcome metrics = %v", m.ReviewerOutcomes)
	}
}

func TestReviewerReadOnlyIntegrityEnforced(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.Skill == "review" {
			if err := os.WriteFile(filepath.Join(req.WorkspaceDir, "README.md"), []byte("reviewer modified implementation files\n"), 0o644); err != nil {
				return provider.Response{}, err
			}
		}
		return std(ctx, req)
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "inkling-2-small:cloud")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatalf("expected read-only integrity failure")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) {
		t.Fatalf("expected WorkflowFailedError, got %v", err)
	}
	if st == nil || st.Status != state.StatusFailed {
		t.Fatalf("workflow status = %+v", st)
	}
	reviewReqs := prov.CallsFor("review")
	if len(reviewReqs) != 1 || reviewReqs[0].Profile != provider.ProfileReviewer || reviewReqs[0].Mutating {
		t.Fatalf("review request = %+v, want read-only reviewer", reviewReqs)
	}
	if len(prov.CallsFor("release")) != 0 {
		t.Fatalf("release ran after read-only integrity violation")
	}
	reviewTask := st.Task("review")
	if reviewTask == nil || reviewTask.Status != state.TaskFailed || !reviewTask.Unrecoverable {
		t.Fatalf("review task state = %+v", reviewTask)
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventPolicy, "violation") {
		t.Fatalf("missing policy violation event")
	}
}

func TestResumeRejectsInvalidPersistedReviewerBinding(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		configured bool
		provider   string
		model      string
		want       string
	}{
		{"incomplete binding", true, "", "", "incomplete saved reviewer binding"},
		{"inconsistent unconfigured binding", false, provider.ProviderOllama, "inkling-2-small:cloud", "inconsistent saved reviewer binding"},
		{"invalid provider", true, "bogus", "m", "reviewer"},
		{"invalid model", true, provider.ProviderOllama, "bad model", "model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := setupRepo(t)
			varRoot := t.TempDir()
			eng := newTestEngine(t, repo, varRoot, &scriptedProvider{}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
			st := state.NewState("wf-bad-reviewer", "Build it.", provider.ProviderMock, state.OriginMock, time.Now().UTC())
			st.Status = state.StatusStopped
			st.ReviewerConfigured = tc.configured
			st.ReviewerProvider = tc.provider
			st.ReviewerModel = tc.model
			if err := state.NewStore(varRoot, st.ID).Save(st); err != nil {
				t.Fatal(err)
			}
			if _, err := eng.Resume(context.Background(), st.ID); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Resume error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHighImpactReviewApprovalKeepsReviewerTelemetry(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	for i := range plan {
		if plan[i].Skill == "review" {
			plan[i].HighImpact = true
		}
	}
	prov := &scriptedProvider{fn: standardWithDuration(plan, 777)}
	var rejections int32
	prompter := &fakePrompter{interactive: true, approveFn: func(pr ApprovalPrompt) (string, string, error) {
		if pr.Kind == state.ApprovalTask && pr.Task == "review" && atomic.AddInt32(&rejections, 1) == 1 {
			return state.DecisionRejected, "review rejection test", nil
		}
		return state.DecisionApproved, "", nil
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false, provider.ProviderOllama, "inkling-2-small:cloud")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	reviewReqs := prov.CallsFor("review")
	if len(reviewReqs) != 2 {
		t.Fatalf("review calls = %d, want 2 after rejection retry", len(reviewReqs))
	}
	for i, req := range reviewReqs {
		if req.Profile != provider.ProfileReviewer || req.Mutating {
			t.Fatalf("review call %d profile=%q mutating=%t, want reviewer read-only", i, req.Profile, req.Mutating)
		}
	}
	reviewTask := st.Task("review")
	if reviewTask == nil || reviewTask.Status != state.TaskDone || reviewTask.DurationMS != 777 || reviewTask.Provider != "mock" || reviewTask.Model != "mock-model" {
		t.Fatalf("review task state = %+v", reviewTask)
	}
	evs := readEvents(t, varRoot, st.ID)
	var sawRetry, sawCompleted bool
	for _, e := range evs {
		if e.Task != "review" {
			continue
		}
		switch e.Type {
		case state.EventRetry:
			sawRetry = true
			if e.Detail["provider"] != "mock" || e.Detail["model"] != "mock-model" || e.Detail["duration_ms"] != float64(777) || e.Detail["review_independent"] != true {
				t.Fatalf("review rejection retry detail = %+v", e.Detail)
			}
		case state.EventTaskCompleted:
			if e.Outcome != "APPROVED" {
				continue
			}
			sawCompleted = true
			if e.Detail["provider"] != "mock" || e.Detail["model"] != "mock-model" || e.Detail["duration_ms"] != float64(777) || e.Detail["review_independent"] != true {
				t.Fatalf("high-impact review completion detail = %+v", e.Detail)
			}
		}
	}
	if !sawRetry || !sawCompleted {
		t.Fatalf("missing review retry=%t completion=%t events", sawRetry, sawCompleted)
	}
}

func TestHighImpactReviewTerminalRejectionKeepsReviewerTelemetry(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	for i := range plan {
		if plan[i].Skill == "review" {
			plan[i].HighImpact = true
			plan[i].MaxAttempts = 1
		}
	}
	prov := &scriptedProvider{fn: standardWithDuration(plan, 432)}
	prompter := &fakePrompter{interactive: true, approveFn: func(pr ApprovalPrompt) (string, string, error) {
		if pr.Kind == state.ApprovalTask && pr.Task == "review" {
			return state.DecisionRejected, "review rejected terminally", nil
		}
		return state.DecisionApproved, "", nil
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false, provider.ProviderOllama, "inkling-2-small:cloud")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatalf("expected terminal review rejection to fail the workflow")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) {
		t.Fatalf("expected WorkflowFailedError, got %v", err)
	}
	if st == nil || st.Status != state.StatusFailed {
		t.Fatalf("workflow status = %+v", st)
	}
	if calls := prov.CallsFor("review"); len(calls) != 1 {
		t.Fatalf("review calls = %d, want 1", len(calls))
	}
	reviewTask := st.Task("review")
	if reviewTask == nil || reviewTask.Status != state.TaskFailed || reviewTask.Attempts != 1 {
		t.Fatalf("review task state = %+v", reviewTask)
	}
	evs := readEvents(t, varRoot, st.ID)
	failed := reviewEvent(t, evs, state.EventTaskFailed, "review", func(e state.Event) bool { return e.Outcome == "approval_rejected" })
	if failed.Detail["provider"] != "mock" || failed.Detail["model"] != "mock-model" ||
		failed.Detail["duration_ms"] != float64(432) || failed.Detail["review_independent"] != true {
		t.Fatalf("terminal rejection detail = %+v", failed.Detail)
	}
	m := state.ComputeMetrics(evs)
	if m.ReviewerAttempts != 1 || m.ReviewerOutcomes["approval_rejected"] != 1 || m.ReviewerDurationMS != 432 {
		t.Fatalf("terminal rejection metrics = %+v", m)
	}
}

func TestHighImpactReviewResumedPendingApprovalKeepsReviewerTelemetry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		legacy bool
		wantMS float64
	}{
		{"restores saved duration", false, 654},
		{"pre-remediation state records zero duration", true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := setupRepo(t)
			varRoot := t.TempDir()
			plan := standardPlan(2, 2)
			for i := range plan {
				if plan[i].Skill == "review" {
					plan[i].HighImpact = true
				}
			}
			prov := &scriptedProvider{fn: standardWithDuration(plan, 654)}
			pause := &fakePrompter{interactive: true, approveFn: func(pr ApprovalPrompt) (string, string, error) {
				if pr.Kind == state.ApprovalTask && pr.Task == "review" {
					return "", "", ErrNoTTY
				}
				return state.DecisionApproved, "", nil
			}}
			eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, pause, false, provider.ProviderOllama, "inkling-2-small:cloud")
			st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
			if !errors.Is(err, ErrAwaitingHuman) {
				t.Fatalf("expected review approval checkpoint, got %v", err)
			}
			if st == nil || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalTask || st.Pending.Task != "review" {
				t.Fatalf("pending review approval = %+v", st)
			}
			reviewTask := st.Task("review")
			if reviewTask == nil || reviewTask.DurationMS != 654 || reviewTask.Provider != "mock" || reviewTask.Model != "mock-model" ||
				reviewTask.ReviewIndependent == nil || !*reviewTask.ReviewIndependent {
				t.Fatalf("paused review task state = %+v", reviewTask)
			}
			if tc.legacy {
				store := state.NewStore(varRoot, st.ID)
				saved, err := store.Load()
				if err != nil {
					t.Fatalf("load paused state: %v", err)
				}
				for i := range saved.Tasks {
					if saved.Tasks[i].Spec.Key == "review" {
						saved.Tasks[i].DurationMS = 0
					}
				}
				if err := store.Save(saved); err != nil {
					t.Fatalf("save pre-remediation state: %v", err)
				}
			}
			if calls := prov.CallsFor("review"); len(calls) != 1 {
				t.Fatalf("review calls before resume = %d, want 1", len(calls))
			}
			resumeEng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "inkling-2-small:cloud")
			resumed, err := resumeEng.Resume(context.Background(), st.ID)
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if resumed.Status != state.StatusCompleted {
				t.Fatalf("status = %s, want completed", resumed.Status)
			}
			if calls := prov.CallsFor("review"); len(calls) != 1 {
				t.Fatalf("review calls after resume = %d, want 1", len(calls))
			}
			evs := readEvents(t, varRoot, st.ID)
			completed := reviewEvent(t, evs, state.EventTaskCompleted, "review", func(e state.Event) bool { return e.Outcome == "APPROVED" })
			if completed.Detail["provider"] != "mock" || completed.Detail["model"] != "mock-model" ||
				completed.Detail["duration_ms"] != tc.wantMS || completed.Detail["review_independent"] != true {
				t.Fatalf("resumed approval completion detail = %+v", completed.Detail)
			}
			m := state.ComputeMetrics(evs)
			if m.ReviewerAttempts != 1 || m.ReviewerOutcomes["APPROVED"] != 1 || float64(m.ReviewerDurationMS) != tc.wantMS {
				t.Fatalf("resumed approval metrics = %+v", m)
			}
		})
	}
}

type staticVersionRunner struct {
	stdout string
}

func (r staticVersionRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	return workspace.Result{ExitCode: 0, Stdout: r.stdout}, nil
}

func TestRealProviderRunRequiresReviewerPreflight(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "inkling-2-small:cloud")
	eng.Config.ClaudeBin = "/bin/echo"
	eng.Config.OllamaBin = "/bin/echo"
	launch := t.TempDir()
	if err := os.WriteFile(filepath.Join(launch, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	eng.Config.LaunchPATH = launch
	eng.Runner = staticVersionRunner{stdout: "1.0.0\n"}
	ctx := context.Background()
	cfg := eng.config()
	digest := workspace.SandboxProfileDigest()
	primaryVersion, err := provider.ProviderVersion(ctx, eng.Runner, cfg, provider.ProfilePrimary)
	if err != nil {
		t.Fatalf("primary version: %v", err)
	}
	if err := provider.SavePreflight(varRoot, provider.Record{
		Profile: provider.ProfilePrimary,
		Key:     provider.PreflightKey(cfg, provider.ProfilePrimary, primaryVersion, digest),
		Passed:  true,
	}); err != nil {
		t.Fatal(err)
	}
	st, err := eng.Run(ctx, RunOptions{Request: "Build the requested feature.", Provider: provider.ProviderClaude})
	if err == nil || st != nil || !strings.Contains(err.Error(), "reviewer record") {
		t.Fatalf("Run with missing reviewer preflight = state %v err %v", st, err)
	}
	if len(prov.Calls()) != 0 {
		t.Fatalf("provider dispatched despite missing reviewer preflight")
	}
	reviewerVersion, err := provider.ProviderVersion(ctx, eng.Runner, cfg, provider.ProfileReviewer)
	if err != nil {
		t.Fatalf("reviewer version: %v", err)
	}
	if err := provider.SavePreflight(varRoot, provider.Record{
		Profile: provider.ProfileReviewer,
		Key:     provider.PreflightKey(cfg, provider.ProfileReviewer, reviewerVersion, digest),
		Passed:  true,
	}); err != nil {
		t.Fatal(err)
	}
	stale := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "stale-reviewer-model")
	stale.Config.ClaudeBin = "/bin/echo"
	stale.Config.OllamaBin = "/bin/echo"
	stale.Config.LaunchPATH = launch
	stale.Runner = staticVersionRunner{stdout: "1.0.0\n"}
	st, err = stale.Run(ctx, RunOptions{Request: "Build the requested feature.", Provider: provider.ProviderClaude})
	if err == nil || st != nil || !strings.Contains(err.Error(), "reviewer record") {
		t.Fatalf("Run with stale reviewer preflight = state %v err %v", st, err)
	}
	if len(prov.Calls()) != 0 {
		t.Fatalf("provider dispatched despite stale reviewer preflight")
	}
}

func TestReviewerPersistedAcrossResume(t *testing.T) {
	t.Parallel()
	t.Run("configured reviewer binding is reused", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		prov := &scriptedProvider{fn: standardHandler(plan)}
		nonTTY := &fakePrompter{interactive: false}
		eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false, provider.ProviderOllama, "inkling-2-small:cloud")
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if !errors.Is(err, ErrAwaitingHuman) {
			t.Fatalf("expected initial approval checkpoint, got %v", err)
		}
		if st == nil || !st.ReviewerConfigured || st.ReviewerProvider != provider.ProviderOllama || st.ReviewerModel != "inkling-2-small:cloud" {
			t.Fatalf("reviewer binding not persisted at start: %+v", st)
		}
		eng2 := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderClaude, "changed-reviewer-model")
		resumed, err := eng2.Resume(context.Background(), st.ID)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if resumed.Status != state.StatusCompleted {
			t.Fatalf("status = %s, want completed", resumed.Status)
		}
		if resumed.ReviewerProvider != provider.ProviderOllama || resumed.ReviewerModel != "inkling-2-small:cloud" || !resumed.ReviewerConfigured {
			t.Fatalf("resume changed persisted reviewer binding: %+v", resumed)
		}
		reviewReqs := prov.CallsFor("review")
		if len(reviewReqs) != 1 || reviewReqs[0].Profile != provider.ProfileReviewer {
			t.Fatalf("resumed review routing = %+v, want reviewer", reviewReqs)
		}
		if reviewTask := resumed.Task("review"); reviewTask == nil || reviewTask.ReviewIndependent == nil || !*reviewTask.ReviewIndependent {
			t.Fatalf("resumed review independence = %+v", reviewTask)
		}
	})

	t.Run("unset reviewer setting is not introduced on resume", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		prov := &scriptedProvider{fn: standardHandler(plan)}
		eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if !errors.Is(err, ErrAwaitingHuman) {
			t.Fatalf("expected initial approval checkpoint, got %v", err)
		}
		eng2 := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "inkling-2-small:cloud")
		resumed, err := eng2.Resume(context.Background(), st.ID)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if resumed.Status != state.StatusCompleted {
			t.Fatalf("status = %s, want completed", resumed.Status)
		}
		if resumed.ReviewerConfigured || resumed.ReviewerProvider != "" || resumed.ReviewerModel != "" {
			t.Fatalf("resume introduced reviewer binding: %+v", resumed)
		}
		reviewReqs := prov.CallsFor("review")
		if len(reviewReqs) != 1 || reviewReqs[0].Profile != provider.ProfilePrimary {
			t.Fatalf("resumed review routing = %+v, want primary", reviewReqs)
		}
		if reviewTask := resumed.Task("review"); reviewTask == nil || reviewTask.ReviewIndependent == nil || *reviewTask.ReviewIndependent {
			t.Fatalf("resumed review independence = %+v", reviewTask)
		}
	})
}

func TestReviewerBindingDoesNotChangeImplementationFallback(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var implCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			n := atomic.AddInt32(&implCalls, 1)
			if n <= 2 {
				return provider.Response{}, &provider.Error{Kind: provider.ErrUnavailable, Message: "primary unavailable"}
			}
			if err := os.WriteFile(filepath.Join(req.WorkspaceDir, "README.md"), []byte("implemented impl\n"), 0o644); err != nil {
				return provider.Response{}, err
			}
			return respWith(okResult("implemented impl"), req.Profile), nil
		}
		return std(ctx, req)
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, true, provider.ProviderOllama, "inkling-2-small:cloud")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	implReqs := prov.CallsFor("impl")
	if len(implReqs) != 3 {
		t.Fatalf("impl calls = %d, want 3 (2 primary + 1 fallback)", len(implReqs))
	}
	wantProfiles := []string{provider.ProfilePrimary, provider.ProfilePrimary, provider.ProfileFallback}
	for i, want := range wantProfiles {
		if implReqs[i].Profile != want {
			t.Fatalf("impl call %d profile = %q, want %q", i, implReqs[i].Profile, want)
		}
	}
	if implTask := st.Task("impl"); implTask == nil || !implTask.FallbackUsed || implTask.Attempts != 3 {
		t.Fatalf("impl fallback state = %+v", implTask)
	}
	reviewReqs := prov.CallsFor("review")
	if len(reviewReqs) != 1 || reviewReqs[0].Profile != provider.ProfileReviewer {
		t.Fatalf("review routing = %+v, want reviewer", reviewReqs)
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventFallback, "scheduled") {
		t.Fatalf("missing implementation fallback event")
	}
}
