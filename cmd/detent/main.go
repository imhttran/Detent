// Command detent is the lightweight agentic workflow control plane.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/imhttran/Detent/internal/config"
	"github.com/imhttran/Detent/internal/github"
	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/skill"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workflow"
	"github.com/imhttran/Detent/internal/workspace"
)

type faultList []state.FaultSpec

func (f *faultList) String() string {
	var parts []string
	for _, s := range *f {
		parts = append(parts, fmt.Sprintf("%s:%d:%s", s.Skill, s.Attempt, s.Fault))
	}
	return strings.Join(parts, ",")
}

func (f *faultList) Set(v string) error {
	spec, err := workflow.ParseFaultSpec(v)
	if err != nil {
		return err
	}
	*f = append(*f, spec)
	return nil
}

type answerList []workflow.ClarificationAnswer

func (a *answerList) String() string {
	parts := make([]string, 0, len(*a))
	for _, answer := range *a {
		parts = append(parts, answer.QuestionID+"="+answer.Answer)
	}
	return strings.Join(parts, ",")
}

func (a *answerList) Set(v string) error {
	id, text, ok := strings.Cut(v, "=")
	id = strings.TrimSpace(id)
	text = strings.TrimSpace(text)
	if !ok || id == "" || text == "" {
		return fmt.Errorf("answer must be <question-id>=<answer>")
	}
	*a = append(*a, workflow.ClarificationAnswer{QuestionID: id, Answer: text})
	return nil
}

// version is stamped at release build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return 2
	}
	cmd := args[0]
	rest := args[1:]
	switch cmd {
	case "help", "-h", "--help":
		usage(os.Stdout)
		return 0
	case "version", "--version":
		fmt.Printf("detent %s (%s %s/%s)\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return 0
	case "preflight":
		return cmdPreflight(rest)
	case "run":
		return cmdRun(rest)
	case "resume":
		return cmdResume(rest)
	case "publish":
		return cmdPublish(rest)
	case "pr":
		return cmdPR(rest)
	case "pr-status":
		return cmdPRStatus(rest)
	case "approve":
		return cmdDecision(rest, state.DecisionApproved)
	case "reject":
		return cmdDecision(rest, state.DecisionRejected)
	case "answer":
		return cmdAnswer(rest)
	case "apply":
		return cmdApply(rest)
	case "list":
		return cmdList(rest)
	case "status":
		return cmdStatus(rest)
	case "metrics":
		return cmdMetrics(rest)
	case "timeline":
		return cmdTimeline(rest)
	case "report":
		return cmdReport(rest)
	case "graph":
		return cmdGraph(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		usage(os.Stderr)
		return 2
	}
}

func usage(w *os.File) {
	fmt.Fprintf(w, `Usage: detent <command> [flags]

Commands:
  version                   Print the Detent version and build platform
  preflight                 Validate provider authentication, confinement, and sandbox (fail closed)
  run --request <text|@file> | --issue <owner>/<repo>#<number> [--issue-publish] [--github-mock <file>]
      [--name <name>] [--approval-policy strict|standard|bounded_autonomous] [--provider claude|mock] [--mock-script <file>]
      [--inject-fault <skill>:<attempt>:<timeout|invalid_output|verify_fail|out_of_scope|changes_required>]...
  list                      Print persisted workflows (id, name, status) as JSON
  resume <workflow-id|name> Resume a stopped or human-pending workflow (noninteractively consumes recorded decisions)
  publish <workflow-id|name> Retry a failed result comment for a completed or failed workflow (runs no tasks)
  pr <workflow-id|name> --base <branch> [--head <branch>] [--repository <owner>/<repo>] [--title <title>] [--approve --subject-hash <hash>] [--github-mock <file>]
                            Preview or explicitly approve delivery of an applied workflow as a branch and GitHub pull request
  pr-status <workflow-id|name> [--repository <owner>/<repo>] [--github-mock <file>]
                            Print live pull request, CI check, and review status as JSON
  approve <workflow-id|name> --kind <design|plan|task|release> --revision <n> --subject-hash <hash> --token <token> [--task <key>] [--feedback <text>]
  reject <workflow-id|name> --kind <design|plan|task|release> --revision <n> --subject-hash <hash> --token <token> --feedback <text> [--task <key>]
  answer <workflow-id|name> --revision <n> --task <key> --round <n> --token <token> --answer <question-id>=<answer>...
  apply <workflow-id|name>  Apply the approved workspace diff to the repository (never commits)
  report <workflow-id|name> [--format markdown|json]
                            Print a portable per-workflow report (mapping, approvals, verification, outcome, metrics, limitations)
  graph <workflow-id|name> [--format mermaid|json]
                            Render the validated plan graph with statuses, revisions, joins, readiness, and pending checkpoints
  status <workflow-id|name> Print persisted workflow state as JSON
  metrics                   Print event-derived reliability metrics as JSON
  timeline <workflow-id|name> [--task <key>]
                            Print one workflow's redacted event timeline as JSON

Provider role overrides supported by preflight and run:
  --primary-provider <claude|ollama>  --primary-model <model>
  --fallback-provider <claude|ollama> --fallback-model <model>
  --reviewer-provider <claude|ollama> --reviewer-model <model[,model...]>
  --fallback-enabled <true|false>
Precedence: CLI options > process DETENT_* env > operator .env > legacy ORCHESTRATOR_* env > defaults.
Named provider profiles and task/skill routing overrides (process env or trusted .env):
  DETENT_PROVIDER_PROFILES  DETENT_SKILL_OVERRIDES  DETENT_TASK_OVERRIDES

Run commands from the target repository root containing detent.json. Human approvals
and clarifications prompt on stdin and require a TTY; without a TTY the workflow
persists awaiting_human/stopped state. An explicit operator decision or clarification
answer may instead be submitted noninteractively with approve/reject or answer using
the pending checkpoint's token shown by status or the awaiting message, then resumed
until the next mandatory checkpoint.

run --approval-policy selects strict, standard (default), or bounded_autonomous
approval profiles. The policy is validated before execution and persisted with the
workflow and every approval decision; resume reuses the persisted policy.

run --issue imports one explicit GitHub issue as the workflow requirement. Its text
is treated as untrusted requirement data. --issue-publish authorizes idempotent
progress/result comments on that same issue; no other issue is modified. Tokens resolve
from DETENT_GITHUB_TOKEN (trusted .env or environment), GH_TOKEN, or GITHUB_TOKEN and
are never persisted, logged, prompted, or passed to providers. --github-mock <file>
uses a deterministic offline issue fixture with no token or network access.

pr previews or explicitly approves delivery of a completed, applied workflow as a
branch and GitHub pull request. Preview prints the approval subject; rerun with
--approve --subject-hash to record the operator approval for that applied diff and
target branch. Detent never force-pushes or auto-merges. The token needs Contents and
Pull requests write access for pr, and read access to Pull requests, checks, and commit
statuses for pr-status; --github-mock <file> provides an offline pull request fixture
and reuses a linked issue mock when omitted.
`)
}

func repoRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Abs(cwd)
}

