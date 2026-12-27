package state

import (
	"math"
	"slices"
	"testing"
	"time"
)

func parallelAt(base time.Time, sec int) time.Time {
	return base.Add(time.Duration(sec) * time.Second)
}

func parallelPlanTask(key string, deps []string, mutating bool) map[string]any {
	if deps == nil {
		deps = []string{}
	}
	return map[string]any{
		"key": key, "skill": "implementation", "depends_on": deps,
		"mutating": mutating, "high_impact": false,
	}
}

func parallelPlanEvent(seq int64, at time.Time, workflow string, revision int, tasks ...map[string]any) Event {
	return Event{
		Seq: seq, Time: at, Workflow: workflow, Type: EventPlan, Outcome: "applied",
		Detail: map[string]any{"plan_revision": revision, "tasks": tasks},
	}
}

func parallelTaskStart(seq int64, at time.Time, workflow, task string, attempt, revision int) Event {
	return Event{
		Seq: seq, Time: at, Workflow: workflow, Task: task, Attempt: attempt, Type: EventTaskStarted,
		Outcome: "started", Detail: map[string]any{"plan_revision": revision},
	}
}

func assertFloat(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func assertFloatPtr(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, want)
	}
	assertFloat(t, name, *got, want)
}

func TestMetricsParallelSiblingsAndCriticalPath(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		parallelPlanEvent(1, at(0), "w1", 1,
			parallelPlanTask("a", nil, false),
			parallelPlanTask("b", nil, false),
			parallelPlanTask("c", []string{"a", "b"}, false)),
		parallelTaskStart(2, at(0), "w1", "a", 1, 1),
		parallelTaskStart(3, at(0), "w1", "b", 1, 1),
		{Seq: 4, Time: at(10), Workflow: "w1", Task: "a", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 5, Time: at(10), Workflow: "w1", Task: "b", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		parallelTaskStart(6, at(10), "w1", "c", 1, 1),
		{Seq: 7, Time: at(15), Workflow: "w1", Task: "c", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 8, Time: at(15), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
	if len(p.TaskIntervals) != 3 {
		t.Fatalf("intervals = %+v", p.TaskIntervals)
	}
	for i, want := range []struct {
		task    string
		seconds float64
	}{{"a", 10}, {"b", 10}, {"c", 5}} {
		iv := p.TaskIntervals[i]
		if iv.Task != want.task || iv.Revision != 1 || iv.Attempt != 1 {
			t.Fatalf("interval %d = %+v, want task %s rev 1 attempt 1", i, iv, want.task)
		}
		assertFloat(t, "interval seconds", iv.Seconds, want.seconds)
	}
	assertFloat(t, "task_seconds", p.TaskSeconds, 25)
	assertFloat(t, "busy_seconds", p.BusySeconds, 15)
	assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 15)
	assertFloat(t, "overlap_seconds", p.OverlapSeconds, 10)
	assertFloat(t, "estimated_savings_seconds", p.EstimatedSavingsSeconds, 10)
	if p.PeakConcurrency != 2 {
		t.Fatalf("peak_concurrency = %d, want 2", p.PeakConcurrency)
	}
	assertFloatPtr(t, "average_concurrency", p.AverageConcurrency, 25.0/15.0)
	assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 15)
	if len(p.EstimatedCriticalPaths) != 1 || p.EstimatedCriticalPaths[0].PlanRevision != 1 ||
		!slices.Equal(p.EstimatedCriticalPaths[0].Tasks, []string{"a", "c"}) {
		t.Fatalf("estimated critical paths = %+v", p.EstimatedCriticalPaths)
	}
	assertFloat(t, "critical path seconds", p.EstimatedCriticalPaths[0].EstimatedSeconds, 15)
	assertFloatPtr(t, "estimated_potential_parallelism", p.EstimatedPotentialParallelism, 25.0/15.0)
	assertFloatPtr(t, "estimated_potential_savings_seconds", p.EstimatedPotentialSavings, 10)
	if p.OpenIntervals != 0 {
		t.Fatalf("open_intervals = %d", p.OpenIntervals)
	}
}

