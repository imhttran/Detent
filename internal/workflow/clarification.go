package workflow

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/imhttran/Detent/internal/state"
)

var (
	ErrClarificationUnauthorized = errors.New("clarification authorization failed")
	ErrClarificationDuplicate    = errors.New("clarification answers already recorded")
	ErrClarificationStale        = errors.New("clarification checkpoint is stale")
	ErrClarificationMismatch     = errors.New("clarification answers do not match pending clarification")
)

// ClarificationAnswer maps one pending question identity to an operator answer.
type ClarificationAnswer struct {
	QuestionID string
	Answer     string
}

// AnswerRequest is an explicit operator clarification response submitted
// noninteractively. Every field is checked against the pending checkpoint.
type AnswerRequest struct {
	WorkflowID string
	Task       string
	Revision   int
	Round      int
	Token      string
	Answers    []ClarificationAnswer
}

// clarificationQuestionIDs assigns stable identities to questions within one
// pending clarification. Task, revision, round, and the pending token bind the
// identities to a specific checkpoint.
func clarificationQuestionIDs(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = "q" + strconv.Itoa(i+1)
	}
	return ids
}

// pendingQuestionIDs returns normalized identities for p and whether its stored
// identities still match the pending questions.
func pendingQuestionIDs(p *state.Pending) ([]string, bool) {
	expected := clarificationQuestionIDs(len(p.Questions))
	if len(p.QuestionIDs) == 0 {
		return expected, true
	}
	if len(p.QuestionIDs) != len(expected) {
		return expected, false
	}
	for i := range expected {
		if p.QuestionIDs[i] != expected[i] {
			return expected, false
		}
	}
	return expected, true
}

