package workflow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

type AppliedRecord struct {
	WorkflowID        string    `json:"workflow_id"`
	DiffHash          string    `json:"diff_hash"`
	PlanRevision      int       `json:"plan_revision"`
	SourceFingerprint string    `json:"source_fingerprint"`
	ApprovalAt        time.Time `json:"approval_at"`
	AppliedAt         time.Time `json:"applied_at"`
}

// Apply applies the approved workspace diff to the source repository without
// committing. It refuses when release approval is missing/stale, the workspace
// is dirty, or the source repository changed since the workflow started.
func (e *Engine) Apply(id string) (*state.State, error) {
	store := state.NewStore(e.VarRoot, id)
	unlock, err := lockExisting(store)
	if err != nil {
		return nil, err
	}
	defer unlock()
	st, err := store.Load()
	if err != nil {
		return nil, err
	}
	if st.Status != state.StatusCompleted {
		return st, fmt.Errorf("apply: workflow %s is %s, not completed", id, st.Status)
	}
	ws, err := workspace.Open(e.RepoRoot, e.VarRoot, id, st.Baseline)
	if err != nil {
		return st, err
	}
	dirty, err := ws.Dirty()
	if err != nil {
		return st, err
	}
	if dirty {
		return st, fmt.Errorf("apply: workspace has unapproved changes; refusing to apply")
	}
	diff, err := ws.CumulativeDiff()
	if err != nil {
		return st, err
	}
	diffHash := workspace.DiffHash(diff)
	approval := st.FindApproval(state.ApprovalRelease, "", diffHash, st.PlanRevision)
	if approval == nil || approval.Decision != state.DecisionApproved {
		latest := st.LatestApproval(state.ApprovalRelease, "")
		if latest == nil {
			return st, fmt.Errorf("apply: no release approval recorded for workflow %s", id)
		}
		return st, fmt.Errorf("apply: release approval is stale or rejected for current diff/revision (current hash %s, revision %d)", diffHash, st.PlanRevision)
	}
	if err := workspace.Apply(ws, st.SourceFingerprint); err != nil {
		return st, err
	}
	rec := AppliedRecord{
		WorkflowID:        id,
		DiffHash:          diffHash,
		PlanRevision:      st.PlanRevision,
		SourceFingerprint: st.SourceFingerprint,
		ApprovalAt:        approval.At,
		AppliedAt:         e.now(),
	}
	data, _ := json.MarshalIndent(rec, "", "  ")
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(store.Dir(), "applied.json"), data, 0o600); err != nil {
		return st, fmt.Errorf("apply: write applied record: %w", err)
	}
	return st, nil
}
