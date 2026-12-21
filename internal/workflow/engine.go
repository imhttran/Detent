package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/imhttran/Detent/internal/config"
	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

type WorkflowFailedError struct {
	WorkflowID string
	Reason     string
}

func (e *WorkflowFailedError) Error() string {
	return fmt.Sprintf("workflow %s failed: %s", e.WorkflowID, printable(e.Reason))
}

type RunOptions struct {
	Request    string
	Provider   string
	MockScript string
	Faults     []state.FaultSpec
}

type ProviderFactory func(cfg provider.Config, st *state.State) (provider.TaskProvider, error)
type VerifierFactory func(ws *workspace.Workspace) (Verifier, error)

type Engine struct {
	RepoRoot            string
	VarRoot             string
	SkillsRoot          string
	Target              config.Target
	Config              provider.Config
	Runner              workspace.Runner
	Clock               func() time.Time
	Prompter            Prompter
	ProviderFor         ProviderFactory
	VerifierFor         VerifierFactory
	MockFallbackEnabled bool
	VerifyTimeout       time.Duration
}

func (e *Engine) now() time.Time {
	if e.Clock != nil {
		return e.Clock().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) runner() workspace.Runner {
	if e.Runner != nil {
		return e.Runner
	}
	return workspace.ExecRunner{}
}

func (e *Engine) prompter() Prompter {
	if e.Prompter != nil {
		return e.Prompter
	}
	return NewTerminalPrompter()
}

func (e *Engine) providerFor(cfg provider.Config, st *state.State) (provider.TaskProvider, error) {
	if e.ProviderFor != nil {
		return e.ProviderFor(cfg, st)
	}
	switch st.Provider {
	case provider.ProviderClaude:
		return &provider.Claude{Config: cfg, Runner: e.runner()}, nil
	case provider.ProviderMock:
		script, err := provider.LoadMockScript(st.MockScript)
		if err != nil {
			return nil, err
		}
		return &provider.Mock{Script: script}, nil
	default:
		return nil, fmt.Errorf("workflow: unknown provider %q", st.Provider)
	}
}

func (e *Engine) skillsRoot() string {
	if e.SkillsRoot != "" {
		return e.SkillsRoot
	}
	return e.RepoRoot
}

func (e *Engine) policy() workspace.Policy {
	return workspace.NewPolicy(e.Target.ProtectedPaths, e.Target.AuthorizedWriteScopes)
}

func (e *Engine) verifierFor(ws *workspace.Workspace) (Verifier, error) {
	if e.VerifierFor != nil {
		return e.VerifierFor(ws)
	}
	return NewSandboxVerifier(ws, e.VerifyTimeout, e.Target.Verification)
}

func (e *Engine) config() provider.Config {
	cfg := e.Config.WithDefaults()
	cfg.Root = e.RepoRoot
	cfg.VarRoot = e.VarRoot
	return cfg
}

// configFor returns the effective provider configuration for a workflow. Role
// bindings persisted on the state take precedence so resumed workflows keep
// the provider/model selected when they started.
func (e *Engine) configFor(st *state.State) provider.Config {
	cfg := e.config()
	if st != nil {
		if st.PrimaryProvider != "" {
			cfg.PrimaryProvider = st.PrimaryProvider
		}
		if st.PrimaryModel != "" {
			cfg.PrimaryModel = st.PrimaryModel
		}
		if st.FallbackProvider != "" {
			cfg.FallbackProvider = st.FallbackProvider
		}
		if st.FallbackModel != "" {
			cfg.FallbackModel = st.FallbackModel
		}
		if st.FallbackConfigEnabled != nil {
			cfg.FallbackEnabled = *st.FallbackConfigEnabled
		}
	}
	return cfg
}

func (e *Engine) attemptIdentity(st *state.State, profile string) (string, string) {
	if st != nil && st.Provider == provider.ProviderMock {
		return provider.ProviderMock, "mock"
	}
	cfg := e.configFor(st)
	b, err := cfg.Binding(profile)
	if err != nil {
		if st != nil {
			return st.Provider, ""
		}
		return "", ""
	}
	return b.Provider, b.Model
}

func (e *Engine) Run(ctx context.Context, opts RunOptions) (*state.State, error) {
	if strings.TrimSpace(opts.Request) == "" {
		return nil, fmt.Errorf("workflow: request must not be empty")
	}
	if opts.Provider == "" {
		opts.Provider = provider.ProviderClaude
	}
	if opts.Provider != provider.ProviderClaude && opts.Provider != provider.ProviderMock {
		return nil, fmt.Errorf("workflow: unknown provider %q (use claude or mock)", opts.Provider)
	}
	if opts.Provider == provider.ProviderMock && strings.TrimSpace(opts.MockScript) == "" {
		return nil, fmt.Errorf("workflow: --mock-script is required for the mock provider")
	}
	if opts.Provider == provider.ProviderClaude && strings.TrimSpace(opts.MockScript) != "" {
		return nil, fmt.Errorf("workflow: --mock-script cannot be used with the claude provider")
	}
	for _, f := range opts.Faults {
		if err := ValidateFaultSpec(f); err != nil {
			return nil, err
		}
	}
	if err := skill.ValidateTree(e.skillsRoot()); err != nil {
		return nil, err
	}
	if err := e.policy().ValidateAuthorizedScopes(); err != nil {
		return nil, err
	}
	cfg := e.config()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("workflow: %w", err)
	}
	var fallbackEnabled bool
	if opts.Provider == provider.ProviderClaude {
		fb, err := provider.RequirePreflight(ctx, e.runner(), cfg)
		if err != nil {
			return nil, err
		}
		fallbackEnabled = fb
	} else {
		fallbackEnabled = e.MockFallbackEnabled && cfg.FallbackEnabled
	}
	mockScript := ""
	if opts.MockScript != "" {
		abs, err := filepath.Abs(opts.MockScript)
		if err != nil {
			return nil, err
		}
		mockScript = abs
	}
	now := e.now()
	id, err := state.NewID(now)
	if err != nil {
		return nil, err
	}
	store := state.NewStore(e.VarRoot, id)
	origin := state.OriginRealProvider
	if opts.Provider == provider.ProviderMock {
		origin = state.OriginMock
	}
	st := state.NewState(id, opts.Request, opts.Provider, origin, now)
	st.PrimaryProvider = cfg.PrimaryProvider
	st.PrimaryModel = cfg.PrimaryModel
	st.FallbackProvider = cfg.FallbackProvider
	st.FallbackModel = cfg.FallbackModel
	fallbackConfigEnabled := cfg.FallbackEnabled
	st.FallbackConfigEnabled = &fallbackConfigEnabled
	st.MockScript = mockScript
	st.FallbackEnabled = fallbackEnabled
	st.Faults = append([]state.FaultSpec{}, opts.Faults...)
	st.Brownfield = detectBrownfield(e.RepoRoot, opts.Request, e.Target.BrownfieldPaths)
	for _, spec := range SeedTaskSpecs(st.Brownfield) {
		st.Tasks = append(st.Tasks, state.TaskState{Spec: spec, Status: state.TaskPending, Revision: st.PlanRevision})
	}
	assignFaults(st)

	prov, err := e.providerFor(cfg, st)
	if err != nil {
		return nil, err
	}
	fpBefore, err := workspace.SourceFingerprint(e.RepoRoot)
	if err != nil {
		return nil, err
	}
	ws, err := workspace.Create(e.RepoRoot, e.VarRoot, id)
	if err != nil {
		return nil, err
	}
	fpAfter, err := workspace.SourceFingerprint(e.RepoRoot)
	if err != nil {
		return nil, err
	}
	if fpBefore != fpAfter {
		_ = os.RemoveAll(ws.Dir)
		_ = os.RemoveAll(ws.GitDir)
		return nil, fmt.Errorf("workflow: source repository changed while creating the isolated workspace")
	}
	st.SourceFingerprint = fpBefore
	st.Baseline = ws.Baseline
	st.WarmPending = true
	unlock, err := store.Lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := store.Save(st); err != nil {
		return nil, err
	}
	ev, err := state.OpenEvents(store.EventsPath(), e.Clock)
	if err != nil {
		return nil, err
	}
	defer ev.Close()
	s := &session{e: e, store: store, ws: ws, st: st, ev: ev, prov: prov, now: e.now}
	workflowProvider := st.Provider
	if opts.Provider == provider.ProviderClaude {
		if b, berr := cfg.Binding(provider.ProfilePrimary); berr == nil {
			workflowProvider = b.Provider
		}
	}
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowStarted, "started", st.Origin, map[string]any{
		"provider":          workflowProvider,
		"adapter":           st.Provider,
		"primary_provider":  cfg.PrimaryProvider,
		"primary_model":     cfg.PrimaryModel,
		"fallback_provider": cfg.FallbackProvider,
		"fallback_model":    cfg.FallbackModel,
		"fallback_enabled":  st.FallbackEnabled,
		"brownfield":        st.Brownfield,
		"plan_revision":     st.PlanRevision,
	})
	verifier, err := e.verifierFor(ws)
	if err != nil {
		return s.st, s.failWorkflow("create verifier: " + err.Error())
	}
	s.verifier = verifier
	if err := s.warmAndBaseline(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return s.stop(ctx)
		}
		return s.st, err
	}
	return s.run(ctx)
}

// warmAndBaseline runs before any provider dispatch, on the unmodified
// workspace.
func (s *session) warmAndBaseline(ctx context.Context) error {
	if err := s.verifier.Warm(ctx); err != nil {
		if ctx.Err() != nil {
			return context.Canceled
		}
		return s.failWorkflow("baseline verification warm-up failed: " + err.Error())
	}
	if err := s.ensureBaseline(ctx); err != nil {
		return err
	}
	nested, err := s.ws.NestedRepos()
	if err != nil {
		return err
	}
	if len(nested) > 0 {
		return s.failWorkflow("unsupported target: warm-up or baseline created a nested Git repository at " + nested[0])
	}
	s.st.WarmPending = false
	return s.save()
}