func hasSkills(root string) bool {
	info, err := os.Stat(filepath.Join(root, ".agents", "skills", "CONTRACT.md"))
	return err == nil && info.Mode().IsRegular()
}

// skillsRoot locates the Detent checkout providing the canonical lifecycle
// skills: DETENT_HOME, else ancestors of the executable. The target repository
// (the working directory) never supplies them implicitly.
func skillsRoot() (string, error) {
	if home := strings.TrimSpace(os.Getenv("DETENT_HOME")); home != "" {
		abs, err := filepath.Abs(home)
		if err != nil {
			return "", err
		}
		if !hasSkills(abs) {
			return "", fmt.Errorf("detent: DETENT_HOME %s does not contain .agents/skills/CONTRACT.md", abs)
		}
		return abs, nil
	}
	if exe, err := os.Executable(); err == nil {
		// An installed symlink on PATH must find the skills beside the real binary.
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		for i := 0; i < 4; i++ {
			if hasSkills(dir) {
				return dir, nil
			}
			dir = filepath.Dir(dir)
		}
	}
	return "", fmt.Errorf("detent: cannot locate lifecycle skills (.agents/skills); set DETENT_HOME to the Detent project directory")
}

func baseEngineFor() (*workflow.Engine, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	varRoot := filepath.Join(root, "var")
	return &workflow.Engine{
		RepoRoot: root,
		VarRoot:  varRoot,
		Prompter: workflow.NewTerminalPrompter(),
	}, nil
}

func engineFor(overrides provider.Overrides) (*workflow.Engine, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	target, err := config.Load(root)
	if err != nil {
		return nil, err
	}
	skills, err := skillsRoot()
	if err != nil {
		return nil, err
	}
	varRoot := filepath.Join(root, "var")
	cfg, err := provider.LoadConfig(provider.LoadOptions{
		Root:      root,
		VarRoot:   varRoot,
		Overrides: overrides,
	})
	if err != nil {
		return nil, err
	}
	return &workflow.Engine{
		RepoRoot:   root,
		VarRoot:    varRoot,
		SkillsRoot: skills,
		Target:     target,
		Config:     cfg,
		Prompter:   workflow.NewTerminalPrompter(),
		Progress:   os.Stderr,
	}, nil
}

type optionalBoolFlag struct {
	set   bool
	value bool
}

func (o *optionalBoolFlag) String() string {
	if !o.set {
		return ""
	}
	return strconv.FormatBool(o.value)
}

