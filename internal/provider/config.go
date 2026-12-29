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
	DefaultMaxCooldown      = 2 * time.Minute
	DefaultQuotaCooldown    = 30 * time.Second
)

// Overrides carries explicit CLI options. Empty strings and nil pointers mean
// the option was not supplied.
type Overrides struct {
	PrimaryProvider  string
	PrimaryModel     string
	FallbackProvider string
	FallbackModel    string
	ReviewerProvider string
	ReviewerModel    string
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
	ReviewerProvider string
	ReviewerModel    string
	FallbackEnabled  bool
	ClaudeBin        string
	OllamaBin        string
	Timeout          time.Duration
	MaxTurns         int
	MaxCooldown      time.Duration
	QuotaCooldown    time.Duration
	// Profiles holds validated operator-defined named provider profiles.
	Profiles map[string]RoleBinding
	// SkillOverrides and TaskOverrides select profiles for matching tasks.
	SkillOverrides map[string]RouteOverride
	TaskOverrides  map[string]RouteOverride
	// Pricing holds operator-configured per-model rates used only to estimate
	// cost when a provider reports tokens but no cost.
	Pricing map[string]Price
	// LaunchPATH replaces the fixed PATH of Ollama launches. Tests only: no
	// setting or flag sets it.
	LaunchPATH string
}

// RoleBinding is the provider identity and model bound to an execution role or
// operator-defined profile.
type RoleBinding struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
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
	if c.MaxCooldown <= 0 {
		c.MaxCooldown = DefaultMaxCooldown
	}
	if c.QuotaCooldown <= 0 {
		c.QuotaCooldown = DefaultQuotaCooldown
	}
	if c.QuotaCooldown > c.MaxCooldown {
		c.QuotaCooldown = c.MaxCooldown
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

// ParseReviewerModels parses the comma-separated reviewer model setting in
// order, trimming whitespace around entries. Empty entries and invalid model
// names are rejected; duplicates are preserved.
func ParseReviewerModels(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		model := strings.TrimSpace(part)
		if model == "" {
			return nil, fmt.Errorf("reviewer model list contains an empty entry")
		}
		if err := validateModel("reviewer", model); err != nil {
			return nil, err
		}
		out = append(out, model)
	}
	return out, nil
}

// ReviewerModelList returns the ordered reviewer models, or nil when reviewer
// settings are unset.
func (c Config) ReviewerModelList() ([]string, error) {
	if c.ReviewerProvider == "" && c.ReviewerModel == "" {
		return nil, nil
	}
	if c.ReviewerProvider == "" {
		return nil, fmt.Errorf("reviewer provider must be set when reviewer model is set")
	}
	if strings.TrimSpace(c.ReviewerModel) == "" {
		return nil, fmt.Errorf("reviewer model must be set when reviewer provider is set")
	}
	if err := ValidateProviderName(c.ReviewerProvider); err != nil {
		return nil, fmt.Errorf("reviewer %w", err)
	}
	return ParseReviewerModels(c.ReviewerModel)
}

// ReviewerBindings returns one ordered provider/model binding per configured
// reviewer model.
func (c Config) ReviewerBindings() ([]RoleBinding, error) {
	models, err := c.ReviewerModelList()
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, nil
	}
	out := make([]RoleBinding, len(models))
	for i, model := range models {
		out[i] = RoleBinding{Provider: c.ReviewerProvider, Model: model}
	}
	return out, nil
}

// withBinding returns a copy of the configuration with one profile bound to
// the given provider/model pair.
func (c Config) withBinding(profile string, binding RoleBinding) Config {
	switch profile {
	case "", ProfilePrimary:
		c.PrimaryProvider, c.PrimaryModel = binding.Provider, binding.Model
	case ProfileFallback:
		c.FallbackProvider, c.FallbackModel = binding.Provider, binding.Model
	case ProfileReviewer:
		c.ReviewerProvider, c.ReviewerModel = binding.Provider, binding.Model
	default:
		profiles := make(map[string]RoleBinding, len(c.Profiles))
		for name, b := range c.Profiles {
			profiles[name] = b
		}
		profiles[profile] = binding
		c.Profiles = profiles
	}
	return c
}

