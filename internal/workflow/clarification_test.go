package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
)

func clarificationRun(t *testing.T, questions []string, answers map[string]string) (string, string, *scriptedProvider, *fakePrompter, *state.State, error) {
	t.Helper()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var calls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "requirements" {
			if atomic.AddInt32(&calls, 1) == 1 {
				res := skill.Result{
					Status:        "BLOCKED",
					Summary:       "need clarification",
					Artifacts:     []skill.ArtifactContent{},
					Findings:      []string{},
					OpenQuestions: append([]string{}, questions...),
					Tasks:         []state.TaskSpec{},
				}
				return respWith(res, req.Profile), nil
			}
			for _, want := range answers {
				if !strings.Contains(req.Prompt, want) {
					return provider.Response{}, &provider.Error{Kind: provider.ErrProvider, Message: "clarification answer missing from rerun prompt"}
				}
			}
			return respWith(okResult("requirements clarified", art("requirements.md", "Requirements after clarification.")), req.Profile), nil
		}
		return std(ctx, req)
	}}
	nonTTY := &fakePrompter{interactive: false}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	return repo, varRoot, prov, nonTTY, st, err
}

func pendingAnswerRequest(st *state.State, answers map[string]string) AnswerRequest {
	req := AnswerRequest{
		WorkflowID: st.ID,
		Task:       st.Pending.Task,
		Revision:   st.Pending.Revision,
		Round:      st.Pending.Round,
		Token:      st.Pending.ClarificationToken,
	}
	ids := append([]string{}, st.Pending.QuestionIDs...)
	if len(ids) == 0 {
		ids = clarificationQuestionIDs(len(st.Pending.Questions))
	}
	for _, id := range ids {
		req.Answers = append(req.Answers, ClarificationAnswer{QuestionID: id, Answer: answers[id]})
	}
	return req
}

func completeNonInteractiveApprovals(t *testing.T, repo, varRoot string, prov provider.TaskProvider, nonTTY *fakePrompter, id string) *state.State {
	t.Helper()
	for i := 0; i < 20; i++ {
		eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
		st, err := eng.Resume(context.Background(), id)
		if err == nil {
			if st == nil || st.Status != state.StatusCompleted {
				t.Fatalf("Resume completed with status=%v pending=%+v", st, st.Pending)
			}
			return st
		}
		if !errors.Is(err, ErrAwaitingHuman) || st == nil || st.Pending == nil {
			t.Fatalf("Resume: err=%v state=%+v", err, st)
		}
		if st.Pending.Kind != "approval" {
			t.Fatalf("unexpected pending checkpoint: %+v", st.Pending)
		}
		if _, derr := eng.RecordDecision(context.Background(), pendingDecision(st, state.DecisionApproved)); derr != nil {
			t.Fatalf("record approval for %s: %v", st.Pending.ApprovalKind, derr)
		}
	}
	t.Fatalf("workflow did not complete within approval budget")
	return nil
}

