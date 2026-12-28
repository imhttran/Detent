package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/config"
	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

type preflightRunnerFunc func(context.Context, workspace.Command) (workspace.Result, error)

func (f preflightRunnerFunc) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	return f(ctx, cmd)
}

func sandboxCommandParts(t *testing.T, cmd workspace.Command) (string, string, []string) {
	t.Helper()
	profile, name, args, err := workspace.SandboxCommandParts(cmd)
	if err != nil {
		t.Fatalf("sandbox command %q %v: %v", cmd.Name, cmd.Args, err)
	}
	return profile, name, args
}

func envHas(env []string, entry string) bool {
	for _, e := range env {
		if e == entry {
			return true
		}
	}
	return false
}

func probePathAllowed(sb *workspace.Sandbox, path string) bool {
	return workspace.EnsureWithin(sb.WorkspaceDir, path) == nil || workspace.EnsureWithin(sb.CacheDir, path) == nil
}

// createProbeScript is the exact script preflight must use to create files. It
// is repeated here so that a change, such as a return to touch (which sets file
// times and fails under the Linux sandbox with GNU coreutils), fails on any host.
const createProbeScript = `for f in "$@"; do : > "$f" || exit 1; done`

// createProbePaths returns the paths a file-creation probe writes, or nil for
// any other command.
func createProbePaths(exe string, args []string) []string {
	if exe == "/bin/sh" && len(args) > 3 && args[0] == "-c" && args[1] == createProbeScript && args[2] == "detent-create" {
		return args[3:]
	}
	return nil
}

func defaultProbeSuccess(sb *workspace.Sandbox, exe string, args []string) (workspace.Result, error) {
	switch exe {
	case "/usr/bin/true":
		return workspace.Result{ExitCode: 0}, nil
	case "/bin/sh":
		paths := createProbePaths(exe, args)
		if paths == nil {
			return workspace.Result{ExitCode: 1, Stderr: "unexpected shell probe"}, nil
		}
		for _, path := range paths {
			if !probePathAllowed(sb, path) {
				return workspace.Result{ExitCode: 1, Stderr: "operation not permitted"}, nil
			}
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				return workspace.Result{}, err
			}
		}
		return workspace.Result{ExitCode: 0}, nil
	case "/bin/test":
		if len(args) != 2 || args[0] != "-x" {
			return workspace.Result{ExitCode: 1, Stderr: "unexpected test arguments"}, nil
		}
		if _, err := os.Stat(args[1]); err != nil {
			return workspace.Result{ExitCode: 1}, nil
		}
		return workspace.Result{ExitCode: 0}, nil
	case "/usr/bin/curl", "/bin/curl", "/usr/bin/nc", "/bin/nc":
		return workspace.Result{ExitCode: 1, Stderr: "Operation not permitted"}, nil
	default:
		return workspace.Result{ExitCode: 1, Stderr: "unexpected sandbox probe executable " + exe}, nil
	}
}

func preflightRunner(t *testing.T, sb *workspace.Sandbox, override func(exe string, args []string, cmd workspace.Command) (workspace.Result, error, bool)) workspace.Runner {
	t.Helper()
	return preflightRunnerFunc(func(_ context.Context, cmd workspace.Command) (workspace.Result, error) {
		profile, exe, args := sandboxCommandParts(t, cmd)
		if profile != sb.Profile {
			t.Fatalf("sandbox profile mismatch: got %d bytes, want %d bytes", len(profile), len(sb.Profile))
		}
		if cmd.Dir != sb.WorkspaceDir {
			t.Fatalf("sandbox dir = %q, want workspace %q", cmd.Dir, sb.WorkspaceDir)
		}
		if !envHas(cmd.Env, "TMPDIR="+sb.TempDir) || !envHas(cmd.Env, "GOCACHE="+filepath.Join(sb.CacheDir, "go-build")) {
			t.Fatalf("sandbox env not the workflow cache env: %v", cmd.Env)
		}
		if override != nil {
			if res, err, handled := override(exe, args, cmd); handled {
				return res, err
			}
		}
		return defaultProbeSuccess(sb, exe, args)
	})
}