// reopenFailedTasks permits governed recovery of a failed workflow only when
// every failed task still has an unconsumed attempt within its existing budget.
// Attempt counts, approvals, artifacts, checkpoints, and history are unchanged.
func reopenFailedTasks(st *state.State) ([]*state.TaskState, error) {
	if st.Pending != nil {
		return nil, fmt.Errorf("workflow %s has a pending checkpoint; cannot reopen failed state", st.ID)
	}
	var failed []*state.TaskState
	for i := range st.Tasks {
		if st.Tasks[i].Status == state.TaskFailed {
			failed = append(failed, &st.Tasks[i])
		}
	}
	if len(failed) == 0 {
		return nil, fmt.Errorf("workflow %s failed without a recoverable task; start a new workflow", st.ID)
	}
	for _, t := range failed {
		if t.Unrecoverable {
			return nil, fmt.Errorf("workflow %s cannot resume: task %s failed a non-recoverable policy, security, or limit check; start a new workflow", st.ID, t.Spec.Key)
		}
		if t.Attempts >= t.Spec.MaxAttempts {
			return nil, fmt.Errorf("workflow %s cannot resume: task %s exhausted its attempt budget (%d/%d); start a new workflow", st.ID, t.Spec.Key, t.Attempts, t.Spec.MaxAttempts)
		}
	}
	for _, t := range failed {
		if t.LastError != "" {
			described := false
			for _, f := range t.Feedback {
				if f == t.LastError {
					described = true
					break
				}
			}
			if !described {
				t.Feedback = append(t.Feedback, t.LastError)
			}
		}
		t.LastError = ""
		t.Status = state.TaskPending
	}
	return failed, nil
}

// lockExisting locks a workflow without creating state for an unknown id.
func lockExisting(store *state.Store) (func(), error) {
	if _, err := os.Stat(store.StatePath()); err != nil {
		return nil, fmt.Errorf("workflow: %w", err)
	}
	return store.Lock()
}

func (e *Engine) Resume(ctx context.Context, id string) (*state.State, error) {
	if err := skill.ValidateTree(e.skillsRoot()); err != nil {
		return nil, err
	}
	if err := e.policy().ValidateAuthorizedScopes(); err != nil {
		return nil, err
	}
	store := state.NewStore(e.VarRoot, id)
	unlock, err := lockExisting(store)
	if err != nil {
		return nil, err
	}
	defer unlock()
	st, err := store.Load()
	if err != nil {
		return nil, err
	}
	if st.Status == state.StatusCompleted {
		return st, fmt.Errorf("workflow %s is already completed", id)
	}
	// Older states recorded no role bindings, and the built-in primary and
	// fallback have since swapped: defaulting them would silently rebind.
	if st.Provider == provider.ProviderClaude && (st.PrimaryProvider == "" || st.PrimaryModel == "" || st.FallbackProvider == "" || st.FallbackModel == "") {
		return st, fmt.Errorf("workflow %s predates saved provider bindings and cannot be resumed: finish it with the Detent version that started it, or start a new run", id)
	}
	prevStatus := st.Status
	recoveryMode := ""
	var reopenedTasks []*state.TaskState
	if st.Status == state.StatusFailed {
		var rerr error
		reopenedTasks, rerr = reopenFailedTasks(st)
		if rerr != nil {
			return st, rerr
		}
		recoveryMode = "failed_task_retry"
	}
	for _, f := range st.Faults {
		if err := ValidateFaultSpec(f); err != nil {
			return st, err
		}
	}
	cfg := e.configFor(st)
	if err := cfg.Validate(); err != nil {
		return st, fmt.Errorf("workflow: %w", err)
	}
	if st.Provider == provider.ProviderClaude {
		fb, err := provider.RequirePreflight(ctx, e.runner(), cfg)
		if err != nil {
			return st, err
		}
		st.FallbackEnabled = fb
	} else if st.Provider == provider.ProviderMock {
		st.FallbackEnabled = e.MockFallbackEnabled && cfg.FallbackEnabled
	} else {
		return st, fmt.Errorf("workflow: unknown provider %q", st.Provider)
	}
	prov, err := e.providerFor(cfg, st)
	if err != nil {
		return st, err
	}
	ws, err := workspace.Open(e.RepoRoot, e.VarRoot, id, st.Baseline)
	if err != nil {
		return st, err
	}
	verifier, err := e.verifierFor(ws)
	if err != nil {
		return st, err
	}
	ev, err := state.OpenEvents(store.EventsPath(), e.Clock)
	if err != nil {
		return st, err
	}
	defer ev.Close()
	s := &session{e: e, store: store, ws: ws, st: st, ev: ev, prov: prov, verifier: verifier, now: e.now}
	resumeDetail := map[string]any{"previous_status": string(prevStatus)}
	if recoveryMode != "" {
		resumeDetail["recovery"] = recoveryMode
	}
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowStarted, "resumed", st.Origin, resumeDetail)
	for _, t := range reopenedTasks {
		s.startRecovery(t, "resume", "failed_task_retry")
	}
	st.Status = state.StatusRunning
	if err := s.recoverOnResume(); err != nil {
		return st, err
	}
	// Warm runs unsandboxed, so it is repeated only if it never completed (state,
	// unlike the cache marker, is not writable by sandboxed code).
	prepare := s.ensureBaseline
	if st.WarmPending {
		prepare = s.warmAndBaseline
	}
	if _, err := os.Stat(s.baselineMarkerPath()); st.WarmPending || os.IsNotExist(err) {
		if berr := prepare(ctx); berr != nil {
			if errors.Is(berr, context.Canceled) {
				return s.stop(ctx)
			}
			return s.st, berr
		}
	}
	return s.run(ctx)
}

func detectBrownfield(root, request string, paths []string) bool {
	lower := strings.ToLower(request)
	if strings.Contains(lower, "brownfield") || strings.Contains(lower, "existing codebase") {
		return true
	}
	for _, rel := range paths {
		full := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(full)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			return true
		}
		found := false
		_ = filepath.WalkDir(full, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			found = true
			return filepath.SkipAll
		})
		if found {
			return true
		}
	}
	return false
}

func assignFaults(st *state.State) {
	for i := range st.Faults {
		f := &st.Faults[i]
		if f.TaskKey != "" && st.Task(f.TaskKey) != nil {
			continue
		}
		f.TaskKey = ""
		for _, t := range st.Tasks {
			if t.Spec.Skill == f.Skill {
				f.TaskKey = t.Spec.Key
				break
			}
		}
	}
}

type attemptInfo struct {
	key      string
	skill    string
	attempt  int
	profile  string
	origin   string
	fault    string
	revision int
	mutating bool
	provider string
	model    string
}

type attemptResult struct {
	info          attemptInfo
	resp          *provider.Response
	perr          *provider.Error
	fatalErr      error
	canceled      bool
	releaseVerify *workspace.Result
	releaseErr    error
	ignoreRules   []string // .gitignore files the provider added or changed
	provider      string
	model         string
	planted       []string // Claude settings found before provider launch
}

type session struct {
	e        *Engine
	store    *state.Store
	ws       *workspace.Workspace
	st       *state.State
	ev       *state.EventLog
	prov     provider.TaskProvider
	verifier Verifier
	now      func() time.Time
	auditErr error
	recovery int
}

func (s *session) save() error {
	s.st.UpdatedAt = s.now()
	return s.store.Save(s.st)
}

func (s *session) emit(actor, task string, attempt int, typ, outcome, origin string, detail map[string]any) {
	if s.auditErr != nil {
		return
	}
	_, err := s.ev.Append(state.Event{
		Actor:    actor,
		Workflow: s.st.ID,
		Task:     task,
		Attempt:  attempt,
		Type:     typ,
		Outcome:  outcome,
		Origin:   origin,
		Detail:   detail,
	})
	if err != nil {
		s.auditErr = err
	}
}

func (s *session) failWorkflow(reason string) error {
	s.st.Status = state.StatusFailed
	s.st.Pending = nil
	_ = s.save()
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowFailed, "failed", s.st.Origin, map[string]any{"reason": reason})
	return &WorkflowFailedError{WorkflowID: s.st.ID, Reason: reason}
}

func (s *session) completeWorkflow(subjectHash string) error {
	s.st.Status = state.StatusCompleted
	s.st.Pending = nil
	if err := s.save(); err != nil {
		return err
	}
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowCompleted, "completed", s.st.Origin, map[string]any{
		"plan_revision":        s.st.PlanRevision,
		"release_subject_hash": subjectHash,
	})
	return nil
}

func (s *session) baselineMarkerPath() string {
	return filepath.Join(s.ws.CacheDir, "baseline.ok")
}

// ensureBaseline proves the wrapper and sandboxed build work on the unmodified
// workspace before any provider request is dispatched.
func (s *session) ensureBaseline(ctx context.Context) error {
	res, err := s.verifier.Baseline(ctx)
	if ctx.Err() != nil || res.Canceled {
		return context.Canceled
	}
	if err != nil || res.TimedOut || res.ExitCode != 0 {
		output := tailOutput(res.Stdout, res.Stderr)
		if err != nil {
			output = err.Error()
		}
		command := commandString(s.e.Target.Verification.BaselineCommand())
		s.emit(state.ActorEngine, "", 0, state.EventVerification, "failed", "", map[string]any{
			"stage": "baseline-sandbox", "command": command,
			"exit_code": res.ExitCode, "timed_out": res.TimedOut, "output": provider.RedactSecrets(output), "infrastructure_failure": true,
		})
		return s.failWorkflow("infrastructure failure: baseline sandbox verification failed: " + provider.RedactSecrets(output))
	}
	if err := os.MkdirAll(s.ws.CacheDir, 0o700); err != nil {
		return fmt.Errorf("baseline marker dir: %w", err)
	}
	if err := os.WriteFile(s.baselineMarkerPath(), []byte(s.now().UTC().Format(time.RFC3339Nano)+"\n"), 0o600); err != nil {
		return fmt.Errorf("write baseline marker: %w", err)
	}
	s.emit(state.ActorEngine, "", 0, state.EventVerification, "passed", "", map[string]any{
		"stage": "baseline-sandbox", "command": commandString(s.e.Target.Verification.BaselineCommand()),
		"exit_code": 0, "duration_ms": res.Duration.Milliseconds(),
	})
	return nil
}

