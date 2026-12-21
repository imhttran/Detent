package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func (s *session) infrastructureFailure(task *state.TaskState, info attemptInfo, stage, feedback string) error {
	feedback = strings.TrimSpace(provider.RedactSecrets(feedback))
	if len(feedback) > 2000 {
		feedback = feedback[len(feedback)-2000:]
	}
	if err := s.rollbackWorkspace(task, info.attempt, info.origin, "infrastructure_"+stage); err != nil {
		return err
	}
	task.Unrecoverable = true
	task.Status = state.TaskFailed
	task.LastError = "infrastructure failure (" + stage + "): " + feedback
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "infrastructure", info.origin, map[string]any{
		"stage": stage, "reason": feedback,
	})
	return s.failWorkflow("infrastructure failure in task " + task.Spec.Key + " (" + stage + "): " + feedback)
}

func resultSubjectHash(res skill.Result) string {
	arts := append([]skill.ArtifactContent{}, res.Artifacts...)
	sort.Slice(arts, func(i, j int) bool { return arts[i].Name < arts[j].Name })
	h := sha256.New()
	if len(arts) > 0 {
		for _, a := range arts {
			fmt.Fprintf(h, "artifact\x00%s\x00%s\n", a.Name, state.Digest([]byte(a.Content)))
		}
	} else {
		fmt.Fprintf(h, "status\x00%s\x00summary\x00%s\x00findings\x00%s\n", res.Status, res.Summary, strings.Join(res.Findings, "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *session) storeTaskResult(task *state.TaskState, resp *provider.Response, res skill.Result, attempt int) error {
	for _, a := range res.Artifacts {
		ref, err := state.StoreArtifact(s.store, task.Spec.Key, a.Name, s.st.PlanRevision, attempt, []byte(a.Content), s.now())
		if err != nil {
			return err
		}
		s.st.AddArtifact(ref)
	}
	task.ResultStatus = res.Status
	task.Summary = res.Summary
	task.Findings = append([]string{}, res.Findings...)
	task.LastArtifactHash = resultSubjectHash(res)
	if resp != nil {
		task.Provider = resp.Provider
		task.Model = resp.Model
	}
	return nil
}

func (s *session) rollbackWorkspace(task *state.TaskState, attempt int, origin, reason string) error {
	dirty, err := s.ws.Dirty()
	if err != nil {
		return err
	}
	if !dirty {
		return nil
	}
	if err := s.ws.Clean(); err != nil {
		return err
	}
	s.emit(state.ActorEngine, task.Spec.Key, attempt, state.EventRollback, "rolled_back", origin, map[string]any{"reason": reason})
	return nil
}

func (s *session) startRecovery(task *state.TaskState, method, reason string) {
	id := task.RecoveryID
	if id == "" {
		s.recovery++
		id = fmt.Sprintf("%s-r%d-a%d-%d", task.Spec.Key, s.st.PlanRevision, task.Attempts+1, s.recovery)
		task.RecoveryID = id
	}
	s.emit(state.ActorEngine, task.Spec.Key, task.Attempts, state.EventRecoveryStarted, "started", "", map[string]any{
		"recovery_id": id,
		"method":      method,
		"reason":      reason,
	})
}

func (s *session) completeRecovery(task *state.TaskState) {
	if task.RecoveryID == "" {
		return
	}
	s.emit(state.ActorEngine, task.Spec.Key, task.Attempts, state.EventRecoveryCompleted, "completed", "", map[string]any{
		"recovery_id": task.RecoveryID,
	})
	task.RecoveryID = ""
}

func (s *session) processAttemptResult(ctx context.Context, task *state.TaskState, info attemptInfo, res attemptResult) error {
	s.st.IgnoreBefore = nil
	if res.provider != "" {
		info.provider = res.provider
	}
	if res.model != "" {
		info.model = res.model
	}
	if info.provider != "" {
		task.Provider = info.provider
	}
	if info.model != "" {
		task.Model = info.model
	}
	if res.fatalErr != nil {
		task.Unrecoverable = true
		task.Status = state.TaskFailed
		task.LastError = res.fatalErr.Error()
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "fatal", info.origin, map[string]any{
			"error": res.fatalErr.Error(), "provider": info.provider, "model": info.model,
		})
		return s.failWorkflow("task " + task.Spec.Key + ": " + res.fatalErr.Error())
	}
	if res.releaseVerify != nil {
		if res.releaseVerify.Canceled {
			return context.Canceled
		}
		if res.releaseErr != nil || res.releaseVerify.TimedOut || res.releaseVerify.ExitCode != 0 {
			verifyAll := commandString(s.e.Target.Verification.VerifyAll)
			feedback := verificationFailureMessage("release pre-verification `"+verifyAll+"`", *res.releaseVerify, res.releaseErr)
			infra := IsInfrastructureFailure(*res.releaseVerify, res.releaseErr, s.e.Target.Verification.InfrastructurePatterns...)
			s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
				"stage": "verify_all", "command": verifyAll, "exit_code": res.releaseVerify.ExitCode, "timed_out": res.releaseVerify.TimedOut,
				"output": provider.RedactSecrets(tailOutput(res.releaseVerify.Stdout, res.releaseVerify.Stderr)), "infrastructure_failure": infra,
			})
			if infra {
				return s.infrastructureFailure(task, info, "verify_all", feedback)
			}
			return s.handleFailure(ctx, task, info, "verify_fail", feedback, info.origin)
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "passed", info.origin, map[string]any{
			"stage": "verify_all", "exit_code": 0, "duration_ms": res.releaseVerify.Duration.Milliseconds(),
		})
	}
	if res.canceled {
		return context.Canceled
	}
	if len(res.ignoreRules)+len(res.planted) > 0 {
		var violations []workspace.PolicyViolation
		for _, p := range res.ignoreRules {
			violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "added or changed ignore rules"})
		}
		for _, p := range res.planted {
			violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "Claude settings appeared in the workspace"})
		}
		return s.policyViolation(ctx, task, info, violations)
	}
	if res.perr != nil {
		return s.handleFailure(ctx, task, info, res.perr.Kind, res.perr.Message, info.origin)
	}
	if res.resp == nil {
		return s.handleFailure(ctx, task, info, provider.ErrProvider, "provider returned no response", info.origin)
	}
	resp := res.resp
	result := resp.Result
	task.Provider = resp.Provider
	task.Model = resp.Model
	task.Origin = info.origin

	if len(result.OpenQuestions) > 0 {
		return s.handleOpenQuestions(ctx, task, info, result)
	}
	if result.Status == "FAILED" || result.Status == "BLOCKED" {
		feedback := result.Summary
		if len(result.Findings) > 0 {
			feedback += "\n" + strings.Join(result.Findings, "\n")
		}
		return s.handleFailure(ctx, task, info, "result_failed", feedback, info.origin)
	}
	if task.Spec.Skill == "review" && result.Status == "CHANGES_REQUIRED" {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if info.fault == "verify_fail" {
			return s.injectVerifyFailure(ctx, task, info)
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		task.Status = state.TaskDone
		s.completeRecovery(task)
		if err := s.save(); err != nil {
			return err
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, "CHANGES_REQUIRED", info.origin, map[string]any{
			"provider": resp.Provider, "model": resp.Model, "duration_ms": resp.Duration, "artifacts": len(result.Artifacts),
		})
		feedback := result.Summary + "\n" + strings.Join(result.Findings, "\n")
		return s.triggerReplan(ctx, info, "review_changes_required", feedback)
	}
	if task.Spec.Skill == "release" && result.Status == "READY" {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		if err := s.save(); err != nil {
			return err
		}
		diff, err := s.ws.CumulativeDiff()
		if err != nil {
			return err
		}
		subject := workspace.DiffHash(diff)
		summary := fmt.Sprintf("Approve release readiness for task %q at plan revision %d (cumulative diff sha256 %s).", task.Spec.Key, s.st.PlanRevision, subject)
		return s.approvalGate(ctx, task, info, state.ApprovalRelease, subject, summary, string(diff))
	}
	if task.Spec.Skill == "planning" {
		err := ValidatePlan(result.Tasks, s.e.policy())
		if err == nil {
			err = s.checkSeedDependencies(result.Tasks)
		}
		if err != nil {
			return s.handleFailure(ctx, task, info, provider.ErrInvalidOutput, "plan validation failed: "+err.Error(), info.origin)
		}
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		s.st.CandidatePlan = result.Tasks
		if err := s.save(); err != nil {
			return err
		}
		subject := PlanDigest(result.Tasks)
		summary := fmt.Sprintf("Approve plan revision %d (digest %s): %s", s.st.PlanRevision, subject, summarizePlan(result.Tasks))
		return s.approvalGate(ctx, task, info, state.ApprovalPlan, subject, summary, "")
	}
	if task.Spec.Skill == "architecture" && task.Spec.Key == "architecture" {
		if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
			return err
		}
		if info.fault == "verify_fail" {
			return s.injectVerifyFailure(ctx, task, info)
		}
		if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
			return err
		}
		if err := s.save(); err != nil {
			return err
		}
		var artifactPaths []string
		for _, a := range s.st.LatestArtifacts(task.Spec.Key, s.st.PlanRevision) {
			artifactPaths = append(artifactPaths, a.Path)
		}
		summary := "Approve architecture design"
		if len(artifactPaths) > 0 {
			summary += " (" + strings.Join(artifactPaths, ", ") + ")"
		}
		summary += ": " + result.Summary
		return s.approvalGate(ctx, task, info, state.ApprovalDesign, task.LastArtifactHash, summary, "")
	}
	if task.Spec.Mutating {
		return s.processMutatingResult(ctx, task, info, resp, result)
	}
	return s.processReadOnlyResult(ctx, task, info, resp, result)
}

