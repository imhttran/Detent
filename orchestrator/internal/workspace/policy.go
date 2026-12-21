package workspace

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

type PolicyViolation struct {
	Kind   string `json:"kind"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

var protectedExact = map[string]bool{
	".git":                   true,
	"gradlew":                true,
	"gradlew.bat":            true,
	"settings.gradle":        true,
	"build.gradle":           true,
	"shortener/build.gradle": true,
	"go.mod":                 true,
	"Makefile":               true,
	"AGENTS.md":              true,
	"CLAUDE.md":              true,
	".gitignore":             true,
	".editorconfig":          true,
	".gitattributes":         true,
	".java-version":          true,
	"docs/ASSESSMENT.md":     true,
}

var protectedPrefixes = []string{
	".git/",
	".github/",
	".githooks/",
	".agents/",
	".claude/",
	"gradle/",
	"orchestrator/",
	"scripts/",
	"config/",
	"var/",
}

func IsProtectedPath(p string) bool {
	clean := path.Clean(strings.TrimPrefix(p, "./"))
	if protectedExact[clean] {
		return true
	}
	for _, pref := range protectedPrefixes {
		if strings.HasPrefix(clean, pref) || clean == strings.TrimSuffix(pref, "/") {
			return true
		}
	}
	return false
}

func ValidateScopeEntry(entry string) error {
	if entry == "" {
		return fmt.Errorf("write scope entry must not be empty")
	}
	if strings.Contains(entry, "\\") || strings.ContainsRune(entry, 0) {
		return fmt.Errorf("write scope entry %q must use repository-relative forward slashes", entry)
	}
	if strings.HasPrefix(entry, "/") || path.IsAbs(entry) {
		return fmt.Errorf("write scope entry %q must be relative", entry)
	}
	clean := path.Clean(entry)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("write scope entry %q escapes the repository", entry)
	}
	if entry != clean && entry != clean+"/" {
		return fmt.Errorf("write scope entry %q is not a clean repository-relative path", entry)
	}
	if IsProtectedPath(strings.TrimSuffix(clean, "/")) {
		return fmt.Errorf("write scope entry %q targets a protected path", entry)
	}
	return nil
}

func PathInScope(p string, scope []string) bool {
	clean := path.Clean(p)
	for _, entry := range scope {
		if strings.HasSuffix(entry, "/") {
			if strings.HasPrefix(clean, entry) {
				return true
			}
			continue
		}
		if clean == path.Clean(entry) {
			return true
		}
	}
	return false
}

// CheckDiff enforces write scope, protected paths, and secret-like content
// before any agent-written code is executed.
func CheckDiff(specScope []string, mutating bool, changedPaths []string, diff []byte) []PolicyViolation {
	var out []PolicyViolation
	if !mutating && len(changedPaths) > 0 {
		out = append(out, PolicyViolation{Kind: "read_only_integrity", Detail: "read-only task changed repository files"})
	}
	for _, p := range changedPaths {
		clean := path.Clean(p)
		if IsProtectedPath(clean) {
			out = append(out, PolicyViolation{Kind: "protected_path", Path: clean, Detail: "changed protected path"})
		}
		if mutating && !PathInScope(clean, specScope) {
			out = append(out, PolicyViolation{Kind: "out_of_scope", Path: clean, Detail: "changed file outside write scope"})
		}
		if !mutating {
			out = append(out, PolicyViolation{Kind: "out_of_scope", Path: clean, Detail: "read-only task cannot change files"})
		}
	}
	for _, s := range SecretFindings(diff) {
		out = append(out, PolicyViolation{Kind: "secret_like_content", Detail: s})
	}
	return out
}

type secretPattern struct {
	name string
	re   *regexp.Regexp
}

var secretPatterns = []secretPattern{
	{"private key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)},
	{"AWS access key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"GitHub token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)},
	{"API secret key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
}

// SecretFindings scans added diff lines for high-signal secret patterns. It
// reports locations and pattern names without echoing secret values.
func SecretFindings(diff []byte) []string {
	var out []string
	file := ""
	newLine := 0
	for _, line := range strings.Split(string(diff), "\n") {
		switch {
		case strings.HasPrefix(line, "+++ b/"):
			file = strings.TrimPrefix(line, "+++ b/")
			continue
		case strings.HasPrefix(line, "+++ "):
			file = strings.TrimPrefix(line, "+++ ")
			continue
		case strings.HasPrefix(line, "@@"):
			newLine = 0
			continue
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			newLine++
			content := strings.TrimPrefix(line, "+")
			for _, p := range secretPatterns {
				if p.re.MatchString(content) {
					loc := file
					if loc == "" {
						loc = "diff"
					}
					out = append(out, fmt.Sprintf("secret-like content at %s (+%d): %s pattern", loc, newLine, p.name))
				}
			}
		}
	}
	return out
}