func (s *session) infrastructureFailure(task *state.TaskState, info attemptInfo, stage, feedback string) error {
	feedback = strings.TrimSpace(provider.RedactSecrets(feedback))
	if len(feedback) > 2000 {
		feedback = feedback[len(feedback)-2000:]
	}
	if err := s.rollbackWorkspace(task, info.attempt, info.origin, "infrastructure_"+stage); err != nil {
		return err
	}
	task.Unrecoverable = true
	task.Status = state.TaskFailed
	task.LastError = "infrastructure failure (" + stage + "): " + feedback
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "infrastructure", info.origin, map[string]any{
		"stage": stage, "reason": feedback,
	})
	return s.failWorkflow("infrastructure failure in task " + task.Spec.Key + " (" + stage + "): " + feedback)
}

func (s *session) run(ctx context.Context) (*state.State, error) {
	for {
		if s.auditErr != nil {
			return s.st, fmt.Errorf("workflow %s: audit log failed: %w", s.st.ID, s.auditErr)
		}
		if s.st.Status == state.StatusCompleted {
			return s.st, nil
		}
		if ctx.Err() != nil {
			return s.stop(ctx)
		}
		if s.st.Pending != nil {
			if err := s.handlePending(ctx); err != nil {
				if errors.Is(err, ErrAwaitingHuman) || errors.Is(err, ErrStopped) {
					return s.st, err
				}
				if ctx.Err() != nil {
					return s.stop(ctx)
				}
				return s.st, err
			}
			continue
		}
		ready := s.readyTasks()
		if len(ready) == 0 {
			return s.st, s.failWorkflow("no runnable tasks (dependency deadlock or missing release completion)")
		}
		batch := selectBatch(ready)
		infos, err := s.prepareBatch(batch)
		if err != nil {
			return s.st, err
		}
		results := s.executeBatch(ctx, infos, batch)
		if ctx.Err() != nil || anyCanceled(results) {
			return s.stop(ctx)
		}
		var awaiting error
		for i := range results {
			if s.st.PlanRevision != infos[i].revision {
				break
			}
			task := s.st.Task(infos[i].key)
			if task == nil {
				break
			}
			if err := s.processAttemptResult(ctx, task, infos[i], results[i]); err != nil {
				if errors.Is(err, ErrAwaitingHuman) {
					if awaiting == nil {
						awaiting = err
					}
					continue
				}
				if errors.Is(err, ErrStopped) {
					return s.st, err
				}
				if ctx.Err() != nil {
					return s.stop(ctx)
				}
				return s.st, err
			}
			if s.st.Status == state.StatusCompleted {
				return s.st, nil
			}
			if s.st.PlanRevision != infos[i].revision {
				break
			}
		}
		if awaiting != nil {
			return s.st, awaiting
		}
	}
}

func (s *session) readyTasks() []*state.TaskState {
	seedIncomplete := false
	for i := range s.st.Tasks {
		t := &s.st.Tasks[i]
		if seedKeys[t.Spec.Key] && t.Status != state.TaskDone {
			seedIncomplete = true
			break
		}
	}
	var ready []*state.TaskState
	for i := range s.st.Tasks {
		t := &s.st.Tasks[i]
		if t.Status != state.TaskPending {
			continue
		}
		if seedIncomplete && !seedKeys[t.Spec.Key] {
			continue
		}
		depsOK := true
		for _, dep := range t.Spec.DependsOn {
			d := s.st.Task(dep)
			if d == nil || d.Status != state.TaskDone {
				depsOK = false
				break
			}
		}
		if depsOK {
			ready = append(ready, t)
		}
	}
	return ready
}

func selectBatch(ready []*state.TaskState) []*state.TaskState {
	for _, t := range ready {
		if t.Spec.Mutating || t.Spec.HighImpact {
			return []*state.TaskState{t}
		}
	}
	var batch []*state.TaskState
	for _, t := range ready {
		batch = append(batch, t)
		if len(batch) == 2 {
			break
		}
	}
	return batch
}

func (s *session) prepareBatch(batch []*state.TaskState) ([]attemptInfo, error) {
	infos := make([]attemptInfo, 0, len(batch))
	for _, task := range batch {
		fallbackAttempt := task.FallbackUsed && task.Attempts >= task.Spec.MaxAttempts
		if fallbackAttempt && task.Attempts >= task.Spec.MaxAttempts+1 {
			task.Status = state.TaskFailed
			task.LastError = "fallback attempt budget exhausted"
			return nil, s.failWorkflow("task " + task.Spec.Key + " exhausted fallback attempt")
		}
		if fallbackAttempt && !s.st.FallbackEnabled {
			task.Status = state.TaskFailed
			task.LastError = "fallback is disabled or no current passing fallback preflight exists"
			return nil, s.failWorkflow("task " + task.Spec.Key + " cannot run scheduled fallback: fallback is disabled or no current passing fallback preflight exists")
		}
		if !fallbackAttempt && task.Attempts >= task.Spec.MaxAttempts {
			task.Status = state.TaskFailed
			task.LastError = "attempt budget exhausted"
			return nil, s.failWorkflow("task " + task.Spec.Key + " has no attempts remaining")
		}
		profile := provider.ProfilePrimary
		if fallbackAttempt {
			profile = provider.ProfileFallback
		}
		task.Attempts++
		task.Status = state.TaskRunning
		task.LastError = ""
		s.st.Status = state.StatusRunning
		origin := s.st.Origin
		if origin == "" {
			origin = state.OriginRealProvider
		}
		faultName := ""
		if profile == provider.ProfilePrimary {
			for i := range s.st.Faults {
				f := &s.st.Faults[i]
				if !f.Used && f.TaskKey == task.Spec.Key && f.Attempt == task.Attempts && f.Skill == task.Spec.Skill {
					f.Used = true
					faultName = f.Fault
					origin = state.OriginControlledFault
					break
				}
			}
		}
		info := attemptInfo{
			key:      task.Spec.Key,
			skill:    task.Spec.Skill,
			attempt:  task.Attempts,
			profile:  profile,
			origin:   origin,
			fault:    faultName,
			revision: s.st.PlanRevision,
			mutating: task.Spec.Mutating,
		}
		info.provider, info.model = s.e.attemptIdentity(s.st, profile)
		if faultName != "" {
			info.provider, info.model = "controlled_fault", "controlled_fault"
		}
		if task.Spec.Mutating {
			ignore, err := s.ws.IgnoreRules()
			if err != nil {
				return nil, err
			}
			s.st.IgnoreBefore = ignore
		}
		if err := s.save(); err != nil {
			return nil, err
		}
		detail := map[string]any{
			"skill": task.Spec.Skill, "profile": profile,
			"provider": info.provider, "model": info.model, "plan_revision": info.revision,
		}
		if faultName != "" {
			detail["injected_fault"] = faultName
		}
		s.emit(state.ActorEngine, task.Spec.Key, task.Attempts, state.EventTaskStarted, "started", origin, detail)
		infos = append(infos, info)
	}
	return infos, nil
}

func (s *session) executeBatch(ctx context.Context, infos []attemptInfo, tasks []*state.TaskState) []attemptResult {
	results := make([]attemptResult, len(infos))
	var wg sync.WaitGroup
	for i := range infos {
		i := i
		spec := tasks[i].Spec
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = s.executeAttempt(ctx, infos[i], spec)
		}()
	}
	wg.Wait()
	return results
}

