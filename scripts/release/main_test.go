package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReleaseIsReproducibleAndComplete(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	host := runtime.GOOS + "/" + runtime.GOARCH
	name := "detent-v9.8.7-" + strings.Replace(host, "/", "-", 1)
	var archives [2][]byte
	var sums [2][]byte
	var installers [2][]byte
	for i := range archives {
		out := t.TempDir()
		if err := release("../..", out, "v9.8.7", []string{host}); err != nil {
			t.Fatal(err)
		}
		var err error
		if archives[i], err = os.ReadFile(filepath.Join(out, name+".tar.gz")); err != nil {
			t.Fatal(err)
		}
		if sums[i], err = os.ReadFile(filepath.Join(out, "SHA256SUMS")); err != nil {
			t.Fatal(err)
		}
		if installers[i], err = os.ReadFile(filepath.Join(out, "install.sh")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(out, "install.sh"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("install.sh mode = %o, want 755", info.Mode().Perm())
		}
	}
	if !bytes.Equal(archives[0], archives[1]) || !bytes.Equal(sums[0], sums[1]) || !bytes.Equal(installers[0], installers[1]) {
		t.Fatal("two builds of the same source differ")
	}
	sourceInstaller, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installers[0], sourceInstaller) {
		t.Fatal("release install.sh differs from scripts/install.sh")
	}
	if !strings.Contains(string(sums[0]), "  "+name+".tar.gz\n") || !strings.Contains(string(sums[0]), "  install.sh\n") {
		t.Fatalf("SHA256SUMS = %q", sums[0])
	}

	gz, err := gzip.NewReader(bytes.NewReader(archives[0]))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	seen := map[string]*tar.Header{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Uid != 0 || hdr.Gid != 0 || hdr.ModTime.Unix() != 1700000000 {
			t.Fatalf("%s: owner/time not normalized: %+v", hdr.Name, hdr)
		}
		seen[strings.TrimPrefix(hdr.Name, name+"/")] = hdr
	}
	for _, want := range []string{"bin/detent", ".agents/skills/CONTRACT.md", "AGENTS.md", "CLAUDE.md"} {
		if seen[want] == nil {
			t.Errorf("archive lacks %s", want)
		}
	}
	if h := seen["bin/detent"]; h == nil || h.Mode != 0o755 {
		t.Errorf("bin/detent mode = %+v", h)
	}
	if h := seen[".claude/skills/planning"]; h == nil || h.Typeflag != tar.TypeSymlink || filepath.IsAbs(h.Linkname) {
		t.Errorf(".claude/skills/planning must be a relative symlink: %+v", h)
	}
	for p := range seen {
		if strings.HasPrefix(p, "var/") || p == ".env" {
			t.Errorf("archive contains local-only path %s", p)
		}
	}
}

func TestReleaseRejectsBadInput(t *testing.T) {
	if err := release("../..", t.TempDir(), "1.0", nil); err == nil {
		t.Error("version without v prefix and patch accepted")
	}
	if err := release("../..", t.TempDir(), "v1.0.0", []string{"linux"}); err == nil {
		t.Error("target without architecture accepted")
	}
}