func TestMetricsSerializedWrites(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		parallelPlanEvent(1, at(0), "w1", 1,
			parallelPlanTask("writa", nil, true),
			parallelPlanTask("writb", nil, true),
			parallelPlanTask("release", []string{"writa", "writb"}, false)),
		parallelTaskStart(2, at(0), "w1", "writa", 1, 1),
		{Seq: 3, Time: at(10), Workflow: "w1", Task: "writa", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		parallelTaskStart(4, at(10), "w1", "writb", 1, 1),
		{Seq: 5, Time: at(20), Workflow: "w1", Task: "writb", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 6, Time: at(20), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
	assertFloat(t, "task_seconds", p.TaskSeconds, 20)
	assertFloat(t, "busy_seconds", p.BusySeconds, 20)
	assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 20)
	assertFloat(t, "overlap_seconds", p.OverlapSeconds, 0)
	assertFloat(t, "estimated_savings_seconds", p.EstimatedSavingsSeconds, 0)
	if p.PeakConcurrency != 1 {
		t.Fatalf("peak_concurrency = %d, want 1", p.PeakConcurrency)
	}
	assertFloatPtr(t, "average_concurrency", p.AverageConcurrency, 1)
	// The dependency graph alone permits the writes to overlap, but the engine
	// serializes them; the estimate is reported separately from observed overlap.
	assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 10)
	assertFloatPtr(t, "estimated_potential_parallelism", p.EstimatedPotentialParallelism, 2)
	if len(p.EstimatedCriticalPaths) != 1 || !slices.Equal(p.EstimatedCriticalPaths[0].Tasks, []string{"writa", "release"}) {
		t.Fatalf("estimated critical paths = %+v", p.EstimatedCriticalPaths)
	}
}

func TestMetricsRetriesSplitTaskIntervals(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		parallelPlanEvent(1, at(0), "w1", 1,
			parallelPlanTask("t", nil, false),
			parallelPlanTask("release", []string{"t"}, false)),
		parallelTaskStart(2, at(0), "w1", "t", 1, 1),
		{Seq: 3, Time: at(4), Workflow: "w1", Task: "t", Attempt: 1, Type: EventRetry, Outcome: "scheduled"},
		parallelTaskStart(4, at(5), "w1", "t", 2, 1),
		{Seq: 5, Time: at(12), Workflow: "w1", Task: "t", Attempt: 2, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 6, Time: at(12), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
	if len(p.TaskIntervals) != 2 {
		t.Fatalf("intervals = %+v", p.TaskIntervals)
	}
	if p.TaskIntervals[0].Attempt != 1 || p.TaskIntervals[1].Attempt != 2 {
		t.Fatalf("intervals = %+v", p.TaskIntervals)
	}
	assertFloat(t, "attempt 1 seconds", p.TaskIntervals[0].Seconds, 4)
	assertFloat(t, "attempt 2 seconds", p.TaskIntervals[1].Seconds, 7)
	assertFloat(t, "task_seconds", p.TaskSeconds, 11)
	assertFloat(t, "busy_seconds", p.BusySeconds, 11)
	assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 12)
	assertFloat(t, "overlap_seconds", p.OverlapSeconds, 0)
	if p.PeakConcurrency != 1 {
		t.Fatalf("peak_concurrency = %d, want 1", p.PeakConcurrency)
	}
	assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 11)
	assertFloatPtr(t, "estimated_potential_parallelism", p.EstimatedPotentialParallelism, 1)
}