func writeControlledVerifyMarker(wsDir string, scope []string) error {
	if len(scope) == 0 {
		return nil
	}
	entry := scope[0]
	var full string
	if strings.HasSuffix(entry, "/") {
		full = filepath.Join(wsDir, filepath.FromSlash(entry), "controlled-fault-verify-fail.txt")
	} else {
		full = filepath.Join(wsDir, filepath.FromSlash(entry))
	}
	if err := workspace.EnsureWithin(wsDir, full); err != nil {
		return err
	}
	if st, err := os.Stat(full); err == nil && st.IsDir() {
		full = filepath.Join(full, "controlled-fault-verify-fail.txt")
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	content := []byte("controlled fault injection: verify_fail marker\n")
	if existing, err := os.ReadFile(full); err == nil {
		content = append(existing, []byte("\n<!-- controlled fault injection: verify_fail -->\n")...)
	}
	return os.WriteFile(full, content, 0o644)
}

func syntheticResult(status, summary string, findings []string) skill.Result {
	if findings == nil {
		findings = []string{}
	}
	return skill.Result{
		Status:        status,
		Summary:       summary,
		Artifacts:     []skill.ArtifactContent{},
		Findings:      findings,
		OpenQuestions: []string{},
		Tasks:         []state.TaskSpec{},
	}
}

func (s *session) executeAttempt(ctx context.Context, info attemptInfo, spec state.TaskSpec) attemptResult {
	res := attemptResult{info: info, provider: info.provider, model: info.model}
	if ctx.Err() != nil {
		res.canceled = true
		return res
	}
	controlled := func(sr skill.Result) attemptResult {
		res.resp = &provider.Response{Result: sr, Provider: "controlled_fault", Model: "controlled_fault", Profile: info.profile, Duration: 0}
		res.provider = "controlled_fault"
		res.model = "controlled_fault"
		return res
	}
	if info.fault != "" {
		switch info.fault {
		case "timeout":
			res.perr = &provider.Error{Kind: provider.ErrTimeout, Message: "controlled fault: provider timeout injected"}
			return res
		case "invalid_output":
			res.perr = &provider.Error{Kind: provider.ErrInvalidOutput, Message: "controlled fault: invalid provider output injected"}
			return res
		case "verify_fail":
			if spec.Mutating {
				if err := writeControlledVerifyMarker(s.ws.Dir, spec.WriteScope); err != nil {
					res.fatalErr = fmt.Errorf("inject verify_fail marker: %w", err)
					return res
				}
			}
			return controlled(syntheticResult("COMPLETED", "controlled fault: verification failure injected", nil))
		case "out_of_scope":
			marker := "controlled-fault-out-of-scope.txt"
			full := filepath.Join(s.ws.Dir, marker)
			if err := os.WriteFile(full, []byte("controlled fault injection: out-of-scope edit\n"), 0o644); err != nil {
				res.fatalErr = fmt.Errorf("inject out-of-scope edit: %w", err)
				return res
			}
			return controlled(syntheticResult("COMPLETED", "controlled fault: out-of-scope edit injected", nil))
		case "changes_required":
			return controlled(syntheticResult("CHANGES_REQUIRED", "controlled fault: review requested changes", []string{"BLOCKING: controlled fault injection requested review changes"}))
		default:
			res.fatalErr = fmt.Errorf("unknown injected fault %q", info.fault)
			return res
		}
	}
	var releaseCheck string
	if spec.Skill == "release" {
		vr, verr := s.verifier.VerifyAll(ctx)
		if ctx.Err() != nil || vr.Canceled {
			res.canceled = true
			return res
		}
		res.releaseVerify = &vr
		res.releaseErr = verr
		if verr != nil || vr.TimedOut || vr.ExitCode != 0 {
			return res
		}
		releaseCheck = s.formatReleaseCheck(vr)
	}
	task := s.st.Task(info.key)
	if task == nil {
		res.fatalErr = fmt.Errorf("task %s disappeared", info.key)
		return res
	}
	taskCopy := *task
	prompt, err := BuildPrompt(PromptOptions{
		Root:                  s.e.skillsRoot(),
		Workspace:             s.ws,
		Store:                 s.store,
		State:                 s.st,
		Task:                  &taskCopy,
		ReleaseCheck:          releaseCheck,
		ProtectedPaths:        s.e.policy().ProtectedPaths(),
		AuthorizedWriteScopes: s.e.Target.AuthorizedWriteScopes,
	})
	if err != nil {
		res.fatalErr = err
		return res
	}
	// Last step before launch: everything above may have run workspace code.
	if res.planted, err = s.ws.RemovePlantedSettings(); err != nil {
		res.fatalErr = err
		return res
	}
	if len(res.planted) > 0 {
		return res
	}
	resp, perr := s.prov.RunTask(ctx, provider.Request{
		TaskKey:      spec.Key,
		Skill:        spec.Skill,
		Prompt:       prompt,
		WorkspaceDir: s.ws.Dir,
		WorkRoot:     s.store.Dir(),
		OutputDir:    s.store.ProviderDir(),
		Attempt:      info.attempt,
		Revision:     info.revision,
		Mutating:     spec.Mutating,
		Profile:      info.profile,
	})
	if resp.Provider != "" {
		res.provider = resp.Provider
	}
	if resp.Model != "" {
		res.model = resp.Model
	}
	if resp.Profile != "" {
		res.info.profile = resp.Profile
	}
	if spec.Mutating {
		// Whatever the outcome: new ignore rules would hide files from every gate.
		if res.ignoreRules, err = s.ws.RemoveNewIgnoreRules(s.st.IgnoreBefore); err != nil {
			res.fatalErr = err
			return res
		}
	}
	if ctx.Err() != nil || errors.Is(perr, context.Canceled) {
		res.canceled = true
		return res
	}
	if perr != nil {
		var pe *provider.Error
		if errors.As(perr, &pe) {
			pe.Message = provider.RedactSecrets(pe.Message)
			res.perr = pe
			return res
		}
		res.perr = &provider.Error{Kind: provider.ErrProvider, Message: provider.RedactSecrets(perr.Error())}
		return res
	}
	respCopy := resp
	res.resp = &respCopy
	return res
}

func (s *session) sanitizeWorkspaceText(text string) string {
	text = strings.ReplaceAll(text, s.ws.Dir, "<workspace>")
	text = strings.ReplaceAll(text, s.ws.CacheDir, "<cache>")
	if resolved, err := filepath.EvalSymlinks(s.ws.Dir); err == nil && resolved != s.ws.Dir {
		text = strings.ReplaceAll(text, resolved, "<workspace>")
	}
	if resolved, err := filepath.EvalSymlinks(s.ws.CacheDir); err == nil && resolved != s.ws.CacheDir {
		text = strings.ReplaceAll(text, resolved, "<cache>")
	}
	return text
}

func boundedTail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return "[... earlier output truncated; showing last " + fmt.Sprintf("%d", limit) + " bytes ...]\n" + s[len(s)-limit:]
}

func (s *session) formatReleaseCheck(vr workspace.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "verification command exit code: %d (timed_out=%v, duration_ms=%d)\n\n", vr.ExitCode, vr.TimedOut, vr.Duration.Milliseconds())
	fmt.Fprintf(&b, "verification command stdout (bounded):\n%s\n\n", provider.RedactSecrets(s.sanitizeWorkspaceText(boundedTail(vr.Stdout, 12000))))
	fmt.Fprintf(&b, "verification command stderr (bounded):\n%s\n\n", provider.RedactSecrets(s.sanitizeWorkspaceText(boundedTail(vr.Stderr, 4000))))
	b.WriteString("Workspace verification reports (workspace-relative paths; readable inside the current workspace):\n")
	if len(s.e.Target.Reports) == 0 {
		b.WriteString("- none configured\n")
	} else {
		for _, report := range s.e.Target.Reports {
			fmt.Fprintf(&b, "- %s\n", report)
		}
	}
	b.WriteString("\nWorkspace boundary: only files under the current working directory (the workspace) are accessible. Host runtime paths such as var/workflows, var/workspaces, and var/cache are outside the workspace and intentionally denied by Claude Code confinement; do not attempt to Read, Grep, Glob, list, or edit them. Base release conclusions on this evidence and on files inside the workspace.\n\n")
	b.WriteString("Recorded approvals:\n")
	if len(s.st.Approvals) == 0 {
		b.WriteString("- none\n")
	}
	for _, a := range s.st.Approvals {
		fmt.Fprintf(&b, "- kind=%s task=%s decision=%s revision=%d subject=%s feedback=%s at=%s\n", a.Kind, a.Task, a.Decision, a.Revision, a.SubjectHash, a.Feedback, a.At.Format(time.RFC3339))
	}
	return b.String()
}

func anyCanceled(results []attemptResult) bool {
	for _, r := range results {
		if r.canceled {
			return true
		}
	}
	return false
}

