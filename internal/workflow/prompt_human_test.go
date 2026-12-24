package workflow

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestTerminalPrompterApproval(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	p := &TerminalPrompter{In: strings.NewReader("\n\nyes\n"), Out: &out, TTYCheck: func() bool { return true }}
	if !p.Interactive() {
		t.Fatalf("expected interactive with TTYCheck true")
	}
	decision, feedback, err := p.Approve(context.Background(), ApprovalPrompt{Kind: "design", Task: "architecture", Revision: 1, SubjectHash: "abc", Summary: "approve design", Diff: "diff"})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decision != "approved" || feedback != "" {
		t.Fatalf("decision=%q feedback=%q", decision, feedback)
	}
	if !strings.Contains(out.String(), "HUMAN APPROVAL REQUIRED") || !strings.Contains(out.String(), "diff") {
		t.Fatalf("prompt output missing details: %s", out.String())
	}

	out.Reset()
	p = &TerminalPrompter{In: strings.NewReader("needs more detail\n"), Out: &out, TTYCheck: func() bool { return true }}
	decision, feedback, err = p.Approve(context.Background(), ApprovalPrompt{Kind: "plan", Task: "planning", Revision: 1, SubjectHash: "def", Summary: "approve plan"})
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if decision != "rejected" || feedback != "needs more detail" {
		t.Fatalf("decision=%q feedback=%q", decision, feedback)
	}
}

func TestTerminalPrompterClarifyAndErrors(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	p := &TerminalPrompter{In: strings.NewReader("\n7 days\n410\n"), Out: &out, TTYCheck: func() bool { return true }}
	answers, err := p.Clarify(context.Background(), "requirements", []string{"Default expiry?", "Expired response?"})
	if err != nil {
		t.Fatalf("clarify: %v", err)
	}
	if len(answers) != 2 || answers[0] != "7 days" || answers[1] != "410" {
		t.Fatalf("answers = %v", answers)
	}
	if !strings.Contains(out.String(), "HUMAN CLARIFICATION REQUIRED") {
		t.Fatalf("clarification prompt output missing header")
	}

	// Non-interactive prompter rejects prompts.
	non := &TerminalPrompter{In: strings.NewReader("yes\n"), Out: &out, TTYCheck: func() bool { return false }}
	if non.Interactive() {
		t.Fatalf("expected non-interactive")
	}
	if _, _, err := non.Approve(context.Background(), ApprovalPrompt{}); !errors.Is(err, ErrNoTTY) {
		t.Fatalf("expected ErrNoTTY, got %v", err)
	}
	if _, err := non.Clarify(context.Background(), "x", []string{"q"}); !errors.Is(err, ErrNoTTY) {
		t.Fatalf("expected ErrNoTTY clarify, got %v", err)
	}

	// Closed input returns an actionable error.
	eof := &TerminalPrompter{In: strings.NewReader(""), Out: &out, TTYCheck: func() bool { return true }}
	if _, _, err := eof.Approve(context.Background(), ApprovalPrompt{}); err == nil {
		t.Fatalf("expected EOF error")
	}

	// Context cancellation interrupts a waiting prompt.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// lateDone lets the input arrive before select looks, so both cases are ready.
	// Repeated because select then picks at random.
	for range 100 {
		blocked := &TerminalPrompter{In: strings.NewReader("yes\n"), Out: &out, TTYCheck: func() bool { return true }}
		if _, _, err := blocked.Approve(lateDone{ctx}, ApprovalPrompt{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context cancellation, got %v", err)
		}
	}
}

type lateDone struct{ context.Context }

func (c lateDone) Done() <-chan struct{} {
	for range 100 {
		runtime.Gosched()
	}
	return c.Context.Done()
}

func TestAwaitingHumanErrorMessage(t *testing.T) {
	t.Parallel()
	err := &AwaitingHumanError{
		WorkflowID:         "wf-1",
		Kind:               "clarification",
		Task:               "requirements",
		Summary:            "clarification required",
		Questions:          []string{"Which expiry?"},
		QuestionIDs:        []string{"q1"},
		Round:              1,
		Revision:           1,
		SubjectHash:        "abc",
		ClarificationToken: "answer-token-1",
		ResumeCmd:          "detent resume wf-1",
	}
	msg := err.Error()
	for _, want := range []string{"wf-1", "clarification", "requirements", "Which expiry?", "[q1]", "detent answer wf-1", "--revision 1", "--task requirements", "--round 1", "--token answer-token-1", "--answer q1=<answer>", "detent resume wf-1", "Consequences"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing %q: %s", want, msg)
		}
	}
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("AwaitingHumanError should match ErrAwaitingHuman")
	}
}
