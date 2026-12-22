package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func TestProviderIgnoreRulesAreAPolicyViolation(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	std := standardHandler(standardPlan(2, 2))
	var wsDir string
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey != "impl" {
			return std(ctx, req)
		}
		wsDir = req.WorkspaceDir
		dir := filepath.Join(wsDir, "hide")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return provider.Response{}, err
		}
		for _, name := range []string{".gitignore", "payload"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("*\n"), 0o644); err != nil {
				return provider.Response{}, err
			}
		}
		return std(ctx, req)
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || st.Status != state.StatusFailed || !st.Task("impl").Unrecoverable {
		t.Fatalf("expected unrecoverable policy failure, err=%v status=%s", err, st.Status)
	}
	if !strings.Contains(err.Error(), "hide/.gitignore") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "hide", "payload")); !os.IsNotExist(err) {
		t.Fatalf("hidden file survived rollback: %v", err)
	}
}

func TestPrintableEscapesTerminalControls(t *testing.T) {
	t.Parallel()
	got := printable("a\x1b[8mhidden\r\u202e\n\tb")
	if strings.ContainsAny(got, "\x1b\r\u202e") || !strings.Contains(got, "\n\tb") {
		t.Fatalf("got %q", got)
	}
}

func TestReleaseVerificationHonorsInfrastructurePatterns(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	fv := &fakeVerifier{allFn: func() (workspace.Result, error) {
		return workspace.Result{ExitCode: 1, Stderr: "verification runner unavailable"}, nil
	}}
	eng := newTestEngine(t, repo, varRoot, prov, fv, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || !strings.Contains(err.Error(), "infrastructure failure") || fv.allCalls != 1 || !st.Task("release").Unrecoverable {
		t.Fatalf("err=%v calls=%d", err, fv.allCalls)
	}
}

func TestPlanDependingOnAbsentSeedTaskIsRejected(t *testing.T) {
	t.Parallel()
	st := state.NewState("wf", "r", "mock", state.OriginMock, time.Now())
	for _, spec := range SeedTaskSpecs(false) {
		st.Tasks = append(st.Tasks, state.TaskState{Spec: spec})
	}
	s := &session{st: st}
	if err := s.checkSeedDependencies([]state.TaskSpec{{Key: "a", DependsOn: []string{"impact"}}}); err == nil {
		t.Fatal("absent seed dependency accepted")
	}
	if err := s.checkSeedDependencies([]state.TaskSpec{{Key: "a", DependsOn: []string{"architecture"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestResumeRerunsInterruptedWarmUp(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	ctx, cancel := context.WithCancel(context.Background())
	interrupted := &fakeVerifier{baselineFn: func() (workspace.Result, error) {
		cancel()
		return workspace.Result{Canceled: true}, nil
	}}
	eng := newTestEngine(t, repo, varRoot, prov, interrupted, &fakePrompter{}, false)
	st, err := eng.Run(ctx, mockRunOptions(varRoot))
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("err = %v", err)
	}
	fv := &fakeVerifier{}
	eng = newTestEngine(t, repo, varRoot, prov, fv, &fakePrompter{}, false)
	if _, err := eng.Resume(context.Background(), st.ID); !errors.Is(err, ErrAwaitingHuman) || fv.warmCalls != 1 {
		t.Fatalf("err=%v warmCalls=%d", err, fv.warmCalls)
	}
}

func TestResumeNeverRepeatsCompletedWarmUp(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	first := &fakeVerifier{}
	eng := newTestEngine(t, repo, varRoot, prov, first, &fakePrompter{}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if !errors.Is(err, ErrAwaitingHuman) || st.WarmPending {
		t.Fatalf("err=%v warm pending=%v", err, st.WarmPending)
	}
	if err := os.Remove(filepath.Join(first.ws.CacheDir, "baseline.ok")); err != nil {
		t.Fatal(err)
	}
	fv := &fakeVerifier{}
	eng = newTestEngine(t, repo, varRoot, prov, fv, &fakePrompter{}, false)
	if _, err := eng.Resume(context.Background(), st.ID); !errors.Is(err, ErrAwaitingHuman) || fv.warmCalls != 0 || fv.baselineCalls != 1 {
		t.Fatalf("err=%v warm=%d baseline=%d", err, fv.warmCalls, fv.baselineCalls)
	}
}

func TestResumeAfterCrashRemovesProviderIgnoreRules(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	ws, err := workspace.Create(repo, t.TempDir(), "wf")
	if err != nil {
		t.Fatal(err)
	}
	before, err := ws.IgnoreRules()
	if err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, ws.Dir, "hide/.gitignore", "*\n")
	writeRepoFile(t, ws.Dir, "hide/payload", "x\n")
	st := state.NewState("wf", "r", "mock", state.OriginMock, time.Now())
	st.IgnoreBefore = before
	st.Tasks = []state.TaskState{{Spec: state.TaskSpec{Key: "impl", Mutating: true}, Status: state.TaskRunning}}
	store := state.NewStore(t.TempDir(), "wf")
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil || loaded.IgnoreBefore == nil {
		t.Fatalf("snapshot lost: %v %v", loaded, err)
	}
	events, err := state.OpenEvents(store.EventsPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	s := &session{e: &Engine{}, store: store, ws: ws, st: loaded, ev: events, now: time.Now}
	if err := s.recoverOnResume(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, "hide", "payload")); !os.IsNotExist(err) {
		t.Fatalf("hidden file survived recovery: %v", err)
	}
}

func TestAwaitingMessageEscapesAgentText(t *testing.T) {
	t.Parallel()
	msg := (&AwaitingHumanError{Summary: "a\x1b[2J", Questions: []string{"b\rc"}}).Error()
	failed := (&WorkflowFailedError{Reason: "c\x1b[8m"}).Error()
	if strings.ContainsAny(msg+failed, "\x1b\r") {
		t.Fatalf("got %q %q", msg, failed)
	}
}

func TestPlantedSettingsStopTheNextProviderLaunch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	fv := &fakeVerifier{}
	fv.allFn = func() (workspace.Result, error) {
		writeRepoFile(t, fv.ws.Dir, ".claude/settings.json", "{}\n")
		return workspace.Result{}, nil
	}
	eng := newTestEngine(t, repo, varRoot, prov, fv, &fakePrompter{interactive: true}, false)
	_, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || !strings.Contains(err.Error(), ".claude/settings.json") || len(prov.CallsFor("release")) != 0 {
		t.Fatalf("err=%v release calls=%d", err, len(prov.CallsFor("release")))
	}
}
