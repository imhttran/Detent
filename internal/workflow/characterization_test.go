package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

// The golden traces pin the engine's observable behavior: the normalized event
// stream, a projection of state.json, and the returned errors of serial
// scenarios. They were generated before the issue #9 refactor and must not
// change with it. Regenerate deliberately with: go test ./internal/workflow -run TestGolden -update
var updateGolden = flag.Bool("update", false, "rewrite golden traces")

var (
	hexRun      = regexp.MustCompile(`[0-9a-f]{32,}`)
	runtimePath = regexp.MustCompile(`/(private/)?(var|tmp)/[^\s"',:)]*`)
)

type scn struct {
	t        *testing.T
	repo     string
	varRoot  string
	plan     []state.TaskSpec
	prov     *scriptedProvider
	fv       *fakeVerifier
	prompter *fakePrompter
	fallback bool
	faults   []state.FaultSpec
	request  string
	id       string
	steps    []string
}

func newScn(t *testing.T, plan []state.TaskSpec) *scn {
	t.Helper()
	s := &scn{t: t, repo: setupRepo(t), varRoot: t.TempDir(), plan: plan, fv: &fakeVerifier{}, prompter: &fakePrompter{interactive: true}}
	s.prov = &scriptedProvider{fn: standardHandler(plan)}
	return s
}

// wrap intercepts provider calls; return handled=false to defer to the standard handler.
func (s *scn) wrap(fn func(req provider.Request) (provider.Response, error, bool)) {
	std := standardHandler(s.plan)
	s.prov.fn = func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if resp, err, handled := fn(req); handled {
			return resp, err
		}
		return std(ctx, req)
	}
}

func (s *scn) engine() *Engine {
	return newTestEngine(s.t, s.repo, s.varRoot, s.prov, s.fv, s.prompter, s.fallback)
}

func (s *scn) run() (*state.State, error) {
	opts := mockRunOptions(s.varRoot, s.faults...)
	if s.request != "" {
		opts.Request = s.request
	}
	st, err := s.engine().Run(context.Background(), opts)
	return s.step("run", st, err)
}

func (s *scn) resume() (*state.State, error) {
	st, err := s.engine().Resume(context.Background(), s.id)
	return s.step("resume", st, err)
}

func (s *scn) step(label string, st *state.State, err error) (*state.State, error) {
	if st != nil {
		s.id = st.ID
	}
	s.steps = append(s.steps, fmt.Sprintf("%s: err=%v awaiting=%t stopped=%t", label, err, errors.Is(err, ErrAwaitingHuman), errors.Is(err, ErrStopped)))
	return st, err
}

type goldenTask struct {
	Key, Status, ResultStatus, Provider, Model, Origin, LastError, RecoveryID, ArtifactHash string
	Attempts, ClarificationRounds                                                           int
	FallbackUsed, NonFallbackable, Unrecoverable                                            bool
	Feedback                                                                                []string
}

type goldenState struct {
	Status                     state.Status
	ApprovalPolicy             string
	PlanRevision               int
	FallbackEnabled, WarmWait  bool
	Brownfield                 bool
	CandidatePlan              int
	PlanUpstream               map[string]string
	Tasks                      []goldenTask
	Approvals                  []state.Approval
	Clarifications             []state.Clarification
	Artifacts                  []string
	Pending                    *state.Pending
	Faults                     []state.FaultSpec
	IgnoreBefore, SourceFPSeen bool
}