func TestMetricsReplanEstimatesAndClosesOpenAttempt(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		parallelPlanEvent(1, at(0), "w1", 1,
			parallelPlanTask("impl", nil, true),
			parallelPlanTask("tests", nil, false),
			parallelPlanTask("review", []string{"impl"}, false),
			parallelPlanTask("release", []string{"tests", "review"}, false)),
		parallelTaskStart(2, at(0), "w1", "impl", 1, 1),
		{Seq: 3, Time: at(10), Workflow: "w1", Task: "impl", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		parallelTaskStart(4, at(10), "w1", "tests", 1, 1),
		parallelTaskStart(5, at(10), "w1", "review", 1, 1),
		{Seq: 6, Time: at(15), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "CHANGES_REQUIRED"},
		{Seq: 7, Time: at(15), Workflow: "w1", Task: "review", Attempt: 1, Type: EventReplan, Outcome: "scheduled",
			Detail: map[string]any{"reason": "review_changes_required", "from_revision": 1, "to_revision": 2}},
		parallelPlanEvent(8, at(16), "w1", 2,
			parallelPlanTask("impl", nil, true),
			parallelPlanTask("tests", nil, false),
			parallelPlanTask("review", []string{"impl"}, false),
			parallelPlanTask("release", []string{"tests", "review"}, false)),
		parallelTaskStart(9, at(16), "w1", "review", 1, 2),
		{Seq: 10, Time: at(21), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "APPROVED"},
		parallelTaskStart(11, at(21), "w1", "release", 1, 2),
		{Seq: 12, Time: at(22), Workflow: "w1", Task: "release", Attempt: 1, Type: EventTaskCompleted, Outcome: "READY"},
		{Seq: 13, Time: at(22), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
	if p.OpenIntervals != 0 {
		t.Fatalf("open_intervals = %d, want 0 (replan closes the abandoned attempt)", p.OpenIntervals)
	}
	if len(p.TaskIntervals) != 5 {
		t.Fatalf("intervals = %+v", p.TaskIntervals)
	}
	tests := p.TaskIntervals[2]
	if tests.Task != "tests" || tests.Revision != 1 || tests.Attempt != 1 {
		t.Fatalf("tests interval = %+v", tests)
	}
	assertFloat(t, "replan-closed interval seconds", tests.Seconds, 5)
	assertFloat(t, "task_seconds", p.TaskSeconds, 26)
	assertFloat(t, "busy_seconds", p.BusySeconds, 21)
	assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 22)
	assertFloat(t, "overlap_seconds", p.OverlapSeconds, 5)
	if p.PeakConcurrency != 2 {
		t.Fatalf("peak_concurrency = %d, want 2", p.PeakConcurrency)
	}
	assertFloat(t, "estimated_savings_seconds", p.EstimatedSavingsSeconds, 5)
	assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 21)
	if len(p.EstimatedCriticalPaths) != 2 {
		t.Fatalf("estimated critical paths = %+v", p.EstimatedCriticalPaths)
	}
	if p.EstimatedCriticalPaths[0].PlanRevision != 1 || !slices.Equal(p.EstimatedCriticalPaths[0].Tasks, []string{"impl", "review", "release"}) {
		t.Fatalf("revision 1 critical path = %+v", p.EstimatedCriticalPaths[0])
	}
	assertFloat(t, "revision 1 critical path seconds", p.EstimatedCriticalPaths[0].EstimatedSeconds, 15)
	if p.EstimatedCriticalPaths[1].PlanRevision != 2 || !slices.Equal(p.EstimatedCriticalPaths[1].Tasks, []string{"impl", "review", "release"}) {
		t.Fatalf("revision 2 critical path = %+v", p.EstimatedCriticalPaths[1])
	}
	assertFloat(t, "revision 2 critical path seconds", p.EstimatedCriticalPaths[1].EstimatedSeconds, 6)
	assertFloatPtr(t, "estimated_potential_parallelism", p.EstimatedPotentialParallelism, 26.0/21.0)
}

