package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func (s *session) handleOpenQuestions(ctx context.Context, task *state.TaskState, info attemptInfo, result skill.Result) error {
	if !task.Spec.Mutating {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
	} else {
		if err := s.rollbackWorkspace(task, info.attempt, info.origin, "clarification"); err != nil {
			return err
		}
	}
	if task.Attempts > 0 {
		task.Attempts--
	}
	if s.st.Pending != nil && s.st.Pending.Kind == "clarification" && s.st.Pending.Task != task.Spec.Key {
		task.Status = state.TaskPending
		return s.save()
	}
	if task.ClarificationRounds >= 2 {
		return s.failUnrecoverable(task, info, "clarification limit reached", "clarification_limit",
			map[string]any{"questions": result.OpenQuestions}, "clarification limit reached for task "+task.Spec.Key)
	}
	task.ClarificationRounds++
	task.Status = state.TaskPending
	token, err := newOperatorToken()
	if err != nil {
		return err
	}
	p := &state.Pending{
		Kind:               "clarification",
		Task:               task.Spec.Key,
		Questions:          append([]string{}, result.OpenQuestions...),
		QuestionIDs:        clarificationQuestionIDs(len(result.OpenQuestions)),
		Round:              task.ClarificationRounds,
		Revision:           s.st.PlanRevision,
		Summary:            fmt.Sprintf("clarification required for task %q", task.Spec.Key),
		ClarificationToken: token,
	}
	s.st.Pending = p
	s.st.Status = state.StatusAwaitingHuman
	if err := s.save(); err != nil {
		return err
	}
	s.emit(state.ActorHuman, task.Spec.Key, info.attempt, state.EventClarification, "requested", "", map[string]any{
		"round": p.Round, "questions": p.Questions,
	})
	if !s.e.prompter().Interactive() {
		return s.awaiting(p)
	}
	return s.completePendingClarification(ctx, p)
}

func (s *session) awaiting(p *state.Pending) error {
	s.st.Status = state.StatusAwaitingHuman
	if err := s.save(); err != nil {
		return err
	}
	s.publishAwaiting(p)
	kind := p.Kind
	approvalKind := ""
	if p.Kind == "approval" {
		approvalKind = p.ApprovalKind
		kind = "approval (" + approvalKind + ")"
	}
	return &AwaitingHumanError{
		WorkflowID:         s.st.ID,
		Kind:               kind,
		ApprovalKind:       approvalKind,
		Task:               p.Task,
		Summary:            p.Summary,
		Questions:          append([]string{}, p.Questions...),
		QuestionIDs:        append([]string{}, p.QuestionIDs...),
		Round:              p.Round,
		Revision:           p.Revision,
		SubjectHash:        p.SubjectHash,
		ApprovalToken:      p.ApprovalToken,
		ClarificationToken: p.ClarificationToken,
		ResumeCmd:          "detent resume " + s.st.ID,
	}
}

func (s *session) handlePending(ctx context.Context) error {
	p := s.st.Pending
	if p == nil {
		return nil
	}
	switch p.Kind {
	case "clarification":
		return s.completePendingClarification(ctx, p)
	case "approval":
		if !s.pendingApprovalValid(p) {
			return s.resolveStalePendingApproval(p)
		}
		return s.completePendingApproval(ctx, p)
	default:
		return fmt.Errorf("workflow: unknown pending checkpoint kind %q", p.Kind)
	}
}

func (s *session) pendingApprovalValid(p *state.Pending) bool {
	if p.Revision != s.st.PlanRevision {
		return false
	}
	task := s.st.Task(p.Task)
	if task == nil {
		return false
	}
	switch p.ApprovalKind {
	case state.ApprovalDesign:
		return task.LastArtifactHash != "" && task.LastArtifactHash == p.SubjectHash
	case state.ApprovalPlan:
		return len(s.st.CandidatePlan) > 0 && PlanDigest(s.st.CandidatePlan) == p.SubjectHash
	case state.ApprovalRelease:
		diff, err := s.ws.CumulativeDiff()
		if err != nil {
			return false
		}
		return workspace.DiffHash(diff) == p.SubjectHash
	case state.ApprovalTask:
		if task.Spec.Mutating {
			if err := s.ws.StageAll(); err != nil {
				return false
			}
			diff, err := s.ws.StagedDiff()
			if err != nil {
				return false
			}
			return workspace.DiffHash(diff) == p.SubjectHash
		}
		return task.LastArtifactHash != "" && task.LastArtifactHash == p.SubjectHash
	default:
		return false
	}
}

