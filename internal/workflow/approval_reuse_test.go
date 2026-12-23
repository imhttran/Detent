package workflow

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
)

func taskPrompts(p *fakePrompter) int {
	n := 0
	for _, c := range p.approveCalls {
		if c.Kind == state.ApprovalTask {
			n++
		}
	}
	return n
}

func TestTaskApprovalReusedAcrossReplanForUnchangedSubject(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	plan[1].HighImpact = true
	std := standardHandler(plan)
	var reviewCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "review" && atomic.AddInt32(&reviewCalls, 1) == 1 {
			res := skill.Result{Status: "CHANGES_REQUIRED", Summary: "needs work", Artifacts: []skill.ArtifactContent{{Name: "review.md", Content: "issues"}},
				Findings: []string{"BLOCKING: more tests"}, OpenQuestions: []string{}, Tasks: []state.TaskSpec{}}
			return respWith(res, req.Profile), nil
		}
		return std(ctx, req)
	}}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil || st.Status != state.StatusCompleted || st.PlanRevision != 2 {
		t.Fatalf("run: err=%v status=%s revision=%d", err, st.Status, st.PlanRevision)
	}
	if got := taskPrompts(prompter); got != 1 {
		t.Fatalf("task approval prompts = %d, want 1 (second revision reuses the unchanged artifact approval)", got)
	}
	var human, reused *state.Approval
	for i := range st.Approvals {
		a := &st.Approvals[i]
		if a.Kind != state.ApprovalTask || a.Task != "tests" {
			continue
		}
		if a.Actor == state.ActorHuman {
			human = a
		} else {
			reused = a
		}
	}
	if human == nil || reused == nil {
		t.Fatalf("want one human and one reused task approval, got %+v", st.Approvals)
	}
	if reused.Revision != 2 || human.Revision != 1 || reused.SubjectHash != human.SubjectHash || reused.Decision != state.DecisionApproved {
		t.Fatalf("reused approval not rebound to revision 2: human=%+v reused=%+v", human, reused)
	}
	found := false
	for _, e := range readEvents(t, varRoot, st.ID) {
		if e.Type == state.EventApproval && e.Detail["channel"] == "reuse" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing reuse audit event")
	}
}

func TestLatestTaskApprovalNotReusedAfterRejection(t *testing.T) {
	t.Parallel()
	st := &state.State{Approvals: []state.Approval{
		{Kind: state.ApprovalTask, Task: "impl", SubjectHash: "h", Revision: 1, Decision: state.DecisionApproved},
		{Kind: state.ApprovalTask, Task: "impl", SubjectHash: "h", Revision: 2, Decision: state.DecisionRejected},
		{Kind: state.ApprovalTask, Task: "other", SubjectHash: "h", Revision: 2, Decision: state.DecisionApproved},
	}}
	if a := st.LatestTaskApproval("impl", "h"); a == nil || a.Decision != state.DecisionRejected {
		t.Fatalf("latest = %+v, want the rejection", a)
	}
	if a := st.LatestTaskApproval("impl", "changed"); a != nil {
		t.Fatalf("changed subject must not match, got %+v", a)
	}
}

func TestEmptyDiffHighImpactTaskSkipsApproval(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	plan[0].HighImpact = true
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			return respWith(okResult("nothing to change"), req.Profile), nil
		}
		return std(ctx, req)
	}}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("run: err=%v status=%s", err, st.Status)
	}
	if got := taskPrompts(prompter); got != 0 {
		t.Fatalf("task approval prompts = %d, want 0 for an empty diff", got)
	}
	if !hasEvent(readEvents(t, varRoot, st.ID), state.EventApproval, "skipped") {
		t.Fatalf("missing skipped approval audit event")
	}
	if prompter.approveCalls[len(prompter.approveCalls)-1].Kind != state.ApprovalRelease {
		t.Fatalf("release approval must still be required")
	}
}

func TestResultSubjectHashBindsVerdictAndArtifacts(t *testing.T) {
	t.Parallel()
	base := skill.Result{Status: "OK", Summary: "s", Findings: []string{"f"}, Artifacts: []skill.ArtifactContent{{Name: "a.md", Content: "x"}}}
	h := resultSubjectHash(base)
	for name, mut := range map[string]func(*skill.Result){
		"status":   func(r *skill.Result) { r.Status = "BLOCKED" },
		"summary":  func(r *skill.Result) { r.Summary = "other" },
		"findings": func(r *skill.Result) { r.Findings = []string{"g"} },
		"artifact": func(r *skill.Result) { r.Artifacts = []skill.ArtifactContent{{Name: "a.md", Content: "y"}} },
	} {
		r := base
		mut(&r)
		if resultSubjectHash(r) == h {
			t.Fatalf("subject hash ignores %s", name)
		}
	}
}
