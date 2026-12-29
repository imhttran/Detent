package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

func writeControlledVerifyMarker(wsDir string, scope []string) error {
	if len(scope) == 0 {
		return nil
	}
	entry := scope[0]
	var full string
	if strings.HasSuffix(entry, "/") {
		full = filepath.Join(wsDir, filepath.FromSlash(entry), "controlled-fault-verify-fail.txt")
	} else {
		full = filepath.Join(wsDir, filepath.FromSlash(entry))
	}
	if err := workspace.EnsureWithin(wsDir, full); err != nil {
		return err
	}
	if st, err := os.Stat(full); err == nil && st.IsDir() {
		full = filepath.Join(full, "controlled-fault-verify-fail.txt")
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	content := []byte("controlled fault injection: verify_fail marker\n")
	if existing, err := os.ReadFile(full); err == nil {
		content = append(existing, []byte("\n<!-- controlled fault injection: verify_fail -->\n")...)
	}
	return os.WriteFile(full, content, 0o644)
}

func syntheticResult(status, summary string, findings []string) skill.Result {
	if findings == nil {
		findings = []string{}
	}
	return skill.Result{
		Status:        status,
		Summary:       summary,
		Artifacts:     []skill.ArtifactContent{},
		Findings:      findings,
		OpenQuestions: []string{},
		Tasks:         []state.TaskSpec{},
	}
}

func (s *session) executeAttempt(ctx context.Context, info attemptInfo, spec state.TaskSpec) (res attemptResult) {
	res = attemptResult{provider: info.provider, model: info.model}
	defer func() { res.finishedAt = s.now() }()
	if ctx.Err() != nil {
		res.canceled = true
		return res
	}
	controlled := func(sr skill.Result) attemptResult {
		res.resp = &provider.Response{Result: sr, Provider: "controlled_fault", Model: "controlled_fault", Profile: info.profile, Duration: 0}
		res.provider = "controlled_fault"
		res.model = "controlled_fault"
		return res
	}
	if info.fault != "" {
		switch info.fault {
		case "timeout":
			res.perr = &provider.Error{Kind: provider.ErrTimeout, Message: "controlled fault: provider timeout injected"}
			return res
		case "invalid_output":
			res.perr = &provider.Error{Kind: provider.ErrInvalidOutput, Message: "controlled fault: invalid provider output injected"}
			return res
		case "verify_fail":
			if spec.Mutating {
				if err := writeControlledVerifyMarker(s.ws.Dir, spec.WriteScope); err != nil {
					res.fatalErr = fmt.Errorf("inject verify_fail marker: %w", err)
					return res
				}
			}
			return controlled(syntheticResult("COMPLETED", "controlled fault: verification failure injected", nil))
		case "out_of_scope":
			marker := "controlled-fault-out-of-scope.txt"
			full := filepath.Join(s.ws.Dir, marker)
			if err := os.WriteFile(full, []byte("controlled fault injection: out-of-scope edit\n"), 0o644); err != nil {
				res.fatalErr = fmt.Errorf("inject out-of-scope edit: %w", err)
				return res
			}
			return controlled(syntheticResult("COMPLETED", "controlled fault: out-of-scope edit injected", nil))
		case "changes_required":
			return controlled(syntheticResult("CHANGES_REQUIRED", "controlled fault: review requested changes", []string{"BLOCKING: controlled fault injection requested review changes"}))
		default:
			res.fatalErr = fmt.Errorf("unknown injected fault %q", info.fault)
			return res
		}
	}
	// The plan was checked against these scopes, but a resume can load a
	// narrower configuration; never let the provider write beyond it.
	for _, entry := range spec.WriteScope {
		if !workspace.ScopeAuthorized(entry, s.e.policy().AuthorizedWriteScopes) {
			res.perr = provider.NewError(provider.ErrPolicy, "write scope %q is outside authorized_write_scopes; provider not launched", entry)
			return res
		}
	}
	var releaseCheck string
	if spec.Skill == "release" {
		vr, verr := s.verifier.VerifyAll(ctx)
		if ctx.Err() != nil || vr.Canceled {
			res.canceled = true
			return res
		}
		res.releaseVerify = &vr
		res.releaseErr = verr
		if verr != nil || vr.TimedOut || vr.ExitCode != 0 {
			return res
		}
		releaseCheck = s.formatReleaseCheck(vr)
	}
	task := s.st.Task(info.key)
	if task == nil {
		res.fatalErr = fmt.Errorf("task %s disappeared", info.key)
		return res
	}
	taskCopy := *task
	var promptReport PromptReport
	prompt, err := BuildPrompt(PromptOptions{
		Report:                &promptReport,
		Root:                  s.e.skillsRoot(),
		Workspace:             s.ws,
		Store:                 s.store,
		State:                 s.st,
		Task:                  &taskCopy,
		ReleaseCheck:          releaseCheck,
		ProtectedPaths:        s.e.policy().ProtectedPaths(),
		AuthorizedWriteScopes: s.e.Target.AuthorizedWriteScopes,
		PlanningConstraints:   s.e.Target.PlanningConstraints,
	})
	if err != nil {
		res.fatalErr = err
		return res
	}
	res.prompt = &promptReport
	// Last step before launch: everything above may have run workspace code.
	if res.planted, err = s.ws.RemovePlantedSettings(); err != nil {
		res.fatalErr = err
		return res
	}
	if len(res.planted) > 0 {
		return res
	}
	if info.cooldownWait > 0 {
		if err := s.e.sleep(ctx, info.cooldownWait); err != nil || ctx.Err() != nil {
			res.canceled = true
			return res
		}
	}
	resp, perr := s.prov.RunTask(ctx, provider.Request{
		TaskKey:       spec.Key,
		Skill:         spec.Skill,
		Prompt:        prompt,
		WorkspaceDir:  s.ws.Dir,
		WorkRoot:      s.store.Dir(),
		OutputDir:     s.store.ProviderDir(),
		Attempt:       info.attempt,
		Revision:      info.revision,
		Mutating:      spec.Mutating,
		Profile:       info.profile,
		ModelOverride: info.modelOverride,

		WriteScope:     spec.WriteScope,
		ProtectedPaths: s.e.policy().ProtectedPaths(),
	})
	res.duration = resp.Duration
	res.usage = resp.Usage
	res.denials = resp.PermissionDenials
	if resp.Provider != "" {
		res.provider = resp.Provider
	}
	if resp.Model != "" {
		res.model = resp.Model
	}
	if spec.Mutating {
		// Whatever the outcome: new ignore rules would hide files from every gate.
		if res.ignoreRules, err = s.ws.RemoveNewIgnoreRules(s.st.IgnoreBefore); err != nil {
			res.fatalErr = err
			return res
		}
	}
	if ctx.Err() != nil || errors.Is(perr, context.Canceled) {
		res.canceled = true
		return res
	}
	if perr != nil {
		var pe *provider.Error
		if errors.As(perr, &pe) {
			pe.Message = provider.RedactSecrets(pe.Message)
			res.perr = pe
			return res
		}
		res.perr = &provider.Error{Kind: provider.ErrProvider, Message: provider.RedactSecrets(perr.Error())}
		return res
	}
	respCopy := resp
	res.resp = &respCopy
	return res
}

func (s *session) sanitizeWorkspaceText(text string) string {
	text = strings.ReplaceAll(text, s.ws.Dir, "<workspace>")
	text = strings.ReplaceAll(text, s.ws.CacheDir, "<cache>")
	if resolved, err := filepath.EvalSymlinks(s.ws.Dir); err == nil && resolved != s.ws.Dir {
		text = strings.ReplaceAll(text, resolved, "<workspace>")
	}
	if resolved, err := filepath.EvalSymlinks(s.ws.CacheDir); err == nil && resolved != s.ws.CacheDir {
		text = strings.ReplaceAll(text, resolved, "<cache>")
	}
	return text
}

func boundedTail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return "[... earlier output truncated; showing last " + fmt.Sprintf("%d", limit) + " bytes ...]\n" + s[len(s)-limit:]
}

