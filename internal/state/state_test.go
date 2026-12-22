package state

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStateSaveLoadAtomic(t *testing.T) {
	varRoot := t.TempDir()
	store := NewStore(varRoot, "wf-1")
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	st := NewState("wf-1", "build it", "mock", OriginMock, now)
	st.Tasks = append(st.Tasks, TaskState{
		Spec:   TaskSpec{Key: "requirements", Title: "Requirements", Skill: "requirements", MaxAttempts: 2},
		Status: TaskPending,
	})
	if err := store.Save(st); err != nil {
		t.Fatalf("save: %v", err)
	}
	entries, err := os.ReadDir(store.Dir())
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".state-") {
			t.Fatalf("temporary state file left behind: %s", e.Name())
		}
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.ID != "wf-1" || loaded.Request != "build it" || loaded.Status != StatusRunning {
		t.Fatalf("unexpected state: %+v", loaded)
	}
	if loaded.PlanRevision != 1 || len(loaded.Tasks) != 1 || loaded.Tasks[0].Spec.Key != "requirements" {
		t.Fatalf("unexpected tasks/revision: %+v", loaded)
	}
	ids, err := ListWorkflowIDs(varRoot)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(ids) != 1 || ids[0] != "wf-1" {
		t.Fatalf("workflow ids = %v", ids)
	}
}

func TestEventSequenceMonotonicAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	clock := func() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) }
	log, err := OpenEvents(path, clock)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := log.Append(Event{Workflow: "w", Type: EventTaskStarted}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if err := log.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	log2, err := OpenEvents(path, clock)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	ev, err := log2.Append(Event{Workflow: "w", Type: EventTaskCompleted})
	if err != nil {
		t.Fatalf("append after reopen: %v", err)
	}
	if err := log2.Close(); err != nil {
		t.Fatalf("close2: %v", err)
	}
	events, err := ReadEvents(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("events len = %d", len(events))
	}
	for i, e := range events {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d seq = %d", i, e.Seq)
		}
	}
	if ev.Seq != 4 {
		t.Fatalf("reopened append seq = %d", ev.Seq)
	}
}

func TestArtifactPathEscapeRejectedAndDigest(t *testing.T) {
	store := NewStore(t.TempDir(), "wf")
	now := time.Now().UTC()
	for _, name := range []string{"../evil", "a/b", "/abs", "", ".hidden", "..", "bad name"} {
		if _, err := StoreArtifact(store, "task", name, 1, 1, []byte("x"), now); err == nil {
			t.Fatalf("expected artifact name %q to be rejected", name)
		}
	}
	if _, err := StoreArtifact(store, "../task", "ok.md", 1, 1, []byte("x"), now); err == nil {
		t.Fatalf("expected task key escape to be rejected")
	}
	ref, err := StoreArtifact(store, "implementation", "summary.md", 1, 2, []byte("hello"), now)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if !strings.HasPrefix(ref.Path, "artifacts/r1/implementation/a2/") {
		t.Fatalf("path = %s", ref.Path)
	}
	if ref.Size != 5 || ref.Digest != Digest([]byte("hello")) {
		t.Fatalf("ref = %+v", ref)
	}
	data, err := ReadArtifact(store, ref)
	if err != nil || string(data) != "hello" {
		t.Fatalf("read = %q, %v", data, err)
	}
	ref.Path = "../../outside.txt"
	if _, err := ReadArtifact(store, ref); err == nil {
		t.Fatalf("expected escaping artifact path to be rejected")
	}
}

