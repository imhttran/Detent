package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func baselineRecordPath(store *state.Store) string {
	return filepath.Join(store.Dir(), "baseline.json")
}

func (e *Engine) saveBaseline(store *state.Store, st *state.State, snapshot workspace.Snapshot) error {
	rec := workspace.NewSourceBaseline(st.ID, st.Baseline, snapshot, e.now())
	if err := workspace.WriteSourceBaseline(baselineRecordPath(store), rec); err != nil {
		return fmt.Errorf("workflow %s: save baseline: %w", st.ID, err)
	}
	return nil
}

// loadBaseline returns the workflow's owned baseline snapshot. State version 1
// records predate baseline snapshots and use legacy strict fingerprint checks;
// missing or invalid records for current-state workflows fail closed.
func (e *Engine) loadBaseline(store *state.Store, st *state.State) (*workspace.SourceBaseline, error) {
	path := baselineRecordPath(store)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			if st.Version >= state.StateVersion {
				return nil, fmt.Errorf("workflow %s: baseline record %s is missing; refusing to continue", st.ID, path)
			}
			return nil, nil
		}
		return nil, fmt.Errorf("workflow %s: inspect baseline record: %w", st.ID, err)
	}
	rec, err := workspace.ReadSourceBaseline(path)
	if err != nil {
		return nil, fmt.Errorf("workflow %s: %w", st.ID, err)
	}
	if err := rec.Validate(st.ID, st.SourceFingerprint, st.Baseline); err != nil {
		return nil, fmt.Errorf("workflow %s: %w", st.ID, err)
	}
	return rec, nil
}

// checkSourceState compares the current source tree with the workflow's
// baseline. changed contains every source path that differs; conflicts contains
// changed paths owned by this workflow or protected by policy. strict is true
// for legacy state without a manifest when the global fingerprint moved.
func (s *session) checkSourceState() (changed, conflicts []string, strict bool, err error) {
	if s.baseline == nil {
		if s.st.SourceFingerprint == "" {
			return nil, nil, false, fmt.Errorf("workflow %s: missing source baseline identity; failing closed", s.st.ID)
		}
		current, err := workspace.SourceFingerprint(s.e.RepoRoot)
		if err != nil {
			return nil, nil, false, err
		}
		if current != s.st.SourceFingerprint {
			return nil, nil, true, nil
		}
		return nil, nil, false, nil
	}
	if s.baseline.Identity != s.st.SourceFingerprint {
		return nil, nil, false, fmt.Errorf("workflow %s: baseline identity does not match saved state; failing closed", s.st.ID)
	}
	current, err := workspace.SourceSnapshot(s.e.RepoRoot)
	if err != nil {
		return nil, nil, false, err
	}
	changed = s.baseline.Snapshot().ChangedPaths(current)
	if len(changed) == 0 {
		return nil, nil, false, nil
	}
	workflowChanged, err := s.ws.ChangedPaths()
	if err != nil {
		return nil, nil, false, err
	}
	workflowKeys := make(map[string]struct{}, len(workflowChanged))
	for _, p := range workflowChanged {
		workflowKeys[workspace.PathKey(p)] = struct{}{}
	}
	policy := s.e.policy()
	for _, p := range changed {
		if _, hit := workflowKeys[workspace.PathKey(p)]; hit || policy.IsProtectedPath(p) {
			conflicts = append(conflicts, p)
		}
	}
	sort.Strings(conflicts)
	return changed, conflicts, false, nil
}
