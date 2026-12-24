package workflow

import (
	"context"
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

// A second review rejecting in the same batch is never read, so nothing the
// first one left unnamed may be reused.
func TestParallelRejectingReviewsReuseNothing(t *testing.T) {
	t.Parallel()
	plan := branchedPlan()
	for i := range plan {
		if plan[i].Key == "release" {
			plan[i].DependsOn = []string{"review", "security"}
		}
	}
	plan = append(plan, state.TaskSpec{Key: "security", Title: "Security", Skill: "review", Objective: "Security review",
		DependsOn: []string{"docs", "tests", "implb"}, WriteScope: []string{}, MaxAttempts: 2})
	std := standardHandler(plan)
	var reviews, security int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		switch {
		case req.TaskKey == "review" && atomic.AddInt32(&reviews, 1) == 1:
			return rejection(req, "impl"), nil
		case req.TaskKey == "security" && atomic.AddInt32(&security, 1) == 1:
			return rejection(req, "implb"), nil
		}
		return std(ctx, req)
	}}
	varRoot := t.TempDir()
	eng := newTestEngine(t, setupRepo(t), varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("err=%v status=%s", err, st.Status)
	}
	if impl, implb := len(prov.CallsFor("impl")), len(prov.CallsFor("implb")); impl != 2 || implb != 2 {
		t.Fatalf("calls impl=%d implb=%d, want 2 2", impl, implb)
	}
}

func rejection(req provider.Request, affected ...string) provider.Response {
	return respWith(skill.Result{Status: "CHANGES_REQUIRED", Summary: "needs work",
		Artifacts: []skill.ArtifactContent{}, Findings: []string{"BLOCKING: fix it"},
		OpenQuestions: []string{}, Tasks: []state.TaskSpec{}, AffectedTasks: affected}, req.Profile)
}

// Rolling back a failed rerun keeps the reused checkpoint, and the reuse is
// recorded in the event log.
func TestReusedCheckpointSurvivesRollback(t *testing.T) {
	t.Parallel()
	std := standardHandler(branchedPlan())
	var reviews, impls int32
	repo, varRoot := setupRepo(t), t.TempDir()
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "review" && atomic.AddInt32(&reviews, 1) == 1 {
			return rejection(req, "impl"), nil
		}
		if req.TaskKey == "impl" && atomic.AddInt32(&impls, 1) == 2 {
			if err := os.WriteFile(filepath.Join(req.WorkspaceDir, "README.md"), []byte("partial\n"), 0o644); err != nil {
				return provider.Response{}, err
			}
			return respWith(skill.Result{Status: "FAILED", Summary: "failed", Artifacts: []skill.ArtifactContent{},
				Findings: []string{}, OpenQuestions: []string{}, Tasks: []state.TaskSpec{}}, req.Profile), nil
		}
		return std(ctx, req)
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("err=%v status=%s", err, st.Status)
	}
	ws, err := workspace.Open(repo, varRoot, st.ID, st.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(ws.Dir, "NOTES.md")); err != nil || string(data) != "implemented implb\n" {
		t.Fatalf("reused work lost: %q %v", data, err)
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventRollback, "rolled_back") {
		t.Fatal("expected a rollback of the failed rerun")
	}
	var reused, approval bool
	for _, e := range evs {
		if e.Task != "implb" {
			continue
		}
		reused = reused || e.Type == state.EventReplan && e.Outcome == "reused" && e.Detail["from_revision"] == float64(1)
		approval = approval || e.Type == state.EventApproval && e.Detail["reused_from_revision"] == float64(1)
	}
	if !reused || !approval {
		t.Fatalf("missing provenance: reused=%v approval=%v", reused, approval)
	}
}

func TestReuseNeedsValidApproval(t *testing.T) {
	t.Parallel()
	spec := state.TaskSpec{Key: "a", Skill: "implementation", Mutating: true, HighImpact: true, WriteScope: []string{"a.txt"}}
	approval := func(decision, policy string) state.Approval {
		return state.Approval{Kind: state.ApprovalTask, Task: "a", Revision: 1, Decision: decision, Policy: policy}
	}
	for name, tc := range map[string]struct {
		approvals []state.Approval
		want      int
	}{
		"approved":         {[]state.Approval{approval(state.DecisionApproved, "standard")}, 1},
		"none":             {nil, 0},
		"later rejected":   {[]state.Approval{approval(state.DecisionApproved, "standard"), approval(state.DecisionRejected, "standard")}, 0},
		"different policy": {[]state.Approval{approval(state.DecisionApproved, "bounded_autonomous")}, 0},
	} {
		s := &session{e: &Engine{}, st: &state.State{Approvals: tc.approvals}}
		hash, err := s.inputHash(spec)
		if err != nil {
			t.Fatal(err)
		}
		s.st.ReusableTasks = []state.TaskState{{Spec: spec, Status: state.TaskDone, Revision: 1, InputHash: hash}}
		got, err := s.reusableIn([]state.TaskSpec{spec})
		if err != nil || len(got) != tc.want {
			t.Fatalf("%s: reused %d (err %v), want %d", name, len(got), err, tc.want)
		}
	}
}

// The output contract forbids unknown fields, so it must list affected_tasks
// for reviews and only for reviews.
func TestOutputContractListsAffectedTasks(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-prompt")
	st := state.NewState("wf-prompt", "request", "mock", state.OriginMock, time.Unix(0, 0))
	for _, name := range []string{"review", "testing"} {
		task := state.TaskState{Spec: state.TaskSpec{Key: name, Skill: name, Objective: "check"}}
		prompt, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: st, Task: &task})
		if err != nil {
			t.Fatal(err)
		}
		_, contract, _ := strings.Cut(prompt, "## Output contract")
		if strings.Contains(contract, "affected_tasks") != (name == "review") {
			t.Fatalf("%s contract:\n%s", name, contract)
		}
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
