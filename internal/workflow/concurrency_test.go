package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
)

func planForScope(scope string) []state.TaskSpec {
	return []state.TaskSpec{
		{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement the feature", DependsOn: []string{}, Mutating: true, WriteScope: []string{scope}, MaxAttempts: 2, HighImpact: false},
		{Key: "tests", Title: "Add tests", Skill: "testing", Objective: "Add tests", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2, HighImpact: false},
		{Key: "docs", Title: "Update docs", Skill: "documentation", Objective: "Update docs", DependsOn: []string{"impl"}, Mutating: true, WriteScope: []string{scope}, MaxAttempts: 2, HighImpact: false},
		{Key: "review", Title: "Review", Skill: "review", Objective: "Review the change", DependsOn: []string{"docs", "tests"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2, HighImpact: false},
		{Key: "release", Title: "Release", Skill: "release", Objective: "Assess release readiness", DependsOn: []string{"review"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2, HighImpact: false},
	}
}

func scopedHandler(plan []state.TaskSpec, target, content string) func(context.Context, provider.Request) (provider.Response, error) {
	std := standardHandler(plan)
	return func(ctx context.Context, req provider.Request) (provider.Response, error) {
		switch req.Skill {
		case "implementation", "documentation":
			full := filepath.Join(req.WorkspaceDir, filepath.FromSlash(target))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return provider.Response{}, err
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				return provider.Response{}, err
			}
			return respWith(okResult("updated "+target), req.Profile), nil
		}
		return std(ctx, req)
	}
}

func readAppliedRecord(t *testing.T, varRoot, id string) AppliedRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state.NewStore(varRoot, id).Dir(), "applied.json"))
	if err != nil {
		t.Fatalf("read applied record: %v", err)
	}
	var rec AppliedRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decode applied record: %v", err)
	}
	return rec
}

func TestUnrelatedSourceDocumentationEditDuringWorkflow(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			writeRepoFile(t, repo, "docs/unrelated.md", "external docs\n")
		}
		return std(ctx, req)
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventPolicy, "source_diverged") {
		t.Fatalf("missing source_diverged event")
	}
	if _, err := eng.Apply(st.ID); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "documented change\n" {
		t.Fatalf("README after apply = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "docs", "unrelated.md")); string(data) != "external docs\n" {
		t.Fatalf("unrelated docs changed: %q", data)
	}
	rec := readAppliedRecord(t, varRoot, st.ID)
	if strings.Join(rec.UnrelatedSourceChanges, ",") != "docs/unrelated.md" {
		t.Fatalf("unrelated changes = %v", rec.UnrelatedSourceChanges)
	}
}

