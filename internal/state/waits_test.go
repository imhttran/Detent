package state

import (
	"testing"
	"time"
)

func TestMetricsOperatorWait(t *testing.T) {
	base := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	var events []Event
	add := func(workflow string, at int, kind, task, outcome string, detail map[string]any) {
		events = append(events, Event{Seq: int64(len(events) + 1), Time: base.Add(time.Duration(at) * time.Second),
			Workflow: workflow, Type: kind, Task: task, Outcome: outcome, Detail: detail})
	}
	add("w1", 0, EventWorkflowStarted, "", "started", nil)
	add("w1", 5, EventTaskCompleted, "a", "COMPLETED", map[string]any{"duration_ms": 4000})
	add("w1", 6, EventVerification, "a", "passed", map[string]any{"duration_ms": 1000})
	add("w1", 10, EventClarification, "a", "requested", nil)
	add("w1", 12, EventClarification, "a", "requested", nil) // resume, not a second wait
	add("w1", 30, EventClarification, "a", "answered", nil)
	add("w1", 40, EventApproval, "b", "requested", nil)
	add("w1", 50, EventApproval, "b", DecisionRejected, nil)
	add("w1", 51, EventApproval, "b", DecisionRejected, nil) // duplicate decision
	add("w1", 60, EventApproval, "c", DecisionApproved, nil) // policy approval: no request
	add("w1", 70, EventApproval, "d", "requested", nil)      // goes stale
	add("w1", 75, EventTaskStarted, "d", "started", nil)
	add("w1", 100, EventWorkflowCompleted, "", "completed", nil)
	add("w2", 0, EventWorkflowStarted, "", "started", nil)
	add("w2", 1, EventApproval, "a", "requested", nil) // still waiting

	m := ComputeMetrics(events)
	want := OperatorWait{
		Approval:      WaitStats{Count: 2, Seconds: 15, Open: 1},
		Clarification: WaitStats{Count: 1, Seconds: 20},
		TotalSeconds:  35,
	}
	if m.OperatorWait != want {
		t.Fatalf("operator wait = %+v", m.OperatorWait)
	}
	if m.ProviderSeconds != 4 || m.VerificationSeconds != 1 {
		t.Fatalf("provider=%v verification=%v", m.ProviderSeconds, m.VerificationSeconds)
	}
	if *m.EndToEndLatencySeconds != 100 || *m.ActiveLatencySeconds != 65 {
		t.Fatalf("latency e2e=%v active=%v", *m.EndToEndLatencySeconds, *m.ActiveLatencySeconds)
	}
	if got := m.WorkflowDetails[0].OperatorWait.TotalSeconds; got != 35 {
		t.Fatalf("workflow wait = %v", got)
	}
}
