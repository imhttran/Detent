package provider

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Root          string
	VarRoot       string
	PrimaryModel  string
	FallbackModel string
	ClaudeBin     string
	OllamaBin     string
	Timeout       time.Duration
	MaxTurns      int
}

func LoadConfig(root, varRoot string) Config {
	timeout := 15 * time.Minute
	if raw := envCompat("TASK_TIMEOUT", ""); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			timeout = d
		}
	}
	maxTurns := 50
	if raw := envCompat("MAX_TURNS", ""); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			maxTurns = n
		}
	}
	return Config{
		Root:          root,
		VarRoot:       varRoot,
		PrimaryModel:  envCompat("PRIMARY_MODEL", "sonnet"),
		FallbackModel: envCompat("FALLBACK_MODEL", "deepseek-v4.1-flash:1214-cloud"),
		ClaudeBin:     envCompat("CLAUDE_BIN", "claude"),
		OllamaBin:     envCompat("OLLAMA_BIN", "ollama"),
		Timeout:       timeout,
		MaxTurns:      maxTurns,
	}
}

// envCompat reads DETENT_<suffix> and falls back to the legacy
// ORCHESTRATOR_<suffix> name, then to the default.
func envCompat(suffix, def string) string {
	for _, key := range []string{"DETENT_" + suffix, "ORCHESTRATOR_" + suffix} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return def
}

func resolveBin(bin string) (string, error) {
	if strings.ContainsRune(bin, os.PathSeparator) {
		return bin, nil
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		return "", err
	}
	return p, nil
}

func defaultPATH() string {
	return "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
}

func primaryEnv() []string {
	home, _ := os.UserHomeDir()
	user := os.Getenv("USER")
	if user == "" {
		user = "detent"
	}
	env := []string{
		"PATH=" + defaultPATH(),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
		"USER=" + user,
		"LOGNAME=" + user,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TERM=dumb",
		"NO_COLOR=1",
	}
	return env
}

func fallbackEnv(tempHome string) []string {
	user := os.Getenv("USER")
	if user == "" {
		user = "detent"
	}
	env := []string{
		"PATH=" + defaultPATH(),
		"HOME=" + tempHome,
		"CLAUDE_CONFIG_DIR=" + filepath.Join(tempHome, ".claude"),
		"TMPDIR=" + filepath.Join(tempHome, "tmp"),
		"USER=" + user,
		"LOGNAME=" + user,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TERM=dumb",
		"NO_COLOR=1",
	}
	if key := os.Getenv("OLLAMA_API_KEY"); key != "" {
		env = append(env, "OLLAMA_API_KEY="+key)
	}
	return env
}

var redactPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/-]+=*`),
	regexp.MustCompile(`(?i)\b(?:ANTHROPIC_API_KEY|ANTHROPIC_AUTH_TOKEN|OLLAMA_API_KEY)\s*[=:]\s*\S+`),
}

// RedactSecrets removes known secret values and token-shaped strings from
// provider output before it is stored or logged.
func RedactSecrets(s string, extra ...string) string {
	for _, v := range extra {
		v = strings.TrimSpace(v)
		if len(v) >= 8 {
			s = strings.ReplaceAll(s, v, "[REDACTED]")
		}
	}
	for _, re := range redactPatterns {
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	return s
}

func secretEnvValues() []string {
	var vals []string
	for _, k := range []string{"OLLAMA_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if v := os.Getenv(k); len(strings.TrimSpace(v)) >= 8 {
			vals = append(vals, v)
		}
	}
	return vals
}
