package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/imhttran/Detent/internal/config"
	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

var seedKeys = map[string]bool{
	"requirements": true,
	"impact":       true,
	"architecture": true,
	"planning":     true,
}

func SeedTaskSpecs(brownfield bool) []state.TaskSpec {
	req := state.TaskSpec{
		Key:         "requirements",
		Title:       "Requirements interpretation",
		Skill:       "requirements",
		Objective:   "Interpret the original request, normalize it into requirements, assumptions, and observable acceptance criteria, and raise blocking open_questions for genuine ambiguities that cannot be resolved from the request, repository, or project documents.",
		DependsOn:   []string{},
		Mutating:    false,
		WriteScope:  []string{},
		MaxAttempts: 2,
		HighImpact:  false,
	}
	arch := state.TaskSpec{
		Key:         "architecture",
		Title:       "Architecture and design",
		Skill:       "architecture",
		Objective:   "Design the simplest maintainable solution that covers the acceptance criteria, with components, interfaces, data/persistence, failure behavior, risks, and impacted files. Use the requirements artifact and any impact analysis artifact.",
		DependsOn:   []string{"requirements"},
		Mutating:    false,
		WriteScope:  []string{},
		MaxAttempts: 2,
		HighImpact:  false,
	}
	planning := state.TaskSpec{
		Key:         "planning",
		Title:       "Task decomposition",
		Skill:       "planning",
		Objective:   "Decompose the requirements and design into a validated dependency graph of implementation, testing, documentation, review, and release tasks with canonical skills, stable keys, write scopes, retry budgets, and high-impact flags.",
		DependsOn:   []string{"architecture"},
		Mutating:    false,
		WriteScope:  []string{},
		MaxAttempts: 2,
		HighImpact:  false,
	}
	if brownfield {
		impact := state.TaskSpec{
			Key:         "impact",
			Title:       "Brownfield impact analysis",
			Skill:       "architecture",
			Objective:   "Analyze the existing repository for the requested change: identify impacted modules, files, APIs, data flows, tests, and risks before design. Do not edit files.",
			DependsOn:   []string{},
			Mutating:    false,
			WriteScope:  []string{},
			MaxAttempts: 2,
			HighImpact:  false,
		}
		arch.DependsOn = []string{"requirements", "impact"}
		return []state.TaskSpec{req, impact, arch, planning}
	}
	return []state.TaskSpec{req, arch, planning}
}

