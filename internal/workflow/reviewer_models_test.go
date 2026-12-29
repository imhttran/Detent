package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func planWithReviewTasks(n int) []state.TaskSpec {
	plan := []state.TaskSpec{
		{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement the feature", DependsOn: []string{}, Mutating: true, WriteScope: []string{"README.md"}, MaxAttempts: 2},
		{Key: "tests", Title: "Add tests", Skill: "testing", Objective: "Add tests", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "docs", Title: "Update docs", Skill: "documentation", Objective: "Update docs", DependsOn: []string{"impl"}, Mutating: true, WriteScope: []string{"README.md"}, MaxAttempts: 2},
	}
	var reviews []string
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("review-%d", i+1)
		reviews = append(reviews, key)
		plan = append(plan, state.TaskSpec{
			Key: key, Title: "Review " + key, Skill: "review", Objective: "Review the change",
			DependsOn: []string{"docs", "tests"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2,
		})
	}
	releaseDeps := append([]string{}, reviews...)
	plan = append(plan, state.TaskSpec{
		Key: "release", Title: "Release", Skill: "release", Objective: "Assess release readiness",
		DependsOn: releaseDeps, Mutating: false, WriteScope: []string{}, MaxAttempts: 2,
	})
	return plan
}

func TestReviewerModelCycleOrderWraps(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := planWithReviewTasks(4)
	std := standardHandler(plan)
	var mu sync.Mutex
	selected := map[string]string{}
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.Skill == "review" {
			mu.Lock()
			selected[req.TaskKey] = req.ModelOverride
			mu.Unlock()
		}
		resp, err := std(ctx, req)
		if err == nil && req.Skill == "review" {
			resp.Provider = provider.ProviderOllama
			resp.Model = req.ModelOverride
		}
		return resp, err
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "m1, m2, m3")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	if st.ReviewerModel != "m1,m2,m3" || st.ReviewerIndex != 1 {
		t.Fatalf("persisted reviewer state = model %q index %d", st.ReviewerModel, st.ReviewerIndex)
	}
	wantModels := []string{"m1", "m2", "m3", "m1"}
	mu.Lock()
	defer mu.Unlock()
	if len(selected) != len(wantModels) {
		t.Fatalf("selected reviewer tasks = %v, want %d", selected, len(wantModels))
	}
	for i := range wantModels {
		key := fmt.Sprintf("review-%d", i+1)
		if got := selected[key]; got != wantModels[i] {
			t.Fatalf("task %s selected reviewer model = %q, want %s", key, got, wantModels[i])
		}
		task := st.Task(key)
		if task == nil || task.Model != wantModels[i] {
			t.Fatalf("task %s model = %+v, want %s", key, task, wantModels[i])
		}
	}
}

func TestReviewerModelCycleAdvancesOnRetryAndSurvivesReplan(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var mu sync.Mutex
	var selected []string
	var calls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.Skill != "review" {
			return std(ctx, req)
		}
		mu.Lock()
		selected = append(selected, req.ModelOverride)
		mu.Unlock()
		switch atomic.AddInt32(&calls, 1) {
		case 1:
			return provider.Response{}, &provider.Error{Kind: provider.ErrInvalidOutput, Message: "bad reviewer output"}
		case 2:
			res := skill.Result{
				Status:        "CHANGES_REQUIRED",
				Summary:       "changes needed",
				Artifacts:     []skill.ArtifactContent{},
				Findings:      []string{"BLOCKING: adjust implementation"},
				OpenQuestions: []string{},
				Tasks:         []state.TaskSpec{},
			}
			resp := respWith(res, req.Profile)
			resp.Provider = provider.ProviderOllama
			resp.Model = req.ModelOverride
			return resp, nil
		default:
			resp, err := std(ctx, req)
			if err == nil {
				resp.Provider = provider.ProviderOllama
				resp.Model = req.ModelOverride
			}
			return resp, err
		}
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderOllama, "m1, m2, m3")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted || st.PlanRevision != 2 {
		t.Fatalf("state = status %s revision %d, want completed revision 2", st.Status, st.PlanRevision)
	}
	mu.Lock()
	got := strings.Join(selected, ",")
	mu.Unlock()
	if got != "m1,m2,m3" {
		t.Fatalf("reviewer model sequence = %q, want m1,m2,m3", got)
	}
	if st.ReviewerIndex != 0 {
		t.Fatalf("reviewer index = %d, want 0 after three dispatches", st.ReviewerIndex)
	}
}

