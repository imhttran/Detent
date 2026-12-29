package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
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
	return s.failUnrecoverable(task, info, "infrastructure failure ("+stage+"): "+feedback, "infrastructure",
		map[string]any{"stage": stage, "reason": feedback},
		"infrastructure failure in task "+task.Spec.Key+" ("+stage+"): "+feedback)
}

// failUnrecoverable fails a task beyond resume and the workflow with it. Callers
// roll back and emit any policy event first, so each site keeps its own order.
func (s *session) failUnrecoverable(task *state.TaskState, info attemptInfo, lastError, outcome string, detail map[string]any, reason string) error {
	task.Unrecoverable = true
	task.Status = state.TaskFailed
	task.LastError = lastError
	addReviewDetail(task, info, detail)
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, outcome, info.origin, detail)
	return s.failWorkflow(reason)
}

// addReviewDetail records reviewer attribution and independence on review
// task failure events without changing non-review event payloads.
func addReviewDetail(task *state.TaskState, info attemptInfo, detail map[string]any) {
	if detail == nil || task == nil || task.Spec.Skill != "review" {
		return
	}
	if info.provider != "" {
		detail["provider"] = info.provider
	}
	if info.model != "" {
		detail["model"] = info.model
	}
	detail["review_independent"] = info.reviewIndependent
	detail["duration_ms"] = info.durationMS
}

func resultSubjectHash(res skill.Result) string {
	arts := append([]skill.ArtifactContent{}, res.Artifacts...)
	sort.Slice(arts, func(i, j int) bool { return arts[i].Name < arts[j].Name })
	h := sha256.New()
	for _, a := range arts {
		fmt.Fprintf(h, "artifact\x00%s\x00%s\n", a.Name, state.Digest([]byte(a.Content)))
	}
	fmt.Fprintf(h, "status\x00%s\x00summary\x00%s\x00findings\x00%s\n", res.Status, res.Summary, strings.Join(res.Findings, "\n"))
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

// checkReleaseVerification reports handled=true when the pre-release
// verification ended the attempt (cancel, failure, or infrastructure stop).
func (s *session) checkReleaseVerification(ctx context.Context, task *state.TaskState, info attemptInfo, res attemptResult) (bool, error) {
	vr := res.releaseVerify
	if vr == nil {
		return false, nil
	}
	if vr.Canceled {
		return true, context.Canceled
	}
	if res.releaseErr != nil || vr.TimedOut || vr.ExitCode != 0 {
		verifyAll := commandString(s.e.Target.Verification.VerifyAll)
		return true, s.verificationFailed(ctx, task, info, "verify_all", verifyAll, "release pre-verification `"+verifyAll+"`", *vr, res.releaseErr)
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "passed", info.origin, map[string]any{
		"stage": "verify_all", "exit_code": 0, "duration_ms": vr.Duration.Milliseconds(),
	})
	return false, nil
}

// verificationFailed records a failed verification stage: infrastructure
// failures stop the workflow, any other failure retries the task.
func (s *session) verificationFailed(ctx context.Context, task *state.TaskState, info attemptInfo, stage, command, label string, res workspace.Result, err error) error {
	feedback := verificationFailureMessage(label, res, err)
	infra := IsInfrastructureFailure(res, err, s.e.Target.Verification.InfrastructurePatterns...)
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventVerification, "failed", info.origin, map[string]any{
		"stage": stage, "command": command, "exit_code": res.ExitCode, "timed_out": res.TimedOut,
		"output": provider.RedactSecrets(tailOutput(res.Stdout, res.Stderr)), "infrastructure_failure": infra,
	})
	if infra {
		return s.infrastructureFailure(task, info, stage, feedback)
	}
	return s.handleFailure(ctx, task, info, "verify_fail", feedback, info.origin)
}

// tamperViolations reports provider changes to ignore rules or Claude settings.
func tamperViolations(res attemptResult) []workspace.PolicyViolation {
	var violations []workspace.PolicyViolation
	for _, p := range res.ignoreRules {
		violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "added or changed ignore rules"})
	}
	for _, p := range res.planted {
		violations = append(violations, workspace.PolicyViolation{Kind: "protected_path", Path: p, Detail: "Claude settings appeared in the workspace"})
	}
	return violations
}

