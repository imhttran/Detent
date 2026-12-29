// Package state owns the local workflow records: atomic state.json,
// append-only events.jsonl, hashed artifacts, and event-derived metrics.
package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

type Status string

const (
	StatusRunning       Status = "running"
	StatusAwaitingHuman Status = "awaiting_human"
	StatusStopped       Status = "stopped"
	StatusFailed        Status = "failed"
	StatusCompleted     Status = "completed"
)

// StateVersion is the current state schema version. Version 1 records predate
// isolated baseline snapshots and retain strict whole-tree fingerprint checks.
const StateVersion = 2

type TaskStatus string

const (
	TaskPending TaskStatus = "pending"
	TaskRunning TaskStatus = "running"
	TaskDone    TaskStatus = "done"
	TaskFailed  TaskStatus = "failed"
)

const (
	OriginRealProvider    = "REAL_PROVIDER"
	OriginMock            = "MOCK"
	OriginControlledFault = "CONTROLLED_FAULT"
)

const (
	ApprovalDesign      = "design"
	ApprovalPlan        = "plan"
	ApprovalTask        = "task"
	ApprovalRelease     = "release"
	ApprovalPullRequest = "pull_request"
)

const (
	DecisionApproved = "approved"
	DecisionRejected = "rejected"
)

type TaskSpec struct {
	Key         string   `json:"key"`
	Title       string   `json:"title"`
	Skill       string   `json:"skill"`
	Objective   string   `json:"objective"`
	DependsOn   []string `json:"depends_on"`
	Mutating    bool     `json:"mutating"`
	WriteScope  []string `json:"write_scope"`
	MaxAttempts int      `json:"max_attempts"`
	HighImpact  bool     `json:"high_impact"`
}

type TaskState struct {
	Spec                TaskSpec   `json:"spec"`
	Status              TaskStatus `json:"status"`
	Attempts            int        `json:"attempts"`
	Revision            int        `json:"revision,omitempty"`
	ClarificationRounds int        `json:"clarification_rounds,omitempty"`
	FallbackUsed        bool       `json:"fallback_used,omitempty"`
	NonFallbackable     bool       `json:"non_fallbackable,omitempty"`
	Unrecoverable       bool       `json:"unrecoverable,omitempty"`
	LastError           string     `json:"last_error,omitempty"`
	Feedback            []string   `json:"feedback,omitempty"`
	ResultStatus        string     `json:"result_status,omitempty"`
	Summary             string     `json:"summary,omitempty"`
	Findings            []string   `json:"findings,omitempty"`
	Provider            string     `json:"provider,omitempty"`
	Model               string     `json:"model,omitempty"`
	Origin              string     `json:"origin,omitempty"`
	ReviewIndependent   *bool      `json:"review_independent,omitempty"`
	DurationMS          int64      `json:"duration_ms,omitempty"`
	LastArtifactHash    string     `json:"last_artifact_hash,omitempty"`
	RecoveryID          string     `json:"recovery_id,omitempty"`
	// InputHash fingerprints a completed mutating task's inputs for reuse.
	InputHash string `json:"input_hash,omitempty"`
}

type Approval struct {
	Kind        string    `json:"kind"`
	Task        string    `json:"task,omitempty"`
	SubjectHash string    `json:"subject_hash"`
	Revision    int       `json:"revision"`
	Decision    string    `json:"decision"`
	Feedback    string    `json:"feedback,omitempty"`
	Actor       string    `json:"actor"`
	Policy      string    `json:"policy,omitempty"`
	At          time.Time `json:"at"`
}

type Clarification struct {
	Task        string    `json:"task"`
	Revision    int       `json:"revision"`
	Round       int       `json:"round"`
	QuestionIDs []string  `json:"question_ids,omitempty"`
	Questions   []string  `json:"questions"`
	Answers     []string  `json:"answers"`
	Actor       string    `json:"actor"`
	At          time.Time `json:"at"`
}

// IssueLink binds a workflow to one explicit GitHub issue. Publish records
// whether the operator authorized progress and result comments to that issue.
type IssueLink struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	URL        string `json:"url"`
	Publish    bool   `json:"publish,omitempty"`
	MockFile   string `json:"mock_file,omitempty"`
}

// RefString returns owner/repo#number.
func (l IssueLink) RefString() string {
	return l.Repository + "#" + strconv.Itoa(l.Number)
}

