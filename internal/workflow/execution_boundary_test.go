package workflow

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

type boundaryTestClock struct {
	mu       sync.Mutex
	now      time.Time
	armed    bool
	captured chan struct{}
}

func (c *boundaryTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.armed {
		c.armed = false
		close(c.captured)
	}
	return c.now
}

func (c *boundaryTestClock) Arm(at time.Time) {
	c.mu.Lock()
	c.now = at
	c.armed = true
	c.mu.Unlock()
}

func (c *boundaryTestClock) Set(at time.Time) {
	c.mu.Lock()
	c.now = at
	c.mu.Unlock()
}

func parallelExecutionPlan() []state.TaskSpec {
	return []state.TaskSpec{
		{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement", DependsOn: []string{}, Mutating: true, WriteScope: []string{"README.md"}, MaxAttempts: 2},
		{Key: "tests-a", Title: "Tests A", Skill: "testing", Objective: "Test A", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "tests-b", Title: "Tests B", Skill: "testing", Objective: "Test B", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "review", Title: "Review", Skill: "review", Objective: "Review", DependsOn: []string{"tests-a", "tests-b"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "docs", Title: "Docs", Skill: "documentation", Objective: "Document", DependsOn: []string{"review"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "release", Title: "Release", Skill: "release", Objective: "Release", DependsOn: []string{"docs", "review"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
	}
}

// TestParallelBatchRecordsExecutionBoundariesBeforeBarrier exercises the
// production batch ordering: two parallel attempts finish 99 seconds apart,
// but their completion events are processed only after the batch barrier.
func TestParallelBatchRecordsExecutionBoundariesBeforeBarrier(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	captured := make(chan struct{})
	clock := &boundaryTestClock{now: t0, captured: captured}
	bEntered := make(chan struct{})
	plan := parallelExecutionPlan()
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		switch req.TaskKey {
		case "tests-a":
			resp, err := std(ctx, req)
			<-bEntered
			clock.Arm(t0.Add(1 * time.Second))
			return resp, err
		case "tests-b":
			resp, err := std(ctx, req)
			close(bEntered)
			<-captured
			clock.Set(t0.Add(100 * time.Second))
			return resp, err
		case "docs":
			return respWith(okResult("documentation updated"), req.Profile), nil
		default:
			return std(ctx, req)
		}
	}}
	varRoot := t.TempDir()
	eng := newTestEngine(t, setupRepo(t), varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	eng.Clock = clock.Now
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("run: err=%v status=%v", err, st.Status)
	}
	evs := readEvents(t, varRoot, st.ID)
	var aEnd, bEnd, aCompleted time.Time
	for _, e := range evs {
		switch {
		case e.Task == "tests-a" && e.Type == state.EventTaskExecutionEnded:
			aEnd = e.Time
		case e.Task == "tests-b" && e.Type == state.EventTaskExecutionEnded:
			bEnd = e.Time
		case e.Task == "tests-a" && e.Type == state.EventTaskCompleted:
			aCompleted = e.Time
		}
	}
	if !aEnd.Equal(t0.Add(time.Second)) || !bEnd.Equal(t0.Add(100*time.Second)) {
		t.Fatalf("execution boundaries tests-a=%v tests-b=%v, want %v and %v", aEnd, bEnd, t0.Add(time.Second), t0.Add(100*time.Second))
	}
	if !aCompleted.Equal(t0.Add(100 * time.Second)) {
		t.Fatalf("task_completed time = %v, want post-barrier %v", aCompleted, t0.Add(100*time.Second))
	}
	p := state.ComputeMetrics(evs).WorkflowDetails[0].Parallelism
	if len(p.TaskIntervals) == 0 || p.PeakConcurrency != 2 {
		t.Fatalf("parallelism = %+v", p)
	}
	if p.TaskSeconds < 100.999 || p.TaskSeconds > 101.001 {
		t.Fatalf("task_seconds = %v, want ~101", p.TaskSeconds)
	}
	if p.BusySeconds < 99.999 || p.BusySeconds > 100.001 || p.OverlapSeconds < 0.999 || p.OverlapSeconds > 1.001 {
		t.Fatalf("busy=%v overlap=%v, want ~100 and ~1", p.BusySeconds, p.OverlapSeconds)
	}
	if p.EstimatedSavingsSeconds < 0.999 || p.EstimatedSavingsSeconds > 1.001 {
		t.Fatalf("estimated_savings_seconds = %v, want ~1", p.EstimatedSavingsSeconds)
	}
	if p.EstimatedCriticalPathSeconds == nil || *p.EstimatedCriticalPathSeconds < 99.999 || *p.EstimatedCriticalPathSeconds > 100.001 {
		t.Fatalf("estimated_critical_path_seconds = %v, want ~100", p.EstimatedCriticalPathSeconds)
	}
	if len(p.EstimatedCriticalPaths) != 1 || !slices.Equal(p.EstimatedCriticalPaths[0].Tasks, []string{"impl", "tests-b", "review", "docs", "release"}) {
		t.Fatalf("estimated critical paths = %+v", p.EstimatedCriticalPaths)
	}
}

func TestExecutionBoundaryExcludesPostExecutionVerification(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			clock.Advance(5 * time.Second)
		}
		return std(ctx, req)
	}}
	verificationStep := func() (workspace.Result, error) {
		clock.Advance(100 * time.Second)
		return workspace.Result{ExitCode: 0}, nil
	}
	fv := &fakeVerifier{formatFn: verificationStep, verifyTaskFn: verificationStep}
	varRoot := t.TempDir()
	eng := newTestEngine(t, setupRepo(t), varRoot, prov, fv, &fakePrompter{interactive: true}, false)
	eng.Clock = clock.Now
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil || st.Status != state.StatusCompleted {
		t.Fatalf("run: err=%v status=%v", err, st.Status)
	}
	evs := readEvents(t, varRoot, st.ID)
	var ended, completed time.Time
	for _, e := range evs {
		if e.Task != "impl" {
			continue
		}
		switch e.Type {
		case state.EventTaskExecutionEnded:
			ended = e.Time
		case state.EventTaskCompleted:
			completed = e.Time
		}
	}
	if !ended.Equal(t0.Add(5 * time.Second)) {
		t.Fatalf("impl execution boundary = %v, want %v", ended, t0.Add(5*time.Second))
	}
	if !completed.After(ended) {
		t.Fatalf("impl task_completed = %v, want after execution boundary %v", completed, ended)
	}
	p := state.ComputeMetrics(evs).WorkflowDetails[0].Parallelism
	found := false
	for _, iv := range p.TaskIntervals {
		if iv.Task == "impl" && iv.Revision == 1 && iv.Attempt == 1 {
			found = true
			if iv.Seconds < 4.999 || iv.Seconds > 5.001 {
				t.Fatalf("impl interval seconds = %v, want ~5", iv.Seconds)
			}
		}
	}
	if !found {
		t.Fatalf("impl interval missing from %+v", p.TaskIntervals)
	}
}
