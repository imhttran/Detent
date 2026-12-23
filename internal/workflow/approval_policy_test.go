package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func TestParseApprovalPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want ApprovalPolicy
	}{
		{"", ApprovalPolicyStandard},
		{"standard", ApprovalPolicyStandard},
		{"strict", ApprovalPolicyStrict},
		{" strict ", ApprovalPolicyStrict},
		{"bounded_autonomous", ApprovalPolicyBoundedAutonomous},
	} {
		got, err := ParseApprovalPolicy(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseApprovalPolicy(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"relaxed", "STRICT", "bounded", "bounded-autonomous", "bounded autonomous"} {
		if _, err := ParseApprovalPolicy(bad); err == nil || !strings.Contains(err.Error(), "approval policy") {
			t.Fatalf("ParseApprovalPolicy(%q) error = %v, want validation error", bad, err)
		}
	}
}

func TestRunRejectsInvalidApprovalPolicyBeforeExecution(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	opts := mockRunOptions(varRoot)
	opts.ApprovalPolicy = "relaxed"
	if _, err := eng.Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "approval policy") {
		t.Fatalf("invalid approval policy error = %v", err)
	}
	if got := len(prov.Calls()); got != 0 {
		t.Fatalf("provider calls = %d before policy validation, want 0", got)
	}
	for _, dir := range []string{"workflows", "workspaces"} {
		if _, err := os.Stat(filepath.Join(varRoot, dir)); !os.IsNotExist(err) {
			t.Fatalf("%s created before policy validation: %v", dir, err)
		}
	}
}

func TestInvalidPersistedApprovalPolicyFailsClosed(t *testing.T) {
	t.Parallel()
	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
		eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if err != nil || st.Status != state.StatusCompleted {
			t.Fatalf("run: err=%v status=%v", err, st)
		}
		store := state.NewStore(varRoot, st.ID)
		loaded, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		loaded.ApprovalPolicy = "relaxed"
		if err := store.Save(loaded); err != nil {
			t.Fatal(err)
		}
		if _, err := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false).Resume(context.Background(), st.ID); err == nil || !strings.Contains(err.Error(), "invalid persisted approval policy") {
			t.Fatalf("resume with invalid persisted policy error = %v", err)
		}
	})
	t.Run("decision", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
		nonTTY := &fakePrompter{interactive: false}
		eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil {
			t.Fatalf("expected pending design approval, err=%v pending=%+v", err, st.Pending)
		}
		store := state.NewStore(varRoot, st.ID)
		loaded, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		loaded.ApprovalPolicy = "relaxed"
		if err := store.Save(loaded); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved)); err == nil || !strings.Contains(err.Error(), "invalid persisted approval policy") {
			t.Fatalf("decision with invalid persisted policy error = %v", err)
		}
		after, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(after.Approvals) != 0 || after.Pending == nil || after.Pending.DecisionRecorded || after.ApprovalPolicy != "relaxed" {
			t.Fatalf("invalid policy decision changed state: approvals=%d pending=%+v policy=%q", len(after.Approvals), after.Pending, after.ApprovalPolicy)
		}
	})
}

func TestSelectBatchSerializesApprovalRequiringTasksUnderStrict(t *testing.T) {
	t.Parallel()
	a := &state.TaskState{Spec: state.TaskSpec{Key: "requirements"}}
	b := &state.TaskState{Spec: state.TaskSpec{Key: "impact"}}
	batch := selectBatchWithPolicy([]*state.TaskState{a, b}, ApprovalPolicyStrict)
	if len(batch) != 1 || batch[0] != a {
		t.Fatalf("strict batch = %+v, want only the first approval-requiring task", batch)
	}
	batch = selectBatchWithPolicy([]*state.TaskState{a, b}, ApprovalPolicyStandard)
	if len(batch) != 2 {
		t.Fatalf("standard read-only batch = %+v, want both parallel tasks", batch)
	}
}