// checkSeedDependencies rejects plans depending on a seed task this workflow
// does not have (impact exists only for brownfield runs).
func (s *session) checkSeedDependencies(specs []state.TaskSpec) error {
	for _, spec := range specs {
		for _, dep := range spec.DependsOn {
			if seedKeys[dep] && s.st.Task(dep) == nil {
				return fmt.Errorf("plan: task %q depends on absent seed task %q", spec.Key, dep)
			}
		}
	}
	return nil
}

func (s *session) ensureReadOnlyIntegrity(task *state.TaskState, info attemptInfo) error {
	dirty, err := s.ws.Dirty()
	if err != nil {
		return err
	}
	if !dirty {
		return nil
	}
	violations := []workspace.PolicyViolation{{Kind: "read_only_integrity", Detail: "read-only task changed repository files"}}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", info.origin, map[string]any{"violations": violations})
	if err := s.rollbackWorkspace(task, info.attempt, info.origin, "read_only_integrity"); err != nil {
		return err
	}
	task.Unrecoverable = true
	task.Status = state.TaskFailed
	task.LastError = "read-only integrity violation"
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy_violation", info.origin, map[string]any{"reason": "read-only task changed files"})
	return s.failWorkflow("policy violation: read-only task " + task.Spec.Key + " changed files")
}

