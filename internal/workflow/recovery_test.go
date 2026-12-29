package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/state"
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
