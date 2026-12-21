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
	for _, key := range []string{"DETENT_CONFIG_DIR", "DETENT_HOME"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			if abs, err := filepath.Abs(v); err == nil {
				return abs
			}
			return v
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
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

// LoadDotEnv parses a .env file as configuration data. It never executes the
// file, expands variables, or modifies the process environment. A missing file
// returns an empty map and no error.
func LoadDotEnv(path string) (map[string]string, error) {
	values := map[string]string{}
	if path == "" {
		return values, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return values, nil
		}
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
