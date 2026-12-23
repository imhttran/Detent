package workflow

import (
	"fmt"
	"strings"

	"github.com/imhttran/Detent/internal/state"
)

// ApprovalPolicy selects which approval checkpoints require an explicit human
// decision. Policies change checkpoint friction only: write-scope, authorized
// scope, protected-path, secret, read-only integrity, stale-approval, and apply
// authorization gates stay unconditional for every profile.
type ApprovalPolicy string

const (
	// ApprovalPolicyStrict requires a human decision at design, plan, every task,
	// and release checkpoints, and disables task approval reuse and empty-diff
	// skips.
	ApprovalPolicyStrict ApprovalPolicy = "strict"
	// ApprovalPolicyStandard is the default profile: design, plan, high-impact
	// task, and release checkpoints require a human decision; routine
	// non-high-impact tasks proceed without a checkpoint and task approvals may be
	// reused or skipped per D19.
	ApprovalPolicyStandard ApprovalPolicy = "standard"
	// ApprovalPolicyBoundedAutonomous auto-approves read-only design and plan
	// checkpoints bound to the same revision and subject hash, while high-impact
	// task checkpoints and release remain mandatory human decisions.
	ApprovalPolicyBoundedAutonomous ApprovalPolicy = "bounded_autonomous"
)

// ParseApprovalPolicy validates an operator-selected approval policy name. An
// empty value selects the standard profile.
func ParseApprovalPolicy(value string) (ApprovalPolicy, error) {
	switch strings.TrimSpace(value) {
	case "":
		return ApprovalPolicyStandard, nil
	case string(ApprovalPolicyStrict):
		return ApprovalPolicyStrict, nil
	case string(ApprovalPolicyStandard):
		return ApprovalPolicyStandard, nil
	case string(ApprovalPolicyBoundedAutonomous):
		return ApprovalPolicyBoundedAutonomous, nil
	default:
		return "", fmt.Errorf("workflow: unknown approval policy %q (valid: strict, standard, bounded_autonomous)", value)
	}
}

func (p ApprovalPolicy) String() string {
	if p == "" {
		return string(ApprovalPolicyStandard)
	}
	return string(p)
}

// requiresHumanApproval reports whether a checkpoint kind needs a human
// decision under the policy. High-impact task checkpoints and release readiness
// are mandatory human boundaries in every profile; unknown kinds fail closed.
func (p ApprovalPolicy) requiresHumanApproval(kind string, task *state.TaskState) bool {
	switch kind {
	case state.ApprovalDesign, state.ApprovalPlan:
		return p != ApprovalPolicyBoundedAutonomous
	case state.ApprovalRelease:
		return true
	case state.ApprovalTask:
		if p == ApprovalPolicyStrict {
			return true
		}
		return task != nil && task.Spec.HighImpact
	default:
		return true
	}
}

// allowsTaskApprovalReuse reports whether D19 task-approval reuse applies.
func (p ApprovalPolicy) allowsTaskApprovalReuse() bool {
	return p != ApprovalPolicyStrict
}

// allowsEmptyDiffSkip reports whether a high-impact mutating task with an empty
// staged diff may skip its task checkpoint per D19.
func (p ApprovalPolicy) allowsEmptyDiffSkip() bool {
	return p != ApprovalPolicyStrict
}

// parsePersistedApprovalPolicy validates the policy recorded on a workflow
// state. States created before approval policies existed are standard.
func parsePersistedApprovalPolicy(st *state.State) (ApprovalPolicy, error) {
	policy, err := ParseApprovalPolicy(st.ApprovalPolicy)
	if err != nil {
		return "", fmt.Errorf("workflow %s has an invalid persisted approval policy: %w", st.ID, err)
	}
	return policy, nil
}
