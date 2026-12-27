package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeContractFile(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, ".agents", "skills")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "CONTRACT.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsNeverComeFromTheWorkingDirectory(t *testing.T) {
	target := t.TempDir()
	writeContractFile(t, target)
	t.Chdir(target)
	t.Setenv("DETENT_HOME", "")
	if got, err := skillsRoot(); err == nil {
		t.Fatalf("loaded skills from %s", got)
	}
	t.Setenv("DETENT_HOME", target)
	if _, err := skillsRoot(); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsRootPrecedence(t *testing.T) {
	cwd := t.TempDir()
	writeContractFile(t, cwd)
	explicit := t.TempDir()
	writeContractFile(t, explicit)
	t.Chdir(cwd)
	t.Setenv("DETENT_HOME", explicit)
	got, err := skillsRoot()
	if err != nil {
		t.Fatalf("skillsRoot: %v", err)
	}
	if got != explicit {
		t.Fatalf("skillsRoot = %q, want explicit DETENT_HOME %q", got, explicit)
	}
	missing := t.TempDir()
	t.Setenv("DETENT_HOME", missing)
	if got, err := skillsRoot(); err == nil {
		t.Fatalf("explicit invalid DETENT_HOME fell back to %q", got)
	}
}

func TestPreflightRejectsIncompatibleSkillsBeforeProviderProbes(t *testing.T) {
	for _, key := range []string{
		"DETENT_PRIMARY_PROVIDER", "DETENT_PRIMARY_MODEL", "DETENT_FALLBACK_PROVIDER", "DETENT_FALLBACK_MODEL",
		"DETENT_REVIEWER_PROVIDER", "DETENT_REVIEWER_MODEL", "DETENT_FALLBACK_ENABLED", "DETENT_CLAUDE_BIN", "DETENT_OLLAMA_BIN",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("DETENT_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	writeContractFile(t, root)
	t.Setenv("DETENT_HOME", root)
	t.Chdir(t.TempDir())
	_, stderr, code := captureOutput(t, func() int {
		return run([]string{"preflight"})
	})
	if code == 0 {
		t.Fatalf("preflight accepted an incompatible skill tree")
	}
	if !strings.Contains(stderr, "incompatible skill tree") || !strings.Contains(stderr, "remediation") {
		t.Fatalf("preflight stderr = %q, want actionable skill remediation", stderr)
	}
}