func (s *session) resolveStalePendingApproval(p *state.Pending) error {
	task := s.st.Task(p.Task)
	if err := s.cleanWorkspaceForStale("stale_approval"); err != nil {
		return err
	}
	s.st.Pending = nil
	s.st.Status = state.StatusRunning
	if task != nil {
		task.Status = state.TaskPending
		task.Feedback = append(task.Feedback, "pending approval subject became stale; task must rerun")
	}
	return s.save()
}

func (s *session) cleanWorkspaceForStale(reason string) error {
	dirty, err := s.ws.Dirty()
	if err != nil {
		return err
	}
	if dirty {
		if err := s.ws.Clean(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, "", 0, state.EventRollback, "rolled_back", "", map[string]any{"reason": reason})
	}
	return nil
}

func (s *session) approvalGate(ctx context.Context, task *state.TaskState, info attemptInfo, kind, subject, summary string) error {
	policy := s.approvalPolicy()
	if s.st.Pending != nil {
		return fmt.Errorf("workflow: task %s requires an approval checkpoint while workflow %s already has a pending %s checkpoint", task.Spec.Key, s.st.ID, s.st.Pending.Kind)
	}
	if existing := s.st.FindApproval(kind, task.Spec.Key, subject, s.st.PlanRevision); existing != nil && existing.Decision == state.DecisionApproved {
		p := &state.Pending{Kind: "approval", ApprovalKind: kind, Task: task.Spec.Key, SubjectHash: subject, Revision: s.st.PlanRevision, Summary: summary}
		return s.finalizeApproved(ctx, task, info, p)
	}
	if kind == state.ApprovalTask && policy.allowsTaskApprovalReuse() {
		// Reuse is bound to the same task and subject hash; it is recorded as a new
		// engine decision at the current revision so audit history stays explicit.
		if prior := s.st.LatestTaskApproval(task.Spec.Key, subject); prior != nil && prior.Decision == state.DecisionApproved {
			s.st.Approvals = append(s.st.Approvals, state.Approval{
				Kind: kind, Task: task.Spec.Key, SubjectHash: subject, Revision: s.st.PlanRevision,
				Decision: state.DecisionApproved, Feedback: fmt.Sprintf("reused approval from plan revision %d", prior.Revision),
				Actor: state.ActorEngine, Policy: policy.String(), At: s.now(),
			})
			s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventApproval, state.DecisionApproved, "", map[string]any{
				"kind": kind, "revision": s.st.PlanRevision, "subject_hash": subject, "policy": policy.String(), "channel": "reuse", "reused_from_revision": prior.Revision,
			})
			p := &state.Pending{Kind: "approval", ApprovalKind: kind, Task: task.Spec.Key, SubjectHash: subject, Revision: s.st.PlanRevision, Summary: summary}
			return s.finalizeApproved(ctx, task, info, p)
		}
	}
	if !policy.requiresHumanApproval(kind, task) {
		// Bounded-autonomous checkpoints record an explicit engine decision bound to
		// the same revision and subject hash so audit history and finalization stay
		// identical to a human approval.
		s.st.Approvals = append(s.st.Approvals, state.Approval{
			Kind: kind, Task: task.Spec.Key, SubjectHash: subject, Revision: s.st.PlanRevision,
			Decision: state.DecisionApproved, Feedback: "auto-approved by " + policy.String() + " approval policy",
			Actor: state.ActorEngine, Policy: policy.String(), At: s.now(),
		})
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventApproval, state.DecisionApproved, "", map[string]any{
			"kind": kind, "revision": s.st.PlanRevision, "subject_hash": subject, "policy": policy.String(), "channel": "policy",
		})
		p := &state.Pending{Kind: "approval", ApprovalKind: kind, Task: task.Spec.Key, SubjectHash: subject, Revision: s.st.PlanRevision, Summary: summary}
		return s.finalizeApproved(ctx, task, info, p)
	}
	token, err := newOperatorToken()
	if err != nil {
		return err
	}
	p := &state.Pending{
		Kind:          "approval",
		ApprovalKind:  kind,
		Task:          task.Spec.Key,
		SubjectHash:   subject,
		Revision:      s.st.PlanRevision,
		Summary:       summary,
		ApprovalToken: token,
	}
	s.st.Pending = p
	s.st.Status = state.StatusAwaitingHuman
	if err := s.save(); err != nil {
		return err
	}
	s.emit(state.ActorHuman, task.Spec.Key, info.attempt, state.EventApproval, "requested", "", map[string]any{
		"kind": kind, "revision": p.Revision, "subject_hash": subject, "summary": summary, "policy": policy.String(),
	})
	if !s.e.prompter().Interactive() {
		return s.awaiting(p)
	}
	return s.completePendingApproval(ctx, p)
}

