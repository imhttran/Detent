package provider

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imhttran/Detent/internal/workspace"
)

const scopePlaceholder = "<SCOPE>/"

// mutationTools are the only file-changing tools a mutating task receives.
// Claude Code applies Edit(path) rules to all of them.
var mutationTools = []string{"Edit", "Write"}

// EditPermissionArgs returns the Claude Code flags that limit file changes to
// the task write scope and deny protected paths inside it. It fails when an
// entry cannot be expressed as a rule that matches only that entry. Rules match
// case-insensitively, so the diff check stays authoritative.
func EditPermissionArgs(scope, protected []string) ([]string, error) {
	if len(scope) == 0 {
		return nil, fmt.Errorf("a mutating task needs a write scope")
	}
	policy := workspace.Policy{Protected: protected}
	allow := []string{"--allowedTools"}
	deny := []string{"--disallowedTools"}
	for i, entry := range scope {
		if err := policy.ValidateScopeEntry(entry); err != nil {
			return nil, err
		}
		pattern, err := rulePattern(entry)
		if err != nil {
			return nil, fmt.Errorf("write scope entry %q cannot be enforced by the provider: %w; use a parent directory", entry, err)
		}
		if strings.HasSuffix(entry, "/") {
			allow = append(allow, "Edit("+pattern+"/**)")
			continue
		}
		covered := false
		for j, other := range scope {
			if i == j {
				continue
			}
			covered = covered || strings.HasSuffix(other, "/") && workspace.ScopeCovers(other, entry)
			if strings.HasPrefix(other, entry+"/") {
				return nil, fmt.Errorf("write scope entry %q names a file, but %q is below it; add a trailing slash to authorize the directory", entry, other)
			}
		}
		if covered {
			continue
		}
		allow = append(allow, "Edit("+pattern+")")
		// A file rule also matches everything below a directory of that name.
		deny = append(deny, "Edit("+pattern+"/*)")
	}
	for _, name := range workspace.GitControlNames() {
		deny = append(deny, "Edit(**/"+name+")")
	}
	for _, entry := range policy.ProtectedPaths() {
		pattern, err := rulePattern(entry)
		if err != nil {
			folded := make([]string, len(scope))
			for i, s := range scope {
				folded[i] = strings.ToLower(s)
			}
			if workspace.PathInScope(strings.ToLower(entry), folded) {
				return nil, fmt.Errorf("protected path %q inside the write scope cannot be enforced by the provider: %w; narrow the write scope", entry, err)
			}
			continue // outside every allow rule, so already denied
		}
		deny = append(deny, "Edit("+pattern+")")
	}
	return append(allow, deny...), nil
}

// rulePattern renders a repository-relative path as a literal, root-anchored
// permission pattern (gitignore syntax inside rule parentheses).
func rulePattern(entry string) (string, error) {
	clean := path.Clean(entry)
	if !utf8.ValidString(clean) {
		return "", fmt.Errorf("invalid UTF-8")
	}
	for _, segment := range strings.Split(clean, "/") {
		if strings.TrimSpace(segment) != segment {
			return "", fmt.Errorf("a path segment starts or ends with a space")
		}
	}
	// Claude Code ends a rule at the first ")", escaped or not, and splits what
	// follows on commas and spaces: "x(y),Edit,z" would add a bare Edit rule.
	if _, rest, ok := strings.Cut(clean, ")"); ok && strings.ContainsFunc(rest, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		return "", fmt.Errorf("a comma or space follows a closing parenthesis")
	}
	var b strings.Builder
	b.WriteByte('/')
	for _, r := range clean {
		switch {
		case r == '\\' || r == '?' || unicode.IsControl(r):
			return "", fmt.Errorf("unsupported character %q", r)
		case strings.ContainsRune("*[]()", r):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

// PermissionDenial is one tool call the provider refused. Path is relative to
// the workspace when it is inside it.
type PermissionDenial struct {
	Tool string `json:"tool"`
	Path string `json:"path,omitempty"`
	// Recoverable marks a refused file change of a mutating task: nothing
	// changed, so the attempt is judged by its result and the policy gates (D32).
	Recoverable bool `json:"recoverable"`
}

func (d PermissionDenial) String() string {
	return strings.TrimSpace(d.Tool + " " + d.Path)
}

func classifyDenials(denials []claudeDenial, req Request) []PermissionDenial {
	var out []PermissionDenial
	seen := map[PermissionDenial]bool{}
	for _, d := range denials {
		pd := PermissionDenial{Tool: d.ToolName, Path: denialPath(d)}
		if rel, ok := workspaceRelative(req.WorkspaceDir, pd.Path); ok {
			pd.Path = rel
		}
		pd.Recoverable = req.Mutating && slices.Contains(mutationTools, d.ToolName)
		pd.Path = clip(RedactSecrets(pd.Path, secretEnvValues()...))
		if !seen[pd] {
			seen[pd] = true
			out = append(out, pd)
		}
	}
	return out
}

// fatalDenials lists the denials that fail the attempt whatever its result.
func fatalDenials(denials []claudeDenial, req Request) []string {
	var out []string
	for _, d := range classifyDenials(denials, req) {
		if !d.Recoverable {
			out = append(out, d.String())
		}
	}
	return out
}

// workspaceRelative returns target relative to dir when it is lexically inside.
func workspaceRelative(dir, target string) (string, bool) {
	if dir == "" || target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	bases := []string{dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		bases = append(bases, resolved)
	}
	for _, base := range bases {
		if rel, err := filepath.Rel(base, target); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}