func resultSubjectHash(res skill.Result) string {
	arts := append([]skill.ArtifactContent{}, res.Artifacts...)
	sort.Slice(arts, func(i, j int) bool { return arts[i].Name < arts[j].Name })
	h := sha256.New()
	if len(arts) > 0 {
		for _, a := range arts {
			fmt.Fprintf(h, "artifact\x00%s\x00%s\n", a.Name, state.Digest([]byte(a.Content)))
		}
	} else {
		fmt.Fprintf(h, "status\x00%s\x00summary\x00%s\x00findings\x00%s\n", res.Status, res.Summary, strings.Join(res.Findings, "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *session) storeTaskResult(task *state.TaskState, resp *provider.Response, res skill.Result, attempt int) error {
	for _, a := range res.Artifacts {
		ref, err := state.StoreArtifact(s.store, task.Spec.Key, a.Name, s.st.PlanRevision, attempt, []byte(a.Content), s.now())
		if err != nil {
			return err
		}
		s.st.AddArtifact(ref)
	}
	task.ResultStatus = res.Status
	task.Summary = res.Summary
	task.Findings = append([]string{}, res.Findings...)
	task.LastArtifactHash = resultSubjectHash(res)
	if resp != nil {
		task.Provider = resp.Provider
		task.Model = resp.Model
	}
	return nil
}

func (s *session) rollbackWorkspace(task *state.TaskState, attempt int, origin, reason string) error {
	dirty, err := s.ws.Dirty()
	if err != nil {
		return err
	}
	if !dirty {
		return nil
	}
	if err := s.ws.Clean(); err != nil {
		return err
	}
	s.emit(state.ActorEngine, task.Spec.Key, attempt, state.EventRollback, "rolled_back", origin, map[string]any{"reason": reason})
	return nil
}

func (s *session) startRecovery(task *state.TaskState, method, reason string) {
	id := task.RecoveryID
	if id == "" {
		s.recovery++
		id = fmt.Sprintf("%s-r%d-a%d-%d", task.Spec.Key, s.st.PlanRevision, task.Attempts+1, s.recovery)
		task.RecoveryID = id
	}
	s.emit(state.ActorEngine, task.Spec.Key, task.Attempts, state.EventRecoveryStarted, "started", "", map[string]any{
		"recovery_id": id,
		"method":      method,
		"reason":      reason,
	})
}

func (s *session) completeRecovery(task *state.TaskState) {
	if task.RecoveryID == "" {
		return
	}
	s.emit(state.ActorEngine, task.Spec.Key, task.Attempts, state.EventRecoveryCompleted, "completed", "", map[string]any{
		"recovery_id": task.RecoveryID,
	})
	task.RecoveryID = ""
}

func (s *session) processAttemptResult(ctx context.Context, task *state.TaskState, info attemptInfo, res attemptResult) error {
	s.st.IgnoreBefore = nil
	if res.provider != "" {
		info.provider = res.provider
	}
	if res.model != "" {
		info.model = res.model
	}
	if info.provider != "" {
		task.Provider = info.provider
	}
	if info.model != "" {
		task.Model = info.model
	}
	if res.fatalErr != nil {
		task.Unrecoverable = true
		task.Status = state.TaskFailed
		task.LastError = res.fatalErr.Error()
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "fatal", info.origin, map[string]any{
			"error": res.fatalErr.Error(), "provider": info.provider, "model": info.model,
		})
		return s.failWorkflow("task " + task.Spec.Key + ": " + res.fatalErr.Error())
	}
	if res.releaseVerify != nil {
		if res.releaseVerify.Canceled {
			return context.Canceled
		}
		if res.releaseErr != nil || res.releaseVerify.TimedOut || res.releaseVerify.ExitCode != 0 {
			verifyAll := commandString(s.e.Target.Verification.VerifyAll)
			feedback := verificationFailureMessage("release pre-verification `"+verifyAll+"`", *res.releaseVerify, res.releaseErr)
			infra := IsInfrastructureFailure(*res.releaseVerify, res.releaseErr, s.e.Target.Verification.InfrastructurePatterns...)
			s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
				"stage": "verify_all", "command": verifyAll, "exit_code": res.releaseVerify.ExitCode, "timed_out": res.releaseVerify.TimedOut,
				"output": provider.RedactSecrets(tailOutput(res.releaseVerify.Stdout, res.releaseVerify.Stderr)), "infrastructure_failure": infra,
			})
			if infra {
				return s.infrastructureFailure(task, info, "verify_all", feedback)
			}
			return s.handleFailure(ctx, task, info, "verify_fail", feedback, info.origin)
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "passed", info.origin, map[string]any{
			"stage": "verify_all", "exit_code": 0, "duration_ms": res.releaseVerify.Duration.Milliseconds(),
		})
	}
	if res.canceled {
		return context.Canceled
	}
	if len(res.ignoreRules)+len(res.planted) > 0 {
		var violations []workspace.PolicyViolation
		for _, p := range res.ignoreRules {
			violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "added or changed ignore rules"})
		}
		for _, p := range res.planted {
			violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "Claude settings appeared in the workspace"})
		}
		return s.policyViolation(ctx, task, info, violations)
	}
	if res.perr != nil {
		return s.handleFailure(ctx, task, info, res.perr.Kind, res.perr.Message, info.origin)
	}
	if res.resp == nil {
		return s.handleFailure(ctx, task, info, provider.ErrProvider, "provider returned no response", info.origin)
	}
	resp := res.resp
	result := resp.Result
	task.Provider = resp.Provider
	task.Model = resp.Model
	task.Origin = info.origin

	if len(result.OpenQuestions) > 0 {
		return s.handleOpenQuestions(ctx, task, info, result)
	}
	if result.Status == "FAILED" || result.Status == "BLOCKED" {
		feedback := result.Summary
		if len(result.Findings) > 0 {
			feedback += "\n" + strings.Join(result.Findings, "\n")
		}
		return s.handleFailure(ctx, task, info, "result_failed", feedback, info.origin)
	}
	if task.Spec.Skill == "review" && result.Status == "CHANGES_REQUIRED" {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if info.fault == "verify_fail" {
			return s.injectVerifyFailure(ctx, task, info)
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		task.Status = state.TaskDone
		s.completeRecovery(task)
		if err := s.save(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "CHANGES_REQUIRED", info.origin, map[string]any{
			"provider": resp.Provider, "model": resp.Model, "duration_ms": resp.Duration, "artifacts": len(result.Artifacts),
		})
		feedback := result.Summary + "\n" + strings.Join(result.Findings, "\n")
		return s.triggerReplan(ctx, info, "review_changes_required", feedback)
	}
	if task.Spec.Skill == "release" && result.Status == "READY" {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		if err := s.save(); err != nil {
			return err
		}
		diff, err := s.ws.CumulativeDiff()
		if err != nil {
			return err
		}
		subject := workspace.DiffHash(diff)
		summary := fmt.Sprintf("Approve release readiness for task %q at plan revision %d (cumulative diff sha256 %s).", task.Spec.Key, s.st.PlanRevision, subject)
		return s.approvalGate(ctx, task, info, state.ApprovalRelease, subject, summary, string(diff))
	}
	if task.Spec.Skill == "planning" {
		err := ValidatePlan(result.Tasks, s.e.policy())
		if err == nil {
			err = s.checkSeedDependencies(result.Tasks)
		}
		if err != nil {
			return s.handleFailure(ctx, task, info, provider.ErrInvalidOutput, "plan validation failed: "+err.Error(), info.origin)
		}
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		s.st.CandidatePlan = result.Tasks
		if err := s.save(); err != nil {
			return err
		}
		subject := PlanDigest(result.Tasks)
		summary := fmt.Sprintf("Approve plan revision %d (digest %s): %s", s.st.PlanRevision, subject, summarizePlan(result.Tasks))
		return s.approvalGate(ctx, task, info, state.ApprovalPlan, subject, summary, "")
	}
	if task.Spec.Skill == "architecture" && task.Spec.Key == "architecture" {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if info.fault == "verify_fail" {
			return s.injectVerifyFailure(ctx, task, info)
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		if err := s.save(); err != nil {
			return err
		}
		var artifactPaths []string
		for _, a := range s.st.LatestArtifacts(task.Spec.Key, s.st.PlanRevision) {
			artifactPaths = append(artifactPaths, a.Path)
		}
		summary := "Approve architecture design"
		if len(artifactPaths) > 0 {
			summary += " (" + strings.Join(artifactPaths, ", ") + ")"
		}
		summary += ": " + result.Summary
		return s.approvalGate(ctx, task, info, state.ApprovalDesign, task.LastArtifactHash, summary, "")
	}
	if task.Spec.Mutating {
		return s.processMutatingResult(ctx, task, info, resp, result)
	}
	return s.processReadOnlyResult(ctx, task, info, resp, result)
}

// checkSeedDependencies rejects plans depending on a seed task this workflow
// does not have (impact exists only for brownfield runs).
func (s *session) checkSeedDependencies(specs []state.TaskSpec) error {
	for _, spec := range specs {
		for _, dep := range spec.DependsOn {
			if seedKeys[dep] && s.st.Task(dep) == nil {
				return fmt.Errorf("plan: task %q depends on absent seed task %q", spec.Key, dep)
			}
		}
	}
	return nil
}

func (s *session) ensureReadOnlyIntegrity(task *state.TaskState, info attemptInfo) error {
	dirty, err := s.ws.Dirty()
	if err != nil {
		return err
	}
	if !dirty {
		return nil
	}
	violations := []workspace.PolicyViolation{{Kind: "read_only_integrity", Detail: "read-only task changed repository files"}}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", info.origin, map[string]any{"violations": violations})
	if err := s.rollbackWorkspace(task, info.attempt, info.origin, "read_only_integrity"); err != nil {
		return err
	}
	task.Unrecoverable = true
	task.Status = state.TaskFailed
	task.LastError = "read-only integrity violation"
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy_violation", info.origin, map[string]any{"reason": "read-only task changed files"})
	return s.failWorkflow("policy violation: read-only task " + task.Spec.Key + " changed files")
}

func (s *session) injectVerifyFailure(ctx context.Context, task *state.TaskState, info attemptInfo) error {
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
		"stage": "injected", "injected_fault": "verify_fail",
	})
	return s.handleFailure(ctx, task, info, "verify_fail", "controlled fault: verification failure injected", info.origin)
}

func (s *session) processReadOnlyResult(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
	if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
		return err
	}
	if info.fault == "verify_fail" {
		return s.injectVerifyFailure(ctx, task, info)
	}
	if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
		return err
	}
	if err := s.save(); err != nil {
		return err
	}
	if task.Spec.HighImpact {
		summary := fmt.Sprintf("Approve read-only task %q result (plan revision %d): %s", task.Spec.Key, s.st.PlanRevision, result.Summary)
		return s.approvalGate(ctx, task, info, state.ApprovalTask, task.LastArtifactHash, summary, "")
	}
	return s.finishTask(ctx, task, info, result.Status, resp, nil)
}

func (s *session) finishTask(ctx context.Context, task *state.TaskState, info attemptInfo, outcome string, resp *provider.Response, extra map[string]any) error {
	task.Status = state.TaskDone
	s.completeRecovery(task)
	upstreamChanged := false
	if seedKeys[task.Spec.Key] && task.Spec.Key != "planning" && s.st.PlanDigest != "" {
		expected := s.st.PlanUpstream[task.Spec.Key]
		upstreamChanged = expected != "" && expected != task.LastArtifactHash
	}
	// A required replan is persisted by triggerReplan in one write with the
	// done status, so a crash cannot keep the stale plan.
	if !upstreamChanged {
		if err := s.save(); err != nil {
			return err
		}
	}
	detail := map[string]any{}
	if resp != nil {
		detail["provider"] = resp.Provider
		detail["model"] = resp.Model
		detail["duration_ms"] = resp.Duration
	}
	if _, ok := detail["provider"]; !ok && info.provider != "" {
		detail["provider"] = info.provider
	}
	if _, ok := detail["model"]; !ok && info.model != "" {
		detail["model"] = info.model
	}
	detail["result_status"] = outcome
	detail["findings"] = len(task.Findings)
	for k, v := range extra {
		detail[k] = v
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, outcome, info.origin, detail)
	if upstreamChanged {
		return s.triggerReplan(ctx, info, "upstream_"+task.Spec.Key+"_changed", fmt.Sprintf("Upstream artifact %q changed after rerun (old %s, new %s).", task.Spec.Key, s.st.PlanUpstream[task.Spec.Key], task.LastArtifactHash))
	}
	return nil
}

