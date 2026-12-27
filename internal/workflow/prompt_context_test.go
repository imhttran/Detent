package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/state"
)

func TestBuildPromptContextBoundsProvenanceAndRedaction(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-ctx")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := state.NewState("wf-ctx", "Use token ghp_"+strings.Repeat("a", 24)+" to build.", "mock", state.OriginMock, now)
	st.PlanRevision = 2
	for i := 0; i < 6; i++ {
		rev := 2
		if i == 0 {
			rev = 1 // stale: produced under the earlier plan revision
		}
		ref, err := state.StoreArtifact(store, "requirements", fmt.Sprintf("r%d.md", i), rev, 1, []byte(strings.Repeat("B", 13000)), now)
		if err != nil {
			t.Fatal(err)
		}
		st.AddArtifact(ref)
	}
	st.Approvals = append(st.Approvals,
		state.Approval{Kind: "plan", SubjectHash: "cafe01", Revision: 2, Decision: "approved", Actor: "human"},
		state.Approval{Kind: "design", SubjectHash: "old001", Revision: 1, Decision: "approved", Actor: "human"})
	st.Clarifications = append(st.Clarifications, state.Clarification{Task: "impl", Round: 1, Questions: []string{"Which store?"}, Answers: []string{"JSON file"}})
	task := state.TaskState{
		Spec:     state.TaskSpec{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement it", Mutating: true, WriteScope: []string{"src/"}, MaxAttempts: 2},
		Feedback: []string{"previous attempt failed tests"},
	}
	var rep PromptReport
	prompt, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: st, Task: &task, Report: &rep})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Current approvals", "kind=plan task= decision=approved revision=2 subject=cafe01",
		"from an earlier plan revision", "omitted over", "Redaction notice", "Which store?", "JSON file", "previous attempt failed tests",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	if strings.Contains(prompt, "subject=old001") || strings.Contains(prompt, "ghp_aaaa") {
		t.Fatal("prompt kept a stale approval or an unredacted secret")
	}
	if rep.Bytes != len(prompt) || rep.Truncated == 0 || rep.Omitted == 0 {
		t.Fatalf("unexpected report %+v (prompt %d bytes)", rep, len(prompt))
	}
}
