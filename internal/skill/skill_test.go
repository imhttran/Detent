package skill

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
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
	if got := len(OperatorNames()); got != 2 {
		t.Fatalf("operator skill count = %d, want 2", got)
	}
	if got := len(AllNames()); got != 10 {
		t.Fatalf("declared skill count = %d, want 10", got)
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
	if !IsOperatorName("skill-review") || IsOperatorName("requirements") {
		t.Fatalf("operator skill classification wrong")
	}
	if _, err := Load(root, "skill-review"); err == nil {
		t.Fatalf("expected unknown lifecycle skill error")
	}
}

func writeSkillTree(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, ".agents", "skills", "CONTRACT.md"), "# Shared contract\n\nLifecycle skills: requirements architecture planning implementation testing review documentation release.\nOperator skills: skill-review project-pickup.\n")
	for _, name := range AllNames() {
		dir := filepath.Join(root, ".agents", "skills", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		manual := ""
		if IsOperatorName(name) {
			manual = "disable-model-invocation: true\n"
		}
		content := "---\nname: " + name + "\ndescription: Test skill " + name + ".\n" + manual + "---\n\n# " + name + "\n\nTest body.\n"
		writeTestFile(t, filepath.Join(dir, "SKILL.md"), content)
	}
	if err := os.MkdirAll(filepath.Join(root, ".claude", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range AllNames() {
		if err := os.Symlink(filepath.Join("..", "..", ".agents", "skills", name), filepath.Join(root, ".claude", "skills", name)); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(root, "AGENTS.md"), "# Agents\n")
	writeTestFile(t, filepath.Join(root, "CLAUDE.md"), "@AGENTS.md\n")
}

func TestValidateTreeRejectsIncompatibleTree(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, root string)
		want   string
	}{
		{
			name: "missing lifecycle skill",
			mutate: func(t *testing.T, root string) {
				if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "requirements")); err != nil {
					t.Fatal(err)
				}
			},
			want: "missing directory .agents/skills/requirements",
		},
		{
			name: "missing operator skill",
			mutate: func(t *testing.T, root string) {
				if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "project-pickup")); err != nil {
					t.Fatal(err)
				}
			},
			want: "missing directory .agents/skills/project-pickup",
		},
		{
			name: "operator skill not manual",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, ".agents", "skills", "skill-review", "SKILL.md"), "---\nname: skill-review\ndescription: x\n---\nbody\n")
			},
			want: "operator skill must set disable-model-invocation: true",
		},
		{
			name: "lifecycle skill marked manual",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, ".agents", "skills", "review", "SKILL.md"), "---\nname: review\ndescription: x\ndisable-model-invocation: true\n---\nbody\n")
			},
			want: "lifecycle skill must not set disable-model-invocation: true",
		},
		{
			name: "malformed manual flag",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, ".agents", "skills", "project-pickup", "SKILL.md"), "---\nname: project-pickup\ndescription: x\ndisable-model-invocation: yes\n---\nbody\n")
			},
			want: "disable-model-invocation must be true or false",
		},
		{
			name: "duplicate frontmatter field",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, ".agents", "skills", "requirements", "SKILL.md"), "---\nname: requirements\nname: requirements\ndescription: x\n---\nbody\n")
			},
			want: "duplicate frontmatter field",
		},
		{
			name: "unexpected canonical skill",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, ".agents", "skills", "extra", "SKILL.md"), "---\nname: extra\ndescription: x\n---\nbody\n")
			},
			want: "unexpected entry .agents/skills/extra",
		},
		{
			name: "unexpected Claude skill",
			mutate: func(t *testing.T, root string) {
				if err := os.Symlink("../../.agents/skills/review", filepath.Join(root, ".claude", "skills", "extra")); err != nil {
					t.Fatal(err)
				}
			},
			want: "unexpected Claude skill entry .claude/skills/extra",
		},
		{
			name: "missing Claude symlink",
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(root, ".claude", "skills", "release")); err != nil {
					t.Fatal(err)
				}
			},
			want: "missing Claude skill symlink .claude/skills/release",
		},
		{
			name: "wrong Claude symlink",
			mutate: func(t *testing.T, root string) {
				link := filepath.Join(root, ".claude", "skills", "release")
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../../.agents/skills/testing", link); err != nil {
					t.Fatal(err)
				}
			},
			want: "Claude skill symlink .claude/skills/release points to",
		},
		{
			name: "Claude path not a symlink",
			mutate: func(t *testing.T, root string) {
				link := filepath.Join(root, ".claude", "skills", "release")
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(link, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			want: ".claude/skills/release is not a symlink",
		},
		{
			name: "SKILL.md symlink",
			mutate: func(t *testing.T, root string) {
				path := filepath.Join(root, ".agents", "skills", "review", "SKILL.md")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../testing/SKILL.md", path); err != nil {
					t.Fatal(err)
				}
			},
			want: "must be a regular file, not a symlink or directory",
		},
		{
			name: "missing contract",
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(root, ".agents", "skills", "CONTRACT.md")); err != nil {
					t.Fatal(err)
				}
			},
			want: "missing shared contract .agents/skills/CONTRACT.md",
		},
		{
			name: "empty contract",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, ".agents", "skills", "CONTRACT.md"), " \n\t\n")
			},
			want: ".agents/skills/CONTRACT.md is empty",
		},
		{
			name: "contract omits declared skill",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, ".agents", "skills", "CONTRACT.md"), "# Shared contract\n\nLifecycle skills only.\n")
			},
			want: "does not mention declared skill",
		},
		{
			name: "missing AGENTS.md",
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(root, "AGENTS.md")); err != nil {
					t.Fatal(err)
				}
			},
			want: "missing AGENTS.md",
		},
		{
			name: "missing CLAUDE.md",
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(root, "CLAUDE.md")); err != nil {
					t.Fatal(err)
				}
			},
			want: "missing CLAUDE.md",
		},
		{
			name: "CLAUDE.md missing AGENTS.md import",
			mutate: func(t *testing.T, root string) {
				writeTestFile(t, filepath.Join(root, "CLAUDE.md"), "See ../AGENTS.md.bak\n")
			},
			want: "CLAUDE.md does not import/reference AGENTS.md",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeSkillTree(t, root)
			tc.mutate(t, root)
			err := ValidateTree(root)
			if err == nil {
				t.Fatalf("expected validation error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "remediation") {
				t.Fatalf("error lacks remediation: %v", err)
			}
		})
	}
}

func snapshotSkillTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if d.Type()&os.ModeSymlink != 0 {
			target, lerr := os.Readlink(path)
			if lerr != nil {
				return lerr
			}
			out[rel] = "link:" + target
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		out[rel] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestValidateTreeAgentRuntimeCompatibility(t *testing.T) {
	root := t.TempDir()
	writeSkillTree(t, root)
	if err := ValidateTree(root); err != nil {
		t.Fatalf("ValidateTree: %v", err)
	}

	globalHome := t.TempDir()
	writeTestFile(t, filepath.Join(globalHome, ".claude", "settings.json"), "{\"model\":\"sentinel\"}\n")
	writeTestFile(t, filepath.Join(globalHome, ".ollama", "config.json"), "sentinel\n")
	globalSkill := filepath.Join(globalHome, ".claude", "skills", "implementation", "SKILL.md")
	writeTestFile(t, globalSkill, "---\nname: implementation\ndescription: global sentinel\n---\nGLOBAL SENTINEL\n")
	t.Setenv("HOME", globalHome)
	before := snapshotSkillTree(t, globalHome)

	for _, name := range AllNames() {
		canonical, err := os.ReadFile(SkillPath(root, name))
		if err != nil {
			t.Fatal(err)
		}
		claudeDiscovered, err := os.ReadFile(filepath.Join(root, ".claude", "skills", name, "SKILL.md"))
		if err != nil {
			t.Fatalf("Claude Code discovery for %s: %v", name, err)
		}
		if !bytes.Equal(claudeDiscovered, canonical) {
			t.Fatalf("Claude discovery for %s differs from canonical .agents/skills content", name)
		}
		if bytes.Contains(claudeDiscovered, []byte("GLOBAL SENTINEL")) {
			t.Fatalf("Claude discovery for %s used global skill content", name)
		}
		if _, err := os.Stat(SkillPath(root, name)); err != nil {
			t.Fatalf("AGENTS.md-compatible canonical discovery for %s: %v", name, err)
		}
	}
	agents, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agents), "Agents") {
		t.Fatalf("AGENTS.md discovery content missing: %q %v", agents, err)
	}
	claude, err := os.ReadFile(filepath.Join(root, "CLAUDE.md"))
	if err != nil || !strings.Contains(string(claude), "@AGENTS.md") {
		t.Fatalf("CLAUDE.md import missing: %q %v", claude, err)
	}
	if err := ValidateTree(root); err != nil {
		t.Fatalf("ValidateTree after discovery: %v", err)
	}
	if after := snapshotSkillTree(t, globalHome); !reflect.DeepEqual(before, after) {
		t.Fatalf("global configuration changed during skill discovery validation")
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
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