// PullRequestLink binds an applied workflow to its delivered GitHub pull
// request. Number is zero while branch/PR delivery is still in progress.
type PullRequestLink struct {
	Repository  string    `json:"repository"`
	Number      int       `json:"number,omitempty"`
	URL         string    `json:"url,omitempty"`
	Title       string    `json:"title,omitempty"`
	State       string    `json:"state,omitempty"`
	BaseBranch  string    `json:"base_branch"`
	HeadBranch  string    `json:"head_branch"`
	BaseSHA     string    `json:"base_sha,omitempty"`
	HeadSHA     string    `json:"head_sha,omitempty"`
	SubjectHash string    `json:"subject_hash"`
	Error       string    `json:"error,omitempty"`
	Attempts    int       `json:"attempts,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// IssueUpdate records one idempotent progress or result update attempt.
type IssueUpdate struct {
	Key        string    `json:"key"`
	Kind       string    `json:"kind"`
	Stage      string    `json:"stage"`
	Published  bool      `json:"published,omitempty"`
	CommentID  int64     `json:"comment_id,omitempty"`
	CommentURL string    `json:"comment_url,omitempty"`
	Error      string    `json:"error,omitempty"`
	Attempts   int       `json:"attempts,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type ArtifactRef struct {
	Task      string    `json:"task"`
	Name      string    `json:"name"`
	Revision  int       `json:"revision"`
	Attempt   int       `json:"attempt"`
	Path      string    `json:"path"`
	Digest    string    `json:"digest"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

type FaultSpec struct {
	Skill   string `json:"skill"`
	Attempt int    `json:"attempt"`
	Fault   string `json:"fault"`
	TaskKey string `json:"task_key,omitempty"`
	Used    bool   `json:"used,omitempty"`
}

// ProviderProfile is a named provider identity/model binding persisted with a
// workflow so routing overrides survive resume.
type ProviderProfile struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// ProviderOverride is a task or skill routing override naming the profile used
// for primary and/or fallback attempts.
type ProviderOverride struct {
	Primary  string `json:"primary,omitempty"`
	Fallback string `json:"fallback,omitempty"`
}

type Pending struct {
	Kind               string   `json:"kind"` // approval | clarification
	ApprovalKind       string   `json:"approval_kind,omitempty"`
	Task               string   `json:"task,omitempty"`
	SubjectHash        string   `json:"subject_hash,omitempty"`
	Revision           int      `json:"revision,omitempty"`
	Summary            string   `json:"summary,omitempty"`
	Questions          []string `json:"questions,omitempty"`
	QuestionIDs        []string `json:"question_ids,omitempty"`
	Round              int      `json:"round,omitempty"`
	ApprovalToken      string   `json:"approval_token,omitempty"`
	DecisionRecorded   bool     `json:"decision_recorded,omitempty"`
	ClarificationToken string   `json:"clarification_token,omitempty"`
	AnswersRecorded    bool     `json:"answers_recorded,omitempty"`
}

type State struct {
	Version          int    `json:"version"`
	ID               string `json:"id"`
	Name             string `json:"name,omitempty"`
	Request          string `json:"request"`
	Provider         string `json:"provider"`
	PrimaryProvider  string `json:"primary_provider,omitempty"`
	PrimaryModel     string `json:"primary_model,omitempty"`
	FallbackProvider string `json:"fallback_provider,omitempty"`
	FallbackModel    string `json:"fallback_model,omitempty"`
	ReviewerProvider string `json:"reviewer_provider,omitempty"`
	ReviewerModel    string `json:"reviewer_model,omitempty"`
	// ReviewerIndex is the next reviewer model list index for lifecycle review dispatches.
	ReviewerIndex int `json:"reviewer_index,omitempty"`
	// ReviewerConfigured records whether reviewer bindings were configured when
	// the workflow started; unset legacy states keep primary review routing.
	ReviewerConfigured bool `json:"reviewer_configured,omitempty"`
	// ProviderProfiles, SkillOverrides, and TaskOverrides persist explicit
	// operator routing configuration for resume.
	ProviderProfiles map[string]ProviderProfile  `json:"provider_profiles,omitempty"`
	SkillOverrides   map[string]ProviderOverride `json:"skill_provider_overrides,omitempty"`
	TaskOverrides    map[string]ProviderOverride `json:"task_provider_overrides,omitempty"`
	MockScript       string                      `json:"mock_script,omitempty"`
	Origin           string                      `json:"origin"`
	Status           Status                      `json:"status"`
	ApprovalPolicy   string                      `json:"approval_policy,omitempty"`
	PlanRevision     int                         `json:"plan_revision"`
	// SourceFingerprint is the SHA-256 identity of the immutable source
	// baseline manifest captured when the workflow started.
	SourceFingerprint string `json:"source_fingerprint"`
	Baseline          string `json:"baseline,omitempty"`
	// WarmPending is true until warm-up and baseline pass, before any dispatch.
	WarmPending bool `json:"warm_pending,omitempty"`
	// IgnoreBefore snapshots .gitignore files while a mutating task runs.
	IgnoreBefore    map[string]string `json:"ignore_before"`
	Brownfield      bool              `json:"brownfield,omitempty"`
	FallbackEnabled bool              `json:"fallback_enabled,omitempty"`
	// FallbackConfigEnabled records the configured fallback setting from workflow start.
	FallbackConfigEnabled *bool                `json:"fallback_config_enabled,omitempty"`
	ProviderCooldowns     map[string]time.Time `json:"provider_cooldowns,omitempty"`
	PlanDigest            string               `json:"plan_digest,omitempty"`
	PlanUpstream          map[string]string    `json:"plan_upstream,omitempty"`
	CandidatePlan         []TaskSpec           `json:"candidate_plan,omitempty"`
	// ReusableTasks holds completed tasks a replan may carry forward.
	ReusableTasks  []TaskState      `json:"reusable_tasks,omitempty"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
	Tasks          []TaskState      `json:"tasks"`
	Approvals      []Approval       `json:"approvals"`
	Clarifications []Clarification  `json:"clarifications"`
	Artifacts      []ArtifactRef    `json:"artifacts"`
	Pending        *Pending         `json:"pending,omitempty"`
	Faults         []FaultSpec      `json:"faults,omitempty"`
	Issue          *IssueLink       `json:"issue,omitempty"`
	IssueUpdates   []IssueUpdate    `json:"issue_updates,omitempty"`
	PullRequest    *PullRequestLink `json:"pull_request,omitempty"`
}