func (s *session) formatReleaseCheck(vr workspace.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "verification command exit code: %d (timed_out=%v, duration_ms=%d)\n\n", vr.ExitCode, vr.TimedOut, vr.Duration.Milliseconds())
	fmt.Fprintf(&b, "verification command stdout (bounded):\n%s\n\n", provider.RedactSecrets(s.sanitizeWorkspaceText(boundedTail(vr.Stdout, 12000))))
	fmt.Fprintf(&b, "verification command stderr (bounded):\n%s\n\n", provider.RedactSecrets(s.sanitizeWorkspaceText(boundedTail(vr.Stderr, 4000))))
	b.WriteString("Workspace verification reports (workspace-relative paths; readable inside the current workspace):\n")
	if len(s.e.Target.Reports) == 0 {
		b.WriteString("- none configured\n")
	} else {
		for _, report := range s.e.Target.Reports {
			fmt.Fprintf(&b, "- %s\n", report)
		}
	}
	b.WriteString("\nWorkspace boundary: only files under the current working directory (the workspace) are accessible. Host runtime paths such as var/workflows, var/workspaces, and var/cache are outside the workspace and intentionally denied by Claude Code confinement; do not attempt to Read, Grep, Glob, list, or edit them. Base release conclusions on this evidence and on files inside the workspace.\n\n")
	b.WriteString("Recorded approvals:\n")
	if len(s.st.Approvals) == 0 {
		b.WriteString("- none\n")
	}
	for _, a := range s.st.Approvals {
		fmt.Fprintf(&b, "- kind=%s task=%s decision=%s revision=%d subject=%s feedback=%s at=%s\n", a.Kind, a.Task, a.Decision, a.Revision, a.SubjectHash, a.Feedback, a.At.Format(time.RFC3339))
	}
	return b.String()
}

func anyCanceled(results []attemptResult) bool {
	for _, r := range results {
		if r.canceled {
			return true
		}
	}
	return false
}