func (s *session) completePendingApproval(ctx context.Context, p *state.Pending) error {
	task := s.st.Task(p.Task)
	if task == nil {
		return fmt.Errorf("workflow: pending approval task %q not found", p.Task)
	}
	if !s.pendingApprovalValid(p) {
		return s.resolveStalePendingApproval(p)
	}
	var decision, feedback string
	if p.DecisionRecorded {
		recorded := s.st.FindApproval(p.ApprovalKind, p.Task, p.SubjectHash, p.Revision)
		if recorded == nil {
			return fmt.Errorf("workflow: recorded %s approval decision for workflow %s is missing", p.ApprovalKind, s.st.ID)
		}
		decision, feedback = recorded.Decision, recorded.Feedback
		if decision != state.DecisionApproved && decision != state.DecisionRejected {
			return fmt.Errorf("workflow: recorded approval decision %q is invalid", decision)
		}
	} else {
		if !s.e.prompter().Interactive() {
			return s.awaiting(p)
		}
		prompt := ApprovalPrompt{
			Kind:        p.ApprovalKind,
			Task:        p.Task,
			Revision:    p.Revision,
			SubjectHash: p.SubjectHash,
			Summary:     p.Summary,
		}
		switch p.ApprovalKind {
		case state.ApprovalRelease:
			diff, err := s.ws.CumulativeDiff()
			if err != nil {
				return err
			}
			prompt.Diff = string(diff)
		case state.ApprovalTask:
			if task.Spec.Mutating {
				if err := s.ws.StageAll(); err != nil {
					return err
				}
				diff, err := s.ws.StagedDiff()
				if err != nil {
					return err
				}
				prompt.Diff = string(diff)
			}
		}
		var err error
		decision, feedback, err = s.e.prompter().Approve(ctx, prompt)
		if err != nil {
			if errors.Is(err, ErrNoTTY) {
				return s.awaiting(p)
			}
			return err
		}
		if decision != state.DecisionApproved && decision != state.DecisionRejected {
			decision = state.DecisionRejected
			if feedback == "" {
				feedback = "unrecognized decision"
			}
		}
		policy := s.approvalPolicy().String()
		now := s.now()
		s.st.Approvals = append(s.st.Approvals, state.Approval{
			Kind:        p.ApprovalKind,
			Task:        p.Task,
			SubjectHash: p.SubjectHash,
			Revision:    p.Revision,
			Decision:    decision,
			Feedback:    feedback,
			Actor:       state.ActorHuman,
			Policy:      policy,
			At:          now,
		})
		s.emit(state.ActorHuman, p.Task, task.Attempts, state.EventApproval, decision, "", map[string]any{
			"kind": p.ApprovalKind, "revision": p.Revision, "subject_hash": p.SubjectHash, "feedback": feedback, "channel": "tty", "policy": policy,
		})
	}
	s.st.Pending = nil
	s.st.Status = state.StatusRunning
	if err := s.save(); err != nil {
		return err
	}
	if decision == state.DecisionApproved {
		return s.finalizeApproved(ctx, task, s.approvalInfo(task), p)
	}
	// Rejected.
	if p.ApprovalKind == state.ApprovalPlan {
		s.st.CandidatePlan = nil
	}
	if p.ApprovalKind == state.ApprovalTask && task.Spec.Mutating {
		if err := s.rollbackWorkspace(task, task.Attempts, task.Origin, "approval_rejected"); err != nil {
			return err
		}
	}
	msg := feedback
	if msg == "" {
		msg = "human rejected approval"
	}
	return s.handleFailure(ctx, task, s.approvalInfo(task), "approval_rejected", msg, task.Origin)
}

