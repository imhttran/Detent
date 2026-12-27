package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	EventWorkflowStarted    = "workflow_started"
	EventWorkflowCompleted  = "workflow_completed"
	EventWorkflowFailed     = "workflow_failed"
	EventWorkflowStopped    = "workflow_stopped"
	EventPrompt             = "prompt"
	EventUsage              = "usage"
	EventPlan               = "plan"
	EventTaskStarted        = "task_started"
	EventTaskExecutionEnded = "task_execution_ended"
	EventTaskCompleted      = "task_completed"
	EventTaskFailed         = "task_failed"
	EventRetry              = "retry"
	EventFallback           = "fallback"
	EventCooldown           = "provider_cooldown"
	EventRollback           = "rollback"
	EventRecoveryStarted    = "recovery_started"
	EventRecoveryCompleted  = "recovery_completed"
	EventVerification       = "verification"
	EventPolicy             = "policy"
	EventApproval           = "approval"
	EventClarification      = "clarification"
	EventReplan             = "replan"
	EventIssueLinked        = "issue_linked"
	EventIssueUpdate        = "issue_update"
	EventPullRequest        = "pull_request"
)

const (
	ActorEngine   = "engine"
	ActorProvider = "provider"
	ActorHuman    = "human"
)

type Event struct {
	Seq      int64          `json:"seq"`
	Time     time.Time      `json:"time"`
	Actor    string         `json:"actor"`
	Workflow string         `json:"workflow"`
	Task     string         `json:"task,omitempty"`
	Attempt  int            `json:"attempt,omitempty"`
	Type     string         `json:"type"`
	Outcome  string         `json:"outcome,omitempty"`
	Origin   string         `json:"origin,omitempty"`
	Detail   map[string]any `json:"detail,omitempty"`
}

type EventLog struct {
	path    string
	mu      sync.Mutex
	file    *os.File
	lastSeq int64
	now     func() time.Time
}

func OpenEvents(path string, now func() time.Time) (*EventLog, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("events: create dir: %w", err)
	}
	if err := repairTail(path); err != nil {
		return nil, err
	}
	var lastSeq int64
	if existing, err := ReadEvents(path); err == nil {
		for _, e := range existing {
			if e.Seq > lastSeq {
				lastSeq = e.Seq
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("events: open %s: %w", path, err)
	}
	return &EventLog{path: path, file: f, lastSeq: lastSeq, now: now}, nil
}

// repairTail terminates or drops an unterminated final line left by a crash, so
// the next append cannot be glued onto it.
func repairTail(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("events: read %s: %w", path, err)
	}
	if len(data) == 0 || data[len(data)-1] == '\n' {
		return nil
	}
	// Never rewrite the log: a crash during repair must not lose history.
	cut := bytes.LastIndexByte(data, '\n') + 1
	if !json.Valid(data[cut:]) {
		err = os.Truncate(path, int64(cut))
	} else {
		var f *os.File
		if f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			_, err = f.WriteString("\n")
			err = errors.Join(err, f.Close())
		}
	}
	if err != nil {
		return fmt.Errorf("events: repair %s: %w", path, err)
	}
	return nil
}

func (l *EventLog) Append(e Event) (Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return Event{}, fmt.Errorf("events: log is closed")
	}
	l.lastSeq++
	e.Seq = l.lastSeq
	if e.Time.IsZero() {
		e.Time = l.now().UTC()
	}
	if e.Actor == "" {
		e.Actor = ActorEngine
	}
	line, err := json.Marshal(e)
	if err != nil {
		return Event{}, fmt.Errorf("events: marshal: %w", err)
	}
	line = append(line, '\n')
	if _, err := l.file.Write(line); err != nil {
		return Event{}, fmt.Errorf("events: write: %w", err)
	}
	if err := l.file.Sync(); err != nil {
		return Event{}, fmt.Errorf("events: sync: %w", err)
	}
	return e, nil
}

func (l *EventLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

func ReadEvents(path string) ([]Event, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	var events []Event
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			if i == len(lines)-1 && !strings.HasSuffix(string(data), "\n") {
				break
			}
			return nil, fmt.Errorf("events: %s line %d: %w", path, i+1, err)
		}
		events = append(events, e)
	}
	return events, nil
}
