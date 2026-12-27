package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStackExamples checks that every supported stack example is plain
// detent.json: argv arrays that name the stack's own toolchain directly, never
// a shell, with no Detent-side language logic.
func TestStackExamples(t *testing.T) {
	toolchain := map[string]string{"go": "go", "java": "java", "rust": "cargo", "python": "python3"}
	for stack, bin := range toolchain {
		dir := filepath.Join("..", "..", "examples", "stacks", stack)
		target, err := Load(dir)
		if err != nil {
			t.Fatalf("%s: %v", stack, err)
		}
		for name, argv := range map[string][]string{"verify": target.Verification.Verify, "verify_all": target.Verification.VerifyAll} {
			if argv[0] != bin {
				t.Errorf("%s %s runs %q, want %q", stack, name, argv[0], bin)
			}
		}
		ignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
		if err != nil || !strings.Contains("\n"+string(ignore), "\nvar/\n") {
			t.Errorf("%s: target must gitignore var/: %v", stack, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join("..", "..", "examples", "stacks"))
	if err != nil || len(entries) != len(toolchain) {
		t.Fatalf("examples/stacks has %d entries (err %v), test covers %d", len(entries), err, len(toolchain))
	}
}

// TestStackConfigRejectsUnsafe covers the failure modes that apply to every
// stack: shell-free argv, report and scope paths that escape the repository.
func TestStackConfigRejectsUnsafe(t *testing.T) {
	base := `{"verification":{"verify":%s,"verify_all":["go","test"]},"reports":%s,"authorized_write_scopes":["src/"]}`
	for _, c := range []struct{ verify, reports, want string }{
		{`[]`, `[]`, "non-empty argv"},
		{`["go",""]`, `[]`, "must not be empty"},
		{`["go","test"]`, `["../out.txt"]`, "escapes"},
		{`["go","test"]`, `["/abs/out.txt"]`, "relative"},
	} {
		_, err := Parse([]byte(strings.Replace(strings.Replace(base, "%s", c.verify, 1), "%s", c.reports, 1)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("verify=%s reports=%s: err = %v, want %q", c.verify, c.reports, err, c.want)
		}
	}
}