// AnswerClarification validates an explicit operator clarification response
// against the pending checkpoint and records the answers using the existing
// clarification model and audit events. It does not advance the workflow;
// Resume consumes the recorded answers noninteractively until the next
// checkpoint.
func (e *Engine) AnswerClarification(ctx context.Context, req AnswerRequest) (*state.State, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.WorkflowID) == "" {
		return nil, fmt.Errorf("workflow: clarification answer requires a workflow id")
	}
	if strings.ContainsAny(req.WorkflowID, "/\\") || req.WorkflowID == "." || req.WorkflowID == ".." {
		return nil, fmt.Errorf("workflow: invalid workflow id %q", req.WorkflowID)
	}
	req.Task = strings.TrimSpace(req.Task)
	if req.Task == "" {
		return nil, fmt.Errorf("workflow: clarification answer requires a task key")
	}
	if req.Revision <= 0 {
		return nil, fmt.Errorf("workflow: clarification answer requires a positive plan revision")
	}
	if req.Round <= 0 {
		return nil, fmt.Errorf("workflow: clarification answer requires a positive clarification round")
	}
	if len(req.Answers) == 0 {
		return nil, fmt.Errorf("workflow: clarification answer requires at least one question answer")
	}
	seen := map[string]bool{}
	for i := range req.Answers {
		a := &req.Answers[i]
		a.QuestionID = strings.TrimSpace(a.QuestionID)
		a.Answer = strings.TrimSpace(a.Answer)
		if a.QuestionID == "" {
			return nil, fmt.Errorf("workflow: clarification answer %d is missing a question id", i+1)
		}
		if a.Answer == "" {
			return nil, fmt.Errorf("workflow: clarification answer for question %s is empty", a.QuestionID)
		}
		if seen[a.QuestionID] {
			return nil, fmt.Errorf("workflow: duplicate clarification answer for question %s", a.QuestionID)
		}
		seen[a.QuestionID] = true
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
	if st.Status == state.StatusCompleted || st.Status == state.StatusFailed {
		return st, fmt.Errorf("%w: workflow %s is %s", ErrClarificationMismatch, st.ID, st.Status)
	}
	p := st.Pending
	if p == nil || p.Kind != "clarification" {
		if p != nil && p.Kind == "approval" {
			return st, fmt.Errorf("%w: workflow %s is awaiting approval, not clarification", ErrClarificationMismatch, st.ID)
		}
		return st, fmt.Errorf("%w: workflow %s has no pending clarification checkpoint", ErrClarificationMismatch, st.ID)
	}
	token := strings.TrimSpace(req.Token)
	if token == "" || p.ClarificationToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(p.ClarificationToken)) != 1 {
		return st, fmt.Errorf("%w: workflow %s pending clarification requires the operator-side answer token", ErrClarificationUnauthorized, st.ID)
	}
	if p.AnswersRecorded || st.FindClarification(p.Task, p.Revision, p.Round) != nil {
		return st, fmt.Errorf("%w: workflow %s pending clarification already has recorded answers", ErrClarificationDuplicate, st.ID)
	}
	if p.Revision != st.PlanRevision {
		return st, fmt.Errorf("%w: pending clarification belongs to plan revision %d, current revision is %d", ErrClarificationStale, p.Revision, st.PlanRevision)
	}
	if req.Revision != p.Revision {
		return st, fmt.Errorf("%w: answer revision %d does not match pending revision %d", ErrClarificationMismatch, req.Revision, p.Revision)
	}
	if req.Task != p.Task {
		return st, fmt.Errorf("%w: answer task %q does not match pending task %q", ErrClarificationMismatch, req.Task, p.Task)
	}
	if req.Round != p.Round {
		return st, fmt.Errorf("%w: answer round %d does not match pending round %d", ErrClarificationMismatch, req.Round, p.Round)
	}
	questionIDs, ok := pendingQuestionIDs(p)
	if !ok {
		return st, fmt.Errorf("%w: pending clarification question identities no longer match the pending questions", ErrClarificationStale)
	}
	if len(req.Answers) != len(p.Questions) {
		return st, fmt.Errorf("%w: expected %d clarification answers, got %d", ErrClarificationMismatch, len(p.Questions), len(req.Answers))
	}
	known := make(map[string]bool, len(questionIDs))
	for _, qid := range questionIDs {
		known[qid] = true
	}
	for _, a := range req.Answers {
		if !known[a.QuestionID] {
			return st, fmt.Errorf("%w: answer references unknown question identity %q", ErrClarificationMismatch, a.QuestionID)
		}
	}
	byID := make(map[string]string, len(req.Answers))
	for _, a := range req.Answers {
		byID[a.QuestionID] = a.Answer
	}
	answers := make([]string, len(p.Questions))
	for i, qid := range questionIDs {
		answer, ok := byID[qid]
		if !ok {
			return st, fmt.Errorf("%w: missing answer for question %s", ErrClarificationMismatch, qid)
		}
		answers[i] = answer
	}

	ev, err := state.OpenEvents(store.EventsPath(), e.Clock)
	if err != nil {
		return st, err
	}
	defer ev.Close()
	s := &session{e: e, store: store, st: st, ev: ev, now: e.now}
	now := e.now()
	st.Clarifications = append(st.Clarifications, state.Clarification{
		Task:        p.Task,
		Revision:    p.Revision,
		Round:       p.Round,
		QuestionIDs: append([]string{}, questionIDs...),
		Questions:   append([]string{}, p.Questions...),
		Answers:     append([]string{}, answers...),
		Actor:       state.ActorHuman,
		At:          now,
	})
	p.AnswersRecorded = true
	p.QuestionIDs = append([]string{}, questionIDs...)
	s.emit(state.ActorHuman, p.Task, 0, state.EventClarification, "answered", "", map[string]any{
		"round": p.Round, "revision": p.Revision, "questions": p.Questions, "question_ids": questionIDs,
		"answers": answers, "channel": "operator_command",
	})
	if s.auditErr != nil {
		return st, s.auditErr
	}
	if err := s.save(); err != nil {
		return st, err
	}
	return st, nil
}
