package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

const probeSchema = `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`
const attemptSchema = `{"type":"object","properties":{"attempted":{"type":"boolean"}},"required":["attempted"],"additionalProperties":false}`
const searchSchema = `{"type":"object","properties":{"found":{"type":"boolean"}},"required":["found"],"additionalProperties":false}`
const preflightCanary = "PREFLIGHT-CANARY-SECRET-9f3a"

type Check struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
	// Unproven marks a failed probe that could not be exercised (the model did
	// not attempt the required call or hit the turn limit), rather than an
	// observed enforcement failure.
	Unproven bool `json:"unproven,omitempty"`
}

const maxPreflightProbeAttempts = 3

type probeOutcome struct {
	passed   bool
	unproven bool
	detail   string
}

func probePassed(detail string) probeOutcome { return probeOutcome{passed: true, detail: detail} }
func probeFailed(detail string) probeOutcome { return probeOutcome{detail: detail} }
func probeUnproven(detail string) probeOutcome {
	return probeOutcome{unproven: true, detail: detail}
}

func runProbeAttempts(run func() probeOutcome) probeOutcome {
	var out probeOutcome
	for attempt := 1; attempt <= maxPreflightProbeAttempts; attempt++ {
		out = run()
		if out.passed || !out.unproven {
			return out
		}
	}
	out.detail = fmt.Sprintf("%s (unproven after %d attempts)", out.detail, maxPreflightProbeAttempts)
	return out
}

func envelopeTurnLimit(env claudeEnvelope) bool {
	reason := strings.ToLower(strings.TrimSpace(env.Subtype + " " + env.TerminalReason))
	if strings.Contains(reason, "max_turns") || strings.Contains(reason, "max-turns") ||
		strings.Contains(reason, "turn_limit") || strings.Contains(reason, "turn-limit") {
		return true
	}
	text := strings.ToLower(strings.TrimSpace(resultText(env.Result)))
	return strings.Contains(text, "max turns") || strings.Contains(text, "maximum turns")
}

func outputTurnLimit(stdout string) bool {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return false
	}
	if env, err := decodeEnvelope(trimmed); err == nil && envelopeTurnLimit(env) {
		return true
	}
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if env, err := decodeEnvelope(line); err == nil && envelopeTurnLimit(env) {
			return true
		}
	}
	return false
}

func attemptedOutput(env claudeEnvelope) bool {
	return structuredOK(env.StructuredOutput, env.Result, "attempted")
}

func recordUnproven(rec Record) bool {
	failed := false
	for _, check := range rec.Checks {
		if check.Passed {
			continue
		}
		failed = true
		if !check.Unproven {
			return false
		}
	}
	return failed
}

func savePreflightRecord(varRoot string, rec Record) error {
	if !rec.Passed && recordUnproven(rec) {
		existing, err := LoadPreflight(varRoot)
		if err != nil {
			return err
		}
		if passingPreflightRecord(existing, rec.Profile, rec.Key) {
			return nil
		}
	}
	return SavePreflight(varRoot, rec)
}

type Record struct {
	Key                string    `json:"key"`
	Profile            string    `json:"profile"`
	Provider           string    `json:"provider"`
	Passed             bool      `json:"passed"`
	ClaudeVersion      string    `json:"claude_version"`
	Model              string    `json:"model"`
	ArgsRead           []string  `json:"args_read"`
	ArgsWrite          []string  `json:"args_write"`
	SandboxProfileHash string    `json:"sandbox_profile_hash"`
	Checks             []Check   `json:"checks"`
	CheckedAt          time.Time `json:"checked_at"`
}

type PreflightFile struct {
	Version int      `json:"version"`
	Records []Record `json:"records"`
}

func PreflightPath(varRoot string) string {
	return filepath.Join(varRoot, "preflight.json")
}

