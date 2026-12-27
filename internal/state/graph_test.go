package state

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func graphTestTasks() []TaskState {
	return []TaskState{
		{Spec: TaskSpec{Key: "requirements", Title: "Requirements", Skill: "requirements"}},
		{Spec: TaskSpec{Key: "planning", Title: "Planning", Skill: "planning", DependsOn: []string{"requirements"}}},
	}
}

func completedSeeds() []TaskState {
	tasks := graphTestTasks()
	for i := range tasks {
		tasks[i].Status = TaskDone
		tasks[i].Revision = 1
		tasks[i].Attempts = 1
	}
	return tasks
}

func graphNodeByKey(t *testing.T, g WorkflowGraph, key string) GraphNode {
	t.Helper()
	for _, n := range g.Nodes {
		if n.Key == key {
			return n
		}
	}
	t.Fatalf("node %q not found in %+v", key, g.Nodes)
	return GraphNode{}
}

func TestBuildGraphBranchingParallelReadyAndJoins(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := NewState("wf-graph", "Build feature", "mock", OriginMock, now)
	st.Status = StatusRunning
	st.PlanRevision = 2
	st.ApprovalPolicy = "standard"
	st.Tasks = append(completedSeeds(),
		TaskState{Spec: TaskSpec{Key: "old", Title: "Old revision", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true}, Status: TaskDone, Revision: 1},
		TaskState{Spec: TaskSpec{Key: "impl", Title: "Implement SECRET | <b>bold</b> \"x\"", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true}, Status: TaskDone, Revision: 2, Attempts: 1},
		TaskState{Spec: TaskSpec{Key: "tests", Title: "Tests", Skill: "testing", DependsOn: []string{"impl"}}, Status: TaskPending, Revision: 2},
		TaskState{Spec: TaskSpec{Key: "audit", Title: "Audit", Skill: "review", DependsOn: []string{"impl"}}, Status: TaskPending, Revision: 2},
		TaskState{Spec: TaskSpec{Key: "docs", Title: "Docs", Skill: "documentation", DependsOn: []string{"impl"}, Mutating: true}, Status: TaskPending, Revision: 2},
		TaskState{Spec: TaskSpec{Key: "review", Title: "Review", Skill: "review", DependsOn: []string{"tests", "audit", "docs"}}, Status: TaskPending, Revision: 2},
	)
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") }
	g := BuildGraph(st, redact)

	if g.Workflow.PlanRevision != 2 || g.Workflow.Status != string(StatusRunning) {
		t.Fatalf("workflow = %+v", g.Workflow)
	}
	if got := strings.Join(g.ReadyNow, ","); got != "tests,audit,docs" {
		t.Fatalf("ready_now = %q, want tests,audit,docs", got)
	}
	if got := strings.Join(g.ParallelReady, ","); got != "tests,audit" {
		t.Fatalf("parallel_ready = %q, want tests,audit", got)
	}
	if got := strings.Join(g.Joins, ","); got != "review" {
		t.Fatalf("joins = %q, want review", got)
	}
	for _, n := range g.Nodes {
		if n.Key == "old" {
			t.Fatalf("stale replan task old must not be rendered: %+v", n)
		}
	}
	if n := graphNodeByKey(t, g, "impl"); n.Revision != 2 || n.Status != string(TaskDone) {
		t.Fatalf("impl node = %+v", n)
	}
	if n := graphNodeByKey(t, g, "tests"); !n.Ready || !n.ParallelReady || n.Revision != 2 {
		t.Fatalf("tests node = %+v", n)
	}
	if n := graphNodeByKey(t, g, "audit"); !n.Ready || !n.ParallelReady {
		t.Fatalf("audit node = %+v", n)
	}
	if n := graphNodeByKey(t, g, "docs"); !n.Ready || n.ParallelReady {
		t.Fatalf("mutating docs must be ready but not parallel-ready: %+v", n)
	}
	if n := graphNodeByKey(t, g, "review"); !n.Join || n.JoinSize != 3 || n.Ready {
		t.Fatalf("review join node = %+v", n)
	}
	wantEdges := map[string]bool{
		"planning->impl": true, "impl->tests": true, "impl->audit": true, "impl->docs": true,
		"tests->review": true, "audit->review": true, "docs->review": true,
	}
	for _, e := range g.Edges {
		delete(wantEdges, e.From+"->"+e.To)
	}
	if len(wantEdges) != 0 {
		t.Fatalf("missing edges: %v", wantEdges)
	}

	data, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "SECRET") {
		t.Fatalf("JSON leaks secret: %s", data)
	}
	mermaid := RenderGraphMermaid(g)
	for _, want := range []string{
		"flowchart TD",
		"%% ready_now (eligibility from persisted statuses; not observed execution): tests, audit, docs",
		"%% parallel_ready (read-only batch candidates; not observed concurrency): tests, audit",
		"%% joins: review",
		"status=done | rev=2",
		"join x3",
		"parallel-ready",
	} {
		if !strings.Contains(mermaid, want) {
			t.Fatalf("mermaid missing %q:\n%s", want, mermaid)
		}
	}
	if strings.Contains(mermaid, "checkpoint=") {
		t.Fatalf("unexpected checkpoint marker: %s", mermaid)
	}
	if strings.Contains(mermaid, "SECRET") || strings.Contains(mermaid, "<b>") || strings.Contains(mermaid, "<b>bold") {
		t.Fatalf("mermaid leaks or leaves markup active:\n%s", mermaid)
	}
	if !strings.Contains(mermaid, "&lt;b&gt;bold&lt;/b&gt;") || !strings.Contains(mermaid, "&quot;x&quot;") {
		t.Fatalf("mermaid did not escape dynamic title:\n%s", mermaid)
	}
	if strings.Contains(mermaid, "old:") {
		t.Fatalf("mermaid rendered stale replan task:\n%s", mermaid)
	}
}