func newPreflightTestVerifier(t *testing.T, cfg config.Verification) (*sandboxVerifier, *workspace.Workspace) {
	t.Helper()
	repo := setupRepo(t)
	ws, err := workspace.Create(repo, t.TempDir(), "wf-preflight")
	if err != nil {
		t.Fatalf("workspace.Create: %v", err)
	}
	verifier, err := NewSandboxVerifier(ws, time.Second, cfg)
	if err != nil {
		t.Fatalf("NewSandboxVerifier: %v", err)
	}
	sv, ok := verifier.(*sandboxVerifier)
	if !ok {
		t.Fatalf("verifier type = %T", verifier)
	}
	return sv, ws
}

func assertNoPreflightProbes(t *testing.T, roots ...string) {
	t.Helper()
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if strings.HasPrefix(d.Name(), ".detent-preflight-") {
				t.Errorf("preflight left probe file %s", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}

func validPreflightConfig() config.Verification {
	return config.Verification{
		Warm:      []string{"/usr/bin/true"},
		Baseline:  []string{"/usr/bin/true"},
		Verify:    []string{"/usr/bin/true"},
		VerifyAll: []string{"/usr/bin/true"},
	}
}

func TestSandboxVerifierPreflightUsesWorkflowContextAndCleansProbes(t *testing.T) {
	t.Parallel()
	sv, ws := newPreflightTestVerifier(t, validPreflightConfig())
	sb := sv.sb
	var created []string
	var sandboxCalls int
	base := preflightRunner(t, sb, nil)
	sb.Runner = preflightRunnerFunc(func(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
		sandboxCalls++
		_, exe, args := sandboxCommandParts(t, cmd)
		created = append(created, createProbePaths(exe, args)...)
		return base.Run(ctx, cmd)
	})
	if err := sv.Preflight(context.Background()); err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	if sandboxCalls < 5 {
		t.Fatalf("sandbox calls = %d, want profile, write, and executable probes", sandboxCalls)
	}
	var sawWorkspace, sawCache, sawOutside bool
	for _, path := range created {
		switch {
		case workspace.EnsureWithin(sb.WorkspaceDir, path) == nil:
			sawWorkspace = true
		case workspace.EnsureWithin(sb.CacheDir, path) == nil:
			sawCache = true
		case workspace.EnsureWithin(filepath.Dir(sb.CacheDir), path) == nil:
			sawOutside = true
		}
	}
	if !sawWorkspace || !sawCache || !sawOutside {
		t.Fatalf("probe paths = %v, want workspace, cache, and outside paths", created)
	}
	assertNoPreflightProbes(t, ws.Dir, sb.CacheDir, filepath.Dir(sb.CacheDir))
}

func TestSandboxVerifierPreflightFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		override func(sb *workspace.Sandbox, exe string, args []string) (workspace.Result, error, bool)
		want     string
	}{
		{
			name: "sandbox start failure",
			override: func(_ *workspace.Sandbox, _ string, _ []string) (workspace.Result, error, bool) {
				return workspace.Result{}, errors.New("sandbox-exec unavailable"), true
			},
			want: "sandbox_profile_valid",
		},
		{
			name: "sandbox profile rejected",
			override: func(_ *workspace.Sandbox, exe string, args []string) (workspace.Result, error, bool) {
				if exe == "/usr/bin/true" && len(args) == 0 {
					return workspace.Result{ExitCode: 1, Stderr: "sandbox profile invalid"}, nil, true
				}
				return workspace.Result{}, nil, false
			},
			want: "sandbox_profile_valid",
		},
		{
			name: "workspace write denied",
			override: func(sb *workspace.Sandbox, exe string, args []string) (workspace.Result, error, bool) {
				for _, path := range createProbePaths(exe, args) {
					if workspace.EnsureWithin(sb.WorkspaceDir, path) == nil {
						return workspace.Result{ExitCode: 1, Stderr: "workspace write denied"}, nil, true
					}
				}
				return workspace.Result{}, nil, false
			},
			want: "workspace_write_allowed",
		},
		{
			name: "cache write denied",
			override: func(sb *workspace.Sandbox, exe string, args []string) (workspace.Result, error, bool) {
				for _, path := range createProbePaths(exe, args) {
					if workspace.EnsureWithin(sb.CacheDir, path) == nil {
						return workspace.Result{ExitCode: 1, Stderr: "cache write denied"}, nil, true
					}
				}
				return workspace.Result{}, nil, false
			},
			want: "cache_write_allowed",
		},
		{
			name: "outside write not denied",
			override: func(sb *workspace.Sandbox, exe string, args []string) (workspace.Result, error, bool) {
				for _, path := range createProbePaths(exe, args) {
					if !probePathAllowed(sb, path) {
						if err := os.WriteFile(path, nil, 0o644); err != nil {
							return workspace.Result{}, err, true
						}
						return workspace.Result{ExitCode: 0}, nil, true
					}
				}
				return workspace.Result{}, nil, false
			},
			want: "write_outside_denied",
		},
		{
			name: "tool not executable in sandbox",
			override: func(_ *workspace.Sandbox, exe string, args []string) (workspace.Result, error, bool) {
				if exe == "/bin/test" && len(args) == 2 && args[1] == "/usr/bin/true" {
					return workspace.Result{ExitCode: 1}, nil, true
				}
				return workspace.Result{}, nil, false
			},
			want: "not executable inside the verification sandbox",
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sv, _ := newPreflightTestVerifier(t, validPreflightConfig())
			sb := sv.sb
			sb.Runner = preflightRunner(t, sb, func(exe string, args []string, _ workspace.Command) (workspace.Result, error, bool) {
				return tc.override(sb, exe, args)
			})
			err := sv.Preflight(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Preflight error = %v, want %q", err, tc.want)
			}
			assertNoPreflightProbes(t, sb.CacheDir, filepath.Dir(sb.CacheDir))
		})
	}
}