func TestSourceChangeInEarlierWorkflowPathConflictsLaterTask(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := []state.TaskSpec{
		{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement the feature", DependsOn: []string{}, Mutating: true, WriteScope: []string{"README.md"}, MaxAttempts: 2},
		{Key: "tests", Title: "Add tests", Skill: "testing", Objective: "Add tests", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "docs", Title: "Update docs", Skill: "documentation", Objective: "Update docs", DependsOn: []string{"impl"}, Mutating: true, WriteScope: []string{"docs/guide.md"}, MaxAttempts: 2},
		{Key: "review", Title: "Review", Skill: "review", Objective: "Review the change", DependsOn: []string{"docs", "tests"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
		{Key: "release", Title: "Release", Skill: "release", Objective: "Assess release readiness", DependsOn: []string{"review"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2},
	}
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		switch req.Skill {
		case "implementation":
			writeRepoFile(t, req.WorkspaceDir, "README.md", "implemented\n")
			return respWith(okResult("implemented"), req.Profile), nil
		case "documentation":
			writeRepoFile(t, repo, "README.md", "external change to earlier task path\n")
			writeRepoFile(t, req.WorkspaceDir, "docs/guide.md", "documented\n")
			return respWith(okResult("documented"), req.Profile), nil
		default:
			return std(ctx, req)
		}
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || !strings.Contains(err.Error(), "source repository changed") {
		t.Fatalf("Run error = %v, want source repository changed", err)
	}
	if st.Status != state.StatusFailed || st.Task("docs") == nil || !st.Task("docs").Unrecoverable {
		t.Fatalf("unexpected state: status=%s docs=%+v", st.Status, st.Task("docs"))
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "external change to earlier task path\n" {
		t.Fatalf("source readme changed: %q", data)
	}
}

func TestUnrelatedDocumentationEditInSharedScopeDirectory(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := planForScope("docs/")
	std := scopedHandler(plan, "docs/guide.md", "documented guide\n")
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			writeRepoFile(t, repo, "docs/unrelated.md", "external docs\n")
		}
		return std(ctx, req)
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	if _, err := eng.Apply(st.ID); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "docs", "guide.md")); string(data) != "documented guide\n" {
		t.Fatalf("docs/guide.md = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "docs", "unrelated.md")); string(data) != "external docs\n" {
		t.Fatalf("docs/unrelated.md = %q", data)
	}
}

func TestConflictingSourceChangeDuringWorkflowFailsClosed(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			writeRepoFile(t, repo, "README.md", "external conflict\n")
		}
		return std(ctx, req)
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || !strings.Contains(err.Error(), "source repository changed") {
		t.Fatalf("Run error = %v, want source repository changed", err)
	}
	if st.Status != state.StatusFailed || st.Task("impl") == nil || !st.Task("impl").Unrecoverable {
		t.Fatalf("unexpected state: status=%s impl=%+v", st.Status, st.Task("impl"))
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "external conflict\n" {
		t.Fatalf("source conflict overwritten: %q", data)
	}
	evs := readEvents(t, varRoot, st.ID)
	var found bool
	for _, e := range evs {
		if e.Type == state.EventPolicy && e.Outcome == "violation" {
			if paths, ok := e.Detail["conflicting_paths"].([]any); ok && len(paths) == 1 && paths[0] == "README.md" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("missing conflicting_paths in policy violation event: %+v", evs)
	}
}

func TestProtectedSourceChangeDuringWorkflowFailsClosed(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" {
			writeRepoFile(t, repo, "Makefile", "verify:\n\t@false\n")
		}
		return std(ctx, req)
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || !strings.Contains(err.Error(), "source repository changed") {
		t.Fatalf("Run error = %v, want source repository changed", err)
	}
	if st.Status != state.StatusFailed {
		t.Fatalf("status = %s, want failed", st.Status)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "Makefile")); string(data) != "verify:\n\t@false\n" {
		t.Fatalf("protected source change overwritten: %q", data)
	}
}

func TestApplyAllowsUnrelatedSourceChange(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	writeRepoFile(t, repo, "docs/guide.md", "unrelated guide\n")
	if _, err := eng.Apply(st.ID); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "documented change\n" {
		t.Fatalf("README after apply = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "docs", "guide.md")); string(data) != "unrelated guide\n" {
		t.Fatalf("unrelated guide changed: %q", data)
	}
}

func TestApplyRejectsConflictingSourceChange(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	writeRepoFile(t, repo, "README.md", "external conflict\n")
	if _, err := eng.Apply(st.ID); err == nil || !strings.Contains(err.Error(), "conflicting changes") {
		t.Fatalf("Apply error = %v, want conflicting changes", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "external conflict\n" {
		t.Fatalf("conflicting source changed: %q", data)
	}
	if _, err := os.Stat(filepath.Join(state.NewStore(varRoot, st.ID).Dir(), "applied.json")); !os.IsNotExist(err) {
		t.Fatalf("applied record written after conflict: %v", err)
	}
}

func TestApplyRejectsProtectedSourceChange(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	writeRepoFile(t, repo, "Makefile", "verify:\n\t@false\n")
	if _, err := eng.Apply(st.ID); err == nil || !strings.Contains(err.Error(), "conflicting changes") {
		t.Fatalf("Apply error = %v, want conflicting changes", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "base readme\n" {
		t.Fatalf("README changed on rejected apply: %q", data)
	}
}

func TestConflictingAppliesAllowOnlyOneWorkflow(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := planForScope("README.md")
	engA := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: scopedHandler(plan, "README.md", "from workflow a\n")}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	stA, err := engA.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run A: %v", err)
	}
	engB := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: scopedHandler(plan, "README.md", "from workflow b\n")}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	stB, err := engB.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run B: %v", err)
	}
	if _, err := engA.Apply(stA.ID); err != nil {
		t.Fatalf("Apply A: %v", err)
	}
	if _, err := engB.Apply(stB.ID); err == nil || !strings.Contains(err.Error(), "conflicting changes") {
		t.Fatalf("Apply B error = %v, want conflicting changes", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "from workflow a\n" {
		t.Fatalf("README = %q", data)
	}
}

func TestUnrelatedWorkflowsAndConcurrentApplies(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	planA := planForScope("README.md")
	planB := planForScope("docs/guide.md")
	engA := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: scopedHandler(planA, "README.md", "from workflow a\n")}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	engB := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: scopedHandler(planB, "docs/guide.md", "from workflow b\n")}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	type runOutcome struct {
		st  *state.State
		err error
	}
	start := make(chan struct{})
	results := make(chan runOutcome, 2)
	var wg sync.WaitGroup
	for _, eng := range []*Engine{engA, engB} {
		eng := eng
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
			results <- runOutcome{st: st, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var sts []*state.State
	for out := range results {
		if out.err != nil {
			t.Fatalf("concurrent Run: %v", out.err)
		}
		if out.st.Status != state.StatusCompleted {
			t.Fatalf("concurrent Run status = %s", out.st.Status)
		}
		sts = append(sts, out.st)
	}
	if len(sts) != 2 {
		t.Fatalf("workflow results = %d", len(sts))
	}
	// Apply both disjoint workflows concurrently.
	applyStart := make(chan struct{})
	applyErrs := make(chan error, 2)
	var applyWG sync.WaitGroup
	for i, eng := range []*Engine{engA, engB} {
		eng := eng
		id := sts[i].ID
		applyWG.Add(1)
		go func() {
			defer applyWG.Done()
			<-applyStart
			_, err := eng.Apply(id)
			applyErrs <- err
		}()
	}
	close(applyStart)
	applyWG.Wait()
	close(applyErrs)
	for err := range applyErrs {
		if err != nil {
			t.Fatalf("concurrent Apply: %v", err)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "from workflow a\n" {
		t.Fatalf("README = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "docs", "guide.md")); string(data) != "from workflow b\n" {
		t.Fatalf("docs/guide.md = %q", data)
	}
}

func TestConcurrentConflictingAppliesAllowExactlyOne(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := planForScope("README.md")
	engA := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: scopedHandler(plan, "README.md", "from workflow a\n")}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	stA, err := engA.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run A: %v", err)
	}
	engB := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: scopedHandler(plan, "README.md", "from workflow b\n")}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	stB, err := engB.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run B: %v", err)
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, job := range []struct {
		eng *Engine
		id  string
	}{{engA, stA.ID}, {engB, stB.ID}} {
		job := job
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := job.eng.Apply(job.id)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	successes, failures := 0, 0
	for err := range errs {
		if err == nil {
			successes++
		} else {
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("successes=%d failures=%d, want exactly one of each", successes, failures)
	}
	data, _ := os.ReadFile(filepath.Join(repo, "README.md"))
	if string(data) != "from workflow a\n" && string(data) != "from workflow b\n" {
		t.Fatalf("README = %q, want exactly one applied diff", data)
	}
}

func TestApplyAndResumeFailClosedOnMissingOrInvalidBaseline(t *testing.T) {
	t.Parallel()
	t.Run("missing baseline record", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if err := os.Remove(filepath.Join(state.NewStore(varRoot, st.ID).Dir(), "baseline.json")); err != nil {
			t.Fatal(err)
		}
		writeRepoFile(t, repo, "docs/unrelated.md", "external\n")
		if _, err := eng.Apply(st.ID); err == nil || !strings.Contains(err.Error(), "baseline record") {
			t.Fatalf("Apply error = %v, want missing baseline record", err)
		}
		if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "base readme\n" {
			t.Fatalf("README changed: %q", data)
		}
	})
	t.Run("corrupt baseline record", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if err := os.WriteFile(filepath.Join(state.NewStore(varRoot, st.ID).Dir(), "baseline.json"), []byte("not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.Apply(st.ID); err == nil || !strings.Contains(err.Error(), "baseline") {
			t.Fatalf("Apply error = %v, want baseline decode error", err)
		}
	})
	t.Run("baseline owner mismatch", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		path := filepath.Join(state.NewStore(varRoot, st.ID).Dir(), "baseline.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		raw["workflow_id"] = "other-workflow"
		data, _ = json.Marshal(raw)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.Apply(st.ID); err == nil || !strings.Contains(err.Error(), "owner") {
			t.Fatalf("Apply error = %v, want owner mismatch", err)
		}
	})
	t.Run("resume missing baseline record", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		var awe *AwaitingHumanError
		if !errors.As(err, &awe) {
			t.Fatalf("Run error = %v, want awaiting human", err)
		}
		if err := os.Remove(filepath.Join(state.NewStore(varRoot, st.ID).Dir(), "baseline.json")); err != nil {
			t.Fatal(err)
		}
		eng2 := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		if _, err := eng2.Resume(context.Background(), st.ID); err == nil || !strings.Contains(err.Error(), "baseline record") {
			t.Fatalf("Resume error = %v, want missing baseline record", err)
		}
	})
	t.Run("legacy state keeps strict fingerprint", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		eng := newTestEngine(t, repo, varRoot, &scriptedProvider{fn: standardHandler(plan)}, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		store := state.NewStore(varRoot, st.ID)
		loaded, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		loaded.Version = 1
		if err := store.Save(loaded); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(store.Dir(), "baseline.json")); err != nil {
			t.Fatal(err)
		}
		writeRepoFile(t, repo, "docs/unrelated.md", "external\n")
		if _, err := eng.Apply(st.ID); err == nil || !strings.Contains(err.Error(), "source repository changed since workflow start") {
			t.Fatalf("legacy Apply error = %v, want strict source change refusal", err)
		}
	})
}
