package provider

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	DefaultPrimaryProvider  = ProviderOllama
	DefaultPrimaryModel     = "deepseek-v4.1-flash:1214-cloud"
	DefaultFallbackProvider = ProviderClaude
	DefaultFallbackModel    = "sonnet"
	DefaultClaudeBin        = "claude"
	DefaultOllamaBin        = "ollama"
	DefaultTaskTimeout      = 15 * time.Minute
	DefaultMaxTurns         = 50
)

// Overrides carries explicit CLI options. Empty strings and nil pointers mean
// the option was not supplied.
type Overrides struct {
	PrimaryProvider  string
	PrimaryModel     string
	FallbackProvider string
	FallbackModel    string
	FallbackEnabled  *bool
	ClaudeBin        string
	OllamaBin        string
	Timeout          *time.Duration
	MaxTurns         *int
}

// LoadOptions configures provider configuration loading. ConfigDir is the
// trusted Detent configuration directory containing the optional .env file; it
// is never the target repository.
type LoadOptions struct {
	Root      string
	VarRoot   string
	ConfigDir string
	Overrides Overrides
}

type Config struct {
	Root             string
	VarRoot          string
	PrimaryProvider  string
	PrimaryModel     string
	FallbackProvider string
	FallbackModel    string
	FallbackEnabled  bool
	ClaudeBin        string
	OllamaBin        string
	Timeout          time.Duration
	MaxTurns         int
}

// RoleBinding is the provider identity and model bound to an execution role.
type RoleBinding struct {
	Provider string
	Model    string
}

// WithDefaults fills unset fields with built-in defaults without changing
// explicitly configured values. It does not alter FallbackEnabled.
func (c Config) WithDefaults() Config {
	if c.PrimaryProvider == "" {
		c.PrimaryProvider = DefaultPrimaryProvider
	}
	if c.PrimaryModel == "" {
		c.PrimaryModel = DefaultPrimaryModel
	}
	if c.FallbackProvider == "" {
		c.FallbackProvider = DefaultFallbackProvider
	}
	if c.FallbackModel == "" {
		c.FallbackModel = DefaultFallbackModel
	}
	if c.ClaudeBin == "" {
		c.ClaudeBin = DefaultClaudeBin
	}
	if c.OllamaBin == "" {
		c.OllamaBin = DefaultOllamaBin
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTaskTimeout
	}
	if c.MaxTurns <= 0 {
		c.MaxTurns = DefaultMaxTurns
	}
	return c
}

// ValidateProviderName accepts provider identities allowed for execution roles.
func ValidateProviderName(name string) error {
	switch name {
	case ProviderClaude, ProviderOllama:
		return nil
	default:
		return fmt.Errorf("unsupported provider %q (want %q or %q)", name, ProviderClaude, ProviderOllama)
	}
}

func validateModel(role, model string) error {
	if model == "" {
		return fmt.Errorf("%s model must not be empty", role)
	}
	if strings.TrimSpace(model) != model {
		return fmt.Errorf("%s model %q must not have leading or trailing whitespace", role, model)
	}
	if strings.HasPrefix(model, "-") {
		return fmt.Errorf("%s model %q must not start with '-'", role, model)
	}
	for _, r := range model {
		if r == 0 || unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("%s model %q contains an invalid character", role, model)
		}
	}
	return nil
}

func validateBinary(name, bin string) error {
	if strings.TrimSpace(bin) == "" {
		return fmt.Errorf("%s binary must not be empty", name)
	}
	if strings.ContainsRune(bin, 0) {
		return fmt.Errorf("%s binary contains a NUL byte", name)
	}
	return nil
}