// stageAndCheck stages the workspace and applies policy to the staged change.
func (s *session) stageAndCheck(scope []string) ([]byte, []workspace.PolicyViolation, error) {
	nested, err := s.ws.NestedRepos()
	if err != nil {
		return nil, nil, err
	}
	if len(nested) > 0 {
		var violations []workspace.PolicyViolation
		for _, p := range nested {
			violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "nested Git repository"})
		}
		return nil, violations, nil
	}
	if err := s.ws.StageAll(); err != nil {
		return nil, nil, err
	}
	paths, err := s.ws.StagedPaths()
	if err != nil {
		return nil, nil, err
	}
	diff, err := s.ws.StagedDiff()
	if err != nil {
		return nil, nil, err
	}
	scan, err := s.ws.StagedScanDiff()
	if err != nil {
		return nil, nil, err
	}
	return diff, s.e.policy().CheckDiff(scope, true, paths, scan), nil
}

func (s *session) processMutatingResult(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
	_, violations, err := s.stageAndCheck(task.Spec.WriteScope)
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return s.policyViolation(ctx, task, info, violations)
	}
	if info.fault == "verify_fail" {
		return s.injectVerifyFailure(ctx, task, info)
	}
	formatCmd := commandString(s.e.Target.Verification.Format)
	fres, ferr := s.verifier.Format(ctx)
	if fres.Canceled || ctx.Err() != nil {
		return context.Canceled
	}
	if ferr != nil || fres.TimedOut || fres.ExitCode != 0 {
		feedback := verificationFailureMessage("format", fres, ferr)
		infra := IsInfrastructureFailure(fres, ferr, s.e.Target.Verification.InfrastructurePatterns...)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
			"stage": "format", "command": formatCmd,
			"exit_code": fres.ExitCode, "timed_out": fres.TimedOut, "output": provider.RedactSecrets(tailOutput(fres.Stdout, fres.Stderr)), "infrastructure_failure": infra,
		})
		if infra {
			return s.infrastructureFailure(task, info, "format", feedback)
		}
		return s.handleFailure(ctx, task, info, "verify_fail", feedback, info.origin)
	}
	_, violations, err = s.stageAndCheck(task.Spec.WriteScope)
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return s.policyViolation(ctx, task, info, violations)
	}
	verifyCmd := commandString(s.e.Target.Verification.Verify)
	vres, verr := s.verifier.VerifyTask(ctx)
	if vres.Canceled || ctx.Err() != nil {
		return context.Canceled
	}
	if verr != nil || vres.TimedOut || vres.ExitCode != 0 {
		feedback := verificationFailureMessage(verifyCmd, vres, verr)
		infra := IsInfrastructureFailure(vres, verr, s.e.Target.Verification.InfrastructurePatterns...)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
			"stage": "verify", "command": verifyCmd,
			"exit_code": vres.ExitCode, "timed_out": vres.TimedOut, "output": provider.RedactSecrets(tailOutput(vres.Stdout, vres.Stderr)), "infrastructure_failure": infra,
		})
		if infra {
			return s.infrastructureFailure(task, info, "verify", feedback)
		}
		return s.handleFailure(ctx, task, info, "verify_fail", feedback, info.origin)
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "passed", info.origin, map[string]any{
		"stage": "verify", "command": verifyCmd, "exit_code": 0, "duration_ms": vres.Duration.Milliseconds(),
	})
	diff, violations, err := s.stageAndCheck(task.Spec.WriteScope)
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return s.policyViolation(ctx, task, info, violations)
	}
	currentFP, err := workspace.SourceFingerprint(s.e.RepoRoot)
	if err != nil {
		return err
	}
	if currentFP != s.st.SourceFingerprint {
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", info.origin, map[string]any{
			"violations": []workspace.PolicyViolation{{Kind: "source_repository_changed", Detail: "source repository changed during task execution"}},
		})
		_ = s.rollbackWorkspace(task, info.attempt, info.origin, "source_repository_changed")
		task.Unrecoverable = true
		task.Status = state.TaskFailed
		task.LastError = "source repository changed"
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy_violation", info.origin, map[string]any{"reason": "source repository changed"})
		return s.failWorkflow("policy violation: source repository changed during task " + task.Spec.Key)
	}
	if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
		return err
	}
	if err := s.save(); err != nil {
		return err
	}
	if task.Spec.HighImpact {
		subject := workspace.DiffHash(diff)
		summary := fmt.Sprintf("Approve high-impact mutating task %q staged diff (sha256 %s, plan revision %d).", task.Spec.Key, subject, s.st.PlanRevision)
		return s.approvalGate(ctx, task, info, state.ApprovalTask, subject, summary, string(diff))
	}
	commit, err := s.ws.Checkpoint("checkpoint: " + task.Spec.Key)
	if err != nil {
		return err
	}
	return s.finishTask(ctx, task, info, result.Status, resp, map[string]any{
		"diff_hash": workspace.DiffHash(diff), "commit": commit,
	})
}

func (s *session) policyViolation(ctx context.Context, task *state.TaskState, info attemptInfo, violations []workspace.PolicyViolation) error {
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", info.origin, map[string]any{"violations": violations})
	if err := s.rollbackWorkspace(task, info.attempt, info.origin, "policy_violation"); err != nil {
		return err
	}
	task.Unrecoverable = true
	task.Status = state.TaskFailed
	task.LastError = "policy violation"
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy_violation", info.origin, map[string]any{"violations": violations})
	return s.failWorkflow("policy violation in task " + task.Spec.Key + ": " + describeViolations(violations))
}

func describeViolations(v []workspace.PolicyViolation) string {
	var parts []string
	for _, x := range v {
		if x.Path != "" {
			parts = append(parts, x.Kind+":"+x.Path)
		} else {
			parts = append(parts, x.Kind)
		}
	}
	return strings.Join(parts, ", ")
}

func (s *session) handleOpenQuestions(ctx context.Context, task *state.TaskState, info attemptInfo, result skill.Result) error {
	if !task.Spec.Mutating {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
	} else {
		if err := s.rollbackWorkspace(task, info.attempt, info.origin, "clarification"); err != nil {
			return err
		}
	}
	if task.Attempts > 0 {
		task.Attempts--
	}
	if s.st.Pending != nil && s.st.Pending.Kind == "clarification" && s.st.Pending.Task != task.Spec.Key {
		task.Status = state.TaskPending
		return s.save()
	}
	if task.ClarificationRounds >= 2 {
		task.Unrecoverable = true
		task.Status = state.TaskFailed
		task.LastError = "clarification limit reached"
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "clarification_limit", info.origin, map[string]any{"questions": result.OpenQuestions})
		return s.failWorkflow("clarification limit reached for task " + task.Spec.Key)
	}
	task.ClarificationRounds++
	task.Status = state.TaskPending
	p := &state.Pending{
		Kind:      "clarification",
		Task:      task.Spec.Key,
		Questions: append([]string{}, result.OpenQuestions...),
		Round:     task.ClarificationRounds,
		Revision:  s.st.PlanRevision,
		Summary:   fmt.Sprintf("clarification required for task %q", task.Spec.Key),
	}
	s.st.Pending = p
	s.st.Status = state.StatusAwaitingHuman
	if err := s.save(); err != nil {
		return err
	}
	s.emit(state.ActorHuman, task.Spec.Key, info.attempt, state.EventClarification, "requested", "", map[string]any{
		"round": p.Round, "questions": p.Questions,
	})
	if !s.e.prompter().Interactive() {
		return s.awaiting(p)
	}
	return s.completePendingClarification(ctx, p)
}

func (s *session) awaiting(p *state.Pending) error {
	s.st.Status = state.StatusAwaitingHuman
	if err := s.save(); err != nil {
		return err
	}
	kind := p.Kind
	approvalKind := ""
	if p.Kind == "approval" {
		approvalKind = p.ApprovalKind
		kind = "approval (" + approvalKind + ")"
	}
	return &AwaitingHumanError{
		WorkflowID:    s.st.ID,
		Kind:          kind,
		ApprovalKind:  approvalKind,
		Task:          p.Task,
		Summary:       p.Summary,
		Questions:     append([]string{}, p.Questions...),
		Revision:      p.Revision,
		SubjectHash:   p.SubjectHash,
		ApprovalToken: p.ApprovalToken,
		ResumeCmd:     "detent resume " + s.st.ID,
	}
}

func (s *session) handlePending(ctx context.Context) error {
	p := s.st.Pending
	if p == nil {
		return nil
	}
	switch p.Kind {
	case "clarification":
		return s.completePendingClarification(ctx, p)
	case "approval":
		if !s.pendingApprovalValid(p) {
			return s.resolveStalePendingApproval(p)
		}
		return s.completePendingApproval(ctx, p)
	default:
		return fmt.Errorf("workflow: unknown pending checkpoint kind %q", p.Kind)
	}
}

func (s *session) pendingApprovalValid(p *state.Pending) bool {
	if p.Revision != s.st.PlanRevision {
		return false
	}
	task := s.st.Task(p.Task)
	if task == nil {
		return false
	}
	switch p.ApprovalKind {
	case state.ApprovalDesign:
		return task.LastArtifactHash != "" && task.LastArtifactHash == p.SubjectHash
	case state.ApprovalPlan:
		return len(s.st.CandidatePlan) > 0 && PlanDigest(s.st.CandidatePlan) == p.SubjectHash
	case state.ApprovalRelease:
		diff, err := s.ws.CumulativeDiff()
		if err != nil {
			return false
		}
		return workspace.DiffHash(diff) == p.SubjectHash
	case state.ApprovalTask:
		if task.Spec.Mutating {
			if err := s.ws.StageAll(); err != nil {
				return false
			}
			diff, err := s.ws.StagedDiff()
			if err != nil {
				return false
			}
			return workspace.DiffHash(diff) == p.SubjectHash
		}
		return task.LastArtifactHash != "" && task.LastArtifactHash == p.SubjectHash
	default:
		return false
	}
}

func (s *session) resolveStalePendingApproval(p *state.Pending) error {
	task := s.st.Task(p.Task)
	if err := s.cleanWorkspaceForStale("stale_approval"); err != nil {
		return err
	}
	s.st.Pending = nil
	s.st.Status = state.StatusRunning
	if task != nil {
		task.Status = state.TaskPending
		task.Feedback = append(task.Feedback, "pending approval subject became stale; task must rerun")
	}
	if err := s.save(); err != nil {
		return err
	}
	return nil
}