func (o *optionalBoolFlag) Set(v string) error {
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fmt.Errorf("invalid boolean %q", v)
	}
	o.set = true
	o.value = b
	return nil
}

type providerFlags struct {
	primaryProvider  string
	primaryModel     string
	fallbackProvider string
	fallbackModel    string
	reviewerProvider string
	reviewerModel    string
	fallbackEnabled  optionalBoolFlag
}

func (p *providerFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&p.primaryProvider, "primary-provider", "", "primary provider identity: claude or ollama (overrides env/.env)")
	fs.StringVar(&p.primaryModel, "primary-model", "", "primary model (overrides env/.env)")
	fs.StringVar(&p.fallbackProvider, "fallback-provider", "", "fallback provider identity: claude or ollama (overrides env/.env)")
	fs.StringVar(&p.fallbackModel, "fallback-model", "", "fallback model (overrides env/.env)")
	fs.StringVar(&p.reviewerProvider, "reviewer-provider", "", "independent review provider identity: claude or ollama (overrides env/.env)")
	fs.StringVar(&p.reviewerModel, "reviewer-model", "", "independent review model or comma-separated ordered list (overrides env/.env)")
	fs.Var(&p.fallbackEnabled, "fallback-enabled", "enable eligible-failure fallback: true or false (overrides env/.env)")
}

func (p *providerFlags) overrides() provider.Overrides {
	ov := provider.Overrides{
		PrimaryProvider:  p.primaryProvider,
		PrimaryModel:     p.primaryModel,
		FallbackProvider: p.fallbackProvider,
		FallbackModel:    p.fallbackModel,
		ReviewerProvider: p.reviewerProvider,
		ReviewerModel:    p.reviewerModel,
	}
	if p.fallbackEnabled.set {
		v := p.fallbackEnabled.value
		ov.FallbackEnabled = &v
	}
	return ov
}

func issueTrackerForRun(ref github.Ref, mockPath string) (github.Tracker, string, error) {
	if strings.TrimSpace(mockPath) != "" {
		abs, err := filepath.Abs(mockPath)
		if err != nil {
			return nil, "", fmt.Errorf("resolve github mock file: %w", err)
		}
		mock, err := github.LoadMock(abs)
		if err != nil {
			return nil, "", err
		}
		return mock, abs, nil
	}
	root, err := repoRoot()
	if err != nil {
		return nil, "", err
	}
	token, err := github.ResolveToken(root, filepath.Join(root, "var"))
	if err != nil {
		return nil, "", err
	}
	client, err := github.NewClient(github.Options{Token: token.Token})
	if err != nil {
		return nil, "", err
	}
	return client, "", nil
}

func issueTrackerForResume(st *state.State) github.Tracker {
	if st == nil || st.Issue == nil || !st.Issue.Publish {
		return nil
	}
	if strings.TrimSpace(st.Issue.MockFile) != "" {
		mock, err := github.LoadMock(st.Issue.MockFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "GitHub mock unavailable: %v\n", err)
			return github.Unavailable{Err: err}
		}
		return mock
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "GitHub issue updates unavailable: %v\n", err)
		return github.Unavailable{Err: err}
	}
	token, err := github.ResolveToken(root, filepath.Join(root, "var"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "GitHub issue updates unavailable: %v\n", err)
		return github.Unavailable{Err: err}
	}
	client, err := github.NewClient(github.Options{Token: token.Token})
	if err != nil {
		fmt.Fprintf(os.Stderr, "GitHub issue updates unavailable: %v\n", err)
		return github.Unavailable{Err: err}
	}
	return client
}

