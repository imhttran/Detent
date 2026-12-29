package workflow

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/config"
	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

var testSkills = []string{"requirements", "architecture", "planning", "implementation", "testing", "review", "documentation", "release"}
var testOperatorSkills = []string{"skill-review", "project-pickup"}

func setupRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	writeRepoFile(t, repo, ".agents/skills/CONTRACT.md", "# Shared contract\n\nLifecycle skills: requirements architecture planning implementation testing review documentation release.\nOperator skills: skill-review project-pickup.\n")
	allSkills := append(append([]string{}, testSkills...), testOperatorSkills...)
	for _, name := range allSkills {
		dir := filepath.Join(repo, ".agents", "skills", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		manual := ""
		if name == "skill-review" || name == "project-pickup" {
			manual = "disable-model-invocation: true\n"
		}
		skillText := "---\nname: " + name + "\ndescription: Test skill " + name + ".\n" + manual + "---\n\n# " + name + "\n\nTest instructions for " + name + ".\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillText), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	linkDir := filepath.Join(repo, ".claude", "skills")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range allSkills {
		if err := os.Symlink(filepath.Join("..", "..", ".agents", "skills", name), filepath.Join(linkDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeRepoFile(t, repo, "AGENTS.md", "# Agents\n")
	writeRepoFile(t, repo, "CLAUDE.md", "@AGENTS.md\n")
	writeRepoFile(t, repo, "README.md", "base readme\n")
	writeRepoFile(t, repo, "Makefile", "verify:\n\t@true\n")
	writeRepoFile(t, repo, ".gitignore", "var/\nbuild/\n")
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "add", "-A")
	runGitTest(t, repo, "commit", "-m", "baseline")
	return repo
}

func writeRepoFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	base := []string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "core.hooksPath=/dev/null"}
	cmd := exec.Command("git", append(base, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func standardPlan(implAttempts, docsAttempts int) []state.TaskSpec {
	return []state.TaskSpec{
		{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement the feature", DependsOn: []string{}, Mutating: true, WriteScope: []string{"README.md"}, MaxAttempts: implAttempts, HighImpact: false},
		{Key: "tests", Title: "Add tests", Skill: "testing", Objective: "Add tests", DependsOn: []string{"impl"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2, HighImpact: false},
		{Key: "docs", Title: "Update docs", Skill: "documentation", Objective: "Update docs", DependsOn: []string{"impl"}, Mutating: true, WriteScope: []string{"README.md"}, MaxAttempts: docsAttempts, HighImpact: false},
		{Key: "review", Title: "Review", Skill: "review", Objective: "Review the change", DependsOn: []string{"docs", "tests"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2, HighImpact: false},
		{Key: "release", Title: "Release", Skill: "release", Objective: "Assess release readiness", DependsOn: []string{"review"}, Mutating: false, WriteScope: []string{}, MaxAttempts: 2, HighImpact: false},
	}
}

type scriptedProvider struct {
	mu        sync.Mutex
	calls     []provider.Request
	active    int
	maxActive int
	activeMut int
	maxMut    int
	fn        func(ctx context.Context, req provider.Request) (provider.Response, error)
}

func (p *scriptedProvider) RunTask(ctx context.Context, req provider.Request) (provider.Response, error) {
	p.mu.Lock()
	p.calls = append(p.calls, req)
	p.active++
	if p.active > p.maxActive {
		p.maxActive = p.active
	}
	if req.Mutating {
		p.activeMut++
		if p.activeMut > p.maxMut {
			p.maxMut = p.activeMut
		}
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		if req.Mutating {
			p.activeMut--
		}
		p.mu.Unlock()
	}()
	if p.fn == nil {
		return provider.Response{}, &provider.Error{Kind: provider.ErrProvider, Message: "no handler"}
	}
	return p.fn(ctx, req)
}

func (p *scriptedProvider) Calls() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]provider.Request, len(p.calls))
	copy(out, p.calls)
	return out
}

func (p *scriptedProvider) CallsFor(task string) []provider.Request {
	var out []provider.Request
	for _, c := range p.Calls() {
		if c.TaskKey == task {
			out = append(out, c)
		}
	}
	return out
}

type fakePrompter struct {
	interactive  bool
	mu           sync.Mutex
	approveFn    func(ApprovalPrompt) (string, string, error)
	clarifyFn    func(task string, questions []string) ([]string, error)
	approveCalls []ApprovalPrompt
	clarifyCalls int
}

func (p *fakePrompter) Interactive() bool { return p.interactive }

func (p *fakePrompter) Approve(ctx context.Context, pr ApprovalPrompt) (string, string, error) {
	p.mu.Lock()
	p.approveCalls = append(p.approveCalls, pr)
	fn := p.approveFn
	p.mu.Unlock()
	if !p.interactive {
		return "", "", ErrNoTTY
	}
	if fn != nil {
		return fn(pr)
	}
	return state.DecisionApproved, "", nil
}

func (p *fakePrompter) Clarify(ctx context.Context, task string, questions []string) ([]string, error) {
	p.mu.Lock()
	p.clarifyCalls++
	fn := p.clarifyFn
	p.mu.Unlock()
	if !p.interactive {
		return nil, ErrNoTTY
	}
	if fn != nil {
		return fn(task, questions)
	}
	answers := make([]string, len(questions))
	for i := range answers {
		answers[i] = "answer"
	}
	return answers, nil
}

type fakeVerifier struct {
	mu              sync.Mutex
	ws              *workspace.Workspace
	preflightCalls  int
	warmCalls       int
	baselineCalls   int
	formatCalls     int
	verifyTaskCalls int
	allCalls        int
	preflightFn     func() error
	warmFn          func() error
	baselineFn      func() (workspace.Result, error)
	formatFn        func() (workspace.Result, error)
	verifyTaskFn    func() (workspace.Result, error)
	allFn           func() (workspace.Result, error)
}

func (v *fakeVerifier) Preflight(ctx context.Context) error {
	v.mu.Lock()
	v.preflightCalls++
	fn := v.preflightFn
	v.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}

func (v *fakeVerifier) Warm(ctx context.Context) error {
	v.mu.Lock()
	v.warmCalls++
	fn := v.warmFn
	v.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}

func (v *fakeVerifier) Baseline(ctx context.Context) (workspace.Result, error) {
	v.mu.Lock()
	v.baselineCalls++
	fn := v.baselineFn
	v.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return workspace.Result{ExitCode: 0}, nil
}

func (v *fakeVerifier) Format(ctx context.Context) (workspace.Result, error) {
	v.mu.Lock()
	v.formatCalls++
	fn := v.formatFn
	v.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return workspace.Result{ExitCode: 0}, nil
}

func (v *fakeVerifier) VerifyTask(ctx context.Context) (workspace.Result, error) {
	v.mu.Lock()
	v.verifyTaskCalls++
	fn := v.verifyTaskFn
	v.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return workspace.Result{ExitCode: 0}, nil
}

func (v *fakeVerifier) VerifyAll(ctx context.Context) (workspace.Result, error) {
	v.mu.Lock()
	v.allCalls++
	fn := v.allFn
	v.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return workspace.Result{ExitCode: 0, Stdout: "ok"}, nil
}

func respWith(res skill.Result, profile string) provider.Response {
	return provider.Response{Result: res, Provider: "mock", Model: "mock-model", Profile: profile}
}

func okResult(summary string, arts ...skill.ArtifactContent) skill.Result {
	if arts == nil {
		arts = []skill.ArtifactContent{}
	}
	return skill.Result{
		Status:        "COMPLETED",
		Summary:       summary,
		Artifacts:     arts,
		Findings:      []string{},
		OpenQuestions: []string{},
		Tasks:         []state.TaskSpec{},
	}
}

func art(name, content string) skill.ArtifactContent {
	return skill.ArtifactContent{Name: name, Content: content}
}

func standardHandler(plan []state.TaskSpec) func(context.Context, provider.Request) (provider.Response, error) {
	return func(ctx context.Context, req provider.Request) (provider.Response, error) {
		switch req.TaskKey {
		case "requirements":
			return respWith(okResult("requirements captured", art("requirements.md", "Requirements: implement the requested feature.")), req.Profile), nil
		case "impact":
			return respWith(okResult("impact analyzed", art("impact.md", "Impact: README.md and Makefile.")), req.Profile), nil
		case "architecture":
			return respWith(okResult("design complete", art("design.md", "Design: keep it simple.")), req.Profile), nil
		case "planning":
			res := okResult("plan ready", art("plan.md", "Plan artifact"))
			res.Tasks = plan
			return respWith(res, req.Profile), nil
		}
		switch req.Skill {
		case "implementation":
			name := "README.md"
			if strings.Contains(req.TaskKey, "implb") {
				name = "NOTES.md"
			}
			full := filepath.Join(req.WorkspaceDir, name)
			if err := os.WriteFile(full, []byte("implemented "+req.TaskKey+"\n"), 0o644); err != nil {
				return provider.Response{}, err
			}
			return respWith(okResult("implemented "+req.TaskKey), req.Profile), nil
		case "documentation":
			if err := os.WriteFile(filepath.Join(req.WorkspaceDir, "README.md"), []byte("documented change\n"), 0o644); err != nil {
				return provider.Response{}, err
			}
			return respWith(okResult("documented", art("docs.md", "Docs updated")), req.Profile), nil
		case "testing":
			return respWith(okResult("tests validated", art("tests.md", "Test summary")), req.Profile), nil
		case "review":
			res := skill.Result{Status: "APPROVED", Summary: "approved", Artifacts: []skill.ArtifactContent{{Name: "review.md", Content: "reviewed"}}, Findings: []string{"no blocking findings"}, OpenQuestions: []string{}, Tasks: []state.TaskSpec{}}
			return respWith(res, req.Profile), nil
		case "release":
			res := skill.Result{Status: "READY", Summary: "ready", Artifacts: []skill.ArtifactContent{{Name: "release.md", Content: "ready"}}, Findings: []string{}, OpenQuestions: []string{}, Tasks: []state.TaskSpec{}}
			return respWith(res, req.Profile), nil
		}
		return provider.Response{}, &provider.Error{Kind: provider.ErrProvider, Message: "unhandled skill " + req.Skill}
	}
}

func newTestEngine(t *testing.T, repo, varRoot string, prov provider.TaskProvider, fv *fakeVerifier, p Prompter, fallback bool) *Engine {
	t.Helper()
	cfg := provider.Config{
		Root: repo, VarRoot: varRoot,
		PrimaryProvider: provider.ProviderClaude, PrimaryModel: "sonnet",
		FallbackProvider: provider.ProviderOllama, FallbackModel: "deepseek-test",
		FallbackEnabled: true, ClaudeBin: "claude", OllamaBin: "ollama",
		Timeout: 3 * time.Second, MaxTurns: 10,
	}
	return &Engine{
		RepoRoot: repo,
		VarRoot:  varRoot,
		Target: config.Target{
			Verification: config.Verification{
				Format:                 []string{"./scripts/format.sh"},
				Verify:                 []string{"./scripts/verify.sh"},
				VerifyAll:              []string{"./scripts/verify-all.sh"},
				InfrastructurePatterns: []string{"verification runner unavailable"},
			},
			Reports: []string{"reports/verify.txt"},
		},
		Config:   cfg,
		Prompter: p,
		ProviderFor: func(cfg provider.Config, st *state.State) (provider.TaskProvider, error) {
			return prov, nil
		},
		VerifierFor: func(ws *workspace.Workspace) (Verifier, error) {
			fv.mu.Lock()
			fv.ws = ws
			fv.mu.Unlock()
			return fv, nil
		},
		MockFallbackEnabled: fallback,
	}
}

func mockRunOptions(varRoot string, faults ...state.FaultSpec) RunOptions {
	return RunOptions{
		Request:    "Build the requested feature.",
		Provider:   provider.ProviderMock,
		MockScript: filepath.Join(varRoot, "unused-mock.json"),
		Faults:     faults,
	}
}

func readEvents(t *testing.T, varRoot, id string) []state.Event {
	t.Helper()
	evs, err := state.ReadEvents(state.NewStore(varRoot, id).EventsPath())
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func hasEvent(evs []state.Event, typ, outcome string) bool {
	for _, e := range evs {
		if e.Type == typ && (outcome == "" || e.Outcome == outcome) {
			return true
		}
	}
	return false
}

func eventCount(evs []state.Event, typ string) int {
	n := 0
	for _, e := range evs {
		if e.Type == typ {
			n++
		}
	}
	return n
}

func TestValidatePlan(t *testing.T) {
	t.Parallel()
	valid := standardPlan(2, 2)
	if err := ValidatePlan(valid, workspace.DefaultPolicy(), nil); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func([]state.TaskSpec) []state.TaskSpec
	}{
		{"empty", func(s []state.TaskSpec) []state.TaskSpec { return nil }},
		{"duplicate key", func(s []state.TaskSpec) []state.TaskSpec { s[1].Key = s[0].Key; return s }},
		{"seed collision", func(s []state.TaskSpec) []state.TaskSpec { s[0].Key = "requirements"; return s }},
		{"unknown skill", func(s []state.TaskSpec) []state.TaskSpec { s[0].Skill = "bogus"; return s }},
		{"missing required", func(s []state.TaskSpec) []state.TaskSpec { return s[0:2] }},
		{"unknown dependency", func(s []state.TaskSpec) []state.TaskSpec { s[0].DependsOn = []string{"ghost"}; return s }},
		{"self dependency", func(s []state.TaskSpec) []state.TaskSpec { s[0].DependsOn = []string{"impl"}; return s }},
		{"cycle", func(s []state.TaskSpec) []state.TaskSpec {
			s[0].DependsOn = []string{"tests"}
			s[1].DependsOn = []string{"impl"}
			return s
		}},
		{"release not ancestor", func(s []state.TaskSpec) []state.TaskSpec {
			s[3].DependsOn = []string{"docs"}
			return s
		}},
		{"testing missing implementation handoff", func(s []state.TaskSpec) []state.TaskSpec {
			s[1].DependsOn = []string{}
			return s
		}},
		{"review missing mutating handoff", func(s []state.TaskSpec) []state.TaskSpec {
			s[3].DependsOn = []string{"tests"}
			s[4].DependsOn = []string{"review", "docs"}
			return s
		}},
		{"review missing testing handoff", func(s []state.TaskSpec) []state.TaskSpec {
			s[3].DependsOn = []string{"docs"}
			s[4].DependsOn = []string{"review", "tests"}
			return s
		}},
		{"two releases", func(s []state.TaskSpec) []state.TaskSpec {
			extra := s[4]
			extra.Key = "release2"
			return append(s, extra)
		}},
		{"mutating without scope", func(s []state.TaskSpec) []state.TaskSpec { s[0].WriteScope = []string{}; return s }},
		{"read-only with scope", func(s []state.TaskSpec) []state.TaskSpec { s[1].WriteScope = []string{"README.md"}; return s }},
		{"review mutating", func(s []state.TaskSpec) []state.TaskSpec {
			s[3].Mutating = true
			s[3].WriteScope = []string{"README.md"}
			return s
		}},
		{"protected scope", func(s []state.TaskSpec) []state.TaskSpec { s[0].WriteScope = []string{"Makefile"}; return s }},
		{"bad attempts", func(s []state.TaskSpec) []state.TaskSpec { s[0].MaxAttempts = 0; return s }},
		{"bad attempts high", func(s []state.TaskSpec) []state.TaskSpec { s[0].MaxAttempts = 4; return s }},
		{"no mutating implementation", func(s []state.TaskSpec) []state.TaskSpec {
			s[0].Mutating = false
			s[0].WriteScope = []string{}
			return s
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			specs := append([]state.TaskSpec{}, valid...)
			if err := ValidatePlan(tc.mutate(specs), workspace.DefaultPolicy(), nil); err == nil {
				t.Fatalf("expected invalid plan")
			}
		})
	}
	authorized := workspace.NewPolicy(nil, []string{"docs/"})
	if err := ValidatePlan(valid, authorized, nil); err == nil {
		t.Fatalf("expected plan outside authorized write scopes rejected")
	}
	allowed := workspace.NewPolicy(nil, []string{"README.md"})
	if err := ValidatePlan(valid, allowed, nil); err != nil {
		t.Fatalf("plan within authorized write scopes rejected: %v", err)
	}
}

func TestValidatePlanConstraints(t *testing.T) {
	t.Parallel()
	constraint := config.PlanningConstraint{Name: "schema changes update fixtures", WhenWriting: []string{"schema/"}, Requires: []string{"fixtures/"}}
	policy := workspace.NewPolicy(nil, []string{"schema/", "fixtures/", "README.md"})

	valid := standardPlan(2, 2)
	valid[0].WriteScope = []string{"schema/", "fixtures/"}
	if err := ValidatePlan(valid, policy, []config.PlanningConstraint{constraint}); err != nil {
		t.Fatalf("constrained plan rejected: %v", err)
	}

	infeasible := standardPlan(2, 2)
	infeasible[0].WriteScope = []string{"schema/"}
	err := ValidatePlan(infeasible, policy, []config.PlanningConstraint{constraint})
	if err == nil || !strings.Contains(err.Error(), "fixtures/") || !strings.Contains(err.Error(), "not broadened automatically") {
		t.Fatalf("expected infeasible scope/gate plan rejected, got %v", err)
	}

	t.Run("unrelated scope does not trigger", func(t *testing.T) {
		t.Parallel()
		other := config.PlanningConstraint{Name: "other", WhenWriting: []string{"other/"}, Requires: []string{"other/fixtures/"}}
		otherPolicy := workspace.NewPolicy(nil, []string{"schema/", "fixtures/", "README.md", "other/"})
		if err := ValidatePlan(valid, otherPolicy, []config.PlanningConstraint{other}); err != nil {
			t.Fatalf("unrelated constraint rejected plan: %v", err)
		}
	})
	t.Run("required file covered by directory", func(t *testing.T) {
		t.Parallel()
		fileReq := config.PlanningConstraint{Name: "fixture file", WhenWriting: []string{"schema/"}, Requires: []string{"fixtures/data.json"}}
		if err := ValidatePlan(valid, policy, []config.PlanningConstraint{fileReq}); err != nil {
			t.Fatalf("directory scope did not cover required file: %v", err)
		}
	})
	t.Run("specific file does not cover required directory", func(t *testing.T) {
		t.Parallel()
		plan := standardPlan(2, 2)
		plan[0].WriteScope = []string{"schema/", "fixtures/data.json"}
		err := ValidatePlan(plan, policy, []config.PlanningConstraint{constraint})
		if err == nil || !strings.Contains(err.Error(), "fixtures/") {
			t.Fatalf("expected required directory coverage rejection, got %v", err)
		}
	})
	t.Run("required path outside authorized scopes", func(t *testing.T) {
		t.Parallel()
		plan := standardPlan(2, 2)
		plan[0].WriteScope = []string{"schema/"}
		badPolicy := workspace.NewPolicy(nil, []string{"schema/", "README.md"})
		err := ValidatePlan(plan, badPolicy, []config.PlanningConstraint{constraint})
		if err == nil || !strings.Contains(err.Error(), "outside authorized write scopes") {
			t.Fatalf("expected infeasible authorized scope constraint rejection, got %v", err)
		}
	})
	t.Run("protected required path", func(t *testing.T) {
		t.Parallel()
		bad := config.PlanningConstraint{Name: "protected", WhenWriting: []string{"schema/"}, Requires: []string{"Makefile"}}
		if err := ValidatePlan(valid, policy, []config.PlanningConstraint{bad}); err == nil {
			t.Fatalf("expected protected required path rejected")
		}
	})
	t.Run("malformed constraints", func(t *testing.T) {
		t.Parallel()
		for name, bad := range map[string]config.PlanningConstraint{
			"empty trigger":  {Requires: []string{"fixtures/"}},
			"empty requires": {WhenWriting: []string{"schema/"}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if err := ValidatePlan(valid, policy, []config.PlanningConstraint{bad}); err == nil {
					t.Fatalf("expected malformed constraint rejected")
				}
			})
		}
	})
}

func TestParseFaultSpec(t *testing.T) {
	t.Parallel()
	valid := []string{"implementation:1:timeout", "review:2:changes_required", "documentation:3:verify_fail", "testing:1:out_of_scope"}
	for _, raw := range valid {
		f, err := ParseFaultSpec(raw)
		if err != nil {
			t.Fatalf("valid fault %q rejected: %v", raw, err)
		}
		if f.Skill == "" || f.Attempt < 1 || f.Fault == "" {
			t.Fatalf("bad parsed fault: %+v", f)
		}
	}
	invalid := []string{"implementation:1", "bogus:1:timeout", "implementation:0:timeout", "implementation:4:timeout", "implementation:1:bogus", "implementation:1:changes_required", "review:1:verify_fail"}
	for _, raw := range invalid {
		if _, err := ParseFaultSpec(raw); err == nil {
			t.Fatalf("invalid fault %q accepted", raw)
		}
	}
}

func TestBuildPromptTruncationAndContext(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	store := state.NewStore(t.TempDir(), "wf-prompt")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := state.NewState("wf-prompt", "Build a thing with details.", "mock", state.OriginMock, now)
	large := strings.Repeat("A", 60000)
	ref, err := state.StoreArtifact(store, "requirements", "requirements.md", 1, 1, []byte(large), now)
	if err != nil {
		t.Fatal(err)
	}
	st.AddArtifact(ref)
	st.Clarifications = append(st.Clarifications, state.Clarification{Task: "implementation", Round: 1, Questions: []string{"Which store?"}, Answers: []string{"JSON file"}})
	task := state.TaskState{
		Spec:     state.TaskSpec{Key: "impl", Title: "Implement", Skill: "implementation", Objective: "Implement it", Mutating: true, WriteScope: []string{"src/", "README.md"}, MaxAttempts: 2},
		Feedback: []string{"previous attempt failed tests"},
	}
	prompt, err := BuildPrompt(PromptOptions{Root: repo, Store: store, State: st, Task: &task})
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}
	for _, want := range []string{"Build a thing with details.", "Implement it", "requirements/requirements.md", "previous attempt failed tests", "Which store?", "JSON file", "src/", "truncated", "Write scope", "Output contract"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	if strings.Count(prompt, "AAAAAAAAAA") > maxTotalArtifactBytes/10 {
		t.Fatalf("large artifact was not truncated")
	}
	planTask := state.TaskState{Spec: state.TaskSpec{Key: "planning", Title: "Plan", Skill: "planning", Objective: "Plan tasks", MaxAttempts: 2}}
	planPrompt, err := BuildPrompt(PromptOptions{
		Root: repo, Store: store, State: st, Task: &planTask,
		PlanningConstraints: []config.PlanningConstraint{{Name: "schema changes update fixtures", WhenWriting: []string{"schema/"}, Requires: []string{"fixtures/"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Planning contract", "release task", "write_scope", "max_attempts",
		"existing tests", "fixtures", "compilation", "Verification handoff",
		"schema changes update fixtures", "\"schema/\"", "\"fixtures/\"",
	} {
		if !strings.Contains(planPrompt, want) {
			t.Fatalf("planning prompt missing %q", want)
		}
	}
}

func TestWorkflowSuccessApplyAndIsolation(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	fingerprintBefore, err := workspace.SourceFingerprint(repo)
	if err != nil {
		t.Fatal(err)
	}
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	fv := &fakeVerifier{}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, fv, prompter, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st.Status)
	}
	fingerprintAfter, err := workspace.SourceFingerprint(repo)
	if err != nil {
		t.Fatal(err)
	}
	if fingerprintBefore != fingerprintAfter {
		t.Fatalf("source repository changed before apply")
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "base readme\n" {
		t.Fatalf("source README changed before apply: %q", data)
	}
	evs := readEvents(t, varRoot, st.ID)
	for _, typ := range []string{state.EventWorkflowStarted, state.EventTaskStarted, state.EventTaskCompleted, state.EventApproval, state.EventWorkflowCompleted} {
		if eventCount(evs, typ) == 0 {
			t.Fatalf("missing event type %s", typ)
		}
	}
	if eventCount(evs, state.EventApproval) < 6 {
		t.Fatalf("expected design/plan/release approval request+decision events, got %d", eventCount(evs, state.EventApproval))
	}
	if len(prompter.approveCalls) != 3 {
		t.Fatalf("approval prompts = %d, want 3 (design, plan, release)", len(prompter.approveCalls))
	}
	if fv.formatCalls < 2 || fv.verifyTaskCalls < 2 || fv.allCalls != 1 {
		t.Fatalf("verifier calls format=%d verify=%d all=%d", fv.formatCalls, fv.verifyTaskCalls, fv.allCalls)
	}
	if _, err := eng.Apply(st.ID); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(data) != "documented change\n" {
		t.Fatalf("README after apply = %q", data)
	}
}

func TestWorkflowApplyAndRefusals(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	fv := &fakeVerifier{}
	prompter := &fakePrompter{interactive: true}
	eng := newTestEngine(t, repo, varRoot, prov, fv, prompter, false)
	req := mockRunOptions(varRoot)
	req.Request = "Build the requested feature."
	st, err := eng.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := eng.Apply(st.ID); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "README.md")); !strings.Contains(string(data), "documented change") {
		t.Fatalf("README not applied: %q", data)
	}
	beforeHead := runGitTest(t, repo, "rev-parse", "HEAD")
	// Source changed since workflow start; a second apply must be refused.
	if _, err := eng.Apply(st.ID); err == nil {
		t.Fatalf("expected second apply refusal after source change")
	}
	afterHead := runGitTest(t, repo, "rev-parse", "HEAD")
	if beforeHead != afterHead {
		t.Fatalf("apply must not commit to the source repository")
	}
	if _, err := os.Stat(filepath.Join(state.NewStore(varRoot, st.ID).Dir(), "applied.json")); err != nil {
		t.Fatalf("applied record missing: %v", err)
	}

	// Apply refuses a dirty workspace, a stale release approval, and a missing approval.
	repo2 := setupRepo(t)
	varRoot2 := t.TempDir()
	prov2 := &scriptedProvider{fn: standardHandler(plan)}
	fv2 := &fakeVerifier{}
	eng2 := newTestEngine(t, repo2, varRoot2, prov2, fv2, &fakePrompter{interactive: true}, false)
	st2, err := eng2.Run(context.Background(), mockRunOptions(varRoot2))
	if err != nil {
		t.Fatal(err)
	}
	ws, err := workspace.Open(repo2, varRoot2, st2.ID, st2.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Dir, "README.md"), []byte("dirty unapproved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng2.Apply(st2.ID); err == nil {
		t.Fatalf("expected dirty workspace apply refusal")
	}
	if err := ws.Clean(); err != nil {
		t.Fatal(err)
	}
	// Change the workspace diff after release approval: approval becomes stale.
	runGitTest(t, ws.Dir, "commit", "--allow-empty", "-m", "post-approval change")
	if err := os.WriteFile(filepath.Join(ws.Dir, "README.md"), []byte("post-approval edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	if err := ws.StageAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Checkpoint("post approval"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng2.Apply(st2.ID); err == nil {
		t.Fatalf("expected stale release approval refusal")
	}
	// Clear approvals: missing approval must refuse.
	store2 := state.NewStore(varRoot2, st2.ID)
	loaded, err := store2.Load()
	if err != nil {
		t.Fatal(err)
	}
	loaded.Approvals = []state.Approval{}
	if err := store2.Save(loaded); err != nil {
		t.Fatal(err)
	}
	if _, err := eng2.Apply(st2.ID); err == nil {
		t.Fatalf("expected missing approval refusal")
	}
}

func TestApprovalPendingNonTTYAndResume(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	fv := &fakeVerifier{}
	nonTTY := &fakePrompter{interactive: false}
	eng := newTestEngine(t, repo, varRoot, prov, fv, nonTTY, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if !errors.Is(err, ErrAwaitingHuman) {
		t.Fatalf("expected awaiting human, got %v", err)
	}
	var awe *AwaitingHumanError
	if !errors.As(err, &awe) || awe.Kind != "approval (design)" {
		t.Fatalf("unexpected awaiting error: %v", err)
	}
	if st.Status != state.StatusAwaitingHuman || st.Pending == nil || st.Pending.ApprovalKind != state.ApprovalDesign {
		t.Fatalf("unexpected state: status=%s pending=%+v", st.Status, st.Pending)
	}
	if st.Task("planning").Status != state.TaskPending || st.Task("planning").Attempts != 0 {
		t.Fatalf("planning should not have run: %+v", st.Task("planning"))
	}
	if len(prov.CallsFor("planning")) != 0 {
		t.Fatalf("planning provider called before design approval")
	}
	// Resume without a TTY stays awaiting.
	eng2 := newTestEngine(t, repo, varRoot, prov, fv, nonTTY, false)
	st2, err := eng2.Resume(context.Background(), st.ID)
	if !errors.Is(err, ErrAwaitingHuman) || st2.Status != state.StatusAwaitingHuman {
		t.Fatalf("non-TTY resume should stay awaiting: %v status=%s", err, st2.Status)
	}
	// Resume with a TTY approves and completes without rerunning architecture.
	interactive := &fakePrompter{interactive: true}
	eng3 := newTestEngine(t, repo, varRoot, prov, fv, interactive, false)
	st3, err := eng3.Resume(context.Background(), st.ID)
	if err != nil {
		t.Fatalf("interactive resume: %v", err)
	}
	if st3.Status != state.StatusCompleted {
		t.Fatalf("status = %s, want completed", st3.Status)
	}
	if got := len(prov.CallsFor("architecture")); got != 1 {
		t.Fatalf("architecture provider calls = %d, want 1", got)
	}
	if got := len(prov.CallsFor("planning")); got != 1 {
		t.Fatalf("planning provider calls = %d, want 1", got)
	}
	if len(interactive.approveCalls) != 3 {
		t.Fatalf("interactive approvals = %d, want 3", len(interactive.approveCalls))
	}
}

func TestApprovalRejectionRetryAndExhaustion(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	varRoot := t.TempDir()
	plan := standardPlan(2, 2)
	prov := &scriptedProvider{fn: standardHandler(plan)}
	fv := &fakeVerifier{}
	rejects := 0
	prompter := &fakePrompter{interactive: true}
	prompter.approveFn = func(p ApprovalPrompt) (string, string, error) {
		if p.Kind == state.ApprovalDesign && rejects == 0 {
			rejects++
			return state.DecisionRejected, "needs more design detail", nil
		}
		return state.DecisionApproved, "", nil
	}
	eng := newTestEngine(t, repo, varRoot, prov, fv, prompter, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err != nil {
		t.Fatalf("Run with one rejection: %v", err)
	}
	if st.Status != state.StatusCompleted {
		t.Fatalf("status = %s", st.Status)
	}
	if got := len(prov.CallsFor("architecture")); got != 2 {
		t.Fatalf("architecture calls = %d, want 2", got)
	}
	archCalls := prov.CallsFor("architecture")
	if !strings.Contains(archCalls[1].Prompt, "needs more design detail") {
		t.Fatalf("feedback not passed to rerun prompt")
	}
	evs := readEvents(t, varRoot, st.ID)
	if !hasEvent(evs, state.EventApproval, state.DecisionRejected) || !hasEvent(evs, state.EventRetry, "scheduled") {
		t.Fatalf("missing rejection/retry events")
	}

	// Two rejections exhaust the architecture attempt budget and fail the workflow.
	repo2 := setupRepo(t)
	varRoot2 := t.TempDir()
	prov2 := &scriptedProvider{fn: standardHandler(plan)}
	prompter2 := &fakePrompter{interactive: true, approveFn: func(p ApprovalPrompt) (string, string, error) {
		if p.Kind == state.ApprovalDesign {
			return state.DecisionRejected, "still not acceptable", nil
		}
		return state.DecisionApproved, "", nil
	}}
	eng2 := newTestEngine(t, repo2, varRoot2, prov2, &fakeVerifier{}, prompter2, false)
	st2, err := eng2.Run(context.Background(), mockRunOptions(varRoot2))
	if err == nil {
		t.Fatalf("expected workflow failure after exhausted rejections")
	}
	var wfErr *WorkflowFailedError
	if !errors.As(err, &wfErr) {
		t.Fatalf("expected WorkflowFailedError, got %v", err)
	}
	if st2.Status != state.StatusFailed || st2.Task("architecture").Status != state.TaskFailed {
		t.Fatalf("unexpected failed state: %s/%s", st2.Status, st2.Task("architecture").Status)
	}
	if got := len(prov2.CallsFor("architecture")); got != 2 {
		t.Fatalf("architecture calls = %d, want budget 2", got)
	}
	if len(prov2.CallsFor("planning")) != 0 {
		t.Fatalf("planning ran after design failure")
	}
}