func (s *scn) golden(name string) {
	s.t.Helper()
	st, err := state.NewStore(s.varRoot, s.id).Load()
	if err != nil {
		s.t.Fatal(err)
	}
	g := goldenState{
		Status: st.Status, ApprovalPolicy: st.ApprovalPolicy, PlanRevision: st.PlanRevision, FallbackEnabled: st.FallbackEnabled, WarmWait: st.WarmPending,
		Brownfield: st.Brownfield, CandidatePlan: len(st.CandidatePlan), PlanUpstream: st.PlanUpstream,
		Pending: st.Pending, Faults: st.Faults, IgnoreBefore: st.IgnoreBefore != nil, SourceFPSeen: st.SourceFingerprint != "",
	}
	for _, a := range st.Approvals {
		g.Approvals = append(g.Approvals, state.Approval{Kind: a.Kind, Task: a.Task, SubjectHash: a.SubjectHash, Revision: a.Revision, Decision: a.Decision, Feedback: a.Feedback, Actor: a.Actor, Policy: a.Policy})
	}
	for _, c := range st.Clarifications {
		g.Clarifications = append(g.Clarifications, state.Clarification{Task: c.Task, Revision: c.Revision, Round: c.Round, QuestionIDs: c.QuestionIDs, Questions: c.Questions, Answers: c.Answers, Actor: c.Actor})
	}
	for _, a := range st.Artifacts {
		g.Artifacts = append(g.Artifacts, fmt.Sprintf("%s/%s r%d a%d %s", a.Task, a.Name, a.Revision, a.Attempt, a.Digest))
	}
	for _, t := range st.Tasks {
		g.Tasks = append(g.Tasks, goldenTask{
			Key: t.Spec.Key, Status: string(t.Status), ResultStatus: t.ResultStatus, Provider: t.Provider, Model: t.Model, Origin: t.Origin,
			LastError: t.LastError, RecoveryID: t.RecoveryID, ArtifactHash: t.LastArtifactHash, Attempts: t.Attempts,
			ClarificationRounds: t.ClarificationRounds, FallbackUsed: t.FallbackUsed, NonFallbackable: t.NonFallbackable,
			Unrecoverable: t.Unrecoverable, Feedback: t.Feedback,
		})
	}
	var b strings.Builder
	b.WriteString(strings.Join(s.steps, "\n") + "\n--- events\n")
	for _, e := range readEvents(s.t, s.varRoot, s.id) {
		detail := map[string]any{}
		for k, v := range e.Detail {
			if !strings.Contains(k, "duration") {
				detail[k] = v
			}
		}
		raw, _ := json.Marshal(detail)
		fmt.Fprintf(&b, "%s task=%s attempt=%d %s/%s origin=%s %s\n", e.Actor, e.Task, e.Attempt, e.Type, e.Outcome, e.Origin, raw)
	}
	b.WriteString("--- state\n")
	raw, _ := json.MarshalIndent(g, "", " ")
	b.Write(raw)
	b.WriteString("\n")
	s.compare(name, b.String())
}

var promptBytes = regexp.MustCompile(`"bytes":\d+`)

func (s *scn) normalize(text string) string {
	for _, p := range []string{s.repo, s.varRoot} {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			text = strings.ReplaceAll(text, resolved, "<dir>")
		}
		text = strings.ReplaceAll(text, p, "<dir>")
	}
	text = strings.ReplaceAll(text, s.id, "<id>")
	text = runtimePath.ReplaceAllString(text, "<path>")
	// Prompt size follows skill text and workspace contents, not engine behavior.
	text = promptBytes.ReplaceAllString(text, `"bytes":"<n>"`)
	return hexRun.ReplaceAllString(text, "<hex>")
}

func (s *scn) compare(name, got string) {
	s.t.Helper()
	got = s.normalize(got)
	path := filepath.Join("testdata", "golden", name+".txt")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			s.t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		s.t.Fatalf("missing golden %s (run with -update): %v", path, err)
	}
	if string(want) != got {
		s.t.Fatalf("golden trace %s changed.\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

func failOnce(counter *int32, resp provider.Response, err error) func() (provider.Response, error, bool) {
	return func() (provider.Response, error, bool) {
		if atomic.AddInt32(counter, 1) == 1 {
			return resp, err, true
		}
		return provider.Response{}, nil, false
	}
}

func resultOf(status, summary string, questions ...string) skill.Result {
	r := okResult(summary)
	r.Status = status
	if questions != nil {
		r.OpenQuestions = questions
	}
	return r
}

func infraFailure() (workspace.Result, error) {
	return workspace.Result{ExitCode: 1, Stderr: "verification runner unavailable"}, nil
}

func plainFailure() (workspace.Result, error) {
	return workspace.Result{ExitCode: 1, Stderr: "boom"}, nil
}

func onceThen(first func() (workspace.Result, error)) func() (workspace.Result, error) {
	var n int32
	return func() (workspace.Result, error) {
		if atomic.AddInt32(&n, 1) == 1 {
			return first()
		}
		return workspace.Result{ExitCode: 0}, nil
	}
}

// driveNonInteractive records every pending approval through the operator
// command path and resumes until the workflow stops asking.
func (s *scn) driveNonInteractive(st *state.State, err error) (*state.State, error) {
	s.prompter = &fakePrompter{interactive: false}
	for i := 0; i < 20 && errors.Is(err, ErrAwaitingHuman); i++ {
		if st.Pending == nil || st.Pending.Kind != "approval" {
			break
		}
		eng := s.engine()
		updated, derr := eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved))
		s.step("decide", updated, derr)
		if derr != nil {
			return updated, derr
		}
		st, err = s.resume()
	}
	return st, err
}

func (s *scn) cancelledResume() (*state.State, error) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st, err := s.engine().Resume(ctx, s.id)
	return s.step("resume-cancelled", st, err)
}