func pullRequestClientFor(mockPath string, st *state.State) (github.PullRequestClient, error) {
	path := strings.TrimSpace(mockPath)
	if path == "" && st != nil && st.Issue != nil {
		path = strings.TrimSpace(st.Issue.MockFile)
	}
	if path != "" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolve github mock file: %w", err)
		}
		mock, err := github.LoadMock(abs)
		if err != nil {
			return nil, err
		}
		return mock, nil
	}
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	token, err := github.ResolveToken(root, filepath.Join(root, "var"))
	if err != nil {
		return nil, err
	}
	client, err := github.NewClient(github.Options{Token: token.Token})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func cmdPreflight(args []string) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	var pf providerFlags
	pf.register(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "preflight takes no positional arguments")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "preflight: %v\n", err)
		return 1
	}
	varRoot := filepath.Join(root, "var")
	cfg, err := provider.LoadConfig(provider.LoadOptions{Root: root, VarRoot: varRoot, Overrides: pf.overrides()})
	if err != nil {
		fmt.Fprintf(os.Stderr, "preflight: %v\n", err)
		return 1
	}
	skills, err := skillsRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "preflight: %v\n", err)
		return 1
	}
	if err := skill.ValidateTree(skills); err != nil {
		fmt.Fprintf(os.Stderr, "preflight: %v\n", err)
		return 1
	}
	ctx, cancel := signalContext()
	defer cancel()
	file, err := provider.RunPreflight(ctx, workspace.ExecRunner{}, cfg)
	for _, rec := range file.Records {
		status := "FAILED"
		if rec.Passed {
			status = "PASSED"
		}
		fmt.Printf("preflight profile=%s provider=%s model=%s status=%s key=%s\n", rec.Profile, rec.Provider, rec.Model, status, rec.Key)
		for _, c := range rec.Checks {
			mark := "ok"
			if !c.Passed {
				mark = "FAIL"
				if c.Unproven {
					mark = "FAIL(unproven)"
				}
			}
			fmt.Printf("  [%s] %s: %s\n", mark, c.Name, c.Detail)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "preflight failed: %v\n", err)
		return 1
	}
	fmt.Printf("preflight records saved to %s\n", provider.PreflightPath(varRoot))
	return 0
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	req := fs.String("request", "", "requirement text or @file")
	issueFlag := fs.String("issue", "", "GitHub issue input: <owner>/<repo>#<number> or https://github.com/<owner>/<repo>/issues/<number>")
	issuePublish := fs.Bool("issue-publish", false, "publish authorized progress and result comments to the linked issue (requires --issue)")
	githubMock := fs.String("github-mock", "", "offline GitHub issue mock file (requires --issue; no token or network)")
	nameFlag := fs.String("name", "", "optional human-readable workflow name (display label; not part of identity)")
	approvalPolicy := fs.String("approval-policy", string(workflow.ApprovalPolicyStandard), "approval policy profile: strict, standard, or bounded_autonomous")
	providerName := fs.String("provider", "claude", "execution adapter: claude (real Claude Code harness) or mock")
	mockScript := fs.String("mock-script", "", "path to deterministic mock script (required for --provider mock)")
	var faults faultList
	fs.Var(&faults, "inject-fault", "controlled fault: <skill>:<attempt>:<timeout|invalid_output|verify_fail|out_of_scope|changes_required> (repeatable)")
	var pf providerFlags
	pf.register(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "run takes no positional arguments")
		return 2
	}
	request := strings.TrimSpace(*req)
	issueRaw := strings.TrimSpace(*issueFlag)
	if issueRaw != "" && request != "" {
		fmt.Fprintln(os.Stderr, "run: --request and --issue are mutually exclusive")
		return 2
	}
	if issueRaw == "" && request == "" {
		fmt.Fprintln(os.Stderr, "run: --request or --issue is required")
		return 2
	}
	if *issuePublish && issueRaw == "" {
		fmt.Fprintln(os.Stderr, "run: --issue-publish requires --issue")
		return 2
	}
	if strings.TrimSpace(*githubMock) != "" && issueRaw == "" {
		fmt.Fprintln(os.Stderr, "run: --github-mock requires --issue")
		return 2
	}
	var issueRef github.Ref
	if issueRaw != "" {
		ref, err := github.ParseRef(issueRaw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "run: %v\n", err)
			return 2
		}
		issueRef = ref
	}
	if strings.HasPrefix(request, "@") {
		path := strings.TrimPrefix(request, "@")
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "run: read request file %s: %v\n", path, err)
			return 1
		}
		request = strings.TrimSpace(string(data))
		if request == "" {
			fmt.Fprintln(os.Stderr, "run: request file is empty")
			return 1
		}
	}
	name, err := state.NormalizeWorkflowName(*nameFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "run: %v\n", err)
		return 2
	}
	if _, err := workflow.ParseApprovalPolicy(*approvalPolicy); err != nil {
		fmt.Fprintf(os.Stderr, "run: %v\n", err)
		return 2
	}
	eng, err := engineFor(pf.overrides())
	if err != nil {
		fmt.Fprintf(os.Stderr, "run: %v\n", err)
		return 1
	}
	issueMockFile := ""
	if !issueRef.IsZero() {
		tracker, mockFile, terr := issueTrackerForRun(issueRef, *githubMock)
		if terr != nil {
			fmt.Fprintf(os.Stderr, "run: %v\n", terr)
			return 1
		}
		eng.Issues = tracker
		issueMockFile = mockFile
	}
	ctx, cancel := signalContext()
	defer cancel()
	st, err := eng.Run(ctx, workflow.RunOptions{
		Request:        request,
		Name:           name,
		ApprovalPolicy: *approvalPolicy,
		Provider:       *providerName,
		MockScript:     *mockScript,
		Faults:         faults,
		Issue:          workflow.IssueInput{Ref: issueRef, Publish: *issuePublish, MockFile: issueMockFile},
	})
	return reportOutcome(st, err, "run")
}