func TestMetricsFromFixedEvents(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	events := []Event{
		{Seq: 1, Time: at(0), Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: at(1), Workflow: "w1", Type: EventTaskStarted, Task: "t", Origin: OriginRealProvider},
		{Seq: 3, Time: at(10), Workflow: "w1", Type: EventRecoveryStarted, Detail: map[string]any{"recovery_id": "r1"}},
		{Seq: 4, Time: at(15), Workflow: "w1", Type: EventRecoveryCompleted, Detail: map[string]any{"recovery_id": "r1"}},
		{Seq: 5, Time: at(16), Workflow: "w1", Type: EventTaskCompleted, Task: "t"},
		{Seq: 6, Time: at(100), Workflow: "w1", Type: EventWorkflowCompleted},
		{Seq: 7, Time: at(0), Workflow: "w2", Type: EventWorkflowStarted, Origin: OriginMock},
		{Seq: 8, Time: at(1), Workflow: "w2", Type: EventTaskStarted, Task: "t", Origin: OriginMock},
		{Seq: 9, Time: at(5), Workflow: "w2", Type: EventTaskFailed, Task: "t"},
		{Seq: 10, Time: at(6), Workflow: "w2", Type: EventRetry, Task: "t"},
		{Seq: 11, Time: at(7), Workflow: "w2", Type: EventFallback, Task: "t"},
		{Seq: 12, Time: at(8), Workflow: "w2", Type: EventRollback, Task: "t"},
		{Seq: 13, Time: at(9), Workflow: "w2", Type: EventRecoveryStarted, Detail: map[string]any{"recovery_id": "r2"}},
		{Seq: 14, Time: at(50), Workflow: "w2", Type: EventWorkflowFailed},
		{Seq: 15, Time: at(0), Workflow: "w3", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 16, Time: at(1), Workflow: "w3", Type: EventTaskStarted, Task: "t", Origin: OriginControlledFault},
	}
	m := ComputeMetrics(events)
	if m.Workflows != 3 || m.TerminalWorkflows != 2 || m.CompletedWorkflows != 1 || m.FailedWorkflows != 1 {
		t.Fatalf("workflow counts: %+v", m)
	}
	assertRate(t, "success", m.SuccessRate, 0.5)
	if m.TasksCompleted != 1 || m.TasksFailed != 1 {
		t.Fatalf("task counts: %+v", m)
	}
	assertRate(t, "task success", m.TaskSuccessRate, 0.5)
	assertRate(t, "retry", m.RetryFrequency, 0.5)
	assertRate(t, "fallback", m.FallbackFrequency, 0.5)
	assertRate(t, "rollback", m.RollbackFrequency, 0.5)
	if m.RetryEvents != 1 || m.FallbackEvents != 1 || m.RollbackEvents != 1 {
		t.Fatalf("raw event counts: %+v", m)
	}
	if m.MTTRSeconds == nil || math.Abs(*m.MTTRSeconds-5) > 1e-9 {
		t.Fatalf("mttr = %v", m.MTTRSeconds)
	}
	if m.RecoveredCount != 1 || m.UnrecoveredRecoveries != 1 {
		t.Fatalf("recovery counts: %+v", m)
	}
	if m.EndToEndLatencySeconds == nil || math.Abs(*m.EndToEndLatencySeconds-75) > 1e-9 {
		t.Fatalf("e2e = %v", m.EndToEndLatencySeconds)
	}
	if m.AttemptsByOrigin[OriginRealProvider] != 1 || m.AttemptsByOrigin[OriginMock] != 1 || m.AttemptsByOrigin[OriginControlledFault] != 1 {
		t.Fatalf("attempt origins = %v", m.AttemptsByOrigin)
	}
	if m.WorkflowsByOrigin[OriginRealProvider] != 2 || m.WorkflowsByOrigin[OriginMock] != 1 {
		t.Fatalf("workflow origins = %v", m.WorkflowsByOrigin)
	}
	if m.ControlledFaultWorkflows != 1 {
		t.Fatalf("controlled fault workflows = %d", m.ControlledFaultWorkflows)
	}
	empty := ComputeMetrics(nil)
	if empty.SuccessRate != nil || empty.RetryFrequency != nil || empty.MTTRSeconds != nil || empty.EndToEndLatencySeconds != nil {
		t.Fatalf("empty metrics should have N/A rates: %+v", empty)
	}
}