func validateBinary(name, bin, root, varRoot string) error {
	if strings.TrimSpace(bin) == "" {
		return fmt.Errorf("%s binary must not be empty", name)
	}
	if strings.ContainsRune(bin, 0) {
		return fmt.Errorf("%s binary contains a NUL byte", name)
	}
	if strings.ContainsRune(bin, filepath.Separator) || strings.Contains(bin, "/") {
		if !filepath.IsAbs(bin) {
			return fmt.Errorf("%s binary %q must be an absolute path when it contains a path separator", name, bin)
		}
		resolved := canonicalPath(bin)
		if root != "" && pathWithin(resolved, canonicalPath(root)) {
			return fmt.Errorf("%s binary %q must not resolve inside the target repository", name, bin)
		}
		if varRoot != "" && pathWithin(resolved, canonicalPath(varRoot)) {
			return fmt.Errorf("%s binary %q must not resolve inside the workspace state directory", name, bin)
		}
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
	if c.ReviewerProvider != "" || c.ReviewerModel != "" {
		if c.ReviewerProvider == "" {
			return fmt.Errorf("reviewer provider must be set when reviewer model is set")
		}
		if strings.TrimSpace(c.ReviewerModel) == "" {
			return fmt.Errorf("reviewer model must be set when reviewer provider is set")
		}
		if err := ValidateProviderName(c.ReviewerProvider); err != nil {
			return fmt.Errorf("reviewer %w", err)
		}
		if _, err := ParseReviewerModels(c.ReviewerModel); err != nil {
			return err
		}
	}
	if err := c.validateProfilesAndOverrides(); err != nil {
		return err
	}
	if err := validateBinary("claude", c.ClaudeBin, c.Root, c.VarRoot); err != nil {
		return err
	}
	if err := validateBinary("ollama", c.OllamaBin, c.Root, c.VarRoot); err != nil {
		return err
	}
	return nil
}

// ReviewerConfigured reports whether both reviewer settings are present.
func (c Config) ReviewerConfigured() bool {
	return c.ReviewerProvider != "" && strings.TrimSpace(c.ReviewerModel) != ""
}

// ReviewerIndependent reports whether every configured reviewer binding
// differs from the implementation primary and, when enabled, fallback bindings.
func (c Config) ReviewerIndependent() bool {
	c = c.WithDefaults()
	if !c.ReviewerConfigured() {
		return false
	}
	bindings, err := c.ReviewerBindings()
	if err != nil || len(bindings) == 0 {
		return false
	}
	primary, err := c.Binding(ProfilePrimary)
	if err != nil {
		return false
	}
	var fallback RoleBinding
	if c.FallbackEnabled {
		fallback, err = c.Binding(ProfileFallback)
		if err != nil {
			return false
		}
	}
	for _, reviewer := range bindings {
		if reviewer == primary {
			return false
		}
		if c.FallbackEnabled && reviewer == fallback {
			return false
		}
	}
	return true
}

// Binding returns the provider identity and model for a role. When reviewer
// settings are unset, the reviewer profile keeps today's routing by resolving
// to the primary binding.
func (c Config) Binding(profile string) (RoleBinding, error) {
	c = c.WithDefaults()
	var binding RoleBinding
	switch profile {
	case "", ProfilePrimary:
		binding = RoleBinding{Provider: c.PrimaryProvider, Model: c.PrimaryModel}
	case ProfileFallback:
		binding = RoleBinding{Provider: c.FallbackProvider, Model: c.FallbackModel}
	case ProfileReviewer:
		if c.ReviewerProvider == "" && c.ReviewerModel == "" {
			binding = RoleBinding{Provider: c.PrimaryProvider, Model: c.PrimaryModel}
		} else {
			bindings, err := c.ReviewerBindings()
			if err != nil {
				return RoleBinding{}, fmt.Errorf("provider: %w", err)
			}
			if len(bindings) == 0 {
				return RoleBinding{}, fmt.Errorf("provider: reviewer model must be set when reviewer provider is set")
			}
			binding = bindings[0]
		}
	default:
		var ok bool
		binding, ok = c.Profiles[profile]
		if !ok {
			return RoleBinding{}, fmt.Errorf("provider: unknown profile %q", profile)
		}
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

// LoadTrustedDotEnv loads the optional .env from the operator's trusted Detent
// configuration directory. It applies the same trust checks used by provider
// configuration so the target repository or state tree can never supply
// credentials or other settings.
func LoadTrustedDotEnv(root, varRoot string) (map[string]string, error) {
	configDir, dirSource, err := resolveConfigDirStrict()
	if err != nil {
		return nil, err
	}
	if configDir == "" {
		return map[string]string{}, nil
	}
	allowTargetRoot := dirSource == configDirEnvHome || dirSource == configDirExecutable
	if err := validateTrustedConfigDir(configDir, root, varRoot, allowTargetRoot); err != nil {
		return nil, err
	}
	return LoadDotEnv(filepath.Join(configDir, ".env"))
}

// LoadConfig loads configuration with the documented precedence and validates
// provider names and models before dispatch. The .env file is read only from
// the trusted Detent configuration directory.
func LoadConfig(opts LoadOptions) (Config, error) {
	configDir := strings.TrimSpace(opts.ConfigDir)
	dirSource := configDirExplicit
	if configDir != "" {
		if !filepath.IsAbs(configDir) {
			return Config{}, fmt.Errorf("config: trusted configuration directory %q must be absolute", configDir)
		}
	} else {
		var err error
		configDir, dirSource, err = resolveConfigDirStrict()
		if err != nil {
			return Config{}, err
		}
	}
	dotenv := map[string]string{}
	if configDir != "" {
		allowTargetRoot := dirSource == configDirEnvHome || dirSource == configDirExecutable
		if err := validateTrustedConfigDir(configDir, opts.Root, opts.VarRoot, allowTargetRoot); err != nil {
			return Config{}, err
		}
		var err error
		dotenv, err = LoadDotEnv(filepath.Join(configDir, ".env"))
		if err != nil {
			return Config{}, err
		}
	}

	primaryProviderSetting := resolveSetting("DETENT_PRIMARY_PROVIDER", opts.Overrides.PrimaryProvider, dotenv, "")
	primaryModelSetting := resolveSetting("DETENT_PRIMARY_MODEL", opts.Overrides.PrimaryModel, dotenv, "")
	fallbackProviderSetting := resolveSetting("DETENT_FALLBACK_PROVIDER", opts.Overrides.FallbackProvider, dotenv, "")
	fallbackModelSetting := resolveSetting("DETENT_FALLBACK_MODEL", opts.Overrides.FallbackModel, dotenv, "")
	reviewerProviderSetting := resolveSetting("DETENT_REVIEWER_PROVIDER", opts.Overrides.ReviewerProvider, dotenv, "")
	reviewerModelSetting := resolveSetting("DETENT_REVIEWER_MODEL", opts.Overrides.ReviewerModel, dotenv, "")
	claudeBinSetting := resolveSetting("DETENT_CLAUDE_BIN", opts.Overrides.ClaudeBin, dotenv, "")
	ollamaBinSetting := resolveSetting("DETENT_OLLAMA_BIN", opts.Overrides.OllamaBin, dotenv, "")
	timeoutSetting := resolveSetting("DETENT_TASK_TIMEOUT", durationOverride(opts.Overrides.Timeout), dotenv, "")
	maxTurnsSetting := resolveSetting("DETENT_MAX_TURNS", intOverride(opts.Overrides.MaxTurns), dotenv, "")
	maxCooldownSetting := resolveSetting("DETENT_MAX_COOLDOWN", "", dotenv, "")
	quotaCooldownSetting := resolveSetting("DETENT_QUOTA_COOLDOWN", "", dotenv, "")
	profilesSetting := resolveSetting("DETENT_PROVIDER_PROFILES", "", dotenv, "")
	skillOverridesSetting := resolveSetting("DETENT_SKILL_OVERRIDES", "", dotenv, "")
	taskOverridesSetting := resolveSetting("DETENT_TASK_OVERRIDES", "", dotenv, "")
	pricingSetting := resolveSetting("DETENT_MODEL_PRICING", "", dotenv, "")
	fallbackEnabledOverride := ""
	if opts.Overrides.FallbackEnabled != nil {
		fallbackEnabledOverride = strconv.FormatBool(*opts.Overrides.FallbackEnabled)
	}
	fallbackEnabledSetting := resolveSetting("DETENT_FALLBACK_ENABLED", fallbackEnabledOverride, dotenv, "true")

	// An effective legacy ORCHESTRATOR_* setting selects the original role
	// defaults for both roles unless a higher-precedence value overrides them.
	legacyActive := false
	for _, setting := range []resolvedSetting{
		primaryProviderSetting, primaryModelSetting,
		fallbackProviderSetting, fallbackModelSetting,
		reviewerProviderSetting, reviewerModelSetting,
		claudeBinSetting, ollamaBinSetting,
		timeoutSetting, maxTurnsSetting, fallbackEnabledSetting,
		maxCooldownSetting, quotaCooldownSetting,
	} {
		if setting.source == sourceLegacy {
			legacyActive = true
			break
		}
	}
	primaryProviderDefault := DefaultPrimaryProvider
	primaryModelDefault := DefaultPrimaryModel
	fallbackProviderDefault := DefaultFallbackProvider
	fallbackModelDefault := DefaultFallbackModel
	if legacyActive {
		primaryProviderDefault = ProviderClaude
		primaryModelDefault = "sonnet"
		fallbackProviderDefault = ProviderOllama
		fallbackModelDefault = DefaultPrimaryModel
	}
	if primaryProviderSetting.source == sourceDefault {
		primaryProviderSetting.value = primaryProviderDefault
	}
	if primaryModelSetting.source == sourceDefault {
		primaryModelSetting.value = primaryModelDefault
	}
	if fallbackProviderSetting.source == sourceDefault {
		fallbackProviderSetting.value = fallbackProviderDefault
	}
	if fallbackModelSetting.source == sourceDefault {
		fallbackModelSetting.value = fallbackModelDefault
	}
	if claudeBinSetting.source == sourceDefault {
		claudeBinSetting.value = DefaultClaudeBin
	}
	if ollamaBinSetting.source == sourceDefault {
		ollamaBinSetting.value = DefaultOllamaBin
	}

	fallbackEnabled, err := strconv.ParseBool(fallbackEnabledSetting.value)
	if err != nil {
		return Config{}, fmt.Errorf("config: DETENT_FALLBACK_ENABLED (%s): invalid boolean %q", fallbackEnabledSetting.describe(), fallbackEnabledSetting.value)
	}
	profiles, err := parseProfilesSetting(profilesSetting.value)
	if err != nil {
		return Config{}, fmt.Errorf("config: DETENT_PROVIDER_PROFILES (%s): %w", profilesSetting.describe(), err)
	}
	skillOverrides, err := parseOverridesSetting(skillOverridesSetting.value)
	if err != nil {
		return Config{}, fmt.Errorf("config: DETENT_SKILL_OVERRIDES (%s): %w", skillOverridesSetting.describe(), err)
	}
	taskOverrides, err := parseOverridesSetting(taskOverridesSetting.value)
	if err != nil {
		return Config{}, fmt.Errorf("config: DETENT_TASK_OVERRIDES (%s): %w", taskOverridesSetting.describe(), err)
	}

	pricing, err := parsePricingSetting(pricingSetting.value)
	if err != nil {
		return Config{}, fmt.Errorf("config: DETENT_MODEL_PRICING (%s): %w", pricingSetting.describe(), err)
	}

	timeout := DefaultTaskTimeout
	if timeoutSetting.value != "" {
		if d, err := time.ParseDuration(timeoutSetting.value); err == nil && d > 0 {
			timeout = d
		}
	}
	maxTurns := DefaultMaxTurns
	if maxTurnsSetting.value != "" {
		if n, err := strconv.Atoi(maxTurnsSetting.value); err == nil && n > 0 {
			maxTurns = n
		}
	}
	maxCooldown := DefaultMaxCooldown
	if maxCooldownSetting.value != "" {
		if d, err := time.ParseDuration(maxCooldownSetting.value); err == nil && d > 0 {
			maxCooldown = d
		}
	}
	quotaCooldown := DefaultQuotaCooldown
	if quotaCooldownSetting.value != "" {
		if d, err := time.ParseDuration(quotaCooldownSetting.value); err == nil && d > 0 {
			quotaCooldown = d
		}
	}
	if quotaCooldown > maxCooldown {
		quotaCooldown = maxCooldown
	}

	cfg := Config{
		Root:             opts.Root,
		VarRoot:          opts.VarRoot,
		PrimaryProvider:  primaryProviderSetting.value,
		PrimaryModel:     primaryModelSetting.value,
		FallbackProvider: fallbackProviderSetting.value,
		FallbackModel:    fallbackModelSetting.value,
		ReviewerProvider: reviewerProviderSetting.value,
		ReviewerModel:    reviewerModelSetting.value,
		FallbackEnabled:  fallbackEnabled,
		ClaudeBin:        claudeBinSetting.value,
		OllamaBin:        ollamaBinSetting.value,
		Timeout:          timeout,
		MaxTurns:         maxTurns,
		MaxCooldown:      maxCooldown,
		QuotaCooldown:    quotaCooldown,
		Profiles:         profiles,
		SkillOverrides:   skillOverrides,
		TaskOverrides:    taskOverrides,
		Pricing:          pricing,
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
	return strconv.Itoa(*n)
}

func resolveBin(bin string) (string, error) {
	if strings.ContainsRune(bin, os.PathSeparator) {
		return bin, nil
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		if abs, aerr := filepath.Abs(p); aerr == nil {
			p = abs
		}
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

// ollamaClaude returns the Claude Code executable `ollama launch claude` will
// run. Ollama looks on PATH, then under HOME, which is empty for every Detent
// launch; finding neither, `--yes` downloads and installs the latest release.
// Refusing here keeps an unverified binary from ever being launched.
func ollamaClaude(cfg Config) (string, error) {
	dirs := cfg.LaunchPATH
	if dirs == "" {
		dirs = defaultPATH()
	}
	for _, dir := range filepath.SplitList(dirs) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p, err := exec.LookPath(filepath.Join(dir, DefaultClaudeBin)); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("Claude Code %q not found in %s, where `ollama launch claude` looks for it; install or link it there (DETENT_CLAUDE_BIN does not apply to Ollama)", DefaultClaudeBin, dirs)
}

// ollamaEnv is the allowlisted environment for the Ollama-hosted Claude
// identity. It isolates HOME, Claude configuration, and temporary files while
// forwarding the existing Ollama API key when present.
func ollamaEnv(tempHome, path string) []string {
	user := os.Getenv("USER")
	if user == "" {
		user = "detent"
	}
	if path == "" {
		path = defaultPATH()
	}
	env := []string{
		"PATH=" + path,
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

// RedactAll redacts like RedactSecrets and also removes the secret values
// currently set in this process environment.
func RedactAll(s string) string { return RedactSecrets(s, secretEnvValues()...) }

func secretEnvValues() []string {
	var vals []string
	for _, k := range []string{"OLLAMA_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if v := os.Getenv(k); len(strings.TrimSpace(v)) >= 8 {
			vals = append(vals, v)
		}
	}
	return vals
}
