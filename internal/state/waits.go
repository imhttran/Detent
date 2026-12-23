package state

import "time"

// WaitStats totals the finished waits of one kind.
type WaitStats struct {
	Count   int     `json:"count"`
	Seconds float64 `json:"seconds"`
	// Open waits have no recorded end, so they add no time.
	Open int `json:"open"`
}

// OperatorWait is time spent waiting for a human.
type OperatorWait struct {
	Approval      WaitStats `json:"approval"`
	Clarification WaitStats `json:"clarification"`
	// TotalSeconds counts overlapping waits once.
	TotalSeconds float64 `json:"total_seconds"`
}

func (w *OperatorWait) add(o OperatorWait) {
	for _, pair := range []struct{ into, from *WaitStats }{{&w.Approval, &o.Approval}, {&w.Clarification, &o.Clarification}} {
		pair.into.Count += pair.from.Count
		pair.into.Seconds += pair.from.Seconds
		pair.into.Open += pair.from.Open
	}
	w.TotalSeconds += o.TotalSeconds
}

// operatorWait measures one workflow's waits from its events in log order.
//
// A wait opens at the first "requested" event for a task and ends at its
// decision or answer. A repeated request while open (a resume) is ignored.
// Approvals granted by policy or reused have no request, so no wait. A request
// that went stale has no decision: it ends when the task is dispatched again.
func operatorWait(events []Event) OperatorWait {
	var w OperatorWait
	type key struct{ kind, task string }
	open := map[key]time.Time{}
	var since time.Time // start of the current stretch with any wait open
	closeWait := func(k key, at time.Time) {
		start, ok := open[k]
		if !ok {
			return
		}
		delete(open, k)
		stats := &w.Approval
		if k.kind == EventClarification {
			stats = &w.Clarification
		}
		stats.Count++
		stats.Seconds += max(at.Sub(start).Seconds(), 0)
		if len(open) == 0 {
			w.TotalSeconds += max(at.Sub(since).Seconds(), 0)
		}
	}
	for _, e := range events {
		k := key{e.Type, e.Task}
		switch {
		case e.Type == EventTaskStarted:
			closeWait(key{EventApproval, e.Task}, e.Time)
		case e.Type != EventApproval && e.Type != EventClarification:
		case e.Outcome == "requested":
			if _, ok := open[k]; !ok {
				if len(open) == 0 {
					since = e.Time
				}
				open[k] = e.Time
			}
		case e.Outcome == DecisionApproved, e.Outcome == DecisionRejected, e.Outcome == "answered":
			closeWait(k, e.Time)
		}
	}
	for k := range open {
		if k.kind == EventClarification {
			w.Clarification.Open++
		} else {
			w.Approval.Open++
		}
	}
	return w
}

// recordedSeconds totals the duration_ms recorded on events: provider time on
// task results, retries and fallbacks, and verification time on verifications.
func recordedSeconds(events []Event) (providerSeconds, verificationSeconds float64) {
	for _, e := range events {
		switch e.Type {
		case EventTaskCompleted, EventTaskFailed, EventRetry, EventFallback:
			providerSeconds += float64(eventDurationMS(e)) / 1000
		case EventVerification:
			verificationSeconds += float64(eventDurationMS(e)) / 1000
		}
	}
	return providerSeconds, verificationSeconds
}