func TestMetricsFinalTaskOutcomeAndAttemptDedup(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	events := []Event{
		// Failed release attempts are later recovered by a governed resume of attempt 2.
		{Seq: 1, Time: at(0), Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: at(1), Workflow: "w1", Type: EventTaskStarted, Task: "release", Attempt: 1, Origin: OriginRealProvider, Detail: map[string]any{"plan_revision": float64(1)}},
		{Seq: 3, Time: at(2), Workflow: "w1", Type: EventTaskFailed, Task: "release", Attempt: 1, Outcome: "policy"},
		{Seq: 4, Time: at(3), Workflow: "w1", Type: EventWorkflowFailed, Detail: map[string]any{"reason": "policy"}},
		{Seq: 5, Time: at(4), Workflow: "w1", Type: EventWorkflowStarted, Outcome: "resumed"},
		{Seq: 6, Time: at(5), Workflow: "w1", Type: EventTaskStarted, Task: "release", Attempt: 2, Origin: OriginRealProvider, Detail: map[string]any{"plan_revision": float64(1)}},
		{Seq: 7, Time: at(6), Workflow: "w1", Type: EventTaskCompleted, Task: "release", Attempt: 2, Outcome: "READY"},
		{Seq: 8, Time: at(7), Workflow: "w1", Type: EventWorkflowCompleted},
		// Interrupted attempt after graceful stop is retried with the same attempt number.
		{Seq: 9, Time: at(0), Workflow: "w2", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 10, Time: at(1), Workflow: "w2", Type: EventTaskStarted, Task: "review", Attempt: 1, Origin: OriginRealProvider, Detail: map[string]any{"plan_revision": float64(1)}},
		{Seq: 11, Time: at(2), Workflow: "w2", Type: EventTaskStarted, Task: "review", Attempt: 1, Origin: OriginRealProvider, Detail: map[string]any{"plan_revision": float64(1)}},
		{Seq: 12, Time: at(3), Workflow: "w2", Type: EventTaskCompleted, Task: "review", Attempt: 1, Outcome: "APPROVED"},
		{Seq: 13, Time: at(4), Workflow: "w2", Type: EventWorkflowCompleted},
		// Replanning starts the same task key again in a new plan revision; it is a new attempt.
		{Seq: 14, Time: at(0), Workflow: "w3", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 15, Time: at(1), Workflow: "w3", Type: EventTaskStarted, Task: "implementation", Attempt: 1, Origin: OriginRealProvider, Detail: map[string]any{"plan_revision": float64(1)}},
		{Seq: 16, Time: at(2), Workflow: "w3", Type: EventTaskStarted, Task: "implementation", Attempt: 1, Origin: OriginRealProvider, Detail: map[string]any{"plan_revision": float64(2)}},
		{Seq: 17, Time: at(3), Workflow: "w3", Type: EventTaskCompleted, Task: "implementation", Attempt: 1, Outcome: "COMPLETED"},
		{Seq: 18, Time: at(4), Workflow: "w3", Type: EventWorkflowCompleted},
	}
	m := ComputeMetrics(events)
	if m.TasksCompleted != 3 || m.TasksFailed != 0 {
		t.Fatalf("task outcomes = completed %d failed %d, want 3/0", m.TasksCompleted, m.TasksFailed)
	}
	assertRate(t, "task success", m.TaskSuccessRate, 1)
	if m.TaskAttempts != 5 {
		t.Fatalf("task attempts = %d, want 5 (dedup graceful-stop retry, count replan attempt)", m.TaskAttempts)
	}
	if m.AttemptsByOrigin[OriginRealProvider] != 5 {
		t.Fatalf("origin attempts = %d, want 5", m.AttemptsByOrigin[OriginRealProvider])
	}
	for _, ws := range m.WorkflowDetails {
		if ws.ID == "w1" && (ws.TasksDone != 1 || ws.TasksFail != 0 || ws.Attempts != 2) {
			t.Fatalf("w1 summary wrong: %+v", ws)
		}
		if ws.ID == "w2" && (ws.TasksDone != 1 || ws.TasksFail != 0 || ws.Attempts != 1) {
			t.Fatalf("w2 summary wrong: %+v", ws)
		}
		if ws.ID == "w3" && (ws.TasksDone != 1 || ws.TasksFail != 0 || ws.Attempts != 2) {
			t.Fatalf("w3 summary wrong: %+v", ws)
		}
	}
}

func TestMetricsInfrastructureFailures(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	events := []Event{
		{Seq: 1, Time: base, Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: base.Add(time.Second), Workflow: "w1", Type: EventTaskStarted, Task: "implement", Origin: OriginRealProvider},
		{Seq: 3, Time: base.Add(2 * time.Second), Workflow: "w1", Type: EventTaskFailed, Task: "implement", Outcome: "infrastructure"},
		{Seq: 4, Time: base.Add(3 * time.Second), Workflow: "w1", Type: EventWorkflowFailed, Detail: map[string]any{"reason": "infrastructure failure in task implement: verification runner"}},
	}
	m := ComputeMetrics(events)
	if m.InfrastructureFailures != 1 {
		t.Fatalf("infrastructure failures = %d, want 1", m.InfrastructureFailures)
	}
	if m.FailedWorkflows != 1 || m.TasksFailed != 1 {
		t.Fatalf("unexpected counts: %+v", m)
	}
}