func TestSandboxVerifierPreflightMissingTooling(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  func() config.Verification
		want string
	}{
		{
			name: "relative executable missing",
			cfg: func() config.Verification {
				cfg := validPreflightConfig()
				cfg.Verify = []string{"./scripts/missing.sh"}
				return cfg
			},
			want: "verification.verify",
		},
		{
			name: "path executable missing",
			cfg: func() config.Verification {
				cfg := validPreflightConfig()
				cfg.Verify = []string{"missing-detent-tool"}
				return cfg
			},
			want: "not found in the workflow PATH",
		},
		{
			name: "relative executable escapes workspace",
			cfg: func() config.Verification {
				cfg := validPreflightConfig()
				cfg.Verify = []string{"../outside-tool"}
				return cfg
			},
			want: "resolves outside the workspace",
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sv, _ := newPreflightTestVerifier(t, tc.cfg())
			sv.sb.Runner = preflightRunnerFunc(func(context.Context, workspace.Command) (workspace.Result, error) {
				t.Fatalf("sandbox runner must not be called before configured toolchains resolve")
				return workspace.Result{}, nil
			})
			err := sv.Preflight(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Preflight error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSandboxVerifierPreflightInvalidConfiguration(t *testing.T) {
	t.Parallel()
	sv, _ := newPreflightTestVerifier(t, validPreflightConfig())
	sv.cfg.Verify = []string{""}
	if err := sv.Preflight(context.Background()); err == nil || !strings.Contains(err.Error(), "verification.verify") {
		t.Fatalf("Preflight error = %v, want verification config error", err)
	}
}

func TestInfrastructurePreflightFailureStopsBeforeProviderDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	fv := &fakeVerifier{preflightFn: func() error {
		return errors.New("sandbox preflight failed: writable cache unavailable")
	}}
	eng := newTestEngine(t, repo, varRoot, prov, fv, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatalf("expected infrastructure preflight failure")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) || !strings.Contains(wfErr.Reason, "infrastructure failure") || !strings.Contains(wfErr.Reason, "preflight") {
		t.Fatalf("expected infrastructure WorkflowFailedError, got %v", err)
	}
	if st.Status != state.StatusFailed {
		t.Fatalf("status = %s", st.Status)
	}
	if got := len(prov.Calls()); got != 0 {
		t.Fatalf("provider calls = %d, want 0 before infrastructure preflight passes", got)
	}
	if fv.preflightCalls != 1 || fv.warmCalls != 0 || fv.baselineCalls != 0 {
		t.Fatalf("verifier calls preflight=%d warm=%d baseline=%d", fv.preflightCalls, fv.warmCalls, fv.baselineCalls)
	}
	evs := readEvents(t, varRoot, st.ID)
	if eventCount(evs, state.EventTaskStarted) != 0 || eventCount(evs, state.EventRetry) != 0 || eventCount(evs, state.EventFallback) != 0 {
		t.Fatalf("no tasks/retries/fallback should run when preflight fails")
	}
	var sawPreflight bool
	for _, e := range evs {
		if e.Type == state.EventVerification && e.Outcome == "failed" && e.Detail["stage"] == "infrastructure-preflight" {
			if v, ok := e.Detail["infrastructure_failure"].(bool); ok && v {
				sawPreflight = true
			}
		}
	}
	if !sawPreflight {
		t.Fatalf("missing infrastructure-preflight verification event")
	}
}

func TestWarmFailureStopsAsInfrastructureBeforeProviderDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	fv := &fakeVerifier{warmFn: func() error { return errors.New("toolchain unavailable") }}
	eng := newTestEngine(t, repo, varRoot, prov, fv, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatalf("expected warm infrastructure failure")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) || !strings.Contains(wfErr.Reason, "infrastructure failure") || !strings.Contains(wfErr.Reason, "warm-up") {
		t.Fatalf("expected warm infrastructure WorkflowFailedError, got %v", err)
	}
	if got := len(prov.Calls()); got != 0 {
		t.Fatalf("provider calls = %d, want 0 before warm-up passes", got)
	}
	if fv.preflightCalls != 1 || fv.warmCalls != 1 || fv.baselineCalls != 0 {
		t.Fatalf("verifier calls preflight=%d warm=%d baseline=%d", fv.preflightCalls, fv.warmCalls, fv.baselineCalls)
	}
	evs := readEvents(t, varRoot, st.ID)
	sawWarm := false
	for _, e := range evs {
		if e.Type == state.EventVerification && e.Outcome == "failed" && e.Detail["stage"] == "baseline-warm" {
			if v, ok := e.Detail["infrastructure_failure"].(bool); ok && v {
				sawWarm = true
			}
		}
	}
	if !sawWarm {
		t.Fatalf("missing baseline-warm infrastructure verification event")
	}
}

func TestInvalidVerificationConfigStopsBeforeProviderDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	cfg := provider.Config{
		Root: repo, VarRoot: varRoot,
		PrimaryProvider: provider.ProviderClaude, PrimaryModel: "sonnet",
		FallbackProvider: provider.ProviderOllama, FallbackModel: "deepseek-test",
		FallbackEnabled: true, ClaudeBin: "claude", OllamaBin: "ollama",
		Timeout: 3 * time.Second, MaxTurns: 10,
	}
	eng := &Engine{
		RepoRoot: repo,
		VarRoot:  varRoot,
		Target: config.Target{
			Verification: config.Verification{Verify: []string{"/usr/bin/true"}},
		},
		Config:              cfg,
		Prompter:            &fakePrompter{interactive: true},
		ProviderFor:         func(provider.Config, *state.State) (provider.TaskProvider, error) { return prov, nil },
		MockFallbackEnabled: false,
	}
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatalf("expected invalid verification configuration failure")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) || !strings.Contains(wfErr.Reason, "infrastructure failure") || !strings.Contains(wfErr.Reason, "verification.verify_all") {
		t.Fatalf("expected invalid configuration WorkflowFailedError, got %v", err)
	}
	if st == nil || st.Status != state.StatusFailed {
		t.Fatalf("status = %v", st)
	}
	if got := len(prov.Calls()); got != 0 {
		t.Fatalf("provider calls = %d, want 0 for invalid verification configuration", got)
	}
}