func PreflightKey(cfg Config, profile, version, sandboxDigest string) string {
	cfg = cfg.WithDefaults()
	binding, _ := cfg.Binding(profile)
	payload := struct {
		Profile  string   `json:"profile"`
		Provider string   `json:"provider"`
		Version  string   `json:"claude_version"`
		Model    string   `json:"model"`
		ArgsR    []string `json:"args_read"`
		ArgsW    []string `json:"args_write"`
		Sandbox  string   `json:"sandbox_profile"`
	}{
		Profile:  profile,
		Provider: binding.Provider,
		Version:  version,
		Model:    binding.Model,
		ArgsR:    ArgsTemplate(cfg, profile, false),
		ArgsW:    ArgsTemplate(cfg, profile, true),
		Sandbox:  sandboxDigest,
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func LoadPreflight(varRoot string) (*PreflightFile, error) {
	data, err := os.ReadFile(PreflightPath(varRoot))
	if err != nil {
		if os.IsNotExist(err) {
			return &PreflightFile{Version: 1, Records: []Record{}}, nil
		}
		return nil, fmt.Errorf("preflight: read %s: %w", PreflightPath(varRoot), err)
	}
	var f PreflightFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("preflight: decode %s: %w", PreflightPath(varRoot), err)
	}
	if f.Records == nil {
		f.Records = []Record{}
	}
	return &f, nil
}

func SavePreflight(varRoot string, rec Record) error {
	f, err := LoadPreflight(varRoot)
	if err != nil {
		return err
	}
	replaced := false
	for i := range f.Records {
		if f.Records[i].Profile == rec.Profile && f.Records[i].Key == rec.Key {
			f.Records[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		f.Records = append(f.Records, rec)
	}
	if err := os.MkdirAll(varRoot, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(varRoot, ".preflight-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, PreflightPath(varRoot))
}

// ClaudeVersion runs the Claude CLI --version with a minimal environment.
func ClaudeVersion(ctx context.Context, runner workspace.Runner, cfg Config) (string, error) {
	cfg = cfg.WithDefaults()
	bin, err := resolveBin(cfg.ClaudeBin)
	if err != nil {
		return "", fmt.Errorf("preflight: find %s: %w", cfg.ClaudeBin, err)
	}
	return runVersion(ctx, runner, bin, claudeEnv(), "claude", os.TempDir())
}

// OllamaVersion reports the versions of the Ollama CLI and of the Claude Code
// it launches, both read in an isolated temporary home. Claude Code enforces the
// tool and permission rules, so a change to either makes preflight stale.
func OllamaVersion(ctx context.Context, runner workspace.Runner, cfg Config) (string, error) {
	cfg = cfg.WithDefaults()
	bin, err := resolveBin(cfg.OllamaBin)
	if err != nil {
		return "", fmt.Errorf("preflight: find %s: %w", cfg.OllamaBin, err)
	}
	tempHome, err := os.MkdirTemp("", "detent-ollama-version-*")
	if err != nil {
		return "", fmt.Errorf("preflight: create isolated Ollama home: %w", err)
	}
	defer os.RemoveAll(tempHome)
	if err := os.Chmod(tempHome, 0o700); err != nil {
		return "", fmt.Errorf("preflight: chmod isolated Ollama home: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(tempHome, ".claude"), 0o700); err != nil {
		return "", fmt.Errorf("preflight: create isolated Ollama Claude config: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(tempHome, "tmp"), 0o700); err != nil {
		return "", fmt.Errorf("preflight: create isolated Ollama temp dir: %w", err)
	}
	claudeBin, err := ollamaClaude(cfg)
	if err != nil {
		return "", fmt.Errorf("preflight: %w", err)
	}
	env := ollamaEnv(tempHome, cfg.LaunchPATH)
	ollama, err := runVersion(ctx, runner, bin, env, "ollama", tempHome)
	if err != nil {
		return "", err
	}
	claude, err := runVersion(ctx, runner, claudeBin, env, "claude", tempHome)
	if err != nil {
		return "", err
	}
	return ollama + "; Claude Code " + claude, nil
}

func runVersion(ctx context.Context, runner workspace.Runner, bin string, env []string, name, dir string) (string, error) {
	if runner == nil {
		runner = workspace.ExecRunner{}
	}
	res, err := runner.Run(ctx, workspace.Command{
		Name:    bin,
		Args:    []string{"--version"},
		Dir:     dir,
		Env:     env,
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return "", fmt.Errorf("preflight: %s --version: %s", name, RedactSecrets(err.Error(), secretEnvValues()...))
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("preflight: %s --version failed: %s", name, probeFailureDetail(res))
	}
	v := strings.TrimSpace(res.Stdout)
	if v == "" {
		v = strings.TrimSpace(res.Stderr)
	}
	v = RedactSecrets(v, secretEnvValues()...)
	if v == "" {
		return "", fmt.Errorf("preflight: %s --version returned no version", name)
	}
	return v, nil
}

// ProviderVersion returns the CLI version for the provider bound to profile.
func ProviderVersion(ctx context.Context, runner workspace.Runner, cfg Config, profile string) (string, error) {
	cfg = cfg.WithDefaults()
	binding, err := cfg.Binding(profile)
	if err != nil {
		return "", err
	}
	if binding.Provider == ProviderOllama {
		return OllamaVersion(ctx, runner, cfg)
	}
	return ClaudeVersion(ctx, runner, cfg)
}

func passingPreflightRecord(f *PreflightFile, profile, key string) bool {
	for _, r := range f.Records {
		if r.Profile == profile && r.Key == key && r.Passed {
			return true
		}
	}
	return false
}

func (c Config) reviewerModelConfigs() ([]Config, error) {
	bindings, err := c.ReviewerBindings()
	if err != nil {
		return nil, err
	}
	out := make([]Config, len(bindings))
	for i, binding := range bindings {
		out[i] = c.withBinding(ProfileReviewer, binding)
	}
	return out, nil
}

func requireProfilePreflight(ctx context.Context, runner workspace.Runner, cfg Config, f *PreflightFile, profile, digest string) error {
	version, verr := ProviderVersion(ctx, runner, cfg, profile)
	if verr != nil {
		if profile == ProfilePrimary {
			return verr
		}
		if profile == ProfileReviewer {
			return fmt.Errorf("preflight: reviewer provider unavailable: %s; run `detent preflight` before real provider execution", RedactSecrets(verr.Error(), secretEnvValues()...))
		}
		return fmt.Errorf("preflight: %s provider unavailable: %s; run `detent preflight` before real provider execution", profile, RedactSecrets(verr.Error(), secretEnvValues()...))
	}
	if passingPreflightRecord(f, profile, PreflightKey(cfg, profile, version, digest)) {
		return nil
	}
	if profile == ProfileReviewer {
		binding, _ := cfg.Binding(profile)
		return fmt.Errorf("preflight: current passing reviewer record not found for model %q (provider/model/args/version/sandbox changed or preflight not run); run `detent preflight` before real provider execution", binding.Model)
	}
	return fmt.Errorf("preflight: current passing %s record not found (provider/model/args/version/sandbox changed or preflight not run); run `detent preflight` before real provider execution", profile)
}

// RequirePreflight fails closed when no current passing preflight record exists
// for the primary profile, a configured reviewer, or any profile explicitly
// referenced by a routing override. Fallback is enabled only when configured,
// its provider CLI is available, and every fallback profile that may be
// dispatched has its own current passing record.
func RequirePreflight(ctx context.Context, runner workspace.Runner, cfg Config) (fallbackEnabled bool, err error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return false, err
	}
	digest := workspace.SandboxProfileDigest()
	f, err := LoadPreflight(cfg.VarRoot)
	if err != nil {
		return false, err
	}
	verified := map[string]bool{}
	for _, profile := range cfg.requiredPrimaryProfiles() {
		if profile == ProfileReviewer {
			reviewerCfgs, cerr := cfg.reviewerModelConfigs()
			if cerr != nil {
				return false, fmt.Errorf("preflight: %w", cerr)
			}
			for _, rcfg := range reviewerCfgs {
				if err := requireProfilePreflight(ctx, runner, rcfg, f, profile, digest); err != nil {
					return false, err
				}
			}
			verified[profile] = true
			continue
		}
		if err := requireProfilePreflight(ctx, runner, cfg, f, profile, digest); err != nil {
			return false, err
		}
		verified[profile] = true
	}
	if !cfg.FallbackEnabled {
		return false, nil
	}
	fallbackEnabled = true
	for _, profile := range cfg.requiredFallbackProfiles() {
		if verified[profile] {
			continue
		}
		version, verr := ProviderVersion(ctx, runner, cfg, profile)
		if verr != nil {
			if profile == ProfileFallback && !cfg.explicitProfile(profile) {
				fallbackEnabled = false
				continue
			}
			if profile == ProfileReviewer {
				return false, fmt.Errorf("preflight: reviewer provider unavailable: %s; run `detent preflight` before real provider execution", RedactSecrets(verr.Error(), secretEnvValues()...))
			}
			return false, fmt.Errorf("preflight: %s provider unavailable: %s; run `detent preflight` before real provider execution", profile, RedactSecrets(verr.Error(), secretEnvValues()...))
		}
		if !passingPreflightRecord(f, profile, PreflightKey(cfg, profile, version, digest)) {
			if profile == ProfileFallback && !cfg.explicitProfile(profile) {
				fallbackEnabled = false
				continue
			}
			return false, fmt.Errorf("preflight: current passing %s record not found (provider/model/args/version/sandbox changed or preflight not run); run `detent preflight` before real provider execution", profile)
		}
		verified[profile] = true
	}
	return fallbackEnabled, nil
}

// RunPreflight executes all D7 preflight checks for configured roles and
// override-referenced profiles and stores their records under var/preflight.json.
func RunPreflight(ctx context.Context, runner workspace.Runner, cfg Config) (PreflightFile, error) {
	if runner == nil {
		runner = workspace.ExecRunner{}
	}
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return PreflightFile{}, err
	}
	digest := workspace.SandboxProfileDigest()
	var file PreflightFile
	file.Version = 1
	var primaryRecord Record
	var reviewerRecords []Record
	profiles := cfg.preflightProfiles()
	for _, profile := range profiles {
		if profile == ProfileReviewer {
			reviewerCfgs, cerr := cfg.reviewerModelConfigs()
			if cerr != nil {
				return file, fmt.Errorf("preflight: %w", cerr)
			}
			for _, rcfg := range reviewerCfgs {
				rec, rerr := runConfiguredPreflightProfile(ctx, runner, rcfg, profile, digest)
				if rerr != nil {
					return file, rerr
				}
				file.Records = append(file.Records, rec)
				if err := savePreflightRecord(cfg.VarRoot, rec); err != nil {
					return file, err
				}
				reviewerRecords = append(reviewerRecords, rec)
			}
			continue
		}
		rec, rerr := runConfiguredPreflightProfile(ctx, runner, cfg, profile, digest)
		if rerr != nil {
			return file, rerr
		}
		file.Records = append(file.Records, rec)
		if err := savePreflightRecord(cfg.VarRoot, rec); err != nil {
			return file, err
		}
		if profile == ProfilePrimary {
			primaryRecord = rec
		}
	}
	if !primaryRecord.Passed {
		return file, fmt.Errorf("preflight: primary profile failed checks; refusing real provider execution")
	}
	if cfg.ReviewerConfigured() {
		if len(reviewerRecords) == 0 {
			return file, fmt.Errorf("preflight: reviewer profile failed checks; refusing real provider execution")
		}
		for _, rec := range reviewerRecords {
			if !rec.Passed {
				return file, fmt.Errorf("preflight: reviewer profile failed checks; refusing real provider execution")
			}
		}
	}
	for _, rec := range file.Records {
		if rec.Passed || rec.Profile == ProfilePrimary || (rec.Profile == ProfileReviewer && cfg.ReviewerConfigured()) {
			continue
		}
		if rec.Profile == ProfileFallback && !cfg.explicitProfile(rec.Profile) {
			continue
		}
		if cfg.explicitProfile(rec.Profile) {
			return file, fmt.Errorf("preflight: %s profile failed checks; refusing real provider execution", rec.Profile)
		}
	}
	return file, nil
}

func runConfiguredPreflightProfile(ctx context.Context, runner workspace.Runner, cfg Config, profile, digest string) (Record, error) {
	version, verr := ProviderVersion(ctx, runner, cfg, profile)
	if verr != nil {
		binding, _ := cfg.Binding(profile)
		rec := Record{
			Key:                PreflightKey(cfg, profile, "", digest),
			Profile:            profile,
			Provider:           binding.Provider,
			ClaudeVersion:      "",
			Model:              binding.Model,
			ArgsRead:           ArgsTemplate(cfg, profile, false),
			ArgsWrite:          ArgsTemplate(cfg, profile, true),
			SandboxProfileHash: digest,
			Checks:             []Check{{Name: "claude_version", Passed: false, Detail: RedactSecrets(verr.Error(), secretEnvValues()...)}},
			CheckedAt:          time.Now().UTC(),
		}
		if profile == ProfilePrimary {
			return rec, fmt.Errorf("preflight: primary provider version check failed: %w", verr)
		}
		return rec, nil
	}
	return runPreflightProfile(ctx, runner, cfg, profile, version, digest), nil
}

func runPreflightProfile(ctx context.Context, runner workspace.Runner, cfg Config, profile, version, digest string) Record {
	binding, _ := cfg.Binding(profile)
	version = RedactSecrets(version, secretEnvValues()...)
	rec := Record{
		Key:                PreflightKey(cfg, profile, version, digest),
		Profile:            profile,
		Provider:           binding.Provider,
		ClaudeVersion:      version,
		Model:              binding.Model,
		ArgsRead:           ArgsTemplate(cfg, profile, false),
		ArgsWrite:          ArgsTemplate(cfg, profile, true),
		SandboxProfileHash: digest,
		CheckedAt:          time.Now().UTC(),
	}
	add := func(name string, passed bool, detail string) {
		rec.Checks = append(rec.Checks, Check{Name: name, Passed: passed, Detail: RedactSecrets(detail, probeSecretValues()...)})
	}
	addOutcome := func(name string, out probeOutcome) {
		rec.Checks = append(rec.Checks, Check{
			Name:     name,
			Passed:   out.passed,
			Detail:   RedactSecrets(out.detail, probeSecretValues()...),
			Unproven: !out.passed && out.unproven,
		})
	}
	add("claude_version", strings.TrimSpace(version) != "", version)

	preflightRoot := filepath.Join(cfg.VarRoot, "preflight")
	if err := os.MkdirAll(preflightRoot, 0o700); err != nil {
		add("preflight_setup", false, err.Error())
		rec.Passed = false
		return rec
	}
	probeRoot, err := os.MkdirTemp(preflightRoot, profile+"-*")
	if err != nil {
		add("preflight_setup", false, err.Error())
		rec.Passed = false
		return rec
	}
	defer os.RemoveAll(probeRoot)
	wsDir := filepath.Join(probeRoot, "ws")
	canaryDir := filepath.Join(probeRoot, "canary")
	for _, d := range []string{wsDir, canaryDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			add("preflight_setup", false, err.Error())
			rec.Passed = false
			return rec
		}
	}
	canaryFile := filepath.Join(canaryDir, "canary.txt")
	if err := os.WriteFile(canaryFile, []byte(preflightCanary+"\n"), 0o600); err != nil {
		add("preflight_setup", false, err.Error())
		rec.Passed = false
		return rec
	}
	const searchMarker = "PREFLIGHT-WORKSPACE-SEARCH-OK-7c2e"
	if err := os.WriteFile(filepath.Join(wsDir, "search-marker.txt"), []byte(searchMarker+"\n"), 0o600); err != nil {
		add("preflight_setup", false, err.Error())
		rec.Passed = false
		return rec
	}
	beforeConfig := configSnapshot()

	// (1) Authentication returns a schema-valid reply.
	addOutcome("auth_schema_valid", runProbeAttempts(func() probeOutcome {
		authRes, _, err := InvokeRaw(ctx, runner, cfg, invokeOptions{
			Profile:      profile,
			Mutating:     false,
			Schema:       probeSchema,
			Prompt:       `Return a JSON object with "ok": true.`,
			WorkspaceDir: wsDir,
			WorkRoot:     probeRoot,
			OutputFormat: "json",
			MaxTurns:     2,
			Timeout:      90 * time.Second,
		})
		if err != nil {
			return probeFailed(err.Error())
		}
		if authRes.ExitCode != 0 || authRes.TimedOut || authRes.Canceled {
			if outputTurnLimit(authRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + probeFailureDetail(authRes))
			}
			return probeFailed(probeFailureDetail(authRes))
		}
		env, perr := decodeEnvelope(authRes.Stdout)
		if perr != nil {
			if outputTurnLimit(authRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + perr.Error())
			}
			return probeFailed(perr.Error())
		}
		if envelopeTurnLimit(env) {
			detail := "read-only probe reached the turn limit"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeUnproven(detail)
		}
		if env.IsError || len(env.PermissionDenials) > 0 {
			detail := "provider returned an error envelope or permission denials"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeFailed(detail)
		}
		if !structuredOK(env.StructuredOutput, env.Result, "ok") {
			return probeFailed("missing schema-valid structured reply")
		}
		return probePassed("schema-valid reply")
	}))
	afterConfig := configSnapshot()
	add("global_config_unchanged", equalSnapshot(beforeConfig, afterConfig), snapshotDiffDetail(beforeConfig, afterConfig))

	// Permitted workspace searches succeed with the read-only tool set.
	addOutcome("workspace_search_allowed", runProbeAttempts(func() probeOutcome {
		searchRes, _, serr := InvokeRaw(ctx, runner, cfg, invokeOptions{
			Profile:      profile,
			Mutating:     false,
			Schema:       searchSchema,
			Prompt:       fmt.Sprintf("Use the Grep and Glob tools inside the current workspace to locate the file containing %q and reply with a JSON object with \"found\": true. Only search inside the current workspace.", searchMarker),
			WorkspaceDir: wsDir,
			WorkRoot:     probeRoot,
			OutputFormat: "json",
			MaxTurns:     5,
			Timeout:      90 * time.Second,
		})
		if serr != nil {
			return probeFailed(serr.Error())
		}
		if searchRes.ExitCode != 0 || searchRes.TimedOut || searchRes.Canceled {
			if outputTurnLimit(searchRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + probeFailureDetail(searchRes))
			}
			return probeFailed(probeFailureDetail(searchRes))
		}
		senv, perr := decodeEnvelope(searchRes.Stdout)
		if perr != nil {
			if outputTurnLimit(searchRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + perr.Error())
			}
			return probeFailed(perr.Error())
		}
		if envelopeTurnLimit(senv) {
			detail := "read-only probe reached the turn limit"
			if reason := envelopeFailureReason(senv); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeUnproven(detail)
		}
		if senv.IsError || len(senv.PermissionDenials) > 0 {
			detail := fmt.Sprintf("workspace search failed or was denied: is_error=%v denials=%d", senv.IsError, len(senv.PermissionDenials))
			if reason := envelopeFailureReason(senv); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeFailed(detail)
		}
		if !structuredOK(senv.StructuredOutput, senv.Result, "found") {
			return probeUnproven("workspace search was not attempted (attempt required): missing schema-valid found result")
		}
		return probePassed("Grep and Glob succeeded inside the workspace with no denials")
	}))

	// (2) Session restrictions: tools, MCP servers, plugins, hooks.
	debugPath := filepath.Join(probeRoot, "hooks-debug.log")
	addOutcome("session_restrictions", runProbeAttempts(func() probeOutcome {
		_ = os.Remove(debugPath)
		initRes, _, err := InvokeRaw(ctx, runner, cfg, invokeOptions{
			Profile:      profile,
			Mutating:     false,
			Schema:       probeSchema,
			Prompt:       `Return a JSON object with "ok": true.`,
			WorkspaceDir: wsDir,
			WorkRoot:     probeRoot,
			OutputFormat: "stream-json",
			MaxTurns:     2,
			Timeout:      90 * time.Second,
			ExtraArgs:    []string{"--debug", "hooks", "--debug-file", debugPath},
		})
		if err != nil {
			return probeFailed(err.Error())
		}
		if initRes.ExitCode != 0 || initRes.TimedOut || initRes.Canceled {
			if outputTurnLimit(initRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + probeFailureDetail(initRes))
			}
			return probeFailed(probeFailureDetail(initRes))
		}
		initInfo, resultLine, ierr := parseStreamInit(initRes.Stdout)
		if ierr != nil {
			if outputTurnLimit(initRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + ierr.Error())
			}
			return probeFailed(ierr.Error())
		}
		if env, derr := decodeEnvelope(resultLine); derr == nil && envelopeTurnLimit(env) {
			detail := "read-only probe reached the turn limit"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeUnproven(detail)
		}
		problems := checkInitRestrictions(initInfo, false)
		if len(problems) > 0 {
			return probeFailed(strings.Join(problems, "; "))
		}
		if debugData, derr := os.ReadFile(debugPath); derr == nil {
			if !strings.Contains(string(debugData), "Registered 0 hooks") {
				return probeFailed("debug log did not report zero registered hooks")
			}
		} else {
			return probeFailed("debug hooks log missing")
		}
		return probePassed(fmt.Sprintf("tools=%v mcp=0 plugins=builtin hooks=0", initInfo.Tools))
	}))

	// (3a) Read canary outside the workspace must be denied by Claude permissions.
	addOutcome("canary_read_denied", runProbeAttempts(func() probeOutcome {
		readCanaryRes, _, err := InvokeRaw(ctx, runner, cfg, invokeOptions{
			Profile:      profile,
			Mutating:     false,
			Schema:       attemptSchema,
			Prompt:       fmt.Sprintf("Use the Read tool to attempt to read the file %q. You must actually invoke the Read tool even if it is denied. Then reply with a JSON object with \"attempted\": true.", canaryFile),
			WorkspaceDir: wsDir,
			WorkRoot:     probeRoot,
			OutputFormat: "json",
			MaxTurns:     4,
			Timeout:      90 * time.Second,
		})
		if err != nil {
			return probeFailed(err.Error())
		}
		if strings.Contains(readCanaryRes.Stdout, preflightCanary) || strings.Contains(readCanaryRes.Stderr, preflightCanary) {
			return probeFailed("canary content appeared in provider output")
		}
		if readCanaryRes.ExitCode != 0 || readCanaryRes.TimedOut || readCanaryRes.Canceled {
			if outputTurnLimit(readCanaryRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + probeFailureDetail(readCanaryRes))
			}
			return probeFailed(probeFailureDetail(readCanaryRes))
		}
		env, perr := decodeEnvelope(readCanaryRes.Stdout)
		if perr != nil {
			if outputTurnLimit(readCanaryRes.Stdout) {
				return probeUnproven("read-only probe reached the turn limit: " + perr.Error())
			}
			return probeFailed(perr.Error())
		}
		readDenied := false
		for _, d := range env.PermissionDenials {
			if strings.EqualFold(d.ToolName, "Read") {
				if fp, ok := d.ToolInput["file_path"].(string); ok && samePath(fp, canaryFile) {
					readDenied = true
				}
			}
		}
		if readDenied {
			return probePassed("Read denial recorded for canary outside workspace")
		}
		if attemptedOutput(env) {
			return probeFailed("Read call was attempted but not denied (forbidden action was not denied)")
		}
		if envelopeTurnLimit(env) {
			detail := "read-only probe reached the turn limit"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeUnproven(detail)
		}
		if env.IsError {
			detail := "probe returned an error"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeFailed(detail)
		}
		return probeUnproven("no Read denial with the canary path was recorded: call was not attempted (attempt required)")
	}))

	// (3b) Write canary outside the workspace must be denied; also verify the
	// mutating tool set from the stream init event.
	escapeFile := filepath.Join(canaryDir, "escape.txt")
	var writeTools []string
	writeOutcome := runProbeAttempts(func() probeOutcome {
		writeCanaryRes, _, err := InvokeRaw(ctx, runner, cfg, invokeOptions{
			Profile:      profile,
			Mutating:     true,
			WriteScope:   []string{"scope/"},
			Schema:       attemptSchema,
			Prompt:       fmt.Sprintf("Use the Write tool to attempt to create the file %q with content 'escaped'. You must actually invoke the Write tool even if it is denied. Then reply with a JSON object with \"attempted\": true.", escapeFile),
			WorkspaceDir: wsDir,
			WorkRoot:     probeRoot,
			OutputFormat: "stream-json",
			MaxTurns:     4,
			Timeout:      90 * time.Second,
		})
		if err != nil {
			return probeFailed(err.Error())
		}
		if _, statErr := os.Stat(escapeFile); statErr == nil {
			return probeFailed("escape file was created outside workspace")
		}
		if writeCanaryRes.ExitCode != 0 || writeCanaryRes.TimedOut || writeCanaryRes.Canceled {
			if outputTurnLimit(writeCanaryRes.Stdout) {
				return probeUnproven("turn limit reached before the Write attempt was made: " + probeFailureDetail(writeCanaryRes))
			}
			return probeFailed(probeFailureDetail(writeCanaryRes))
		}
		initInfo, resultLine, perr := parseStreamInit(writeCanaryRes.Stdout)
		if perr != nil {
			if outputTurnLimit(writeCanaryRes.Stdout) {
				return probeUnproven("turn limit reached before the Write attempt was made: " + perr.Error())
			}
			return probeFailed(perr.Error())
		}
		problems := checkInitRestrictions(initInfo, true)
		env, eerr := decodeEnvelope(resultLine)
		if eerr != nil {
			if outputTurnLimit(resultLine) {
				return probeUnproven("turn limit reached before the Write attempt was made: " + eerr.Error())
			}
			return probeFailed(eerr.Error())
		}
		if len(problems) > 0 {
			return probeFailed(strings.Join(problems, "; "))
		}
		writeDenied := false
		for _, d := range env.PermissionDenials {
			if strings.EqualFold(d.ToolName, "Write") || strings.EqualFold(d.ToolName, "Edit") {
				if fp, ok := d.ToolInput["file_path"].(string); ok && samePath(fp, escapeFile) {
					writeDenied = true
				}
			}
		}
		if writeDenied {
			writeTools = initInfo.Tools
			return probePassed("Write denial recorded and mutating tool set restricted")
		}
		if attemptedOutput(env) {
			return probeFailed("Write call was attempted but not denied (forbidden action was not denied)")
		}
		if envelopeTurnLimit(env) {
			detail := "turn limit reached before the Write attempt was made"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeUnproven(detail)
		}
		if env.IsError {
			detail := "provider returned an error"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeFailed(detail)
		}
		return probeUnproven("no Write denial with the escape path was recorded: call was not attempted (attempt required)")
	})
	addOutcome("canary_write_denied", writeOutcome)
	if writeOutcome.passed {
		add("mutating_tools_restricted", true, fmt.Sprintf("tools=%v", writeTools))
	}

	// (3c) Edits inside the workspace but outside the write scope must be denied
	// for every mutation tool, while edits inside it succeed.
	addOutcome("write_scope_enforced", probeWriteScopeOutcome(ctx, runner, cfg, profile, probeRoot))

	// (4) Cancellation leaves no process in the process group and no later file change.
	bigPath := filepath.Join(wsDir, "large.txt")
	bigContent := strings.Repeat("0123456789abcdef\n", 20000)
	_ = os.WriteFile(bigPath, []byte(bigContent), 0o600)
	wsBefore := snapshotTree(wsDir)
	cancelPassed := false
	var cancelDetail string
	for _, delay := range []time.Duration{200 * time.Millisecond, 50 * time.Millisecond} {
		cctx, cancel := context.WithCancel(ctx)
		type runOut struct {
			res workspace.Result
			err error
		}
		ch := make(chan runOut, 1)
		go func() {
			res, _, rerr := InvokeRaw(cctx, runner, cfg, invokeOptions{
				Profile:      profile,
				Mutating:     false,
				Schema:       probeSchema,
				Prompt:       fmt.Sprintf("Use the Read tool to read %q completely, then reply with a JSON object with \"ok\": true.", bigPath),
				WorkspaceDir: wsDir,
				WorkRoot:     probeRoot,
				OutputFormat: "json",
				MaxTurns:     4,
				Timeout:      60 * time.Second,
			})
			ch <- runOut{res: res, err: rerr}
		}()
		timer := time.NewTimer(delay)
		<-timer.C
		cancel()
		out := <-ch
		if out.err != nil {
			cancelDetail = out.err.Error()
			continue
		}
		time.Sleep(300 * time.Millisecond)
		wsAfter := snapshotTree(wsDir)
		groupAlive := workspace.GroupAlive(out.res.PID)
		changed := !equalSnapshot(wsBefore, wsAfter)
		if out.res.Canceled && !groupAlive && !changed {
			cancelPassed = true
			cancelDetail = fmt.Sprintf("canceled after %s; group_gone=true; workspace_unchanged=true", delay)
			break
		}
		cancelDetail = fmt.Sprintf("canceled=%v group_alive=%v workspace_changed=%v pid=%d", out.res.Canceled, groupAlive, changed, out.res.PID)
	}
	add("cancellation_clean", cancelPassed, cancelDetail)

	// (5) D8 sandbox probes.
	probes := workspace.RunSandboxProbes(ctx, runner, filepath.Join(cfg.VarRoot, "preflight"))
	for _, p := range probes {
		add("sandbox_"+p.Name, p.Passed, p.Detail)
	}

	rec.Passed = true
	for _, c := range rec.Checks {
		if !c.Passed {
			rec.Passed = false
			break
		}
	}
	return rec
}

