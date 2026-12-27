package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Metrics struct {
	Workflows              int      `json:"workflows"`
	TerminalWorkflows      int      `json:"terminal_workflows"`
	CompletedWorkflows     int      `json:"completed_workflows"`
	FailedWorkflows        int      `json:"failed_workflows"`
	SuccessRate            *float64 `json:"success_rate"`
	TasksCompleted         int      `json:"tasks_completed"`
	TasksFailed            int      `json:"tasks_failed"`
	TaskSuccessRate        *float64 `json:"task_success_rate"`
	RetryWorkflows         int      `json:"retry_workflows"`
	RetryEvents            int      `json:"retry_events"`
	RetryFrequency         *float64 `json:"retry_frequency"`
	FallbackWorkflows      int      `json:"fallback_workflows"`
	FallbackEvents         int      `json:"fallback_events"`
	FallbackFrequency      *float64 `json:"fallback_frequency"`
	RollbackWorkflows      int      `json:"rollback_workflows"`
	RollbackEvents         int      `json:"rollback_events"`
	RollbackFrequency      *float64 `json:"rollback_frequency"`
	MTTRSeconds            *float64 `json:"mttr_seconds"`
	RecoveredCount         int      `json:"recovered_count"`
	UnrecoveredRecoveries  int      `json:"unrecovered_recoveries"`
	EndToEndLatencySeconds *float64 `json:"end_to_end_latency_seconds"`
	// ActiveLatencySeconds is end-to-end latency without operator waiting.
	ActiveLatencySeconds       *float64          `json:"active_latency_seconds"`
	OperatorWait               OperatorWait      `json:"operator_wait"`
	ProviderSeconds            float64           `json:"provider_seconds"`
	VerificationSeconds        float64           `json:"verification_seconds"`
	TaskAttempts               int               `json:"task_attempts"`
	AttemptsByOrigin           map[string]int    `json:"attempts_by_origin"`
	AttemptsByProvider         map[string]int    `json:"attempts_by_provider"`
	AttemptsByModel            map[string]int    `json:"attempts_by_model"`
	ReviewerAttempts           int               `json:"reviewer_attempts"`
	ReviewerAttemptsByOrigin   map[string]int    `json:"reviewer_attempts_by_origin"`
	ReviewerAttemptsByProvider map[string]int    `json:"reviewer_attempts_by_provider"`
	ReviewerAttemptsByModel    map[string]int    `json:"reviewer_attempts_by_model"`
	ReviewerOutcomes           map[string]int    `json:"reviewer_outcomes"`
	ReviewerDurationMS         int64             `json:"reviewer_duration_ms"`
	WorkflowsByOrigin          map[string]int    `json:"workflows_by_origin"`
	ControlledFaultWorkflows   int               `json:"controlled_fault_workflows"`
	InfrastructureFailures     int               `json:"infrastructure_failures"`
	AttemptPerformance         Performance       `json:"attempt_performance"`
	Parallelism                Parallelism       `json:"parallelism"`
	Usage                      Usage             `json:"usage"`
	WorkflowDetails            []WorkflowSummary `json:"workflow_details,omitempty"`
}

type WorkflowSummary struct {
	OperatorWait OperatorWait   `json:"operator_wait"`
	Parallelism  Parallelism    `json:"parallelism"`
	Usage        Usage          `json:"usage"`
	ID           string         `json:"id"`
	Name         string         `json:"name,omitempty"`
	Status       string         `json:"status"`
	Origin       string         `json:"origin,omitempty"`
	StartedAt    string         `json:"started_at,omitempty"`
	EndedAt      string         `json:"ended_at,omitempty"`
	TasksDone    int            `json:"tasks_completed"`
	TasksFail    int            `json:"tasks_failed"`
	Retries      int            `json:"retry_events"`
	Fallbacks    int            `json:"fallback_events"`
	Rollbacks    int            `json:"rollback_events"`
	Attempts     int            `json:"task_attempts"`
	Origins      map[string]int `json:"attempts_by_origin,omitempty"`
	Providers    map[string]int `json:"attempts_by_provider,omitempty"`
	Models       map[string]int `json:"attempts_by_model,omitempty"`
}

type recoveryRecord struct {
	started   time.Time
	completed time.Time
	done      bool
}

type workflowAccum struct {
	id           string
	name         string
	start        time.Time
	terminal     string
	terminalAt   time.Time
	origin       string
	retries      int
	fallbacks    int
	rollbacks    int
	tasksDone    int
	tasksFail    int
	attempts     int
	origins      map[string]int
	providers    map[string]int
	models       map[string]int
	reviews      map[string]bool
	revAttempts  int
	revOrigins   map[string]int
	revProviders map[string]int
	revModels    map[string]int
	revOutcomes  map[string]int
	revDuration  int64
	hasFault     bool
	infra        bool
	recoveries   map[string]*recoveryRecord
	taskOutcome  map[string]string
	attemptsSeen map[string]*attemptRecord
	records      []*attemptRecord
	events       []Event
	current      map[string]*attemptRecord // latest attempt per task
}

