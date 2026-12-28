package provider

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveConfigDirForExecutableInstalledPrefix(t *testing.T) {
	t.Parallel()
	prefix, err := filepath.EvalSymlinks(t.TempDir()) // macOS temp dirs sit behind a /var symlink
	if err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(prefix, "releases", "detent-v1.2.3")
	releaseBin := filepath.Join(release, "bin")
	if err := os.MkdirAll(filepath.Join(release, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(release, ".agents", "skills", "CONTRACT.md"), []byte("contract\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(releaseBin, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(releaseBin, "detent")
	if err := os.WriteFile(exe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(prefix, "bin", "detent")
	if err := os.Symlink("../releases/detent-v1.2.3/bin/detent", link); err != nil {
		t.Fatal(err)
	}
	if got := resolveConfigDirForExecutable(exe); got != prefix {
		t.Fatalf("config dir for release binary = %q, want stable prefix %q", got, prefix)
	}
	if got := resolveConfigDirForExecutable(link); got != prefix {
		t.Fatalf("config dir via symlink = %q, want stable prefix %q", got, prefix)
	}

	// Running an older installed release directly must still use the stable
	// prefix even while the prefix link points at a newer release.
	oldBin := filepath.Join(prefix, "releases", "detent-v1.0.0", "bin")
	if err := os.MkdirAll(oldBin, 0o755); err != nil {
		t.Fatal(err)
	}
	oldExe := filepath.Join(oldBin, "detent")
	if err := os.WriteFile(oldExe, []byte("older"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveConfigDirForExecutable(oldExe); got != prefix {
		t.Fatalf("config dir for older release = %q, want stable prefix %q", got, prefix)
	}
}

func TestResolveConfigDirForExecutableSourceCheckout(t *testing.T) {
	t.Parallel()
	checkout, err := filepath.EvalSymlinks(t.TempDir()) // macOS temp dirs sit behind a /var symlink
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".agents", "skills", "CONTRACT.md"), []byte("contract\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(checkout, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bin, "detent")
	if err := os.WriteFile(exe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveConfigDirForExecutable(exe); got != checkout {
		t.Fatalf("config dir for source checkout = %q, want %q", got, checkout)
	}
}

func TestInstalledConfigDirRejectsNonDetentAndBrokenLinks(t *testing.T) {
	t.Parallel()
	prefix := t.TempDir()
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../releases/missing/bin/detent", filepath.Join(prefix, "bin", "detent")); err != nil {
		t.Fatal(err)
	}
	releaseBin := filepath.Join(prefix, "releases", "detent-v1.2.3", "bin")
	if err := os.MkdirAll(releaseBin, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(releaseBin, "detent")
	if err := os.WriteFile(exe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := installedConfigDir(exe); ok {
		t.Fatal("broken prefix symlink must not select a config prefix")
	}
	other := filepath.Join(releaseBin, "other")
	if err := os.WriteFile(other, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := installedConfigDir(other); ok {
		t.Fatal("non-detent executable must not select a config prefix")
	}
}
