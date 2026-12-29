package workflow

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func TestRecoveryBlockerDoesNotChangeState(t *testing.T) {
	t.Parallel()
	task := func(key string, status state.TaskStatus, attempts, maxAttempts int, unrecoverable bool) state.TaskState {
		return state.TaskState{
			Spec:          state.TaskSpec{Key: key, MaxAttempts: maxAttempts},
			Status:        status,
			Attempts:      attempts,
			Unrecoverable: unrecoverable,
			LastError:     "provider failure",
			Feedback:      []string{"prior"},
		}
	}
	tests := []struct {
		name    string
		st      *state.State
		wantErr string
	}{
		{
			name: "recoverable with attempts left",
			st: &state.State{ID: "wf-1", Status: state.StatusFailed,
				Tasks: []state.TaskState{task("impl", state.TaskFailed, 1, 2, false)}},
		},
		{
			name: "unrecoverable with attempts left",
			st: &state.State{ID: "wf-1", Status: state.StatusFailed,
				Tasks: []state.TaskState{task("impl", state.TaskFailed, 1, 2, true)}},
			wantErr: "non-recoverable",
		},
		{
			name: "attempts used up",
			st: &state.State{ID: "wf-1", Status: state.StatusFailed,
				Tasks: []state.TaskState{task("impl", state.TaskFailed, 2, 2, false)}},
			wantErr: "exhausted its attempt budget",
		},
		{
			name: "no failed task",
			st: &state.State{ID: "wf-1", Status: state.StatusFailed,
				Tasks: []state.TaskState{task("impl", state.TaskDone, 1, 2, false)}},
			wantErr: "without a recoverable task",
		},
		{
			name: "pending checkpoint",
			st: &state.State{ID: "wf-1", Status: state.StatusFailed, Pending: &state.Pending{Kind: "approval"},
				Tasks: []state.TaskState{task("impl", state.TaskFailed, 1, 2, false)}},
			wantErr: "pending checkpoint",
		},
		{
			name: "several failed tasks with one unrecoverable",
			st: &state.State{ID: "wf-1", Status: state.StatusFailed,
				Tasks: []state.TaskState{
					task("impl", state.TaskFailed, 1, 2, false),
					task("release", state.TaskFailed, 1, 2, true),
				}},
			wantErr: "non-recoverable",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := *tc.st
			before.Tasks = append([]state.TaskState(nil), tc.st.Tasks...)
			for i := range before.Tasks {
				before.Tasks[i].Feedback = append([]string(nil), tc.st.Tasks[i].Feedback...)
			}
			if tc.st.Pending != nil {
				pending := *tc.st.Pending
				before.Pending = &pending
			}
			err := RecoveryBlocker(tc.st)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("RecoveryBlocker() = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("RecoveryBlocker() = %v, want error containing %q", err, tc.wantErr)
			}
			if !reflect.DeepEqual(before, *tc.st) {
				t.Fatalf("RecoveryBlocker changed state:\nbefore: %+v\nafter:  %+v", before, *tc.st)
			}
		})
	}
}

func TestFailedWorkflowResumePrerequisiteFailureKeepsRecoveryEligible(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var releaseCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "release" && atomic.AddInt32(&releaseCalls, 1) == 1 {
			return provider.Response{}, &provider.Error{Kind: provider.ErrPolicy, Message: "provider permission denial during task: Grep /Users/example/var"}
		}
		return std(ctx, req)
	}}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || st.Status != state.StatusFailed {
		t.Fatalf("expected failed workflow, err=%v status=%s", err, st.Status)
	}
	resumed := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, prompter, false)
	resumed.VerifierFor = func(*workspace.Workspace) (Verifier, error) {
		return nil, errors.New("verification configuration invalid")
	}
	st2, err := resumed.Resume(context.Background(), st.ID)
	if err == nil {
		t.Fatalf("expected resume verifier creation failure")
	}
	if st2 == nil || st2.Status != state.StatusFailed {
		t.Fatalf("resumed status = %v, want failed", st2)
	}
	if rel := st2.Task("release"); rel == nil || rel.Status != state.TaskFailed || rel.Attempts != 1 {
		t.Fatalf("release after failed resume = %+v, want failed with 1 attempt", rel)
	}
	if blocker := RecoveryBlocker(st2); blocker != nil {
		t.Fatalf("failed workflow should remain recovery-eligible: %v", blocker)
	}
	loaded, err := state.NewStore(varRoot, st.ID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if rel := loaded.Task("release"); rel == nil || rel.Status != state.TaskFailed || rel.Attempts != 1 {
		t.Fatalf("persisted release after failed resume = %+v, want failed with 1 attempt", rel)
	}
}
