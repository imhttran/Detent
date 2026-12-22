package state

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxWorkflowNameRunes bounds the optional descriptive workflow name.
const MaxWorkflowNameRunes = 80

// NormalizeWorkflowName validates an optional human-readable workflow name.
// Surrounding whitespace is trimmed and an empty input means the workflow is
// unnamed. Names are display labels, not identities: they are never used as
// path components and may be duplicated.
func NormalizeWorkflowName(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	normalized := strings.TrimSpace(name)
	if normalized == "" {
		return "", fmt.Errorf("state: workflow name must not be blank")
	}
	if !utf8.ValidString(normalized) {
		return "", fmt.Errorf("state: workflow name must be valid UTF-8")
	}
	if utf8.RuneCountInString(normalized) > MaxWorkflowNameRunes {
		return "", fmt.Errorf("state: workflow name must be at most %d characters", MaxWorkflowNameRunes)
	}
	for _, r := range normalized {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return "", fmt.Errorf("state: workflow name must not contain control or formatting characters")
		}
	}
	return normalized, nil
}

// WorkflowInfo is a read-only summary of one persisted workflow.
type WorkflowInfo struct {
	ID           string    `json:"id"`
	Name         string    `json:"name,omitempty"`
	Status       Status    `json:"status"`
	PlanRevision int       `json:"plan_revision"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ListWorkflows returns summaries for every persisted workflow in deterministic
// creation order. Legacy records without a name load with an empty Name.
func ListWorkflows(varRoot string) ([]WorkflowInfo, error) {
	ids, err := ListWorkflowIDs(varRoot)
	if err != nil {
		return nil, err
	}
	infos := make([]WorkflowInfo, 0, len(ids))
	for _, id := range ids {
		st, err := NewStore(varRoot, id).Load()
		if err != nil {
			return nil, err
		}
		infos = append(infos, WorkflowInfo{
			ID:           id,
			Name:         st.Name,
			Status:       st.Status,
			PlanRevision: st.PlanRevision,
			CreatedAt:    st.CreatedAt,
			UpdatedAt:    st.UpdatedAt,
		})
	}
	sort.Slice(infos, func(i, j int) bool {
		if !infos[i].CreatedAt.Equal(infos[j].CreatedAt) {
			return infos[i].CreatedAt.Before(infos[j].CreatedAt)
		}
		return infos[i].ID < infos[j].ID
	})
	return infos, nil
}

// ResolveWorkflowRef resolves an exact workflow ID first and otherwise a unique
// exact workflow name. Duplicate names are allowed, so an ambiguous name fails
// with the matching IDs; IDs always take precedence over names.
func ResolveWorkflowRef(varRoot, ref string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("state: workflow reference is required")
	}
	ids, err := ListWorkflowIDs(varRoot)
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		if id == ref {
			return id, nil
		}
	}
	var matches []string
	for _, id := range ids {
		st, err := NewStore(varRoot, id).Load()
		if err != nil {
			return "", err
		}
		if st.Name != "" && st.Name == ref {
			matches = append(matches, id)
		}
	}
	sort.Strings(matches)
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("state: workflow %q not found", ref)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("state: workflow name %q is ambiguous; use the workflow id: %s", ref, strings.Join(matches, ", "))
	}
}
