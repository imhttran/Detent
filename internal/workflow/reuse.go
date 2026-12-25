package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

// Selective replanning (D26) reuses completed mutating tasks, whose checkpoint
// commits stay in the workspace. Read-only tasks always rerun because they
// observe the workspace. Every rule fails closed: a doubt means rerun.

// approved reports whether an attempt returned a clean review approval.
func approved(r attemptResult) bool {
	return r.perr == nil && r.resp != nil && r.resp.Result.Status == "APPROVED" && len(r.resp.Result.OpenQuestions) == 0
}

// inputHash fingerprints what a task was given besides its plan dependencies:
// its spec, the upstream artifacts and clarifications in its prompt, and the
// write and verification policy it ran under.
func (s *session) inputHash(spec state.TaskSpec) (string, error) {
	upstream := map[string]string{}
	for _, key := range []string{"requirements", "impact", "architecture"} {
		if t := s.st.Task(key); t != nil {
			upstream[key] = t.LastArtifactHash
		}
	}
	data, err := json.Marshal([]any{
		normalizeSpecs([]state.TaskSpec{spec}), upstream, s.st.Clarifications,
		s.e.policy(), s.e.Target.Verification, s.e.Target.PlanningConstraints,
	})
	if err != nil {
		return "", fmt.Errorf("workflow: hash inputs of task %s: %w", spec.Key, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// reuseCandidates returns the completed tasks a rejecting review left
// unaffected. The review must name the affected mutating tasks; naming none, or
// anything that is not a mutating task of this plan, reuses nothing.
func (s *session) reuseCandidates(affected []string) []state.TaskState {
	if len(affected) == 0 || s.approvalPolicy() == ApprovalPolicyStrict {
		return nil
	}
	invalid := map[string]bool{}
	for _, key := range affected {
		t := s.st.Task(key)
		if t == nil || !t.Spec.Mutating {
			return nil
		}
		invalid[key] = true
	}
	keep := map[string]state.TaskState{}
	for _, t := range s.st.Tasks {
		if !seedKeys[t.Spec.Key] && t.Spec.Mutating && t.Status == state.TaskDone && t.InputHash != "" && !invalid[t.Spec.Key] {
			keep[t.Spec.Key] = t
		}
	}
	// A task is affected when any plan task it depends on is not kept.
	dropUntilStable(keep, func(t state.TaskState) bool { return !dependenciesIn(t.Spec, keep) })
	var out []state.TaskState
	for _, t := range s.st.Tasks {
		if _, ok := keep[t.Spec.Key]; ok {
			out = append(out, t)
		}
	}
	return out
}

// reusableIn returns the candidates that stay valid under a new plan, by key.
func (s *session) reusableIn(specs []state.TaskSpec) (map[string]state.TaskState, error) {
	keep := map[string]state.TaskState{}
	for _, old := range s.st.ReusableTasks {
		for _, spec := range normalizeSpecs(specs) {
			if spec.Key != old.Spec.Key || !reflect.DeepEqual(spec, normalizeSpecs([]state.TaskSpec{old.Spec})[0]) {
				continue
			}
			hash, err := s.inputHash(spec)
			if err != nil {
				return nil, err
			}
			if hash == old.InputHash && (s.priorApproval(old) != nil || !s.approvalPolicy().requiresHumanApproval(state.ApprovalTask, &old)) {
				keep[spec.Key] = old
			}
		}
	}
	dropUntilStable(keep, func(t state.TaskState) bool {
		if !dependenciesIn(t.Spec, keep) {
			return true
		}
		// A task that will rerun inside the same files could undo this work.
		for _, other := range specs {
			if _, ok := keep[other.Key]; ok || !other.Mutating {
				continue
			}
			for _, a := range t.Spec.WriteScope {
				if slices.ContainsFunc(other.WriteScope, func(b string) bool { return workspace.ScopesOverlap(a, b) }) {
					return true
				}
			}
		}
		return false
	})
	return keep, nil
}

// priorApproval returns the task approval that bound the candidate's checkpoint
// under the current policy, if the latest decision for it approved.
func (s *session) priorApproval(old state.TaskState) *state.Approval {
	var latest *state.Approval
	for i := range s.st.Approvals {
		a := &s.st.Approvals[i]
		if a.Kind == state.ApprovalTask && a.Task == old.Spec.Key && a.Revision == old.Revision {
			latest = a
		}
	}
	if latest == nil || latest.Decision != state.DecisionApproved || latest.Policy != s.approvalPolicy().String() {
		return nil
	}
	return latest
}

// reuseTask carries a completed task into the current revision. An approval it
// depended on is recorded again at this revision so the audit trail is explicit.
func (s *session) reuseTask(old state.TaskState) {
	from := old.Revision
	if prior := s.priorApproval(old); prior != nil {
		approval := *prior
		approval.Revision, approval.Actor, approval.At = s.st.PlanRevision, state.ActorEngine, s.now()
		approval.Feedback = fmt.Sprintf("reused approval from plan revision %d", from)
		s.st.Approvals = append(s.st.Approvals, approval)
		s.emit(state.ActorEngine, old.Spec.Key, old.Attempts, state.EventApproval, state.DecisionApproved, "", map[string]any{
			"kind": approval.Kind, "revision": approval.Revision, "subject_hash": approval.SubjectHash,
			"policy": approval.Policy, "channel": "reuse", "reused_from_revision": from,
		})
	}
	old.Revision = s.st.PlanRevision
	s.st.Tasks = append(s.st.Tasks, old)
	s.emit(state.ActorEngine, old.Spec.Key, old.Attempts, state.EventReplan, "reused", "", map[string]any{
		"from_revision": from, "to_revision": s.st.PlanRevision,
	})
}

func dependenciesIn(spec state.TaskSpec, keep map[string]state.TaskState) bool {
	for _, dep := range spec.DependsOn {
		if _, ok := keep[dep]; !ok && !seedKeys[dep] {
			return false
		}
	}
	return true
}

func dropUntilStable(keep map[string]state.TaskState, drop func(state.TaskState) bool) {
	for changed := true; changed; {
		changed = false
		for key, t := range keep {
			if drop(t) {
				delete(keep, key)
				changed = true
			}
		}
	}
}