func NewState(id, request, provider, origin string, now time.Time) *State {
	return &State{
		Version:        StateVersion,
		ID:             id,
		Request:        request,
		Provider:       provider,
		Origin:         origin,
		Status:         StatusRunning,
		PlanRevision:   1,
		CreatedAt:      now,
		UpdatedAt:      now,
		Tasks:          []TaskState{},
		Approvals:      []Approval{},
		Clarifications: []Clarification{},
		Artifacts:      []ArtifactRef{},
		PlanUpstream:   map[string]string{},
	}
}

func (s *State) Task(key string) *TaskState {
	for i := range s.Tasks {
		if s.Tasks[i].Spec.Key == key {
			return &s.Tasks[i]
		}
	}
	return nil
}

func (s *State) TaskIndex(key string) int {
	for i := range s.Tasks {
		if s.Tasks[i].Spec.Key == key {
			return i
		}
	}
	return -1
}

func (s *State) CurrentPlanTasks() []TaskState {
	var out []TaskState
	for _, t := range s.Tasks {
		if t.Revision == s.PlanRevision && !isSeedKey(t.Spec.Key) {
			out = append(out, t)
		}
	}
	return out
}

func (s *State) SeedTasks() []TaskState {
	var out []TaskState
	for _, t := range s.Tasks {
		if isSeedKey(t.Spec.Key) {
			out = append(out, t)
		}
	}
	return out
}

func isSeedKey(key string) bool {
	return key == "requirements" || key == "impact" || key == "architecture" || key == "planning"
}

// IssueUpdateIndex returns the index of an issue update key, or -1.
func (s *State) IssueUpdateIndex(key string) int {
	for i := range s.IssueUpdates {
		if s.IssueUpdates[i].Key == key {
			return i
		}
	}
	return -1
}

// RecordIssueUpdate upserts an issue update record by key.
func (s *State) RecordIssueUpdate(update IssueUpdate) {
	if i := s.IssueUpdateIndex(update.Key); i >= 0 {
		s.IssueUpdates[i] = update
		return
	}
	s.IssueUpdates = append(s.IssueUpdates, update)
}

func (s *State) AddArtifact(ref ArtifactRef) {
	s.Artifacts = append(s.Artifacts, ref)
}

// LatestArtifacts returns the newest artifact per name for the given task key,
// preferring the highest revision at or below maxRevision and, within it, the
// last one stored (attempt numbers reset when a task is reopened).
func (s *State) LatestArtifacts(taskKey string, maxRevision int) []ArtifactRef {
	best := map[string]ArtifactRef{}
	for _, a := range s.Artifacts {
		if a.Task != taskKey || a.Revision > maxRevision {
			continue
		}
		cur, ok := best[a.Name]
		if !ok || a.Revision >= cur.Revision {
			best[a.Name] = a
		}
	}
	names := make([]string, 0, len(best))
	for name := range best {
		names = append(names, name)
	}
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	out := make([]ArtifactRef, 0, len(names))
	for _, n := range names {
		out = append(out, best[n])
	}
	return out
}

