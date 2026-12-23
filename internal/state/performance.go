package state

import "sort"

// Attempt outcomes reported in AttemptStats.Outcomes.
const (
	outcomeCompleted       = "completed"
	outcomeChangesRequired = "changes_required"
	outcomeFailed          = "failed"
	outcomeRejected        = "rejected"
	outcomeInterrupted     = "interrupted"
	outcomeIncomplete      = "incomplete"
)

// Performance breaks attempts down by origin, then dimension (provider, model,
// profile, skill), then value. Origins are never merged, so mock and
// controlled-fault attempts cannot dilute real provider figures.
type Performance map[string]map[string]map[string]*AttemptStats

type AttemptStats struct {
	Attempts int            `json:"attempts"`
	Outcomes map[string]int `json:"outcomes"`
	// Latency covers only attempts whose events recorded a provider duration.
	Latency *Latency `json:"latency_ms"`
	// A recovery is one retry/fallback/replan episode that followed a failed
	// or rejected attempt in this group.
	Recoveries   int      `json:"recoveries"`
	Recovered    int      `json:"recovered"`
	RecoveryRate *float64 `json:"recovery_rate"`

	durations []int64
	episodes  map[string]bool
}

// Latency is a nearest-rank distribution over Count samples.
type Latency struct {
	Count int   `json:"count"`
	Min   int64 `json:"min"`
	P50   int64 `json:"p50"`
	P95   int64 `json:"p95"`
	Max   int64 `json:"max"`
}

type attemptRecord struct {
	origin     string
	dimensions map[string]string
	outcome    string
	duration   *int64
	// recovery IDs are only unique within a workflow.
	recoveryID string
}

// open reports whether no result was recorded, so a restart of the same attempt
// number continues this record.
func (r *attemptRecord) open() bool {
	return r.outcome == outcomeIncomplete || r.outcome == outcomeInterrupted
}

func (r *attemptRecord) finish(outcome string, e Event) {
	r.outcome = outcome
	if _, ok := e.Detail["duration_ms"]; ok {
		d := eventDurationMS(e)
		r.duration = &d
	}
}

// failureOutcome separates a human rejection from a failed attempt.
func failureOutcome(kind string) string {
	if kind == "approval_rejected" {
		return outcomeRejected
	}
	return outcomeFailed
}

// add folds one workflow's attempts into p. recovered reports whether a
// recovery ID of that workflow completed.
func (p Performance) add(workflow string, records []*attemptRecord, recovered func(string) bool) {
	for _, r := range records {
		origin := orUnknown(r.origin)
		if p[origin] == nil {
			p[origin] = map[string]map[string]*AttemptStats{}
		}
		for dimension, value := range r.dimensions {
			if p[origin][dimension] == nil {
				p[origin][dimension] = map[string]*AttemptStats{}
			}
			value = orUnknown(value)
			s := p[origin][dimension][value]
			if s == nil {
				s = &AttemptStats{Outcomes: map[string]int{}, episodes: map[string]bool{}}
				p[origin][dimension][value] = s
			}
			s.Attempts++
			s.Outcomes[r.outcome]++
			if r.duration != nil {
				s.durations = append(s.durations, *r.duration)
			}
			if r.recoveryID != "" {
				episode := workflow + "|" + r.recoveryID
				if !s.episodes[episode] {
					s.episodes[episode] = true
					s.Recoveries++
					if recovered(r.recoveryID) {
						s.Recovered++
					}
				}
			}
		}
	}
}

func (p Performance) finalize() {
	for _, dimensions := range p {
		for _, values := range dimensions {
			for _, s := range values {
				s.RecoveryRate = rate(s.Recovered, s.Recoveries)
				n := len(s.durations)
				if n == 0 {
					continue
				}
				sort.Slice(s.durations, func(i, j int) bool { return s.durations[i] < s.durations[j] })
				nearest := func(percent int) int64 { return s.durations[(percent*n+99)/100-1] }
				s.Latency = &Latency{Count: n, Min: s.durations[0], P50: nearest(50), P95: nearest(95), Max: s.durations[n-1]}
			}
		}
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
