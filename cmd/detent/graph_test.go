package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/state"
)

func TestGraphCommand(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st := state.NewState("wf-graph", "Build graph", "mock", state.OriginMock, now)
	st.Status = state.StatusRunning
	st.PlanRevision = 1
	st.ApprovalPolicy = "standard"
	st.Tasks = []state.TaskState{
		{Spec: state.TaskSpec{Key: "requirements", Title: "Requirements", Skill: "requirements"}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "planning", Title: "Planning", Skill: "planning", DependsOn: []string{"requirements"}}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "tests", Title: "Tests", Skill: "testing", DependsOn: []string{"planning"}}, Status: state.TaskPending, Revision: 1},
		{Spec: state.TaskSpec{Key: "audit", Title: "Audit", Skill: "review", DependsOn: []string{"planning"}}, Status: state.TaskPending, Revision: 1},
		{Spec: state.TaskSpec{Key: "release", Title: "Release", Skill: "release", DependsOn: []string{"tests", "audit"}}, Status: state.TaskPending, Revision: 1},
	}
	store := state.NewStore(filepath.Join(root, "var"), "wf-graph")
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	statePath := store.StatePath()
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	out, _, code := captureOutput(t, func() int {
		return run([]string{"graph", "wf-graph", "--format", "json"})
	})
	if code != 0 {
		t.Fatalf("graph json exit code = %d", code)
	}
	var g state.WorkflowGraph
	if err := json.Unmarshal([]byte(out), &g); err != nil {
		t.Fatalf("graph json: %v\n%s", err, out)
	}
	if g.Workflow.ID != "wf-graph" || g.Workflow.PlanRevision != 1 {
		t.Fatalf("graph workflow = %+v", g.Workflow)
	}
	if strings.Join(g.ReadyNow, ",") != "tests,audit" || strings.Join(g.ParallelReady, ",") != "tests,audit" {
		t.Fatalf("ready=%v parallel=%v", g.ReadyNow, g.ParallelReady)
	}
	if strings.Join(g.Joins, ",") != "release" {
		t.Fatalf("joins = %v", g.Joins)
	}

	out, _, code = captureOutput(t, func() int {
		return run([]string{"graph", "wf-graph"})
	})
	if code != 0 || !strings.HasPrefix(out, "flowchart TD\n") {
		t.Fatalf("graph mermaid exit=%d output=%q", code, out)
	}
	for _, want := range []string{"ready_now", "parallel_ready", "joins: release", "status=pending", "join x2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("mermaid missing %q:\n%s", want, out)
		}
	}

	after, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("graph command modified state.json")
	}

	for _, args := range [][]string{{"graph"}, {"graph", "wf-graph", "--format", "dot"}} {
		_, _, invalidCode := captureOutput(t, func() int { return run(args) })
		if invalidCode != 2 {
			t.Fatalf("%v exit code = %d, want 2", args, invalidCode)
		}
	}
	if _, _, missingCode := captureOutput(t, func() int { return run([]string{"graph", "missing-workflow"}) }); missingCode != 1 {
		t.Fatalf("missing workflow exit code = %d, want 1", missingCode)
	}
}
