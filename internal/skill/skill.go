// Package skill loads the canonical Markdown lifecycle skills and validates
// structured agent results.
package skill

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/imhttran/Detent/internal/state"
)

var canonical = []string{
	"requirements",
	"architecture",
	"planning",
	"implementation",
	"testing",
	"review",
	"documentation",
	"release",
}

func CanonicalNames() []string {
	out := make([]string, len(canonical))
	copy(out, canonical)
	return out
}

func ValidName(name string) bool {
	for _, n := range canonical {
		if n == name {
			return true
		}
	}
	return false
}

type Skill struct {
	Name        string
	Description string
	Body        string
	Raw         string
	Path        string
}

func SkillPath(root, name string) string {
	return filepath.Join(root, ".agents", "skills", name, "SKILL.md")
}

func Load(root, name string) (Skill, error) {
	if !ValidName(name) {
		return Skill{}, fmt.Errorf("skill: unknown skill %q", name)
	}
	path := SkillPath(root, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, fmt.Errorf("skill: read %s: %w", path, err)
	}
	s := Skill{Raw: string(data), Path: path}
	text := string(data)
	if !strings.HasPrefix(text, "---\n") {
		return Skill{}, fmt.Errorf("skill: %s missing frontmatter", path)
	}
	rest := strings.TrimPrefix(text, "---\n")
	idx := strings.Index(rest, "\n---\n")
	if idx < 0 {
		return Skill{}, fmt.Errorf("skill: %s frontmatter not terminated", path)
	}
	front := rest[:idx]
	body := strings.TrimSpace(rest[idx+5:])
	for _, line := range strings.Split(front, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "name:"):
			s.Name = strings.TrimSpace(strings.TrimPrefix(line, "name:"))
		case strings.HasPrefix(line, "description:"):
			s.Description = strings.TrimSpace(strings.TrimPrefix(line, "description:"))
		}
	}
	if s.Name != name {
		return Skill{}, fmt.Errorf("skill: %s frontmatter name = %q, want %q", path, s.Name, name)
	}
	if s.Description == "" {
		return Skill{}, fmt.Errorf("skill: %s missing description", path)
	}
	if body == "" {
		return Skill{}, fmt.Errorf("skill: %s has empty body", path)
	}
	s.Body = body
	return s, nil
}

// ValidateTree checks all canonical skills, frontmatter, and Claude symlinks.
func ValidateTree(root string) error {
	for _, name := range canonical {
		if _, err := Load(root, name); err != nil {
			return err
		}
		link := filepath.Join(root, ".claude", "skills", name)
		info, err := os.Lstat(link)
		if err != nil {
			return fmt.Errorf("skill: missing Claude symlink %s: %w", link, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("skill: %s is not a symlink", link)
		}
		target, err := os.Readlink(link)
		if err != nil {
			return fmt.Errorf("skill: readlink %s: %w", link, err)
		}
		if target != filepath.Join("..", "..", ".agents", "skills", name) {
			return fmt.Errorf("skill: %s points to %q, want canonical relative symlink", link, target)
		}
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			return fmt.Errorf("skill: resolve %s: %w", link, err)
		}
		canonicalDir, err := filepath.EvalSymlinks(filepath.Join(root, ".agents", "skills", name))
		if err != nil {
			return fmt.Errorf("skill: resolve canonical %s: %w", name, err)
		}
		if resolved != canonicalDir {
			return fmt.Errorf("skill: %s resolves to %s, want %s", link, resolved, canonicalDir)
		}
	}
	return nil
}

type ArtifactContent struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type Result struct {
	Status        string            `json:"status"`
	Summary       string            `json:"summary"`
	Artifacts     []ArtifactContent `json:"artifacts"`
	Findings      []string          `json:"findings"`
	OpenQuestions []string          `json:"open_questions"`
	Tasks         []state.TaskSpec  `json:"tasks"`
	// AffectedTasks is optional: the plan tasks a rejecting review faults.
	AffectedTasks []string `json:"affected_tasks,omitempty"`
}

func statusesFor(skillName string) []string {
	switch skillName {
	case "review":
		return []string{"APPROVED", "CHANGES_REQUIRED", "BLOCKED", "FAILED"}
	case "release":
		return []string{"READY", "BLOCKED", "FAILED"}
	default:
		return []string{"COMPLETED", "BLOCKED", "FAILED"}
	}
}

// ParseStrict parses the exact result contract: required fields, no unknown
// fields, no trailing data, and no JSON nulls for arrays.
func ParseStrict(data []byte) (Result, error) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return Result{}, fmt.Errorf("result: invalid JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return Result{}, fmt.Errorf("result: trailing data after JSON object")
		}
		return Result{}, fmt.Errorf("result: trailing data after JSON object: %w", err)
	}
	required := []string{"status", "summary", "artifacts", "findings", "open_questions", "tasks"}
	for _, key := range required {
		v, ok := raw[key]
		if !ok {
			return Result{}, fmt.Errorf("result: missing required field %q", key)
		}
		if strings.TrimSpace(string(v)) == "null" {
			return Result{}, fmt.Errorf("result: field %q must not be null", key)
		}
	}
	var res Result
	dec2 := json.NewDecoder(strings.NewReader(string(data)))
	dec2.DisallowUnknownFields()
	if err := dec2.Decode(&res); err != nil {
		return Result{}, fmt.Errorf("result: decode: %w", err)
	}
	if res.Artifacts == nil {
		res.Artifacts = []ArtifactContent{}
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
	return res, nil
}