func TestBuildGraphReplanAndFailedTask(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := NewState("wf-fail", "Build feature", "mock", OriginMock, now)
	st.Status = StatusFailed
	st.PlanRevision = 2
	st.ApprovalPolicy = "standard"
	st.Tasks = append(completedSeeds(),
		TaskState{Spec: TaskSpec{Key: "old", Title: "Old revision", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true}, Status: TaskDone, Revision: 1},
		TaskState{Spec: TaskSpec{Key: "impl", Title: "Implement", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true}, Status: TaskFailed, Revision: 2, Attempts: 2, LastError: "boom SECRET"},
		TaskState{Spec: TaskSpec{Key: "tests", Title: "Tests", Skill: "testing", DependsOn: []string{"impl"}}, Status: TaskPending, Revision: 2},
	)
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") }
	g := BuildGraph(st, redact)

	impl := graphNodeByKey(t, g, "impl")
	if impl.Status != string(TaskFailed) || impl.Error != "boom [REDACTED]" || impl.Revision != 2 || impl.Ready {
		t.Fatalf("failed impl node = %+v", impl)
	}
	tests := graphNodeByKey(t, g, "tests")
	if tests.DependencyReady || tests.Ready || tests.ParallelReady {
		t.Fatalf("dependent of failed task must not be ready: %+v", tests)
	}
	if len(g.ReadyNow) != 0 || len(g.ParallelReady) != 0 {
		t.Fatalf("failed workflow ready sets = %v / %v", g.ReadyNow, g.ParallelReady)
	}
	limitations := strings.Join(g.Limitations, " ")
	if !strings.Contains(limitations, "Plan revision 2") || !strings.Contains(limitations, "MOCK") {
		t.Fatalf("limitations = %v", g.Limitations)
	}
	data, _ := json.Marshal(g)
	mermaid := RenderGraphMermaid(g)
	for name, out := range map[string]string{"json": string(data), "mermaid": mermaid} {
		if strings.Contains(out, "SECRET") {
			t.Fatalf("%s leaks secret: %s", name, out)
		}
		if strings.Contains(out, `"old"`) || strings.Contains(out, "old: Old") {
			t.Fatalf("%s rendered stale replan task: %s", name, out)
		}
	}
	if !strings.Contains(mermaid, "status=failed") || !strings.Contains(mermaid, "error=boom [REDACTED]") {
		t.Fatalf("mermaid missing failed task details:\n%s", mermaid)
	}
}