func rate(num, den int) *float64 {
	if den == 0 {
		return nil
	}
	v := float64(num) / float64(den)
	return &v
}

func eventRecoveryID(e Event) string {
	if e.Detail == nil {
		return ""
	}
	if v, ok := e.Detail["recovery_id"]; ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func eventPlanRevision(e Event) int {
	if e.Detail == nil {
		return 0
	}
	switch v := e.Detail["plan_revision"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case jsonNumber:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return 0
}

// jsonNumber avoids importing encoding/json just for the interface assertion.
type jsonNumber interface {
	Int64() (int64, error)
}

// ComputeMetrics derives reliability metrics strictly from recorded events.
func ComputeMetrics(events []Event) Metrics {
	workflows := map[string]*workflowAccum{}
	order := []string{}
	get := func(id string) *workflowAccum {
		if a, ok := workflows[id]; ok {
			return a
		}
		a := &workflowAccum{
			id:           id,
			origins:      map[string]int{},
			providers:    map[string]int{},
			models:       map[string]int{},
			reviews:      map[string]bool{},
			revOrigins:   map[string]int{},
			revProviders: map[string]int{},
			revModels:    map[string]int{},
			revOutcomes:  map[string]int{},
			recoveries:   map[string]*recoveryRecord{},
			taskOutcome:  map[string]string{},
			attemptsSeen: map[string]*attemptRecord{},
			current:      map[string]*attemptRecord{},
		}
		workflows[id] = a
		order = append(order, id)
		return a
	}
	for _, e := range events {
		if e.Workflow == "" {
			continue
		}
		a := get(e.Workflow)
		a.events = append(a.events, e)
		switch e.Type {
		case EventWorkflowStarted:
			if a.start.IsZero() {
				a.start = e.Time
			}
			if e.Origin != "" {
				a.origin = e.Origin
			}
			if a.name == "" && e.Detail != nil {
				if name, ok := e.Detail["name"].(string); ok && name != "" {
					a.name = name
				}
			}
		case EventWorkflowCompleted:
			a.terminal = "completed"
			a.terminalAt = e.Time
		case EventWorkflowFailed:
			a.terminal = "failed"
			a.terminalAt = e.Time
			if e.Detail != nil {
				if reason, ok := e.Detail["reason"].(string); ok && strings.Contains(reason, "infrastructure failure") {
					a.infra = true
				}
			}
		case EventTaskStarted:
			// Attempts restored after a graceful stop or rerun after clarification reuse
			// the same attempt number; count each (task, plan revision, attempt) once.
			key := e.Task + "|" + strconv.Itoa(eventPlanRevision(e)) + "|" + strconv.Itoa(e.Attempt)
			record := a.attemptsSeen[key]
			restarted := record != nil
			if restarted && !record.open() {
				continue
			}
			if !restarted {
				record = &attemptRecord{}
				a.attemptsSeen[key] = record
				a.records = append(a.records, record)
			}
			record.origin, record.outcome = e.Origin, outcomeIncomplete
			record.dimensions = map[string]string{}
			for _, dimension := range []string{"provider", "model", "profile", "skill"} {
				record.dimensions[dimension] = detailString(e, dimension)
			}
			a.current[e.Task] = record
			if restarted {
				continue
			}
			a.attempts++
			if e.Origin != "" {
				a.origins[e.Origin]++
				if e.Origin == OriginControlledFault {
					a.hasFault = true
				}
			}
			if e.Detail != nil {
				if p, ok := e.Detail["provider"].(string); ok && p != "" {
					a.providers[p]++
				}
				if m, ok := e.Detail["model"].(string); ok && m != "" {
					a.models[m]++
				}
			}
			if detailString(e, "skill") == "review" {
				a.reviews[e.Task] = true
				a.revAttempts++
				if e.Origin != "" {
					a.revOrigins[e.Origin]++
				}
				if p := detailString(e, "provider"); p != "" {
					a.revProviders[p]++
				}
				if m := detailString(e, "model"); m != "" {
					a.revModels[m]++
				}
			} else {
				// A reused task key is no longer a review when a task_started
				// event lacks or disagrees with the optional skill detail.
				delete(a.reviews, e.Task)
			}
		case EventWorkflowStopped:
			for _, r := range a.current {
				if r.outcome == outcomeIncomplete {
					r.outcome = outcomeInterrupted
				}
			}
		case EventTaskCompleted:
			if r := a.current[e.Task]; r != nil {
				outcome := outcomeCompleted
				if e.Outcome == "CHANGES_REQUIRED" {
					outcome = outcomeChangesRequired
				}
				r.finish(outcome, e)
			}
			if e.Task != "" {
				a.taskOutcome[e.Task] = "completed"
			}
			if a.reviews[e.Task] || isReviewEvent(e) {
				outcome := e.Outcome
				if outcome == "" {
					outcome = detailString(e, "result_status")
				}
				if outcome != "" {
					a.revOutcomes[outcome]++
				}
				a.revDuration += eventDurationMS(e)
			}
		case EventTaskFailed:
			if r := a.current[e.Task]; r != nil {
				r.finish(failureOutcome(e.Outcome), e)
			}
			if e.Task != "" {
				a.taskOutcome[e.Task] = "failed"
			}
			if e.Outcome == "infrastructure" {
				a.infra = true
			}
			if a.reviews[e.Task] || isReviewEvent(e) {
				outcome := e.Outcome
				if outcome == "" {
					outcome = "failed"
				}
				a.revOutcomes[outcome]++
				a.revDuration += eventDurationMS(e)
			}
		case EventRetry:
			if r := a.current[e.Task]; r != nil {
				r.finish(failureOutcome(detailString(e, "reason")), e)
			}
			a.retries++
			if a.reviews[e.Task] || isReviewEvent(e) {
				a.revDuration += eventDurationMS(e)
			}
		case EventFallback:
			if r := a.current[e.Task]; r != nil {
				r.finish(failureOutcome(detailString(e, "reason")), e)
			}
			a.fallbacks++
		case EventRollback:
			a.rollbacks++
		case EventRecoveryStarted:
			id := eventRecoveryID(e)
			if id == "" {
				id = fmt.Sprintf("%s#%d", e.Workflow, e.Seq)
			}
			if _, ok := a.recoveries[id]; !ok {
				a.recoveries[id] = &recoveryRecord{started: e.Time}
			}
			if r := a.current[e.Task]; r != nil && (r.outcome == outcomeFailed || r.outcome == outcomeRejected) {
				r.recoveryID = id
			}
		case EventRecoveryCompleted:
			id := eventRecoveryID(e)
			if id == "" {
				id = fmt.Sprintf("%s#%d", e.Workflow, e.Seq)
			}
			if r, ok := a.recoveries[id]; ok && !r.done {
				r.completed = e.Time
				r.done = true
			}
		}
	}

	for _, a := range workflows {
		for _, outcome := range a.taskOutcome {
			if outcome == "completed" {
				a.tasksDone++
			} else {
				a.tasksFail++
			}
		}
	}

	m := Metrics{
		Workflows:                  len(order),
		AttemptsByOrigin:           map[string]int{},
		AttemptsByProvider:         map[string]int{},
		AttemptsByModel:            map[string]int{},
		ReviewerAttemptsByOrigin:   map[string]int{},
		ReviewerAttemptsByProvider: map[string]int{},
		ReviewerAttemptsByModel:    map[string]int{},
		ReviewerOutcomes:           map[string]int{},
		WorkflowsByOrigin:          map[string]int{},
		AttemptPerformance:         Performance{},
	}
	var mttrSum float64
	var e2eSum float64
	var e2eCount int
	var activeSum float64
	for _, id := range order {
		a := workflows[id]
		ws := WorkflowSummary{
			ID:        a.id,
			Name:      a.name,
			Origin:    a.origin,
			TasksDone: a.tasksDone,
			TasksFail: a.tasksFail,
			Retries:   a.retries,
			Fallbacks: a.fallbacks,
			Rollbacks: a.rollbacks,
			Attempts:  a.attempts,
			Origins:   a.origins,
			Providers: a.providers,
			Models:    a.models,
		}
		ws.OperatorWait = operatorWait(a.events)
		m.OperatorWait.add(ws.OperatorWait)
		ws.Parallelism = computeParallelism(a.events)
		m.Parallelism.add(ws.Parallelism)
		ws.Usage = computeUsage(a.events)
		ws.Usage.AttemptsWithoutUsage = max(a.attempts-ws.Usage.Attempts, 0)
		m.Usage.add(ws.Usage)
		providerSeconds, verificationSeconds := recordedSeconds(a.events)
		m.ProviderSeconds += providerSeconds
		m.VerificationSeconds += verificationSeconds
		if !a.start.IsZero() {
			ws.StartedAt = a.start.UTC().Format(time.RFC3339Nano)
		}
		if a.terminal != "" {
			ws.Status = a.terminal
			m.TerminalWorkflows++
			if a.terminal == "completed" {
				m.CompletedWorkflows++
			} else {
				m.FailedWorkflows++
			}
			if a.retries > 0 {
				m.RetryWorkflows++
			}
			if a.fallbacks > 0 {
				m.FallbackWorkflows++
			}
			if a.rollbacks > 0 {
				m.RollbackWorkflows++
			}
			if !a.start.IsZero() && !a.terminalAt.IsZero() {
				d := a.terminalAt.Sub(a.start).Seconds()
				if d >= 0 {
					e2eSum += d
					activeSum += max(d-ws.OperatorWait.TotalSeconds, 0)
					e2eCount++
				}
			}
			if !a.terminalAt.IsZero() {
				ws.EndedAt = a.terminalAt.UTC().Format(time.RFC3339Nano)
			}
		} else {
			ws.Status = "in_progress"
		}
		m.RetryEvents += a.retries
		m.FallbackEvents += a.fallbacks
		m.RollbackEvents += a.rollbacks
		m.TasksCompleted += a.tasksDone
		m.TasksFailed += a.tasksFail
		m.TaskAttempts += a.attempts
		for origin, n := range a.origins {
			m.AttemptsByOrigin[origin] += n
		}
		for providerName, n := range a.providers {
			m.AttemptsByProvider[providerName] += n
		}
		for modelName, n := range a.models {
			m.AttemptsByModel[modelName] += n
		}
		m.ReviewerAttempts += a.revAttempts
		m.ReviewerDurationMS += a.revDuration
		for origin, n := range a.revOrigins {
			m.ReviewerAttemptsByOrigin[origin] += n
		}
		for providerName, n := range a.revProviders {
			m.ReviewerAttemptsByProvider[providerName] += n
		}
		for modelName, n := range a.revModels {
			m.ReviewerAttemptsByModel[modelName] += n
		}
		for outcome, n := range a.revOutcomes {
			m.ReviewerOutcomes[outcome] += n
		}
		if a.origin != "" {
			m.WorkflowsByOrigin[a.origin]++
		}
		if a.hasFault {
			m.ControlledFaultWorkflows++
		}
		if a.infra {
			m.InfrastructureFailures++
		}
		for _, r := range a.recoveries {
			if r.done {
				if d := r.completed.Sub(r.started).Seconds(); d >= 0 {
					mttrSum += d
					m.RecoveredCount++
				}
			} else {
				m.UnrecoveredRecoveries++
			}
		}
		m.AttemptPerformance.add(a.id, a.records, func(id string) bool {
			r := a.recoveries[id]
			return r != nil && r.done
		})
		m.WorkflowDetails = append(m.WorkflowDetails, ws)
	}

	m.AttemptPerformance.finalize()
	m.Parallelism.finalize()
	m.SuccessRate = rate(m.CompletedWorkflows, m.TerminalWorkflows)
	m.TaskSuccessRate = rate(m.TasksCompleted, m.TasksCompleted+m.TasksFailed)
	m.RetryFrequency = rate(m.RetryWorkflows, m.TerminalWorkflows)
	m.FallbackFrequency = rate(m.FallbackWorkflows, m.TerminalWorkflows)
	m.RollbackFrequency = rate(m.RollbackWorkflows, m.TerminalWorkflows)
	if m.RecoveredCount > 0 {
		v := mttrSum / float64(m.RecoveredCount)
		m.MTTRSeconds = &v
	}
	if e2eCount > 0 {
		v := e2eSum / float64(e2eCount)
		m.EndToEndLatencySeconds = &v
		active := activeSum / float64(e2eCount)
		m.ActiveLatencySeconds = &active
	}
	return m
}

func jsonNumberDetail(e Event, key string) int64 {
	if e.Detail == nil {
		return 0
	}
	switch v := e.Detail[key].(type) {
	case float64:
		return int64(v)
	case int:
		return int64(v)
	case int64:
		return v
	case jsonNumber:
		if n, err := v.Int64(); err == nil {
			return n
		}
	}
	return 0
}

func eventDurationMS(e Event) int64 {
	return jsonNumberDetail(e, "duration_ms")
}

func detailString(e Event, key string) string {
	if e.Detail == nil {
		return ""
	}
	s, _ := e.Detail[key].(string)
	return s
}

func isReviewEvent(e Event) bool {
	if e.Detail == nil {
		return false
	}
	if skill, ok := e.Detail["skill"].(string); ok && skill == "review" {
		return true
	}
	_, ok := e.Detail["review_independent"]
	return ok
}

// ScanWorkflowEvents reads every workflow's events.jsonl under varRoot.
func ScanWorkflowEvents(varRoot string) ([]Event, error) {
	ids, err := ListWorkflowIDs(varRoot)
	if err != nil {
		return nil, err
	}
	var all []Event
	for _, id := range ids {
		path := filepath.Join(varRoot, "workflows", id, "events.jsonl")
		evs, err := ReadEvents(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		all = append(all, evs...)
	}
	return all, nil
}