func TestOperatorClarificationValidNoninteractiveFlow(t *testing.T) {
	t.Parallel()
	questions := []string{"Which persistence backend should be used?", "What should the default lifetime be?"}
	answers := map[string]string{"q1": "JSON file under var/", "q2": "30 days by default"}
	repo, varRoot, prov, nonTTY, st, err := clarificationRun(t, questions, answers)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("expected awaiting human clarification, got %v", err)
	}
	var awe *AwaitingHumanError
	if !errors.As(err, &awe) {
		t.Fatalf("expected AwaitingHumanError, got %v", err)
	}
	if awe.Kind != "clarification" || awe.Round != 1 || len(awe.Questions) != 2 || len(awe.QuestionIDs) != 2 {
		t.Fatalf("unexpected awaiting error: %+v", awe)
	}
	if awe.ClarificationToken == "" || awe.ClarificationToken != st.Pending.ClarificationToken {
		t.Fatalf("awaiting error token does not match pending checkpoint")
	}
	for _, want := range []string{"detent answer " + st.ID, "--task requirements", "--round 1", "--token " + st.Pending.ClarificationToken, "q1=<answer>", "q2=<answer>"} {
		if !strings.Contains(awe.Error(), want) {
			t.Fatalf("awaiting message missing %q:\n%s", want, awe.Error())
		}
	}
	if st.Status != state.StatusAwaitingHuman || st.Pending == nil || st.Pending.Kind != "clarification" {
		t.Fatalf("unexpected state: %s %+v", st.Status, st.Pending)
	}
	if st.Pending.ClarificationToken == "" || len(st.Pending.QuestionIDs) != 2 || st.Pending.QuestionIDs[0] != "q1" || st.Pending.QuestionIDs[1] != "q2" {
		t.Fatalf("pending clarification missing identity fields: %+v", st.Pending)
	}
	clarificationToken := st.Pending.ClarificationToken
	if task := st.Task("requirements"); task.Attempts != 0 || task.Status != state.TaskPending {
		t.Fatalf("clarification attempt should not consume budget: %+v", task)
	}
	if len(prov.CallsFor("architecture")) != 0 {
		t.Fatalf("architecture ran before clarification")
	}
	events := readEvents(t, varRoot, st.ID)
	if eventCount(events, state.EventClarification) != 1 || !hasEvent(events, state.EventClarification, "requested") {
		t.Fatalf("unexpected clarification events before answer: %+v", events)
	}

	// Submit answers out of order by question identity; state must retain the
	// pending question order.
	req := pendingAnswerRequest(st, answers)
	req.Answers[0], req.Answers[1] = req.Answers[1], req.Answers[0]
	st, err = newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false).AnswerClarification(context.Background(), req)
	if err != nil {
		t.Fatalf("record clarification answers: %v", err)
	}
	if st.Pending == nil || !st.Pending.AnswersRecorded || st.Status != state.StatusAwaitingHuman {
		t.Fatalf("recording must leave the pending checkpoint awaiting resume: status=%s pending=%+v", st.Status, st.Pending)
	}
	if len(st.Clarifications) != 1 {
		t.Fatalf("clarifications = %d, want 1", len(st.Clarifications))
	}
	c := st.Clarifications[0]
	if c.Task != "requirements" || c.Revision != 1 || c.Round != 1 || c.Actor != state.ActorHuman {
		t.Fatalf("unexpected clarification record: %+v", c)
	}
	if len(c.Questions) != 2 || c.Questions[0] != questions[0] || c.Questions[1] != questions[1] {
		t.Fatalf("clarification questions lost or reordered: %+v", c.Questions)
	}
	if len(c.Answers) != 2 || c.Answers[0] != answers["q1"] || c.Answers[1] != answers["q2"] {
		t.Fatalf("clarification answers not mapped to questions: %+v", c.Answers)
	}
	if len(c.QuestionIDs) != 2 || c.QuestionIDs[0] != "q1" || c.QuestionIDs[1] != "q2" {
		t.Fatalf("clarification question identities not recorded: %+v", c.QuestionIDs)
	}
	events = readEvents(t, varRoot, st.ID)
	if eventCount(events, state.EventClarification) != 2 {
		t.Fatalf("clarification events = %d, want 2 (requested+answered)", eventCount(events, state.EventClarification))
	}
	foundAnswer := false
	for _, e := range events {
		if strings.Contains(fmt.Sprint(e.Detail), st.Pending.ClarificationToken) {
			t.Fatalf("clarification event leaked the answer token: %+v", e)
		}
		if e.Type == state.EventClarification && e.Outcome == "answered" {
			foundAnswer = true
			if e.Actor != state.ActorHuman || e.Task != "requirements" {
				t.Fatalf("clarification answer attribution = actor %q task %q", e.Actor, e.Task)
			}
			if e.Detail["channel"] != "operator_command" {
				t.Fatalf("clarification answer channel = %v, want operator_command", e.Detail["channel"])
			}
		}
	}
	if !foundAnswer {
		t.Fatalf("missing clarification answered event")
	}

	// Resume in a fresh engine instance (restart) consumes the recorded answers
	// noninteractively and reaches the next mandatory checkpoint.
	restarted := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st, err = restarted.Resume(context.Background(), st.ID)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("resume after clarification answers: %v", err)
	}
	if st.Pending == nil || st.Pending.Kind != "approval" || st.Pending.ApprovalKind != state.ApprovalDesign {
		t.Fatalf("expected design approval after clarification, got %+v", st.Pending)
	}
	if task := st.Task("requirements"); task == nil || task.Status != state.TaskDone || task.Attempts != 1 {
		t.Fatalf("requirements not rerun with answers: %+v", task)
	}
	if got := len(prov.CallsFor("requirements")); got != 2 {
		t.Fatalf("requirements calls = %d, want 2", got)
	}
	if nonTTY.clarifyCalls != 0 {
		t.Fatalf("noninteractive prompter was asked to clarify %d times", nonTTY.clarifyCalls)
	}
	for _, call := range prov.Calls() {
		if strings.Contains(call.Prompt, clarificationToken) {
			t.Fatalf("provider prompt for %s leaked a clarification token", call.TaskKey)
		}
	}
	if got := eventCount(readEvents(t, varRoot, st.ID), state.EventClarification); got != 2 {
		t.Fatalf("clarification events after resume = %d, want 2", got)
	}

	st = completeNonInteractiveApprovals(t, repo, varRoot, prov, nonTTY, st.ID)
	if st.Status != state.StatusCompleted || len(st.Clarifications) != 1 {
		t.Fatalf("workflow completion: status=%s clarifications=%d", st.Status, len(st.Clarifications))
	}
	if got := len(prov.CallsFor("requirements")); got != 2 {
		t.Fatalf("requirements calls after completion = %d, want 2", got)
	}
}