func cmdResume(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: detent resume <workflow-id|name>")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "resume: %v\n", err)
		return 1
	}
	id, err := state.ResolveWorkflowRef(filepath.Join(root, "var"), args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "resume: %v\n", err)
		return 1
	}
	eng, err := engineFor(provider.Overrides{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "resume: %v\n", err)
		return 1
	}
	stored, err := state.NewStore(filepath.Join(root, "var"), id).Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "resume: %v\n", err)
		return 1
	}
	eng.Issues = issueTrackerForResume(stored)
	ctx, cancel := signalContext()
	defer cancel()
	st, err := eng.Resume(ctx, id)
	return reportOutcome(st, err, "resume")
}

func cmdPublish(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: detent publish <workflow-id|name>")
		return 2
	}
	eng, err := baseEngineFor()
	if err != nil {
		fmt.Fprintf(os.Stderr, "publish: %v\n", err)
		return 1
	}
	id, err := state.ResolveWorkflowRef(eng.VarRoot, args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "publish: %v\n", err)
		return 1
	}
	stored, err := state.NewStore(eng.VarRoot, id).Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "publish: %v\n", err)
		return 1
	}
	eng.Issues = issueTrackerForResume(stored)
	if _, err := eng.PublishResult(id); err != nil {
		fmt.Fprintf(os.Stderr, "publish failed: %v\n", err)
		return 1
	}
	fmt.Printf("publish: workflow %s result is published\n", id)
	return 0
}

