package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/state"
)

const validResult = `{"status":"COMPLETED","summary":"done","artifacts":[{"name":"design.md","content":"ok"}],"findings":[],"open_questions":[],"tasks":[]}`

func TestValidateTreeCanonicalSkills(t *testing.T) {
	root := filepath.Join("..", "..")
	if err := ValidateTree(root); err != nil {
		t.Fatalf("ValidateTree: %v", err)
	}
	for _, name := range CanonicalNames() {
		s, err := Load(root, name)
		if err != nil {
			t.Fatalf("Load(%s): %v", name, err)
		}
		if s.Name != name || s.Description == "" || s.Body == "" {
			t.Fatalf("skill %s invalid: %+v", name, s)
		}
	}
}

func TestOperatorSkillIsNotLifecycleSkill(t *testing.T) {
	root := filepath.Join("..", "..")
	if len(CanonicalNames()) != 8 {
		t.Fatalf("lifecycle skill count = %d, want 8", len(CanonicalNames()))
	}
	if ValidName("skill-review") {
		t.Fatalf("operator skill accepted as lifecycle skill")
	}
	if _, err := Load(root, "skill-review"); err == nil {
		t.Fatalf("expected unknown lifecycle skill error")
	}
}

func TestLoadSkillFailures(t *testing.T) {
	root := t.TempDir()
	if _, err := Load(root, "nope"); err == nil {
		t.Fatalf("expected unknown skill error")
	}
	if _, err := Load(root, "requirements"); err == nil {
		t.Fatalf("expected missing skill file error")
	}
	dir := filepath.Join(root, ".agents", "skills", "requirements")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: other\ndescription: x\n---\nbody\n")
	if _, err := Load(root, "requirements"); err == nil {
		t.Fatalf("expected name mismatch error")
	}
	writeTestFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: requirements\n---\nbody\n")
	if _, err := Load(root, "requirements"); err == nil {
		t.Fatalf("expected missing description error")
	}
	writeTestFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: requirements\ndescription: x\n---\n")
	if _, err := Load(root, "requirements"); err == nil {
		t.Fatalf("expected empty body error")
	}
	writeTestFile(t, filepath.Join(dir, "SKILL.md"), "no frontmatter\n")
	if _, err := Load(root, "requirements"); err == nil {
		t.Fatalf("expected missing frontmatter error")
	}
}

func TestParseStrict(t *testing.T) {
	res, err := ParseStrict([]byte(validResult))
	if err != nil {
		t.Fatalf("valid result: %v", err)
	}
	if res.Status != "COMPLETED" || res.Summary != "done" || len(res.Artifacts) != 1 || res.Tasks == nil {
		t.Fatalf("unexpected result: %+v", res)
	}
	cases := map[string]string{
		"unknown field":    `{"status":"COMPLETED","summary":"x","artifacts":[],"findings":[],"open_questions":[],"tasks":[],"extra":1}`,
		"trailing data":    `{"status":"COMPLETED","summary":"x","artifacts":[],"findings":[],"open_questions":[],"tasks":[]} {}`,
		"missing field":    `{"status":"COMPLETED","summary":"x","artifacts":[],"findings":[],"tasks":[]}`,
		"null array":       `{"status":"COMPLETED","summary":"x","artifacts":null,"findings":[],"open_questions":[],"tasks":[]}`,
		"bad nested field": `{"status":"COMPLETED","summary":"x","artifacts":[{"name":"a","content":"b","x":1}],"findings":[],"open_questions":[],"tasks":[]}`,
		"bad json":         `{`,
	}
	for name, input := range cases {
		if _, err := ParseStrict([]byte(input)); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
}

func TestValidateResultRules(t *testing.T) {
	cases := []struct {
		name     string
		skill    string
		status   string
		findings []string
		qs       []string
		planning bool
		tasks    int
		wantErr  bool
	}{
		{"requirements completed", "requirements", "COMPLETED", []string{}, []string{}, false, 0, false},
		{"prohibited status", "review", "COMPLETED", []string{}, []string{}, false, 0, true},
		{"release prohibited status", "release", "APPROVED", []string{}, []string{}, false, 0, true},
		{"review approved clean", "review", "APPROVED", []string{"looks good"}, []string{}, false, 0, false},
		{"review approved blocking finding", "review", "APPROVED", []string{"BLOCKING: bad"}, []string{}, false, 0, true},
		{"review approved open question", "review", "APPROVED", []string{}, []string{"why?"}, false, 0, true},
		{"release ready blocking", "release", "READY", []string{"MANDATORY fix"}, []string{}, false, 0, true},
		{"completed blocking finding", "implementation", "COMPLETED", []string{"BLOCKER: stuck"}, []string{}, false, 0, true},
		{"non planning with tasks", "implementation", "COMPLETED", []string{}, []string{}, false, 1, true},
		{"planning completed empty tasks", "planning", "COMPLETED", []string{}, []string{}, true, 0, true},
		{"planning completed with task", "planning", "COMPLETED", []string{}, []string{}, true, 1, false},
		{"review blocked with question", "review", "BLOCKED", []string{}, []string{"which?"}, false, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Result{
				Status:        tc.status,
				Summary:       "summary",
				Artifacts:     []ArtifactContent{},
				Findings:      append([]string{}, tc.findings...),
				OpenQuestions: append([]string{}, tc.qs...),
				Tasks:         []state.TaskSpec{},
			}
			for i := 0; i < tc.tasks; i++ {
				r.Tasks = append(r.Tasks, state.TaskSpec{Key: "t"})
			}
			err := ValidateResult(tc.skill, r, tc.planning)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
	emptySummary := Result{Status: "COMPLETED", Summary: " ", Artifacts: []ArtifactContent{}, Findings: []string{}, OpenQuestions: []string{}, Tasks: []state.TaskSpec{}}
	if err := ValidateResult("requirements", emptySummary, false); err == nil {
		t.Fatalf("expected empty summary error")
	}
	badName := Result{Status: "COMPLETED", Summary: "ok", Artifacts: []ArtifactContent{{Name: "../x", Content: "x"}}, Findings: []string{}, OpenQuestions: []string{}, Tasks: []state.TaskSpec{}}
	if err := ValidateResult("requirements", badName, false); err == nil {
		t.Fatalf("expected bad artifact name error")
	}
}

func TestSchemaForSkill(t *testing.T) {
	schema := SchemaForSkill("review")
	for _, want := range []string{`"APPROVED"`, `"CHANGES_REQUIRED"`, `"additionalProperties": false`, `"max_attempts"`} {
		if !strings.Contains(schema, want) {
			t.Fatalf("schema missing %q: %s", want, schema)
		}
	}
	if strings.Contains(schema, `"COMPLETED"`) {
		t.Fatalf("review schema must not allow COMPLETED")
	}
	if !strings.Contains(SchemaForSkill("planning"), `"COMPLETED"`) {
		t.Fatalf("planning schema must allow COMPLETED")
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
