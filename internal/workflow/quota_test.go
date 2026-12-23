package workflow

import (
	"context"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type waitRecorder struct {
	mu    sync.Mutex
	clock *fakeClock
	waits []time.Duration
}

func (w *waitRecorder) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	w.mu.Lock()
	w.waits = append(w.waits, d)
	w.mu.Unlock()
	if w.clock != nil {
		w.clock.Advance(d)
	}
	return nil
}

func (w *waitRecorder) Waits() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := append([]time.Duration{}, w.waits...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func newQuotaEngine(t *testing.T, repo, varRoot string, prov provider.TaskProvider, fallback bool) (*Engine, *fakeClock, *waitRecorder) {
	t.Helper()
	return newQuotaEngineForClock(t, repo, varRoot, prov, fallback, &fakeClock{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)})
}

func quotaFailure(req provider.Request, kind, message string, retryAfter time.Duration, resetAt time.Time, source string) (provider.Response, error) {
	return provider.Response{Provider: provider.ProviderMock, Model: "mock-model", Profile: req.Profile}, &provider.Error{
		Kind: kind, Message: message, RetryAfter: retryAfter, ResetAt: resetAt, RetryAfterSource: source,
	}
}

func findEvent(t *testing.T, evs []state.Event, typ, outcome, task string) state.Event {
	t.Helper()
	for _, e := range evs {
		if e.Type != typ || (outcome != "" && e.Outcome != outcome) || (task != "" && e.Task != task) {
			continue
		}
		return e
	}
	t.Fatalf("missing event %s/%s task=%s", typ, outcome, task)
	return state.Event{}
}

func findTaskStarted(t *testing.T, evs []state.Event, task string, attempt int) state.Event {
	t.Helper()
	for _, e := range evs {
		if e.Type == state.EventTaskStarted && e.Task == task && e.Attempt == attempt {
			return e
		}
	}
	t.Fatalf("missing task_started task=%s attempt=%d", task, attempt)
	return state.Event{}
}

func TestQuotaErrorRespectsRetryAfterAndCooldownExpiry(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var implPrimaryCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" && req.Profile == provider.ProfilePrimary && atomic.AddInt32(&implPrimaryCalls, 1) == 1 {
			return quotaFailure(req, provider.ErrQuota, "usage limit reached", 5*time.Second, time.Time{}, "retry_after")
		}
		return std(ctx, req)
	}}
	eng, clock, waiter := newQuotaEngine(t, repo, varRoot, prov, true)
	start := clock.Now()
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s", st.Status)
	}
	implTask := st.Task("impl")
	if implTask == nil || implTask.Attempts != 2 || implTask.FallbackUsed {
		t.Fatalf("impl state = %+v", implTask)
	}
	calls := prov.CallsFor("impl")
	if len(calls) != 2 || calls[0].Profile != provider.ProfilePrimary || calls[1].Profile != provider.ProfilePrimary {
		t.Fatalf("impl calls = %+v", calls)
	}
	if got := waiter.Waits(); len(got) != 1 || got[0] != 5*time.Second {
		t.Fatalf("cooldown waits = %v, want [5s]", got)
	}
	if got := clock.Now().Sub(start); got < 5*time.Second {
		t.Fatalf("clock advanced %v, want at least 5s", got)
	}
	evs := readEvents(t, varRoot, st.ID)
	cooldown := findEvent(t, evs, state.EventCooldown, "scheduled", "impl")
	if cooldown.Detail["classification"] != "quota" || cooldown.Detail["error_kind"] != provider.ErrQuota ||
		cooldown.Detail["retry_after_ms"] != float64(5000) || cooldown.Detail["cooldown_ms"] != float64(5000) ||
		cooldown.Detail["cooldown_capped"] != false || cooldown.Detail["retry_after_source"] != "retry_after" {
		t.Fatalf("cooldown detail = %+v", cooldown.Detail)
	}
	retry := findEvent(t, evs, state.EventRetry, "scheduled", "impl")
	if retry.Detail["classification"] != "quota" || retry.Detail["cooldown_ms"] != float64(5000) ||
		retry.Detail["error_kind"] != provider.ErrQuota || retry.Attempt != 1 {
		t.Fatalf("retry detail = %+v attempt=%d", retry.Detail, retry.Attempt)
	}
	started := findTaskStarted(t, evs, "impl", 2)
	if started.Detail["cooldown_wait_ms"] != float64(5000) || started.Detail["profile"] != provider.ProfilePrimary {
		t.Fatalf("attempt 2 task_started detail = %+v", started.Detail)
	}
	if len(st.ProviderCooldowns) != 0 {
		t.Fatalf("expired cooldown was not cleared: %+v", st.ProviderCooldowns)
	}
}

