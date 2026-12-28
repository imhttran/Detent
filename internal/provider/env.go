package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// ResolveConfigDir locates the trusted Detent configuration directory that may
// contain an operator-controlled .env file. It never returns the target
// repository or the current working directory.
func ResolveConfigDir() string {
	dir, _, err := resolveConfigDirStrict()
	if err != nil {
		return ""
	}
	return dir
}

type configDirSource int

const (
	configDirExplicit configDirSource = iota
	configDirEnvConfig
	configDirEnvHome
	configDirExecutable
)

func resolveConfigDirStrict() (string, configDirSource, error) {
	for _, entry := range []struct {
		key    string
		source configDirSource
	}{
		{"DETENT_CONFIG_DIR", configDirEnvConfig},
		{"DETENT_HOME", configDirEnvHome},
	} {
		if v := strings.TrimSpace(os.Getenv(entry.key)); v != "" {
			if !filepath.IsAbs(v) {
				return "", entry.source, fmt.Errorf("config: %s must be an absolute path to the trusted Detent configuration directory", entry.key)
			}
			return filepath.Clean(v), entry.source, nil
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", configDirExecutable, nil
	}
	return resolveConfigDirForExecutable(exe), configDirExecutable, nil
}

// resolveConfigDirForExecutable returns the auto-discovered trusted
// configuration directory for an executable path. Installed releases use the
// stable install prefix (the parent of the <prefix>/bin/detent symlink) so an
// operator .env survives release upgrades; source checkouts and unpacked
// archives fall back to the executable ancestor containing the canonical skill
// tree.
func resolveConfigDirForExecutable(exe string) string {
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if prefix, ok := installedConfigDir(exe); ok {
		return prefix
	}
	dir := filepath.Dir(exe)
	for i := 0; i < 4; i++ {
		marker := filepath.Join(dir, ".agents", "skills", "CONTRACT.md")
		if info, err := os.Stat(marker); err == nil && info.Mode().IsRegular() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// installedConfigDir reports the stable install prefix when exe is a Detent
// binary under a release layout and an ancestor has the installer's
// <prefix>/bin/detent symlink.
func installedConfigDir(exe string) (string, bool) {
	if filepath.Base(exe) != "detent" {
		return "", false
	}
	dir := filepath.Dir(exe)
	for i := 0; i < 5; i++ {
		link := filepath.Join(dir, "bin", "detent")
		if info, err := os.Lstat(link); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if _, err := os.Stat(link); err == nil {
				return dir, true
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return filepath.Clean(p)
}

func pathWithin(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// validateTrustedConfigDir rejects configuration directories that resolve
// inside the target repository or workspace/state tree. Exact equality with
// the target repository is allowed only for an auto-discovered Detent home
// (self-checkout preflight), never for an explicit configuration directory.
func validateTrustedConfigDir(configDir, root, varRoot string, allowTargetRoot bool) error {
	if configDir == "" {
		return nil
	}
	canonical := canonicalPath(configDir)
	if varRoot != "" {
		if state := canonicalPath(varRoot); pathWithin(canonical, state) {
			return fmt.Errorf("config: trusted .env directory %s must not resolve inside the workspace state directory", configDir)
		}
	}
	if root != "" {
		if target := canonicalPath(root); pathWithin(canonical, target) {
			if allowTargetRoot && canonical == target {
				return nil
			}
			return fmt.Errorf("config: trusted .env directory %s must not resolve inside the target repository", configDir)
		}
	}
	return nil
}

// LoadDotEnv parses a .env file as configuration data. It never executes the
// file, expands variables, or modifies the process environment. A missing file
// returns an empty map and no error. Symlinks and non-regular files are
// rejected so the trusted configuration directory cannot redirect the read
// into the target repository or workspace.
func LoadDotEnv(path string) (map[string]string, error) {
	values := map[string]string{}
	if path == "" {
		return values, nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return values, nil
		}
		return nil, fmt.Errorf("config: stat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("config: %s is a symlink; refusing to follow a .env symlink", path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("config: %s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: read %s: %w", path, err)
	}
	return ParseDotEnv(data, path)
}

// ParseDotEnv parses KEY=value lines. Blank lines, # comments, optional
// "export " prefixes, and single- or double-quoted values are supported.
// Values are treated literally; shell syntax is never executed.
func ParseDotEnv(data []byte, path string) (map[string]string, error) {
	if path == "" {
		path = ".env"
	}
	out := map[string]string{}
	lines := strings.Split(string(data), "\n")
	for i, raw := range lines {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(line[len("export"):])
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("config: %s line %d: expected KEY=value", path, i+1)
		}
		key := strings.TrimSpace(line[:eq])
		if !validEnvKey(key) {
			return nil, fmt.Errorf("config: %s line %d: invalid variable name %q", path, i+1, key)
		}
		value, err := parseDotEnvValue(strings.TrimSpace(line[eq+1:]))
		if err != nil {
			return nil, fmt.Errorf("config: %s line %d: %w", path, i+1, err)
		}
		out[key] = value
	}
	return out, nil
}

func validEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, r := range key {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			continue
		}
		if i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

func parseDotEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	switch raw[0] {
	case '\'':
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", fmt.Errorf("unterminated single-quoted value")
		}
		value := raw[1 : 1+end]
		if trailing := strings.TrimSpace(raw[2+end:]); trailing != "" && !strings.HasPrefix(trailing, "#") {
			return "", fmt.Errorf("unexpected characters after quoted value")
		}
		return value, nil
	case '"':
		var b strings.Builder
		escaped := false
		closed := -1
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			if escaped {
				switch c {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '\\', '"':
					b.WriteByte(c)
				default:
					return "", fmt.Errorf("unsupported escape sequence \\%c", c)
				}
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				closed = i
				break
			}
			b.WriteByte(c)
		}
		if escaped {
			return "", fmt.Errorf("unterminated escape sequence")
		}
		if closed < 0 {
			return "", fmt.Errorf("unterminated double-quoted value")
		}
		if trailing := strings.TrimSpace(raw[closed+1:]); trailing != "" && !strings.HasPrefix(trailing, "#") {
			return "", fmt.Errorf("unexpected characters after quoted value")
		}
		return b.String(), nil
	default:
		if idx := inlineCommentIndex(raw); idx >= 0 {
			raw = strings.TrimSpace(raw[:idx])
		}
		return strings.TrimSpace(raw), nil
	}
}

func inlineCommentIndex(s string) int {
	for i, r := range s {
		if r == '#' && i > 0 && unicode.IsSpace(rune(s[i-1])) {
			return i
		}
	}
	return -1
}
