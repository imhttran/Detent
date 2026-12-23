package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/state"
)

func TestRunPersistsWorkflowName(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(1, 1))}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
	opts := mockRunOptions(varRoot)
	opts.Name = "  Release train 🚀  "
	st, err := eng.Run(context.Background(), opts)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("Run error = %v, want ErrAwaitingHuman", err)
	}
	const wantName = "Release train 🚀"
	if st.Name != wantName {
		t.Fatalf("state name = %q, want %q", st.Name, wantName)
	}
	stored, err := state.NewStore(varRoot, st.ID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if stored.ID != st.ID || stored.Name != wantName {
		t.Fatalf("stored state = id %q name %q", stored.ID, stored.Name)
	}
	if _, err := os.Stat(filepath.Join(varRoot, "workspaces", st.ID)); err != nil {
		t.Fatalf("workspace not stored under immutable id %s: %v", st.ID, err)
	}
	evs := readEvents(t, varRoot, st.ID)
	var started bool
	for _, e := range evs {
		if e.Type == state.EventWorkflowStarted && e.Outcome == "started" {
			started = true
			if got, _ := e.Detail["name"].(string); got != wantName {
				t.Fatalf("workflow_started detail name = %v, want %q", e.Detail["name"], wantName)
			}
		}
	}
	if !started {
		t.Fatalf("missing workflow_started event")
	}
	if id, err := state.ResolveWorkflowRef(varRoot, wantName); err != nil || id != st.ID {
		t.Fatalf("resolve name = %q, %v; want %q", id, err, st.ID)
	}
	infos, err := state.ListWorkflows(varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].ID != st.ID || infos[0].Name != wantName {
		t.Fatalf("workflow list = %+v", infos)
	}
	m := state.ComputeMetrics(evs)
	if len(m.WorkflowDetails) != 1 || m.WorkflowDetails[0].Name != wantName {
		t.Fatalf("metrics workflow details = %+v", m.WorkflowDetails)
	}
}

func TestRunAllowsDuplicateWorkflowNames(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(1, 1))}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
	firstOpts := mockRunOptions(varRoot)
	firstOpts.Name = "Shared name"
	first, err := eng.Run(context.Background(), firstOpts)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("first Run error = %v, want ErrAwaitingHuman", err)
	}
	secondOpts := mockRunOptions(varRoot)
	secondOpts.Name = "Shared name"
	second, err := eng.Run(context.Background(), secondOpts)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("second Run error = %v, want ErrAwaitingHuman", err)
	}
	if first.ID == second.ID {
		t.Fatalf("duplicate names produced the same workflow id %q", first.ID)
	}
	if first.Name != "Shared name" || second.Name != "Shared name" {
		t.Fatalf("names = %q, %q", first.Name, second.Name)
	}
	if _, err := state.ResolveWorkflowRef(varRoot, "Shared name"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("duplicate name lookup error = %v, want ambiguity error", err)
	}
	infos, err := state.ListWorkflows(varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || infos[0].Name != "Shared name" || infos[1].Name != "Shared name" {
		t.Fatalf("workflow list = %+v", infos)
	}
}

func TestRunRejectsInvalidWorkflowNameBeforePersistingState(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(1, 1))}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
	invalid := []string{
		"   ",
		"line\nbreak",
		"bidi\u202eoverride",
		strings.Repeat("x", state.MaxWorkflowNameRunes+1),
		string([]byte{0xff}),
	}
	for _, name := range invalid {
		opts := mockRunOptions(varRoot)
		opts.Name = name
		if _, err := eng.Run(context.Background(), opts); err == nil {
			t.Fatalf("Run accepted invalid workflow name %q", name)
		} else if !strings.Contains(err.Error(), "workflow name") {
			t.Fatalf("Run error for %q = %v, want workflow name validation error", name, err)
		}
	}
	ids, err := state.ListWorkflowIDs(varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("invalid names created workflows: %v", ids)
	}
	if entries, err := os.ReadDir(filepath.Join(varRoot, "workspaces")); err == nil && len(entries) != 0 {
		t.Fatalf("invalid names created workspaces: %v", entries)
	}
}