func TestBuildGraphPendingApprovalPlanWithCandidatePlan(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := NewState("wf-plan", "Build feature", "mock", OriginMock, now)
	st.Status = StatusAwaitingHuman
	st.PlanRevision = 2
	st.ApprovalPolicy = "standard"
	st.Tasks = []TaskState{
		{Spec: TaskSpec{Key: "requirements", Title: "Requirements", Skill: "requirements"}, Status: TaskDone, Revision: 1},
		{Spec: TaskSpec{Key: "architecture", Title: "Architecture", Skill: "architecture", DependsOn: []string{"requirements"}}, Status: TaskDone, Revision: 1},
		{Spec: TaskSpec{Key: "planning", Title: "Planning", Skill: "planning", DependsOn: []string{"architecture"}}, Status: TaskRunning, Revision: 1, Attempts: 1},
	}
	st.CandidatePlan = []TaskSpec{
		{Key: "impl", Title: "Implement", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true, WriteScope: []string{"README.md"}},
		{Key: "tests", Title: "Tests", Skill: "testing", DependsOn: []string{"impl"}},
		{Key: "docs", Title: "Docs", Skill: "documentation", DependsOn: []string{"impl"}, Mutating: true, WriteScope: []string{"README.md"}},
		{Key: "review", Title: "Review", Skill: "review", DependsOn: []string{"tests", "docs"}},
	}
	st.Pending = &Pending{
		Kind: "approval", ApprovalKind: ApprovalPlan, Task: "planning", Revision: 2,
		Summary: "Approve SECRET plan", ApprovalToken: "TOKEN-SECRET", SubjectHash: "HASH-SECRET",
	}
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") }
	g := BuildGraph(st, redact)

	if g.Pending == nil || g.Pending.Kind != "approval" || g.Pending.ApprovalKind != ApprovalPlan || g.Pending.Task != "planning" || g.Pending.Revision != 2 || g.Pending.Summary != "Approve [REDACTED] plan" {
		t.Fatalf("pending = %+v", g.Pending)
	}
	if n := graphNodeByKey(t, g, "planning"); n.PendingCheckpoint != "approval/plan@r2" {
		t.Fatalf("planning checkpoint = %+v", n)
	}
	for _, key := range []string{"impl", "tests", "docs", "review"} {
		n := graphNodeByKey(t, g, key)
		if !n.Candidate || n.Status != string(TaskPending) || n.Revision != 2 || n.Ready || n.ParallelReady {
			t.Fatalf("candidate node %s = %+v", key, n)
		}
	}
	if len(g.ReadyNow) != 0 || len(g.ParallelReady) != 0 {
		t.Fatalf("pending plan approval must not report ready tasks: %v / %v", g.ReadyNow, g.ParallelReady)
	}
	if got := strings.Join(g.Joins, ","); got != "review" {
		t.Fatalf("candidate joins = %q", got)
	}
	limitations := strings.Join(g.Limitations, " ")
	if !strings.Contains(limitations, "Candidate plan tasks are validated but awaiting plan approval") || !strings.Contains(limitations, "pending approval or clarification checkpoint") {
		t.Fatalf("candidate limitations = %v", g.Limitations)
	}
	data, _ := json.Marshal(g)
	mermaid := RenderGraphMermaid(g)
	for name, out := range map[string]string{"json": string(data), "mermaid": mermaid} {
		for _, bad := range []string{"SECRET", "TOKEN-SECRET", "HASH-SECRET", "ApprovalToken", "SubjectHash"} {
			if strings.Contains(out, bad) {
				t.Fatalf("%s leaks %q: %s", name, bad, out)
			}
		}
	}
	if !strings.Contains(mermaid, "candidate") || !strings.Contains(mermaid, "checkpoint=approval/plan@r2") {
		t.Fatalf("mermaid missing candidate/checkpoint markers:\n%s", mermaid)
	}
}