func (s *session) injectVerifyFailure(ctx context.Context, task *state.TaskState, info attemptInfo) error {
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
		"stage": "injected", "injected_fault": "verify_fail",
	})
	return s.handleFailure(ctx, task, info, "verify_fail", "controlled fault: verification failure injected", info.origin)
}

func (s *session) processReadOnlyResult(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
	if err := s.ensureReadOnlyIntegrity(task, info); err != nil {
		return err
	}
	if info.fault == "verify_fail" {
		return s.injectVerifyFailure(ctx, task, info)
	}
	if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
		return err
	}
	if err := s.save(); err != nil {
		return err
	}
	if task.Spec.HighImpact {
		summary := fmt.Sprintf("Approve read-only task %q result (plan revision %d): %s", task.Spec.Key, s.st.PlanRevision, result.Summary)
		return s.approvalGate(ctx, task, info, state.ApprovalTask, task.LastArtifactHash, summary, "")
	}
	return s.finishTask(ctx, task, info, result.Status, resp, nil)
}

func (s *session) finishTask(ctx context.Context, task *state.TaskState, info attemptInfo, outcome string, resp *provider.Response, extra map[string]any) error {
	task.Status = state.TaskDone
	s.completeRecovery(task)
	upstreamChanged := false
	if seedKeys[task.Spec.Key] && task.Spec.Key != "planning" && s.st.PlanDigest != "" {
		expected := s.st.PlanUpstream[task.Spec.Key]
		upstreamChanged = expected != "" && expected != task.LastArtifactHash
	}
	// A required replan is persisted by triggerReplan in one write with the
	// done status, so a crash cannot keep the stale plan.
	if !upstreamChanged {
		if err := s.save(); err != nil {
			return err
		}
	}
	detail := map[string]any{}
	if resp != nil {
		detail["provider"] = resp.Provider
		detail["model"] = resp.Model
		detail["duration_ms"] = resp.Duration
	}
	if _, ok := detail["provider"]; !ok && info.provider != "" {
		detail["provider"] = info.provider
	}
	if _, ok := detail["model"]; !ok && info.model != "" {
		detail["model"] = info.model
	}
	detail["result_status"] = outcome
	detail["findings"] = len(task.Findings)
	for k, v := range extra {
		detail[k] = v
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, outcome, info.origin, detail)
	if upstreamChanged {
		return s.triggerReplan(ctx, info, "upstream_"+task.Spec.Key+"_changed", fmt.Sprintf("Upstream artifact %q changed after rerun (old %s, new %s).", task.Spec.Key, s.st.PlanUpstream[task.Spec.Key], task.LastArtifactHash))
	}
	return nil
}

