package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/imhttran/Detent/internal/config"
	"github.com/imhttran/Detent/internal/github"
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
	Request        string
	Name           string
	ApprovalPolicy string
	Provider       string
	MockScript     string
	Faults         []state.FaultSpec
	Issue          IssueInput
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
	Issues              github.Tracker
	Pulls               github.PullRequestClient
	Clock               func() time.Time
	Prompter            Prompter
	ProviderFor         ProviderFactory
	VerifierFor         VerifierFactory
	MockFallbackEnabled bool
	VerifyTimeout       time.Duration
	// Sleep waits for provider cooldowns; tests may inject deterministic waits.
	Sleep func(ctx context.Context, d time.Duration) error
	// Progress, when set, receives one generic line per task or workflow
	// transition. It carries no provider output, feedback, or diffs.
	Progress io.Writer

	progressMu sync.Mutex
}

func (e *Engine) now() time.Time {
	if e.Clock != nil {
		return e.Clock().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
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
// the provider/model selected when they started. Reviewer bindings are cleared
// for workflows that started without them so resume never silently introduces a
// new reviewer binding.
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
		if st.ReviewerConfigured {
			cfg.ReviewerProvider = st.ReviewerProvider
			cfg.ReviewerModel = st.ReviewerModel
		} else {
			cfg.ReviewerProvider = ""
			cfg.ReviewerModel = ""
		}
		if st.FallbackConfigEnabled != nil {
			cfg.FallbackEnabled = *st.FallbackConfigEnabled
		}
		cfg.Profiles = nil
		if len(st.ProviderProfiles) > 0 {
			cfg.Profiles = make(map[string]provider.RoleBinding, len(st.ProviderProfiles))
			for name, b := range st.ProviderProfiles {
				cfg.Profiles[name] = provider.RoleBinding{Provider: b.Provider, Model: b.Model}
			}
		}
		cfg.SkillOverrides = nil
		if len(st.SkillOverrides) > 0 {
			cfg.SkillOverrides = make(map[string]provider.RouteOverride, len(st.SkillOverrides))
			for name, ov := range st.SkillOverrides {
				cfg.SkillOverrides[name] = provider.RouteOverride{Primary: ov.Primary, Fallback: ov.Fallback}
			}
		}
		cfg.TaskOverrides = nil
		if len(st.TaskOverrides) > 0 {
			cfg.TaskOverrides = make(map[string]provider.RouteOverride, len(st.TaskOverrides))
			for name, ov := range st.TaskOverrides {
				cfg.TaskOverrides[name] = provider.RouteOverride{Primary: ov.Primary, Fallback: ov.Fallback}
			}
		}
	}
	return cfg
}

func persistProviderProfiles(profiles map[string]provider.RoleBinding) map[string]state.ProviderProfile {
	if len(profiles) == 0 {
		return nil
	}
	out := make(map[string]state.ProviderProfile, len(profiles))
	for name, b := range profiles {
		out[name] = state.ProviderProfile{Provider: b.Provider, Model: b.Model}
	}
	return out
}

func persistProviderOverrides(overrides map[string]provider.RouteOverride) map[string]state.ProviderOverride {
	if len(overrides) == 0 {
		return nil
	}
	out := make(map[string]state.ProviderOverride, len(overrides))
	for name, ov := range overrides {
		out[name] = state.ProviderOverride{Primary: ov.Primary, Fallback: ov.Fallback}
	}
	return out
}

// routeFor resolves the primary and fallback profile names for a task using
// task override > skill override > role defaults.
func (e *Engine) routeFor(st *state.State, spec state.TaskSpec) (provider.TaskRoute, error) {
	return e.configFor(st).Route(spec.Skill, spec.Key)
}

// reviewIndependent reports whether a review task is labeled independent for
// this workflow's effective bindings. A review is independent only when its
// effective binding differs from the primary and enabled fallback bindings and
// from every non-review task's effective binding.
func (e *Engine) reviewIndependent(st *state.State, route provider.TaskRoute) bool {
	cfg := e.configFor(st)
	review, err := cfg.Binding(route.Primary)
	if err != nil {
		return false
	}
	return e.reviewIndependentForBinding(st, review)
}

