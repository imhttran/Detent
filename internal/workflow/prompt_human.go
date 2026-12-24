package workflow

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"github.com/imhttran/Detent/internal/state"
)

var ErrStopped = errors.New("workflow stopped safely")
var ErrAwaitingHuman = errors.New("workflow is awaiting human input")

type AwaitingHumanError struct {
	WorkflowID         string
	Kind               string
	ApprovalKind       string
	Task               string
	Summary            string
	Questions          []string
	QuestionIDs        []string
	Round              int
	Revision           int
	SubjectHash        string
	ApprovalToken      string
	ClarificationToken string
	ResumeCmd          string
}

func (e *AwaitingHumanError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "workflow %s is awaiting human %s", e.WorkflowID, e.Kind)
	if e.Task != "" {
		fmt.Fprintf(&b, " for task %q", e.Task)
	}
	if printable(e.Summary) != "" {
		fmt.Fprintf(&b, ": %s", printable(e.Summary))
	}
	b.WriteString("\n")
	if len(e.Questions) > 0 {
		b.WriteString("Required clarification answers:\n")
		for i, q := range e.Questions {
			if i < len(e.QuestionIDs) && e.QuestionIDs[i] != "" {
				fmt.Fprintf(&b, "  - [%s] %s\n", e.QuestionIDs[i], printable(q))
			} else {
				fmt.Fprintf(&b, "  - %s\n", printable(q))
			}
		}
	}
	if e.SubjectHash != "" {
		fmt.Fprintf(&b, "Decision subject: %s (plan revision %d)\n", e.SubjectHash, e.Revision)
	}
	if e.ApprovalKind != "" && e.ApprovalToken != "" {
		task := ""
		if e.Task != "" {
			task = " --task " + e.Task
		}
		fmt.Fprintf(&b, "After explicit owner approval, submit the decision noninteractively:\n")
		fmt.Fprintf(&b, "  detent approve %s --kind %s --revision %d --subject-hash %s%s --token %s\n", e.WorkflowID, e.ApprovalKind, e.Revision, e.SubjectHash, task, e.ApprovalToken)
		fmt.Fprintf(&b, "  detent reject %s --kind %s --revision %d --subject-hash %s%s --token %s --feedback \"<feedback>\"\n", e.WorkflowID, e.ApprovalKind, e.Revision, e.SubjectHash, task, e.ApprovalToken)
		fmt.Fprintf(&b, "Then resume without a TTY: detent resume %s\n", e.WorkflowID)
	}
	if e.ClarificationToken != "" && len(e.Questions) > 0 {
		answerFlags := " --answer <question-id>=<answer>"
		if len(e.QuestionIDs) > 0 {
			answerFlags = ""
			for _, qid := range e.QuestionIDs {
				answerFlags += " --answer " + qid + "=<answer>"
			}
		}
		fmt.Fprintf(&b, "After explicit owner authorization, submit the answers noninteractively:\n")
		fmt.Fprintf(&b, "  detent answer %s --revision %d --task %s --round %d --token %s%s\n", e.WorkflowID, e.Revision, e.Task, e.Round, e.ClarificationToken, answerFlags)
		fmt.Fprintf(&b, "Then resume without a TTY: detent resume %s\n", e.WorkflowID)
	}
	fmt.Fprintf(&b, "Run this exact command in a terminal to continue: %s\n", e.ResumeCmd)
	b.WriteString("Consequences: nothing proceeds or reaches the repository until the required decision or clarification is entered; rejecting reruns the producing task within its attempt budget, and exhausting the budget fails the workflow.\n")
	return b.String()
}

func (e *AwaitingHumanError) Is(target error) bool {
	return target == ErrAwaitingHuman
}

type ApprovalPrompt struct {
	Kind        string
	Task        string
	Revision    int
	SubjectHash string
	Summary     string
	Diff        string
}

type Prompter interface {
	Interactive() bool
	Approve(ctx context.Context, p ApprovalPrompt) (decision string, feedback string, err error)
	Clarify(ctx context.Context, task string, questions []string) ([]string, error)
}

var ErrNoTTY = errors.New("interactive terminal (TTY) required for human checkpoints")

type TerminalPrompter struct {
	In       io.Reader
	Out      io.Writer
	TTYCheck func() bool
	reader   *bufio.Reader
}

func NewTerminalPrompter() *TerminalPrompter {
	return &TerminalPrompter{
		In:  os.Stdin,
		Out: os.Stdout,
		TTYCheck: func() bool {
			return isTerminal(os.Stdin.Fd())
		},
	}
}

func (t *TerminalPrompter) promptReader() *bufio.Reader {
	if t.reader == nil {
		t.reader = bufio.NewReader(t.In)
	}
	return t.reader
}

func (t *TerminalPrompter) Interactive() bool {
	if t.TTYCheck == nil {
		return false
	}
	return t.TTYCheck()
}

func (t *TerminalPrompter) Approve(ctx context.Context, p ApprovalPrompt) (string, string, error) {
	if !t.Interactive() {
		return "", "", ErrNoTTY
	}
	fmt.Fprintf(t.Out, "\n=== HUMAN APPROVAL REQUIRED ===\n")
	fmt.Fprintf(t.Out, "Kind: %s\nTask: %s\nPlan revision: %d\nSubject hash: %s\n", p.Kind, p.Task, p.Revision, p.SubjectHash)
	fmt.Fprintf(t.Out, "Summary: %s\n", printable(p.Summary))
	if strings.TrimSpace(p.Diff) != "" {
		fmt.Fprintf(t.Out, "\nCumulative/staged diff:\n%s\n", printable(p.Diff))
	}
	reader := t.promptReader()
	for {
		fmt.Fprintf(t.Out, "\nType 'yes' to approve, or enter rejection feedback to reject: ")
		line, err := readLineContext(ctx, reader)
		if err != nil {
			return "", "", err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.EqualFold(line, "yes") || strings.EqualFold(line, "y") {
			return state.DecisionApproved, "", nil
		}
		return state.DecisionRejected, line, nil
	}
}

func (t *TerminalPrompter) Clarify(ctx context.Context, task string, questions []string) ([]string, error) {
	if !t.Interactive() {
		return nil, ErrNoTTY
	}
	reader := t.promptReader()
	answers := make([]string, 0, len(questions))
	fmt.Fprintf(t.Out, "\n=== HUMAN CLARIFICATION REQUIRED (task %s) ===\n", task)
	for _, q := range questions {
		for {
			fmt.Fprintf(t.Out, "\nQuestion: %s\nAnswer: ", printable(q))
			line, err := readLineContext(ctx, reader)
			if err != nil {
				return nil, err
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			answers = append(answers, line)
			break
		}
	}
	return answers, nil
}

func readLineContext(ctx context.Context, reader *bufio.Reader) (string, error) {
	// Cancellation wins over waiting input: select alone picks at random when
	// both are ready, so check before reading and again after.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	type lineRes struct {
		line string
		err  error
	}
	ch := make(chan lineRes, 1)
	go func() {
		line, err := reader.ReadString('\n')
		ch <- lineRes{line: line, err: err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if res.err != nil {
			if res.err == io.EOF && strings.TrimSpace(res.line) != "" {
				return res.line, nil
			}
			if res.err == io.EOF {
				return "", fmt.Errorf("human input closed before a response was received")
			}
			return "", res.err
		}
		return res.line, nil
	}
}

// printable makes control characters in agent-supplied text visible so terminal
// escape sequences cannot hide content from the operator.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			fmt.Fprintf(&b, "\\u%04x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