// stageAndCheck stages the workspace and applies policy to the staged change.
func (s *session) stageAndCheck(scope []string) ([]byte, []workspace.PolicyViolation, error) {
	nested, err := s.ws.NestedRepos()
	if err != nil {
		return nil, nil, err
	}
	if len(nested) > 0 {
		var violations []workspace.PolicyViolation
		for _, p := range nested {
			violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "nested Git repository"})
		}
		return nil, violations, nil
	}
	if err := s.ws.StageAll(); err != nil {
		return nil, nil, err
	}
	paths, err := s.ws.StagedPaths()
	if err != nil {
		return nil, nil, err
	}
	diff, err := s.ws.StagedDiff()
	if err != nil {
		return nil, nil, err
	}
	scan, err := s.ws.StagedScanDiff()
	if err != nil {
		return nil, nil, err
	}
	return diff, s.e.policy().CheckDiff(scope, true, paths, scan), nil
}

func (s *session) processMutatingResult(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
	_, violations, err := s.stageAndCheck(task.Spec.WriteScope)
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return s.policyViolation(ctx, task, info, violations)
	}
	if info.fault == "verify_fail" {
		return s.injectVerifyFailure(ctx, task, info)
	}
	formatCmd := commandString(s.e.Target.Verification.Format)
	fres, ferr := s.verifier.Format(ctx)
	if fres.Canceled || ctx.Err() != nil {
		return context.Canceled
	}
	if ferr != nil || fres.TimedOut || fres.ExitCode != 0 {
		feedback := verificationFailureMessage("format", fres, ferr)
		infra := IsInfrastructureFailure(fres, ferr, s.e.Target.Verification.InfrastructurePatterns...)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
			"stage": "format", "command": formatCmd,
			"exit_code": fres.ExitCode, "timed_out": fres.TimedOut, "output": provider.RedactSecrets(tailOutput(fres.Stdout, fres.Stderr)), "infrastructure_failure": infra,
		})
		if infra {
			return s.infrastructureFailure(task, info, "format", feedback)
		}
		return s.handleFailure(ctx, task, info, "verify_fail", feedback, info.origin)
	}
	_, violations, err = s.stageAndCheck(task.Spec.WriteScope)
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return s.policyViolation(ctx, task, info, violations)
	}
	verifyCmd := commandString(s.e.Target.Verification.Verify)
	vres, verr := s.verifier.VerifyTask(ctx)
	if vres.Canceled || ctx.Err() != nil {
		return context.Canceled
	}
	if verr != nil || vres.TimedOut || vres.ExitCode != 0 {
		feedback := verificationFailureMessage(verifyCmd, vres, verr)
		infra := IsInfrastructureFailure(vres, verr, s.e.Target.Verification.InfrastructurePatterns...)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
			"stage": "verify", "command": verifyCmd,
			"exit_code": vres.ExitCode, "timed_out": vres.TimedOut, "output": provider.RedactSecrets(tailOutput(vres.Stdout, vres.Stderr)), "infrastructure_failure": infra,
		})
		if infra {
			return s.infrastructureFailure(task, info, "verify", feedback)
		}
		return s.handleFailure(ctx, task, info, "verify_fail", feedback, info.origin)
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "passed", info.origin, map[string]any{
		"stage": "verify", "command": verifyCmd, "exit_code": 0, "duration_ms": vres.Duration.Milliseconds(),
	})
	diff, violations, err := s.stageAndCheck(task.Spec.WriteScope)
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return s.policyViolation(ctx, task, info, violations)
	}
	currentFP, err := workspace.SourceFingerprint(s.e.RepoRoot)
	if err != nil {
		return err
	}
	if currentFP != s.st.SourceFingerprint {
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", info.origin, map[string]any{
			"violations": []workspace.PolicyViolation{{Kind: "source_repository_changed", Detail: "source repository changed during task execution"}},
		})
		_ = s.rollbackWorkspace(task, info.attempt, info.origin, "source_repository_changed")
		task.Unrecoverable = true
		task.Status = state.TaskFailed
		task.LastError = "source repository changed"
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy_violation", info.origin, map[string]any{"reason": "source repository changed"})
		return s.failWorkflow("policy violation: source repository changed during task " + task.Spec.Key)
	}
	if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
		return err
	}
	if err := s.save(); err != nil {
		return err
	}
	if task.Spec.HighImpact {
		subject := workspace.DiffHash(diff)
		summary := fmt.Sprintf("Approve high-impact mutating task %q staged diff (sha256 %s, plan revision %d).", task.Spec.Key, subject, s.st.PlanRevision)
		return s.approvalGate(ctx, task, info, state.ApprovalTask, subject, summary, string(diff))
	}
	commit, err := s.ws.Checkpoint("checkpoint: " + task.Spec.Key)
	if err != nil {
		return err
	}
	return s.finishTask(ctx, task, info, result.Status, resp, map[string]any{
		"diff_hash": workspace.DiffHash(diff), "commit": commit,
	})
}