func TestMetricsInterruptedTasksCloseAtStopAndCrashOpenStaysOpen(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		events := []Event{
			parallelPlanEvent(1, at(0), "w1", 1, parallelPlanTask("a", nil, false), parallelPlanTask("b", nil, false)),
			parallelTaskStart(2, at(0), "w1", "a", 1, 1),
			parallelTaskStart(3, at(1), "w1", "b", 1, 1),
			{Seq: 4, Time: at(5), Workflow: "w1", Type: EventWorkflowStopped, Outcome: "stopped"},
		}
		p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
		if p.OpenIntervals != 0 || len(p.TaskIntervals) != 2 {
			t.Fatalf("intervals = %+v open = %d", p.TaskIntervals, p.OpenIntervals)
		}
		assertFloat(t, "task_seconds", p.TaskSeconds, 9)
		assertFloat(t, "busy_seconds", p.BusySeconds, 5)
		assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 5)
		assertFloat(t, "overlap_seconds", p.OverlapSeconds, 4)
		if p.PeakConcurrency != 2 {
			t.Fatalf("peak_concurrency = %d, want 2", p.PeakConcurrency)
		}
		assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 5)
		if len(p.EstimatedCriticalPaths) != 1 || !slices.Equal(p.EstimatedCriticalPaths[0].Tasks, []string{"a"}) {
			t.Fatalf("estimated critical paths = %+v", p.EstimatedCriticalPaths)
		}
	})
	t.Run("open", func(t *testing.T) {
		t.Parallel()
		events := []Event{
			parallelPlanEvent(1, at(0), "w1", 1, parallelPlanTask("a", nil, false)),
			parallelTaskStart(2, at(0), "w1", "a", 1, 1),
		}
		p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
		if p.OpenIntervals != 1 || len(p.TaskIntervals) != 0 {
			t.Fatalf("intervals = %+v open = %d", p.TaskIntervals, p.OpenIntervals)
		}
		assertFloat(t, "task_seconds", p.TaskSeconds, 0)
		assertFloat(t, "busy_seconds", p.BusySeconds, 0)
		assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 0)
		if p.PeakConcurrency != 0 || p.AverageConcurrency != nil {
			t.Fatalf("peak=%d average=%v", p.PeakConcurrency, p.AverageConcurrency)
		}
		assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 0)
		if p.EstimatedPotentialParallelism != nil || p.EstimatedPotentialSavings != nil {
			t.Fatalf("potential estimates = %v %v", p.EstimatedPotentialParallelism, p.EstimatedPotentialSavings)
		}
	})
}

func TestMetricsApprovalWaitEndsTaskInterval(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		parallelPlanEvent(1, at(0), "w1", 1, parallelPlanTask("a", nil, false)),
		parallelTaskStart(2, at(0), "w1", "a", 1, 1),
		{Seq: 3, Time: at(5), Workflow: "w1", Task: "a", Attempt: 1, Type: EventApproval, Outcome: "requested"},
		{Seq: 4, Time: at(8), Workflow: "w1", Task: "a", Attempt: 1, Type: EventApproval, Outcome: "approved"},
		{Seq: 5, Time: at(8), Workflow: "w1", Task: "a", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 6, Time: at(8), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
	if len(p.TaskIntervals) != 1 {
		t.Fatalf("intervals = %+v", p.TaskIntervals)
	}
	if got := p.TaskIntervals[0].EndedAt; !got.Equal(at(5)) {
		t.Fatalf("interval ended at %v, want %v (approval wait excluded)", got, at(5))
	}
	assertFloat(t, "task_seconds", p.TaskSeconds, 5)
	assertFloat(t, "busy_seconds", p.BusySeconds, 5)
	assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 5)
}