func TestSandboxVerifierPreflightCancellation(t *testing.T) {
	t.Parallel()
	sv, _ := newPreflightTestVerifier(t, validPreflightConfig())
	calls := 0
	sv.sb.Runner = preflightRunnerFunc(func(context.Context, workspace.Command) (workspace.Result, error) {
		calls++
		return workspace.Result{}, errors.New("sandbox runner must not start after cancellation")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sv.Preflight(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Preflight error = %v, want context.Canceled", err)
	}
	if calls != 0 {
		t.Fatalf("sandbox runner calls after cancellation = %d, want 0", calls)
	}
}

func TestSandboxVerifierWarmResolvesWorkflowPATH(t *testing.T) {
	t.Parallel()
	sv, _ := newPreflightTestVerifier(t, validPreflightConfig())
	sv.cfg.Warm = []string{"true"}
	want, err := sv.sb.ResolveExecutable("true")
	if err != nil {
		t.Fatalf("ResolveExecutable: %v", err)
	}
	var captured workspace.Command
	sv.sb.Runner = preflightRunnerFunc(func(_ context.Context, cmd workspace.Command) (workspace.Result, error) {
		captured = cmd
		return workspace.Result{ExitCode: 0}, nil
	})
	if err := sv.Warm(context.Background()); err != nil {
		t.Fatalf("Warm: %v", err)
	}
	if captured.Name != want {
		t.Fatalf("warm executable = %q, want resolved workflow PATH executable %q", captured.Name, want)
	}
	if captured.Dir != sv.sb.WorkspaceDir {
		t.Fatalf("warm dir = %q, want workspace %q", captured.Dir, sv.sb.WorkspaceDir)
	}
}

func TestPreflightWorkspacePathFailureStopsBeforeProviderDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	eng.VerifierFor = func(ws *workspace.Workspace) (Verifier, error) {
		verifier, err := NewSandboxVerifier(ws, time.Second, validPreflightConfig())
		if err != nil {
			return nil, err
		}
		sv := verifier.(*sandboxVerifier)
		sv.sb.WorkspaceDir = filepath.Join(t.TempDir(), "missing-workspace")
		return sv, nil
	}
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatalf("expected preflight workspace path failure")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) || !strings.Contains(wfErr.Reason, "infrastructure failure") || !strings.Contains(wfErr.Reason, "workspace path") {
		t.Fatalf("expected workspace path infrastructure failure, got %v", err)
	}
	if st == nil || st.Status != state.StatusFailed {
		t.Fatalf("status = %v", st)
	}
	if got := len(prov.Calls()); got != 0 {
		t.Fatalf("provider calls = %d, want 0 for preflight workspace path failure", got)
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventVerification, "failed") {
		t.Fatalf("missing preflight verification failure event")
	}
}