// approvalInfo describes a task whose approval is decided outside an attempt.
func (s *session) approvalInfo(task *state.TaskState) attemptInfo {
	info := attemptInfo{key: task.Spec.Key, attempt: task.Attempts, origin: task.Origin, revision: s.st.PlanRevision, profile: provider.ProfilePrimary}
	if task.Spec.Skill == "review" {
		if route, err := s.e.routeFor(s.st, task.Spec); err == nil {
			info.profile = route.Primary
			info.reviewIndependent = s.e.reviewIndependent(s.st, route)
		}
		info.provider = task.Provider
		info.model = task.Model
		info.durationMS = task.DurationMS
		if task.ReviewIndependent != nil {
			info.reviewIndependent = *task.ReviewIndependent
		}
	}
	return info
}

func planEventDetail(st *state.State) map[string]any {
	tasks := make([]map[string]any, 0, len(st.Tasks))
	for _, t := range st.Tasks {
		deps := append([]string{}, t.Spec.DependsOn...)
		tasks = append(tasks, map[string]any{
			"key":         t.Spec.Key,
			"skill":       t.Spec.Skill,
			"depends_on":  deps,
			"mutating":    t.Spec.Mutating,
			"high_impact": t.Spec.HighImpact,
		})
	}
	return map[string]any{"plan_revision": st.PlanRevision, "tasks": tasks}
}

func (s *session) finalizeApproved(ctx context.Context, task *state.TaskState, info attemptInfo, p *state.Pending) error {
	switch p.ApprovalKind {
	case state.ApprovalPlan:
		if err := s.applyCandidatePlan(); err != nil {
			return err
		}
		t := s.st.Task(p.Task)
		if t != nil {
			t.Status = state.TaskDone
			s.completeRecovery(t)
		}
		if err := s.save(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, "", 0, state.EventPlan, "applied", "", planEventDetail(s.st))
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "COMPLETED", task.Origin, map[string]any{
			"provider": task.Provider, "model": task.Model, "plan_revision": s.st.PlanRevision, "plan_digest": s.st.PlanDigest,
		})
		return nil
	case state.ApprovalDesign:
		task.Status = state.TaskDone
		s.completeRecovery(task)
		if err := s.save(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "COMPLETED", task.Origin, map[string]any{
			"provider": task.Provider, "model": task.Model, "artifact_hash": task.LastArtifactHash,
		})
		return nil
	case state.ApprovalRelease:
		task.Status = state.TaskDone
		s.completeRecovery(task)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "READY", task.Origin, map[string]any{
			"provider": task.Provider, "model": task.Model,
		})
		return s.completeWorkflow(p.SubjectHash)
	case state.ApprovalTask:
		if task.Spec.Mutating {
			if err := s.ws.StageAll(); err != nil {
				return err
			}
			diff, err := s.ws.StagedDiff()
			if err != nil {
				return err
			}
			if workspace.DiffHash(diff) != p.SubjectHash {
				if err := s.cleanWorkspaceForStale("stale_approval_subject"); err != nil {
					return err
				}
				task.Status = state.TaskPending
				task.Feedback = append(task.Feedback, "approval subject changed before commit; task must rerun")
				if err := s.save(); err != nil {
					return err
				}
				return nil
			}
			commit, err := s.ws.Checkpoint("checkpoint: " + task.Spec.Key)
			if err != nil {
				return err
			}
			return s.finishTask(ctx, task, info, task.ResultStatus, nil, map[string]any{
				"diff_hash": p.SubjectHash, "commit": commit, "provider": task.Provider, "model": task.Model,
			})
		}
		return s.finishTask(ctx, task, info, task.ResultStatus, nil, map[string]any{
			"provider": task.Provider, "model": task.Model,
		})
	default:
		return fmt.Errorf("workflow: unknown approval kind %q", p.ApprovalKind)
	}
}

