//go:build darwin

package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSandboxProfileContainsDenials(t *testing.T) {
	p := SandboxProfile("/tmp/ws", "/tmp/cache", "/tmp/cache/tmp")
	for _, want := range []string{"(deny network-outbound)", "(deny file-read* (subpath \"/Users\")", "(deny file-write*)", "(subpath \"/tmp/ws\")", "(subpath \"/tmp/cache\")", "appleevent-send", "securityd", "(deny file-write* (literal \"/tmp/ws/.git\")"} {
		if !strings.Contains(p, want) {
			t.Fatalf("profile missing %q:\n%s", want, p)
		}
	}
}

func TestSandboxUsesInlineProfileAndNeverWritesIt(t *testing.T) {
	repo := setupRepo(t)
	ws, err := Create(repo, t.TempDir(), "wf-sandbox")
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}
	rec := &recordingRunner{}
	sb.Runner = rec
	if _, err := sb.RunVerify(context.Background(), time.Second, "/bin/true"); err != nil {
		t.Fatalf("run verify: %v", err)
	}
	if rec.cmd.Name != "/usr/bin/sandbox-exec" {
		t.Fatalf("command = %q", rec.cmd.Name)
	}
	if len(rec.cmd.Args) < 3 || rec.cmd.Args[0] != "-p" || rec.cmd.Args[1] != sb.Profile || rec.cmd.Args[2] != "/bin/true" {
		t.Fatalf("unexpected sandbox args: %v", rec.cmd.Args)
	}
	for _, a := range rec.cmd.Args {
		if a == "-f" {
			t.Fatalf("sandbox must not reload a writable profile file: %v", rec.cmd.Args)
		}
	}
}

func TestSandboxProfileAncestorMetadata(t *testing.T) {
	p := SandboxProfile(
		"/Users/alice/project/var/workspaces/wf",
		"/Users/alice/project/var/cache/wf",
		"/Users/alice/project/var/cache/wf/tmp",
	)
	if !strings.Contains(p, `(deny file-read* (subpath "/Users") (subpath "/Volumes"))`) {
		t.Fatalf("profile must still deny file reads under /Users outside workspace/cache")
	}
	if !strings.Contains(p, `(allow file-read-metadata`) {
		t.Fatalf("profile missing ancestor metadata allowance:\n%s", p)
	}
	for _, want := range []string{
		`(literal "/Users")`,
		`(literal "/Users/alice")`,
		`(literal "/Users/alice/project")`,
		`(literal "/Users/alice/project/var")`,
		`(literal "/Users/alice/project/var/workspaces")`,
		`(literal "/Users/alice/project/var/workspaces/wf")`,
		`(literal "/Users/alice/project/var/cache/wf")`,
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("profile missing %s:\n%s", want, p)
		}
	}
}

func TestDarwinSandboxSupported(t *testing.T) {
	if err := SandboxSupported(); err != nil {
		t.Fatalf("macOS sandbox should be supported in this test environment: %v", err)
	}
	if _, err := os.Stat(filepath.Join("..", "..", "go.mod")); err != nil {
		t.Fatal(err)
	}
}