func TestBuildGraphPendingClarificationBlocksDispatch(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := NewState("wf-clar", "Build feature", "mock", OriginMock, now)
	st.Status = StatusAwaitingHuman
	st.PlanRevision = 1
	st.ApprovalPolicy = "standard"
	st.Tasks = append(completedSeeds(),
		TaskState{Spec: TaskSpec{Key: "impl", Title: "Implement", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true}, Status: TaskPending, Revision: 1},
	)
	st.Pending = &Pending{
		Kind: "clarification", Task: "impl", Revision: 1, Round: 2,
		Summary: "clarification required SECRET", ClarificationToken: "CLAR-SECRET",
		Questions: []string{"Which SECRET?"},
	}
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") }
	g := BuildGraph(st, redact)

	if g.Pending == nil || g.Pending.Kind != "clarification" || g.Pending.Round != 2 || g.Pending.Revision != 1 || g.Pending.Summary != "clarification required [REDACTED]" {
		t.Fatalf("pending = %+v", g.Pending)
	}
	impl := graphNodeByKey(t, g, "impl")
	if impl.DependencyReady != true || impl.Ready || impl.ParallelReady || impl.PendingCheckpoint != "clarification/round-2@r1" {
		t.Fatalf("impl node = %+v", impl)
	}
	if len(g.ReadyNow) != 0 || len(g.ParallelReady) != 0 {
		t.Fatalf("pending clarification must block ready sets: %v / %v", g.ReadyNow, g.ParallelReady)
	}
	data, _ := json.Marshal(g)
	mermaid := RenderGraphMermaid(g)
	for name, out := range map[string]string{"json": string(data), "mermaid": mermaid} {
		for _, bad := range []string{"SECRET", "CLAR-SECRET", "Which"} {
			if strings.Contains(out, bad) {
				t.Fatalf("%s leaks %q: %s", name, bad, out)
			}
		}
	}
	if !strings.Contains(mermaid, "checkpoint=clarification/round-2@r1") {
		t.Fatalf("mermaid missing clarification marker:\n%s", mermaid)
	}
}

func TestBuildGraphParallelReadyPolicyAndHighImpact(t *testing.T) {
	build := func(policy string) WorkflowGraph {
		now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
		st := NewState("wf-policy", "Build feature", "mock", OriginMock, now)
		st.Status = StatusRunning
		st.PlanRevision = 1
		st.ApprovalPolicy = policy
		st.Tasks = append(completedSeeds(),
			TaskState{Spec: TaskSpec{Key: "impl", Title: "Impl", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true}, Status: TaskDone, Revision: 1},
			TaskState{Spec: TaskSpec{Key: "tests", Title: "Tests", Skill: "testing", DependsOn: []string{"impl"}}, Status: TaskPending, Revision: 1},
			TaskState{Spec: TaskSpec{Key: "audit", Title: "Audit", Skill: "review", DependsOn: []string{"impl"}}, Status: TaskPending, Revision: 1},
			TaskState{Spec: TaskSpec{Key: "high", Title: "High impact", Skill: "review", DependsOn: []string{"impl"}, HighImpact: true}, Status: TaskPending, Revision: 1},
		)
		return BuildGraph(st, nil)
	}
	cases := []struct {
		policy string
		want   string
	}{
		{"", "tests,audit"},
		{"standard", "tests,audit"},
		{"bounded_autonomous", "tests,audit"},
		{"strict", ""},
		{"unknown-policy", ""},
	}
	for _, tc := range cases {
		t.Run(tc.policy, func(t *testing.T) {
			g := build(tc.policy)
			if got := strings.Join(g.ParallelReady, ","); got != tc.want {
				t.Fatalf("parallel_ready = %q, want %q", got, tc.want)
			}
			for _, key := range []string{"tests", "audit", "high"} {
				if n := graphNodeByKey(t, g, key); !n.Ready {
					t.Fatalf("%s should be ready_now under policy %q: %+v", key, tc.policy, n)
				}
			}
			if n := graphNodeByKey(t, g, "high"); n.ParallelReady {
				t.Fatalf("high-impact task must never be parallel-ready: %+v", n)
			}
		})
	}
}