func (s *session) applyCandidatePlan() error {
	specs := normalizeSpecs(s.st.CandidatePlan)
	reused, err := s.reusableIn(specs)
	if err != nil {
		return err
	}
	s.st.PlanDigest = PlanDigest(specs)
	s.st.PlanUpstream = map[string]string{}
	for _, key := range []string{"requirements", "impact", "architecture"} {
		if t := s.st.Task(key); t != nil && t.LastArtifactHash != "" {
			s.st.PlanUpstream[key] = t.LastArtifactHash
		}
	}
	for _, spec := range specs {
		if old, ok := reused[spec.Key]; ok {
			s.reuseTask(old)
			continue
		}
		s.st.Tasks = append(s.st.Tasks, state.TaskState{
			Spec:     spec,
			Status:   state.TaskPending,
			Revision: s.st.PlanRevision,
		})
	}
	s.st.CandidatePlan = nil
	s.st.ReusableTasks = nil
	assignFaults(s.st)
	return nil
}

func (s *session) completePendingClarification(ctx context.Context, p *state.Pending) error {
	questionIDs, ok := pendingQuestionIDs(p)
	if p.Revision != s.st.PlanRevision || s.st.Task(p.Task) == nil || !ok {
		return s.resolveStalePendingClarification(p)
	}
	var answers []string
	if p.AnswersRecorded {
		recorded := s.st.FindClarification(p.Task, p.Revision, p.Round)
		if recorded == nil {
			return fmt.Errorf("workflow: recorded clarification answers for workflow %s are missing", s.st.ID)
		}
		if len(recorded.Questions) != len(p.Questions) || len(recorded.Answers) != len(p.Questions) {
			return fmt.Errorf("workflow: recorded clarification answers do not match pending questions")
		}
		if len(recorded.QuestionIDs) != 0 {
			if len(recorded.QuestionIDs) != len(questionIDs) {
				return fmt.Errorf("workflow: recorded clarification question identities do not match pending questions")
			}
			for i := range questionIDs {
				if recorded.QuestionIDs[i] != questionIDs[i] {
					return fmt.Errorf("workflow: recorded clarification question identities do not match pending questions")
				}
			}
		}
		for i := range p.Questions {
			if recorded.Questions[i] != p.Questions[i] {
				return fmt.Errorf("workflow: recorded clarification questions do not match pending questions")
			}
		}
		answers = append([]string{}, recorded.Answers...)
	} else {
		if !s.e.prompter().Interactive() {
			return s.awaiting(p)
		}
		prompted, err := s.e.prompter().Clarify(ctx, p.Task, p.Questions)
		if err != nil {
			if errors.Is(err, ErrNoTTY) {
				return s.awaiting(p)
			}
			return err
		}
		if len(prompted) != len(p.Questions) {
			return fmt.Errorf("workflow: expected %d clarification answers, got %d", len(p.Questions), len(prompted))
		}
		answers = prompted
		s.st.Clarifications = append(s.st.Clarifications, state.Clarification{
			Task:        p.Task,
			Revision:    p.Revision,
			Round:       p.Round,
			QuestionIDs: append([]string{}, questionIDs...),
			Questions:   append([]string{}, p.Questions...),
			Answers:     append([]string{}, answers...),
			Actor:       state.ActorHuman,
			At:          s.now(),
		})
		s.emit(state.ActorHuman, p.Task, 0, state.EventClarification, "answered", "", map[string]any{
			"round": p.Round, "questions": p.Questions, "answers": answers,
		})
	}
	s.st.Pending = nil
	s.st.Status = state.StatusRunning
	task := s.st.Task(p.Task)
	if task != nil {
		task.Status = state.TaskPending
		switch task.Spec.Skill {
		case "implementation", "review":
			if req := s.st.Task("requirements"); req != nil && req.Status == state.TaskDone {
				req.Status = state.TaskPending
				req.Feedback = append(req.Feedback, "Downstream clarification answer recorded; re-check the requirements artifact for changes.")
				req.Attempts = 0
				req.FallbackUsed = false
				req.NonFallbackable = false
				req.Unrecoverable = false
				req.LastError = ""
			}
		}
	}
	return s.save()
}

func (s *session) resolveStalePendingClarification(p *state.Pending) error {
	s.st.Pending = nil
	s.st.Status = state.StatusRunning
	if task := s.st.Task(p.Task); task != nil {
		task.Status = state.TaskPending
		task.Feedback = append(task.Feedback, "pending clarification became stale; task must rerun")
	}
	return s.save()
}

