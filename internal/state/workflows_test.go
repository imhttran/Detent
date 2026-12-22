package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeWorkflowName(t *testing.T) {
	longOK := strings.Repeat("é", MaxWorkflowNameRunes)
	valid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"  Release train  ", "Release train"},
		{"café 🚀 / <draft> \"quoted\"", "café 🚀 / <draft> \"quoted\""},
		{"spaced   inside", "spaced   inside"},
		{longOK, longOK},
	}
	for _, tc := range valid {
		got, err := NormalizeWorkflowName(tc.in)
		if err != nil {
			t.Errorf("NormalizeWorkflowName(%q) error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeWorkflowName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"   ",
		"\t",
		"line\nbreak",
		"carriage\rreturn",
		"nul\x00byte",
		"tab\tinside",
		"bidi\u202eoverride",
		"zero\u200bwidth",
		"line\u2028separator",
		"para\u2029separator",
		longOK + "x",
		string([]byte{0xff, 0xfe}),
	}
	for _, in := range invalid {
		if _, err := NormalizeWorkflowName(in); err == nil {
			t.Errorf("NormalizeWorkflowName(%q) succeeded, want error", in)
		}
	}
}

func TestListWorkflowsIncludesLegacyRecordWithoutName(t *testing.T) {
	varRoot := t.TempDir()
	store := NewStore(varRoot, "wf-legacy")
	legacy := `{
  "version": 1,
  "id": "wf-legacy",
  "request": "legacy request",
  "provider": "mock",
  "origin": "MOCK",
  "status": "completed",
  "plan_revision": 2,
  "created_at": "2026-12-20T10:00:00Z",
  "updated_at": "2026-12-20T11:00:00Z"
}`
	if err := os.MkdirAll(store.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.StatePath(), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := store.Load()
	if err != nil {
		t.Fatalf("load legacy state: %v", err)
	}
	if st.ID != "wf-legacy" || st.Name != "" {
		t.Fatalf("legacy state = id %q name %q", st.ID, st.Name)
	}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"name"`) {
		t.Fatalf("legacy state gained a name field: %s", data)
	}

	infos, err := ListWorkflows(varRoot)
	if err != nil {
		t.Fatalf("list workflows: %v", err)
	}
	if len(infos) != 1 || infos[0].ID != "wf-legacy" || infos[0].Name != "" || infos[0].Status != StatusCompleted || infos[0].PlanRevision != 2 {
		t.Fatalf("legacy workflow info = %+v", infos)
	}
	id, err := ResolveWorkflowRef(varRoot, "wf-legacy")
	if err != nil || id != "wf-legacy" {
		t.Fatalf("resolve legacy id = %q, %v", id, err)
	}
}

func TestListWorkflowsDeterministicOrder(t *testing.T) {
	varRoot := t.TempDir()
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	saveNamedWorkflow(t, varRoot, "wf-b", "Beta", base.Add(time.Minute))
	saveNamedWorkflow(t, varRoot, "wf-a2", "Dup", base)
	saveNamedWorkflow(t, varRoot, "wf-a1", "Dup", base)

	infos, err := ListWorkflows(varRoot)
	if err != nil {
		t.Fatalf("list workflows: %v", err)
	}
	if len(infos) != 3 {
		t.Fatalf("workflow count = %d, want 3", len(infos))
	}
	wantIDs := []string{"wf-a1", "wf-a2", "wf-b"}
	for i, want := range wantIDs {
		if infos[i].ID != want {
			t.Fatalf("workflow[%d] = %q, want %q (order %+v)", i, infos[i].ID, want, infos)
		}
	}
	if infos[0].Name != "Dup" || infos[1].Name != "Dup" || infos[2].Name != "Beta" {
		t.Fatalf("names = %+v", infos)
	}
}

func TestResolveWorkflowRefDuplicatesPrecedenceAndSpecialCharacters(t *testing.T) {
	varRoot := t.TempDir()
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	special := "café / 2026 🚀 <draft> \"quoted\""
	pathLike := "../escape/name"

	saveNamedWorkflow(t, varRoot, "wf-1", "Release train", base)
	saveNamedWorkflow(t, varRoot, "wf-2", "Release train", base.Add(time.Second))
	saveNamedWorkflow(t, varRoot, "wf-3", "shared", base.Add(2*time.Second))
	saveNamedWorkflow(t, varRoot, "shared", "ID wins", base.Add(3*time.Second))
	saveNamedWorkflow(t, varRoot, "wf-4", special, base.Add(4*time.Second))
	saveNamedWorkflow(t, varRoot, "wf-5", pathLike, base.Add(5*time.Second))

	if _, err := ResolveWorkflowRef(varRoot, "Release train"); err == nil {
		t.Fatalf("duplicate name resolved without an ambiguity error")
	} else {
		msg := err.Error()
		if !strings.Contains(msg, "ambiguous") || !strings.Contains(msg, "wf-1, wf-2") {
			t.Fatalf("duplicate name error = %q, want ambiguity listing wf-1, wf-2", msg)
		}
	}

	// Exact workflow IDs take precedence over another workflow's name.
	if id, err := ResolveWorkflowRef(varRoot, "shared"); err != nil || id != "shared" {
		t.Fatalf("id precedence = %q, %v; want shared", id, err)
	}
	if id, err := ResolveWorkflowRef(varRoot, special); err != nil || id != "wf-4" {
		t.Fatalf("special-character name = %q, %v; want wf-4", id, err)
	}
	if id, err := ResolveWorkflowRef(varRoot, pathLike); err != nil || id != "wf-5" {
		t.Fatalf("path-like name = %q, %v; want wf-5", id, err)
	}
	if _, err := os.Stat(filepath.Join(varRoot, "workflows", "wf-5", "state.json")); err != nil {
		t.Fatalf("path-like name changed the workflow state location: %v", err)
	}
	if _, err := ResolveWorkflowRef(varRoot, ""); err == nil {
		t.Fatalf("empty workflow reference resolved")
	}
	if _, err := ResolveWorkflowRef(varRoot, "missing"); err == nil {
		t.Fatalf("unknown workflow reference resolved")
	}
	if _, err := ResolveWorkflowRef(varRoot, "../../outside"); err == nil {
		t.Fatalf("path traversal reference resolved")
	}
}

func TestComputeMetricsWorkflowNames(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	events := []Event{
		{Seq: 1, Time: base, Workflow: "named", Type: EventWorkflowStarted, Origin: OriginMock, Detail: map[string]any{"name": "Release train"}},
		{Seq: 2, Time: base.Add(time.Second), Workflow: "named", Type: EventWorkflowStarted, Outcome: "resumed", Origin: OriginMock, Detail: map[string]any{"name": "Release train"}},
		{Seq: 3, Time: base, Workflow: "legacy", Type: EventWorkflowStarted, Origin: OriginMock},
		{Seq: 4, Time: base, Workflow: "baddetail", Type: EventWorkflowStarted, Origin: OriginMock, Detail: map[string]any{"name": 42}},
	}
	m := ComputeMetrics(events)
	got := map[string]string{}
	for _, ws := range m.WorkflowDetails {
		got[ws.ID] = ws.Name
	}
	if got["named"] != "Release train" || got["legacy"] != "" || got["baddetail"] != "" {
		t.Fatalf("workflow names = %+v", got)
	}
	legacyJSON, err := json.Marshal(WorkflowSummary{ID: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacyJSON), `"name"`) {
		t.Fatalf("unnamed workflow summary serialized a name: %s", legacyJSON)
	}
}

func saveNamedWorkflow(t *testing.T, varRoot, id, name string, created time.Time) {
	t.Helper()
	st := NewState(id, "request for "+id, "mock", OriginMock, created)
	st.Name = name
	if err := NewStore(varRoot, id).Save(st); err != nil {
		t.Fatalf("save workflow %s: %v", id, err)
	}
}