func (s *session) processAttemptResult(ctx context.Context, task *state.TaskState, info attemptInfo, res attemptResult) error {
	s.st.IgnoreBefore = nil
	if res.prompt != nil {
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPrompt, "built", info.origin, map[string]any{
			"bytes": res.prompt.Bytes, "truncated": res.prompt.Truncated, "omitted_artifacts": res.prompt.Omitted,
		})
	}
	if res.provider != "" {
		info.provider = res.provider
	}
	if res.model != "" {
		info.model = res.model
	}
	info.durationMS = res.duration
	if task.Spec.Skill == "review" {
		task.DurationMS = info.durationMS
	}
	if info.provider != "" {
		task.Provider = info.provider
	}
	if info.model != "" {
		task.Model = info.model
	}
	if len(res.denials) > 0 {
		info.denials = res.denials
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "permission_denied", info.origin, map[string]any{
			"denied": len(res.denials), "denials": res.denials,
		})
	}
	if res.fatalErr != nil {
		return s.failUnrecoverable(task, info, res.fatalErr.Error(), "fatal", map[string]any{
			"error": res.fatalErr.Error(), "provider": info.provider, "model": info.model,
		}, "task "+task.Spec.Key+": "+res.fatalErr.Error())
	}
	if handled, err := s.checkReleaseVerification(ctx, task, info, res); handled {
		return err
	}
	if res.canceled {
		return context.Canceled
	}
	if violations := tamperViolations(res); len(violations) > 0 {
		return s.policyViolation(ctx, task, info, violations)
	}
	if res.perr != nil {
		info.providerErr = res.perr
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
	switch {
	case task.Spec.Skill == "review" && result.Status == "CHANGES_REQUIRED":
		return s.processReviewChanges(ctx, task, info, resp, result)
	case task.Spec.Skill == "release" && result.Status == "READY":
		return s.processReleaseReady(ctx, task, info, resp, result)
	case task.Spec.Skill == "planning":
		return s.processPlan(ctx, task, info, resp, result)
	case task.Spec.Skill == "architecture" && task.Spec.Key == "architecture":
		return s.processDesign(ctx, task, info, resp, result)
	}
	if task.Spec.Mutating {
		return s.processMutatingResult(ctx, task, info, resp, result)
	}
	return s.processReadOnlyResult(ctx, task, info, resp, result)
}

func (s *session) processReviewChanges(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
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
		"provider": resp.Provider, "model": resp.Model, "duration_ms": resp.Duration, "artifacts": len(result.Artifacts), "review_independent": info.reviewIndependent,
	})
	feedback := result.Summary + "\n" + strings.Join(result.Findings, "\n")
	var reusable []state.TaskState
	// Another review's verdict may fault tasks this one did not name.
	if s.unsettledReviews <= 1 {
		reusable = s.reuseCandidates(result.AffectedTasks)
	}
	return s.triggerReplan(ctx, info, "review_changes_required", feedback, reusable)
}

func (s *session) processReleaseReady(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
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
	return s.approvalGate(ctx, task, info, state.ApprovalRelease, subject, summary)
}

func (s *session) processPlan(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
	err := ValidatePlan(result.Tasks, s.e.policy(), s.e.Target.PlanningConstraints)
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
	reused, err := s.reusableIn(result.Tasks)
	if err != nil {
		return err
	}
	if len(reused) > 0 {
		summary += "\nCompleted tasks reused without rerunning: " + strings.Join(slices.Sorted(maps.Keys(reused)), ", ")
	}
	return s.approvalGate(ctx, task, info, state.ApprovalPlan, subject, summary)
}