func TestStrictApprovalPolicySerializesParallelReadOnlyCheckpoints(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	nonTTY := &fakePrompter{interactive: false}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	opts := mockRunOptions(varRoot)
	opts.Request = "Brownfield change to the existing project."
	opts.ApprovalPolicy = string(ApprovalPolicyStrict)
	st, err := eng.Run(context.Background(), opts)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil || st.Pending.Kind != "approval" || st.Pending.ApprovalKind != state.ApprovalTask || st.Pending.Task != "requirements" {
		t.Fatalf("first checkpoint = err=%v pending=%+v, want requirements task approval", err, st.Pending)
	}
	var awe *AwaitingHumanError
	if !errors.As(err, &awe) || awe.ApprovalToken != st.Pending.ApprovalToken || awe.Task != "requirements" {
		t.Fatalf("awaiting error does not match pending checkpoint: err=%v pending=%+v", awe, st.Pending)
	}
	if impact := st.Task("impact"); impact == nil || impact.Status != state.TaskPending || impact.Attempts != 0 {
		t.Fatalf("parallel sibling impact must not run or overwrite pending: %+v", impact)
	}
	if got := len(prov.CallsFor("impact")); got != 0 {
		t.Fatalf("impact provider calls = %d, want 0 while requirements awaits approval", got)
	}
	firstToken := st.Pending.ApprovalToken
	st, err = eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved))
	if err != nil {
		t.Fatalf("approve requirements: %v", err)
	}
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st, err = eng.Resume(context.Background(), st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalTask || st.Pending.Task != "impact" {
		t.Fatalf("second checkpoint = err=%v pending=%+v, want impact task approval", err, st.Pending)
	}
	if st.Pending.ApprovalToken == firstToken {
		t.Fatalf("second checkpoint reused the first token")
	}
	if req := st.Task("requirements"); req == nil || req.Status != state.TaskDone {
		t.Fatalf("requirements not completed after approval: %+v", req)
	}
	// Finish the strict workflow through the operator path, approving every
	// checkpoint. This also proves the approved sibling remains runnable.
	for i := 0; i < 20; i++ {
		if st.Pending == nil {
			break
		}
		pending := st.Pending
		st, err = eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved))
		if err != nil {
			t.Fatalf("decision %d for %s: %v", i, pending.ApprovalKind, err)
		}
		eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
		st, err = eng.Resume(context.Background(), st.ID)
		if err != nil && !errors.Is(err, ErrAwaitingHuman) {
			t.Fatalf("resume %d: %v", i, err)
		}
	}
	if st.Status != state.StatusCompleted || err != nil {
		t.Fatalf("strict workflow did not complete through checkpoints: status=%s err=%v pending=%+v", st.Status, err, st.Pending)
	}
	approved := map[string]bool{}
	for _, a := range st.Approvals {
		if a.Kind == state.ApprovalTask && a.Actor == state.ActorHuman && a.Decision == state.DecisionApproved {
			approved[a.Task] = true
		}
	}
	for _, key := range []string{"requirements", "impact"} {
		if !approved[key] {
			t.Fatalf("strict policy did not collect a human decision for parallel task %s: %+v", key, st.Approvals)
		}
	}
}

