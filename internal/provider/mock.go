package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

type MockEntry struct {
	Result     *skill.Result     `json:"result,omitempty"`
	Writes     map[string]string `json:"writes,omitempty"`
	Deletes    []string          `json:"deletes,omitempty"`
	Error      string            `json:"error,omitempty"`
	Message    string            `json:"message,omitempty"`
	RetryAfter string            `json:"retry_after,omitempty"`
	ResetAt    string            `json:"reset_at,omitempty"`
}

type MockScript struct {
	Tasks  map[string][]MockEntry `json:"tasks"`
	Skills map[string][]MockEntry `json:"skills"`
	Path   string                 `json:"-"`
}

func LoadMockScript(path string) (*MockScript, error) {
	if path == "" {
		return nil, fmt.Errorf("mock: script path is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("mock: read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var script MockScript
	if err := dec.Decode(&script); err != nil {
		return nil, fmt.Errorf("mock: decode %s: %w", path, err)
	}
	if script.Tasks == nil {
		script.Tasks = map[string][]MockEntry{}
	}
	if script.Skills == nil {
		script.Skills = map[string][]MockEntry{}
	}
	script.Path = path
	for key, entries := range script.Tasks {
		if err := state.ValidateTaskKey(key); err != nil {
			return nil, fmt.Errorf("mock: %w", err)
		}
		if err := validateEntries(entries); err != nil {
			return nil, fmt.Errorf("mock: task %q: %w", key, err)
		}
	}
	for key, entries := range script.Skills {
		if !skill.ValidName(key) {
			return nil, fmt.Errorf("mock: invalid skill %q", key)
		}
		if err := validateEntries(entries); err != nil {
			return nil, fmt.Errorf("mock: skill %q: %w", key, err)
		}
	}
	return &script, nil
}

func validateEntries(entries []MockEntry) error {
	for i, e := range entries {
		if e.RetryAfter != "" || e.ResetAt != "" {
			if e.Error == "" {
				return fmt.Errorf("entry %d: retry_after/reset_at require an error", i)
			}
			if e.RetryAfter != "" {
				if _, err := parseMockDelay(e.RetryAfter); err != nil {
					return fmt.Errorf("entry %d: invalid retry_after: %w", i, err)
				}
			}
			if e.ResetAt != "" {
				if _, err := time.Parse(time.RFC3339Nano, e.ResetAt); err != nil {
					return fmt.Errorf("entry %d: invalid reset_at: %w", i, err)
				}
			}
		}
		if e.Error != "" {
			switch e.Error {
			case ErrTimeout, ErrUnavailable, ErrQuota, ErrPolicy, ErrInvalidOutput, ErrProvider:
			default:
				return fmt.Errorf("entry %d: unknown error kind %q", i, e.Error)
			}
			continue
		}
		if e.Result == nil {
			return fmt.Errorf("entry %d: result is required when error is empty", i)
		}
		for p := range e.Writes {
			if err := validateMockPath(p); err != nil {
				return fmt.Errorf("entry %d write: %w", i, err)
			}
		}
		for _, p := range e.Deletes {
			if err := validateMockPath(p); err != nil {
				return fmt.Errorf("entry %d delete: %w", i, err)
			}
		}
	}
	return nil
}

func parseMockDelay(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0, fmt.Errorf("want a positive duration like 30s or seconds, got %q", raw)
	}
	return time.Duration(f * float64(time.Second)), nil
}

func validateMockPath(p string) error {
	if p == "" || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) || filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return fmt.Errorf("invalid relative path %q", p)
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("path escapes workspace: %q", p)
	}
	return nil
}

type Mock struct {
	Script *MockScript
}

func (m *Mock) RunTask(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	if m.Script == nil {
		return Response{}, &Error{Kind: ErrProvider, Message: "mock script not loaded"}
	}
	entries, ok := m.Script.Tasks[req.TaskKey]
	if !ok || len(entries) == 0 {
		entries, ok = m.Script.Skills[req.Skill]
	}
	if !ok || len(entries) == 0 {
		return Response{}, &Error{Kind: ErrProvider, Message: fmt.Sprintf("mock script has no response for task %q or skill %q", req.TaskKey, req.Skill)}
	}
	idx := req.Attempt - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(entries) {
		idx = len(entries) - 1
	}
	entry := entries[idx]
	profile := req.Profile
	if profile == "" {
		profile = ProfilePrimary
	}
	resp := Response{Provider: ProviderMock, Profile: profile, Model: "mock"}
	if entry.Error != "" {
		msg := entry.Message
		if msg == "" {
			msg = "mock injected provider error " + entry.Error
		}
		perr := &Error{Kind: entry.Error, Message: msg}
		if entry.RetryAfter != "" {
			if d, err := parseMockDelay(entry.RetryAfter); err == nil {
				perr.RetryAfter = d
				perr.RetryAfterSource = "mock"
			}
		}
		if entry.ResetAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, entry.ResetAt); err == nil {
				perr.ResetAt = t.UTC()
				perr.RetryAfterSource = "mock"
			}
		}
		return resp, perr
	}
	if req.WorkspaceDir == "" {
		return resp, &Error{Kind: ErrProvider, Message: "mock: workspace directory is required"}
	}
	paths := make([]string, 0, len(entry.Writes))
	for p := range entry.Writes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := validateMockPath(p); err != nil {
			return resp, &Error{Kind: ErrProvider, Message: err.Error()}
		}
		full := filepath.Join(req.WorkspaceDir, filepath.FromSlash(p))
		if err := workspace.EnsureWithin(req.WorkspaceDir, full); err != nil {
			return resp, &Error{Kind: ErrProvider, Message: err.Error()}
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return resp, &Error{Kind: ErrProvider, Message: err.Error()}
		}
		if err := os.WriteFile(full, []byte(entry.Writes[p]), 0o644); err != nil {
			return resp, &Error{Kind: ErrProvider, Message: err.Error()}
		}
	}
	for _, p := range entry.Deletes {
		if err := validateMockPath(p); err != nil {
			return resp, &Error{Kind: ErrProvider, Message: err.Error()}
		}
		full := filepath.Join(req.WorkspaceDir, filepath.FromSlash(p))
		if err := workspace.EnsureWithin(req.WorkspaceDir, full); err != nil {
			return resp, &Error{Kind: ErrProvider, Message: err.Error()}
		}
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			return resp, &Error{Kind: ErrProvider, Message: err.Error()}
		}
	}
	res := *entry.Result
	if res.Artifacts == nil {
		res.Artifacts = []skill.ArtifactContent{}
	}
	if res.Findings == nil {
		res.Findings = []string{}
	}
	if res.OpenQuestions == nil {
		res.OpenQuestions = []string{}
	}
	if res.Tasks == nil {
		res.Tasks = []state.TaskSpec{}
	}
	for i := range res.Tasks {
		if res.Tasks[i].DependsOn == nil {
			res.Tasks[i].DependsOn = []string{}
		}
		if res.Tasks[i].WriteScope == nil {
			res.Tasks[i].WriteScope = []string{}
		}
	}
	if err := skill.ValidateResult(req.Skill, res, req.Skill == "planning"); err != nil {
		return resp, &Error{Kind: ErrInvalidOutput, Message: err.Error()}
	}
	resp.Result = res
	return resp, nil
}