func (s *session) processDesign(ctx context.Context, task *state.TaskState, info attemptInfo, resp *provider.Response, result skill.Result) error {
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
	return s.approvalGate(ctx, task, info, state.ApprovalDesign, task.LastArtifactHash, summary)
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
	return s.failUnrecoverable(task, info, "read-only integrity violation", "policy_violation",
		map[string]any{"reason": "read-only task changed files"},
		"policy violation: read-only task "+task.Spec.Key+" changed files")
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
	if s.approvalPolicy().requiresHumanApproval(state.ApprovalTask, task) {
		summary := fmt.Sprintf("Approve read-only task %q result (plan revision %d): %s", task.Spec.Key, s.st.PlanRevision, result.Summary)
		return s.approvalGate(ctx, task, info, state.ApprovalTask, task.LastArtifactHash, summary)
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
	if task.Spec.Skill == "review" {
		detail["review_independent"] = info.reviewIndependent
		if _, ok := detail["duration_ms"]; !ok {
			detail["duration_ms"] = info.durationMS
		}
	}
	for k, v := range extra {
		detail[k] = v
	}
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskCompleted, outcome, info.origin, detail)
	if upstreamChanged {
		return s.triggerReplan(ctx, info, "upstream_"+task.Spec.Key+"_changed", fmt.Sprintf("Upstream artifact %q changed after rerun (old %s, new %s).", task.Spec.Key, s.st.PlanUpstream[task.Spec.Key], task.LastArtifactHash), nil)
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
		return s.verificationFailed(ctx, task, info, "format", formatCmd, "format", fres, ferr)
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
		return s.verificationFailed(ctx, task, info, "verify", verifyCmd, verifyCmd, vres, verr)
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
	changed, conflicts, strict, err := s.checkSourceState()
	if err != nil {
		return err
	}
	if strict || len(conflicts) > 0 {
		detail := map[string]any{
			"violations": []workspace.PolicyViolation{{Kind: "source_repository_changed", Detail: "source repository changed during task execution"}},
		}
		if len(conflicts) > 0 {
			detail["conflicting_paths"] = conflicts
		}
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", info.origin, detail)
		_ = s.rollbackWorkspace(task, info.attempt, info.origin, "source_repository_changed")
		reasonDetail := map[string]any{"reason": "source repository changed"}
		if len(conflicts) > 0 {
			reasonDetail["conflicting_paths"] = conflicts
		}
		return s.failUnrecoverable(task, info, "source repository changed", "policy_violation",
			reasonDetail,
			"policy violation: source repository changed during task "+task.Spec.Key)
	}
	if len(changed) > 0 {
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "source_diverged", info.origin, map[string]any{
			"changed_paths": changed,
		})
	}
	if err := s.storeTaskResult(task, resp, result, info.attempt); err != nil {
		return err
	}
	// Fingerprint what was verified, not what is configured after an approval wait.
	hash, err := s.inputHash(task.Spec)
	if err != nil {
		return err
	}
	task.InputHash = hash
	if err := s.save(); err != nil {
		return err
	}
	policy := s.approvalPolicy()
	if policy.requiresHumanApproval(state.ApprovalTask, task) {
		if task.Spec.HighImpact && len(diff) == 0 && policy.allowsEmptyDiffSkip() {
			s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventApproval, "skipped", "", map[string]any{
				"kind": state.ApprovalTask, "revision": s.st.PlanRevision, "reason": "empty_diff", "policy": policy.String(),
			})
		} else {
			label := "mutating task"
			if task.Spec.HighImpact {
				label = "high-impact mutating task"
			}
			subject := workspace.DiffHash(diff)
			summary := fmt.Sprintf("Approve %s %q staged diff (sha256 %s, plan revision %d).", label, task.Spec.Key, subject, s.st.PlanRevision)
			return s.approvalGate(ctx, task, info, state.ApprovalTask, subject, summary)
		}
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
	return s.failUnrecoverable(task, info, "policy violation", "policy_violation",
		map[string]any{"violations": violations},
		"policy violation in task "+task.Spec.Key+": "+describeViolations(violations))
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

func (s *session) triggerReplan(ctx context.Context, info attemptInfo, reason, feedback string, reusable []state.TaskState) error {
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
	s.st.ReusableTasks = reusable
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
	if kind != provider.ErrPolicy {
		feedback += deniedEditsNote(info.denials)
	}
	task.LastError = feedback
	task.Feedback = append(task.Feedback, feedback)
	if len(task.Feedback) > 6 {
		task.Feedback = task.Feedback[len(task.Feedback)-6:]
	}
	switch kind {
	case provider.ErrTimeout, provider.ErrUnavailable, provider.ErrQuota:
		// Eligible provider failures may cool down and fall back.
	default:
		task.NonFallbackable = true
	}
	now := s.now()
	cooldown := s.applyProviderCooldown(info, kind, now)
	if kind == "policy" {
		detail := map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		}
		addReviewDetail(task, info, detail)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventPolicy, "violation", origin, detail)
		task.Status = state.TaskFailed
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, "policy", origin, detail)
		return s.failWorkflow("provider policy failure in task " + task.Spec.Key + ": " + feedback)
	}
	if cooldown.applied {
		s.emitCooldown(task.Spec.Key, info, kind, cooldown, origin)
	}
	terminal := func() error {
		task.Status = state.TaskFailed
		task.LastError = feedback
		detail := map[string]any{
			"reason": feedback, "provider": info.provider, "model": info.model,
		}
		cooldown.addTo(detail, kind)
		addReviewDetail(task, info, detail)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventTaskFailed, kind, origin, detail)
		return s.failWorkflow(fmt.Sprintf("task %s failed after %d attempt(s): %s", task.Spec.Key, task.Attempts, kind))
	}
	eligible := provider.FallbackEligibleKind(kind) && task.Spec.Skill != "review"
	canFallback := eligible && !task.NonFallbackable && !task.FallbackUsed && s.st.FallbackEnabled
	scheduleFallback := func(timing string) error {
		route, rerr := s.e.routeFor(s.st, task.Spec)
		if rerr != nil || route.Fallback == "" {
			return terminal()
		}
		task.FallbackUsed = true
		next := task.Attempts + 1
		fromProvider, fromModel := s.e.attemptIdentity(s.st, route.Primary)
		toProvider, toModel := s.e.attemptIdentity(s.st, route.Fallback)
		detail := map[string]any{
			"from": route.Primary, "to": route.Fallback,
			"from_provider": fromProvider, "from_model": fromModel,
			"provider": toProvider, "model": toModel,
			"to_provider": toProvider, "to_model": toModel,
			"reason": kind, "attempt_next": next,
			"timing": timing,
		}
		cooldown.addTo(detail, kind)
		s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventFallback, "scheduled", origin, detail)
		s.startRecovery(task, "fallback", kind)
		task.Status = state.TaskPending
		task.LastError = ""
		return s.save()
	}
	if task.FallbackUsed && task.Attempts > task.Spec.MaxAttempts {
		return terminal()
	}
	if task.Attempts >= task.Spec.MaxAttempts {
		if canFallback {
			return scheduleFallback("primary_exhausted")
		}
		return terminal()
	}
	if task.FallbackUsed {
		return terminal()
	}
	if cooldown.capped && canFallback {
		return scheduleFallback("cooldown_exceeded")
	}
	detail := map[string]any{
		"reason": kind, "attempt_next": task.Attempts + 1, "feedback": feedback,
		"provider": info.provider, "model": info.model,
	}
	cooldown.addTo(detail, kind)
	addReviewDetail(task, info, detail)
	s.emit(state.ActorEngine, task.Spec.Key, info.attempt, state.EventRetry, "scheduled", origin, detail)
	s.startRecovery(task, "retry", kind)
	task.Status = state.TaskPending
	task.LastError = ""
	return s.save()
}