func (e *Engine) reviewIndependentForBinding(st *state.State, review provider.RoleBinding) bool {
	cfg := e.configFor(st)
	primary, err := cfg.Binding(provider.ProfilePrimary)
	if err != nil || review == primary {
		return false
	}
	if cfg.FallbackEnabled {
		fallback, err := cfg.Binding(provider.ProfileFallback)
		if err != nil || review == fallback {
			return false
		}
	}
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Spec.Skill == "review" {
			continue
		}
		r, rerr := cfg.Route(t.Spec.Skill, t.Spec.Key)
		if rerr != nil {
			return false
		}
		b, berr := cfg.Binding(r.Primary)
		if berr != nil || b == review {
			return false
		}
		if cfg.FallbackEnabled && r.Fallback != "" {
			fb, fberr := cfg.Binding(r.Fallback)
			if fberr != nil || fb == review {
				return false
			}
		}
	}
	return true
}

func (e *Engine) attemptIdentity(st *state.State, profile string) (string, string) {
	return e.attemptIdentityFor(st, profile, "")
}

func (e *Engine) attemptIdentityFor(st *state.State, profile, modelOverride string) (string, string) {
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
	if modelOverride != "" {
		b.Model = modelOverride
	}
	return b.Provider, b.Model
}

func (e *Engine) Run(ctx context.Context, opts RunOptions) (*state.State, error) {
	hasIssue := !opts.Issue.Ref.IsZero()
	if hasIssue && strings.TrimSpace(opts.Request) != "" {
		return nil, fmt.Errorf("workflow: request and issue are mutually exclusive")
	}
	if !hasIssue && strings.TrimSpace(opts.Request) == "" {
		return nil, fmt.Errorf("workflow: request must not be empty")
	}
	if hasIssue {
		if err := opts.Issue.Ref.Validate(); err != nil {
			return nil, fmt.Errorf("workflow: invalid issue reference: %w", err)
		}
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
	name, err := state.NormalizeWorkflowName(opts.Name)
	if err != nil {
		return nil, err
	}
	approvalPolicy, err := ParseApprovalPolicy(opts.ApprovalPolicy)
	if err != nil {
		return nil, err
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
	request := opts.Request
	var issueLink *state.IssueLink
	if hasIssue {
		if e.Issues == nil {
			return nil, fmt.Errorf("workflow: GitHub issue %s requires an issue client", opts.Issue.Ref)
		}
		issue, ierr := e.Issues.GetIssue(ctx, opts.Issue.Ref)
		if ierr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("workflow: fetch GitHub issue %s: %s", opts.Issue.Ref, provider.RedactSecrets(ierr.Error()))
		}
		if !issue.Ref.IsZero() && !issue.Ref.Equal(opts.Issue.Ref) {
			return nil, fmt.Errorf("workflow: GitHub issue lookup returned %s for %s", issue.Ref, opts.Issue.Ref)
		}
		request = BuildIssueRequest(opts.Issue.Ref, issue)
		mockFile := opts.Issue.MockFile
		if strings.TrimSpace(mockFile) != "" {
			abs, aerr := filepath.Abs(mockFile)
			if aerr != nil {
				return nil, fmt.Errorf("workflow: resolve GitHub mock file: %w", aerr)
			}
			mockFile = abs
		}
		issueLink = &state.IssueLink{
			Repository: opts.Issue.Ref.Repository(),
			Number:     opts.Issue.Ref.Number,
			URL:        opts.Issue.Ref.URL(),
			Publish:    opts.Issue.Publish,
			MockFile:   mockFile,
		}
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
	st := state.NewState(id, request, opts.Provider, origin, now)
	st.Name = name
	st.Issue = issueLink
	st.ApprovalPolicy = approvalPolicy.String()
	st.PrimaryProvider = cfg.PrimaryProvider
	st.PrimaryModel = cfg.PrimaryModel
	st.FallbackProvider = cfg.FallbackProvider
	st.FallbackModel = cfg.FallbackModel
	st.ReviewerProvider = cfg.ReviewerProvider
	st.ReviewerConfigured = cfg.ReviewerConfigured()
	st.ReviewerModel = ""
	if st.ReviewerConfigured {
		reviewerModels, merr := cfg.ReviewerModelList()
		if merr != nil {
			return nil, fmt.Errorf("workflow: %w", merr)
		}
		st.ReviewerModel = strings.Join(reviewerModels, ",")
	}
	st.ProviderProfiles = persistProviderProfiles(cfg.Profiles)
	st.SkillOverrides = persistProviderOverrides(cfg.SkillOverrides)
	st.TaskOverrides = persistProviderOverrides(cfg.TaskOverrides)
	fallbackConfigEnabled := cfg.FallbackEnabled
	st.FallbackConfigEnabled = &fallbackConfigEnabled
	st.MockScript = mockScript
	st.FallbackEnabled = fallbackEnabled
	st.Faults = append([]state.FaultSpec{}, opts.Faults...)
	st.Brownfield = detectBrownfield(e.RepoRoot, request, e.Target.BrownfieldPaths)
	for _, spec := range SeedTaskSpecs(st.Brownfield) {
		st.Tasks = append(st.Tasks, state.TaskState{Spec: spec, Status: state.TaskPending, Revision: st.PlanRevision})
	}
	assignFaults(st)

	prov, err := e.providerFor(cfg, st)
	if err != nil {
		return nil, err
	}
	snapshotBefore, err := workspace.SourceSnapshot(e.RepoRoot)
	if err != nil {
		return nil, err
	}
	fpBefore := snapshotBefore.Fingerprint()
	ws, err := workspace.Create(e.RepoRoot, e.VarRoot, id)
	if err != nil {
		return nil, err
	}
	snapshotAfter, err := workspace.SourceSnapshot(e.RepoRoot)
	if err != nil {
		_ = os.RemoveAll(ws.Dir)
		_ = os.RemoveAll(ws.GitDir)
		return nil, err
	}
	if fpBefore != snapshotAfter.Fingerprint() {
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
	if err := e.saveBaseline(store, st, snapshotBefore); err != nil {
		_ = os.RemoveAll(ws.Dir)
		_ = os.RemoveAll(ws.GitDir)
		return nil, err
	}
	if err := store.Save(st); err != nil {
		return nil, err
	}
	ev, err := state.OpenEvents(store.EventsPath(), e.Clock)
	if err != nil {
		return nil, err
	}
	defer ev.Close()
	baseline, err := e.loadBaseline(store, st)
	if err != nil {
		return nil, err
	}
	s := &session{e: e, store: store, ws: ws, st: st, ev: ev, prov: prov, baseline: baseline, policy: approvalPolicy, now: e.now}
	workflowProvider := st.Provider
	if opts.Provider == provider.ProviderClaude {
		if b, berr := cfg.Binding(provider.ProfilePrimary); berr == nil {
			workflowProvider = b.Provider
		}
	}
	startDetail := map[string]any{
		"provider":          workflowProvider,
		"adapter":           st.Provider,
		"primary_provider":  cfg.PrimaryProvider,
		"primary_model":     cfg.PrimaryModel,
		"fallback_provider": cfg.FallbackProvider,
		"fallback_model":    cfg.FallbackModel,
		"fallback_enabled":  st.FallbackEnabled,
		"brownfield":        st.Brownfield,
		"approval_policy":   approvalPolicy.String(),
		"plan_revision":     st.PlanRevision,
	}
	if st.ReviewerConfigured {
		startDetail["reviewer_provider"] = st.ReviewerProvider
		startDetail["reviewer_model"] = st.ReviewerModel
		startDetail["reviewer_independent"] = cfg.ReviewerIndependent()
	}
	if len(cfg.Profiles) > 0 {
		startDetail["provider_profiles"] = cfg.Profiles
	}
	if len(cfg.SkillOverrides) > 0 {
		startDetail["skill_overrides"] = cfg.SkillOverrides
	}
	if len(cfg.TaskOverrides) > 0 {
		startDetail["task_overrides"] = cfg.TaskOverrides
	}
	if st.Name != "" {
		startDetail["name"] = st.Name
	}
	if st.Issue != nil {
		startDetail["issue"] = opts.Issue.Ref.String()
		startDetail["issue_publish"] = st.Issue.Publish
	}
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowStarted, "started", st.Origin, startDetail)
	if st.Issue != nil {
		s.emit(state.ActorEngine, "", 0, state.EventIssueLinked, "linked", "", map[string]any{
			"repository": st.Issue.Repository, "issue_number": st.Issue.Number,
			"issue_url": st.Issue.URL, "publish": st.Issue.Publish,
		})
	}
	s.publishIssueUpdate("progress", "started", "progress:started", "Workflow started.")
	verifier, err := e.verifierFor(ws)
	if err != nil {
		return s.st, s.failInfrastructurePreflight("create verifier: " + err.Error())
	}
	s.verifier = verifier
	if err := s.ensureInfrastructurePreflight(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return s.stop(ctx)
		}
		return s.st, err
	}
	if err := s.warmAndBaseline(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return s.stop(ctx)
		}
		return s.st, err
	}
	return s.run(ctx)
}