func PlanDigest(specs []state.TaskSpec) string {
	normalized := normalizeSpecs(specs)
	data, _ := json.Marshal(normalized)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func normalizeSpecs(specs []state.TaskSpec) []state.TaskSpec {
	out := make([]state.TaskSpec, len(specs))
	for i, s := range specs {
		cp := s
		if cp.DependsOn == nil {
			cp.DependsOn = []string{}
		}
		if cp.WriteScope == nil {
			cp.WriteScope = []string{}
		}
		out[i] = cp
	}
	return out
}

// ValidatePlan enforces the planning contract: valid skills/scopes/budgets,
// planning constraints, verification handoffs, acyclic dependencies, required
// lifecycle coverage, and release as the join of every planned task.
func ValidatePlan(specs []state.TaskSpec, policy workspace.Policy, constraints []config.PlanningConstraint) error {
	if len(specs) == 0 {
		return fmt.Errorf("plan: no tasks")
	}
	if err := validatePlanConstraints(constraints, policy); err != nil {
		return err
	}
	byKey := map[string]state.TaskSpec{}
	for _, s := range specs {
		if err := state.ValidateTaskKey(s.Key); err != nil {
			return fmt.Errorf("plan: %w", err)
		}
		if seedKeys[s.Key] {
			return fmt.Errorf("plan: task key %q collides with a seed task", s.Key)
		}
		if _, dup := byKey[s.Key]; dup {
			return fmt.Errorf("plan: duplicate task key %q", s.Key)
		}
		if strings.TrimSpace(s.Title) == "" {
			return fmt.Errorf("plan: task %q has empty title", s.Key)
		}
		if strings.TrimSpace(s.Objective) == "" {
			return fmt.Errorf("plan: task %q has empty objective", s.Key)
		}
		if !skill.ValidName(s.Skill) {
			return fmt.Errorf("plan: task %q has unknown skill %q", s.Key, s.Skill)
		}
		if s.MaxAttempts < 1 || s.MaxAttempts > 3 {
			return fmt.Errorf("plan: task %q max_attempts must be 1..3", s.Key)
		}
		switch s.Skill {
		case "review", "release":
			if s.Mutating {
				return fmt.Errorf("plan: task %q skill %s must be read-only", s.Key, s.Skill)
			}
			if len(s.WriteScope) > 0 {
				return fmt.Errorf("plan: task %q read-only task must have an empty write_scope", s.Key)
			}
		}
		if s.Mutating {
			if len(s.WriteScope) == 0 {
				return fmt.Errorf("plan: mutating task %q must declare a write_scope", s.Key)
			}
			for _, entry := range s.WriteScope {
				if err := policy.ValidateScopeEntry(entry); err != nil {
					return fmt.Errorf("plan: task %q: %w", s.Key, err)
				}
				if !workspace.ScopeAuthorized(entry, policy.AuthorizedWriteScopes) {
					return fmt.Errorf("plan: task %q write scope %q is outside authorized write scopes", s.Key, entry)
				}
			}
			if _, err := provider.EditPermissionArgs(s.WriteScope, policy.ProtectedPaths()); err != nil {
				return fmt.Errorf("plan: task %q: %w", s.Key, err)
			}
		} else if len(s.WriteScope) > 0 {
			return fmt.Errorf("plan: read-only task %q must not declare a write_scope", s.Key)
		}
		if s.Mutating {
			if err := checkTaskPlanningConstraints(s, constraints); err != nil {
				return err
			}
		}
		byKey[s.Key] = s
	}

	seenDep := map[string]bool{}
	for _, s := range specs {
		for _, dep := range s.DependsOn {
			if dep == s.Key {
				return fmt.Errorf("plan: task %q depends on itself", s.Key)
			}
			if seedKeys[dep] {
				continue
			}
			if _, ok := byKey[dep]; !ok {
				return fmt.Errorf("plan: task %q depends on unknown task %q", s.Key, dep)
			}
			if seenDep[s.Key+"->"+dep] {
				return fmt.Errorf("plan: task %q lists duplicate dependency %q", s.Key, dep)
			}
			seenDep[s.Key+"->"+dep] = true
		}
	}

	// Cycle detection over plan tasks with DFS colors.
	color := map[string]int{}
	var visit func(key string) error
	visit = func(key string) error {
		color[key] = 1
		for _, dep := range byKey[key].DependsOn {
			if seedKeys[dep] {
				continue
			}
			if color[dep] == 1 {
				return fmt.Errorf("plan: dependency cycle involving %q and %q", key, dep)
			}
			if color[dep] == 0 {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		color[key] = 2
		return nil
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if color[k] == 0 {
			if err := visit(k); err != nil {
				return err
			}
		}
	}

	counts := map[string]int{}
	mutatingImplementation := false
	for _, s := range specs {
		counts[s.Skill]++
		if s.Skill == "implementation" && s.Mutating {
			mutatingImplementation = true
		}
	}
	for _, required := range []string{"implementation", "testing", "documentation", "review", "release"} {
		if counts[required] == 0 {
			return fmt.Errorf("plan: missing required %s task", required)
		}
	}
	if counts["release"] != 1 {
		return fmt.Errorf("plan: exactly one release task is required (got %d)", counts["release"])
	}
	if !mutatingImplementation {
		return fmt.Errorf("plan: at least one implementation task must be mutating")
	}
	var releaseKey string
	for _, s := range specs {
		if s.Skill == "release" {
			releaseKey = s.Key
		}
	}
	// Every other task must be an ancestor of release.
	ancestors := transitiveAncestors(byKey, releaseKey)
	for _, s := range specs {
		if s.Key == releaseKey {
			continue
		}
		if !ancestors[s.Key] {
			return fmt.Errorf("plan: release task %q does not depend on task %q", releaseKey, s.Key)
		}
	}
	// Verification handoffs: testing observes every implementation task, and
	// review observes every mutating and testing task.
	for _, s := range specs {
		switch s.Skill {
		case "testing":
			anc := transitiveAncestors(byKey, s.Key)
			for _, impl := range specs {
				if impl.Skill != "implementation" || impl.Key == s.Key {
					continue
				}
				if !anc[impl.Key] {
					return fmt.Errorf("plan: testing task %q must transitively depend on implementation task %q for the verification handoff", s.Key, impl.Key)
				}
			}
		case "review":
			anc := transitiveAncestors(byKey, s.Key)
			for _, prereq := range specs {
				if prereq.Key == s.Key || (!prereq.Mutating && prereq.Skill != "testing") {
					continue
				}
				if !anc[prereq.Key] {
					return fmt.Errorf("plan: review task %q must transitively depend on task %q for the verification handoff", s.Key, prereq.Key)
				}
			}
		}
	}
	return nil
}

func transitiveAncestors(byKey map[string]state.TaskSpec, key string) map[string]bool {
	ancestors := map[string]bool{}
	var walk func(string)
	walk = func(current string) {
		for _, dep := range byKey[current].DependsOn {
			if seedKeys[dep] || ancestors[dep] {
				continue
			}
			ancestors[dep] = true
			walk(dep)
		}
	}
	walk(key)
	return ancestors
}

func validatePlanConstraints(constraints []config.PlanningConstraint, policy workspace.Policy) error {
	for i, c := range constraints {
		label := constraintLabel(i, c)
		if len(c.WhenWriting) == 0 {
			return fmt.Errorf("plan: planning constraint %s has no when_writing paths", label)
		}
		if len(c.Requires) == 0 {
			return fmt.Errorf("plan: planning constraint %s has no requires paths", label)
		}
		for _, entry := range c.WhenWriting {
			if err := policy.ValidateScopeEntry(entry); err != nil {
				return fmt.Errorf("plan: planning constraint %s: when_writing: %w", label, err)
			}
		}
		for _, entry := range c.Requires {
			if err := policy.ValidateScopeEntry(entry); err != nil {
				return fmt.Errorf("plan: planning constraint %s: requires: %w", label, err)
			}
			if !workspace.ScopeAuthorized(entry, policy.AuthorizedWriteScopes) {
				return fmt.Errorf("plan: planning constraint %s requires %q outside authorized write scopes", label, entry)
			}
		}
	}
	return nil
}

func checkTaskPlanningConstraints(s state.TaskSpec, constraints []config.PlanningConstraint) error {
	for i, c := range constraints {
		touched := false
		for _, scope := range s.WriteScope {
			for _, trigger := range c.WhenWriting {
				if workspace.ScopesOverlap(scope, trigger) {
					touched = true
					break
				}
			}
			if touched {
				break
			}
		}
		if !touched {
			continue
		}
		var missing []string
		for _, required := range c.Requires {
			covered := false
			for _, scope := range s.WriteScope {
				if workspace.ScopeCovers(scope, required) {
					covered = true
					break
				}
			}
			if !covered {
				missing = append(missing, required)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("plan: task %q write scope triggers planning constraint %s but omits required path(s) %s in the same write scope; write scopes are not broadened automatically", s.Key, constraintLabel(i, c), quotePaths(missing))
		}
	}
	return nil
}

func constraintLabel(i int, c config.PlanningConstraint) string {
	if c.Name != "" {
		return fmt.Sprintf("#%d %q", i+1, c.Name)
	}
	return fmt.Sprintf("#%d", i+1)
}

func quotePaths(paths []string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = strconv.Quote(p)
	}
	return strings.Join(quoted, ", ")
}

func ValidateFaultSpec(f state.FaultSpec) error {
	if !skill.ValidName(f.Skill) {
		return fmt.Errorf("inject-fault: unknown skill %q", f.Skill)
	}
	if f.Attempt < 1 || f.Attempt > 3 {
		return fmt.Errorf("inject-fault: attempt must be 1..3")
	}
	switch f.Fault {
	case "timeout", "invalid_output", "verify_fail", "out_of_scope", "changes_required":
	default:
		return fmt.Errorf("inject-fault: unknown fault %q", f.Fault)
	}
	if f.Fault == "changes_required" && f.Skill != "review" {
		return fmt.Errorf("inject-fault: changes_required is only valid for review tasks")
	}
	if (f.Fault == "verify_fail" || f.Fault == "out_of_scope") && f.Skill != "implementation" && f.Skill != "testing" && f.Skill != "documentation" {
		return fmt.Errorf("inject-fault: %s is only valid for implementation, testing, or documentation tasks", f.Fault)
	}
	return nil
}

func ParseFaultSpec(raw string) (state.FaultSpec, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return state.FaultSpec{}, fmt.Errorf("inject-fault: expected <skill>:<attempt>:<fault>, got %q", raw)
	}
	attempt, err := strconv.Atoi(parts[1])
	if err != nil {
		return state.FaultSpec{}, fmt.Errorf("inject-fault: invalid attempt %q", parts[1])
	}
	f := state.FaultSpec{Skill: parts[0], Attempt: attempt, Fault: parts[2]}
	if err := ValidateFaultSpec(f); err != nil {
		return state.FaultSpec{}, err
	}
	return f, nil
}