func (s *State) FindApproval(kind, task, subjectHash string, revision int) *Approval {
	var found *Approval
	for i := range s.Approvals {
		a := s.Approvals[i]
		if a.Kind != kind || a.Revision != revision || a.SubjectHash != subjectHash {
			continue
		}
		if kind == ApprovalTask && a.Task != task {
			continue
		}
		cp := a
		if found == nil || !cp.At.Before(found.At) {
			found = &cp
		}
	}
	return found
}

// LatestTaskApproval returns the most recent decision for a task subject
// across all plan revisions.
func (s *State) LatestTaskApproval(task, subjectHash string) *Approval {
	for i := len(s.Approvals) - 1; i >= 0; i-- {
		a := s.Approvals[i]
		if a.Kind == ApprovalTask && a.Task == task && a.SubjectHash == subjectHash {
			return &a
		}
	}
	return nil
}

func (s *State) LatestApproval(kind, task string) *Approval {
	var found *Approval
	for i := range s.Approvals {
		a := s.Approvals[i]
		if a.Kind != kind {
			continue
		}
		if kind == ApprovalTask && a.Task != task {
			continue
		}
		cp := a
		if found == nil || !cp.At.Before(found.At) {
			found = &cp
		}
	}
	return found
}

// FindClarification returns the recorded clarification for a task revision
// round, if any.
func (s *State) FindClarification(task string, revision, round int) *Clarification {
	for i := range s.Clarifications {
		c := s.Clarifications[i]
		if c.Task == task && c.Revision == revision && c.Round == round {
			cp := c
			return &cp
		}
	}
	return nil
}

type Store struct {
	VarRoot    string
	WorkflowID string
}

func NewStore(varRoot, workflowID string) *Store {
	return &Store{VarRoot: varRoot, WorkflowID: workflowID}
}

func (s *Store) WorkflowsDir() string { return filepath.Join(s.VarRoot, "workflows") }
func (s *Store) Dir() string          { return filepath.Join(s.WorkflowsDir(), s.WorkflowID) }
func (s *Store) StatePath() string    { return filepath.Join(s.Dir(), "state.json") }
func (s *Store) EventsPath() string   { return filepath.Join(s.Dir(), "events.jsonl") }
func (s *Store) ArtifactsDir() string { return filepath.Join(s.Dir(), "artifacts") }
func (s *Store) ProviderDir() string  { return filepath.Join(s.Dir(), "provider") }

// Lock takes the workflow's exclusive non-blocking lock so only one process
// drives or decides it at a time.
func (s *Store) Lock() (unlock func(), err error) {
	if err := os.MkdirAll(s.Dir(), 0o755); err != nil {
		return nil, fmt.Errorf("state: create workflow dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.Dir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("state: open lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("state: workflow %s is in use by another detent process: %w", s.WorkflowID, err)
	}
	return func() {
		// Release explicitly before closing: a concurrently forked child may
		// inherit the descriptor and keep the lock until it execs.
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func (s *Store) Save(st *State) error {
	if st == nil {
		return errors.New("state: nil state")
	}
	if err := os.MkdirAll(s.Dir(), 0o755); err != nil {
		return fmt.Errorf("state: create workflow dir: %w", err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("state: marshal: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(s.Dir(), ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("state: temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("state: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("state: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("state: close temp: %w", err)
	}
	if err := os.Rename(tmpName, s.StatePath()); err != nil {
		return fmt.Errorf("state: rename: %w", err)
	}
	return nil
}

func (s *Store) Load() (*State, error) {
	data, err := os.ReadFile(s.StatePath())
	if err != nil {
		return nil, fmt.Errorf("state: read %s: %w", s.StatePath(), err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("state: decode %s: %w", s.StatePath(), err)
	}
	if st.ID == "" {
		return nil, fmt.Errorf("state: %s has no workflow id", s.StatePath())
	}
	if st.PlanUpstream == nil {
		st.PlanUpstream = map[string]string{}
	}
	return &st, nil
}

func ListWorkflowIDs(varRoot string) ([]string, error) {
	dir := filepath.Join(varRoot, "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("state: list workflows: %w", err)
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), "state.json")); err == nil {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

func NewID(now time.Time) (string, error) {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("state: random id: %w", err)
	}
	return now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(buf), nil
}
