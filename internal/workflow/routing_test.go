package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func TestTaskAndSkillProviderOverridesRouteAndAttribute(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	eng.Config.Profiles = map[string]provider.RoleBinding{
		"fast":   {Provider: provider.ProviderClaude, Model: "haiku"},
		"deep":   {Provider: provider.ProviderOllama, Model: "deep-model"},
		"checks": {Provider: provider.ProviderClaude, Model: "check-model"},
	}
	eng.Config.SkillOverrides = map[string]provider.RouteOverride{
		"implementation": {Primary: "fast"},
		"testing":        {Primary: "fast"},
		"review":         {Primary: "deep"},
	}
	eng.Config.TaskOverrides = map[string]provider.RouteOverride{
		"impl":   {Primary: "deep"},
		"review": {Primary: "checks"},
	}
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	wantProfiles := map[string]string{
		"requirements": provider.ProfilePrimary,
		"architecture": provider.ProfilePrimary,
		"planning":     provider.ProfilePrimary,
		"impl":         "deep",
		"tests":        "fast",
		"docs":         provider.ProfilePrimary,
		"review":       "checks",
		"release":      provider.ProfilePrimary,
	}
	for task, want := range wantProfiles {
		calls := prov.CallsFor(task)
		if len(calls) != 1 {
			t.Fatalf("%s calls = %d, want 1", task, len(calls))
		}
		if calls[0].Profile != want {
			t.Fatalf("%s profile = %q, want %q", task, calls[0].Profile, want)
		}
	}
	if !prov.CallsFor("impl")[0].Mutating || prov.CallsFor("tests")[0].Mutating || prov.CallsFor("review")[0].Mutating {
		t.Fatalf("override routing changed task mutating permissions")
	}
	reviewTask := st.Task("review")
	if reviewTask == nil || reviewTask.ReviewIndependent == nil || !*reviewTask.ReviewIndependent {
		t.Fatalf("review independence = %+v, want true for distinct override profile", reviewTask)
	}
	if st.ProviderProfiles["fast"].Model != "haiku" || st.SkillOverrides["testing"].Primary != "fast" || st.TaskOverrides["impl"].Primary != "deep" {
		t.Fatalf("persisted routing = profiles %+v skills %+v tasks %+v", st.ProviderProfiles, st.SkillOverrides, st.TaskOverrides)
	}
	evs := readEvents(t, varRoot, st.ID)
	implStarted := findTaskStarted(t, evs, "impl", 1)
	if implStarted.Detail["profile"] != "deep" || implStarted.Detail["provider"] != "mock" || implStarted.Detail["model"] != "mock" {
		t.Fatalf("impl task_started attribution = %+v", implStarted.Detail)
	}
	reviewStarted := reviewEvent(t, evs, state.EventTaskStarted, "review", nil)
	if reviewStarted.Detail["profile"] != "checks" || reviewStarted.Detail["review_independent"] != true {
		t.Fatalf("review task_started attribution = %+v", reviewStarted.Detail)
	}
	start := findEvent(t, evs, state.EventWorkflowStarted, "started", "")
	if start.Detail["provider_profiles"] == nil || start.Detail["skill_overrides"] == nil || start.Detail["task_overrides"] == nil {
		t.Fatalf("workflow_started missing routing configuration: %+v", start.Detail)
	}
	m := state.ComputeMetrics(evs)
	if _, ok := m.AttemptPerformance[state.OriginMock]["profile"]["checks"]; !ok {
		t.Fatalf("metrics missing custom profile attribution: %+v", m.AttemptPerformance[state.OriginMock]["profile"])
	}
}

func TestReviewOverrideSameBindingIsNotIndependent(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	eng.Config.Profiles = map[string]provider.RoleBinding{
		"shared": {Provider: provider.ProviderClaude, Model: "shared-model"},
	}
	eng.Config.SkillOverrides = map[string]provider.RouteOverride{
		"implementation": {Primary: "shared"},
		"review":         {Primary: "shared"},
	}
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	if calls := prov.CallsFor("review"); len(calls) != 1 || calls[0].Profile != "shared" {
		t.Fatalf("review routing = %+v, want shared", calls)
	}
	reviewTask := st.Task("review")
	if reviewTask == nil || reviewTask.ReviewIndependent == nil || *reviewTask.ReviewIndependent {
		t.Fatalf("review sharing an implementation binding must not be independent: %+v", reviewTask)
	}
	started := reviewEvent(t, readEvents(t, varRoot, st.ID), state.EventTaskStarted, "review", nil)
	if started.Detail["profile"] != "shared" || started.Detail["review_independent"] != false {
		t.Fatalf("review task_started attribution = %+v", started.Detail)
	}
}

