package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandboxValidatePaths(t *testing.T) {
	t.Parallel()
	ws := newWS(t, nil)
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("NewSandbox: %v", err)
	}
	if err := sb.ValidatePaths(); err != nil {
		t.Fatalf("valid sandbox paths rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Sandbox)
		want   string
	}{
		{
			name: "missing workspace",
			mutate: func(s *Sandbox) {
				s.WorkspaceDir = filepath.Join(t.TempDir(), "missing")
			},
			want: "workspace path",
		},
		{
			name: "empty cache",
			mutate: func(s *Sandbox) {
				s.CacheDir = ""
			},
			want: "cache path must not be empty",
		},
		{
			name: "cache is a file",
			mutate: func(s *Sandbox) {
				file := filepath.Join(t.TempDir(), "cache-file")
				if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				s.CacheDir = file
			},
			want: "not a directory",
		},
		{
			name: "temp outside cache",
			mutate: func(s *Sandbox) {
				outside := filepath.Join(t.TempDir(), "tmp")
				if err := os.MkdirAll(outside, 0o755); err != nil {
					t.Fatal(err)
				}
				s.TempDir = outside
			},
			want: "must be inside cache",
		},
		{
			name: "symlinked workspace",
			mutate: func(s *Sandbox) {
				link := filepath.Join(t.TempDir(), "ws-link")
				if err := os.Symlink(s.WorkspaceDir, link); err != nil {
					t.Fatal(err)
				}
				s.WorkspaceDir = link
			},
			want: "must not be a symlink",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad := *sb
			tc.mutate(&bad)
			err := bad.ValidatePaths()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidatePaths error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSandboxResolveExecutable(t *testing.T) {
	t.Parallel()
	ws := newWS(t, nil)
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("NewSandbox: %v", err)
	}
	put(t, ws.Dir, "scripts/tool.sh", "#!/bin/sh\nexit 0\n")
	tool := filepath.Join(ws.Dir, "scripts", "tool.sh")
	if err := os.Chmod(tool, 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, ws.Dir, "scripts/noexec.sh", "#!/bin/sh\nexit 0\n")
	noexec := filepath.Join(ws.Dir, "scripts", "noexec.sh")
	outsideTool := filepath.Join(t.TempDir(), "outside-tool")
	if err := os.WriteFile(outsideTool, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideTool, filepath.Join(ws.Dir, "scripts", "escape.sh")); err != nil {
		t.Fatal(err)
	}

	resolved, err := sb.ResolveExecutable("./scripts/tool.sh")
	if err != nil || resolved != tool {
		t.Fatalf("relative executable = %q, %v, want %q", resolved, err, tool)
	}
	resolved, err = sb.ResolveExecutable(tool)
	if err != nil || resolved != tool {
		t.Fatalf("absolute executable = %q, %v, want %q", resolved, err, tool)
	}
	resolved, err = sb.ResolveExecutable("true")
	if err != nil || !filepath.IsAbs(resolved) {
		t.Fatalf("PATH executable = %q, %v", resolved, err)
	}
	for name, want := range map[string]string{
		"./scripts/missing.sh": "not found",
		"../outside-tool":      "resolves outside the workspace",
		"./scripts/escape.sh":  "outside the workspace via symlink",
		"./scripts/noexec.sh":  "not executable",
		"missing-detent-tool":  "not found in the workflow PATH",
	} {
		if _, err := sb.ResolveExecutable(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ResolveExecutable(%q) = %v, want %q", name, err, want)
		}
	}
	if filepath.Base(noexec) != "noexec.sh" {
		t.Fatalf("test fixture path changed: %s", noexec)
	}
}
