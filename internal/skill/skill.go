// Package skill loads the canonical Markdown lifecycle skills and validates
// structured agent results.
package skill

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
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

var operator = []string{
	"skill-review",
	"project-pickup",
}

func CanonicalNames() []string {
	out := make([]string, len(canonical))
	copy(out, canonical)
	return out
}

func OperatorNames() []string {
	out := make([]string, len(operator))
	copy(out, operator)
	return out
}

func AllNames() []string {
	out := make([]string, 0, len(canonical)+len(operator))
	out = append(out, canonical...)
	out = append(out, operator...)
	return out
}

func IsOperatorName(name string) bool {
	for _, n := range operator {
		if n == name {
			return true
		}
	}
	return false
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
	Name                   string
	Description            string
	Body                   string
	Raw                    string
	Path                   string
	DisableModelInvocation bool
}

func SkillPath(root, name string) string {
	return filepath.Join(root, ".agents", "skills", name, "SKILL.md")
}

func Load(root, name string) (Skill, error) {
	if !ValidName(name) {
		return Skill{}, fmt.Errorf("skill: unknown skill %q", name)
	}
	return loadSkill(root, name, false)
}

func loadSkill(root, name string, operatorSkill bool) (Skill, error) {
	path := SkillPath(root, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, fmt.Errorf("skill: read %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Skill{}, fmt.Errorf("skill: read %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return Skill{}, fmt.Errorf("skill: %s must be a regular file, not a symlink or directory", path)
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
	seen := map[string]bool{}
	manualSet := false
	manualValue := false
	for _, rawLine := range strings.Split(front, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !ok || key == "" {
			return Skill{}, fmt.Errorf("skill: %s has malformed frontmatter line %q", path, line)
		}
		switch key {
		case "name", "description", "disable-model-invocation":
			if seen[key] {
				return Skill{}, fmt.Errorf("skill: %s has duplicate frontmatter field %q", path, key)
			}
			seen[key] = true
			switch key {
			case "name":
				s.Name = value
			case "description":
				s.Description = value
			case "disable-model-invocation":
				switch value {
				case "true":
					manualSet = true
					manualValue = true
				case "false":
					manualSet = true
					manualValue = false
				default:
					return Skill{}, fmt.Errorf("skill: %s frontmatter disable-model-invocation must be true or false", path)
				}
			}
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
	if operatorSkill {
		if !manualSet || !manualValue {
			return Skill{}, fmt.Errorf("skill: %s operator skill must set disable-model-invocation: true", path)
		}
	} else if manualSet && manualValue {
		return Skill{}, fmt.Errorf("skill: %s lifecycle skill must not set disable-model-invocation: true", path)
	}
	s.DisableModelInvocation = manualValue
	s.Body = body
	return s, nil
}

var agentsImportPattern = regexp.MustCompile(`(?:^|[\s@])AGENTS\.md(?:\s|$)`)

func skillNameByte(b byte) bool {
	return b == '-' || b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func contractMentions(content, name string) bool {
	for start := 0; start < len(content); {
		i := strings.Index(content[start:], name)
		if i < 0 {
			return false
		}
		i += start
		beforeOK := i == 0 || !skillNameByte(content[i-1])
		end := i + len(name)
		afterOK := end == len(content) || !skillNameByte(content[end])
		if beforeOK && afterOK {
			return true
		}
		start = i + 1
	}
	return false
}

func requireRealDir(path, rel string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("missing directory %s; restore the canonical skill layout", rel)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s must be a real directory, not a symlink or file", rel)
	}
	return nil
}

func validateAgentDocs(root string, add func(string, ...any)) {
	agents := filepath.Join(root, "AGENTS.md")
	info, err := os.Lstat(agents)
	if err != nil {
		add("missing AGENTS.md at the skills root; restore the authoritative agent instructions")
	} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		add("AGENTS.md must be a regular file, not a symlink or directory")
	} else if data, rerr := os.ReadFile(agents); rerr != nil {
		add("read AGENTS.md: %v", rerr)
	} else if strings.TrimSpace(string(data)) == "" {
		add("AGENTS.md is empty; restore the authoritative agent instructions")
	}

	claude := filepath.Join(root, "CLAUDE.md")
	info, err = os.Lstat(claude)
	if err != nil {
		add("missing CLAUDE.md at the skills root; restore it with an @AGENTS.md import for Claude Code discovery")
	} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		add("CLAUDE.md must be a regular file, not a symlink or directory")
	} else if data, rerr := os.ReadFile(claude); rerr != nil {
		add("read CLAUDE.md: %v", rerr)
	} else if !agentsImportPattern.Match(data) {
		add("CLAUDE.md does not import/reference AGENTS.md (for example `@AGENTS.md`) for Claude Code discovery")
	}
}

// ValidateTree validates the canonical skill tree before provider dispatch:
// required metadata, shared contract, relative Claude symlinks, AGENTS.md and
// CLAUDE.md compatibility, and discovery precedence (declared skills only with
// canonical .agents/skills links). All problems are reported together with a
// remediation step.
func ValidateTree(root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("skill: skills root %s: %w; set DETENT_HOME to the Detent project directory", root, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("skill: skills root %s is not a directory; set DETENT_HOME to the Detent project directory", root)
	}

	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if err := requireRealDir(filepath.Join(root, ".agents"), ".agents"); err != nil {
		add("%v", err)
	}
	skillsDir := filepath.Join(root, ".agents", "skills")
	if err := requireRealDir(skillsDir, ".agents/skills"); err != nil {
		add("%v", err)
	}

	contract := filepath.Join(skillsDir, "CONTRACT.md")
	if cinfo, cerr := os.Lstat(contract); cerr != nil {
		add("missing shared contract .agents/skills/CONTRACT.md; restore it from the canonical Detent checkout")
	} else if cinfo.Mode()&os.ModeSymlink != 0 || !cinfo.Mode().IsRegular() {
		add(".agents/skills/CONTRACT.md must be a regular file, not a symlink or directory")
	} else if data, rerr := os.ReadFile(contract); rerr != nil {
		add("read .agents/skills/CONTRACT.md: %v", rerr)
	} else if strings.TrimSpace(string(data)) == "" {
		add(".agents/skills/CONTRACT.md is empty; restore the shared lifecycle skill contract")
	} else {
		content := string(data)
		for _, name := range AllNames() {
			if !contractMentions(content, name) {
				add("shared contract .agents/skills/CONTRACT.md does not mention declared skill %q; update the contract", name)
			}
		}
	}

	for _, name := range canonical {
		if err := requireRealDir(filepath.Join(skillsDir, name), filepath.ToSlash(filepath.Join(".agents", "skills", name))); err != nil {
			add("%v", err)
		}
		if _, err := loadSkill(root, name, false); err != nil {
			add("%v", err)
		}
	}
	for _, name := range operator {
		if err := requireRealDir(filepath.Join(skillsDir, name), filepath.ToSlash(filepath.Join(".agents", "skills", name))); err != nil {
			add("%v", err)
		}
		if _, err := loadSkill(root, name, true); err != nil {
			add("%v", err)
		}
	}

	declared := map[string]bool{"CONTRACT.md": true}
	for _, name := range AllNames() {
		declared[name] = true
	}
	if entries, rerr := os.ReadDir(skillsDir); rerr == nil {
		for _, e := range entries {
			name := e.Name()
			if name == ".DS_Store" || declared[name] {
				continue
			}
			add("unexpected entry .agents/skills/%s; remove it or add it to the declared lifecycle/operator skill sets and contract", name)
		}
	} else if !os.IsNotExist(rerr) {
		add("read .agents/skills: %v", rerr)
	}

	if err := requireRealDir(filepath.Join(root, ".claude"), ".claude"); err != nil {
		add("%v", err)
	}
	claudeSkills := filepath.Join(root, ".claude", "skills")
	if err := requireRealDir(claudeSkills, ".claude/skills"); err != nil {
		add("%v", err)
	}
	for _, name := range AllNames() {
		link := filepath.Join(claudeSkills, name)
		rel := filepath.ToSlash(filepath.Join(".claude", "skills", name))
		want := filepath.Join("..", "..", ".agents", "skills", name)
		linfo, lerr := os.Lstat(link)
		if lerr != nil {
			add("missing Claude skill symlink %s (run `make install-skills`)", rel)
			continue
		}
		if linfo.Mode()&os.ModeSymlink == 0 {
			add("%s is not a symlink; replace it with a relative symlink to ../../.agents/skills/%s", rel, name)
			continue
		}
		target, rerr := os.Readlink(link)
		if rerr != nil {
			add("read Claude skill symlink %s: %v", rel, rerr)
			continue
		}
		if target != want {
			add("Claude skill symlink %s points to %q, want relative %q; fix it, then run `make install-skills`", rel, target, filepath.ToSlash(want))
			continue
		}
		resolved, rerr := filepath.EvalSymlinks(link)
		if rerr != nil {
			add("Claude skill symlink %s is broken: %v; fix it, then run `make install-skills`", rel, rerr)
			continue
		}
		canonicalDir, cerr := filepath.EvalSymlinks(filepath.Join(skillsDir, name))
		if cerr != nil {
			continue
		}
		if resolved != canonicalDir {
			add("Claude skill symlink %s resolves to %s, want canonical %s", rel, resolved, canonicalDir)
		}
	}
	claudeAllowed := map[string]bool{}
	for _, name := range AllNames() {
		claudeAllowed[name] = true
	}
	if entries, rerr := os.ReadDir(claudeSkills); rerr == nil {
		for _, e := range entries {
			name := e.Name()
			if name == ".DS_Store" || claudeAllowed[name] {
				continue
			}
			add("unexpected Claude skill entry .claude/skills/%s; remove it so it cannot shadow canonical skills", name)
		}
	} else if !os.IsNotExist(rerr) {
		add("read .claude/skills: %v", rerr)
	}

	validateAgentDocs(root, add)

	if len(problems) > 0 {
		return fmt.Errorf("skill: incompatible skill tree at %s before provider dispatch:\n- %s\nremediation: restore the canonical .agents/skills, .claude/skills, AGENTS.md, and CLAUDE.md files in the Detent checkout, then run `make install-skills` and `make verify-skills`", root, strings.Join(problems, "\n- "))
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