func TestQuotaCooldownPersistsAcrossResume(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var primaryCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" && req.Profile == provider.ProfilePrimary && atomic.AddInt32(&primaryCalls, 1) == 1 {
			return quotaFailure(req, provider.ErrQuota, "usage limit reached", 30*time.Second, time.Time{}, "retry_after")
		}
		return std(ctx, req)
	}}
	clock := &fakeClock{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	eng, _, _ := newQuotaEngineForClock(t, repo, varRoot, prov, true, clock)
	runCtx, cancel := context.WithCancel(context.Background())
	var sleepCalls int32
	eng.Sleep = func(waitCtx context.Context, d time.Duration) error {
		if atomic.AddInt32(&sleepCalls, 1) == 1 {
			cancel()
			return waitCtx.Err()
		}
		clock.Advance(d)
		return nil
	}
	st, err := eng.Run(runCtx, mockRunOptions(varRoot))
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("Run error = %v, want ErrStopped", err)
	}
	if st.Status != state.StatusStopped {
		t.Fatalf("stopped status = %s", st.Status)
	}
	implStopped := st.Task("impl")
	if implStopped == nil || implStopped.Attempts != 1 || implStopped.Status != state.TaskPending {
		t.Fatalf("stopped impl state = %+v", implStopped)
	}
	if _, ok := st.ProviderCooldowns[provider.ProfilePrimary]; !ok {
		t.Fatalf("cooldown was not persisted: %+v", st.ProviderCooldowns)
	}
	resumedEng, _, resumedWaits := newQuotaEngineForClock(t, repo, varRoot, prov, true, clock)
	resumed, err := resumedEng.Resume(context.Background(), st.ID)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != state.StatusCompleted {
		t.Fatalf("resumed status = %s", resumed.Status)
	}
	implResumed := resumed.Task("impl")
	if implResumed == nil || implResumed.Attempts != 2 || implResumed.FallbackUsed {
		t.Fatalf("resumed impl state = %+v", implResumed)
	}
	if got := resumedWaits.Waits(); len(got) != 1 || got[0] != 30*time.Second {
		t.Fatalf("resumed cooldown wait = %v, want [30s]", got)
	}
}

func TestQuotaCooldownBeyondMaxFallsBackEarlyWithoutIncreasingBudget(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(3, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" && req.Profile == provider.ProfilePrimary {
			return quotaFailure(req, provider.ErrQuota, "usage limit reached", 10*time.Minute, time.Time{}, "retry_after")
		}
		return std(ctx, req)
	}}
	eng, _, waiter := newQuotaEngine(t, repo, varRoot, prov, true)
	eng.Config.MaxCooldown = 2 * time.Minute
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s", st.Status)
	}
	implTask := st.Task("impl")
	if implTask == nil || implTask.Attempts != 2 || !implTask.FallbackUsed {
		t.Fatalf("impl state = %+v", implTask)
	}
	calls := prov.CallsFor("impl")
	if len(calls) != 2 || calls[0].Profile != provider.ProfilePrimary || calls[1].Profile != provider.ProfileFallback {
		t.Fatalf("impl calls = %+v", calls)
	}
	if got := waiter.Waits(); len(got) != 1 || got[0] != 2*time.Minute {
		t.Fatalf("subsequent primary work must observe only the bounded cooldown: %v", got)
	}
	evs := readEvents(t, varRoot, st.ID)
	implStarted := findTaskStarted(t, evs, "impl", 2)
	if implStarted.Detail["profile"] != provider.ProfileFallback {
		t.Fatalf("impl fallback attempt_started detail = %+v", implStarted.Detail)
	}
	if _, waited := implStarted.Detail["cooldown_wait_ms"]; waited {
		t.Fatalf("early fallback waited on primary cooldown: %+v", implStarted.Detail)
	}
	cooldown := findEvent(t, evs, state.EventCooldown, "scheduled", "impl")
	if cooldown.Detail["retry_after_ms"] != float64(600000) || cooldown.Detail["cooldown_ms"] != float64(120000) ||
		cooldown.Detail["cooldown_capped"] != true || cooldown.Detail["classification"] != "quota" {
		t.Fatalf("cooldown detail = %+v", cooldown.Detail)
	}
	fallback := findEvent(t, evs, state.EventFallback, "scheduled", "impl")
	if fallback.Detail["timing"] != "cooldown_exceeded" || fallback.Detail["reason"] != provider.ErrQuota ||
		fallback.Detail["classification"] != "quota" || fallback.Detail["cooldown_ms"] != float64(120000) ||
		fallback.Detail["attempt_next"] != float64(2) {
		t.Fatalf("fallback detail = %+v", fallback.Detail)
	}
	for _, e := range evs {
		if e.Type == state.EventRetry && e.Task == "impl" {
			t.Fatalf("unexpected retry event for early fallback: %+v", e)
		}
	}
}