func TestBoundedAutonomousApprovalPolicyAutoApprovesDesignAndPlan(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	opts := mockRunOptions(varRoot)
	opts.ApprovalPolicy = string(ApprovalPolicyBoundedAutonomous)
	st, err := eng.Run(context.Background(), opts)
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("run: err=%v status=%v", err, st)
	}
	if st.ApprovalPolicy != string(ApprovalPolicyBoundedAutonomous) {
		t.Fatalf("persisted approval policy = %q", st.ApprovalPolicy)
	}
	if len(prompter.approveCalls) != 1 || prompter.approveCalls[0].Kind != state.ApprovalRelease {
		t.Fatalf("approval prompts = %+v, want only release", prompter.approveCalls)
	}
	byKind := map[string]state.Approval{}
	for _, a := range st.Approvals {
		if a.Policy != st.ApprovalPolicy || a.Decision != state.DecisionApproved {
			t.Fatalf("approval missing policy or approval: %+v", a)
		}
		if a.Kind == state.ApprovalTask {
			t.Fatalf("bounded flow recorded unexpected task approval: %+v", a)
		}
		byKind[a.Kind] = a
	}
	if len(byKind) != 3 {
		t.Fatalf("approvals = %+v, want design, plan, release", st.Approvals)
	}
	for _, kind := range []string{state.ApprovalDesign, state.ApprovalPlan} {
		a, ok := byKind[kind]
		if !ok || a.Actor != state.ActorEngine || a.Task == "" || a.SubjectHash == "" {
			t.Fatalf("%s auto approval = %+v, ok=%v", kind, a, ok)
		}
	}
	if release := byKind[state.ApprovalRelease]; release.Actor != state.ActorHuman {
		t.Fatalf("release approval actor = %q, want human", release.Actor)
	}
	evs := readEvents(t, varRoot, st.ID)
	startSeen, policyEvents, releaseRequestSeen := false, 0, false
	for _, e := range evs {
		switch {
		case e.Type == state.EventWorkflowStarted && e.Outcome == "started":
			startSeen = true
			if e.Detail["approval_policy"] != st.ApprovalPolicy {
				t.Fatalf("start event approval_policy = %v", e.Detail["approval_policy"])
			}
		case e.Type == state.EventApproval && e.Outcome == state.DecisionApproved && e.Detail["channel"] == "policy":
			policyEvents++
			if e.Actor != state.ActorEngine || e.Detail["policy"] != st.ApprovalPolicy {
				t.Fatalf("policy approval event = %+v", e)
			}
		case e.Type == state.EventApproval && e.Detail["kind"] == state.ApprovalRelease && e.Outcome == "requested":
			releaseRequestSeen = true
			if e.Detail["policy"] != st.ApprovalPolicy {
				t.Fatalf("release request event policy = %v", e.Detail["policy"])
			}
		}
	}
	if !startSeen || policyEvents != 2 || !releaseRequestSeen {
		t.Fatalf("events start=%t policy=%d releaseRequest=%t", startSeen, policyEvents, releaseRequestSeen)
	}
}

func TestBoundedAutonomousKeepsHighImpactTaskApprovalHuman(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	plan[0].HighImpact = true
	prov := &scriptedProvider{fn: standardHandler(plan)}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	opts := mockRunOptions(varRoot)
	opts.ApprovalPolicy = string(ApprovalPolicyBoundedAutonomous)
	st, err := eng.Run(context.Background(), opts)
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("run: err=%v status=%v", err, st)
	}
	if len(prompter.approveCalls) != 2 || prompter.approveCalls[0].Kind != state.ApprovalTask || prompter.approveCalls[0].Task != "impl" || prompter.approveCalls[1].Kind != state.ApprovalRelease {
		t.Fatalf("approval prompts = %+v, want high-impact task then release", prompter.approveCalls)
	}
	foundTask, foundRelease := false, false
	for _, a := range st.Approvals {
		if a.Policy != st.ApprovalPolicy {
			t.Fatalf("approval policy = %q, want %q: %+v", a.Policy, st.ApprovalPolicy, a)
		}
		if a.Kind == state.ApprovalTask {
			foundTask = true
			if a.Actor != state.ActorHuman || a.Task != "impl" || a.Decision != state.DecisionApproved {
				t.Fatalf("high-impact task approval = %+v", a)
			}
		}
		if a.Kind == state.ApprovalRelease {
			foundRelease = true
			if a.Actor != state.ActorHuman {
				t.Fatalf("release approval = %+v", a)
			}
		}
	}
	if !foundTask || !foundRelease {
		t.Fatalf("missing mandatory human approvals: task=%t release=%t", foundTask, foundRelease)
	}
}

func TestStrictApprovalPolicyRequiresHumanApprovalForEveryTask(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	opts := mockRunOptions(varRoot)
	opts.ApprovalPolicy = string(ApprovalPolicyStrict)
	st, err := eng.Run(context.Background(), opts)
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("run: err=%v status=%v", err, st)
	}
	if st.ApprovalPolicy != string(ApprovalPolicyStrict) {
		t.Fatalf("persisted approval policy = %q", st.ApprovalPolicy)
	}
	promptKinds := map[string]int{}
	for _, c := range prompter.approveCalls {
		promptKinds[c.Kind]++
	}
	if promptKinds[state.ApprovalDesign] != 1 || promptKinds[state.ApprovalPlan] != 1 || promptKinds[state.ApprovalRelease] != 1 || promptKinds[state.ApprovalTask] != 5 {
		t.Fatalf("prompt kinds = %v, want design=1 plan=1 task=5 release=1", promptKinds)
	}
	tasks := map[string]bool{}
	for _, a := range st.Approvals {
		if a.Policy != st.ApprovalPolicy || a.Actor != state.ActorHuman || a.Decision != state.DecisionApproved {
			t.Fatalf("strict approval = %+v", a)
		}
		if a.Kind == state.ApprovalTask {
			tasks[a.Task] = true
		}
	}
	for _, key := range []string{"requirements", "impl", "tests", "docs", "review"} {
		if !tasks[key] {
			t.Fatalf("strict policy missing task approval for %s: %+v", key, st.Approvals)
		}
	}
}

