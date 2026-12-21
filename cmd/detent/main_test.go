package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
)

func seedPendingDesign(t *testing.T, root, id string) (*state.Store, *state.State) {
	t.Helper()
	varRoot := filepath.Join(root, "var")
	store := state.NewStore(varRoot, id)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := state.NewState(id, "request", "mock", state.OriginMock, now)
	st.Status = state.StatusAwaitingHuman
	st.Baseline = "baseline"
	st.PlanRevision = 1
	st.Tasks = append(st.Tasks, state.TaskState{
		Spec:             state.TaskSpec{Key: "architecture", Title: "Design", Skill: "architecture", Objective: "Design it", MaxAttempts: 2},
		Status:           state.TaskRunning,
		Attempts:         1,
		Revision:         1,
		LastArtifactHash: "subject-hash-1",
	})
	st.Pending = &state.Pending{
		Kind:          "approval",
		ApprovalKind:  state.ApprovalDesign,
		Task:          "architecture",
		SubjectHash:   "subject-hash-1",
		Revision:      1,
		Summary:       "Approve design",
		ApprovalToken: "token-123",
	}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(varRoot, "workspaces", id), 0o755); err != nil {
		t.Fatal(err)
	}
	return store, st
}

func TestEngineForHonorsTrustedConfigDir(t *testing.T) {
	for _, key := range []string{
		"DETENT_PRIMARY_PROVIDER", "DETENT_PRIMARY_MODEL",
		"DETENT_FALLBACK_PROVIDER", "DETENT_FALLBACK_MODEL",
		"DETENT_FALLBACK_ENABLED", "DETENT_CLAUDE_BIN", "DETENT_OLLAMA_BIN",
		"DETENT_TASK_TIMEOUT", "DETENT_MAX_TURNS",
	} {
		t.Setenv(key, "")
	}
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, ".env"), []byte("DETENT_PRIMARY_PROVIDER=claude\nDETENT_PRIMARY_MODEL=config-dir-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_CONFIG_DIR", configDir)
	detentRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_HOME", detentRoot)
	target := t.TempDir()
	targetConfig := `{"verification":{"verify":["/bin/true"],"verify_all":["/bin/true"]},"authorized_write_scopes":["README.md"]}`
	if err := os.WriteFile(filepath.Join(target, "detent.json"), []byte(targetConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(target)
	eng, err := engineFor(provider.Overrides{})
	if err != nil {
		t.Fatalf("engineFor: %v", err)
	}
	if eng.Config.PrimaryProvider != provider.ProviderClaude || eng.Config.PrimaryModel != "config-dir-model" {
		t.Fatalf("engine did not honor DETENT_CONFIG_DIR: %+v", eng.Config)
	}
}

func TestPreflightRejectsInvalidProviderOverride(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	if code := run([]string{"preflight", "--primary-provider", "bogus"}); code == 0 {
		t.Fatalf("preflight accepted invalid provider override")
	}
	if code := run([]string{"preflight", "--primary-provider", "claude", "--primary-model", "bad model"}); code == 0 {
		t.Fatalf("preflight accepted invalid model override")
	}
}

func TestDecisionDoesNotDependOnProviderConfig(t *testing.T) {
	t.Setenv("DETENT_PRIMARY_PROVIDER", "typo")
	t.Setenv("DETENT_FALLBACK_ENABLED", "not-a-bool")
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, ".env"), []byte("DETENT_PRIMARY_PROVIDER=typo\nDETENT_FALLBACK_ENABLED=not-a-bool\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DETENT_CONFIG_DIR", configDir)
	root := t.TempDir()
	t.Chdir(root)
	seedPendingDesign(t, root, "wf-invalid-config")
	base := []string{"approve", "wf-invalid-config", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123"}
	if code := run(base); code != 0 {
		t.Fatalf("approve with invalid provider config exit code = %d, want 0", code)
	}
}

func TestApproveAndRejectCommands(t *testing.T) {
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	store, _ := seedPendingDesign(t, root, "wf-approve")
	base := []string{"approve", "wf-approve", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123"}

	if code := run(base); code != 0 {
		t.Fatalf("approve exit code = %d, want 0", code)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Approvals) != 1 || loaded.Approvals[0].Decision != state.DecisionApproved || loaded.Approvals[0].Actor != state.ActorHuman {
		t.Fatalf("unexpected approvals: %+v", loaded.Approvals)
	}
	if loaded.Pending == nil || !loaded.Pending.DecisionRecorded {
		t.Fatalf("pending decision not recorded: %+v", loaded.Pending)
	}
	if code := run(base); code == 0 {
		t.Fatalf("duplicate approve command unexpectedly succeeded")
	}
	wrongToken := append([]string{}, base...)
	wrongToken[len(wrongToken)-1] = "wrong-token"
	if code := run(wrongToken); code == 0 {
		t.Fatalf("wrong-token approve command unexpectedly succeeded")
	}

	rejectStore, _ := seedPendingDesign(t, root, "wf-reject")
	if code := run([]string{"reject", "wf-reject", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123"}); code == 0 {
		t.Fatalf("reject without feedback unexpectedly succeeded")
	}
	if code := run([]string{"reject", "wf-reject", "--kind", "design", "--revision", "1", "--subject-hash", "subject-hash-1", "--token", "token-123", "--feedback", "needs detail"}); code != 0 {
		t.Fatalf("reject exit code = %d, want 0", code)
	}
	rejected, err := rejectStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(rejected.Approvals) != 1 || rejected.Approvals[0].Decision != state.DecisionRejected || rejected.Approvals[0].Feedback != "needs detail" {
		t.Fatalf("unexpected rejection approvals: %+v", rejected.Approvals)
	}
}