// deniedEditsNote tells a retry which edits the provider refused.
func deniedEditsNote(denials []provider.PermissionDenial) string {
	var paths []string
	for _, d := range denials {
		if d.Recoverable && len(paths) < 5 {
			paths = append(paths, d.String())
		}
	}
	if len(paths) == 0 {
		return ""
	}
	return "\nDenied by the write scope, nothing changed: " + strings.Join(paths, "; ") + ". Stay inside the declared write scope and report other needed changes in findings."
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

// emitUsage records only what the provider reported. Cost is "reported" when the
// provider gave one, "estimated" when configured rates price the reported
// tokens, and otherwise "unavailable"; nothing is invented. The usage is
// attributed to the provider and model that ran this attempt, which differs
// from the primary after a fallback.
func (s *session) emitUsage(taskKey string, info attemptInfo, res attemptResult) {
	u := res.usage
	provName, model := info.provider, info.model
	if res.provider != "" {
		provName = res.provider
	}
	if res.model != "" {
		model = res.model
	}
	if u.Mixed {
		model = provider.UsageModelMixed // never charge other models' tokens to the selected one
	}
	detail := map[string]any{"provider": provName, "model": model, "plan_revision": info.revision, "usage_source": u.Source, "cost_kind": "unavailable"}
	if u.ID != "" {
		detail["usage_id"] = u.ID
	}
	for key, v := range map[string]*int64{
		"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens,
		"cache_creation_input_tokens": u.CacheCreationInputTokens, "cache_read_input_tokens": u.CacheReadInputTokens,
	} {
		if v != nil {
			detail[key] = *v
		}
	}
	if u.CostUSD != nil {
		detail["cost_usd"], detail["cost_kind"] = *u.CostUSD, "reported"
	} else if cost, ok := s.e.Config.EstimateCost(model, *u); ok {
		detail["cost_usd"], detail["cost_kind"], detail["pricing_model"] = cost, "estimated", model
	}
	s.emit(state.ActorEngine, taskKey, info.attempt, state.EventUsage, "reported", info.origin, detail)
}
