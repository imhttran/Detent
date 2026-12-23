package workflow

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
)

// Two independent implementation branches: implb (high impact, NOTES.md) and
// impl -> docs (README.md).
func branchedPlan() []state.TaskSpec {
	plan := standardPlan(2, 2)
	plan = append(plan, state.TaskSpec{Key: "implb", Title: "Notes", Skill: "implementation", Objective: "Write notes",
		DependsOn: []string{}, Mutating: true, WriteScope: []string{"NOTES.md"}, MaxAttempts: 2, HighImpact: true})
	for i := range plan {
		switch plan[i].Key {
		case "tests":
			plan[i].DependsOn = []string{"impl", "implb"}
		case "review":
			plan[i].DependsOn = []string{"docs", "tests", "implb"}
		}
	}
	return plan
}

func TestReviewReplanReusesUnaffectedTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		affected    []string
		policy      string
		impl, implb int // provider calls across both revisions
		reused      int // reuse approvals recorded
	}{
		{name: "independent branch is reused with its approval", affected: []string{"impl"}, impl: 2, implb: 1, reused: 1},
		{name: "other branch affected", affected: []string{"implb"}, impl: 1, implb: 2},
		{name: "nothing named reruns everything", impl: 2, implb: 2},
		{name: "unknown name reruns everything", affected: []string{"impl", "nope"}, impl: 2, implb: 2},
		{name: "strict never reuses", affected: []string{"impl"}, policy: "strict", impl: 2, implb: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			std := standardHandler(branchedPlan())
			var reviews int32
			prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
				if req.TaskKey == "review" && atomic.AddInt32(&reviews, 1) == 1 {
					return respWith(skill.Result{Status: "CHANGES_REQUIRED", Summary: "needs work",
						Artifacts: []skill.ArtifactContent{}, Findings: []string{"BLOCKING: fix it"},
						OpenQuestions: []string{}, Tasks: []state.TaskSpec{}, AffectedTasks: tc.affected}, req.Profile), nil
				}
				return std(ctx, req)
			}}
			varRoot := t.TempDir()
			eng := newTestEngine(t, setupRepo(t), varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
			opts := mockRunOptions(varRoot)
			opts.ApprovalPolicy = tc.policy
			st, err := eng.Run(context.Background(), opts)
			if err != nil || st.Status != state.StatusCompleted || st.PlanRevision != 2 {
				t.Fatalf("err=%v status=%s revision=%d", err, st.Status, st.PlanRevision)
			}
			if impl, implb := len(prov.CallsFor("impl")), len(prov.CallsFor("implb")); impl != tc.impl || implb != tc.implb {
				t.Fatalf("calls impl=%d implb=%d, want %d %d", impl, implb, tc.impl, tc.implb)
			}
			if got := len(prov.CallsFor("tests")); got != 2 {
				t.Fatalf("read-only tests calls = %d, want 2", got)
			}
			reused := 0
			for _, a := range st.Approvals {
				if a.Actor == state.ActorEngine && a.Task == "implb" && a.Revision == 2 {
					reused++
				}
			}
			if reused != tc.reused {
				t.Fatalf("reused approvals = %d, want %d", reused, tc.reused)
			}
			if len(st.ReusableTasks) != 0 {
				t.Fatalf("reusable tasks left in state: %v", st.ReusableTasks)
			}
		})
	}
}

func TestReusableInRejectsChangedInputs(t *testing.T) {
	t.Parallel()
	spec := func(key, path string, deps ...string) state.TaskSpec {
		return state.TaskSpec{Key: key, Skill: "implementation", Mutating: true, WriteScope: []string{path}, DependsOn: deps}
	}
	a, b := spec("a", "a.txt"), spec("b", "b.txt", "a")
	s := &session{e: &Engine{}, st: &state.State{Tasks: []state.TaskState{
		{Spec: state.TaskSpec{Key: "requirements"}, LastArtifactHash: "v1"},
	}}}
	for _, sp := range []state.TaskSpec{a, b} {
		hash, err := s.inputHash(sp)
		if err != nil {
			t.Fatal(err)
		}
		s.st.ReusableTasks = append(s.st.ReusableTasks, state.TaskState{Spec: sp, Status: state.TaskDone, InputHash: hash})
	}
	check := func(name string, plan []state.TaskSpec, want int) {
		t.Helper()
		got, err := s.reusableIn(plan)
		if err != nil || len(got) != want {
			t.Fatalf("%s: reused %d (err %v), want %d", name, len(got), err, want)
		}
	}
	check("unchanged", []state.TaskSpec{a, b}, 2)
	changed := a
	changed.Objective = "different"
	check("changed spec takes its dependent", []state.TaskSpec{changed, b}, 0)
	check("rerun task in the same file", []state.TaskSpec{a, b, spec("c", "a.txt")}, 0)
	check("rerun task elsewhere", []state.TaskSpec{a, b, spec("c", "c.txt")}, 2)
	s.st.Tasks[0].LastArtifactHash = "v2"
	check("changed upstream artifact", []state.TaskSpec{a, b}, 0)
}