func TestOverrideFallbackUsesConfiguredProfileAndAttribution(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(1, 2)
	std := standardHandler(plan)
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "impl" && req.Profile == "fast" {
			return provider.Response{}, &provider.Error{Kind: provider.ErrTimeout, Message: "override primary timeout"}
		}
		return std(ctx, req)
	}}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, true)
	eng.Config.Profiles = map[string]provider.RoleBinding{
		"fast":   {Provider: provider.ProviderClaude, Model: "haiku"},
		"backup": {Provider: provider.ProviderOllama, Model: "backup-model"},
	}
	eng.Config.SkillOverrides = map[string]provider.RouteOverride{
		"implementation": {Primary: "fast", Fallback: "backup"},
	}
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	implCalls := prov.CallsFor("impl")
	if len(implCalls) != 2 {
		t.Fatalf("impl calls = %d, want 2 (primary + override fallback)", len(implCalls))
	}
	if implCalls[0].Profile != "fast" || implCalls[1].Profile != "backup" {
		t.Fatalf("impl profiles = %q, %q", implCalls[0].Profile, implCalls[1].Profile)
	}
	if !implCalls[0].Mutating || !implCalls[1].Mutating {
		t.Fatalf("fallback override changed mutating permissions: %+v", implCalls)
	}
	evs := readEvents(t, varRoot, st.ID)
	fallback := findEvent(t, evs, state.EventFallback, "scheduled", "impl")
	for key, want := range map[string]any{
		"from": "fast", "to": "backup",
		"from_provider": "mock", "from_model": "mock",
		"provider": "mock", "model": "mock",
		"to_provider": "mock", "to_model": "mock",
		"timing": "primary_exhausted",
	} {
		if fallback.Detail[key] != want {
			t.Fatalf("fallback detail[%s] = %v, want %v (detail %+v)", key, fallback.Detail[key], want, fallback.Detail)
		}
	}
	first := findTaskStarted(t, evs, "impl", 1)
	second := findTaskStarted(t, evs, "impl", 2)
	if first.Detail["profile"] != "fast" || second.Detail["profile"] != "backup" {
		t.Fatalf("attempt profiles = %+v / %+v", first.Detail, second.Detail)
	}
	implTask := st.Task("impl")
	if implTask == nil || !implTask.FallbackUsed || implTask.Attempts != 2 {
		t.Fatalf("impl task state = %+v", implTask)
	}
	if reviewCalls := prov.CallsFor("review"); len(reviewCalls) != 1 || reviewCalls[0].Profile != provider.ProfilePrimary {
		t.Fatalf("review calls = %+v, want single primary attempt", reviewCalls)
	}
}

func TestReviewTaskOverrideFallbackFailsClosed(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, true)
	eng.Config.Profiles = map[string]provider.RoleBinding{
		"backup": {Provider: provider.ProviderOllama, Model: "backup-model"},
	}
	eng.Config.TaskOverrides = map[string]provider.RouteOverride{
		"review": {Fallback: "backup"},
	}
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || !strings.Contains(err.Error(), "review tasks never fall back") {
		t.Fatalf("expected review fallback routing failure, got %v", err)
	}
	if st == nil || st.Status != state.StatusFailed {
		t.Fatalf("state = %+v, want failed", st)
	}
	if calls := prov.CallsFor("review"); len(calls) != 0 {
		t.Fatalf("review dispatched despite ineligible fallback override: %+v", calls)
	}
	evs := readEvents(t, varRoot, st.ID)
	if hasEvent(evs, state.EventFallback, "") {
		t.Fatalf("review fallback override must not schedule fallback")
	}
}

