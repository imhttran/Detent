package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
)

// RouteOverride selects the profile used for primary and/or fallback attempts
// of matching tasks. Empty fields keep the lower-precedence routing.
type RouteOverride struct {
	Primary  string `json:"primary,omitempty"`
	Fallback string `json:"fallback,omitempty"`
}

// TaskRoute is the resolved profile selection for one task. An empty Fallback
// means fallback is not eligible for the task.
type TaskRoute struct {
	Primary  string
	Fallback string
}

var profileNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidateProfileName accepts operator-defined custom provider profile names.
// Built-in profile names and adapter labels are reserved.
func ValidateProfileName(name string) error {
	switch name {
	case ProfilePrimary, ProfileFallback, ProfileReviewer, ProviderMock, "controlled_fault":
		return fmt.Errorf("profile name %q is reserved", name)
	}
	if !profileNameRE.MatchString(name) {
		return fmt.Errorf("invalid profile name %q (use lowercase letters, digits, and hyphens; start with a letter; at most 32 characters)", name)
	}
	return nil
}

func (c Config) validateProfilesAndOverrides() error {
	for name, binding := range c.Profiles {
		if err := ValidateProfileName(name); err != nil {
			return fmt.Errorf("profile: %w", err)
		}
		if err := ValidateProviderName(binding.Provider); err != nil {
			return fmt.Errorf("profile %q %w", name, err)
		}
		if err := validateModel("profile "+name, binding.Model); err != nil {
			return err
		}
	}
	for skillName, ov := range c.SkillOverrides {
		if !skill.ValidName(skillName) {
			return fmt.Errorf("provider: unknown skill %q in skill override", skillName)
		}
		if err := c.validateRouteOverride("provider: skill override "+skillName, ov, skillName == "review"); err != nil {
			return err
		}
	}
	for taskKey, ov := range c.TaskOverrides {
		if err := state.ValidateTaskKey(taskKey); err != nil {
			return fmt.Errorf("provider: task override: %w", err)
		}
		if err := c.validateRouteOverride("provider: task override "+taskKey, ov, false); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) validateRouteOverride(label string, ov RouteOverride, review bool) error {
	if ov.Primary == "" && ov.Fallback == "" {
		return fmt.Errorf("%s must set primary, fallback, or both", label)
	}
	if ov.Primary != "" {
		if err := c.validateProfileReference(label+" primary", ov.Primary); err != nil {
			return err
		}
	}
	if ov.Fallback != "" {
		if review {
			return fmt.Errorf("%s must not set fallback: review tasks never fall back", label)
		}
		if err := c.validateProfileReference(label+" fallback", ov.Fallback); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) validateProfileReference(label, name string) error {
	switch name {
	case ProfilePrimary, ProfileFallback:
		return nil
	case ProfileReviewer:
		if !c.ReviewerConfigured() {
			return fmt.Errorf("%s references reviewer profile but reviewer provider/model are not configured", label)
		}
		return nil
	}
	if err := ValidateProfileName(name); err != nil {
		return fmt.Errorf("%s references unknown or invalid profile %q", label, name)
	}
	if _, ok := c.Profiles[name]; !ok {
		return fmt.Errorf("%s references unknown profile %q", label, name)
	}
	return nil
}

// Route resolves the primary and fallback profile names for a task. Precedence
// is task override, then skill override, then role defaults (lifecycle review
// tasks default to the configured reviewer profile when set). Review tasks are
// never fallback-eligible.
func (c Config) Route(skillName, taskKey string) (TaskRoute, error) {
	c = c.WithDefaults()
	if err := c.validateProfilesAndOverrides(); err != nil {
		return TaskRoute{}, err
	}
	if !skill.ValidName(skillName) {
		return TaskRoute{}, fmt.Errorf("provider: unknown skill %q", skillName)
	}
	if err := state.ValidateTaskKey(taskKey); err != nil {
		return TaskRoute{}, fmt.Errorf("provider: %w", err)
	}
	route := TaskRoute{Primary: ProfilePrimary}
	if skillName == "review" {
		if c.ReviewerConfigured() {
			route.Primary = ProfileReviewer
		}
	} else {
		route.Fallback = ProfileFallback
	}
	if ov, ok := c.SkillOverrides[skillName]; ok {
		if err := applyRouteOverride(&route, ov, skillName == "review"); err != nil {
			return TaskRoute{}, err
		}
	}
	if ov, ok := c.TaskOverrides[taskKey]; ok {
		if err := applyRouteOverride(&route, ov, skillName == "review"); err != nil {
			return TaskRoute{}, err
		}
	}
	if _, err := c.Binding(route.Primary); err != nil {
		return TaskRoute{}, err
	}
	if route.Fallback != "" {
		if _, err := c.Binding(route.Fallback); err != nil {
			return TaskRoute{}, err
		}
	}
	return route, nil
}

func applyRouteOverride(route *TaskRoute, ov RouteOverride, review bool) error {
	if ov.Primary != "" {
		route.Primary = ov.Primary
	}
	if ov.Fallback != "" {
		if review {
			return fmt.Errorf("provider: review tasks never fall back")
		}
		route.Fallback = ov.Fallback
	}
	return nil
}

func sortedRouteKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func appendUniqueProfile(out []string, seen map[string]bool, name string) []string {
	if name == "" || seen[name] {
		return out
	}
	seen[name] = true
	return append(out, name)
}

// requiredPrimaryProfiles returns the ordered profiles that require current
// passing preflight records for primary dispatch.
func (c Config) requiredPrimaryProfiles() []string {
	seen := map[string]bool{}
	var out []string
	out = appendUniqueProfile(out, seen, ProfilePrimary)
	if c.ReviewerConfigured() {
		out = appendUniqueProfile(out, seen, ProfileReviewer)
	}
	for _, name := range sortedRouteKeys(c.SkillOverrides) {
		out = appendUniqueProfile(out, seen, c.SkillOverrides[name].Primary)
	}
	for _, name := range sortedRouteKeys(c.TaskOverrides) {
		out = appendUniqueProfile(out, seen, c.TaskOverrides[name].Primary)
	}
	return out
}

// requiredFallbackProfiles returns the ordered profiles that may dispatch
// fallback attempts.
func (c Config) requiredFallbackProfiles() []string {
	seen := map[string]bool{}
	var out []string
	out = appendUniqueProfile(out, seen, ProfileFallback)
	for _, name := range sortedRouteKeys(c.SkillOverrides) {
		out = appendUniqueProfile(out, seen, c.SkillOverrides[name].Fallback)
	}
	for _, name := range sortedRouteKeys(c.TaskOverrides) {
		out = appendUniqueProfile(out, seen, c.TaskOverrides[name].Fallback)
	}
	return out
}

// preflightProfiles returns every profile that preflight should probe for the
// current configuration, preserving the existing primary/fallback/reviewer order.
func (c Config) preflightProfiles() []string {
	seen := map[string]bool{}
	var out []string
	out = appendUniqueProfile(out, seen, ProfilePrimary)
	if c.FallbackEnabled {
		out = appendUniqueProfile(out, seen, ProfileFallback)
	}
	if c.ReviewerConfigured() {
		out = appendUniqueProfile(out, seen, ProfileReviewer)
	}
	for _, name := range sortedRouteKeys(c.SkillOverrides) {
		ov := c.SkillOverrides[name]
		out = appendUniqueProfile(out, seen, ov.Primary)
		if c.FallbackEnabled {
			out = appendUniqueProfile(out, seen, ov.Fallback)
		}
	}
	for _, name := range sortedRouteKeys(c.TaskOverrides) {
		ov := c.TaskOverrides[name]
		out = appendUniqueProfile(out, seen, ov.Primary)
		if c.FallbackEnabled {
			out = appendUniqueProfile(out, seen, ov.Fallback)
		}
	}
	return out
}

// explicitProfile reports whether an override explicitly names a profile.
func (c Config) explicitProfile(name string) bool {
	for _, ov := range c.SkillOverrides {
		if ov.Primary == name || ov.Fallback == name {
			return true
		}
	}
	for _, ov := range c.TaskOverrides {
		if ov.Primary == name || ov.Fallback == name {
			return true
		}
	}
	return false
}

func parseProfilesSetting(raw string) (map[string]RoleBinding, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var profiles map[string]RoleBinding
	if err := decodeStrictJSON(raw, &profiles); err != nil {
		return nil, err
	}
	if profiles == nil {
		return nil, fmt.Errorf("expected a JSON object of profile definitions")
	}
	return profiles, nil
}

func parseOverridesSetting(raw string) (map[string]RouteOverride, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var overrides map[string]RouteOverride
	if err := decodeStrictJSON(raw, &overrides); err != nil {
		return nil, err
	}
	if overrides == nil {
		return nil, fmt.Errorf("expected a JSON object of routing overrides")
	}
	return overrides, nil
}

func decodeStrictJSON(raw string, dst any) error {
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("trailing data after JSON object")
		}
		return fmt.Errorf("trailing data after JSON object: %w", err)
	}
	return nil
}