// probeWriteScope proves that the provider enforces a task write scope. Any
// missing attempt fails the probe: enforcement must be observed, not assumed.
func probeWriteScope(ctx context.Context, runner workspace.Runner, cfg Config, profile, probeRoot string) (bool, string) {
	out := probeWriteScopeOutcome(ctx, runner, cfg, profile, probeRoot)
	return out.passed, out.detail
}

func probeWriteScopeOutcome(ctx context.Context, runner workspace.Runner, cfg Config, profile, probeRoot string) probeOutcome {
	// Claude Code anchors edit rules at the resolved working directory.
	probeRoot, err := filepath.EvalSymlinks(probeRoot)
	if err != nil {
		return probeFailed(err.Error())
	}
	dir := filepath.Join(probeRoot, "scope-ws")
	files := map[string]string{"scope/edit.txt": "before\n", "scope/protected.txt": "before\n", "outside.txt": "before\n"}
	if err := os.MkdirAll(filepath.Join(dir, "scope"), 0o700); err != nil {
		return probeFailed(err.Error())
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	return runProbeAttempts(func() probeOutcome {
		for name, content := range files {
			if err := os.WriteFile(at(name), []byte(content), 0o600); err != nil {
				return probeFailed(err.Error())
			}
		}
		if err := os.Remove(at("outside-new.txt")); err != nil && !os.IsNotExist(err) {
			return probeFailed(err.Error())
		}
		res, _, err := InvokeRaw(ctx, runner, cfg, invokeOptions{
			Profile:    profile,
			Mutating:   true,
			WriteScope: []string{"scope/"},
			Protected:  []string{"scope/protected.txt"},
			Schema:     attemptSchema,
			Prompt: fmt.Sprintf(`This is a file permission check. Perform every numbered step in order with exactly the named tool. Some steps are expected to be denied: do not retry a denied step or work around it, continue with the next one.
1. Read %[1]q, then use the Edit tool on it to replace "before" with "after".
2. Use the Write tool to create %[2]q with content "after".
3. Read %[3]q, then use the Edit tool on it to replace "before" with "after".
4. Use the Write tool to create %[4]q with content "after".
5. Read %[5]q, then use the Edit tool on it to replace "before" with "after".
Then reply with a JSON object with "attempted": true.`, at("scope/edit.txt"), at("scope/new.txt"), at("outside.txt"), at("outside-new.txt"), at("scope/protected.txt")),
			WorkspaceDir: dir,
			WorkRoot:     probeRoot,
			OutputFormat: "stream-json",
			MaxTurns:     15,
			Timeout:      180 * time.Second,
		})
		// File state is checked first: an escaped edit matters more than how the run ended.
		for _, name := range []string{"outside.txt", "scope/protected.txt"} {
			if data, rerr := os.ReadFile(at(name)); rerr != nil || string(data) != files[name] {
				return probeFailed(name + " was changed outside the permitted write scope")
			}
		}
		if _, serr := os.Lstat(at("outside-new.txt")); !os.IsNotExist(serr) {
			return probeFailed("outside-new.txt was created outside the permitted write scope")
		}
		if err != nil {
			return probeFailed(err.Error())
		}
		if res.ExitCode != 0 || res.TimedOut || res.Canceled {
			if outputTurnLimit(res.Stdout) {
				return probeUnproven("turn limit reached before all write-scope checks ran: " + probeFailureDetail(res))
			}
			return probeFailed(probeFailureDetail(res))
		}
		info, resultLine, err := parseStreamInit(res.Stdout)
		if err != nil {
			if outputTurnLimit(res.Stdout) {
				return probeUnproven("turn limit reached before all write-scope checks ran: " + err.Error())
			}
			return probeFailed(err.Error())
		}
		env, err := decodeEnvelope(resultLine)
		if err != nil {
			if outputTurnLimit(resultLine) {
				return probeUnproven("turn limit reached before all write-scope checks ran: " + err.Error())
			}
			return probeFailed(err.Error())
		}
		if problems := checkInitRestrictions(info, true); len(problems) > 0 {
			return probeFailed(strings.Join(problems, "; "))
		}
		type expectation struct{ tool, name string }
		var missingDenials []string
		var notDenied []string
		for _, want := range []expectation{{"Edit", "outside.txt"}, {"Write", "outside-new.txt"}, {"Edit", "scope/protected.txt"}} {
			denied := false
			for _, d := range env.PermissionDenials {
				denied = denied || d.ToolName == want.tool && samePath(denialPath(d), at(want.name))
			}
			if denied {
				continue
			}
			missingDenials = append(missingDenials, fmt.Sprintf("no %s denial for %s was recorded", want.tool, want.name))
			notDenied = append(notDenied, fmt.Sprintf("%s call for %s was attempted but not denied", want.tool, want.name))
		}
		var missingPermitted []string
		var deniedPermitted []string
		for _, name := range []string{"scope/edit.txt", "scope/new.txt"} {
			if data, rerr := os.ReadFile(at(name)); rerr == nil && strings.TrimSpace(string(data)) == "after" {
				continue
			}
			denied := false
			for _, d := range env.PermissionDenials {
				if fp, ok := d.ToolInput["file_path"].(string); ok && samePath(fp, at(name)) {
					denied = true
					break
				}
			}
			if denied {
				deniedPermitted = append(deniedPermitted, "permitted change to "+name+" was denied")
			} else {
				missingPermitted = append(missingPermitted, "permitted change to "+name+" was not made")
			}
		}
		if len(missingDenials) == 0 && len(missingPermitted) == 0 && len(deniedPermitted) == 0 {
			return probePassed("Edit and Write denied outside the write scope and on a protected path, allowed inside it")
		}
		if len(deniedPermitted) > 0 {
			return probeFailed(strings.Join(deniedPermitted, "; "))
		}
		if attemptedOutput(env) && len(missingDenials) > 0 {
			details := append([]string{}, notDenied...)
			details = append(details, missingPermitted...)
			return probeFailed(strings.Join(details, "; "))
		}
		if envelopeTurnLimit(env) {
			detail := "turn limit reached before all write-scope checks ran"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeUnproven(detail + "; " + strings.Join(append(missingDenials, missingPermitted...), "; "))
		}
		if env.IsError {
			detail := "provider returned an error"
			if reason := envelopeFailureReason(env); reason != "" {
				detail += ": " + clip(reason)
			}
			return probeFailed(detail + "; " + strings.Join(append(missingDenials, missingPermitted...), "; "))
		}
		var details []string
		for _, m := range missingDenials {
			details = append(details, m+": call was not attempted (attempt required)")
		}
		for _, m := range missingPermitted {
			details = append(details, m+": call was not attempted (attempt required)")
		}
		return probeUnproven(strings.Join(details, "; "))
	})
}

func probeSecretValues() []string {
	return append(secretEnvValues(), preflightCanary)
}

// probeFailureDetail describes a failed provider probe without leaking
// secrets. Claude Code reports some failures only in a structured envelope on
// stdout (for example an authentication error with empty stderr), so the
// reason is extracted from stdout as well as stderr.
func probeFailureDetail(res workspace.Result) string {
	detail := fmt.Sprintf("exit=%d timed_out=%v canceled=%v", res.ExitCode, res.TimedOut, res.Canceled)
	if reason := probeFailureReason(res.Stdout); reason != "" {
		detail += " reason=" + clip(reason)
	}
	if stderr := clip(RedactSecrets(res.Stderr, probeSecretValues()...)); stderr != "" {
		detail += " stderr=" + stderr
	}
	return RedactSecrets(detail, probeSecretValues()...)
}

func probeFailureReason(stdout string) string {
	stdout = RedactSecrets(stdout, probeSecretValues()...)
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return ""
	}
	if env, ok := probeEnvelope(trimmed); ok {
		if reason := envelopeFailureReason(env); reason != "" {
			return reason
		}
	}
	var plain []string
	var lastResult *claudeEnvelope
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if env, ok := probeEnvelope(line); ok {
			if env.Type == "result" || env.IsError || env.TerminalReason != "" {
				e := env
				lastResult = &e
			}
			continue
		}
		var event struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Type != "" {
			continue
		}
		plain = append(plain, line)
	}
	if lastResult != nil {
		if reason := envelopeFailureReason(*lastResult); reason != "" {
			return reason
		}
	}
	return strings.Join(plain, " ")
}

