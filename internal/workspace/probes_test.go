package workspace

import (
	"context"
	"strings"
	"testing"
)

// readableRunner behaves like a sandbox that lets every command succeed.
type readableRunner struct{}

func (readableRunner) Run(context.Context, Command) (Result, error) { return Result{}, nil }

func TestReadProbeNamesUnsupportedLocation(t *testing.T) {
	dir := t.TempDir()
	if unsupportedLocationHint(dir) == "" {
		t.Skip("temp directory is inside /Users or /Volumes")
	}
	for _, p := range RunSandboxProbes(context.Background(), readableRunner{}, dir) {
		if p.Name != "read_user_denied" {
			continue
		}
		if p.Passed || !strings.Contains(p.Detail, "unsupported target location") || !strings.Contains(p.Detail, "under your home directory") {
			t.Fatalf("probe = %+v", p)
		}
		return
	}
	t.Fatal("read_user_denied probe missing")
}

func TestUnsupportedLocationHintInsideDeniedRoots(t *testing.T) {
	for _, path := range []string{"/Users/nobody/repo/var/x", "/Volumes/disk/repo/var/x"} {
		if hint := unsupportedLocationHint(path); hint != "" {
			t.Fatalf("hint for %s = %q", path, hint)
		}
	}
}