func TestQuotaCooldownCappedWithoutFallbackWaitsBounded(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var implPrimaryCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" && req.Profile == provider.ProfilePrimary && atomic.AddInt32(&implPrimaryCalls, 1) == 1 {
			return quotaFailure(req, provider.ErrQuota, "usage limit reached", 10*time.Minute, time.Time{}, "retry_after")
		}
		return std(ctx, req)
	}}
	eng, _, waiter := newQuotaEngine(t, repo, varRoot, prov, false)
	eng.Config.MaxCooldown = 2 * time.Minute
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s", st.Status)
	}
	implTask := st.Task("impl")
	if implTask == nil || implTask.Attempts != 2 || implTask.FallbackUsed {
		t.Fatalf("impl state = %+v", implTask)
	}
	if got := waiter.Waits(); len(got) != 1 || got[0] != 2*time.Minute {
		t.Fatalf("bounded waits = %v, want [2m]", got)
	}
	evs := readEvents(t, varRoot, st.ID)
	retry := findEvent(t, evs, state.EventRetry, "scheduled", "impl")
	if retry.Detail["cooldown_ms"] != float64(120000) || retry.Detail["cooldown_capped"] != true {
		t.Fatalf("retry detail = %+v", retry.Detail)
	}
	if hasEvent(evs, state.EventFallback, "") {
		t.Fatalf("disabled fallback must not emit fallback event")
	}
}

func TestQuotaDefaultCooldownConcurrentDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := []state.TaskSpec{
		{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement", DependsOn: []string{}, Mutating: true, WriteScope: []string{"README.md"}, MaxAttempts: 2},
		{Key: "tests", Title: "Add tests", Skill: "testing", Objective: "Test", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "docs", Title: "Update docs", Skill: "documentation", Objective: "Document", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "review", Title: "Review", Skill: "review", Objective: "Review", DependsOn: []string{"tests", "docs"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "release", Title: "Release", Skill: "release", Objective: "Release", DependsOn: []string{"review"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
	}
	std := standardHandler(plan)
	firstBatch := make(chan struct{})
	var closeOnce sync.Once
	var seenMu sync.Mutex
	seen := map[string]bool{}
	var afterWaitMu sync.Mutex
	var afterWaitTimes []time.Time
	clock := &fakeClock{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		switch req.TaskKey {
		case "tests", "docs":
			if req.Profile != provider.ProfilePrimary {
				t.Errorf("%s quota task used non-primary profile %q", req.TaskKey, req.Profile)
			}
			if req.Attempt == 1 {
				seenMu.Lock()
				seen[req.TaskKey] = true
				allSeen := len(seen) == 2
				seenMu.Unlock()
				if allSeen {
					closeOnce.Do(func() { close(firstBatch) })
				}
				select {
				case <-firstBatch:
				case <-ctx.Done():
					return provider.Response{}, ctx.Err()
				}
				return quotaFailure(req, provider.ErrQuota, "usage limit reached", 0, time.Time{}, "")
			}
			afterWaitMu.Lock()
			afterWaitTimes = append(afterWaitTimes, clock.Now())
			afterWaitMu.Unlock()
			if req.TaskKey == "docs" {
				return respWith(okResult("documented", art("docs.md", "Docs updated")), req.Profile), nil
			}
		}
		return std(ctx, req)
	}}
	eng, clockPtr, waiter := newQuotaEngineForClock(t, repo, varRoot, prov, true, clock)
	eng.Config.QuotaCooldown = 5 * time.Second
	start := clockPtr.Now()
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s", st.Status)
	}
	for _, key := range []string{"tests", "docs"} {
		task := st.Task(key)
		if task == nil || task.Attempts != 2 || task.FallbackUsed {
			t.Fatalf("%s state = %+v", key, task)
		}
		if calls := prov.CallsFor(key); len(calls) != 2 {
			t.Fatalf("%s calls = %d, want 2", key, len(calls))
		}
	}
	if got := waiter.Waits(); len(got) != 2 || got[0] != 5*time.Second || got[1] != 5*time.Second {
		t.Fatalf("concurrent cooldown waits = %v, want [5s 5s]", got)
	}
	afterWaitMu.Lock()
	times := append([]time.Time{}, afterWaitTimes...)
	afterWaitMu.Unlock()
	if len(times) != 2 {
		t.Fatalf("retry calls = %d, want 2", len(times))
	}
	for _, at := range times {
		if at.Before(start.Add(5 * time.Second)) {
			t.Fatalf("concurrent retry dispatched at %v before cooldown deadline %v", at, start.Add(5*time.Second))
		}
	}
	evs := readEvents(t, varRoot, st.ID)
	for _, key := range []string{"tests", "docs"} {
		cooldown := findEvent(t, evs, state.EventCooldown, "scheduled", key)
		if cooldown.Detail["classification"] != "quota" || cooldown.Detail["cooldown_ms"] != float64(5000) ||
			cooldown.Detail["retry_after_source"] != "quota_default" {
			t.Fatalf("%s cooldown detail = %+v", key, cooldown.Detail)
		}
		started := findTaskStarted(t, evs, key, 2)
		if started.Detail["cooldown_wait_ms"] != float64(5000) {
			t.Fatalf("%s attempt 2 task_started detail = %+v", key, started.Detail)
		}
	}
}

func newQuotaEngineForClock(t *testing.T, repo, varRoot string, prov provider.TaskProvider, fallback bool, clock *fakeClock) (*Engine, *fakeClock, *waitRecorder) {
	t.Helper()
	waiter := &waitRecorder{clock: clock}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, fallback)
	eng.Clock = clock.Now
	eng.Sleep = waiter.Sleep
	return eng, clock, waiter
}

