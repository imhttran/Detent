// Package config loads the per-target-repository configuration for Detent.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/imhttran/Detent/internal/workspace"
)

// FileName is the target-repository configuration file read by Detent.
const FileName = "detent.json"

// Verification holds the argv commands run by Detent's deterministic
// verification gates. Commands are executed directly without a shell.
type Verification struct {
	Warm                   []string `json:"warm,omitempty"`
	Baseline               []string `json:"baseline,omitempty"`
	Format                 []string `json:"format,omitempty"`
	Verify                 []string `json:"verify"`
	VerifyAll              []string `json:"verify_all"`
	InfrastructurePatterns []string `json:"infrastructure_patterns,omitempty"`
}

// PlanningConstraint couples write scopes: a mutating task whose write scope
// touches any WhenWriting path must also cover every Requires path in the same
// write scope. Paths use write-scope syntax (a trailing "/" is a directory).
type PlanningConstraint struct {
	Name        string   `json:"name,omitempty"`
	WhenWriting []string `json:"when_writing"`
	Requires    []string `json:"requires"`
}

// Target describes the repository Detent orchestrates.
type Target struct {
	Verification          Verification         `json:"verification"`
	Reports               []string             `json:"reports,omitempty"`
	AuthorizedWriteScopes []string             `json:"authorized_write_scopes"`
	ProtectedPaths        []string             `json:"protected_paths,omitempty"`
	BrownfieldPaths       []string             `json:"brownfield_paths,omitempty"`
	PlanningConstraints   []PlanningConstraint `json:"planning_constraints,omitempty"`
}

// Path returns the configuration path for a target repository root.
func Path(root string) string {
	return filepath.Join(root, FileName)
}

// Load reads and validates detent.json from the target repository root.
func Load(root string) (Target, error) {
	p := Path(root)
	data, err := os.ReadFile(p)
	if err != nil {
		return Target{}, fmt.Errorf("config: read %s: %w (create it to configure verification commands and authorized write scopes)", p, err)
	}
	t, err := Parse(data)
	if err != nil {
		return Target{}, fmt.Errorf("config: %s: %w", p, err)
	}
	return t, nil
}

// Parse validates a strict JSON configuration object.
func Parse(data []byte) (Target, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var t Target
	if err := dec.Decode(&t); err != nil {
		return Target{}, fmt.Errorf("decode: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return Target{}, fmt.Errorf("trailing data after JSON object")
		}
		return Target{}, fmt.Errorf("trailing data after JSON object: %w", err)
	}
	if err := validate(t); err != nil {
		return Target{}, err
	}
	return t, nil
}

// Validate checks the configured verification command argv arrays and
// infrastructure output patterns.
func (v Verification) Validate() error {
	if err := validateCommand("verification.verify", v.Verify); err != nil {
		return err
	}
	if err := validateCommand("verification.verify_all", v.VerifyAll); err != nil {
		return err
	}
	for _, c := range []struct {
		name string
		argv []string
	}{
		{"verification.warm", v.Warm},
		{"verification.baseline", v.Baseline},
		{"verification.format", v.Format},
	} {
		if len(c.argv) > 0 {
			if err := validateCommand(c.name, c.argv); err != nil {
				return err
			}
		}
	}
	for _, p := range v.InfrastructurePatterns {
		if strings.TrimSpace(p) == "" || strings.ContainsRune(p, 0) {
			return fmt.Errorf("verification.infrastructure_patterns contains an invalid empty pattern")
		}
	}
	return nil
}

func validate(t Target) error {
	if err := t.Verification.Validate(); err != nil {
		return err
	}
	for _, r := range t.Reports {
		if err := validateRelative("reports", r); err != nil {
			return err
		}
	}
	if len(t.AuthorizedWriteScopes) == 0 {
		return fmt.Errorf("authorized_write_scopes must declare at least one repository-relative scope")
	}
	for _, s := range t.AuthorizedWriteScopes {
		if err := validateRelative("authorized_write_scopes", s); err != nil {
			return err
		}
	}
	if err := validatePlanningConstraints(t); err != nil {
		return err
	}
	for _, s := range t.ProtectedPaths {
		if err := validateRelative("protected_paths", s); err != nil {
			return err
		}
	}
	for _, s := range t.BrownfieldPaths {
		if err := validateRelative("brownfield_paths", s); err != nil {
			return err
		}
	}
	return nil
}

func validatePlanningConstraints(t Target) error {
	if len(t.PlanningConstraints) == 0 {
		return nil
	}
	policy := workspace.NewPolicy(t.ProtectedPaths, t.AuthorizedWriteScopes)
	for i, c := range t.PlanningConstraints {
		prefix := fmt.Sprintf("planning_constraints[%d]", i)
		if len(c.WhenWriting) == 0 {
			return fmt.Errorf("%s.when_writing must declare at least one path", prefix)
		}
		if len(c.Requires) == 0 {
			return fmt.Errorf("%s.requires must declare at least one path", prefix)
		}
		for _, entry := range c.WhenWriting {
			if err := validateRelative(prefix+".when_writing", entry); err != nil {
				return err
			}
			if err := policy.ValidateScopeEntry(entry); err != nil {
				return fmt.Errorf("%s.when_writing: %w", prefix, err)
			}
		}
		for _, entry := range c.Requires {
			if err := validateRelative(prefix+".requires", entry); err != nil {
				return err
			}
			if err := policy.ValidateScopeEntry(entry); err != nil {
				return fmt.Errorf("%s.requires: %w", prefix, err)
			}
			if !workspace.ScopeAuthorized(entry, t.AuthorizedWriteScopes) {
				return fmt.Errorf("%s.requires %q is outside authorized_write_scopes", prefix, entry)
			}
		}
	}
	return nil
}

func validateCommand(name string, argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("%s must be a non-empty argv array", name)
	}
	for i, arg := range argv {
		if arg == "" {
			return fmt.Errorf("%s argument %d must not be empty", name, i)
		}
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("%s argument %d contains a NUL byte", name, i)
		}
	}
	if strings.TrimSpace(argv[0]) == "" {
		return fmt.Errorf("%s executable must not be blank", name)
	}
	return nil
}

func validateRelative(field, entry string) error {
	if entry == "" {
		return fmt.Errorf("%s entry must not be empty", field)
	}
	if strings.Contains(entry, "\\") || strings.ContainsRune(entry, 0) {
		return fmt.Errorf("%s entry %q must use repository-relative forward slashes", field, entry)
	}
	if strings.HasPrefix(entry, "/") || path.IsAbs(entry) {
		return fmt.Errorf("%s entry %q must be relative", field, entry)
	}
	clean := path.Clean(entry)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("%s entry %q escapes the repository", field, entry)
	}
	if entry != clean && entry != clean+"/" {
		return fmt.Errorf("%s entry %q is not a clean repository-relative path", field, entry)
	}
	return nil
}

// WarmCommand returns the configured warm-up command, defaulting to the full
// verification command.
func (v Verification) WarmCommand() []string {
	if len(v.Warm) > 0 {
		return append([]string{}, v.Warm...)
	}
	return append([]string{}, v.VerifyAll...)
}

// BaselineCommand returns the configured baseline command, defaulting to the
// per-task verification command.
func (v Verification) BaselineCommand() []string {
	if len(v.Baseline) > 0 {
		return append([]string{}, v.Baseline...)
	}
	return append([]string{}, v.Verify...)
}