func TestMetricsTerminalFrequencyAndReusedRecovery(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	events := []Event{
		{Seq: 1, Time: at(0), Workflow: "done", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: at(1), Workflow: "done", Type: EventRecoveryStarted, Detail: map[string]any{"recovery_id": "r1"}},
		{Seq: 3, Time: at(3), Workflow: "done", Type: EventRecoveryStarted, Detail: map[string]any{"recovery_id": "r1"}},
		{Seq: 4, Time: at(8), Workflow: "done", Type: EventRecoveryCompleted, Detail: map[string]any{"recovery_id": "r1"}},
		{Seq: 5, Time: at(10), Workflow: "done", Type: EventWorkflowCompleted},
		{Seq: 6, Time: at(0), Workflow: "running", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 7, Time: at(1), Workflow: "running", Type: EventRetry, Task: "t"},
		{Seq: 8, Time: at(2), Workflow: "running", Type: EventFallback, Task: "t"},
		{Seq: 9, Time: at(3), Workflow: "running", Type: EventRollback, Task: "t"},
	}
	m := ComputeMetrics(events)
	assertRate(t, "retry", m.RetryFrequency, 0)
	assertRate(t, "fallback", m.FallbackFrequency, 0)
	assertRate(t, "rollback", m.RollbackFrequency, 0)
	if m.RetryEvents != 1 || m.FallbackEvents != 1 || m.RollbackEvents != 1 {
		t.Fatalf("raw event counts = retry %d fallback %d rollback %d", m.RetryEvents, m.FallbackEvents, m.RollbackEvents)
	}
	if m.RecoveredCount != 1 || m.UnrecoveredRecoveries != 0 {
		t.Fatalf("recovery counts = recovered %d unrecovered %d", m.RecoveredCount, m.UnrecoveredRecoveries)
	}
	if m.MTTRSeconds == nil || math.Abs(*m.MTTRSeconds-7) > 1e-9 {
		t.Fatalf("mttr = %v, want 7 (from first recovery start)", m.MTTRSeconds)
	}
}

func TestReadEventsIgnoresIncompleteFinalLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	data := `{"seq":1,"type":"workflow_started","workflow":"w1"}` + "\n"
	data += `{"seq":2,"type":"task_started","workflow":"w1"}` + "\n"
	data += `{"seq":3,"type":"task_`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	evs, err := ReadEvents(path)
	if err != nil {
		t.Fatalf("read events with truncated final line: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("events = %d, want 2", len(evs))
	}
}