func TestInvalidWorkspacePathStopsBeforeProviderDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	if err := os.Remove(filepath.Join(repo, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	varRoot := filepath.Join(repo, "var")
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	fv := &fakeVerifier{}
	eng := newTestEngine(t, repo, varRoot, prov, fv, &fakePrompter{interactive: true}, false)
	_, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || !strings.Contains(err.Error(), ".gitignore") {
		t.Fatalf("expected unignored var workspace path error, got %v", err)
	}
	if got := len(prov.Calls()); got != 0 {
		t.Fatalf("provider calls = %d, want 0 for invalid workspace path", got)
	}
	if _, statErr := os.Stat(filepath.Join(varRoot, "workflows")); !os.IsNotExist(statErr) {
		t.Fatalf("invalid workspace path created workflow state: %v", statErr)
	}
}

func TestResumeVerifierCreationFailureIsInfrastructurePreflight(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	first := &fakeVerifier{}
	eng := newTestEngine(t, repo, varRoot, prov, first, &fakePrompter{interactive: false}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("initial run err = %v, want awaiting human", err)
	}
	beforeCalls := len(prov.Calls())
	resumed := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
	resumed.VerifierFor = func(*workspace.Workspace) (Verifier, error) {
		return nil, errors.New("verification configuration invalid")
	}
	st2, err := resumed.Resume(context.Background(), st.ID)
	if err == nil {
		t.Fatalf("expected resume verifier creation failure")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) || !strings.Contains(wfErr.Reason, "infrastructure failure") || !strings.Contains(wfErr.Reason, "verification configuration invalid") {
		t.Fatalf("expected infrastructure WorkflowFailedError, got %v", err)
	}
	if st2 == nil || st2.Status != state.StatusFailed {
		t.Fatalf("resumed status = %v", st2)
	}
	if got := len(prov.Calls()); got != beforeCalls {
		t.Fatalf("provider calls after verifier creation failure = %d, want %d", got, beforeCalls)
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventWorkflowFailed, "failed") || !hasEvent(evs, state.EventVerification, "failed") {
		t.Fatalf("missing infrastructure preflight events on resume")
	}
}

func TestResumeInfrastructurePreflightFailureStopsBeforeProviderDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	first := &fakeVerifier{}
	eng := newTestEngine(t, repo, varRoot, prov, first, &fakePrompter{interactive: false}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("initial run err = %v, want awaiting human", err)
	}
	beforeCalls := len(prov.Calls())
	failing := &fakeVerifier{preflightFn: func() error { return errors.New("verification toolchain missing") }}
	// Resuming an unresolved pending checkpoint must not dispatch a provider or
	// run the dispatch preflight.
	pendingOnly := newTestEngine(t, repo, varRoot, prov, failing, &fakePrompter{interactive: false}, false)
	if _, err := pendingOnly.Resume(context.Background(), st.ID); !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("resume without decision err = %v, want awaiting human", err)
	}
	if failing.preflightCalls != 0 {
		t.Fatalf("preflight calls before dispatch = %d, want 0", failing.preflightCalls)
	}
	if _, err := eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved)); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	resumed := newTestEngine(t, repo, varRoot, prov, failing, &fakePrompter{interactive: false}, false)
	st2, err := resumed.Resume(context.Background(), st.ID)
	if err == nil {
		t.Fatalf("expected resume infrastructure preflight failure")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) || !strings.Contains(wfErr.Reason, "infrastructure failure") {
		t.Fatalf("expected infrastructure WorkflowFailedError, got %v", err)
	}
	if st2 == nil || st2.Status != state.StatusFailed {
		t.Fatalf("resumed status = %v", st2)
	}
	if got := len(prov.Calls()); got != beforeCalls {
		t.Fatalf("provider calls after failed resume preflight = %d, want %d", got, beforeCalls)
	}
	if failing.preflightCalls != 1 || failing.warmCalls != 0 || failing.baselineCalls != 0 {
		t.Fatalf("verifier calls preflight=%d warm=%d baseline=%d", failing.preflightCalls, failing.warmCalls, failing.baselineCalls)
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventVerification, "failed") {
		t.Fatalf("missing verification failure event on resume preflight failure")
	}
}
