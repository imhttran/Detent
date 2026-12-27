package workflow

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/imhttran/Detent/internal/state"
)

func TestPlanEventRecordsActiveTaskGraph(t *testing.T) {
	t.Parallel()
	s := newScn(t, standardPlan(2, 2))
	st, err := s.run()
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("run: err=%v status=%v", err, st.Status)
	}
	var plans []state.Event
	for _, e := range readEvents(t, s.varRoot, s.id) {
		if e.Type == state.EventPlan {
			plans = append(plans, e)
		}
	}
	if len(plans) != 1 {
		t.Fatalf("plan events = %d, want 1", len(plans))
	}
	raw, err := json.Marshal(plans[0].Detail)
	if err != nil {
		t.Fatal(err)
	}
	var detail struct {
		PlanRevision int `json:"plan_revision"`
		Tasks        []struct {
			Key        string   `json:"key"`
			Skill      string   `json:"skill"`
			DependsOn  []string `json:"depends_on"`
			Mutating   bool     `json:"mutating"`
			HighImpact bool     `json:"high_impact"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.PlanRevision != 1 {
		t.Fatalf("plan revision = %d, want 1", detail.PlanRevision)
	}
	byKey := map[string]int{}
	for i, task := range detail.Tasks {
		byKey[task.Key] = i
	}
	for _, seed := range []string{"requirements", "architecture", "planning"} {
		if _, ok := byKey[seed]; !ok {
			t.Fatalf("plan event missing seed task %q: %+v", seed, detail.Tasks)
		}
	}
	testsIdx, ok := byKey["tests"]
	if !ok {
		t.Fatalf("plan event missing tests task: %+v", detail.Tasks)
	}
	testsTask := detail.Tasks[testsIdx]
	if testsTask.Mutating || !slices.Equal(testsTask.DependsOn, []string{"impl"}) || testsTask.Skill != "testing" {
		t.Fatalf("tests task = %+v", testsTask)
	}
	implIdx, ok := byKey["impl"]
	if !ok {
		t.Fatalf("plan event missing impl task: %+v", detail.Tasks)
	}
	implTask := detail.Tasks[implIdx]
	if !implTask.Mutating || implTask.Skill != "implementation" {
		t.Fatalf("impl task = %+v", implTask)
	}
	if plans[0].Task != "" || plans[0].Outcome != "applied" {
		t.Fatalf("plan event identity = %+v", plans[0])
	}
	m := state.ComputeMetrics(readEvents(t, s.varRoot, s.id))
	if len(m.WorkflowDetails) != 1 {
		t.Fatalf("workflow details = %d, want 1", len(m.WorkflowDetails))
	}
	p := m.WorkflowDetails[0].Parallelism
	if len(p.TaskIntervals) == 0 || p.OpenIntervals != 0 {
		t.Fatalf("parallelism intervals = %d open = %d", len(p.TaskIntervals), p.OpenIntervals)
	}
	if p.EstimatedCriticalPathSeconds == nil || len(p.EstimatedCriticalPaths) != 1 || p.EstimatedCriticalPaths[0].PlanRevision != 1 {
		t.Fatalf("plan estimates = %+v", p)
	}
	if tasks := p.EstimatedCriticalPaths[0].Tasks; len(tasks) == 0 || tasks[len(tasks)-1] != "release" {
		t.Fatalf("estimated critical path = %v, want a path ending at release", tasks)
	}
}