func cmdPR(args []string) int {
	fs := flag.NewFlagSet("pr", flag.ContinueOnError)
	repository := fs.String("repository", "", "GitHub repository owner/repo for the pull request (defaults to origin remote or linked issue repository)")
	base := fs.String("base", "", "target base branch for the pull request (required)")
	head := fs.String("head", "", "head branch for the pull request (default detent/<workflow-id>)")
	title := fs.String("title", "", "pull request title (default Detent workflow <workflow-id>)")
	approve := fs.Bool("approve", false, "explicitly approve the applied diff and target branch and create the pull request")
	subject := fs.String("subject-hash", "", "approval subject hash printed by a preview invocation (required with --approve)")
	githubMock := fs.String("github-mock", "", "offline GitHub pull request mock file (optional; reuses linked issue mock)")
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id = args[0]
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "pr takes one workflow id or name")
		return 2
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: detent pr <workflow-id|name> --base <branch> [flags]")
		return 2
	}
	baseBranch := strings.TrimSpace(*base)
	if baseBranch == "" {
		fmt.Fprintln(os.Stderr, "pr: --base is required")
		return 2
	}
	if err := github.ValidateBranchName(baseBranch); err != nil {
		fmt.Fprintf(os.Stderr, "pr: invalid base branch: %v\n", err)
		return 2
	}
	headBranch := strings.TrimSpace(*head)
	if headBranch != "" {
		if err := github.ValidateBranchName(headBranch); err != nil {
			fmt.Fprintf(os.Stderr, "pr: invalid head branch: %v\n", err)
			return 2
		}
		if headBranch == baseBranch {
			fmt.Fprintln(os.Stderr, "pr: --head must differ from --base")
			return 2
		}
	}
	subjectHash := strings.TrimSpace(*subject)
	if *approve && subjectHash == "" {
		fmt.Fprintln(os.Stderr, "pr: --approve requires --subject-hash from a preview invocation")
		return 2
	}
	if !*approve && subjectHash != "" {
		fmt.Fprintln(os.Stderr, "pr: --subject-hash requires --approve")
		return 2
	}
	repoRaw := strings.TrimSpace(*repository)
	if repoRaw != "" {
		if _, err := github.ParseRepository(repoRaw); err != nil {
			fmt.Fprintf(os.Stderr, "pr: %v\n", err)
			return 2
		}
	}
	if strings.TrimSpace(*githubMock) != "" {
		abs, aerr := filepath.Abs(*githubMock)
		if aerr != nil {
			fmt.Fprintf(os.Stderr, "pr: resolve github mock file: %v\n", aerr)
			return 1
		}
		if _, merr := github.LoadMock(abs); merr != nil {
			fmt.Fprintf(os.Stderr, "pr: %v\n", merr)
			return 1
		}
	}
	eng, err := baseEngineFor()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr: %v\n", err)
		return 1
	}
	resolved, err := state.ResolveWorkflowRef(eng.VarRoot, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr: %v\n", err)
		return 1
	}
	if *approve {
		stored, lerr := state.NewStore(eng.VarRoot, resolved).Load()
		if lerr != nil {
			fmt.Fprintf(os.Stderr, "pr: %v\n", lerr)
			return 1
		}
		client, cerr := pullRequestClientFor(*githubMock, stored)
		if cerr != nil {
			fmt.Fprintf(os.Stderr, "pr: %v\n", cerr)
			return 1
		}
		eng.Pulls = client
	}
	ctx, cancel := signalContext()
	defer cancel()
	outcome, err := eng.PullRequest(ctx, resolved, workflow.PullRequestRequest{
		Repository:  repoRaw,
		BaseBranch:  baseBranch,
		HeadBranch:  headBranch,
		Title:       *title,
		Approve:     *approve,
		SubjectHash: subjectHash,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr failed: %v\n", err)
		return 1
	}
	if outcome.Existing && outcome.PullRequest != nil {
		fmt.Printf("pr: workflow %s pull request #%d already linked: %s\n", outcome.WorkflowID, outcome.PullRequest.Number, outcome.PullRequest.URL)
		return 0
	}
	if !outcome.Approved {
		fmt.Printf("pr: workflow %s repository=%s base=%s head=%s title=%q diff=%s source_head=%s\n", outcome.WorkflowID, outcome.Repository, outcome.BaseBranch, outcome.HeadBranch, outcome.Title, outcome.DiffHash, outcome.SourceHead)
		fmt.Printf("pr: explicit approval required for the applied diff and target branch; subject=%s\n", outcome.SubjectHash)
		fmt.Printf("pr: rerun with: %s\n", pullRequestRerunCommand(outcome, *githubMock))
		return 0
	}
	if outcome.PullRequest == nil {
		fmt.Fprintf(os.Stderr, "pr: workflow %s returned no pull request\n", outcome.WorkflowID)
		return 1
	}
	fmt.Printf("pr: workflow %s created pull request #%d: %s (base=%s head=%s head_sha=%s)\n", outcome.WorkflowID, outcome.PullRequest.Number, outcome.PullRequest.URL, outcome.BaseBranch, outcome.HeadBranch, outcome.PullRequest.HeadSHA)
	return 0
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("._-/@:+=", r):
		default:
			safe = false
		}
		if !safe {
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func pullRequestRerunCommand(outcome *workflow.PullRequestOutcome, mockPath string) string {
	args := []string{
		"detent", "pr", outcome.WorkflowID,
		"--repository", outcome.Repository,
		"--base", outcome.BaseBranch,
		"--head", outcome.HeadBranch,
	}
	if outcome.Title != "" && outcome.Title != "Detent workflow "+outcome.WorkflowID {
		args = append(args, "--title", outcome.Title)
	}
	if strings.TrimSpace(mockPath) != "" {
		args = append(args, "--github-mock", strings.TrimSpace(mockPath))
	}
	args = append(args, "--approve", "--subject-hash", outcome.SubjectHash)
	for i := range args {
		args[i] = shellQuoteArg(args[i])
	}
	return strings.Join(args, " ")
}

func cmdPRStatus(args []string) int {
	fs := flag.NewFlagSet("pr-status", flag.ContinueOnError)
	repository := fs.String("repository", "", "GitHub repository owner/repo (must match the recorded pull request repository)")
	githubMock := fs.String("github-mock", "", "offline GitHub pull request mock file (optional; reuses linked issue mock)")
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id = args[0]
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "pr-status takes one workflow id or name")
		return 2
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: detent pr-status <workflow-id|name> [--repository <owner>/<repo>] [--github-mock <file>]")
		return 2
	}
	repoRaw := strings.TrimSpace(*repository)
	if repoRaw != "" {
		if _, err := github.ParseRepository(repoRaw); err != nil {
			fmt.Fprintf(os.Stderr, "pr-status: %v\n", err)
			return 2
		}
	}
	eng, err := baseEngineFor()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr-status: %v\n", err)
		return 1
	}
	resolved, err := state.ResolveWorkflowRef(eng.VarRoot, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr-status: %v\n", err)
		return 1
	}
	stored, err := state.NewStore(eng.VarRoot, resolved).Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr-status: %v\n", err)
		return 1
	}
	client, err := pullRequestClientFor(*githubMock, stored)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr-status: %v\n", err)
		return 1
	}
	eng.Pulls = client
	ctx, cancel := signalContext()
	defer cancel()
	observation, err := eng.PullRequestStatus(ctx, resolved, repoRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr-status failed: %v\n", err)
		return 1
	}
	data, err := json.MarshalIndent(observation, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr-status: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func cmdDecision(args []string, decision string) int {
	verb := "approve"
	if decision == state.DecisionRejected {
		verb = "reject"
	}
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	kind := fs.String("kind", "", "checkpoint type: design, plan, task, or release")
	revision := fs.Int("revision", 0, "plan revision")
	subject := fs.String("subject-hash", "", "checkpoint subject hash")
	task := fs.String("task", "", "pending task key (optional; validated when supplied)")
	token := fs.String("token", "", "one-time approval token from the pending checkpoint")
	feedback := fs.String("feedback", "", "decision feedback (required for reject)")
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id = args[0]
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "%s takes one workflow id or name\n", verb)
		return 2
	}
	if id == "" {
		fmt.Fprintf(os.Stderr, "%s: workflow id or name is required\n", verb)
		return 2
	}
	eng, err := baseEngineFor()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", verb, err)
		return 1
	}
	resolved, err := state.ResolveWorkflowRef(eng.VarRoot, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", verb, err)
		return 1
	}
	ctx, cancel := signalContext()
	defer cancel()
	st, err := eng.RecordDecision(ctx, workflow.DecisionRequest{
		WorkflowID:  resolved,
		Kind:        *kind,
		Task:        *task,
		Revision:    *revision,
		SubjectHash: *subject,
		Decision:    decision,
		Feedback:    *feedback,
		Token:       *token,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s failed: %v\n", verb, err)
		return 1
	}
	fmt.Printf("%s: workflow %s recorded %s for %s checkpoint (plan revision %d, subject %s); continue noninteractively with: detent resume %s\n", verb, st.ID, decision, *kind, *revision, *subject, st.ID)
	return 0
}

