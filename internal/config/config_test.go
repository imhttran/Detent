package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validConfig = `{
  "verification": {
    "format": ["./scripts/format.sh"],
    "verify": ["./scripts/verify.sh"],
    "verify_all": ["./scripts/verify-all.sh"]
  },
  "reports": ["reports/verify.txt"],
  "authorized_write_scopes": ["README.md", "notes/"],
  "protected_paths": ["scripts/"],
  "brownfield_paths": ["src/"],
  "planning_constraints": [
    {
      "name": "README changes include notes",
      "when_writing": ["README.md"],
      "requires": ["notes/changes.md"]
    }
  ]
}`

func TestParseValidAndDefaults(t *testing.T) {
	target, err := Parse([]byte(validConfig))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := strings.Join(target.Verification.WarmCommand(), " "); got != "./scripts/verify-all.sh" {
		t.Fatalf("default warm command = %q", got)
	}
	if got := strings.Join(target.Verification.BaselineCommand(), " "); got != "./scripts/verify.sh" {
		t.Fatalf("default baseline command = %q", got)
	}
	if len(target.AuthorizedWriteScopes) != 2 || target.Reports[0] != "reports/verify.txt" {
		t.Fatalf("unexpected target: %+v", target)
	}
	if len(target.PlanningConstraints) != 1 || target.PlanningConstraints[0].Name != "README changes include notes" {
		t.Fatalf("planning constraints not parsed: %+v", target.PlanningConstraints)
	}
}

func TestParseRejectsInvalidConfig(t *testing.T) {
	cases := map[string]string{
		"unknown field":                `{"verification":{"verify":["v"],"verify_all":["a"],"extra":1},"authorized_write_scopes":["README.md"]}`,
		"trailing data":                validConfig + `{}`,
		"missing verify":               `{"verification":{"verify_all":["a"]},"authorized_write_scopes":["README.md"]}`,
		"missing verify_all":           `{"verification":{"verify":["v"]},"authorized_write_scopes":["README.md"]}`,
		"empty command":                `{"verification":{"verify":[],"verify_all":["a"]},"authorized_write_scopes":["README.md"]}`,
		"empty command argument":       `{"verification":{"verify":["v",""],"verify_all":["a"]},"authorized_write_scopes":["README.md"]}`,
		"empty authorized scopes":      `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":[]}`,
		"escaping scope":               `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["../x"]}`,
		"absolute scope":               `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["/src/"]}`,
		"backslash scope":              `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["src\\x"]}`,
		"escaping report":              `{"verification":{"verify":["v"],"verify_all":["a"]},"reports":["../out.txt"],"authorized_write_scopes":["README.md"]}`,
		"empty infra pattern":          `{"verification":{"verify":["v"],"verify_all":["a"],"infrastructure_patterns":[""]},"authorized_write_scopes":["README.md"]}`,
		"constraint empty trigger":     `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["README.md"],"planning_constraints":[{"when_writing":[],"requires":["README.md"]}]}`,
		"constraint empty requires":    `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["README.md"],"planning_constraints":[{"when_writing":["README.md"],"requires":[]}]}`,
		"constraint escaping path":     `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["README.md"],"planning_constraints":[{"when_writing":["README.md"],"requires":["../x"]}]}`,
		"constraint unauthorized":      `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["README.md"],"planning_constraints":[{"when_writing":["README.md"],"requires":["src/main.go"]}]}`,
		"constraint protected":         `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["README.md","Makefile"],"planning_constraints":[{"when_writing":["README.md"],"requires":["Makefile"]}]}`,
		"constraint protected trigger": `{"verification":{"verify":["v"],"verify_all":["a"]},"authorized_write_scopes":["README.md","Makefile"],"planning_constraints":[{"when_writing":["Makefile"],"requires":["README.md"]}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(body)); err == nil {
				t.Fatalf("expected parse error for %s", name)
			}
		})
	}
}

func TestVerificationValidate(t *testing.T) {
	valid := Verification{Verify: []string{"v"}, VerifyAll: []string{"a"}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid verification rejected: %v", err)
	}
	cases := map[string]Verification{
		"missing verify":      {VerifyAll: []string{"a"}},
		"missing verify_all":  {Verify: []string{"v"}},
		"empty executable":    {Verify: []string{" "}, VerifyAll: []string{"a"}},
		"empty argument":      {Verify: []string{"v", ""}, VerifyAll: []string{"a"}},
		"nul argument":        {Verify: []string{"v", "x\x00y"}, VerifyAll: []string{"a"}},
		"empty warm":          {Warm: []string{""}, Verify: []string{"v"}, VerifyAll: []string{"a"}},
		"empty format":        {Format: []string{""}, Verify: []string{"v"}, VerifyAll: []string{"a"}},
		"empty infra pattern": {Verify: []string{"v"}, VerifyAll: []string{"a"}, InfrastructurePatterns: []string{" "}},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected verification validation error for %s", name)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), FileName) {
		t.Fatalf("expected actionable missing-config error, got %v", err)
	}
}

func TestLoadReadsFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, FileName), []byte(validConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	target, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if target.Verification.Verify[0] != "./scripts/verify.sh" {
		t.Fatalf("unexpected verification: %+v", target.Verification)
	}
}