// Validate checks provider identities, models, and binaries before dispatch.
func (c Config) Validate() error {
	c = c.WithDefaults()
	if err := ValidateProviderName(c.PrimaryProvider); err != nil {
		return fmt.Errorf("primary %w", err)
	}
	if err := validateModel("primary", c.PrimaryModel); err != nil {
		return err
	}
	if err := ValidateProviderName(c.FallbackProvider); err != nil {
		return fmt.Errorf("fallback %w", err)
	}
	if err := validateModel("fallback", c.FallbackModel); err != nil {
		return err
	}
	if err := validateBinary("claude", c.ClaudeBin); err != nil {
		return err
	}
	if err := validateBinary("ollama", c.OllamaBin); err != nil {
		return err
	}
	return nil
}

// Binding returns the provider identity and model for a role.
func (c Config) Binding(profile string) (RoleBinding, error) {
	c = c.WithDefaults()
	var binding RoleBinding
	switch profile {
	case "", ProfilePrimary:
		binding = RoleBinding{Provider: c.PrimaryProvider, Model: c.PrimaryModel}
	case ProfileFallback:
		binding = RoleBinding{Provider: c.FallbackProvider, Model: c.FallbackModel}
	default:
		return RoleBinding{}, fmt.Errorf("provider: unknown profile %q", profile)
	}
	if err := ValidateProviderName(binding.Provider); err != nil {
		return RoleBinding{}, fmt.Errorf("provider: %s %w", profileLabel(profile), err)
	}
	if err := validateModel(profileLabel(profile), binding.Model); err != nil {
		return RoleBinding{}, fmt.Errorf("provider: %w", err)
	}
	return binding, nil
}

func profileLabel(profile string) string {
	if profile == "" {
		return ProfilePrimary
	}
	return profile
}

type settingSource string

const (
	sourceDefault settingSource = "default"
	sourceLegacy  settingSource = "legacy"
	sourceDotenv  settingSource = ".env"
	sourceEnv     settingSource = "environment"
	sourceCLI     settingSource = "explicit option"
)

type resolvedSetting struct {
	value  string
	source settingSource
	origin string
}

func (s resolvedSetting) describe() string {
	if s.origin != "" {
		return s.origin
	}
	return string(s.source)
}

// resolveSetting implements precedence: explicit CLI option, process
// DETENT_* environment, operator .env, legacy ORCHESTRATOR_* environment, then
// the supplied default.
func resolveSetting(canonical, override string, dotenv map[string]string, def string) resolvedSetting {
	if v := strings.TrimSpace(override); v != "" {
		return resolvedSetting{value: v, source: sourceCLI, origin: "explicit option"}
	}
	if v := strings.TrimSpace(os.Getenv(canonical)); v != "" {
		return resolvedSetting{value: v, source: sourceEnv, origin: canonical + " environment variable"}
	}
	if v := strings.TrimSpace(dotenv[canonical]); v != "" {
		return resolvedSetting{value: v, source: sourceDotenv, origin: canonical + " from .env"}
	}
	legacy := "ORCHESTRATOR_" + strings.TrimPrefix(canonical, "DETENT_")
	if v := strings.TrimSpace(os.Getenv(legacy)); v != "" {
		return resolvedSetting{value: v, source: sourceLegacy, origin: "legacy " + legacy + " environment variable"}
	}
	return resolvedSetting{value: def, source: sourceDefault}
}