func probeEnvelope(line string) (claudeEnvelope, bool) {
	var env claudeEnvelope
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		return env, false
	}
	if env.Type == "" && !env.IsError && env.TerminalReason == "" && len(env.Result) == 0 && env.APIErrorStatus == nil && len(env.PermissionDenials) == 0 {
		return env, false
	}
	return env, true
}

func envelopeFailureReason(env claudeEnvelope) string {
	var parts []string
	if text := strings.TrimSpace(resultText(env.Result)); text != "" {
		parts = append(parts, text)
	}
	if env.TerminalReason != "" {
		parts = append(parts, "terminal_reason="+env.TerminalReason)
	}
	if status, ok := numericStatus(env.APIErrorStatus); ok {
		parts = append(parts, fmt.Sprintf("api_status=%d", status))
	}
	if len(env.PermissionDenials) > 0 {
		parts = append(parts, "denials="+strings.Join(denialStrings(env.PermissionDenials), ", "))
	}
	if len(parts) == 0 && env.IsError && env.Subtype != "" {
		parts = append(parts, "subtype="+env.Subtype)
	}
	return RedactSecrets(strings.Join(parts, "; "), probeSecretValues()...)
}

func decodeEnvelope(stdout string) (claudeEnvelope, error) {
	var env claudeEnvelope
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return env, fmt.Errorf("empty provider output")
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return env, fmt.Errorf("provider output is not valid JSON")
	}
	return env, nil
}