func TestMetricsParallelismWithoutPlanEvent(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		{Seq: 1, Time: at(0), Workflow: "w1", Task: "a", Attempt: 1, Type: EventTaskStarted, Outcome: "started"},
		{Seq: 2, Time: at(0), Workflow: "w1", Task: "b", Attempt: 1, Type: EventTaskStarted, Outcome: "started"},
		{Seq: 3, Time: at(10), Workflow: "w1", Task: "a", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 4, Time: at(10), Workflow: "w1", Task: "b", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 5, Time: at(10), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
	assertFloat(t, "task_seconds", p.TaskSeconds, 20)
	assertFloat(t, "overlap_seconds", p.OverlapSeconds, 10)
	if p.PeakConcurrency != 2 {
		t.Fatalf("peak_concurrency = %d, want 2", p.PeakConcurrency)
	}
	if p.EstimatedCriticalPathSeconds != nil || p.EstimatedPotentialParallelism != nil || p.EstimatedPotentialSavings != nil || len(p.EstimatedCriticalPaths) != 0 {
		t.Fatalf("estimates without a plan event = %+v", p)
	}
}

func TestMetricsParallelismAggregate(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		parallelPlanEvent(1, at(0), "w1", 1, parallelPlanTask("a", nil, false)),
		parallelTaskStart(2, at(0), "w1", "a", 1, 1),
		{Seq: 3, Time: at(10), Workflow: "w1", Task: "a", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 4, Time: at(10), Workflow: "w1", Type: EventWorkflowCompleted},
		parallelPlanEvent(1, at(0), "w2", 1, parallelPlanTask("b", nil, false), parallelPlanTask("c", nil, false)),
		parallelTaskStart(2, at(0), "w2", "b", 1, 1),
		parallelTaskStart(3, at(0), "w2", "c", 1, 1),
		{Seq: 4, Time: at(5), Workflow: "w2", Task: "b", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 5, Time: at(5), Workflow: "w2", Task: "c", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 6, Time: at(5), Workflow: "w2", Type: EventWorkflowCompleted},
	}
	m := ComputeMetrics(events)
	assertFloat(t, "aggregate task_seconds", m.Parallelism.TaskSeconds, 20)
	assertFloat(t, "aggregate busy_seconds", m.Parallelism.BusySeconds, 15)
	assertFloat(t, "aggregate elapsed_seconds", m.Parallelism.ElapsedSeconds, 15)
	assertFloat(t, "aggregate overlap_seconds", m.Parallelism.OverlapSeconds, 5)
	assertFloat(t, "aggregate estimated_savings_seconds", m.Parallelism.EstimatedSavingsSeconds, 5)
	if m.Parallelism.PeakConcurrency != 2 {
		t.Fatalf("aggregate peak_concurrency = %d, want 2", m.Parallelism.PeakConcurrency)
	}
	assertFloatPtr(t, "aggregate average_concurrency", m.Parallelism.AverageConcurrency, 20.0/15.0)
	assertFloatPtr(t, "aggregate estimated_critical_path_seconds", m.Parallelism.EstimatedCriticalPathSeconds, 15)
	assertFloatPtr(t, "aggregate estimated_potential_parallelism", m.Parallelism.EstimatedPotentialParallelism, 20.0/15.0)
	if len(m.Parallelism.TaskIntervals) != 0 || len(m.Parallelism.EstimatedCriticalPaths) != 0 {
		t.Fatalf("aggregate should not duplicate per-workflow details: %+v", m.Parallelism)
	}
}

func TestMetricsExecutionBoundaryOverridesResultProcessingTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	events := []Event{
		parallelPlanEvent(1, at(0), "w1", 1,
			parallelPlanTask("a", nil, false),
			parallelPlanTask("release", []string{"a"}, false)),
		parallelTaskStart(2, at(0), "w1", "a", 1, 1),
		{Seq: 3, Time: at(1), Workflow: "w1", Task: "a", Attempt: 1, Type: EventTaskExecutionEnded, Outcome: "finished"},
		{Seq: 4, Time: at(100), Workflow: "w1", Task: "a", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED"},
		{Seq: 5, Time: at(100), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
	if len(p.TaskIntervals) != 1 || !p.TaskIntervals[0].EndedAt.Equal(at(1)) {
		t.Fatalf("intervals = %+v", p.TaskIntervals)
	}
	assertFloat(t, "task_seconds", p.TaskSeconds, 1)
	assertFloat(t, "busy_seconds", p.BusySeconds, 1)
	assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 1)
	assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 1)
	if len(p.EstimatedCriticalPaths) != 1 || !slices.Equal(p.EstimatedCriticalPaths[0].Tasks, []string{"a", "release"}) {
		t.Fatalf("estimated critical paths = %+v", p.EstimatedCriticalPaths)
	}
}