func (s *session) cleanWorkspaceForStale(reason string) error {
	dirty, err := s.ws.Dirty()
	if err != nil {
		return err
	}
	if dirty {
		if err := s.ws.Clean(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, "", 0, state.EventRollback, "rolled_back", "", map[string]any{"reason": reason})
	}
	return nil
}

func (s *session) approvalGate(ctx context.Context, task *state.TaskState, info attemptInfo, kind, subject, summary, diff string) error {
	if existing := s.st.FindApproval(kind, task.Spec.Key, subject, s.st.PlanRevision); existing != nil && existing.Decision == state.DecisionApproved {
		p := &state.Pending{Kind: "approval", ApprovalKind: kind, Task: task.Spec.Key, SubjectHash: subject, Revision: s.st.PlanRevision, Summary: summary}
		return s.finalizeApproved(ctx, task, info, p)
	}
	token, err := newApprovalToken()
	if err != nil {
		return err
	}
	p := &state.Pending{
		Kind:          "approval",
		ApprovalKind:  kind,
		Task:          task.Spec.Key,
		SubjectHash:   subject,
		Revision:      s.st.PlanRevision,
		Summary:       summary,
		ApprovalToken: token,
	}
	s.st.Pending = p
	s.st.Status = state.StatusAwaitingHuman
	if err := s.save(); err != nil {
		return err
	}
	s.emit(state.ActorHuman, task.Spec.Key, info.attempt, state.EventApproval, "requested", "", map[string]any{
		"kind": kind, "revision": p.Revision, "subject_hash": subject, "summary": summary,
	})
	if !s.e.prompter().Interactive() {
		return s.awaiting(p)
	}
	return s.completePendingApproval(ctx, p)
}

func (s *session) completePendingApproval(ctx context.Context, p *state.Pending) error {
	task := s.st.Task(p.Task)
	if task == nil {
		return fmt.Errorf("workflow: pending approval task %q not found", p.Task)
	}
	if !s.pendingApprovalValid(p) {
		return s.resolveStalePendingApproval(p)
	}
	var decision, feedback string
	if p.DecisionRecorded {
		recorded := s.st.FindApproval(p.ApprovalKind, p.Task, p.SubjectHash, p.Revision)
		if recorded == nil {
			return fmt.Errorf("workflow: recorded %s approval decision for workflow %s is missing", p.ApprovalKind, s.st.ID)
		}
		decision, feedback = recorded.Decision, recorded.Feedback
		if decision != state.DecisionApproved && decision != state.DecisionRejected {
			return fmt.Errorf("workflow: recorded approval decision %q is invalid", decision)
		}
	} else {
		if !s.e.prompter().Interactive() {
			return s.awaiting(p)
		}
		prompt := ApprovalPrompt{
			Kind:        p.ApprovalKind,
			Task:        p.Task,
			Revision:    p.Revision,
			SubjectHash: p.SubjectHash,
			Summary:     p.Summary,
		}
		switch p.ApprovalKind {
		case state.ApprovalRelease:
			diff, err := s.ws.CumulativeDiff()
			if err != nil {
				return err
			}
			prompt.Diff = string(diff)
		case state.ApprovalTask:
			if task.Spec.Mutating {
				if err := s.ws.StageAll(); err != nil {
					return err
				}
				diff, err := s.ws.StagedDiff()
				if err != nil {
					return err
				}
				prompt.Diff = string(diff)
			}
		}
		var err error
		decision, feedback, err = s.e.prompter().Approve(ctx, prompt)
		if err != nil {
			if errors.Is(err, ErrNoTTY) {
				return s.awaiting(p)
			}
			return err
		}
		if decision != state.DecisionApproved && decision != state.DecisionRejected {
			decision = state.DecisionRejected
			if feedback == "" {
				feedback = "unrecognized decision"
			}
		}
		now := s.now()
		s.st.Approvals = append(s.st.Approvals, state.Approval{
			Kind:        p.ApprovalKind,
			Task:        p.Task,
			SubjectHash: p.SubjectHash,
			Revision:    p.Revision,
			Decision:    decision,
			Feedback:    feedback,
			Actor:       state.ActorHuman,
			At:          now,
		})
		s.emit(state.ActorHuman, p.Task, task.Attempts, state.EventApproval, decision, "", map[string]any{
			"kind": p.ApprovalKind, "revision": p.Revision, "subject_hash": p.SubjectHash, "feedback": feedback, "channel": "tty",
		})
	}
	s.st.Pending = nil
	s.st.Status = state.StatusRunning
	if err := s.save(); err != nil {
		return err
	}
	if decision == state.DecisionApproved {
		info := attemptInfo{key: task.Spec.Key, skill: task.Spec.Skill, attempt: task.Attempts, origin: task.Origin, revision: s.st.PlanRevision, mutating: task.Spec.Mutating, profile: provider.ProfilePrimary}
		return s.finalizeApproved(ctx, task, info, p)
	}
	// Rejected.
	if p.ApprovalKind == state.ApprovalPlan {
		s.st.CandidatePlan = nil
	}
	if p.ApprovalKind == state.ApprovalTask && task.Spec.Mutating {
		if err := s.rollbackWorkspace(task, task.Attempts, task.Origin, "approval_rejected"); err != nil {
			return err
		}
	}
	info := attemptInfo{key: task.Spec.Key, skill: task.Spec.Skill, attempt: task.Attempts, origin: task.Origin, revision: s.st.PlanRevision, mutating: task.Spec.Mutating, profile: provider.ProfilePrimary}
	msg := feedback
	if msg == "" {
		msg = "human rejected approval"
	}
	return s.handleFailure(ctx, task, info, "approval_rejected", msg, task.Origin)
}

func (s *session) finalizeApproved(ctx context.Context, task *state.TaskState, info attemptInfo, p *state.Pending) error {
	switch p.ApprovalKind {
	case state.ApprovalPlan:
		s.applyCandidatePlan()
		t := s.st.Task(p.Task)
		if t != nil {
			t.Status = state.TaskDone
			s.completeRecovery(t)
		}
		if err := s.save(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "COMPLETED", task.Origin, map[string]any{
			"provider": task.Provider, "model": task.Model, "plan_revision": s.st.PlanRevision, "plan_digest": s.st.PlanDigest,
		})
		return nil
	case state.ApprovalDesign:
		task.Status = state.TaskDone
		s.completeRecovery(task)
		if err := s.save(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "COMPLETED", task.Origin, map[string]any{
			"provider": task.Provider, "model": task.Model, "artifact_hash": task.LastArtifactHash,
		})
		return nil
	case state.ApprovalRelease:
		task.Status = state.TaskDone
		s.completeRecovery(task)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "READY", task.Origin, map[string]any{
			"provider": task.Provider, "model": task.Model,
		})
		return s.completeWorkflow(p.SubjectHash)
	case state.ApprovalTask:
		if task.Spec.Mutating {
			if err := s.ws.StageAll(); err != nil {
				return err
			}
			diff, err := s.ws.StagedDiff()
			if err != nil {
				return err
			}
			if workspace.DiffHash(diff) != p.SubjectHash {
				if err := s.cleanWorkspaceForStale("stale_approval_subject"); err != nil {
					return err
				}
				task.Status = state.TaskPending
				task.Feedback = append(task.Feedback, "approval subject changed before commit; task must rerun")
				if err := s.save(); err != nil {
					return err
				}
				return nil
			}
			commit, err := s.ws.Checkpoint("checkpoint: " + task.Spec.Key)
			if err != nil {
				return err
			}
			if err := s.finishTask(ctx, task, info, task.ResultStatus, nil, map[string]any{
				"diff_hash": p.SubjectHash, "commit": commit, "provider": task.Provider, "model": task.Model,
			}); err != nil {
				return err
			}
			return nil
		}
		if err := s.finishTask(ctx, task, info, task.ResultStatus, nil, map[string]any{
			"provider": task.Provider, "model": task.Model,
		}); err != nil {
			return err
		}
		return nil
	default:
		return fmt.Errorf("workflow: unknown approval kind %q", p.ApprovalKind)
	}
}

func (s *session) applyCandidatePlan() {
	specs := normalizeSpecs(s.st.CandidatePlan)
	s.st.PlanDigest = PlanDigest(specs)
	s.st.PlanUpstream = map[string]string{}
	for _, key := range []string{"requirements", "impact", "architecture"} {
		if t := s.st.Task(key); t != nil && t.LastArtifactHash != "" {
			s.st.PlanUpstream[key] = t.LastArtifactHash
		}
	}
	for _, spec := range specs {
		s.st.Tasks = append(s.st.Tasks, state.TaskState{
			Spec:     spec,
			Status:   state.TaskPending,
			Revision: s.st.PlanRevision,
		})
	}
	s.st.CandidatePlan = nil
	assignFaults(s.st)
}

func (s *session) completePendingClarification(ctx context.Context, p *state.Pending) error {
	if !s.e.prompter().Interactive() {
		return s.awaiting(p)
	}
	answers, err := s.e.prompter().Clarify(ctx, p.Task, p.Questions)
	if err != nil {
		if errors.Is(err, ErrNoTTY) {
			return s.awaiting(p)
		}
		return err
	}
	if len(answers) != len(p.Questions) {
		return fmt.Errorf("workflow: expected %d clarification answers, got %d", len(p.Questions), len(answers))
	}
	s.st.Clarifications = append(s.st.Clarifications, state.Clarification{
		Task:      p.Task,
		Revision:  s.st.PlanRevision,
		Round:     p.Round,
		Questions: append([]string{}, p.Questions...),
		Answers:   append([]string{}, answers...),
		Actor:     state.ActorHuman,
		At:        s.now(),
	})
	s.emit(state.ActorHuman, p.Task, 0, state.EventClarification, "answered", "", map[string]any{
		"round": p.Round, "questions": p.Questions, "answers": answers,
	})
	s.st.Pending = nil
	s.st.Status = state.StatusRunning
	task := s.st.Task(p.Task)
	if task != nil {
		task.Status = state.TaskPending
		switch task.Spec.Skill {
		case "implementation", "review":
			if req := s.st.Task("requirements"); req != nil && req.Status == state.TaskDone {
				req.Status = state.TaskPending
				req.Feedback = append(req.Feedback, "Downstream clarification answer recorded; re-check the requirements artifact for changes.")
				req.Attempts = 0
				req.FallbackUsed = false
				req.NonFallbackable = false
				req.Unrecoverable = false
				req.LastError = ""
			}
		}
	}
	if err := s.save(); err != nil {
		return err
	}
	return nil
}