func TestStrictApprovalPolicyDisablesEmptyDiffSkipAndReuse(t *testing.T) {
	t.Parallel()
	t.Run("empty diff", func(t *testing.T) {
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
		opts := mockRunOptions(varRoot)
		opts.ApprovalPolicy = string(ApprovalPolicyStrict)
		st, err := eng.Run(context.Background(), opts)
		if err != nil || st.Status != state.StatusCompleted {
			t.Fatalf("run: err=%v status=%v", err, st)
		}
		if got := taskPrompts(prompter); got != 5 {
			t.Fatalf("strict task prompts = %d, want 5 including the empty-diff task", got)
		}
		if hasEvent(readEvents(t, varRoot, st.ID), state.EventApproval, "skipped") {
			t.Fatalf("strict policy skipped an approval checkpoint")
		}
		foundImpl := false
		for _, a := range st.Approvals {
			if a.Kind == state.ApprovalTask && a.Task == "impl" {
				foundImpl = true
				if a.Actor != state.ActorHuman || a.Policy != st.ApprovalPolicy {
					t.Fatalf("impl approval = %+v", a)
				}
			}
		}
		if !foundImpl {
			t.Fatalf("strict policy did not require approval for empty-diff impl")
		}
	})
	t.Run("reuse", func(t *testing.T) {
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
		opts := mockRunOptions(varRoot)
		opts.ApprovalPolicy = string(ApprovalPolicyStrict)
		st, err := eng.Run(context.Background(), opts)
		if err != nil || st.Status != state.StatusCompleted || st.PlanRevision != 2 {
			t.Fatalf("run: err=%v status=%v revision=%d", err, st.Status, st.PlanRevision)
		}
		var revisions []int
		for _, a := range st.Approvals {
			if a.Kind == state.ApprovalTask && a.Task == "tests" {
				if a.Actor != state.ActorHuman || a.Policy != st.ApprovalPolicy {
					t.Fatalf("strict reused or unpolicied approval: %+v", a)
				}
				revisions = append(revisions, a.Revision)
			}
		}
		if len(revisions) != 2 || revisions[0] != 1 || revisions[1] != 2 {
			t.Fatalf("strict task approval revisions = %v, want human decisions at revisions 1 and 2", revisions)
		}
		for _, e := range readEvents(t, varRoot, st.ID) {
			if e.Type == state.EventApproval && e.Detail["channel"] == "reuse" {
				t.Fatalf("strict policy reused a task approval")
			}
		}
	})
}

func TestBoundedAutonomousCannotBypassWriteScope(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			if err := os.WriteFile(filepath.Join(req.WorkspaceDir, "NOTES.md"), []byte("out of scope\n"), 0o644); err != nil {
				return provider.Response{}, err
			}
			return respWith(okResult("implemented out of scope"), req.Profile), nil
		}
		return std(ctx, req)
	}}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	opts := mockRunOptions(varRoot)
	opts.ApprovalPolicy = string(ApprovalPolicyBoundedAutonomous)
	st, err := eng.Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "out_of_scope") {
		t.Fatalf("out-of-scope error = %v", err)
	}
	if st == nil || st.Status != state.StatusFailed {
		t.Fatalf("status = %v, want failed", st)
	}
	impl := st.Task("impl")
	if impl == nil || impl.Status != state.TaskFailed || !impl.Unrecoverable {
		t.Fatalf("impl task = %+v, want unrecoverable policy failure", impl)
	}
	if got := len(prov.CallsFor("impl")); got != 1 {
		t.Fatalf("impl provider calls = %d, want 1 (policy failures are not retried)", got)
	}
	for _, a := range st.Approvals {
		if a.Kind == state.ApprovalTask && a.Task == "impl" {
			t.Fatalf("out-of-scope change was treated as an approval candidate: %+v", a)
		}
	}
	for _, c := range prompter.approveCalls {
		if c.Kind == state.ApprovalTask {
			t.Fatalf("out-of-scope change prompted for approval: %+v", c)
		}
	}
	if !hasEvent(readEvents(t, varRoot, st.ID), state.EventPolicy, "violation") {
		t.Fatalf("missing policy violation audit event")
	}
}