// failInfrastructurePreflight records a pre-dispatch infrastructure failure
// separately from provider or agent failures.
func (s *session) failInfrastructurePreflight(detail string) error {
	detail = provider.RedactSecrets(strings.TrimSpace(detail))
	s.emit(state.ActorEngine, "", 0, state.EventVerification, "failed", "", map[string]any{
		"stage": "infrastructure-preflight", "output": detail, "infrastructure_failure": true,
	})
	return s.failWorkflow("infrastructure failure: infrastructure preflight failed: " + detail)
}

// infrastructurePreflight runs before any provider dispatch on the workspace and
// verification commands that will be used by the workflow.
func (s *session) infrastructurePreflight(ctx context.Context) error {
	if err := s.verifier.Preflight(ctx); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return context.Canceled
		}
		return s.failInfrastructurePreflight(err.Error())
	}
	return nil
}

func (s *session) ensureInfrastructurePreflight(ctx context.Context) error {
	if s.preflighted {
		return nil
	}
	if err := s.infrastructurePreflight(ctx); err != nil {
		return err
	}
	s.preflighted = true
	return nil
}

// warmAndBaseline runs before any provider dispatch, on the unmodified
// workspace.
func (s *session) warmAndBaseline(ctx context.Context) error {
	if err := s.verifier.Warm(ctx); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return context.Canceled
		}
		output := provider.RedactSecrets(err.Error())
		s.emit(state.ActorEngine, "", 0, state.EventVerification, "failed", "", map[string]any{
			"stage": "baseline-warm", "command": commandString(s.e.Target.Verification.WarmCommand()),
			"output": output, "infrastructure_failure": true,
		})
		return s.failWorkflow("infrastructure failure: baseline verification warm-up failed: " + output)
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