func cmdAnswer(args []string) int {
	fs := flag.NewFlagSet("answer", flag.ContinueOnError)
	revision := fs.Int("revision", 0, "plan revision")
	task := fs.String("task", "", "pending task key")
	round := fs.Int("round", 0, "clarification round")
	token := fs.String("token", "", "one-time clarification token from the pending checkpoint")
	var answers answerList
	fs.Var(&answers, "answer", "answer for a question identity: <question-id>=<answer> (repeatable)")
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id = args[0]
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "answer takes one workflow id or name")
		return 2
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "answer: workflow id or name is required")
		return 2
	}
	if *revision <= 0 || strings.TrimSpace(*task) == "" || *round <= 0 || strings.TrimSpace(*token) == "" || len(answers) == 0 {
		fmt.Fprintln(os.Stderr, "answer: --revision, --task, --round, --token, and at least one --answer are required")
		return 2
	}
	eng, err := baseEngineFor()
	if err != nil {
		fmt.Fprintf(os.Stderr, "answer: %v\n", err)
		return 1
	}
	resolved, err := state.ResolveWorkflowRef(eng.VarRoot, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "answer: %v\n", err)
		return 1
	}
	ctx, cancel := signalContext()
	defer cancel()
	st, err := eng.AnswerClarification(ctx, workflow.AnswerRequest{
		WorkflowID: resolved,
		Task:       *task,
		Revision:   *revision,
		Round:      *round,
		Token:      *token,
		Answers:    answers,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "answer failed: %v\n", err)
		return 1
	}
	fmt.Printf("answer: workflow %s recorded clarification answers (plan revision %d, round %d); continue noninteractively with: detent resume %s\n", st.ID, *revision, *round, st.ID)
	return 0
}

func reportOutcome(st *state.State, err error, verb string) int {
	if err != nil {
		var awe *workflow.AwaitingHumanError
		switch {
		case errors.As(err, &awe):
			if st != nil {
				fmt.Printf("%s: workflow %s status=%s\n", verb, st.ID, st.Status)
			}
			fmt.Println(awe.Error())
			return 0
		case errors.Is(err, workflow.ErrStopped):
			if st != nil {
				fmt.Printf("%s: workflow %s status=%s\n", verb, st.ID, st.Status)
				fmt.Printf("Workflow %s stopped safely. Run this exact command in a terminal to continue: detent resume %s\n", st.ID, st.ID)
			}
			return 0
		default:
			if st != nil {
				fmt.Printf("%s: workflow %s status=%s\n", verb, st.ID, st.Status)
			}
			fmt.Fprintf(os.Stderr, "%s failed: %v\n", verb, err)
			if st != nil {
				prefix := fmt.Sprintf("Recovery: inspect with `detent timeline %s` and `detent status %s`", st.ID, st.ID)
				switch st.Status {
				case state.StatusFailed:
					if reason := workflow.RecoveryBlocker(st); reason != nil {
						fmt.Fprintf(os.Stderr, "%s; %v.\n", prefix, reason)
					} else {
						fmt.Fprintf(os.Stderr, "%s; continue with `detent resume %s`.\n", prefix, st.ID)
					}
				case state.StatusCompleted:
					fmt.Fprintf(os.Stderr, "%s.\n", prefix)
				default:
					fmt.Fprintf(os.Stderr, "%s; continue with `detent resume %s`.\n", prefix, st.ID)
				}
			}
			return 1
		}
	}
	if st == nil {
		fmt.Printf("%s: completed\n", verb)
		return 0
	}
	fmt.Printf("%s: workflow %s status=%s plan_revision=%d\n", verb, st.ID, st.Status, st.PlanRevision)
	if st.Status == state.StatusCompleted {
		fmt.Printf("Review the result and run: detent apply %s\n", st.ID)
	}
	return 0
}

