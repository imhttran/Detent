package state

import (
	"encoding/json"
	"math"
	"sort"
	"time"
)

// TaskInterval is one closed execution stretch of a task attempt. It starts at
// task_started and ends at the first execution boundary recorded before the
// batch barrier (or, for legacy logs, at the first result, failure, retry,
// fallback, approval or clarification request, replan, or workflow terminal
// event).
type TaskInterval struct {
	Task      string    `json:"task"`
	Attempt   int       `json:"attempt,omitempty"`
	Revision  int       `json:"plan_revision,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Seconds   float64   `json:"seconds"`
}

// CriticalPathEstimate is the longest dependency-weighted path in one applied
// plan revision. It is derived from plan structure and observed task intervals,
// so it is an estimate rather than a guarantee.
type CriticalPathEstimate struct {
	PlanRevision     int      `json:"plan_revision"`
	EstimatedSeconds float64  `json:"estimated_seconds"`
	Tasks            []string `json:"tasks"`
}

// Parallelism summarizes observed task concurrency and estimates derived from
// plan and execution events. Measured fields come from task intervals only;
// fields named "estimated_*" are explicitly labeled estimates.
type Parallelism struct {
	TaskIntervals                 []TaskInterval         `json:"task_intervals,omitempty"`
	TaskSeconds                   float64                `json:"task_seconds"`
	BusySeconds                   float64                `json:"busy_seconds"`
	ElapsedSeconds                float64                `json:"elapsed_seconds"`
	OverlapSeconds                float64                `json:"overlap_seconds"`
	PeakConcurrency               int                    `json:"peak_concurrency"`
	AverageConcurrency            *float64               `json:"average_concurrency"`
	OpenIntervals                 int                    `json:"open_intervals,omitempty"`
	EstimatedSavingsSeconds       float64                `json:"estimated_savings_seconds"`
	EstimatedCriticalPathSeconds  *float64               `json:"estimated_critical_path_seconds"`
	EstimatedCriticalPaths        []CriticalPathEstimate `json:"estimated_critical_paths,omitempty"`
	EstimatedPotentialParallelism *float64               `json:"estimated_potential_parallelism"`
	EstimatedPotentialSavings     *float64               `json:"estimated_potential_savings_seconds"`

	// missingPlan marks an aggregate containing measured task work from a
	// workflow without a plan event, so its potential estimate is omitted.
	missingPlan bool
}

type planTask struct {
	Key        string   `json:"key"`
	Skill      string   `json:"skill,omitempty"`
	DependsOn  []string `json:"depends_on"`
	Mutating   bool     `json:"mutating"`
	HighImpact bool     `json:"high_impact"`
}

type openTaskInterval struct {
	task     string
	attempt  int
	revision int
	start    time.Time
}

func floatRate(num, den float64) *float64 {
	if den == 0 {
		return nil
	}
	v := num / den
	return &v
}

// computeParallelism derives observed intervals, overlap, peak concurrency and
// labeled plan estimates from one workflow's events.
func computeParallelism(events []Event) Parallelism {
	events = append([]Event(nil), events...)
	sort.SliceStable(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
	var p Parallelism
	open := map[string]openTaskInterval{}
	abandoned := 0
	var intervals []TaskInterval
	work := map[int]map[string]float64{}
	plans := map[int][]planTask{}
	revision := 1
	closeTask := func(task string, at time.Time) {
		o, ok := open[task]
		if !ok {
			return
		}
		delete(open, task)
		seconds := max(at.Sub(o.start).Seconds(), 0)
		intervals = append(intervals, TaskInterval{
			Task: o.task, Attempt: o.attempt, Revision: o.revision,
			StartedAt: o.start, EndedAt: at, Seconds: seconds,
		})
	}
	closeAll := func(at time.Time) {
		tasks := make([]string, 0, len(open))
		for task := range open {
			tasks = append(tasks, task)
		}
		sort.Strings(tasks)
		for _, task := range tasks {
			closeTask(task, at)
		}
	}
	abandonTask := func(task string) {
		if _, ok := open[task]; !ok {
			return
		}
		delete(open, task)
		abandoned++
	}
	abandonAll := func() {
		for task := range open {
			delete(open, task)
			abandoned++
		}
	}
	for _, e := range events {
		if e.Workflow == "" {
			continue
		}
		rev := eventPlanRevision(e)
		switch e.Type {
		case EventWorkflowStarted:
			// A resumed session after a crash has no end event for attempts that
			// were in flight; keep them unmeasurable instead of closing them at
			// the next task start.
			abandonAll()
		case EventPlan:
			if rev > 0 {
				revision = rev
				if tasks := planTasksFromDetail(e.Detail); len(tasks) > 0 {
					plans[rev] = tasks
				}
			}
		case EventTaskStarted:
			if rev <= 0 {
				rev = revision
			}
			if rev > 0 {
				revision = rev
			}
			if e.Task != "" {
				// A replacement attempt without an execution boundary means the
				// previous attempt ended abnormally (for example a crash).
				abandonTask(e.Task)
				open[e.Task] = openTaskInterval{task: e.Task, attempt: e.Attempt, revision: rev, start: e.Time}
			}
		case EventTaskExecutionEnded:
			closeTask(e.Task, e.Time)
		case EventTaskCompleted, EventTaskFailed, EventRetry, EventFallback:
			closeTask(e.Task, e.Time)
		case EventApproval, EventClarification:
			if e.Outcome == "requested" {
				// Results are processed after a batch has finished executing, so no
				// task is still running when a checkpoint opens a human wait.
				closeAll(e.Time)
			}
		case EventReplan:
			if e.Outcome == "scheduled" {
				closeAll(e.Time)
			}
		case EventWorkflowStopped, EventWorkflowFailed, EventWorkflowCompleted:
			closeAll(e.Time)
		}
		if e.Type == EventReplan {
			if to := int(jsonNumberDetail(e, "to_revision")); to > 0 {
				revision = to
			}
		}
	}
	p.OpenIntervals = abandoned + len(open)
	sort.SliceStable(intervals, func(i, j int) bool {
		a, b := intervals[i], intervals[j]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		if a.Task != b.Task {
			return a.Task < b.Task
		}
		if a.Attempt != b.Attempt {
			return a.Attempt < b.Attempt
		}
		if a.Revision != b.Revision {
			return a.Revision < b.Revision
		}
		return a.EndedAt.Before(b.EndedAt)
	})
	p.TaskIntervals = intervals

	type boundary struct {
		at    time.Time
		delta int
	}
	var bounds []boundary
	var earliest, latest time.Time
	for _, iv := range intervals {
		if work[iv.Revision] == nil {
			work[iv.Revision] = map[string]float64{}
		}
		work[iv.Revision][iv.Task] += iv.Seconds
		p.TaskSeconds += iv.Seconds
		if iv.Seconds <= 0 {
			continue
		}
		if earliest.IsZero() || iv.StartedAt.Before(earliest) {
			earliest = iv.StartedAt
		}
		if latest.IsZero() || iv.EndedAt.After(latest) {
			latest = iv.EndedAt
		}
		bounds = append(bounds, boundary{iv.StartedAt, 1}, boundary{iv.EndedAt, -1})
	}
	if !earliest.IsZero() && !latest.IsZero() {
		p.ElapsedSeconds = max(latest.Sub(earliest).Seconds(), 0)
	}
	sort.Slice(bounds, func(i, j int) bool { return bounds[i].at.Before(bounds[j].at) })
	var active, peak int
	var busy, overlap float64
	var prev time.Time
	havePrev := false
	for i := 0; i < len(bounds); {
		at := bounds[i].at
		if havePrev {
			dt := at.Sub(prev).Seconds()
			if dt > 0 {
				if active >= 1 {
					busy += dt
				}
				if active >= 2 {
					overlap += dt
				}
			}
		}
		delta := 0
		for i < len(bounds) && bounds[i].at.Equal(at) {
			delta += bounds[i].delta
			i++
		}
		active += delta
		if active > peak {
			peak = active
		}
		prev, havePrev = at, true
	}
	p.BusySeconds = busy
	p.OverlapSeconds = overlap
	p.PeakConcurrency = peak

	revisions := make([]int, 0, len(plans))
	for rev := range plans {
		revisions = append(revisions, rev)
	}
	sort.Ints(revisions)
	var criticalTotal float64
	for _, rev := range revisions {
		seconds, path := criticalPath(plans[rev], work[rev])
		criticalTotal += seconds
		p.EstimatedCriticalPaths = append(p.EstimatedCriticalPaths, CriticalPathEstimate{
			PlanRevision: rev, EstimatedSeconds: seconds, Tasks: path,
		})
	}
	if len(revisions) > 0 {
		v := criticalTotal
		p.EstimatedCriticalPathSeconds = &v
	}
	p.finalize()
	return p
}

func (p *Parallelism) finalize() {
	p.AverageConcurrency = floatRate(p.TaskSeconds, p.ElapsedSeconds)
	p.EstimatedSavingsSeconds = max(p.TaskSeconds-p.BusySeconds, 0)
	if p.EstimatedCriticalPathSeconds != nil && *p.EstimatedCriticalPathSeconds > 0 && !p.missingPlan {
		p.EstimatedPotentialParallelism = floatRate(p.TaskSeconds, *p.EstimatedCriticalPathSeconds)
		savings := max(p.TaskSeconds-*p.EstimatedCriticalPathSeconds, 0)
		p.EstimatedPotentialSavings = &savings
	}
}

// add folds one workflow's parallelism into an aggregate. Intervals and
// per-revision critical paths remain per-workflow details.
func (p *Parallelism) add(o Parallelism) {
	p.TaskSeconds += o.TaskSeconds
	p.BusySeconds += o.BusySeconds
	p.ElapsedSeconds += o.ElapsedSeconds
	p.OverlapSeconds += o.OverlapSeconds
	p.OpenIntervals += o.OpenIntervals
	p.EstimatedSavingsSeconds += o.EstimatedSavingsSeconds
	if o.PeakConcurrency > p.PeakConcurrency {
		p.PeakConcurrency = o.PeakConcurrency
	}
	if o.EstimatedCriticalPathSeconds != nil {
		if p.EstimatedCriticalPathSeconds == nil {
			v := *o.EstimatedCriticalPathSeconds
			p.EstimatedCriticalPathSeconds = &v
		} else {
			*p.EstimatedCriticalPathSeconds += *o.EstimatedCriticalPathSeconds
		}
	} else if o.TaskSeconds > 0 {
		p.missingPlan = true
	}
}

func planTasksFromDetail(detail map[string]any) []planTask {
	if detail == nil {
		return nil
	}
	raw, ok := detail["tasks"]
	if !ok {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var tasks []planTask
	if err := json.Unmarshal(data, &tasks); err != nil {
		return nil
	}
	out := tasks[:0]
	for _, t := range tasks {
		if t.Key != "" {
			out = append(out, t)
		}
	}
	return out
}

// criticalPath finds the longest dependency-weighted path in a plan graph.
// Weights are observed task seconds; ties prefer more tasks and then the
// lexicographically smallest path for deterministic output.
func criticalPath(tasks []planTask, weights map[string]float64) (float64, []string) {
	byKey := make(map[string]planTask, len(tasks))
	for _, t := range tasks {
		byKey[t.Key] = t
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	type result struct {
		seconds float64
		tasks   []string
	}
	memo := map[string]result{}
	visiting := map[string]bool{}
	var visit func(string) result
	visit = func(key string) result {
		if r, ok := memo[key]; ok {
			return r
		}
		if visiting[key] {
			return result{seconds: weights[key], tasks: []string{key}}
		}
		visiting[key] = true
		best := result{seconds: weights[key], tasks: []string{key}}
		deps := append([]string(nil), byKey[key].DependsOn...)
		sort.Strings(deps)
		for _, dep := range deps {
			if _, ok := byKey[dep]; !ok || visiting[dep] {
				continue
			}
			sub := visit(dep)
			cand := result{
				seconds: sub.seconds + weights[key],
				tasks:   append(append([]string(nil), sub.tasks...), key),
			}
			if betterCriticalPath(cand.seconds, cand.tasks, best.seconds, best.tasks) {
				best = cand
			}
		}
		delete(visiting, key)
		memo[key] = best
		return best
	}
	var best result
	have := false
	for _, key := range keys {
		r := visit(key)
		if !have || betterCriticalPath(r.seconds, r.tasks, best.seconds, best.tasks) {
			best = r
			have = true
		}
	}
	if !have {
		return 0, nil
	}
	return best.seconds, best.tasks
}

func betterCriticalPath(aSeconds float64, aTasks []string, bSeconds float64, bTasks []string) bool {
	if math.Abs(aSeconds-bSeconds) > 1e-9 {
		return aSeconds > bSeconds
	}
	if len(aTasks) != len(bTasks) {
		return len(aTasks) > len(bTasks)
	}
	for i := range aTasks {
		if aTasks[i] != bTasks[i] {
			return aTasks[i] < bTasks[i]
		}
	}
	return false
}