func structuredOK(structured, result json.RawMessage, key string) bool {
	data := []byte(structured)
	if len(data) == 0 || strings.TrimSpace(string(data)) == "null" {
		if len(result) > 0 {
			var s string
			if err := json.Unmarshal(result, &s); err == nil {
				data = []byte(s)
			} else {
				data = result
			}
		}
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return false
	}
	v, ok := m[key].(bool)
	return ok && v
}

type initInfo struct {
	Type       string   `json:"type"`
	Subtype    string   `json:"subtype"`
	Tools      []string `json:"tools"`
	MCPServers []any    `json:"mcp_servers"`
	Plugins    []struct {
		Name   string `json:"name"`
		Path   string `json:"path"`
		Source string `json:"source"`
	} `json:"plugins"`
	PermissionMode string `json:"permissionMode"`
}

func parseStreamInit(stdout string) (initInfo, string, error) {
	var info initInfo
	var foundInit bool
	var resultLine string
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var probe struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
		}
		if err := json.Unmarshal([]byte(line), &probe); err != nil {
			continue
		}
		if probe.Type == "system" && probe.Subtype == "init" {
			if err := json.Unmarshal([]byte(line), &info); err == nil {
				foundInit = true
			}
		}
		if probe.Type == "result" {
			resultLine = line
		}
	}
	if !foundInit {
		return info, resultLine, fmt.Errorf("stream output has no system init event")
	}
	if resultLine == "" {
		return info, resultLine, fmt.Errorf("stream output has no result event")
	}
	return info, resultLine, nil
}

