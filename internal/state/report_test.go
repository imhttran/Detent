package state

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func reportFixture(status Status) (*State, []Event) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	st := NewState("wf1", "Build SECRET | <b>x</b>\nnext", "mock", OriginMock, t0)
	st.Status = status
	st.Tasks = []TaskState{
		{Spec: TaskSpec{Key: "requirements", Title: "Req", Skill: "requirements"}, Status: TaskDone, Attempts: 1, Revision: 1, Summary: "reqs SECRET", Origin: OriginMock},
		{Spec: TaskSpec{Key: "impl", Title: "Impl | x", Skill: "implementation", DependsOn: []string{"requirements"}}, Status: TaskDone, Attempts: 1, Revision: 1, Origin: OriginMock},
		{Spec: TaskSpec{Key: "test", Title: "Test", Skill: "testing", DependsOn: []string{"impl"}}, Status: TaskFailed, Attempts: 2, Revision: 1, LastError: "boom SECRET"},
	}
	st.Artifacts = []ArtifactRef{{Task: "impl", Name: "result.json", Revision: 1, Attempt: 1, Path: "artifacts/r1/impl/a1/result.json", Digest: "sha256:abc", Size: 7}}
	st.Approvals = []Approval{{Kind: ApprovalPlan, Revision: 1, Decision: DecisionApproved, Actor: ActorHuman, Feedback: "SECRET feedback", SubjectHash: "h", At: at(1)}}
	ev := []Event{
		{Seq: 1, Time: at(0), Type: EventWorkflowStarted, Origin: OriginMock},
		{Seq: 2, Time: at(1), Type: EventTaskStarted, Task: "impl", Attempt: 1, Origin: OriginMock},
		{Seq: 3, Time: at(5), Type: EventTaskCompleted, Task: "impl", Attempt: 1, Origin: OriginMock, Detail: map[string]any{"duration_ms": float64(4000)}},
		{Seq: 4, Time: at(6), Type: EventVerification, Task: "impl", Outcome: "passed"},
		{Seq: 5, Time: at(7), Type: EventVerification, Task: "test", Outcome: "failed", Detail: map[string]any{"output": "SECRET"}},
		{Seq: 6, Time: at(8), Type: EventPolicy, Outcome: "violation"},
	}
	switch status {
	case StatusCompleted:
		ev = append(ev, Event{Seq: 7, Time: at(10), Type: EventWorkflowCompleted})
	case StatusFailed:
		ev = append(ev, Event{Seq: 7, Time: at(10), Type: EventWorkflowFailed})
	}
	return st, ev
}

func TestBuildReport(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[REDACTED]") }
	for _, status := range []Status{StatusCompleted, StatusFailed, StatusStopped} {
		st, ev := reportFixture(status)
		// Names and providers recorded on events must be redacted too.
		ev[0].Detail = map[string]any{"name": "n-SECRET"}
		ev[1].Detail = map[string]any{"provider": "p-SECRET", "model": "m-SECRET"}
		ev = append(ev, Event{Seq: 20, Time: ev[0].Time, Type: EventUsage, Task: "impl", Attempt: 1, Detail: map[string]any{
			"provider": "p-SECRET", "model": "m-SECRET\u202e", "input_tokens": float64(5), "cost_kind": "unavailable",
		}}, Event{Seq: 21, Time: ev[0].Time, Type: EventPolicy, Task: "impl", Attempt: 1, Outcome: "permission_denied", Detail: map[string]any{"denied": float64(1)}})
		rep := BuildReport(st, ev, redact)
		data, _ := json.Marshal(rep)
		md := RenderMarkdown(rep)
		for name, out := range map[string]string{"json": string(data), "markdown": md} {
			if strings.Contains(out, "SECRET") {
				t.Fatalf("%s %s leaks secret: %s", status, name, out)
			}
		}
		if strings.Contains(md, "<b>") || strings.Contains(md, "Impl | x") {
			t.Fatalf("%s markdown not escaped: %s", status, md)
		}
		if rep.Outcome.Status != string(status) || rep.Outcome.TasksCompleted != 2 || rep.Outcome.TasksFailed != 1 || rep.Outcome.TasksOther != 0 {
			t.Fatalf("%s outcome = %+v", status, rep.Outcome)
		}
		if rep.Verification != (ReportVerification{Passed: 1, Failed: 1, PolicyViolations: 1, AttemptsWithDenials: 1}) {
			t.Fatalf("verification = %+v", rep.Verification)
		}
		if len(rep.Tasks[1].Artifacts) != 1 || rep.Tasks[1].Artifacts[0].Digest != "sha256:abc" || rep.Tasks[1].DependsOn[0] != "requirements" {
			t.Fatalf("task mapping = %+v", rep.Tasks[1])
		}
		if len(rep.Approvals) != 1 || strings.Contains(string(data), "feedback") {
			t.Fatalf("approvals = %+v", rep.Approvals)
		}
		// Same calculations as `detent metrics` for this workflow.
		want := ComputeMetrics(withWorkflow(ev, st.ID))
		if rep.Metrics.Attempts != want.TaskAttempts || rep.Metrics.ProviderSeconds != want.ProviderSeconds ||
			rep.Metrics.Parallelism.TaskSeconds != want.Parallelism.TaskSeconds || rep.Metrics.Origins[OriginMock] != 1 {
			t.Fatalf("metrics mismatch: %+v vs %+v", rep.Metrics, want)
		}
		partial := strings.Contains(strings.Join(rep.Limitations, " "), "partial")
		if partial != (status != StatusCompleted) || !strings.Contains(strings.Join(rep.Limitations, " "), "MOCK") {
			t.Fatalf("%s limitations = %v", status, rep.Limitations)
		}
	}
}

func withWorkflow(events []Event, id string) []Event {
	out := make([]Event, len(events))
	for i, e := range events {
		e.Workflow = id
		out[i] = e
	}
	return out
}

func TestReportIncludesReusedTaskArtifacts(t *testing.T) {
	st, ev := reportFixture(StatusCompleted)
	st.PlanRevision = 2
	st.Tasks[1].Revision = 2 // reused: revision advanced, artifact still stored under r1
	rep := BuildReport(st, ev, func(s string) string { return s })
	if got := rep.Tasks[1].Artifacts; len(got) != 1 || got[0].Path != "artifacts/r1/impl/a1/result.json" {
		t.Fatalf("reused task artifacts = %+v", got)
	}
}

func TestReportNeutralizesMarkupAndControl(t *testing.T) {
	st, ev := reportFixture(StatusCompleted)
	evil := "\x1b]52;c;AAAA\x07 \x1b[2K \u202e ![x](http://evil/p.png) [l](javascript:x) https://evil.example www.evil.example a\\|b `c` *d* # e"
	st.Request, st.Name, st.Tasks[0].Summary = evil, evil, evil
	rep := BuildReport(st, ev, func(s string) string { return s })
	for name, out := range map[string]string{"markdown": RenderMarkdown(rep), "json": mustJSON(t, rep)} {
		for _, bad := range []string{"\x1b", "\x07", "\u202e"} {
			if strings.Contains(out, bad) {
				t.Fatalf("%s contains control %q: %q", name, bad, out)
			}
		}
	}
	md := RenderMarkdown(rep)
	for _, bad := range []string{"![x](", "[l](", "https://", "www.evil", "`c`", "*d*", "<"} {
		if strings.Contains(md, bad) {
			t.Fatalf("markdown still active %q: %s", bad, md)
		}
	}
	if !strings.Contains(md, `\\u001B`) || !strings.Contains(md, `a\\\|b`) {
		t.Fatalf("expected visible escapes: %s", md)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