func TestMetricsProviderAndModelAttribution(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	events := []Event{
		{Seq: 1, Time: base, Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider, Detail: map[string]any{
			"provider": "claude", "primary_provider": "ollama", "primary_model": "deepseek-v4.1-flash:1214-cloud",
			"fallback_provider": "claude", "fallback_model": "sonnet",
		}},
		{Seq: 2, Time: base.Add(time.Second), Workflow: "w1", Task: "t", Attempt: 1, Type: EventTaskStarted, Origin: OriginRealProvider, Detail: map[string]any{
			"plan_revision": float64(1), "provider": "ollama", "model": "deepseek-v4.1-flash:1214-cloud",
		}},
		{Seq: 3, Time: base.Add(2 * time.Second), Workflow: "w1", Task: "t", Attempt: 2, Type: EventTaskStarted, Origin: OriginRealProvider, Detail: map[string]any{
			"plan_revision": float64(1), "provider": "claude", "model": "sonnet",
		}},
		{Seq: 4, Time: base.Add(3 * time.Second), Workflow: "w1", Task: "t", Attempt: 2, Type: EventFallback, Outcome: "scheduled", Origin: OriginRealProvider, Detail: map[string]any{
			"to_provider": "claude", "to_model": "sonnet",
		}},
		{Seq: 5, Time: base.Add(4 * time.Second), Workflow: "w1", Task: "t", Attempt: 2, Type: EventTaskCompleted, Outcome: "COMPLETED", Origin: OriginRealProvider, Detail: map[string]any{
			"provider": "claude", "model": "sonnet",
		}},
		{Seq: 6, Time: base.Add(5 * time.Second), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	m := ComputeMetrics(events)
	if m.AttemptsByProvider["ollama"] != 1 || m.AttemptsByProvider["claude"] != 1 {
		t.Fatalf("attempts by provider = %v", m.AttemptsByProvider)
	}
	if m.AttemptsByModel["deepseek-v4.1-flash:1214-cloud"] != 1 || m.AttemptsByModel["sonnet"] != 1 {
		t.Fatalf("attempts by model = %v", m.AttemptsByModel)
	}
	if len(m.WorkflowDetails) != 1 || m.WorkflowDetails[0].Providers["claude"] != 1 || m.WorkflowDetails[0].Models["sonnet"] != 1 {
		t.Fatalf("workflow provider attribution = %+v", m.WorkflowDetails)
	}
	if m.FallbackEvents != 1 {
		t.Fatalf("fallback events = %d", m.FallbackEvents)
	}
}

func TestMetricsReviewerAttribution(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	events := []Event{
		{Seq: 1, Time: at(0), Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: at(1), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(1), "skill": "review", "provider": "ollama", "model": "inkling-2-small:cloud",
		}},
		// Duplicate task_started for an interrupted attempt must not double count.
		{Seq: 3, Time: at(1), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(1), "skill": "review", "provider": "ollama", "model": "inkling-2-small:cloud",
		}},
		{Seq: 4, Time: at(2), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "APPROVED", Detail: map[string]any{
			"duration_ms": float64(1200), "provider": "ollama", "model": "inkling-2-small:cloud", "review_independent": true,
		}},
		{Seq: 5, Time: at(3), Workflow: "w1", Task: "impl", Attempt: 1, Origin: OriginMock, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(1), "skill": "implementation", "provider": "mock", "model": "mock",
		}},
		{Seq: 6, Time: at(4), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginControlledFault, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(2), "skill": "review", "provider": "controlled_fault", "model": "controlled_fault",
		}},
		{Seq: 7, Time: at(5), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "CHANGES_REQUIRED", Detail: map[string]any{
			"duration_ms": float64(300), "review_independent": true,
		}},
		{Seq: 8, Time: at(6), Workflow: "w1", Task: "review", Attempt: 2, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(2), "skill": "review", "provider": "mock", "model": "mock",
		}},
		{Seq: 9, Time: at(7), Workflow: "w1", Task: "review", Attempt: 2, Type: EventTaskFailed, Outcome: "timeout", Detail: map[string]any{
			"duration_ms": int64(50), "review_independent": false,
		}},
		{Seq: 10, Time: at(8), Workflow: "w1", Type: EventWorkflowFailed},
	}
	m := ComputeMetrics(events)
	if m.ReviewerAttempts != 3 {
		t.Fatalf("reviewer attempts = %d, want 3 (implementation and duplicate are excluded)", m.ReviewerAttempts)
	}
	if m.ReviewerAttemptsByOrigin[OriginRealProvider] != 2 || m.ReviewerAttemptsByOrigin[OriginControlledFault] != 1 {
		t.Fatalf("reviewer origins = %v", m.ReviewerAttemptsByOrigin)
	}
	if m.ReviewerAttemptsByProvider["ollama"] != 1 || m.ReviewerAttemptsByProvider["controlled_fault"] != 1 || m.ReviewerAttemptsByProvider["mock"] != 1 {
		t.Fatalf("reviewer providers = %v", m.ReviewerAttemptsByProvider)
	}
	if m.ReviewerAttemptsByModel["inkling-2-small:cloud"] != 1 || m.ReviewerAttemptsByModel["controlled_fault"] != 1 || m.ReviewerAttemptsByModel["mock"] != 1 {
		t.Fatalf("reviewer models = %v", m.ReviewerAttemptsByModel)
	}
	if m.ReviewerOutcomes["APPROVED"] != 1 || m.ReviewerOutcomes["CHANGES_REQUIRED"] != 1 || m.ReviewerOutcomes["timeout"] != 1 {
		t.Fatalf("reviewer outcomes = %v", m.ReviewerOutcomes)
	}
	if m.ReviewerDurationMS != 1550 {
		t.Fatalf("reviewer duration = %d, want 1550", m.ReviewerDurationMS)
	}
	if m.AttemptsByProvider["mock"] != 2 {
		t.Fatalf("non-review attempts also aggregate normally: %v", m.AttemptsByProvider)
	}
}

