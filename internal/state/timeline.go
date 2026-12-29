package state

import (
	"sort"
	"time"
)

// timelineDetailKeys is an allowlist: free text such as feedback, verification
// output, commands, summaries, violations and subject hashes is never exposed.
var timelineDetailKeys = []string{
	"skill", "profile", "provider", "model", "from_provider", "from_model", "to_provider", "to_model",
	"reason", "stage", "kind", "method", "recovery_id", "timing", "channel", "injected_fault",
	"exit_code", "timed_out", "infrastructure_failure", "duration_ms", "attempt_next",
	"revision", "from_revision", "to_revision", "review_independent", "cooldown_until", "cooldown_wait_ms",
	"issue", "issue_publish", "repository", "issue_number", "issue_url", "publish", "update_key", "comment_url",
	"pull_request_number", "pull_request_url", "head_branch", "base_branch", "head_sha", "base_sha",
	"bytes", "truncated", "omitted_artifacts", "denied",
	"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens",
	"usage_source", "cost_usd", "cost_kind", "pricing_model",
}

// timelineTextLimit bounds values such as "reason", which can hold provider output.
const timelineTextLimit = 200

type TimelineEntry struct {
	Seq int64 `json:"seq"`
	// MissingBefore counts sequence numbers absent from the log before this event.
	MissingBefore int64          `json:"missing_before,omitempty"`
	Time          time.Time      `json:"time"`
	Type          string         `json:"type"`
	Actor         string         `json:"actor,omitempty"`
	Task          string         `json:"task,omitempty"`
	Attempt       int            `json:"attempt,omitempty"`
	PlanRevision  int            `json:"plan_revision,omitempty"`
	Outcome       string         `json:"outcome,omitempty"`
	Origin        string         `json:"origin,omitempty"`
	Detail        map[string]any `json:"detail,omitempty"`
}

// Timeline orders one workflow's events by durable sequence number. A non-empty
// task keeps only that task's events. redact is applied to every string detail.
//
// The plan revision is the latest one recorded at or before the event, and is
// omitted for logs that never recorded one.
func Timeline(events []Event, task string, redact func(string) string) []TimelineEntry {
	events = append([]Event(nil), events...)
	sort.SliceStable(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
	entries := []TimelineEntry{}
	var previous int64
	var revision int
	var gap int64
	for _, e := range events {
		// Gaps are carried to the next entry that survives the task filter.
		if missing := e.Seq - previous - 1; missing > 0 {
			gap += missing
		}
		previous = e.Seq
		if r := eventPlanRevision(e); r > 0 {
			revision = r
		}
		entryRevision := revision
		if to := int(jsonNumberDetail(e, "to_revision")); to > 0 {
			revision = to // the replan event itself belongs to the old revision
		}
		if task != "" && e.Task != task {
			continue
		}
		entry := TimelineEntry{
			Seq: e.Seq, MissingBefore: gap, Time: e.Time, Type: e.Type, Actor: e.Actor, Task: e.Task,
			Attempt: e.Attempt, PlanRevision: entryRevision, Outcome: e.Outcome, Origin: e.Origin,
		}
		gap = 0
		for _, key := range timelineDetailKeys {
			var value any
			switch v := e.Detail[key].(type) {
			case string:
				text := []rune(redact(v)) // redact before truncating, so no secret is cut in half
				if len(text) > timelineTextLimit {
					text = append(text[:timelineTextLimit], '…')
				}
				value = string(text)
			case bool, int, int64, float64:
				value = v
			default:
				continue // absent, or a nested value that is not exposed
			}
			if entry.Detail == nil {
				entry.Detail = map[string]any{}
			}
			entry.Detail[key] = value
		}
		entries = append(entries, entry)
	}
	return entries
}