func TestBothProvidersUnavailableFailsWithAuditClassification(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(1, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			if req.Profile == provider.ProfilePrimary {
				return quotaFailure(req, provider.ErrQuota, "usage limit reached", 0, time.Time{}, "")
			}
			return quotaFailure(req, provider.ErrUnavailable, "service unavailable", 0, time.Time{}, "")
		}
		return std(ctx, req)
	}}
	eng, _, waiter := newQuotaEngine(t, repo, varRoot, prov, true)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatalf("expected workflow failure when both providers are unavailable")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) || st.Status != state.StatusFailed {
		t.Fatalf("unexpected error/status: %v / %+v", err, st)
	}
	implTask := st.Task("impl")
	if implTask == nil || implTask.Attempts != 2 || !implTask.FallbackUsed || implTask.Status != state.TaskFailed {
		t.Fatalf("impl state = %+v", implTask)
	}
	calls := prov.CallsFor("impl")
	if len(calls) != 2 || calls[0].Profile != provider.ProfilePrimary || calls[1].Profile != provider.ProfileFallback {
		t.Fatalf("impl calls = %+v", calls)
	}
	if got := waiter.Waits(); len(got) != 0 {
		t.Fatalf("both-provider failure must not wait for primary cooldown: %v", got)
	}
	evs := readEvents(t, varRoot, st.ID)
	fallback := findEvent(t, evs, state.EventFallback, "scheduled", "impl")
	if fallback.Detail["reason"] != provider.ErrQuota || fallback.Detail["classification"] != "quota" ||
		fallback.Detail["timing"] != "primary_exhausted" || fallback.Detail["attempt_next"] != float64(2) {
		t.Fatalf("fallback detail = %+v", fallback.Detail)
	}
	failed := findEvent(t, evs, state.EventTaskFailed, provider.ErrUnavailable, "impl")
	if failed.Detail["classification"] != "availability" || failed.Detail["reason"] != "service unavailable" {
		t.Fatalf("task_failed detail = %+v", failed.Detail)
	}
}

func TestTaskFailureAuditClassification(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var implCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" && atomic.AddInt32(&implCalls, 1) == 1 {
			res := okResult("task failed", art("impl.md", "failed"))
			res.Status = "FAILED"
			return respWith(res, req.Profile), nil
		}
		return std(ctx, req)
	}}
	eng, _, _ := newQuotaEngine(t, repo, varRoot, prov, true)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s", st.Status)
	}
	evs := readEvents(t, varRoot, st.ID)
	retry := findEvent(t, evs, state.EventRetry, "scheduled", "impl")
	if retry.Detail["classification"] != "task_failure" {
		t.Fatalf("task failure retry classification = %+v", retry.Detail)
	}
	if _, ok := retry.Detail["cooldown_ms"]; ok {
		t.Fatalf("task failure must not record cooldown: %+v", retry.Detail)
	}
}