func TestRenderGraphMermaidEscapesUntrustedText(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := NewState("wf-evil", "request", "mock", OriginMock, now)
	st.Status = StatusRunning
	st.PlanRevision = 1
	st.Tasks = append(completedSeeds(),
		TaskState{Spec: TaskSpec{Key: "impl", Title: "Impl <script>\"SECRET\"\nline", Skill: "implementation", DependsOn: []string{"planning"}, Mutating: true}, Status: TaskFailed, Revision: 1, LastError: "error </b>\x1b\u202e SECRET"},
	)
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") }
	g := BuildGraph(st, redact)
	mermaid := RenderGraphMermaid(g)
	data, _ := json.Marshal(g)
	for name, out := range map[string]string{"mermaid": mermaid, "json": string(data)} {
		for _, bad := range []string{"SECRET", "\x1b", "\u202e", "<script>", "</b>"} {
			if strings.Contains(out, bad) {
				t.Fatalf("%s contains %q: %q", name, bad, out)
			}
		}
	}
	for _, want := range []string{"&lt;script&gt;", "&quot;", `\u001B`, `\u202E`} {
		if !strings.Contains(mermaid, want) {
			t.Fatalf("mermaid missing escape %q:\n%s", want, mermaid)
		}
	}
	if strings.Contains(mermaid, "Impl <script>") {
		t.Fatalf("mermaid label not quoted/escaped:\n%s", mermaid)
	}
}

func TestBuildGraphStoppedWorkflowDoesNotImplyReady(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := NewState("wf-stop", "Build feature", "mock", OriginMock, now)
	st.Status = StatusStopped
	st.PlanRevision = 1
	st.ApprovalPolicy = "standard"
	st.Tasks = append(completedSeeds(),
		TaskState{Spec: TaskSpec{Key: "tests", Title: "Tests", Skill: "testing", DependsOn: []string{"planning"}}, Status: TaskPending, Revision: 1},
	)
	g := BuildGraph(st, nil)
	n := graphNodeByKey(t, g, "tests")
	if !n.DependencyReady || n.Ready || n.ParallelReady {
		t.Fatalf("stopped workflow tests node = %+v", n)
	}
	if len(g.ReadyNow) != 0 || len(g.ParallelReady) != 0 {
		t.Fatalf("stopped workflow ready sets = %v / %v", g.ReadyNow, g.ParallelReady)
	}
	if !strings.Contains(strings.Join(g.Limitations, " "), "Workflow status is stopped") {
		t.Fatalf("limitations = %v", g.Limitations)
	}
}

func TestBuildGraphSeedGatingBlocksPlannedTasks(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := NewState("wf-seed", "Build feature", "mock", OriginMock, now)
	st.Status = StatusRunning
	st.PlanRevision = 1
	st.ApprovalPolicy = "standard"
	st.Tasks = []TaskState{
		{Spec: TaskSpec{Key: "requirements", Title: "Requirements", Skill: "requirements"}, Status: TaskDone, Revision: 1},
		{Spec: TaskSpec{Key: "planning", Title: "Planning", Skill: "planning", DependsOn: []string{"requirements"}}, Status: TaskPending, Revision: 1},
		{Spec: TaskSpec{Key: "impl", Title: "Impl", Skill: "implementation", DependsOn: []string{"requirements"}, Mutating: true}, Status: TaskPending, Revision: 1},
	}
	g := BuildGraph(st, nil)
	impl := graphNodeByKey(t, g, "impl")
	if impl.DependencyReady || impl.Ready || impl.ParallelReady {
		t.Fatalf("planned task must stay blocked while a seed stage is incomplete: %+v", impl)
	}
	if len(g.ReadyNow) != 1 || g.ReadyNow[0] != "planning" || len(g.ParallelReady) != 1 || g.ParallelReady[0] != "planning" {
		t.Fatalf("only the ready seed task may be listed: ready=%v parallel=%v", g.ReadyNow, g.ParallelReady)
	}
}

func TestPendingCheckpointLabelKinds(t *testing.T) {
	cases := []struct {
		name    string
		pending *Pending
		want    string
	}{
		{"nil", nil, ""},
		{"approval plan", &Pending{Kind: "approval", ApprovalKind: ApprovalPlan, Revision: 2}, "approval/plan@r2"},
		{"approval task", &Pending{Kind: "approval", ApprovalKind: ApprovalTask, Revision: 1}, "approval/task@r1"},
		{"clarification", &Pending{Kind: "clarification", Revision: 1, Round: 2}, "clarification/round-2@r1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pendingCheckpointLabel(tc.pending); got != tc.want {
				t.Fatalf("label = %q, want %q", got, tc.want)
			}
		})
	}
}