func (s *session) policyViolation(ctx context.Context, task *state.TaskState, info attemptInfo, violations []workspace.PolicyViolation) error {
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", info.origin, map[string]any{"violations": violations})
	if err := s.rollbackWorkspace(task, info.attempt, info.origin, "policy_violation"); err != nil {
		return err
	}
	task.Unrecoverable = true
	task.Status = state.TaskFailed
	task.LastError = "policy violation"
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy_violation", info.origin, map[string]any{"violations": violations})
	return s.failWorkflow("policy violation in task " + task.Spec.Key + ": " + describeViolations(violations))
}

func describeViolations(v []workspace.PolicyViolation) string {
	var parts []string
	for _, x := range v {
		if x.Path != "" {
			parts = append(parts, x.Kind+":"+x.Path)
		} else {
			parts = append(parts, x.Kind)
		}
	}
	return strings.Join(parts, ", ")
}

func (s *session) triggerReplan(ctx context.Context, info attemptInfo, reason, feedback string) error {
	if s.st.PlanRevision >= 2 {
		s.emit(state.ActorEngine, info.key, info.attempt, state.EventReplan, "limit_reached", "", map[string]any{
			"reason": reason, "plan_revision": s.st.PlanRevision,
		})
		return s.failWorkflow("replan limit reached (maximum 2 plan revisions): " + reason)
	}
	from := s.st.PlanRevision
	s.st.PlanRevision++
	// Remove previous plan tasks; seed tasks remain.
	kept := s.st.Tasks[:0]
	for _, t := range s.st.Tasks {
		if seedKeys[t.Spec.Key] {
			kept = append(kept, t)
		}
	}
	s.st.Tasks = kept
	s.st.CandidatePlan = nil
	if planning := s.st.Task("planning"); planning != nil {
		planning.Status = state.TaskPending
		planning.Attempts = 0
		planning.ClarificationRounds = 0
		planning.FallbackUsed = false
		planning.NonFallbackable = false
		planning.LastError = ""
		planning.Feedback = append(planning.Feedback, "Replan triggered ("+reason+"): "+feedback)
	}
	assignFaults(s.st)
	if err := s.save(); err != nil {
		return err
	}
	s.emit(state.ActorEngine, info.key, info.attempt, state.EventReplan, "scheduled", "", map[string]any{
		"reason": reason, "from_revision": from, "to_revision": s.st.PlanRevision, "feedback": provider.RedactSecrets(feedback),
	})
	return nil
}

