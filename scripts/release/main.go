// Command release builds reproducible Detent release archives and SHA256SUMS.
//
// Usage: go run ./scripts/release -version v1.2.3 [-out dist] [-targets os/arch,...]
//
// Archives contain the statically linked binary plus the tracked skill tree
// (.agents, .claude, AGENTS.md, CLAUDE.md) the binary needs for skill discovery.
// The checksum-verified installer (scripts/install.sh) is written beside the
// archives so operators can install from downloaded release assets without a
// source checkout. File order, ownership, modes, and timestamps are fixed
// (timestamp from SOURCE_DATE_EPOCH, else the HEAD commit time) and the build
// uses -trimpath, so the same source and Go toolchain produce byte-identical
// archives.
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const defaultTargets = "darwin/arm64,darwin/amd64,linux/amd64,linux/arm64"

var versionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// shipped lists the tracked paths copied into every archive.
var shipped = []string{".agents", ".claude", "AGENTS.md", "CLAUDE.md", "README.md", ".env.example"}

func main() {
	version := flag.String("version", "", "release version, vMAJOR.MINOR.PATCH[-prerelease] (required)")
	out := flag.String("out", "dist", "output directory")
	targets := flag.String("targets", defaultTargets, "comma-separated GOOS/GOARCH targets")
	flag.Parse()
	if err := release(".", *out, *version, strings.Split(*targets, ",")); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func release(root, out, version string, targets []string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("invalid -version %q: want vMAJOR.MINOR.PATCH[-prerelease]", version)
	}
	mtime, err := sourceTime(root)
	if err != nil {
		return err
	}
	files, err := trackedFiles(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "detent-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	var sums []string
	for _, target := range targets {
		goos, goarch, ok := strings.Cut(strings.TrimSpace(target), "/")
		if !ok || goos == "" || goarch == "" {
			return fmt.Errorf("invalid target %q: want GOOS/GOARCH", target)
		}
		name := fmt.Sprintf("detent-%s-%s-%s", version, goos, goarch)
		bin := filepath.Join(tmp, name)
		if err := build(root, bin, version, goos, goarch); err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
		archive := filepath.Join(out, name+".tar.gz")
		if err := writeArchive(archive, name, bin, root, files, mtime); err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
		sum, err := fileSum(archive)
		if err != nil {
			return err
		}
		sums = append(sums, fmt.Sprintf("%s  %s", sum, filepath.Base(archive)))
	}
	installer := filepath.Join(out, "install.sh")
	installData, err := os.ReadFile(filepath.Join(root, "scripts", "install.sh"))
	if err != nil {
		return fmt.Errorf("read installer: %w", err)
	}
	if err := os.WriteFile(installer, installData, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(installer, 0o755); err != nil {
		return err
	}
	installSum, err := fileSum(installer)
	if err != nil {
		return err
	}
	sums = append(sums, fmt.Sprintf("%s  install.sh", installSum))
	sort.Strings(sums)
	return os.WriteFile(filepath.Join(out, "SHA256SUMS"), []byte(strings.Join(sums, "\n")+"\n"), 0o644)
}

func build(root, bin, version, goos, goarch string) error {
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w -buildid= -X main.version="+version, "-o", bin, "./cmd/detent")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch, "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %v\n%s", err, b)
	}
	return nil
}

func sourceTime(root string) (time.Time, error) {
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid SOURCE_DATE_EPOCH %q", s)
		}
		return time.Unix(n, 0).UTC(), nil
	}
	b, err := gitOutput(root, "log", "-1", "--format=%ct")
	if err != nil {
		return time.Time{}, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("git commit time: %w", err)
	}
	return time.Unix(n, 0).UTC(), nil
}

// trackedFiles returns the sorted git-tracked paths under the shipped roots, so
// untracked or ignored local files (var/, .env) can never enter an archive.
func trackedFiles(root string) ([]string, error) {
	b, err := gitOutput(root, append([]string{"ls-files", "-z", "--"}, shipped...)...)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(string(b), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("no tracked files under %v; run from a Detent checkout", shipped)
	}
	return files, nil
}

func gitOutput(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return b, nil
}

func writeArchive(path, name, bin, root string, files []string, mtime time.Time) (err error) {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	gz, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	add := func(rel string, info os.FileInfo, link string, src string) error {
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = name + "/" + rel
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		hdr.ModTime, hdr.AccessTime, hdr.ChangeTime = mtime, time.Time{}, time.Time{}
		hdr.Format = tar.FormatPAX
		hdr.PAXRecords = nil
		switch {
		case hdr.Typeflag == tar.TypeSymlink:
			hdr.Mode = 0o777
		case info.Mode().Perm()&0o111 != 0:
			hdr.Mode = 0o755
		default:
			hdr.Mode = 0o644
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil
		}
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(tw, in)
		return err
	}
	binInfo, err := os.Stat(bin)
	if err != nil {
		return err
	}
	if err := add("bin/detent", binInfo, "", bin); err != nil {
		return err
	}
	for _, rel := range files {
		src := filepath.Join(root, rel)
		info, err := os.Lstat(src)
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			if link, err = os.Readlink(src); err != nil {
				return err
			}
		}
		if err := add(filepath.ToSlash(rel), info, link, src); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
