package state

import (
	"fmt"
	"strings"
	"unicode"
)

// reportTextLimit bounds free text copied from state (request, summaries, errors).
const reportTextLimit = 300

// Report is a portable per-workflow summary built only from state.json and
// events.jsonl. Artifact contents, prompts, provider output, verification
// output, approval feedback and clarification text are never copied; artifacts
// are referenced by relative path, size and SHA-256 digest.
type Report struct {
	Workflow     ReportWorkflow     `json:"workflow"`
	Requirements ReportRequirements `json:"requirements"`
	Tasks        []ReportTask       `json:"tasks"`
	Approvals    []ReportApproval   `json:"approvals"`
	Verification ReportVerification `json:"verification"`
	Outcome      ReportOutcome      `json:"outcome"`
	Metrics      ReportMetrics      `json:"metrics"`
	Limitations  []string           `json:"limitations"`
}

type ReportWorkflow struct {
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	Status       string `json:"status"`
	Origin       string `json:"origin"`
	PlanRevision int    `json:"plan_revision"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	Issue        string `json:"issue,omitempty"`
}

// ReportRequirements pairs the (truncated, redacted) request with the outcome
// of the requirements task; tasks list the plan items that implement it.
type ReportRequirements struct {
	Request string `json:"request"`
	Status  string `json:"status,omitempty"`
	Summary string `json:"summary,omitempty"`
}

type ReportTask struct {
	Key          string           `json:"key"`
	Title        string           `json:"title"`
	Skill        string           `json:"skill"`
	Revision     int              `json:"plan_revision"`
	DependsOn    []string         `json:"depends_on,omitempty"`
	Status       string           `json:"status"`
	ResultStatus string           `json:"result_status,omitempty"`
	Attempts     int              `json:"attempts"`
	Origin       string           `json:"origin,omitempty"`
	Provider     string           `json:"provider,omitempty"`
	Model        string           `json:"model,omitempty"`
	Summary      string           `json:"summary,omitempty"`
	Error        string           `json:"error,omitempty"`
	Findings     int              `json:"findings,omitempty"`
	Artifacts    []ReportArtifact `json:"artifacts,omitempty"`
}

type ReportArtifact struct {
	Name    string `json:"name"`
	Attempt int    `json:"attempt"`
	Path    string `json:"path"`
	Digest  string `json:"digest"`
	Size    int64  `json:"size"`
}

type ReportApproval struct {
	Kind        string `json:"kind"`
	Task        string `json:"task,omitempty"`
	Revision    int    `json:"revision"`
	Decision    string `json:"decision"`
	Actor       string `json:"actor"`
	Policy      string `json:"policy,omitempty"`
	SubjectHash string `json:"subject_hash"`
	At          string `json:"at"`
}

type ReportVerification struct {
	Passed           int `json:"passed"`
	Failed           int `json:"failed"`
	PolicyViolations int `json:"policy_violations"`
	// AttemptsWithDenials counts attempts in which the provider refused a tool call.
	AttemptsWithDenials int `json:"attempts_with_permission_denials"`
}

type ReportOutcome struct {
	Status         string `json:"status"`
	TasksCompleted int    `json:"tasks_completed"`
	TasksFailed    int    `json:"tasks_failed"`
	TasksOther     int    `json:"tasks_not_finished"`
	Pending        string `json:"pending,omitempty"`
}

// ReportMetrics reuses ComputeMetrics for the single workflow so the report and
// `detent metrics` cannot disagree.
type ReportMetrics struct {
	WorkflowSummary
	EndToEndLatencySeconds *float64 `json:"end_to_end_latency_seconds"`
	ActiveLatencySeconds   *float64 `json:"active_latency_seconds"`
	ProviderSeconds        float64  `json:"provider_seconds"`
	VerificationSeconds    float64  `json:"verification_seconds"`
}

// escapeControl makes terminal control and bidirectional formatting characters
// visible as \uXXXX so a report cannot drive the operator's terminal.
func escapeControl(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Bidi_Control, r) {
			fmt.Fprintf(&b, "\\u%04X", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func cleanKeys(in map[string]int, clean func(string) string) map[string]int {
	if in == nil {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[clean(k)] += v
	}
	return out
}

// cleanUsageKeys sanitizes the provider/model keys, merging groups whose cleaned
// keys collide.
func cleanUsageKeys(in map[string]*UsageTotals, clean func(string) string) map[string]*UsageTotals {
	if in == nil {
		return nil
	}
	out := make(map[string]*UsageTotals, len(in))
	for k, v := range in {
		k = clean(k)
		if out[k] == nil {
			out[k] = &UsageTotals{}
		}
		out[k].add(*v)
	}
	return out
}

// BuildReport derives the report. redact is applied to every free-text field
// before it is truncated.
func BuildReport(st *State, events []Event, redact func(string) string) Report {
	text := func(s string) string {
		r := []rune(escapeControl(redact(s)))
		if len(r) > reportTextLimit {
			r = append(r[:reportTextLimit], '…')
		}
		return string(r)
	}
	scoped := make([]Event, len(events))
	for i, e := range events {
		e.Workflow = st.ID // ComputeMetrics groups by workflow
		scoped[i] = e
	}
	m := ComputeMetrics(scoped)
	rep := Report{
		Workflow: ReportWorkflow{
			ID: st.ID, Name: text(st.Name), Status: string(st.Status), Origin: st.Origin, PlanRevision: st.PlanRevision,
			CreatedAt: st.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), UpdatedAt: st.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
		},
		Requirements: ReportRequirements{Request: text(st.Request)},
		Tasks:        []ReportTask{},
		Approvals:    []ReportApproval{},
		Outcome:      ReportOutcome{Status: string(st.Status)},
		Metrics: ReportMetrics{
			EndToEndLatencySeconds: m.EndToEndLatencySeconds, ActiveLatencySeconds: m.ActiveLatencySeconds,
			ProviderSeconds: m.ProviderSeconds, VerificationSeconds: m.VerificationSeconds,
		},
	}
	if len(m.WorkflowDetails) > 0 {
		ws := m.WorkflowDetails[0]
		// Name and the provider/model keys come straight from event details.
		ws.Name = rep.Workflow.Name
		ws.Providers, ws.Models = cleanKeys(ws.Providers, text), cleanKeys(ws.Models, text)
		ws.Usage.ByProviderModel = cleanUsageKeys(ws.Usage.ByProviderModel, text)
		rep.Metrics.WorkflowSummary = ws
	}
	if st.Issue != nil {
		rep.Workflow.Issue = st.Issue.RefString()
	}
	if req := st.Task("requirements"); req != nil {
		rep.Requirements.Status, rep.Requirements.Summary = string(req.Status), text(req.Summary)
	}
	for _, t := range st.Tasks {
		rt := ReportTask{
			Key: t.Spec.Key, Title: text(t.Spec.Title), Skill: t.Spec.Skill, Revision: t.Revision, DependsOn: t.Spec.DependsOn,
			Status: string(t.Status), ResultStatus: t.ResultStatus, Attempts: t.Attempts, Origin: t.Origin,
			Provider: t.Provider, Model: t.Model, Summary: text(t.Summary), Error: text(t.LastError), Findings: len(t.Findings),
		}
		// Reused tasks advance their revision without rewriting artifacts, so
		// resolve across revisions up to the task's own.
		for _, a := range st.LatestArtifacts(t.Spec.Key, t.Revision) {
			rt.Artifacts = append(rt.Artifacts, ReportArtifact{Name: a.Name, Attempt: a.Attempt, Path: a.Path, Digest: a.Digest, Size: a.Size})
		}
		rep.Tasks = append(rep.Tasks, rt)
		switch t.Status {
		case TaskDone:
			rep.Outcome.TasksCompleted++
		case TaskFailed:
			rep.Outcome.TasksFailed++
		default:
			rep.Outcome.TasksOther++
		}
	}
	for _, a := range st.Approvals {
		rep.Approvals = append(rep.Approvals, ReportApproval{
			Kind: a.Kind, Task: a.Task, Revision: a.Revision, Decision: a.Decision, Actor: a.Actor, Policy: a.Policy,
			SubjectHash: a.SubjectHash, At: a.At.UTC().Format("2006-01-02T15:04:05Z"),
		})
	}
	if st.Pending != nil {
		rep.Outcome.Pending = st.Pending.Kind
	}
	for _, e := range events {
		switch {
		case e.Type == EventVerification && e.Outcome == "passed":
			rep.Verification.Passed++
		case e.Type == EventVerification && e.Outcome == "failed":
			rep.Verification.Failed++
		case e.Type == EventPolicy && e.Outcome == "violation":
			rep.Verification.PolicyViolations++
		case e.Type == EventPolicy && e.Outcome == "permission_denied":
			rep.Verification.AttemptsWithDenials++
		}
	}
	rep.Limitations = reportLimitations(st, rep, events)
	return rep
}

func reportLimitations(st *State, rep Report, events []Event) []string {
	out := []string{
		"Requirements are not structured identifiers: the mapping is the request, the requirements task result, and the plan tasks with their dependencies.",
		"Free text is redacted and truncated; artifact contents and provider output are referenced by path and digest only, and the digests are local audit data, not WORM storage.",
	}
	if st.Origin != OriginRealProvider {
		out = append(out, fmt.Sprintf("Origin is %s: this run is not real agent execution.", st.Origin))
	}
	if st.Status != StatusCompleted {
		out = append(out, fmt.Sprintf("Workflow status is %s: results are partial.", st.Status))
	}
	if len(events) == 0 {
		out = append(out, "No events were recorded: metrics are empty.")
	}
	if rep.Metrics.OperatorWait.Approval.Open+rep.Metrics.OperatorWait.Clarification.Open > 0 {
		out = append(out, "An approval or clarification wait is still open and adds no time to the totals.")
	}
	for _, t := range st.Tasks {
		if t.Spec.Skill == "review" && t.ReviewIndependent != nil && !*t.ReviewIndependent {
			out = append(out, "At least one review used the implementation provider and is not independent.")
			break
		}
	}
	return out
}

// markdownEscaper neutralizes Markdown syntax, HTML and bare-URL autolinks so
// recorded text renders as plain text. Backslash is handled in the same pass.
var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "!", `\!`,
	"#", `\#`, "|", `\|`, "~", `\~`, "&", "&amp;", "<", "&lt;", ">", "&gt;",
	"://", `:\/\/`, "www.", `www\.`, "\n", " ", "\r", " ",
)