func TestMetricsReviewerLegacyEvents(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	events := []Event{
		{Seq: 1, Time: base, Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: base.Add(time.Second), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(1), "skill": "review", "provider": "claude", "model": "sonnet",
		}},
		{Seq: 3, Time: base.Add(2 * time.Second), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "APPROVED"},
		{Seq: 4, Time: base.Add(3 * time.Second), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	m := ComputeMetrics(events)
	if m.ReviewerAttempts != 1 || m.ReviewerOutcomes["APPROVED"] != 1 || m.ReviewerAttemptsByProvider["claude"] != 1 || m.ReviewerAttemptsByModel["sonnet"] != 1 {
		t.Fatalf("legacy review events not attributed: %+v", m)
	}
	if m.ReviewerDurationMS != 0 {
		t.Fatalf("legacy review duration = %d, want 0", m.ReviewerDurationMS)
	}
}

func TestMetricsReviewerTaskKeyReuseAcrossRevisions(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	events := []Event{
		{Seq: 1, Time: at(0), Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: at(1), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(1), "skill": "review", "provider": "ollama", "model": "inkling-2-small:cloud",
		}},
		{Seq: 3, Time: at(2), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "APPROVED", Detail: map[string]any{
			"duration_ms": float64(100), "review_independent": true,
		}},
		// A crafted replan may reuse the same key for a non-review task.
		{Seq: 4, Time: at(3), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(2), "skill": "implementation", "provider": "mock", "model": "mock",
		}},
		{Seq: 5, Time: at(4), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED", Detail: map[string]any{
			"duration_ms": float64(999),
		}},
		{Seq: 6, Time: at(5), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	m := ComputeMetrics(events)
	if m.ReviewerAttempts != 1 || m.ReviewerOutcomes["APPROVED"] != 1 || m.ReviewerOutcomes["COMPLETED"] != 0 || m.ReviewerDurationMS != 100 {
		t.Fatalf("reviewer metrics contaminated by reused non-review task key: %+v", m)
	}
}

func TestMetricsReviewerTaskKeyReuseWithoutSkillDetail(t *testing.T) {
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	events := []Event{
		{Seq: 1, Time: at(0), Workflow: "w1", Type: EventWorkflowStarted, Origin: OriginRealProvider},
		{Seq: 2, Time: at(1), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(1), "skill": "review", "provider": "ollama", "model": "inkling-2-small:cloud",
		}},
		{Seq: 3, Time: at(2), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "APPROVED", Detail: map[string]any{
			"duration_ms": float64(100), "review_independent": true,
		}},
		// A crafted replan may reuse the same key for a non-review task whose
		// task_started detail omits the optional skill field.
		{Seq: 4, Time: at(3), Workflow: "w1", Task: "review", Attempt: 1, Origin: OriginRealProvider, Type: EventTaskStarted, Detail: map[string]any{
			"plan_revision": float64(2), "provider": "mock", "model": "mock",
		}},
		{Seq: 5, Time: at(4), Workflow: "w1", Task: "review", Attempt: 1, Type: EventTaskCompleted, Outcome: "COMPLETED", Detail: map[string]any{
			"duration_ms": float64(999),
		}},
		{Seq: 6, Time: at(5), Workflow: "w1", Type: EventWorkflowCompleted},
	}
	m := ComputeMetrics(events)
	if m.ReviewerAttempts != 1 || m.ReviewerOutcomes["APPROVED"] != 1 || m.ReviewerOutcomes["COMPLETED"] != 0 || m.ReviewerDurationMS != 100 {
		t.Fatalf("reviewer metrics contaminated by reused task key without skill detail: %+v", m)
	}
}

func assertRate(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s rate is N/A, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-9 {
		t.Fatalf("%s rate = %v, want %v", name, *got, want)
	}
}
