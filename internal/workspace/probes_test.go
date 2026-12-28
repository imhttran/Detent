package workspace

import (
	"context"
	"testing"
)

// readableRunner behaves like a sandbox that lets every command succeed.
type readableRunner struct{}

func (readableRunner) Run(context.Context, Command) (Result, error) { return Result{}, nil }

func TestReadableRunnerFailsConfinementProbes(t *testing.T) {
	dir := t.TempDir()
	found := false
	for _, p := range RunSandboxProbes(context.Background(), readableRunner{}, dir) {
		if p.Name == "read_user_denied" {
			found = true
			if p.Passed {
				t.Fatalf("read_user_denied unexpectedly passed with a readable runner: %+v", p)
			}
		}
		if p.Name == "write_outside_denied" && p.Passed {
			t.Fatalf("write_outside_denied unexpectedly passed with a readable runner: %+v", p)
		}
	}
	if !found {
		t.Fatal("read_user_denied probe missing")
	}
}
