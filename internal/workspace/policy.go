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

// Policy holds the change-control rules for a target repository. Protected
// paths are always protected; additional entries are configured by the
// operator. AuthorizedWriteScopes, when non-empty, bound every planned write
// scope and every changed file.
type Policy struct {
	Protected             []string
	AuthorizedWriteScopes []string
}

var defaultProtectedExact = []string{
	".git",
	"Makefile",
	"detent.json",
	"AGENTS.md",
	"CLAUDE.md",
	".gitignore",
	".editorconfig",
	".gitattributes",
}

var defaultProtectedPrefixes = []string{
	".git/",
	".github/",
	".githooks/",
	".agents/",
	".claude/",
	"scripts/",
	"config/",
	"var/",
	".detent/",
}

// DefaultProtectedPaths returns the target-independent protected paths that
// always apply in addition to configured entries.
func DefaultProtectedPaths() []string {
	out := make([]string, 0, len(defaultProtectedExact)+len(defaultProtectedPrefixes))
	out = append(out, defaultProtectedExact...)
	out = append(out, defaultProtectedPrefixes...)
	return out
}

// DefaultPolicy returns a policy with only the built-in protected paths and no
// operator-authorized write-scope restriction.
func DefaultPolicy() Policy {
	return Policy{Protected: DefaultProtectedPaths()}
}

// NewPolicy combines the built-in protected paths with configured extras and
// authorized write scopes.
func NewPolicy(extraProtected, authorized []string) Policy {
	protected := DefaultProtectedPaths()
	seen := map[string]bool{}
	for _, e := range protected {
		seen[e] = true
	}
	for _, e := range extraProtected {
		if e == "" {
			continue
		}
		if !seen[e] {
			protected = append(protected, e)
			seen[e] = true
		}
	}
	scopes := make([]string, 0, len(authorized))
	seenScope := map[string]bool{}
	for _, s := range authorized {
		if s != "" && !seenScope[s] {
			scopes = append(scopes, s)
			seenScope[s] = true
		}
	}
	return Policy{Protected: protected, AuthorizedWriteScopes: scopes}
}

func (p Policy) effectiveProtected() []string {
	if len(p.Protected) == 0 {
		return DefaultProtectedPaths()
	}
	return p.Protected
}

// ProtectedPaths returns the effective protected-path list for reporting and
// prompt construction.
func (p Policy) ProtectedPaths() []string {
	out := p.effectiveProtected()
	return append([]string{}, out...)
}

// asciiFolds lists the non-ASCII characters whose full case folding is pure
// ASCII. APFS applies it, so "Make\ufb01le" opens Makefile.
var asciiFolds = strings.NewReplacer(
	"\u00df", "ss", "\u1e9e", "ss", "\u017f", "s", "\u212a", "k",
	"\ufb00", "ff", "\ufb01", "fi", "\ufb02", "fl", "\ufb03", "ffi", "\ufb04", "ffl", "\ufb05", "st", "\ufb06", "st",
)

// ponytail: no Unicode normalization; non-ASCII configured entries match only in
// the composition they were written in (x/text would close that).
func samePath(a, b string) bool {
	return strings.EqualFold(asciiFolds.Replace(a), asciiFolds.Replace(b))
}

// GitControlNames lists the file names that are protected at any depth.
func GitControlNames() []string {
	return []string{".git", ".gitignore", ".gitattributes"}
}

// IsProtectedPath matches each protected entry and everything below it,
// ignoring case (macOS filesystems are case-insensitive). Git control files are
// protected at any depth.
func (p Policy) IsProtectedPath(entry string) bool {
	segments := strings.Split(path.Clean(strings.TrimPrefix(entry, "./")), "/")
	for _, segment := range segments {
		for _, control := range GitControlNames() {
			if samePath(segment, control) {
				return true
			}
		}
	}
	for _, raw := range p.effectiveProtected() {
		base := path.Clean(raw)
		n := strings.Count(base, "/") + 1
		if len(segments) >= n && samePath(strings.Join(segments[:n], "/"), base) {
			return true
		}
	}
	return false
}

// ValidateAuthorizedScopes checks the configured authorized write scopes.
func (p Policy) ValidateAuthorizedScopes() error {
	for _, entry := range p.AuthorizedWriteScopes {
		if err := p.ValidateScopeEntry(entry); err != nil {
			return fmt.Errorf("authorized_write_scopes: %w", err)
		}
	}
	return nil
}

// ValidateScopeEntry validates one repository-relative scope entry against
// path syntax and protected paths.
func (p Policy) ValidateScopeEntry(entry string) error {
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
	if p.IsProtectedPath(strings.TrimSuffix(clean, "/")) {
		return fmt.Errorf("write scope entry %q targets a protected path", entry)
	}
	return nil
}