func TestGoldenTraces(t *testing.T) {
	t.Parallel()
	leak := func(req provider.Request) {
		_ = os.WriteFile(filepath.Join(req.WorkspaceDir, "leak.txt"), []byte("leak\n"), 0o644)
	}
	highImpact := func() []state.TaskSpec {
		p := standardPlan(2, 2)
		p[0].HighImpact = true
		return p
	}
	scenarios := map[string]func(t *testing.T){
		"happy_path": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.run()
			s.golden("happy_path")
		},
		"brownfield": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.request = "Extend the existing codebase with a feature."
			s.run()
			s.golden("brownfield")
		},
		"timeout_fallback": func(t *testing.T) {
			s := newScn(t, standardPlan(1, 2))
			s.fallback = true
			s.faults = []state.FaultSpec{{Skill: "implementation", Attempt: 1, Fault: "timeout"}}
			s.run()
			s.golden("timeout_fallback")
		},
		"invalid_output_retry": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.faults = []state.FaultSpec{{Skill: "implementation", Attempt: 1, Fault: "invalid_output"}}
			s.run()
			s.golden("invalid_output_retry")
		},
		"fault_verify_fail_mutating": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.faults = []state.FaultSpec{{Skill: "implementation", Attempt: 1, Fault: "verify_fail"}}
			s.run()
			s.golden("fault_verify_fail_mutating")
		},
		"fault_verify_fail_readonly": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.faults = []state.FaultSpec{{Skill: "testing", Attempt: 1, Fault: "verify_fail"}}
			s.run()
			s.golden("fault_verify_fail_readonly")
		},
		"fault_out_of_scope": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.faults = []state.FaultSpec{{Skill: "implementation", Attempt: 1, Fault: "out_of_scope"}}
			s.run()
			s.golden("fault_out_of_scope")
		},
		"fault_changes_required_replan": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.faults = []state.FaultSpec{{Skill: "review", Attempt: 1, Fault: "changes_required"}}
			s.run()
			s.golden("fault_changes_required_replan")
		},
		"format_failure_retry": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.fv.formatFn = onceThen(plainFailure)
			s.run()
			s.golden("format_failure_retry")
		},
		"format_infrastructure": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.fv.formatFn = infraFailure
			s.run()
			s.golden("format_infrastructure")
		},
		"verify_failure_retry": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.fv.verifyTaskFn = onceThen(plainFailure)
			s.run()
			s.golden("verify_failure_retry")
		},
		"verify_infrastructure": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.fv.verifyTaskFn = infraFailure
			s.run()
			s.golden("verify_infrastructure")
		},
		"verify_all_failure_retry": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.fv.allFn = onceThen(plainFailure)
			s.run()
			s.golden("verify_all_failure_retry")
		},
		"verify_all_infrastructure": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.fv.allFn = infraFailure
			s.run()
			s.golden("verify_all_infrastructure")
		},
		"baseline_failure": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.fv.baselineFn = plainFailure
			s.run()
			s.golden("baseline_failure")
		},
		"source_repository_changed": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "impl" {
					_ = os.WriteFile(filepath.Join(s.repo, "README.md"), []byte("conflicting external change\n"), 0o644)
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("source_repository_changed")
		},
		"fatal_prompt_error": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "requirements" {
					_ = os.Remove(filepath.Join(s.repo, ".agents", "skills", "architecture", "SKILL.md"))
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("fatal_prompt_error")
		},
		"provider_policy_error": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "impl" {
					return provider.Response{}, &provider.Error{Kind: provider.ErrPolicy, Message: "denied tool"}, true
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("provider_policy_error")
		},
		"result_failed_retry": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			var n int32
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "impl" {
					return failOnce(&n, respWith(resultOf("FAILED", "could not"), req.Profile), nil)()
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("result_failed_retry")
		},
		"planning_invalid_plan_dirty_workspace": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			var n int32
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "planning" && atomic.AddInt32(&n, 1) == 1 {
					leak(req)
					return respWith(okResult("bad plan"), req.Profile), nil, true
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("planning_invalid_plan_dirty_workspace")
		},
		"approval_reject_design": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			var n int32
			s.prompter.approveFn = func(p ApprovalPrompt) (string, string, error) {
				if p.Kind == state.ApprovalDesign && atomic.AddInt32(&n, 1) == 1 {
					return state.DecisionRejected, "redo the design", nil
				}
				return state.DecisionApproved, "", nil
			}
			s.run()
			s.golden("approval_reject_design")
		},
		"high_impact_mutating_approved": func(t *testing.T) {
			s := newScn(t, highImpact())
			s.run()
			s.golden("high_impact_mutating_approved")
		},
		"high_impact_mutating_rejected_then_approved": func(t *testing.T) {
			s := newScn(t, highImpact())
			var n int32
			s.prompter.approveFn = func(p ApprovalPrompt) (string, string, error) {
				if p.Kind == state.ApprovalTask && atomic.AddInt32(&n, 1) == 1 {
					return state.DecisionRejected, "not this diff", nil
				}
				return state.DecisionApproved, "", nil
			}
			s.run()
			s.golden("high_impact_mutating_rejected_then_approved")
		},
		"high_impact_mutating_subject_changes": func(t *testing.T) {
			s := newScn(t, highImpact())
			var n int32
			s.prompter.approveFn = func(p ApprovalPrompt) (string, string, error) {
				if p.Kind == state.ApprovalTask && atomic.AddInt32(&n, 1) == 1 {
					_ = os.WriteFile(filepath.Join(s.fv.ws.Dir, "README.md"), []byte("tampered after prompt\n"), 0o644)
				}
				return state.DecisionApproved, "", nil
			}
			s.run()
			s.golden("high_impact_mutating_subject_changes")
		},
		"high_impact_readonly": func(t *testing.T) {
			p := standardPlan(2, 2)
			p[1].HighImpact = true
			s := newScn(t, p)
			s.run()
			s.golden("high_impact_readonly")
		},
		"clarification_mutating": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			var n int32
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "impl" {
					leak(req)
					return failOnce(&n, respWith(resultOf("BLOCKED", "need input", "Which file?"), req.Profile), nil)()
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("clarification_mutating")
		},
		"clarification_limit": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "requirements" {
					return respWith(resultOf("BLOCKED", "need input", "Which?"), req.Profile), nil, true
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("clarification_limit")
		},
		"noninteractive_operator_flow": func(t *testing.T) {
			s := newScn(t, highImpact())
			s.prompter = &fakePrompter{interactive: false}
			st, err := s.run()
			s.driveNonInteractive(st, err)
			s.golden("noninteractive_operator_flow")
		},
		"stop_with_pending_design": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.prompter = &fakePrompter{interactive: false}
			s.run()
			s.cancelledResume()
			s.prompter = &fakePrompter{interactive: true}
			s.resume()
			s.golden("stop_with_pending_design")
		},
		"stop_with_pending_mutating_task": func(t *testing.T) {
			s := newScn(t, highImpact())
			s.prompter = &fakePrompter{interactive: false}
			st, err := s.run()
			// Approve design and plan through the operator path until the task approval.
			for i := 0; i < 6 && errors.Is(err, ErrAwaitingHuman) && st.Pending.ApprovalKind != state.ApprovalTask; i++ {
				_, derr := s.engine().RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved))
				s.step("decide", st, derr)
				st, err = s.resume()
			}
			s.cancelledResume()
			s.prompter = &fakePrompter{interactive: true}
			s.resume()
			s.golden("stop_with_pending_mutating_task")
		},
		"stop_with_pending_clarification": func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			var n int32
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.TaskKey == "requirements" {
					return failOnce(&n, respWith(resultOf("BLOCKED", "need input", "Which?"), req.Profile), nil)()
				}
				return provider.Response{}, nil, false
			})
			s.prompter = &fakePrompter{interactive: false}
			s.run()
			s.cancelledResume()
			s.prompter = &fakePrompter{interactive: true}
			s.resume()
			s.golden("stop_with_pending_clarification")
		},
		"stale_pending_task_approval_on_resume": func(t *testing.T) {
			s := newScn(t, highImpact())
			s.prompter = &fakePrompter{interactive: false}
			st, err := s.run()
			for i := 0; i < 6 && errors.Is(err, ErrAwaitingHuman) && st.Pending.ApprovalKind != state.ApprovalTask; i++ {
				_, derr := s.engine().RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved))
				s.step("decide", st, derr)
				st, err = s.resume()
			}
			_ = os.WriteFile(filepath.Join(s.fv.ws.Dir, "README.md"), []byte("tampered while pending\n"), 0o644)
			s.prompter = &fakePrompter{interactive: true}
			s.resume()
			s.golden("stale_pending_task_approval_on_resume")
		},
	}
	for _, skillName := range []string{"requirements", "architecture", "planning", "testing", "review", "release"} {
		skillName := skillName
		scenarios["readonly_integrity_"+skillName] = func(t *testing.T) {
			s := newScn(t, standardPlan(2, 2))
			s.wrap(func(req provider.Request) (provider.Response, error, bool) {
				if req.Skill == skillName {
					leak(req)
				}
				return provider.Response{}, nil, false
			})
			s.run()
			s.golden("readonly_integrity_" + skillName)
		}
	}
	for name, fn := range scenarios {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t)
		})
	}
}