func TestProviderOverridesPersistAcrossResume(t *testing.T) {
	t.Parallel()
	t.Run("persisted routing is reused", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		prov := &scriptedProvider{fn: standardHandler(plan)}
		eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
		eng.Config.Profiles = map[string]provider.RoleBinding{
			"fast": {Provider: provider.ProviderClaude, Model: "haiku"},
		}
		eng.Config.SkillOverrides = map[string]provider.RouteOverride{
			"testing": {Primary: "fast"},
		}
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if !errors.Is(err, ErrAwaitingHuman) {
			t.Fatalf("expected initial approval checkpoint, got %v", err)
		}
		if st == nil || st.SkillOverrides["testing"].Primary != "fast" || st.ProviderProfiles["fast"].Model != "haiku" {
			t.Fatalf("routing not persisted at start: %+v", st)
		}
		eng2 := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		eng2.Config.Profiles = map[string]provider.RoleBinding{
			"other": {Provider: provider.ProviderOllama, Model: "other-model"},
		}
		eng2.Config.SkillOverrides = map[string]provider.RouteOverride{
			"testing": {Primary: "other"},
		}
		eng2.Config.TaskOverrides = map[string]provider.RouteOverride{
			"impl": {Primary: "other"},
		}
		resumed, err := eng2.Resume(context.Background(), st.ID)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if resumed.Status != state.StatusCompleted {
			t.Fatalf("status = %s, want completed", resumed.Status)
		}
		if resumed.SkillOverrides["testing"].Primary != "fast" || len(resumed.TaskOverrides) != 0 || len(resumed.ProviderProfiles) != 1 {
			t.Fatalf("resume changed persisted routing: %+v / %+v / %+v", resumed.ProviderProfiles, resumed.SkillOverrides, resumed.TaskOverrides)
		}
		if calls := prov.CallsFor("tests"); len(calls) != 1 || calls[0].Profile != "fast" {
			t.Fatalf("resumed tests routing = %+v, want fast", calls)
		}
		if calls := prov.CallsFor("impl"); len(calls) != 1 || calls[0].Profile != provider.ProfilePrimary {
			t.Fatalf("resumed impl routing = %+v, want primary (new config must not apply)", calls)
		}
	})

	t.Run("new configuration is not introduced on resume", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		prov := &scriptedProvider{fn: standardHandler(plan)}
		eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if !errors.Is(err, ErrAwaitingHuman) {
			t.Fatalf("expected initial approval checkpoint, got %v", err)
		}
		eng2 := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		eng2.Config.Profiles = map[string]provider.RoleBinding{
			"fast": {Provider: provider.ProviderClaude, Model: "haiku"},
		}
		eng2.Config.SkillOverrides = map[string]provider.RouteOverride{
			"testing": {Primary: "fast"},
		}
		resumed, err := eng2.Resume(context.Background(), st.ID)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if resumed.Status != state.StatusCompleted {
			t.Fatalf("status = %s, want completed", resumed.Status)
		}
		if len(resumed.ProviderProfiles) != 0 || len(resumed.SkillOverrides) != 0 || len(resumed.TaskOverrides) != 0 {
			t.Fatalf("resume introduced routing config: %+v / %+v / %+v", resumed.ProviderProfiles, resumed.SkillOverrides, resumed.TaskOverrides)
		}
		if calls := prov.CallsFor("tests"); len(calls) != 1 || calls[0].Profile != provider.ProfilePrimary {
			t.Fatalf("resumed tests routing = %+v, want primary", calls)
		}
	})

	t.Run("invalid persisted routing fails resume closed", func(t *testing.T) {
		t.Parallel()
		repo := setupRepo(t)
		varRoot := t.TempDir()
		plan := standardPlan(2, 2)
		prov := &scriptedProvider{fn: standardHandler(plan)}
		eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
		eng.Config.Profiles = map[string]provider.RoleBinding{
			"fast": {Provider: provider.ProviderClaude, Model: "haiku"},
		}
		eng.Config.SkillOverrides = map[string]provider.RouteOverride{
			"testing": {Primary: "fast"},
		}
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		if !errors.Is(err, ErrAwaitingHuman) {
			t.Fatalf("expected initial approval checkpoint, got %v", err)
		}
		store := state.NewStore(varRoot, st.ID)
		saved, err := store.Load()
		if err != nil {
			t.Fatalf("load state: %v", err)
		}
		saved.TaskOverrides = map[string]state.ProviderOverride{
			"impl": {Primary: "ghost"},
		}
		if err := store.Save(saved); err != nil {
			t.Fatalf("save invalid routing state: %v", err)
		}
		eng2 := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		before := len(prov.Calls())
		if _, err := eng2.Resume(context.Background(), st.ID); err == nil || !strings.Contains(err.Error(), "unknown profile") {
			t.Fatalf("expected invalid persisted routing rejection, got %v", err)
		}
		if len(prov.Calls()) != before {
			t.Fatalf("provider dispatched despite invalid persisted routing")
		}
	})
}

func TestRealProviderRunRequiresOverrideProfilePreflight(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	eng.Config.Profiles = map[string]provider.RoleBinding{
		"fast": {Provider: provider.ProviderClaude, Model: "haiku"},
	}
	eng.Config.SkillOverrides = map[string]provider.RouteOverride{
		"testing": {Primary: "fast"},
	}
	eng.Config.ClaudeBin = "/bin/echo"
	eng.Config.OllamaBin = "/bin/echo"
	eng.Runner = staticVersionRunner{stdout: "1.0.0\n"}
	ctx := context.Background()
	cfg := eng.config()
	digest := workspace.SandboxProfileDigest()
	primaryVersion, err := provider.ProviderVersion(ctx, eng.Runner, cfg, provider.ProfilePrimary)
	if err != nil {
		t.Fatalf("primary version: %v", err)
	}
	if err := provider.SavePreflight(varRoot, provider.Record{
		Profile: provider.ProfilePrimary,
		Key:     provider.PreflightKey(cfg, provider.ProfilePrimary, primaryVersion, digest),
		Passed:  true,
	}); err != nil {
		t.Fatal(err)
	}
	st, err := eng.Run(ctx, RunOptions{Request: "Build the requested feature.", Provider: provider.ProviderClaude})
	if err == nil || st != nil || !strings.Contains(err.Error(), "fast record") {
		t.Fatalf("Run with missing override-profile preflight = state %v err %v", st, err)
	}
	if len(prov.Calls()) != 0 {
		t.Fatalf("provider dispatched despite missing override-profile preflight")
	}
}