func (s *session) recoverOnResume() error {
	if s.st.Pending != nil {
		if s.st.Pending.Kind == "approval" {
			if s.pendingApprovalValid(s.st.Pending) {
				// Keep the pending approval (and a mutating staged diff) for prompting.
				if t := s.st.Task(s.st.Pending.Task); t != nil {
					t.Status = state.TaskRunning
				}
				return s.save()
			}
			return s.resolveStalePendingApproval(s.st.Pending)
		}
		if s.st.Pending.Kind == "clarification" {
			if err := s.cleanWorkspaceForStale("resume_dirty_workspace"); err != nil {
				return err
			}
			for i := range s.st.Tasks {
				t := &s.st.Tasks[i]
				if t.Status == state.TaskRunning {
					t.Status = state.TaskPending
				}
			}
			if t := s.st.Task(s.st.Pending.Task); t != nil {
				t.Status = state.TaskPending
			}
			p := s.st.Pending
			if questionIDs, ok := pendingQuestionIDs(p); ok && len(p.QuestionIDs) == 0 {
				p.QuestionIDs = questionIDs
			}
			if p.ClarificationToken == "" {
				token, err := newOperatorToken()
				if err != nil {
					return err
				}
				p.ClarificationToken = token
			}
			return s.save()
		}
	}
	// A crash mid-attempt may have left ignore rules hiding files from cleanup.
	for _, t := range s.st.Tasks {
		if t.Status == state.TaskRunning && t.Spec.Mutating && s.st.IgnoreBefore != nil {
			if _, err := s.ws.RemoveNewIgnoreRules(s.st.IgnoreBefore); err != nil {
				return err
			}
			s.st.IgnoreBefore = nil
		}
	}
	if err := s.cleanWorkspaceForStale("resume_dirty_workspace"); err != nil {
		return err
	}
	for i := range s.st.Tasks {
		t := &s.st.Tasks[i]
		if t.Status == state.TaskRunning {
			// Hard crash: conservatively retain the in-flight attempt count.
			t.Status = state.TaskPending
		}
	}
	return s.save()
}

func (s *session) stop(ctx context.Context) (*state.State, error) {
	p := s.st.Pending
	if p != nil {
		switch p.Kind {
		case "approval":
			if p.ApprovalKind == state.ApprovalTask {
				if t := s.st.Task(p.Task); t != nil && t.Spec.Mutating {
					if err := s.rollbackWorkspace(t, t.Attempts, t.Origin, "stop_checkpoint_restored"); err != nil {
						return s.st, err
					}
					if t.Attempts > 0 {
						t.Attempts--
					}
					t.Status = state.TaskPending
					s.st.Pending = nil
				}
			}
			// Read-only approvals (design, plan, release, non-mutating task) keep the pending checkpoint.
		case "clarification":
			for i := range s.st.Tasks {
				t := &s.st.Tasks[i]
				if t.Spec.Key == p.Task {
					t.Status = state.TaskPending
					continue
				}
				if t.Status == state.TaskRunning {
					t.Status = state.TaskPending
					if t.Attempts > 0 {
						t.Attempts--
					}
				}
			}
		}
	} else {
		dirty, err := s.ws.Dirty()
		if err != nil {
			return s.st, err
		}
		for i := range s.st.Tasks {
			t := &s.st.Tasks[i]
			if t.Status != state.TaskRunning {
				continue
			}
			if t.Spec.Mutating && dirty {
				if err := s.rollbackWorkspace(t, t.Attempts, t.Origin, "stop_checkpoint_restored"); err != nil {
					return s.st, err
				}
				dirty = false
			}
			if t.Attempts > 0 {
				t.Attempts--
			}
			t.Status = state.TaskPending
			t.LastError = ""
		}
		if dirty, _ := s.ws.Dirty(); dirty {
			_ = s.ws.Clean()
			s.emit(state.ActorEngine, "", 0, state.EventRollback, "rolled_back", "", map[string]any{"reason": "stop_dirty_workspace"})
		}
	}
	s.st.Status = state.StatusStopped
	if err := s.save(); err != nil {
		return s.st, err
	}
	s.emit(state.ActorEngine, "", 0, state.EventWorkflowStopped, "stopped", "", map[string]any{"reason": "signal"})
	s.publishIssueUpdate("progress", "stopped", fmt.Sprintf("progress:stopped:r%d", s.st.PlanRevision), "Workflow stopped safely and can be resumed locally.")
	return s.st, ErrStopped
}
