package workflow

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

var (
	ErrApprovalUnauthorized = errors.New("approval authorization failed")
	ErrApprovalDuplicate    = errors.New("approval decision already recorded")
	ErrApprovalStale        = errors.New("approval checkpoint is stale")
	ErrApprovalMismatch     = errors.New("approval decision does not match pending checkpoint")
)

// DecisionRequest is an explicit operator approval or rejection submitted
// noninteractively. Every field is checked against the pending checkpoint.
type DecisionRequest struct {
	WorkflowID  string
	Kind        string
	Task        string
	Revision    int
	SubjectHash string
	Decision    string
	Feedback    string
	Token       string
}

func newOperatorToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("workflow: generate operator token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// RecordDecision validates an explicit operator decision against the pending
// checkpoint and records it using the existing approval model and audit events.
// It does not advance the workflow; Resume consumes the recorded decision
// noninteractively until the next checkpoint.
func (e *Engine) RecordDecision(ctx context.Context, req DecisionRequest) (*state.State, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.WorkflowID) == "" {
		return nil, fmt.Errorf("workflow: approval decision requires a workflow id")
	}
	if strings.ContainsAny(req.WorkflowID, "/\\") || req.WorkflowID == "." || req.WorkflowID == ".." {
		return nil, fmt.Errorf("workflow: invalid workflow id %q", req.WorkflowID)
	}
	switch req.Kind {
	case state.ApprovalDesign, state.ApprovalPlan, state.ApprovalTask, state.ApprovalRelease:
	default:
		return nil, fmt.Errorf("workflow: unknown approval checkpoint kind %q", req.Kind)
	}
	if req.Revision <= 0 {
		return nil, fmt.Errorf("workflow: approval decision requires a positive plan revision")
	}
	if strings.TrimSpace(req.SubjectHash) == "" {
		return nil, fmt.Errorf("workflow: approval decision requires a subject hash")
	}
	if req.Decision != state.DecisionApproved && req.Decision != state.DecisionRejected {
		return nil, fmt.Errorf("workflow: unknown approval decision %q", req.Decision)
	}
	req.Feedback = strings.TrimSpace(req.Feedback)
	if req.Decision == state.DecisionRejected && req.Feedback == "" {
		return nil, fmt.Errorf("workflow: rejection requires feedback")
	}

	store := state.NewStore(e.VarRoot, req.WorkflowID)
	unlock, err := lockExisting(store)
	if err != nil {
		return nil, err
	}
	defer unlock()
	st, err := store.Load()
	if err != nil {
		return nil, err
	}
	policy, err := parsePersistedApprovalPolicy(st)
	if err != nil {
		return st, err
	}
	st.ApprovalPolicy = policy.String()
	if st.Status == state.StatusCompleted || st.Status == state.StatusFailed {
		return st, fmt.Errorf("%w: workflow %s is %s", ErrApprovalMismatch, st.ID, st.Status)
	}
	p := st.Pending
	if p == nil || p.Kind != "approval" {
		if p != nil && p.Kind == "clarification" {
			return st, fmt.Errorf("%w: workflow %s is awaiting clarification, not approval", ErrApprovalMismatch, st.ID)
		}
		return st, fmt.Errorf("%w: workflow %s has no pending approval checkpoint", ErrApprovalMismatch, st.ID)
	}
	token := strings.TrimSpace(req.Token)
	if token == "" || p.ApprovalToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(p.ApprovalToken)) != 1 {
		return st, fmt.Errorf("%w: workflow %s pending %s approval requires the operator-side approval token", ErrApprovalUnauthorized, st.ID, p.ApprovalKind)
	}
	if p.DecisionRecorded {
		return st, fmt.Errorf("%w: workflow %s pending %s approval already has a recorded decision", ErrApprovalDuplicate, st.ID, p.ApprovalKind)
	}
	if req.Kind != p.ApprovalKind {
		return st, fmt.Errorf("%w: decision kind %q does not match pending kind %q", ErrApprovalMismatch, req.Kind, p.ApprovalKind)
	}
	if p.Revision != st.PlanRevision {
		return st, fmt.Errorf("%w: pending %s approval belongs to plan revision %d, current revision is %d", ErrApprovalStale, p.ApprovalKind, p.Revision, st.PlanRevision)
	}
	if req.Revision != p.Revision {
		return st, fmt.Errorf("%w: decision revision %d does not match pending revision %d", ErrApprovalMismatch, req.Revision, p.Revision)
	}
	if req.SubjectHash != p.SubjectHash {
		return st, fmt.Errorf("%w: decision subject hash does not match pending subject hash", ErrApprovalMismatch)
	}
	if req.Task != "" && req.Task != p.Task {
		return st, fmt.Errorf("%w: decision task %q does not match pending task %q", ErrApprovalMismatch, req.Task, p.Task)
	}

	ws, err := workspace.Open(e.RepoRoot, e.VarRoot, st.ID, st.Baseline)
	if err != nil {
		return st, err
	}
	ev, err := state.OpenEvents(store.EventsPath(), e.Clock)
	if err != nil {
		return st, err
	}
	defer ev.Close()
	s := &session{e: e, store: store, ws: ws, st: st, ev: ev, policy: policy, now: e.now}
	if !s.pendingApprovalValid(p) {
		return st, fmt.Errorf("%w: pending %s approval subject no longer matches the current workspace or plan", ErrApprovalStale, p.ApprovalKind)
	}

	now := e.now()
	st.Approvals = append(st.Approvals, state.Approval{
		Kind:        p.ApprovalKind,
		Task:        p.Task,
		SubjectHash: p.SubjectHash,
		Revision:    p.Revision,
		Decision:    req.Decision,
		Feedback:    req.Feedback,
		Actor:       state.ActorHuman,
		Policy:      policy.String(),
		At:          now,
	})
	p.DecisionRecorded = true
	attempt := 0
	if task := st.Task(p.Task); task != nil {
		attempt = task.Attempts
	}
	s.emit(state.ActorHuman, p.Task, attempt, state.EventApproval, req.Decision, "", map[string]any{
		"kind": p.ApprovalKind, "revision": p.Revision, "subject_hash": p.SubjectHash,
		"feedback": req.Feedback, "channel": "operator_command", "policy": policy.String(),
	})
	if s.auditErr != nil {
		return st, s.auditErr
	}
	if err := s.save(); err != nil {
		return st, err
	}
	return st, nil
}