// LoadConfig loads configuration with the documented precedence and validates
// provider names and models before dispatch. The .env file is read only from
// the trusted Detent configuration directory.
func LoadConfig(opts LoadOptions) (Config, error) {
	configDir := strings.TrimSpace(opts.ConfigDir)
	if configDir == "" {
		configDir = ResolveConfigDir()
	}
	dotenv := map[string]string{}
	if configDir != "" {
		var err error
		dotenv, err = LoadDotEnv(filepath.Join(configDir, ".env"))
		if err != nil {
			return Config{}, err
		}
	}

	primaryModelSetting := resolveSetting("DETENT_PRIMARY_MODEL", opts.Overrides.PrimaryModel, dotenv, DefaultPrimaryModel)
	fallbackModelSetting := resolveSetting("DETENT_FALLBACK_MODEL", opts.Overrides.FallbackModel, dotenv, DefaultFallbackModel)

	// Legacy role models preserve the original role provider identity when no
	// explicit provider is configured at a higher precedence level.
	primaryProviderDefault := DefaultPrimaryProvider
	if primaryModelSetting.source == sourceLegacy {
		primaryProviderDefault = ProviderClaude
	}
	fallbackProviderDefault := DefaultFallbackProvider
	if fallbackModelSetting.source == sourceLegacy {
		fallbackProviderDefault = ProviderOllama
	}
	primaryProviderSetting := resolveSetting("DETENT_PRIMARY_PROVIDER", opts.Overrides.PrimaryProvider, dotenv, primaryProviderDefault)
	fallbackProviderSetting := resolveSetting("DETENT_FALLBACK_PROVIDER", opts.Overrides.FallbackProvider, dotenv, fallbackProviderDefault)

	fallbackEnabledOverride := ""
	if opts.Overrides.FallbackEnabled != nil {
		fallbackEnabledOverride = strconv.FormatBool(*opts.Overrides.FallbackEnabled)
	}
	fallbackEnabledSetting := resolveSetting("DETENT_FALLBACK_ENABLED", fallbackEnabledOverride, dotenv, "true")
	fallbackEnabled, err := strconv.ParseBool(fallbackEnabledSetting.value)
	if err != nil {
		return Config{}, fmt.Errorf("config: DETENT_FALLBACK_ENABLED (%s): invalid boolean %q", fallbackEnabledSetting.describe(), fallbackEnabledSetting.value)
	}

	timeout := DefaultTaskTimeout
	timeoutSetting := resolveSetting("DETENT_TASK_TIMEOUT", durationOverride(opts.Overrides.Timeout), dotenv, "")
	if timeoutSetting.value != "" {
		if d, err := time.ParseDuration(timeoutSetting.value); err == nil && d > 0 {
			timeout = d
		}
	}
	maxTurns := DefaultMaxTurns
	maxTurnsSetting := resolveSetting("DETENT_MAX_TURNS", intOverride(opts.Overrides.MaxTurns), dotenv, "")
	if maxTurnsSetting.value != "" {
		if n, err := strconv.Atoi(maxTurnsSetting.value); err == nil && n > 0 {
			maxTurns = n
		}
	}

	cfg := Config{
		Root:             opts.Root,
		VarRoot:          opts.VarRoot,
		PrimaryProvider:  primaryProviderSetting.value,
		PrimaryModel:     primaryModelSetting.value,
		FallbackProvider: fallbackProviderSetting.value,
		FallbackModel:    fallbackModelSetting.value,
		FallbackEnabled:  fallbackEnabled,
		ClaudeBin:        resolveSetting("DETENT_CLAUDE_BIN", opts.Overrides.ClaudeBin, dotenv, DefaultClaudeBin).value,
		OllamaBin:        resolveSetting("DETENT_OLLAMA_BIN", opts.Overrides.OllamaBin, dotenv, DefaultOllamaBin).value,
		Timeout:          timeout,
		MaxTurns:         maxTurns,
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	return cfg, nil
}

func durationOverride(d *time.Duration) string {
	if d == nil {
		return ""
	}
	return d.String()
}

func intOverride(n *int) string {
	if n == nil {
		return ""
	}
	return strconv.Itoa(n)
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

// claudeEnv is the allowlisted environment for the native Claude Code
// identity. It preserves the existing subscription login via HOME and never
// forwards Ollama or Anthropic API keys.
func claudeEnv() []string {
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

// ollamaEnv is the allowlisted environment for the Ollama-hosted Claude
// identity. It isolates HOME, Claude configuration, and temporary files while
// forwarding the existing Ollama API key when present.
func ollamaEnv(tempHome string) []string {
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