// RenderMarkdown formats a report. Every dynamic value goes through cell, which
// also escapes control characters, so no recorded text can inject markup.
func RenderMarkdown(r Report) string {
	var b strings.Builder
	cell := func(v any) string { return markdownEscaper.Replace(escapeControl(fmt.Sprint(v))) }
	fmt.Fprintf(&b, "# Workflow report: %s\n\n", cell(r.Workflow.ID))
	fmt.Fprintf(&b, "- Name: %s\n- Status: %s\n- Origin: %s\n- Plan revision: %s\n- Created: %s\n- Updated: %s\n",
		cell(r.Workflow.Name), cell(r.Workflow.Status), cell(r.Workflow.Origin), cell(r.Workflow.PlanRevision), cell(r.Workflow.CreatedAt), cell(r.Workflow.UpdatedAt))
	if r.Workflow.Issue != "" {
		fmt.Fprintf(&b, "- Issue: %s\n", cell(r.Workflow.Issue))
	}
	fmt.Fprintf(&b, "\n## Requirements\n\nRequest: %s\n\nRequirements task: %s %s\n", cell(r.Requirements.Request), cell(r.Requirements.Status), cell(r.Requirements.Summary))
	b.WriteString("\n## Tasks\n\n| Task | Skill | Rev | Depends on | Status | Result | Attempts | Origin | Provider/model | Artifacts |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, t := range r.Tasks {
		var refs []string
		for _, a := range t.Artifacts {
			refs = append(refs, fmt.Sprintf("%s (a%d, %d B, %s)", a.Path, a.Attempt, a.Size, a.Digest))
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", cell(t.Key), cell(t.Skill), cell(t.Revision),
			cell(strings.Join(t.DependsOn, ", ")), cell(t.Status), cell(t.ResultStatus), cell(t.Attempts), cell(t.Origin), cell(t.Provider+"/"+t.Model), cell(strings.Join(refs, "; ")))
	}
	b.WriteString("\n## Approvals\n\n")
	if len(r.Approvals) == 0 {
		b.WriteString("None recorded.\n")
	}
	for _, a := range r.Approvals {
		fmt.Fprintf(&b, "- %s %s r%s %s by %s (policy %s) at %s, subject %s\n", cell(a.Kind), cell(a.Task), cell(a.Revision), cell(a.Decision), cell(a.Actor), cell(a.Policy), cell(a.At), cell(a.SubjectHash))
	}
	fmt.Fprintf(&b, "\n## Verification\n\nPassed: %s, failed: %s, policy violations: %s, attempts with permission denials: %s\n", cell(r.Verification.Passed), cell(r.Verification.Failed), cell(r.Verification.PolicyViolations), cell(r.Verification.AttemptsWithDenials))
	fmt.Fprintf(&b, "\n## Outcome\n\nStatus %s: %s tasks completed, %s failed, %s not finished.", cell(r.Outcome.Status), cell(r.Outcome.TasksCompleted), cell(r.Outcome.TasksFailed), cell(r.Outcome.TasksOther))
	if r.Outcome.Pending != "" {
		fmt.Fprintf(&b, " Waiting on %s.", cell(r.Outcome.Pending))
	}
	m := r.Metrics
	fmt.Fprintf(&b, "\n\n## Metrics (derived from events)\n\n- Attempts: %s, retries: %s, fallbacks: %s, rollbacks: %s\n", cell(m.Attempts), cell(m.Retries), cell(m.Fallbacks), cell(m.Rollbacks))
	fmt.Fprintf(&b, "- Attempts by origin: %s\n", cell(m.Origins))
	fmt.Fprintf(&b, "- Provider seconds: %.3f, verification seconds: %.3f\n", m.ProviderSeconds, m.VerificationSeconds)
	if m.EndToEndLatencySeconds != nil && m.ActiveLatencySeconds != nil {
		fmt.Fprintf(&b, "- End-to-end seconds: %.3f, active seconds: %.3f\n", *m.EndToEndLatencySeconds, *m.ActiveLatencySeconds)
	}
	fmt.Fprintf(&b, "- Operator wait: %.3f s (%d open)\n- Parallelism: peak %d, task seconds %.3f, busy seconds %.3f (estimates labeled in `detent metrics`)\n",
		m.OperatorWait.TotalSeconds, m.OperatorWait.Approval.Open+m.OperatorWait.Clarification.Open, m.Parallelism.PeakConcurrency, m.Parallelism.TaskSeconds, m.Parallelism.BusySeconds)
	b.WriteString("\n## Limitations\n\n")
	for _, l := range r.Limitations {
		fmt.Fprintf(&b, "- %s\n", cell(l))
	}
	return b.String()
}
