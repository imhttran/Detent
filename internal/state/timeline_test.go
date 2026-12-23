package state

import (
	"strings"
	"testing"
)

func TestTimeline(t *testing.T) {
	long := strings.Repeat("x", 300)
	events := []Event{
		// Out of order on purpose, with seq 4 missing and two concurrent tasks.
		{Seq: 3, Type: EventTaskStarted, Task: "b", Detail: map[string]any{"plan_revision": float64(1)}},
		{Seq: 1, Type: EventWorkflowStarted},
		{Seq: 2, Type: EventTaskStarted, Task: "a", Detail: map[string]any{"plan_revision": float64(1)}},
		{Seq: 5, Type: EventRetry, Task: "a", Detail: map[string]any{
			"reason": "SECRET " + long, "feedback": "SECRET", "violations": []any{"SECRET"}, "exit_code": float64(1),
		}},
		{Seq: 6, Type: EventReplan, Task: "b", Detail: map[string]any{"from_revision": float64(1), "to_revision": float64(2)}},
		{Seq: 7, Type: EventApproval, Task: "a"},
	}
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") }

	all := Timeline(events, "", redact)
	var seqs []int64
	for _, e := range all {
		seqs = append(seqs, e.Seq)
	}
	if len(all) != 6 || seqs[0] != 1 || seqs[3] != 5 || all[3].MissingBefore != 1 {
		t.Fatalf("order/gap: seqs=%v entry=%+v", seqs, all[3])
	}
	// Legacy events before any recorded revision have none.
	if all[0].PlanRevision != 0 || all[4].PlanRevision != 1 || all[5].PlanRevision != 2 {
		t.Fatalf("revisions = %d %d %d", all[0].PlanRevision, all[4].PlanRevision, all[5].PlanRevision)
	}
	retry := all[3].Detail
	reason, _ := retry["reason"].(string)
	if !strings.HasPrefix(reason, "[REDACTED] x") || len([]rune(reason)) != timelineTextLimit+1 || retry["exit_code"] != float64(1) || len(retry) != 2 {
		t.Fatalf("detail = %v", retry)
	}

	// The gap before seq 5 survives filtering; only task b's own events remain.
	b := Timeline(events, "b", redact)
	if len(b) != 2 || b[1].Seq != 6 || b[1].MissingBefore != 1 {
		t.Fatalf("task filter = %+v", b)
	}
	if empty := Timeline(nil, "", redact); empty == nil || len(empty) != 0 {
		t.Fatalf("empty = %#v", empty)
	}
}