func (s *session) handleFailure(ctx context.Context, task *state.TaskState, info attemptInfo, kind, feedback, origin string) error {
	if err := s.rollbackWorkspace(task, info.attempt, origin, kind); err != nil {
		return err
	}
	feedback = strings.TrimSpace(provider.RedactSecrets(feedback))
	if feedback == "" {
		feedback = kind
	}
	if len(feedback) > 2000 {
		feedback = feedback[len(feedback)-2000:]
	}
	task.LastError = feedback
	task.Feedback = append(task.Feedback, feedback)
	if len(task.Feedback) > 6 {
		task.Feedback = task.Feedback[len(task.Feedback)-6:]
	}
	switch kind {
	case provider.ErrTimeout, provider.ErrUnavailable:
		// Eligible provider failures may fall back after primary attempts are exhausted.
	default:
		task.NonFallbackable = true
	}
	if kind == "policy" {
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", origin, map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		})
		task.Status = state.TaskFailed
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy", origin, map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		})
		return s.failWorkflow("provider policy failure in task " + task.Spec.Key + ": " + feedback)
	}
	terminal := func() error {
		task.Status = state.TaskFailed
		task.LastError = feedback
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, kind, origin, map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		})
		return s.failWorkflow(fmt.Sprintf("task %s failed after %d attempt(s): %s", task.Spec.Key, task.Attempts, kind))
	}
	if task.FallbackUsed && task.Attempts > task.Spec.MaxAttempts {
		return terminal()
	}
	if task.Attempts >= task.Spec.MaxAttempts {
		eligible := kind == provider.ErrTimeout || kind == provider.ErrUnavailable
		if eligible && !task.NonFallbackable && !task.FallbackUsed && s.st.FallbackEnabled {
			task.FallbackUsed = true
			next := task.Attempts + 1
			fromProvider, fromModel := s.e.attemptIdentity(s.st, provider.ProfilePrimary)
			toProvider, toModel := s.e.attemptIdentity(s.st, provider.ProfileFallback)
			s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventFallback, "scheduled", origin, map[string]any{
				"from": "primary", "to": "fallback",
				"from_provider": fromProvider, "from_model": fromModel,
				"provider": toProvider, "model": toModel,
				"to_provider": toProvider, "to_model": toModel,
				"reason": kind, "attempt_next": next,
			})
			s.startRecovery(task, "fallback", kind)
			task.Status = state.TaskPending
			task.LastError = ""
			return s.save()
		}
		return terminal()
	}
	if task.FallbackUsed {
		return terminal()
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventRetry, "scheduled", origin, map[string]any{
		"reason": kind, "attempt_next": task.Attempts + 1, "feedback": feedback,
		"provider": info.provider, "model": info.model,
	})
	s.startRecovery(task, "retry", kind)
	task.Status = state.TaskPending
	task.LastError = ""
	return s.save()
}

func summarizePlan(specs []state.TaskSpec) string {
	var parts []string
	for _, s := range specs {
		mut := "read-only"
		if s.Mutating {
			mut = "mutating"
		}
		scope := "none"
		if len(s.WriteScope) > 0 {
			scope = strings.Join(s.WriteScope, ",")
		}
		parts = append(parts, fmt.Sprintf("%s[%s,%s,attempts=%d,high_impact=%t,deps=%s] write_scope=%s objective=%s", s.Key, s.Skill, mut, s.MaxAttempts, s.HighImpact, strings.Join(s.DependsOn, "|"), scope, s.Objective))
	}
	return strings.Join(parts, "; ")
}
