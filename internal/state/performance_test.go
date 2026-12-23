package state

import (
	"reflect"
	"testing"
	"time"
)

func TestMetricsAttemptPerformance(t *testing.T) {
	base := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	var events []Event
	add := func(workflow, kind, task string, attempt int, outcome, origin string, detail map[string]any) {
		events = append(events, Event{Seq: int64(len(events) + 1), Time: base, Workflow: workflow, Type: kind,
			Task: task, Attempt: attempt, Outcome: outcome, Origin: origin, Detail: detail})
	}
	start := func(workflow, task string, attempt int, origin, provider, profile string) {
		add(workflow, EventTaskStarted, task, attempt, "started", origin, map[string]any{
			"provider": provider, "model": provider + "-model", "profile": profile, "skill": "testing", "plan_revision": 1,
		})
	}

	// Failed primary attempt, recovered by a fallback that succeeds.
	start("w1", "a", 1, OriginRealProvider, "ollama", "primary")
	add("w1", EventFallback, "a", 1, "scheduled", OriginRealProvider, map[string]any{"reason": "timeout", "provider": "claude"})
	add("w1", EventRecoveryStarted, "a", 1, "started", "", map[string]any{"recovery_id": "r1"})
	start("w1", "a", 2, OriginRealProvider, "claude", "fallback")
	add("w1", EventTaskCompleted, "a", 2, "COMPLETED", OriginRealProvider, map[string]any{"duration_ms": 300})
	add("w1", EventRecoveryCompleted, "a", 2, "completed", "", map[string]any{"recovery_id": "r1"})
	// Stopped, then restarted under the same attempt number: one attempt.
	start("w1", "b", 1, OriginRealProvider, "claude", "primary")
	add("w1", EventWorkflowStopped, "", 0, "stopped", "", nil)
	start("w1", "b", 1, OriginRealProvider, "claude", "primary")
	add("w1", EventTaskCompleted, "b", 1, "CHANGES_REQUIRED", OriginRealProvider, map[string]any{"duration_ms": 100})
	// Stopped for good, never finished, and an unrecovered rejection.
	start("w1", "c", 1, OriginRealProvider, "claude", "primary")
	add("w1", EventWorkflowStopped, "", 0, "stopped", "", nil)
	start("w1", "d", 1, OriginRealProvider, "claude", "primary")
	start("w1", "e", 1, OriginRealProvider, "claude", "primary")
	add("w1", EventRetry, "e", 1, "scheduled", OriginRealProvider, map[string]any{"reason": "approval_rejected"})
	add("w1", EventRecoveryStarted, "e", 1, "started", "", map[string]any{"recovery_id": "r2"})
	// Another workflow reusing a recovery ID, and a mock kept apart.
	start("w2", "a", 1, OriginMock, "claude", "primary")
	add("w2", EventTaskFailed, "a", 1, "timeout", OriginMock, nil)

	perf := ComputeMetrics(events).AttemptPerformance
	claude := perf[OriginRealProvider]["provider"]["claude"]
	want := map[string]int{"completed": 1, "changes_required": 1, "interrupted": 1, "incomplete": 1, "rejected": 1}
	if claude.Attempts != 5 || !reflect.DeepEqual(claude.Outcomes, want) {
		t.Fatalf("claude = %d %v", claude.Attempts, claude.Outcomes)
	}
	if got := *claude.Latency; got != (Latency{Count: 2, Min: 100, P50: 100, P95: 300, Max: 300}) {
		t.Fatalf("claude latency = %+v", got)
	}
	if claude.Recoveries != 1 || claude.Recovered != 0 || *claude.RecoveryRate != 0 {
		t.Fatalf("claude recovery = %+v", claude)
	}
	ollama := perf[OriginRealProvider]["profile"]["primary"]
	if ollama.Outcomes["failed"] != 1 || ollama.Recoveries != 2 || ollama.Recovered != 1 || *ollama.RecoveryRate != 0.5 {
		t.Fatalf("primary profile = %+v", ollama)
	}
	if skill := perf[OriginRealProvider]["skill"]["testing"]; skill.Attempts != 6 {
		t.Fatalf("skill attempts = %d", skill.Attempts)
	}
	mock := perf[OriginMock]["model"]["claude-model"]
	if mock.Attempts != 1 || mock.Latency != nil || mock.RecoveryRate != nil {
		t.Fatalf("mock = %+v", mock)
	}
}
