package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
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

func TestBuildPromptTruncationNotices(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	for i := 0; i < 200; i++ {
		name := fmt.Sprintf("file-%03d-%s.txt", i, strings.Repeat("x", 40))
		if err := os.WriteFile(filepath.Join(repo, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := workspace.Create(repo, t.TempDir(), "wf-notices")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Dir, "big.txt"), []byte(strings.Repeat("diff line\n", 13000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Checkpoint("big"); err != nil {
		t.Fatal(err)
	}
	store := state.NewStore(t.TempDir(), "wf-notices")
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	task := state.TaskState{Spec: state.TaskSpec{Key: "review", Title: "Review", Skill: "review", Objective: "OBJECTIVE-" + strings.Repeat("o", 50000)}}
	build := func(sizes ...int) (string, PromptReport) {
		st := state.NewState("wf-notices", "request", "mock", state.OriginMock, now)
		st.PlanRevision = 1
		for i, n := range sizes {
			ref, err := state.StoreArtifact(store, "requirements", fmt.Sprintf("a%d-%d.md", i, n), 1, 1, []byte(strings.Repeat("A", n)+"END"), now)
			if err != nil {
				t.Fatal(err)
			}
			st.AddArtifact(ref)
		}
		var rep PromptReport
		prompt, err := BuildPrompt(PromptOptions{Root: repo, Workspace: ws, Store: store, State: st, Task: &task, Report: &rep})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Bytes != len(prompt) || !strings.Contains(prompt, task.Spec.Objective) {
			t.Fatalf("bytes=%d len=%d or objective cut", rep.Bytes, len(prompt))
		}
		return prompt, rep
	}

	// An artifact over its share is kept whole while the total budget has room.
	prompt, rep := build(17000, 1000)
	if !strings.Contains(prompt, strings.Repeat("A", 17000)+"END") || rep.Truncated != 2 || rep.Omitted != 0 {
		t.Fatalf("spare budget unused: %+v", rep)
	}

	// Over budget: artifact notices must not send the agent looking for the rest.
	prompt, rep = build(13000, 13000, 13000, 13000, 13000, 13000)
	artifacts := prompt[strings.Index(prompt, "## Ancestor artifacts"):strings.Index(prompt, "## Workspace context")]
	if strings.Contains(artifacts, "inspect the workspace") || strings.Contains(artifacts, "or state") ||
		strings.Count(artifacts, unavailableHint) != 6 || rep.Truncated != 6 || rep.Omitted != 2 {
		t.Fatalf("artifact notices (%+v):\n%s", rep, artifacts)
	}
	// The tracked-file and diff notices still point to the workspace.
	if n := strings.Count(prompt, inWorkspaceHint); n != 2 {
		t.Fatalf("workspace notices = %d, want 2", n)
	}
}