func TestOperatorClarificationRejectsInvalidAndMismatched(t *testing.T) {
	t.Parallel()
	questions := []string{"Which persistence backend should be used?", "What should the default lifetime be?"}
	repo, varRoot, prov, nonTTY, st, err := clarificationRun(t, questions, map[string]string{
		"q1": "JSON file under var/",
		"q2": "30 days by default",
	})
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil {
		t.Fatalf("start pending clarification: err=%v pending=%+v", err, st.Pending)
	}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	base := pendingAnswerRequest(st, map[string]string{
		"q1": "JSON file under var/",
		"q2": "30 days by default",
	})
	store := state.NewStore(varRoot, st.ID)
	assertUnchanged := func(label string, err error, want error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error", label)
		}
		if want != nil && !errors.Is(err, want) {
			t.Fatalf("%s: error = %v, want %v", label, err, want)
		}
		loaded, lerr := store.Load()
		if lerr != nil {
			t.Fatal(lerr)
		}
		if len(loaded.Clarifications) != 0 {
			t.Fatalf("%s: invalid answer was recorded: %+v", label, loaded.Clarifications)
		}
		if loaded.Pending == nil || loaded.Pending.AnswersRecorded {
			t.Fatalf("%s: pending state changed: %+v", label, loaded.Pending)
		}
		events := readEvents(t, varRoot, st.ID)
		if eventCount(events, state.EventClarification) != 1 || hasEvent(events, state.EventClarification, "answered") {
			t.Fatalf("%s: clarification events changed", label)
		}
	}

	missingToken := base
	missingToken.Token = ""
	assertUnchanged("missing token", answerErr(eng, missingToken), ErrClarificationUnauthorized)

	wrongToken := base
	wrongToken.Token = "not-the-answer-token"
	assertUnchanged("wrong token", answerErr(eng, wrongToken), ErrClarificationUnauthorized)

	wrongTask := base
	wrongTask.Task = "impact"
	assertUnchanged("wrong task", answerErr(eng, wrongTask), ErrClarificationMismatch)

	wrongRevision := base
	wrongRevision.Revision = st.Pending.Revision + 1
	assertUnchanged("wrong revision", answerErr(eng, wrongRevision), ErrClarificationMismatch)

	wrongRound := base
	wrongRound.Round = st.Pending.Round + 1
	assertUnchanged("wrong round", answerErr(eng, wrongRound), ErrClarificationMismatch)

	wrongQuestion := base
	wrongQuestion.Answers = []ClarificationAnswer{
		{QuestionID: "q1", Answer: "JSON file under var/"},
		{QuestionID: "q9", Answer: "30 days by default"},
	}
	assertUnchanged("wrong question identity", answerErr(eng, wrongQuestion), ErrClarificationMismatch)

	missingAnswer := base
	missingAnswer.Answers = base.Answers[:1]
	assertUnchanged("missing answer", answerErr(eng, missingAnswer), ErrClarificationMismatch)

	duplicateQuestion := base
	duplicateQuestion.Answers = []ClarificationAnswer{
		{QuestionID: "q1", Answer: "JSON file under var/"},
		{QuestionID: "q1", Answer: "30 days by default"},
	}
	assertUnchanged("duplicate question identity", answerErr(eng, duplicateQuestion), nil)

	emptyAnswer := base
	emptyAnswer.Answers = []ClarificationAnswer{
		{QuestionID: "q1", Answer: " "},
		{QuestionID: "q2", Answer: "30 days by default"},
	}
	assertUnchanged("empty answer", answerErr(eng, emptyAnswer), nil)

	// A token from another workflow cannot authorize this checkpoint.
	repoB := setupRepo(t)
	varRootB := t.TempDir()
	provB := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "requirements" {
			res := skill.Result{Status: "BLOCKED", Summary: "need clarification", Artifacts: []skill.ArtifactContent{}, Findings: []string{}, OpenQuestions: []string{"Which?"}, Tasks: []state.TaskSpec{}}
			return respWith(res, req.Profile), nil
		}
		return standardHandler(standardPlan(2, 2))(ctx, req)
	}}
	engB := newTestEngine(t, repoB, varRootB, provB, &fakeVerifier{}, nonTTY, false)
	stB, berr := engB.Run(context.Background(), mockRunOptions(varRootB))
	if !errors.Is(berr, ErrAwaitingHuman) || stB.Pending == nil || stB.Pending.ClarificationToken == st.Pending.ClarificationToken {
		t.Fatalf("second workflow pending setup failed: err=%v pending=%+v", berr, stB.Pending)
	}
	cross := AnswerRequest{
		WorkflowID: stB.ID,
		Task:       stB.Pending.Task,
		Revision:   stB.Pending.Revision,
		Round:      stB.Pending.Round,
		Token:      st.Pending.ClarificationToken,
		Answers:    []ClarificationAnswer{{QuestionID: "q1", Answer: "x"}},
	}
	if _, err := engB.AnswerClarification(context.Background(), cross); !errors.Is(err, ErrClarificationUnauthorized) {
		t.Fatalf("cross-workflow token error = %v, want ErrClarificationUnauthorized", err)
	}
	loadedB, err := state.NewStore(varRootB, stB.ID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loadedB.Clarifications) != 0 || loadedB.Pending == nil || loadedB.Pending.AnswersRecorded {
		t.Fatalf("cross-workflow answer changed state: clarifications=%d pending=%+v", len(loadedB.Clarifications), loadedB.Pending)
	}

	// The valid submission still succeeds and duplicate submission is rejected.
	st, err = eng.AnswerClarification(context.Background(), base)
	if err != nil {
		t.Fatalf("record valid clarification answers: %v", err)
	}
	if len(st.Clarifications) != 1 || !st.Pending.AnswersRecorded {
		t.Fatalf("valid answers not recorded: clarifications=%d pending=%+v", len(st.Clarifications), st.Pending)
	}
	if _, err := eng.AnswerClarification(context.Background(), base); !errors.Is(err, ErrClarificationDuplicate) {
		t.Fatalf("duplicate answer error = %v, want ErrClarificationDuplicate", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Clarifications) != 1 {
		t.Fatalf("duplicate answer changed clarifications: %d", len(loaded.Clarifications))
	}
	if got := eventCount(readEvents(t, varRoot, st.ID), state.EventClarification); got != 2 {
		t.Fatalf("clarification events after duplicate = %d, want 2 (requested+answered)", got)
	}
}