func IsBlockingFinding(f string) bool {
	s := strings.ToUpper(strings.TrimSpace(f))
	return strings.HasPrefix(s, "BLOCKING") || strings.HasPrefix(s, "BLOCKER") || strings.HasPrefix(s, "MANDATORY")
}

func HasBlockingFinding(findings []string) bool {
	for _, f := range findings {
		if IsBlockingFinding(f) {
			return true
		}
	}
	return false
}

func ValidateResult(skillName string, res Result, planning bool) error {
	if !ValidName(skillName) {
		return fmt.Errorf("result: unknown skill %q", skillName)
	}
	allowed := statusesFor(skillName)
	okStatus := false
	for _, s := range allowed {
		if res.Status == s {
			okStatus = true
			break
		}
	}
	if !okStatus {
		return fmt.Errorf("result: skill %s does not allow status %q (allowed: %s)", skillName, res.Status, strings.Join(allowed, ", "))
	}
	if strings.TrimSpace(res.Summary) == "" {
		return fmt.Errorf("result: summary must not be empty")
	}
	seen := map[string]bool{}
	for _, a := range res.Artifacts {
		if err := state.ValidateArtifactName(a.Name); err != nil {
			return fmt.Errorf("result: %w", err)
		}
		if seen[a.Name] {
			return fmt.Errorf("result: duplicate artifact name %q", a.Name)
		}
		seen[a.Name] = true
	}
	if !planning && len(res.Tasks) > 0 {
		return fmt.Errorf("result: skill %s must return an empty tasks array", skillName)
	}
	if planning && res.Status == "COMPLETED" && len(res.Tasks) == 0 {
		return fmt.Errorf("result: planning COMPLETED requires a non-empty tasks array")
	}
	if len(res.AffectedTasks) > 0 && (skillName != "review" || res.Status != "CHANGES_REQUIRED") {
		return fmt.Errorf("result: affected_tasks is only allowed on a review with status CHANGES_REQUIRED")
	}
	blocking := HasBlockingFinding(res.Findings)
	hasQuestions := len(res.OpenQuestions) > 0
	if (skillName == "review" && res.Status == "APPROVED") || (skillName == "release" && res.Status == "READY") {
		if blocking {
			return fmt.Errorf("result: %s cannot include blocking findings", res.Status)
		}
		if hasQuestions {
			return fmt.Errorf("result: %s cannot include open questions", res.Status)
		}
	}
	if (skillName == "review" || skillName == "release") && hasQuestions && res.Status != "BLOCKED" {
		return fmt.Errorf("result: open questions require BLOCKED status for %s", skillName)
	}
	if (res.Status == "COMPLETED" || res.Status == "APPROVED" || res.Status == "READY") && blocking {
		return fmt.Errorf("result: status %s cannot include blocking findings", res.Status)
	}
	return nil
}

const schemaTemplate = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["status", "summary", "artifacts", "findings", "open_questions", "tasks"],
  "properties": {
    "status": {"type": "string", "enum": %s},
    "summary": {"type": "string"},
    "artifacts": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["name", "content"],
        "properties": {
          "name": {"type": "string"},
          "content": {"type": "string"}
        }
      }
    },
    "findings": {"type": "array", "items": {"type": "string"}},
    "open_questions": {"type": "array", "items": {"type": "string"}},
    "affected_tasks": {"type": "array", "items": {"type": "string"}},
    "tasks": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["key", "title", "skill", "objective", "depends_on", "mutating", "write_scope", "max_attempts", "high_impact"],
        "properties": {
          "key": {"type": "string"},
          "title": {"type": "string"},
          "skill": {"type": "string", "enum": %s},
          "objective": {"type": "string"},
          "depends_on": {"type": "array", "items": {"type": "string"}},
          "mutating": {"type": "boolean"},
          "write_scope": {"type": "array", "items": {"type": "string"}},
          "max_attempts": {"type": "integer", "minimum": 1, "maximum": 3},
          "high_impact": {"type": "boolean"}
        }
      }
    }
  }
}`

// SchemaForSkill returns the strict JSON schema passed to Claude Code for the
// skill's allowed result statuses and task shape.
func SchemaForSkill(skillName string) string {
	statusEnum, _ := json.Marshal(statusesFor(skillName))
	skillEnum, _ := json.Marshal(canonical)
	return fmt.Sprintf(schemaTemplate, string(statusEnum), string(skillEnum))
}