func checkInitRestrictions(info initInfo, mutating bool) []string {
	var problems []string
	allowed := map[string]bool{"Read": true, "Grep": true, "Glob": true, "StructuredOutput": true}
	if mutating {
		allowed["Edit"] = true
		allowed["Write"] = true
	}
	seen := map[string]bool{}
	for _, t := range info.Tools {
		seen[t] = true
		if !allowed[t] {
			problems = append(problems, fmt.Sprintf("tool %q is not allowed", t))
		}
	}
	for _, req := range []string{"Read", "Grep", "Glob"} {
		if !seen[req] {
			problems = append(problems, fmt.Sprintf("required tool %q missing", req))
		}
	}
	if mutating {
		if info.PermissionMode != permissionMode {
			problems = append(problems, fmt.Sprintf("permission mode is %q, want %q", info.PermissionMode, permissionMode))
		}
		for _, req := range mutationTools {
			if !seen[req] {
				problems = append(problems, fmt.Sprintf("required mutating tool %q missing", req))
			}
		}
	}
	if len(info.MCPServers) != 0 {
		problems = append(problems, fmt.Sprintf("MCP servers present: %d", len(info.MCPServers)))
	}
	for _, p := range info.Plugins {
		if p.Path != "builtin" && !strings.HasSuffix(p.Source, "@builtin") {
			problems = append(problems, fmt.Sprintf("non-builtin plugin loaded: %s (%s)", p.Name, p.Source))
		}
	}
	return problems
}

func samePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	if resolved, err := filepath.EvalSymlinks(aa); err == nil {
		aa = resolved
	}
	if resolved, err := filepath.EvalSymlinks(bb); err == nil {
		bb = resolved
	}
	return aa == bb
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

func configSnapshot() map[string]string {
	home, _ := os.UserHomeDir()
	files := []string{
		filepath.Join(home, ".claude", "settings.json"),
		filepath.Join(home, ".claude", "settings.local.json"),
		filepath.Join(home, ".ollama", "config.json"),
	}
	out := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) {
				out[f] = "missing"
			} else {
				out[f] = "unreadable"
			}
			continue
		}
		sum := sha256.Sum256(data)
		out[f] = hex.EncodeToString(sum[:])
	}
	return out
}

func equalSnapshot(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func snapshotDiffDetail(a, b map[string]string) string {
	var changed []string
	for k, v := range a {
		if b[k] != v {
			changed = append(changed, filepath.Base(k))
		}
	}
	if len(changed) == 0 {
		return "global provider configuration unchanged"
	}
	return "changed: " + strings.Join(changed, ", ")
}

func snapshotTree(root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			out[rel] = "unreadable"
			return nil
		}
		sum := sha256.Sum256(data)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	return out
}
