package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSkillsNeverComeFromTheWorkingDirectory(t *testing.T) {
	target := t.TempDir()
	dir := filepath.Join(target, ".agents", "skills")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "CONTRACT.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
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