func cmdApply(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: detent apply <workflow-id|name>")
		return 2
	}
	eng, err := baseEngineFor()
	if err != nil {
		fmt.Fprintf(os.Stderr, "apply: %v\n", err)
		return 1
	}
	id, err := state.ResolveWorkflowRef(eng.VarRoot, args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "apply: %v\n", err)
		return 1
	}
	st, err := eng.Apply(id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "apply failed: %v\n", err)
		return 1
	}
	fmt.Printf("applied workflow %s to the repository (diff not committed); status=%s revision=%d\n", st.ID, st.Status, st.PlanRevision)
	return 0
}

func cmdList(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "list takes no arguments")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "list: %v\n", err)
		return 1
	}
	infos, err := state.ListWorkflows(filepath.Join(root, "var"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "list: %v\n", err)
		return 1
	}
	data, err := json.MarshalIndent(infos, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "list: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func cmdStatus(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: detent status <workflow-id|name>")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "status: %v\n", err)
		return 1
	}
	varRoot := filepath.Join(root, "var")
	id, err := state.ResolveWorkflowRef(varRoot, args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "status: %v\n", err)
		return 1
	}
	store := state.NewStore(varRoot, id)
	st, err := store.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "status: %v\n", err)
		return 1
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "status: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func cmdMetrics(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "metrics takes no arguments")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "metrics: %v\n", err)
		return 1
	}
	events, err := state.ScanWorkflowEvents(filepath.Join(root, "var"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "metrics: %v\n", err)
		return 1
	}
	m := state.ComputeMetrics(events)
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "metrics: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func cmdTimeline(args []string) int {
	fs := flag.NewFlagSet("timeline", flag.ContinueOnError)
	task := fs.String("task", "", "only this task's events")
	ref := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		ref, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if ref == "" && fs.NArg() == 1 {
		ref = fs.Arg(0)
	} else if fs.NArg() != 0 {
		ref = ""
	}
	if ref == "" {
		fmt.Fprintln(os.Stderr, "usage: detent timeline <workflow-id|name> [--task <key>]")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "timeline: %v\n", err)
		return 1
	}
	varRoot := filepath.Join(root, "var")
	id, err := state.ResolveWorkflowRef(varRoot, ref)
	if err != nil {
		fmt.Fprintf(os.Stderr, "timeline: %v\n", err)
		return 1
	}
	events, err := state.ReadEvents(filepath.Join(varRoot, "workflows", id, "events.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "timeline: %v\n", err)
		return 1
	}
	redact := func(s string) string { return provider.RedactSecrets(s) }
	data, err := json.MarshalIndent(state.Timeline(events, *task, redact), "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "timeline: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func cmdReport(args []string) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	format := fs.String("format", "markdown", "markdown or json")
	ref := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		ref, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if ref == "" && fs.NArg() == 1 {
		ref = fs.Arg(0)
	} else if fs.NArg() != 0 {
		ref = ""
	}
	if ref == "" || (*format != "markdown" && *format != "json") {
		fmt.Fprintln(os.Stderr, "usage: detent report <workflow-id|name> [--format markdown|json]")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 1
	}
	varRoot := filepath.Join(root, "var")
	id, err := state.ResolveWorkflowRef(varRoot, ref)
	if err != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 1
	}
	st, err := state.NewStore(varRoot, id).Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 1
	}
	events, err := state.ReadEvents(filepath.Join(varRoot, "workflows", id, "events.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 1
	}
	rep := state.BuildReport(st, events, provider.RedactAll)
	if *format == "markdown" {
		fmt.Print(state.RenderMarkdown(rep))
		return 0
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func cmdGraph(args []string) int {
	fs := flag.NewFlagSet("graph", flag.ContinueOnError)
	format := fs.String("format", "mermaid", "mermaid or json")
	ref := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		ref, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if ref == "" && fs.NArg() == 1 {
		ref = fs.Arg(0)
	} else if fs.NArg() != 0 {
		ref = ""
	}
	if ref == "" || (*format != "mermaid" && *format != "json") {
		fmt.Fprintln(os.Stderr, "usage: detent graph <workflow-id|name> [--format mermaid|json]")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "graph: %v\n", err)
		return 1
	}
	varRoot := filepath.Join(root, "var")
	id, err := state.ResolveWorkflowRef(varRoot, ref)
	if err != nil {
		fmt.Fprintf(os.Stderr, "graph: %v\n", err)
		return 1
	}
	st, err := state.NewStore(varRoot, id).Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "graph: %v\n", err)
		return 1
	}
	g := state.BuildGraph(st, provider.RedactAll)
	if *format == "mermaid" {
		fmt.Print(state.RenderGraphMermaid(g))
		return 0
	}
	data, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "graph: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}