func TestBoundedAutonomousCannotBypassApplyAuthorizationOrStaleApprovals(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	nonTTY := &fakePrompter{interactive: false}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	opts := mockRunOptions(varRoot)
	opts.ApprovalPolicy = string(ApprovalPolicyBoundedAutonomous)
	st, err := eng.Run(context.Background(), opts)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("bounded workflow must await human release approval, got err=%v pending=%+v", err, st.Pending)
	}
	for _, kind := range []string{state.ApprovalDesign, state.ApprovalPlan} {
		found := false
		for _, a := range st.Approvals {
			if a.Kind == kind {
				found = true
				if a.Actor != state.ActorEngine || a.Policy != st.ApprovalPolicy || a.Decision != state.DecisionApproved {
					t.Fatalf("%s auto approval = %+v", kind, a)
				}
			}
		}
		if !found {
			t.Fatalf("missing %s auto approval", kind)
		}
	}
	if len(st.Approvals) != 2 {
		t.Fatalf("approvals before release = %d, want 2 auto approvals", len(st.Approvals))
	}
	if _, err := eng.Apply(st.ID); err == nil || !strings.Contains(err.Error(), "not completed") {
		t.Fatalf("apply bypassed pending release authorization: %v", err)
	}
	ws, err := workspace.Open(repo, varRoot, st.ID, st.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	commitWorkspaceChange(t, ws, "unreviewed change\n")
	if _, err := eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved)); !errors.Is(err, ErrApprovalStale) {
		t.Fatalf("stale bounded decision error = %v, want ErrApprovalStale", err)
	}
	loaded, err := state.NewStore(varRoot, st.ID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Approvals) != 2 {
		t.Fatalf("stale bounded approval was recorded: approvals=%d", len(loaded.Approvals))
	}
	if loaded.Pending == nil || loaded.Pending.DecisionRecorded || loaded.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("stale bounded approval changed pending state: %+v", loaded.Pending)
	}
}

func TestOperatorDecisionPersistsApprovalPolicyAndReleaseApply(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	nonTTY := &fakePrompter{interactive: false}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	opts := mockRunOptions(varRoot)
	opts.ApprovalPolicy = string(ApprovalPolicyBoundedAutonomous)
	st, err := eng.Run(context.Background(), opts)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalRelease {
		t.Fatalf("expected pending release approval, err=%v pending=%+v", err, st.Pending)
	}
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st, err = eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved))
	if err != nil {
		t.Fatalf("record release decision: %v", err)
	}
	var release *state.Approval
	for i := range st.Approvals {
		if st.Approvals[i].Kind == state.ApprovalRelease {
			release = &st.Approvals[i]
		}
	}
	if release == nil || release.Actor != state.ActorHuman || release.Policy != string(ApprovalPolicyBoundedAutonomous) || release.Decision != state.DecisionApproved {
		t.Fatalf("recorded release approval = %+v", release)
	}
	found := false
	for _, e := range readEvents(t, varRoot, st.ID) {
		if e.Type == state.EventApproval && e.Outcome == state.DecisionApproved && e.Detail["channel"] == "operator_command" {
			found = true
			if e.Detail["policy"] != string(ApprovalPolicyBoundedAutonomous) {
				t.Fatalf("operator decision event policy = %v", e.Detail["policy"])
			}
		}
	}
	if !found {
		t.Fatalf("missing operator decision approval event")
	}
	eng = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st, err = eng.Resume(context.Background(), st.ID)
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("resume after release approval: err=%v status=%v", err, st.Status)
	}
	if _, err := eng.Apply(st.ID); err != nil {
		t.Fatalf("apply after human release approval: %v", err)
	}
}