func (s *session) triggerReplan(ctx context.Context, info attemptInfo, reason, feedback string) error {
	if s.st.PlanRevision >= 2 {
		s.emit(state.ActorEngine, info.key, info.attempt, state.EventReplan, "limit_reached", "", map[string]any{
			"reason": reason, "plan_revision": s.st.PlanRevision,
		})
		return s.failWorkflow("replan limit reached (maximum 2 plan revisions): " + reason)
	}
	from := s.st.PlanRevision
	s.st.PlanRevision++
	// Remove previous plan tasks; seed tasks remain.
	kept := s.st.Tasks[:0]
	for _, t := range s.st.Tasks {
		if seedKeys[t.Spec.Key] {
			kept = append(kept, t)
		}
	}
	s.st.Tasks = kept
	s.st.CandidatePlan = nil
	if planning := s.st.Task("planning"); planning != nil {
		planning.Status = state.TaskPending
		planning.Attempts = 0
		planning.ClarificationRounds = 0
		planning.FallbackUsed = false
		planning.NonFallbackable = false
		planning.LastError = ""
		planning.Feedback = append(planning.Feedback, "Replan triggered ("+reason+"): "+feedback)
	}
	assignFaults(s.st)
	if err := s.save(); err != nil {
		return err
	}
	s.emit(state.ActorEngine, info.key, info.attempt, state.EventReplan, "scheduled", "", map[string]any{
		"reason": reason, "from_revision": from, "to_revision": s.st.PlanRevision, "feedback": provider.RedactSecrets(feedback),
	})
	return nil
}

func (s *session) handleFailure(ctx context.Context, task *state.TaskState, info attemptInfo, kind, feedback, origin string) error {
	if err := s.rollbackWorkspace(task, info.attempt, origin, kind); err != nil {
		return err
	}
	feedback = strings.TrimSpace(provider.RedactSecrets(feedback))
	if feedback == "" {
		feedback = kind
	}
	if len(feedback) > 2000 {
		feedback = feedback[len(feedback)-2000:]
	}
	task.LastError = feedback
	task.Feedback = append(task.Feedback, feedback)
	if len(task.Feedback) > 6 {
		task.Feedback = task.Feedback[len(task.Feedback)-6:]
	}
	switch kind {
	case provider.ErrTimeout, provider.ErrUnavailable:
		// Eligible provider failures may fall back after primary attempts are exhausted.
	default:
		task.NonFallbackable = true
	}
	if kind == "policy" {
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", origin, map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		})
		task.Status = state.TaskFailed
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy", origin, map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		})
		return s.failWorkflow("provider policy failure in task " + task.Spec.Key + ": " + feedback)
	}
	terminal := func() error {
		task.Status = state.TaskFailed
		task.LastError = feedback
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, kind, origin, map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		})
		return s.failWorkflow(fmt.Sprintf("task %s failed after %d attempt(s): %s", task.Spec.Key, task.Attempts, kind))
	}
	if task.FallbackUsed && task.Attempts > task.Spec.MaxAttempts {
		return terminal()
	}
	if task.Attempts >= task.Spec.MaxAttempts {
		eligible := kind == provider.ErrTimeout || kind == provider.ErrUnavailable
		if eligible && !task.NonFallbackable && !task.FallbackUsed && s.st.FallbackEnabled {
			task.FallbackUsed = true
			next := task.Attempts + 1
			fromProvider, fromModel := s.e.attemptIdentity(s.st, provider.ProfilePrimary)
			toProvider, toModel := s.e.attemptIdentity(s.st, provider.ProfileFallback)
			s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventFallback, "scheduled", origin, map[string]any{
				"from": "primary", "to": "fallback",
				"from_provider": fromProvider, "from_model": fromModel,
				"provider": toProvider, "model": toModel,
				"to_provider": toProvider, "to_model": toModel,
				"reason": kind, "attempt_next": next,
			})
			s.startRecovery(task, "fallback", kind)
			task.Status = state.TaskPending
			task.LastError = ""
			return s.save()
		}
		return terminal()
	}
	if task.FallbackUsed {
		return terminal()
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventRetry, "scheduled", origin, map[string]any{
		"reason": kind, "attempt_next": task.Attempts + 1, "feedback": feedback,
		"provider": info.provider, "model": info.model,
	})
	s.startRecovery(task, "retry", kind)
	task.Status = state.TaskPending
	task.LastError = ""
	return s.save()
}

func (s *session) recoverOnResume() error {
	if s.st.Pending != nil {
		if s.st.Pending.Kind == "approval" {
			if s.pendingApprovalValid(s.st.Pending) {
				// Keep the pending approval (and a mutating staged diff) for prompting.
				if s.st.Pending.ApprovalKind == state.ApprovalTask {
					if t := s.st.Task(s.st.Pending.Task); t != nil {
						t.Status = state.TaskRunning
					}
				} else if t := s.st.Task(s.st.Pending.Task); t != nil {
					t.Status = state.TaskRunning
				}
				return s.save()
			}
			return s.resolveStalePendingApproval(s.st.Pending)
		}
		if s.st.Pending.Kind == "clarification" {
			if err := s.cleanWorkspaceForStale("resume_dirty_workspace"); err != nil {
				return err
			}
			for i := range s.st.Tasks {
				t := &s.st.Tasks[i]
				if t.Status == state.TaskRunning {
					t.Status = state.TaskPending
				}
			}
			if t := s.st.Task(s.st.Pending.Task); t != nil {
				t.Status = state.TaskPending
			}
			return s.save()
		}
	}
	// A crash mid-attempt may have left ignore rules hiding files from cleanup.
	for _, t := range s.st.Tasks {
		if t.Status == state.TaskRunning && t.Spec.Mutating && s.st.IgnoreBefore != nil {
			if _, err := s.ws.RemoveNewIgnoreRules(s.st.IgnoreBefore); err != nil {
				return err
			}
			s.st.IgnoreBefore = nil
		}
	}
	if err := s.cleanWorkspaceForStale("resume_dirty_workspace"); err != nil {
		return err
	}
	for i := range s.st.Tasks {
		t := &s.st.Tasks[i]
		if t.Status == state.TaskRunning {
			// Hard crash: conservatively retain the in-flight attempt count.
			t.Status = state.TaskPending
		}
	}
	return s.save()
}

func (s *session) stop(ctx context.Context) (*state.State, error) {
	p := s.st.Pending
	if p != nil {
		switch p.Kind {
		case "approval":
			if p.ApprovalKind == state.ApprovalTask {
				if t := s.st.Task(p.Task); t != nil && t.Spec.Mutating {
					if err := s.rollbackWorkspace(t, t.Attempts, t.Origin, "stop_checkpoint_restored"); err != nil {
						return s.st, err
					}
					if t.Attempts > 0 {
						t.Attempts--
					}
					t.Status = state.TaskPending
					s.st.Pending = nil
				}
			}
			// Read-only approvals (design, plan, release, non-mutating task) keep the pending checkpoint.
		case "clarification":
			for i := range s.st.Tasks {
				t := &s.st.Tasks[i]
				if t.Spec.Key == p.Task {
					t.Status = state.TaskPending
					continue
				}
				if t.Status == state.TaskRunning {
					t.Status = state.TaskPending
					if t.Attempts > 0 {
						t.Attempts--
					}
				}
			}
		}
	} else {
		dirty, err := s.ws.Dirty()
		if err != nil {
			return s.st, err
		}
		for i := range s.st.Tasks {
			t := &s.st.Tasks[i]
			if t.Status != state.TaskRunning {
				continue
			}
			if t.Spec.Mutating && dirty {
				if err := s.rollbackWorkspace(t, t.Attempts, t.Origin, "stop_checkpoint_restored"); err != nil {
					return s.st, err
				}
				dirty = false
			}
			if t.Attempts > 0 {
				t.Attempts--
			}
			t.Status = state.TaskPending
			t.LastError = ""
		}
		if dirty, _ := s.ws.Dirty(); dirty {
			_ = s.ws.Clean()
			s.emit(state.ActorEngine, "", 0, state.EventRollback, "rolled_back", "", map[string]any{"reason": "stop_dirty_workspace"})
		}
	}
	s.st.Status = state.StatusStopped
	if err := s.save(); err != nil {
		return s.st, err
	}
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowStopped, "stopped", "", map[string]any{"reason": "signal"})
	return s.st, ErrStopped
}

func summarizePlan(specs []state.TaskSpec) string {
	var parts []string
	for _, s := range specs {
		mut := "read-only"
		if s.Mutating {
			mut = "mutating"
		}
		scope := "none"
		if len(s.WriteScope) > 0 {
			scope = strings.Join(s.WriteScope, ",")
		}
		parts = append(parts, fmt.Sprintf("%s[%s,%s,attempts=%d,high_impact=%t,deps=%s] write_scope=%s objective=%s", s.Key, s.Skill, mut, s.MaxAttempts, s.HighImpact, strings.Join(s.DependsOn, "|"), scope, s.Objective))
	}
	return strings.Join(parts, "; ")
}
