//go:build darwin

package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

func sandboxBackendID() string { return "darwin-seatbelt" }

func sandboxProfileFor(workspaceDir, cacheDir, tempDir string) string {
	ws := canonicalPath(workspaceDir)
	cache := canonicalPath(cacheDir)
	temp := canonicalPath(tempDir)
	var b strings.Builder
	fmt.Fprintf(&b, "(version 1)\n")
	fmt.Fprintf(&b, "(allow default)\n")
	fmt.Fprintf(&b, "(deny network-outbound)\n")
	fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:*\"))\n")
	for _, d := range jvmAttachTempDirs() {
		fmt.Fprintf(&b, "(allow network-outbound (regex #\"^%s/\\.java_pid[0-9]+$\"))\n", regexp.QuoteMeta(d))
	}
	fmt.Fprintf(&b, "(deny network-outbound (remote ip \"localhost:11434\") (with no-log))\n")
	fmt.Fprintf(&b, "(deny appleevent-send)\n")
	fmt.Fprintf(&b, "(deny mach-lookup (global-name-regex #\"^com\\.apple\\.(securityd|SecurityServer|trustd|secd).*\"))\n")
	fmt.Fprintf(&b, "(deny file-read* (subpath \"/Users\") (subpath \"/Volumes\"))\n")
	fmt.Fprintf(&b, "(allow file-read* (subpath %q) (subpath %q) (subpath %q))\n", profileEsc(ws), profileEsc(cache), profileEsc(temp))
	fmt.Fprintf(&b, "(allow file-read-metadata")
	for _, p := range metadataAncestorPaths(ws, cache, temp) {
		fmt.Fprintf(&b, " (literal %q)", profileEsc(p))
	}
	fmt.Fprintf(&b, ")\n")
	fmt.Fprintf(&b, "(deny file-write*)\n")
	fmt.Fprintf(&b, "(allow file-write* (subpath %q) (subpath %q) (subpath %q))\n", profileEsc(ws), profileEsc(cache), profileEsc(temp))
	fmt.Fprintf(&b, "(deny file-write* (literal %q) (subpath %q))\n", profileEsc(filepath.Join(ws, ".git")), profileEsc(filepath.Join(ws, ".git")))
	claude := profileEsc(filepath.Join(ws, ".claude"))
	fmt.Fprintf(&b, "(deny file-write* (literal %q) (subpath %q))\n", claude, claude)
	fmt.Fprintf(&b, "(allow file-read* file-write* (literal \"/dev/null\"))\n")
	for _, d := range jvmAttachTempDirs() {
		fmt.Fprintf(&b, "(allow file-read* file-write* (regex #\"^%s/\\.(java_pid|attach_pid)[0-9]+(\\.tmp)?$\"))\n", regexp.QuoteMeta(d))
	}
	fmt.Fprintf(&b, "(allow file-read* file-write* (regex #\"^/private/tmp/\\.(java_pid|attach_pid)[0-9]+(\\.tmp)?$\") (regex #\"^/tmp/\\.(java_pid|attach_pid)[0-9]+(\\.tmp)?$\"))\n")
	return b.String()
}

func profileEsc(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`)
}

func jvmAttachTempDirs() []string {
	dirs := []string{"/private/tmp"}
	if out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output(); err == nil {
		raw := strings.TrimSuffix(strings.TrimSpace(string(out)), "/")
		if raw != "" && strings.HasPrefix(raw, "/") {
			dirs = append(dirs, raw, canonicalPath(raw))
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// metadataAncestorPaths returns the allowed paths and their ancestors. Build
// tools canonicalize classpath entries by reading metadata of every ancestor
// directory, so a deny on /Users would otherwise make workspace files
// unreadable even though the workspace subtree itself is readable.
func metadataAncestorPaths(paths ...string) []string {
	seen := map[string]bool{}
	for _, p := range paths {
		abs := canonicalPath(p)
		for {
			if abs == "" {
				break
			}
			seen[abs] = true
			parent := filepath.Dir(abs)
			if parent == abs {
				break
			}
			abs = parent
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func sandboxWrappedCommand(profile string, env []string, name string, args ...string) (Command, error) {
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		return Command{}, fmt.Errorf("macOS verification sandbox unavailable: /usr/bin/sandbox-exec: %w", err)
	}
	cmdArgs := append([]string{"-p", profile, name}, args...)
	return Command{Name: "/usr/bin/sandbox-exec", Args: cmdArgs, Env: env}, nil
}

func sandboxCommandParts(cmd Command) (string, string, []string, error) {
	if cmd.Name != "/usr/bin/sandbox-exec" || len(cmd.Args) < 3 || cmd.Args[0] != "-p" {
		return "", "", nil, fmt.Errorf("unexpected macOS sandbox command %q %v", cmd.Name, cmd.Args)
	}
	return cmd.Args[1], cmd.Args[2], cmd.Args[3:], nil
}

func sandboxSupported() error {
	path := "/usr/bin/sandbox-exec"
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("macOS verification sandbox unavailable: %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("macOS verification sandbox unavailable: %s is not executable", path)
	}
	return nil
}

func checkExecutableAllowed(_ *Sandbox, _ string) error { return nil }

// unsupportedLocationHint explains a readable canary that lies outside the
// trees where the Seatbelt profile denies reads. It is empty for a path inside
// them, where a successful read means something else is wrong.
func unsupportedLocationHint(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if strings.HasPrefix(path, "/Users/") || strings.HasPrefix(path, "/Volumes/") {
		return ""
	}
	return fmt.Sprintf(": unsupported target location: %s is outside /Users and /Volumes, where the verification sandbox does not deny reads; move the target repository under your home directory", path)
}

func sharedTempProbePath() string { return "/private/tmp" }