func TestReviewerModelCyclePersistsAcrossResume(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	for i := range plan {
		if plan[i].Skill == "review" {
			plan[i].HighImpact = true
		}
	}
	std := standardHandler(plan)
	var mu sync.Mutex
	var selected []string
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.Skill == "review" {
			mu.Lock()
			selected = append(selected, req.ModelOverride)
			mu.Unlock()
		}
		resp, err := std(ctx, req)
		if err == nil && req.Skill == "review" {
			resp.Provider = provider.ProviderOllama
			resp.Model = req.ModelOverride
		}
		return resp, err
	}}
	first := &fakePrompter{interactive: true, approveFn: func(pr ApprovalPrompt) (string, string, error) {
		if pr.Kind == state.ApprovalTask && pr.Task == "review" {
			return "", "", ErrNoTTY
		}
		return state.DecisionApproved, "", nil
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, first, false, provider.ProviderOllama, "m1, m2, m3")
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("initial run error = %v, want awaiting human review approval", err)
	}
	if st == nil || st.ReviewerIndex != 1 || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalTask {
		t.Fatalf("paused state = %+v", st)
	}
	mu.Lock()
	if got := strings.Join(selected, ","); got != "m1" {
		t.Fatalf("initial reviewer model sequence = %q, want m1", got)
	}
	mu.Unlock()

	var rejected int32
	second := &fakePrompter{interactive: true, approveFn: func(pr ApprovalPrompt) (string, string, error) {
		if pr.Kind == state.ApprovalTask && pr.Task == "review" && atomic.AddInt32(&rejected, 1) == 1 {
			return state.DecisionRejected, "retry with next reviewer model", nil
		}
		return state.DecisionApproved, "", nil
	}}
	eng2 := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, second, false, provider.ProviderOllama, "different-a, different-b")
	resumed, err := eng2.Resume(context.Background(), st.ID)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != state.StatusCompleted {
		t.Fatalf("resumed status = %s, want completed", resumed.Status)
	}
	if resumed.ReviewerModel != "m1,m2,m3" || resumed.ReviewerIndex != 2 {
		t.Fatalf("resumed reviewer state = model %q index %d", resumed.ReviewerModel, resumed.ReviewerIndex)
	}
	mu.Lock()
	if got := strings.Join(selected, ","); got != "m1,m2" {
		t.Fatalf("resumed reviewer model sequence = %q, want m1,m2", got)
	}
	mu.Unlock()
}

func TestReviewerModelCycleEventsMetricsReportAndIndependence(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := planWithReviewTasks(2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		resp, err := std(ctx, req)
		if err == nil && req.Skill == "review" {
			resp.Provider = provider.ProviderClaude
			resp.Model = req.ModelOverride
		}
		return resp, err
	}}
	eng := newReviewerEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false, provider.ProviderClaude, "m1, sonnet")
	eng.Config.ClaudeBin = "/bin/echo"
	eng.Config.OllamaBin = "/bin/echo"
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
	for _, model := range []string{"m1", "sonnet"} {
		rc := cfg
		rc.ReviewerModel = model
		version, verr := provider.ProviderVersion(ctx, eng.Runner, rc, provider.ProfileReviewer)
		if verr != nil {
			t.Fatalf("reviewer version %s: %v", model, verr)
		}
		if err := provider.SavePreflight(varRoot, provider.Record{
			Profile: provider.ProfileReviewer,
			Key:     provider.PreflightKey(rc, provider.ProfileReviewer, version, digest),
			Passed:  true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	st, err := eng.Run(ctx, RunOptions{Request: "Build the requested feature.", Provider: provider.ProviderClaude})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	evs := readEvents(t, varRoot, st.ID)
	var reviewEvents []state.Event
	for _, e := range evs {
		if e.Type == state.EventTaskStarted && e.Detail["skill"] == "review" {
			reviewEvents = append(reviewEvents, e)
		}
	}
	if len(reviewEvents) != 2 {
		t.Fatalf("review task_started events = %d, want 2", len(reviewEvents))
	}
	if reviewEvents[0].Task != "review-1" || reviewEvents[0].Detail["provider"] != provider.ProviderClaude ||
		reviewEvents[0].Detail["model"] != "m1" || reviewEvents[0].Detail["review_independent"] != true {
		t.Fatalf("review-1 started = %+v", reviewEvents[0])
	}
	if reviewEvents[1].Task != "review-2" || reviewEvents[1].Detail["provider"] != provider.ProviderClaude ||
		reviewEvents[1].Detail["model"] != "sonnet" || reviewEvents[1].Detail["review_independent"] != false {
		t.Fatalf("review-2 started = %+v", reviewEvents[1])
	}
	m := state.ComputeMetrics(evs)
	if m.ReviewerAttemptsByModel["m1"] != 1 || m.ReviewerAttemptsByModel["sonnet"] != 1 {
		t.Fatalf("reviewer model metrics = %v", m.ReviewerAttemptsByModel)
	}
	report := state.BuildReport(st, evs, func(s string) string { return s })
	reportModels := map[string]string{}
	for _, rt := range report.Tasks {
		if strings.HasPrefix(rt.Key, "review-") {
			reportModels[rt.Key] = rt.Model
		}
	}
	if reportModels["review-1"] != "m1" || reportModels["review-2"] != "sonnet" {
		t.Fatalf("report review models = %v", reportModels)
	}
}