func answerErr(eng *Engine, req AnswerRequest) error {
	_, err := eng.AnswerClarification(context.Background(), req)
	return err
}

func TestOperatorClarificationStalePendingRejected(t *testing.T) {
	t.Parallel()
	repo, varRoot, prov, nonTTY, st, err := clarificationRun(t, []string{"Which?"}, map[string]string{"q1": "answer"})
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil {
		t.Fatalf("start pending clarification: err=%v pending=%+v", err, st.Pending)
	}
	req := pendingAnswerRequest(st, map[string]string{"q1": "answer"})
	store := state.NewStore(varRoot, st.ID)
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	loaded.PlanRevision = st.PlanRevision + 1
	if err := store.Save(loaded); err != nil {
		t.Fatal(err)
	}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	if _, err := eng.AnswerClarification(context.Background(), req); !errors.Is(err, ErrClarificationStale) {
		t.Fatalf("stale pending clarification error = %v, want ErrClarificationStale", err)
	}
	after, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Clarifications) != 0 || after.Pending == nil || after.Pending.AnswersRecorded {
		t.Fatalf("stale answer changed state: clarifications=%d pending=%+v", len(after.Clarifications), after.Pending)
	}

	// A pending whose stored question identities no longer match is stale.
	loaded.PlanRevision = st.PlanRevision
	loaded.Pending.QuestionIDs = []string{"q9"}
	if err := store.Save(loaded); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AnswerClarification(context.Background(), req); !errors.Is(err, ErrClarificationStale) {
		t.Fatalf("mismatched question identities error = %v, want ErrClarificationStale", err)
	}
}