// RecoveryBlocker reports why a failed workflow cannot be reopened for
// recovery, or nil when every failed task still has an unconsumed attempt
// within its existing budget. It does not change state.
func RecoveryBlocker(st *state.State) error {
	_, err := recoverableFailedTasks(st)
	return err
}

func recoverableFailedTasks(st *state.State) ([]*state.TaskState, error) {
	if st.Pending != nil {
		return nil, fmt.Errorf("workflow %s has a pending checkpoint; cannot reopen failed state; start a new workflow", st.ID)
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
	return failed, nil
}

// reopenFailedTasks permits governed recovery of a failed workflow only when
// RecoveryBlocker finds no blocker. Attempt counts, approvals, artifacts,
// checkpoints, and history are unchanged.
func reopenFailedTasks(st *state.State) ([]*state.TaskState, error) {
	failed, err := recoverableFailedTasks(st)
	if err != nil {
		return nil, err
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
	approvalPolicy, err := parsePersistedApprovalPolicy(st)
	if err != nil {
		return st, err
	}
	st.ApprovalPolicy = approvalPolicy.String()
	if st.Issue != nil {
		if _, ierr := github.NewRef(st.Issue.Repository, st.Issue.Number); ierr != nil {
			return st, fmt.Errorf("workflow %s has an invalid linked GitHub issue: %w", id, ierr)
		}
	}
	if st.Status == state.StatusCompleted {
		return st, fmt.Errorf("workflow %s is already completed", id)
	}
	// Older states recorded no role bindings, and the built-in primary and
	// fallback have since swapped: defaulting them would silently rebind.
	if st.Provider == provider.ProviderClaude && (st.PrimaryProvider == "" || st.PrimaryModel == "" || st.FallbackProvider == "" || st.FallbackModel == "") {
		return st, fmt.Errorf("workflow %s predates saved provider bindings and cannot be resumed: finish it with the Detent version that started it, or start a new run", id)
	}
	if st.ReviewerConfigured && (st.ReviewerProvider == "" || st.ReviewerModel == "") {
		return st, fmt.Errorf("workflow %s has an incomplete saved reviewer binding and cannot be resumed", id)
	}
	if !st.ReviewerConfigured && (st.ReviewerProvider != "" || st.ReviewerModel != "") {
		return st, fmt.Errorf("workflow %s has an inconsistent saved reviewer binding and cannot be resumed", id)
	}
	prevStatus := st.Status
	recoveryMode := ""
	var reopenedTasks []*state.TaskState
	if st.Status == state.StatusFailed {
		if rerr := RecoveryBlocker(st); rerr != nil {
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
	baseline, err := e.loadBaseline(store, st)
	if err != nil {
		return st, err
	}
	ws, err := workspace.Open(e.RepoRoot, e.VarRoot, id, st.Baseline)
	if err != nil {
		return st, err
	}
	ev, err := state.OpenEvents(store.EventsPath(), e.Clock)
	if err != nil {
		return st, err
	}
	defer ev.Close()
	s := &session{e: e, store: store, ws: ws, st: st, ev: ev, prov: prov, baseline: baseline, policy: approvalPolicy, now: e.now}
	resumeDetail := map[string]any{"previous_status": string(prevStatus), "approval_policy": approvalPolicy.String()}
	if recoveryMode != "" {
		resumeDetail["recovery"] = recoveryMode
	}
	if st.Name != "" {
		resumeDetail["name"] = st.Name
	}
	if st.Issue != nil {
		resumeDetail["issue"] = st.Issue.RefString()
	}
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowStarted, "resumed", st.Origin, resumeDetail)
	verifier, err := e.verifierFor(ws)
	if err != nil {
		return s.st, s.failInfrastructurePreflight("create verifier: " + err.Error())
	}
	s.verifier = verifier
	if recoveryMode != "" {
		var rerr error
		reopenedTasks, rerr = reopenFailedTasks(st)
		if rerr != nil {
			return s.st, rerr
		}
	}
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
		if perr := s.ensureInfrastructurePreflight(ctx); perr != nil {
			if errors.Is(perr, context.Canceled) {
				return s.stop(ctx)
			}
			return s.st, perr
		}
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
	key               string
	attempt           int
	profile           string
	origin            string
	fault             string
	revision          int
	provider          string
	model             string
	modelOverride     string
	reviewIndependent bool
	durationMS        int64
	providerErr       *provider.Error
	denials           []provider.PermissionDenial
	cooldownWait      time.Duration
}

type attemptResult struct {
	finishedAt    time.Time     // execution boundary captured before the batch barrier
	prompt        *PromptReport // emitted when the result is processed so parallel tasks log in order
	resp          *provider.Response
	usage         *provider.Usage             // reported even when the attempt then fails
	denials       []provider.PermissionDenial // reported whatever the outcome
	perr          *provider.Error
	fatalErr      error
	canceled      bool
	releaseVerify *workspace.Result
	releaseErr    error
	ignoreRules   []string // .gitignore files the provider added or changed
	provider      string
	model         string
	duration      int64
	planted       []string // Claude settings found before provider launch
}

type session struct {
	// unsettledReviews counts reviews in the running batch that did not
	// approve. A replan discards the rest of the batch, unread.
	unsettledReviews int
	e                *Engine
	store            *state.Store
	ws               *workspace.Workspace
	st               *state.State
	ev               *state.EventLog
	prov             provider.TaskProvider
	verifier         Verifier
	baseline         *workspace.SourceBaseline
	now              func() time.Time
	auditErr         error
	recovery         int
	preflighted      bool
	policy           ApprovalPolicy
}

func (s *session) approvalPolicy() ApprovalPolicy {
	if s.policy == "" {
		return ApprovalPolicyStandard
	}
	return s.policy
}

func (s *session) save() error {
	s.st.UpdatedAt = s.now()
	return s.store.Save(s.st)
}

func (s *session) emit(actor, task string, attempt int, typ, outcome, origin string, detail map[string]any) {
	s.emitAt(time.Time{}, actor, task, attempt, typ, outcome, origin, detail)
}

func (s *session) emitAt(at time.Time, actor, task string, attempt int, typ, outcome, origin string, detail map[string]any) {
	if s.auditErr != nil {
		return
	}
	_, err := s.ev.Append(state.Event{
		Time:     at,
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
		return
	}
	s.e.progress(task, attempt, typ, outcome)
}

var progressTypes = map[string]bool{
	state.EventTaskStarted: true, state.EventTaskCompleted: true, state.EventTaskFailed: true,
	state.EventRetry: true, state.EventFallback: true, state.EventReplan: true,
}

func (e *Engine) progress(task string, attempt int, typ, outcome string) {
	if e.Progress == nil || !progressTypes[typ] {
		return
	}
	line := "progress: " + typ
	if task != "" {
		line += " task=" + task
	}
	if attempt > 0 {
		line += fmt.Sprintf(" attempt=%d", attempt)
	}
	if outcome != "" {
		line += " outcome=" + outcome
	}
	e.progressMu.Lock()
	defer e.progressMu.Unlock()
	fmt.Fprintln(e.Progress, line)
}

func (s *session) failWorkflow(reason string) error {
	s.st.Status = state.StatusFailed
	s.st.Pending = nil
	_ = s.save()
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowFailed, "failed", s.st.Origin, map[string]any{"reason": reason})
	s.publishIssueUpdate("result", "failed", fmt.Sprintf("result:failed:r%d:%s", s.st.PlanRevision, shortIssueHash(reason)), issueResultSummary("failed"))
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
	s.publishIssueUpdate("result", "completed", fmt.Sprintf("result:completed:r%d", s.st.PlanRevision), issueResultSummary("completed"))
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
		if err := s.ensureInfrastructurePreflight(ctx); err != nil {
			if errors.Is(err, context.Canceled) {
				return s.stop(ctx)
			}
			return s.st, err
		}
		batch := s.selectBatch(ready)
		infos, err := s.prepareBatch(batch)
		if err != nil {
			return s.st, err
		}
		results := s.executeBatch(ctx, infos, batch)
		if ctx.Err() != nil || anyCanceled(results) {
			return s.stop(ctx)
		}
		var awaiting error
		s.unsettledReviews = 0
		for i := range results {
			if batch[i].Spec.Skill == "review" && !approved(results[i]) {
				s.unsettledReviews++
			}
		}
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

func (s *session) selectBatch(ready []*state.TaskState) []*state.TaskState {
	return selectBatchWithPolicy(ready, s.approvalPolicy())
}

// selectBatchWithPolicy runs mutating, high-impact, and approval-requiring tasks
// exclusively. A batch must never produce two pending approval checkpoints: the
// workflow stores one Pending record, so a second result would overwrite the
// first decision and strand its task.
func selectBatchWithPolicy(ready []*state.TaskState, policy ApprovalPolicy) []*state.TaskState {
	for _, t := range ready {
		if t.Spec.Mutating || t.Spec.HighImpact || policy.requiresHumanApproval(state.ApprovalTask, t) {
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

func selectBatch(ready []*state.TaskState) []*state.TaskState {
	return selectBatchWithPolicy(ready, ApprovalPolicyStandard)
}

func (s *session) prepareBatch(batch []*state.TaskState) ([]attemptInfo, error) {
	infos := make([]attemptInfo, 0, len(batch))
	now := s.now()
	for _, task := range batch {
		fallbackAttempt := task.FallbackUsed
		if task.Spec.Skill == "review" && fallbackAttempt {
			task.Status = state.TaskFailed
			task.LastError = "review tasks do not support fallback to the implementation provider"
			return nil, s.failWorkflow("task " + task.Spec.Key + " review task cannot use fallback")
		}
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
		route, err := s.e.routeFor(s.st, task.Spec)
		if err != nil {
			task.Status = state.TaskFailed
			task.LastError = "provider routing: " + err.Error()
			return nil, s.failWorkflow("task " + task.Spec.Key + " provider routing: " + err.Error())
		}
		profile := route.Primary
		review := task.Spec.Skill == "review"
		if fallbackAttempt {
			if route.Fallback == "" {
				task.Status = state.TaskFailed
				task.LastError = "fallback is not eligible for this task"
				return nil, s.failWorkflow("task " + task.Spec.Key + " has no fallback-eligible profile")
			}
			profile = route.Fallback
		}
		selectedReviewer := provider.RoleBinding{}
		selectedModel := ""
		if review && !fallbackAttempt && profile == provider.ProfileReviewer {
			bindings, berr := s.e.configFor(s.st).ReviewerBindings()
			if berr != nil {
				task.Status = state.TaskFailed
				task.LastError = "reviewer model list: " + berr.Error()
				return nil, s.failWorkflow("task " + task.Spec.Key + " reviewer model list: " + berr.Error())
			}
			if len(bindings) > 0 {
				idx := s.st.ReviewerIndex % len(bindings)
				if idx < 0 {
					idx = 0
				}
				selectedReviewer = bindings[idx]
				s.st.ReviewerIndex = (idx + 1) % len(bindings)
				selectedModel = selectedReviewer.Model
			}
		}
		cooldownWait, cooldownUntil := s.profileCooldownWait(profile, now)
		independent := false
		if review {
			if selectedReviewer.Model != "" {
				independent = s.e.reviewIndependentForBinding(s.st, selectedReviewer)
			} else {
				independent = s.e.reviewIndependent(s.st, route)
			}
			task.ReviewIndependent = &independent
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
		primaryAttempt := !fallbackAttempt
		if primaryAttempt {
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
			key:               task.Spec.Key,
			attempt:           task.Attempts,
			profile:           profile,
			origin:            origin,
			fault:             faultName,
			revision:          s.st.PlanRevision,
			modelOverride:     selectedModel,
			reviewIndependent: independent,
			cooldownWait:      cooldownWait,
		}
		info.provider, info.model = s.e.attemptIdentityFor(s.st, profile, selectedModel)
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
		if cooldownWait > 0 {
			detail["cooldown_wait_ms"] = cooldownWait.Milliseconds()
			detail["cooldown_until"] = cooldownUntil.UTC().Format(time.RFC3339Nano)
		}
		if review {
			detail["review_independent"] = independent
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
	// executeAttempt captures each finish time before the batch barrier. Emit
	// those timestamps in deterministic task order instead of using the
	// later, sequentially processed completion/failure event times.
	for i := range infos {
		s.emitAt(results[i].finishedAt, state.ActorEngine, infos[i].key, infos[i].attempt, state.EventTaskExecutionEnded, "finished", infos[i].origin, map[string]any{
			"plan_revision": infos[i].revision,
		})
	}
	// The provider has already spent these tokens, so record them here: results
	// can be dropped unprocessed by cancellation, a terminal failure, or a replan.
	for i := range infos {
		if results[i].usage != nil {
			s.emitUsage(infos[i].key, infos[i], results[i])
		}
	}
	return results
}
