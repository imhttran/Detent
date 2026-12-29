package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/state"
)

func ownershipState(t *testing.T, now time.Time) *state.State {
	t.Helper()
	st := state.NewState("wf-owner", "Update shortener behavior and documentation.", "mock", state.OriginMock, now)
	st.Tasks = []state.TaskState{
		{Spec: state.TaskSpec{Key: "requirements", Skill: "requirements"}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "architecture", Skill: "architecture"}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "planning", Skill: "planning"}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "impl", Title: "Implement validation", Skill: "implementation", Objective: "Change shortener source", DependsOn: []string{"planning"}, Mutating: true, WriteScope: []string{"shortener/shortener.go"}, MaxAttempts: 2}, Status: state.TaskRunning, Revision: 1},
		{Spec: state.TaskSpec{Key: "doc-store-validation", Title: "Document validation", Skill: "documentation", Objective: "Update shortener README", DependsOn: []string{"impl"}, Mutating: true, WriteScope: []string{"shortener/README.md"}, MaxAttempts: 2}, Status: state.TaskPending, Revision: 1},
		{Spec: state.TaskSpec{Key: "tests", Title: "Test validation", Skill: "testing", Objective: "Test validation", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2}, Status: state.TaskPending, Revision: 1},
	}
	return st
}

func TestBuildPromptListsOtherPlannedTaskOwnership(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-owner")
	now := time.Date(2026, 12, 29, 18, 47, 48, 0, time.UTC)
	st := ownershipState(t, now)
	ref, err := state.StoreArtifact(store, "architecture", "design.md", 1, 1, []byte("Impacted files: shortener/shortener.go and shortener/README.md."), now)
	if err != nil {
		t.Fatal(err)
	}
	st.AddArtifact(ref)
	task := *st.Task("impl")
	prompt, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: st, Task: &task})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Other planned tasks",
		"`doc-store-validation`",
		"skill `documentation`",
		"status `pending`",
		"\"shortener/README.md\"",
		"`tests`",
		"skill `testing`",
		"read-only (no write scope)",
		"Work owned by another task must be left to that task",
		"the original request, requirements, or design describes it",
		"this write scope wins over ancestor artifacts",
		"report a needed out-of-scope change in `findings`",
		"does not grant or widen your write scope",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	_, rest, ok := strings.Cut(prompt, "## Write scope")
	if !ok {
		t.Fatal("prompt missing write scope section")
	}
	writeScope, _, _ := strings.Cut(rest, "## Other planned tasks")
	if strings.Contains(writeScope, "shortener/README.md") {
		t.Fatalf("write scope block included another task path:\n%s", writeScope)
	}
	if strings.Contains(writeScope, "`impl`") {
		t.Fatalf("ownership list should name other tasks, not the current task:\n%s", writeScope)
	}
}

func TestBuildPromptOwnershipSurvivesArtifactBudget(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-owner-budget")
	now := time.Date(2026, 12, 29, 18, 47, 48, 0, time.UTC)
	st := ownershipState(t, now)
	for i := 0; i < 6; i++ {
		ref, err := state.StoreArtifact(store, "requirements", fmt.Sprintf("r%d.md", i), 1, 1, []byte(strings.Repeat("B", 13000)), now)
		if err != nil {
			t.Fatal(err)
		}
		st.AddArtifact(ref)
	}
	var rep PromptReport
	task := *st.Task("impl")
	prompt, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: st, Task: &task, Report: &rep})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Other planned tasks", "`doc-store-validation`", "\"shortener/README.md\"", "omitted over"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	if rep.Omitted == 0 {
		t.Fatalf("expected artifact budget omissions, report %+v", rep)
	}
}

func TestBuildPromptOwnershipUsesCurrentPlanRevision(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-owner-replan")
	now := time.Date(2026, 12, 29, 18, 47, 48, 0, time.UTC)
	st := ownershipState(t, now)
	st.PlanRevision = 2
	st.Tasks = append([]state.TaskState{
		{Spec: state.TaskSpec{Key: "requirements", Skill: "requirements"}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "old-docs", Title: "Old documentation", Skill: "documentation", Mutating: true, WriteScope: []string{"old/README.md"}, MaxAttempts: 2}, Status: state.TaskDone, Revision: 1},
	}, func() []state.TaskState {
		cur := ownershipState(t, now).Tasks[3:]
		for i := range cur {
			cur[i].Revision = 2
		}
		return cur
	}()...)
	task := *st.Task("impl")
	prompt, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: st, Task: &task})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "`doc-store-validation`") || !strings.Contains(prompt, "\"shortener/README.md\"") {
		t.Fatal("current-revision documentation task missing from prompt")
	}
	if strings.Contains(prompt, "old-docs") || strings.Contains(prompt, "old/README.md") {
		t.Fatalf("stale-revision task listed in prompt")
	}
}

func TestBuildPromptOwnershipIsSizeBounded(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-owner-size")
	now := time.Date(2026, 12, 29, 18, 47, 48, 0, time.UTC)
	st := ownershipState(t, now)
	scope := strings.Repeat("deep/", 20) + "README.md"
	for i := 0; i < 300; i++ {
		st.Tasks = append(st.Tasks, state.TaskState{
			Spec:     state.TaskSpec{Key: fmt.Sprintf("task-%03d", i), Title: "Document", Skill: "documentation", Mutating: true, WriteScope: []string{scope}, MaxAttempts: 2},
			Status:   state.TaskPending,
			Revision: 1,
		})
	}
	var rep PromptReport
	task := *st.Task("impl")
	prompt, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: st, Task: &task, Report: &rep})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "[... truncated ") || rep.Truncated == 0 {
		t.Fatalf("expected size-bounded ownership section, report %+v", rep)
	}
	_, rest, _ := strings.Cut(prompt, "## Other planned tasks")
	section, _, _ := strings.Cut(rest, "## Workspace boundary")
	if len(section) > maxListBytes+2000 {
		t.Fatalf("ownership section too large: %d bytes", len(section))
	}
}

func TestBuildPromptSeedTasksUnchangedByPlanOwnership(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-owner-seed")
	now := time.Date(2026, 12, 29, 18, 47, 48, 0, time.UTC)
	base := state.NewState("wf-owner", "Update shortener behavior and documentation.", "mock", state.OriginMock, now)
	base.Tasks = []state.TaskState{
		{Spec: state.TaskSpec{Key: "requirements", Skill: "requirements"}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "architecture", Skill: "architecture"}, Status: state.TaskDone, Revision: 1},
		{Spec: state.TaskSpec{Key: "planning", Skill: "planning"}, Status: state.TaskDone, Revision: 1},
	}
	withPlan := ownershipState(t, now)
	for _, tc := range []struct{ key, skill string }{
		{"requirements", "requirements"},
		{"impact", "architecture"},
		{"architecture", "architecture"},
		{"planning", "planning"},
	} {
		task := state.TaskState{Spec: state.TaskSpec{Key: tc.key, Title: tc.key, Skill: tc.skill, Objective: "Do " + tc.key, MaxAttempts: 2}}
		before, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: base, Task: &task})
		if err != nil {
			t.Fatal(err)
		}
		after, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: withPlan, Task: &task})
		if err != nil {
			t.Fatal(err)
		}
		if before != after {
			t.Fatalf("%s prompt changed when planned tasks were present", tc.key)
		}
		for _, unwanted := range []string{"## Other planned tasks", "Work owned by another task", "this write scope wins over ancestor artifacts"} {
			if strings.Contains(after, unwanted) {
				t.Fatalf("%s prompt contains ownership instruction %q", tc.key, unwanted)
			}
		}
	}
}