func TestOperatorClarificationLegacyPendingGainsTokenOnResume(t *testing.T) {
	t.Parallel()
	repo, varRoot, prov, nonTTY, st, err := clarificationRun(t, []string{"Which?"}, map[string]string{"q1": "JSON file"})
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil {
		t.Fatalf("start pending clarification: err=%v pending=%+v", err, st.Pending)
	}
	store := state.NewStore(varRoot, st.ID)
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	loaded.Pending.QuestionIDs = nil
	loaded.Pending.ClarificationToken = ""
	if err := store.Save(loaded); err != nil {
		t.Fatal(err)
	}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	awaited, err := eng.Resume(context.Background(), st.ID)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("resume legacy pending clarification: %v", err)
	}
	if awaited.Pending == nil || awaited.Pending.ClarificationToken == "" || len(awaited.Pending.QuestionIDs) != 1 || awaited.Pending.QuestionIDs[0] != "q1" {
		t.Fatalf("legacy pending did not gain identity fields: %+v", awaited.Pending)
	}
	req := pendingAnswerRequest(awaited, map[string]string{"q1": "JSON file"})
	if _, err := eng.AnswerClarification(context.Background(), req); err != nil {
		t.Fatalf("answer legacy pending clarification: %v", err)
	}
	eng2 := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	st, err = eng2.Resume(context.Background(), st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st.Pending == nil || st.Pending.Kind != "approval" {
		t.Fatalf("resume after legacy clarification answer: err=%v pending=%+v", err, st.Pending)
	}
	if task := st.Task("requirements"); task == nil || task.Status != state.TaskDone {
		t.Fatalf("requirements not rerun after legacy clarification: %+v", task)
	}
}

func TestConcurrentClarificationsPreservedWithNoninteractiveAnswers(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	std := standardHandler(plan)
	var reqCalls, impactCalls int32
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		switch req.TaskKey {
		case "requirements":
			if atomic.AddInt32(&reqCalls, 1) == 1 {
				res := skill.Result{Status: "BLOCKED", Summary: "need TTL decision", Artifacts: []skill.ArtifactContent{}, Findings: []string{}, OpenQuestions: []string{"What should the TTL be?"}, Tasks: []state.TaskSpec{}}
				return respWith(res, req.Profile), nil
			}
			if !strings.Contains(req.Prompt, "30 days by default") {
				return provider.Response{}, &provider.Error{Kind: provider.ErrProvider, Message: "clarification answer missing from requirements rerun"}
			}
			return respWith(okResult("requirements clarified", art("requirements.md", "Requirements: TTL 30 days by default.")), req.Profile), nil
		case "impact":
			if atomic.AddInt32(&impactCalls, 1) == 1 {
				res := skill.Result{Status: "BLOCKED", Summary: "need TTL decision", Artifacts: []skill.ArtifactContent{}, Findings: []string{}, OpenQuestions: []string{"Impact question: which configuration key?"}, Tasks: []state.TaskSpec{}}
				return respWith(res, req.Profile), nil
			}
			if !strings.Contains(req.Prompt, "30 days by default") {
				return provider.Response{}, &provider.Error{Kind: provider.ErrProvider, Message: "clarification answer missing from impact rerun"}
			}
			return std(ctx, req)
		}
		return std(ctx, req)
	}}
	nonTTY := &fakePrompter{interactive: false}
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, nonTTY, false)
	opts := mockRunOptions(varRoot)
	opts.Request = "Brownfield change to the existing project."
	st, err := eng.Run(context.Background(), opts)
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("expected awaiting clarification, got %v", err)
	}
	if st.Pending == nil || st.Pending.Kind != "clarification" || st.Pending.Task != "requirements" {
		t.Fatalf("pending clarification was overwritten: %+v", st.Pending)
	}
	if got := st.Task("impact"); got == nil || got.Status != state.TaskPending || got.Attempts != 0 || got.ClarificationRounds != 0 {
		t.Fatalf("deferred parallel task state = %+v", got)
	}
	req := pendingAnswerRequest(st, map[string]string{"q1": "30 days by default"})
	if _, err := eng.AnswerClarification(context.Background(), req); err != nil {
		t.Fatalf("answer requirements clarification: %v", err)
	}
	st = completeNonInteractiveApprovals(t, repo, varRoot, prov, nonTTY, st.ID)
	if st.Status != state.StatusCompleted || len(st.Clarifications) != 1 {
		t.Fatalf("workflow completion: status=%s clarifications=%d", st.Status, len(st.Clarifications))
	}
	if got := atomic.LoadInt32(&impactCalls); got != 2 {
		t.Fatalf("impact calls = %d, want 2 (blocked once, deferred rerun)", got)
	}
	if got := atomic.LoadInt32(&reqCalls); got != 2 {
		t.Fatalf("requirements calls = %d, want 2", got)
	}
}