func TestMetricsCrashResumeKeepsAbandonedAttemptOpen(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return parallelAt(base, sec) }
	t.Run("resumed workflow start", func(t *testing.T) {
		t.Parallel()
		events := []Event{
			parallelPlanEvent(1, at(0), "w1", 1,
				parallelPlanTask("a", nil, false),
				parallelPlanTask("release", []string{"a"}, false)),
			{Seq: 2, Time: at(0), Workflow: "w1", Type: EventWorkflowStarted, Outcome: "started"},
			parallelTaskStart(3, at(0), "w1", "a", 1, 1),
			{Seq: 4, Time: at(86400), Workflow: "w1", Type: EventWorkflowStarted, Outcome: "resumed"},
			parallelTaskStart(5, at(86460), "w1", "a", 2, 1),
			{Seq: 6, Time: at(86470), Workflow: "w1", Task: "a", Attempt: 2, Type: EventTaskExecutionEnded, Outcome: "finished"},
			{Seq: 7, Time: at(86471), Workflow: "w1", Task: "a", Attempt: 2, Type: EventTaskCompleted, Outcome: "COMPLETED"},
			{Seq: 8, Time: at(86471), Workflow: "w1", Type: EventWorkflowCompleted},
		}
		p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
		if p.OpenIntervals != 1 || len(p.TaskIntervals) != 1 {
			t.Fatalf("intervals = %+v open = %d", p.TaskIntervals, p.OpenIntervals)
		}
		iv := p.TaskIntervals[0]
		if iv.Task != "a" || iv.Attempt != 2 || !iv.StartedAt.Equal(at(86460)) || !iv.EndedAt.Equal(at(86470)) {
			t.Fatalf("resumed interval = %+v", iv)
		}
		assertFloat(t, "interval seconds", iv.Seconds, 10)
		assertFloat(t, "task_seconds", p.TaskSeconds, 10)
		assertFloat(t, "busy_seconds", p.BusySeconds, 10)
		assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 10)
		assertFloat(t, "overlap_seconds", p.OverlapSeconds, 0)
		assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 10)
		if len(p.EstimatedCriticalPaths) != 1 || !slices.Equal(p.EstimatedCriticalPaths[0].Tasks, []string{"a", "release"}) {
			t.Fatalf("estimated critical paths = %+v", p.EstimatedCriticalPaths)
		}
	})
	t.Run("replacement attempt without resume event", func(t *testing.T) {
		t.Parallel()
		events := []Event{
			parallelPlanEvent(1, at(0), "w1", 1, parallelPlanTask("a", nil, false)),
			parallelTaskStart(2, at(0), "w1", "a", 1, 1),
			parallelTaskStart(3, at(100), "w1", "a", 2, 1),
			{Seq: 4, Time: at(110), Workflow: "w1", Task: "a", Attempt: 2, Type: EventTaskExecutionEnded, Outcome: "finished"},
			{Seq: 5, Time: at(111), Workflow: "w1", Task: "a", Attempt: 2, Type: EventTaskCompleted, Outcome: "COMPLETED"},
			{Seq: 6, Time: at(111), Workflow: "w1", Type: EventWorkflowCompleted},
		}
		p := ComputeMetrics(events).WorkflowDetails[0].Parallelism
		if p.OpenIntervals != 1 || len(p.TaskIntervals) != 1 {
			t.Fatalf("intervals = %+v open = %d", p.TaskIntervals, p.OpenIntervals)
		}
		if iv := p.TaskIntervals[0]; iv.Attempt != 2 || !iv.StartedAt.Equal(at(100)) || !iv.EndedAt.Equal(at(110)) {
			t.Fatalf("replacement interval = %+v", iv)
		}
		assertFloat(t, "task_seconds", p.TaskSeconds, 10)
		assertFloat(t, "busy_seconds", p.BusySeconds, 10)
		assertFloat(t, "elapsed_seconds", p.ElapsedSeconds, 10)
		assertFloatPtr(t, "estimated_critical_path_seconds", p.EstimatedCriticalPathSeconds, 10)
	})
}