// ScopeAuthorized reports whether a task write-scope entry is contained within
// the operator-authorized write scopes. An empty authorized list means no
// additional restriction (unit tests and legacy direct engine construction).
func ScopeAuthorized(entry string, authorized []string) bool {
	if len(authorized) == 0 {
		return true
	}
	cleanEntry := path.Clean(entry)
	entryIsDir := strings.HasSuffix(entry, "/")
	for _, auth := range authorized {
		cleanAuth := path.Clean(auth)
		if strings.HasSuffix(auth, "/") {
			if entryIsDir {
				if cleanEntry == cleanAuth || strings.HasPrefix(cleanEntry+"/", cleanAuth+"/") {
					return true
				}
			} else if strings.HasPrefix(cleanEntry, cleanAuth+"/") {
				return true
			}
		} else if !entryIsDir && cleanEntry == cleanAuth {
			return true
		}
	}
	return false
}

// ScopeCovers reports whether a scope entry covers target. Scope entries use
// the write-scope syntax: a trailing "/" is a directory prefix, otherwise an
// exact repository-relative path. Target uses the same syntax.
func ScopeCovers(entry, target string) bool {
	cleanEntry := path.Clean(entry)
	cleanTarget := path.Clean(target)
	if strings.HasSuffix(entry, "/") {
		return cleanTarget == cleanEntry || strings.HasPrefix(cleanTarget, cleanEntry+"/")
	}
	if strings.HasSuffix(target, "/") {
		return false
	}
	return cleanTarget == cleanEntry
}

// ScopesOverlap reports whether two scope entries overlap: one covers the
// other.
func ScopesOverlap(a, b string) bool {
	return ScopeCovers(a, b) || ScopeCovers(b, a)
}

// PathAuthorized reports whether a changed repository path is inside the
// operator-authorized write scopes.
func (p Policy) PathAuthorized(cleanPath string) bool {
	if len(p.AuthorizedWriteScopes) == 0 {
		return true
	}
	clean := path.Clean(cleanPath)
	for _, auth := range p.AuthorizedWriteScopes {
		cleanAuth := path.Clean(auth)
		if strings.HasSuffix(auth, "/") {
			if strings.HasPrefix(clean, cleanAuth+"/") {
				return true
			}
		} else if clean == cleanAuth {
			return true
		}
	}
	return false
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

// CheckDiff enforces write scope, protected paths, authorized scopes, and
// secret-like content before any agent-written code is executed.
func (p Policy) CheckDiff(specScope []string, mutating bool, changedPaths []string, diff []byte) []PolicyViolation {
	var out []PolicyViolation
	if !mutating && len(changedPaths) > 0 {
		out = append(out, PolicyViolation{Kind: "read_only_integrity", Detail: "read-only task changed repository files"})
	}
	for _, changed := range changedPaths {
		clean := path.Clean(changed)
		if p.IsProtectedPath(clean) {
			out = append(out, PolicyViolation{Kind: "protected_path", Path: clean, Detail: "changed protected path"})
		}
		if mutating && !PathInScope(clean, specScope) {
			out = append(out, PolicyViolation{Kind: "out_of_scope", Path: clean, Detail: "changed file outside write scope"})
		}
		if mutating && !p.PathAuthorized(clean) {
			out = append(out, PolicyViolation{Kind: "unauthorized_scope", Path: clean, Detail: "changed file outside authorized write scopes"})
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

// IsProtectedPath applies the built-in protected-path policy.
func IsProtectedPath(p string) bool {
	return DefaultPolicy().IsProtectedPath(p)
}

// ValidateScopeEntry validates a write scope entry against the built-in
// protected-path policy.
func ValidateScopeEntry(entry string) error {
	return DefaultPolicy().ValidateScopeEntry(entry)
}

// CheckDiff applies the built-in policy.
func CheckDiff(specScope []string, mutating bool, changedPaths []string, diff []byte) []PolicyViolation {
	return DefaultPolicy().CheckDiff(specScope, mutating, changedPaths, diff)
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
	inHunk := false // inside a hunk, "+++ x" is added content, not a header
	for _, line := range strings.Split(string(diff), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
			continue
		case !inHunk && strings.HasPrefix(line, "+++ "):
			file = strings.TrimPrefix(strings.TrimPrefix(line, "+++ "), "b/")
			continue
		case strings.HasPrefix(line, "@@"):
			inHunk = true
			newLine = 0
			continue
		case strings.HasPrefix(line, "+"):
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
