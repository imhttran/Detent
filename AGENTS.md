# AGENTS.md

Single authoritative instruction source for coding agents working on Detent. `CLAUDE.md` contains only `@AGENTS.md`. Requirements and architecture: [docs/PRD.md](docs/PRD.md). Plan and roadmap: [docs/PLAN.md](docs/PLAN.md). Decisions: [docs/DECISIONS.md](docs/DECISIONS.md). Setup and commands: [README.md](README.md). Do not duplicate their contents here.

## 1. Project overview

- Detent is a standalone lightweight agentic workflow orchestrator: a Go standard-library CLI (`github.com/imhttran/Detent`, executable `detent`) that orchestrates external target repositories through deterministic lifecycle, approval, verification, policy, state, recovery, and metrics gates while Claude Code performs the engineering work.
- Layout: `cmd/detent` (CLI), `internal/{config,github,provider,skill,state,workflow,workspace}`, canonical skills in `.agents/skills/` with relative symlinks in `.claude/skills/`, scripts in `scripts/`, hooks in `.githooks/`, docs in `docs/`, examples in `examples/`.
- Deterministic Go code owns scheduling, state transitions, approvals, retry budgets, policy, verification, audit events, and metrics. Agents only reason, design, plan, implement, review, and document.
- Runtime state, workspaces, artifacts, provider outputs, and reports live under gitignored `var/` and `build/` and are never committed. Keep the tree free of build outputs, IDE files, runtime state, and temporary artifacts.
- Providers: Claude Code is the common noninteractive harness. Default primary is Ollama-hosted Claude (`ollama launch claude --model deepseek-v4.1-flash:1214-cloud`, existing Ollama authentication); default fallback is native Claude Code (`claude --model sonnet`, existing subscription login, no Anthropic API key). Provider identity (`claude` or `ollama`) is independent of primary/fallback role, may be selected for either role, and controls binary resolution, authentication, and environment isolation. Review tasks may use a separate reviewer binding, never fall back to the implementation provider, and are labeled not independent when no reviewer is configured. Setting precedence, `.env` rules, profiles, and routing overrides are specified in PRD FR-3. A deterministic mock covers tests/dry runs. No Codex CLI is required; global Claude/Ollama configuration is not modified.
- Optional GitHub integration (`run --issue`, `--issue-publish`, `--github-mock`, `detent pr`, `detent pr-status`) resolves one explicit issue as untrusted input, publishes only operator-authorized generic idempotent comments to that same issue, and delivers an applied workflow as a branch and pull request only after explicit operator approval bound to the applied diff and target branch; it never force-pushes or auto-merges. Tokens stay in trusted configuration and never reach providers; issue text remains untrusted input.
- Target repositories are configured by `detent.json` at their root: verification command argv arrays (`format`, `verify`, `verify_all`, optional `warm`, `baseline`, `infrastructure_patterns`), report paths, required `authorized_write_scopes`, optional extra `protected_paths`, `brownfield_paths`, and `planning_constraints` (write-scope couplings enforced during plan validation). Detent must remain target-agnostic and must not embed target business logic or hardcoded verification commands.

## 2. Go conventions

- Toolchain pinned in `go.mod` (verified locally with Go 1.27.5); standard library first; no third-party dependency without justification and approval.
- Layout: `internal/<feature>` with tests beside code. Introduce abstractions only where they provide measurable value (for example deterministic testing or provider substitution).
- Format with `make format` (or `gofmt`); do not hand-format. Comments explain non-obvious intent only. Validate input at trust boundaries (CLI/operator input, `detent.json`, agent JSON, process arguments) and fail with actionable errors. No unused code, commented-out code, or placeholders.
- Preserve deny-by-default execution policies. Verification commands come from explicit argv configuration and run without a shell under the sandbox; never replace restrictions with unrestricted shell execution. Preserve sandbox confinement, allowlisted provider environments, secret redaction, and policy/verification gates.

## 3. Lifecycle skills and independent review

- Canonical skills and shared rules live at `.agents/skills/<name>/SKILL.md` and `.agents/skills/CONTRACT.md`. Skills have two categories:
    - Lifecycle skills (the eight Detent-managed task skills): `requirements`, `architecture`, `planning`, `implementation`, `testing`, `review`, `documentation`, `release`. These are the only skills accepted by Detent's task planner and result validator; they use the lifecycle JSON result contract and are dispatched automatically through Detent's lifecycle and approval gates.
    - Operator skills (manually invoked skills; currently the read-only `skill-review` utility and the `project-pickup` workflow): stored under `.agents/skills/<name>/SKILL.md` with the same frontmatter and `disable-model-invocation: true` so agent harnesses do not select them automatically, invoked directly by an operator, never accepted by Detent's task planner or result validator, and never dispatched automatically by Detent; the one exception is an operator-created external schedule that runs `project-pickup` (D24). Their own output formats do not change the lifecycle JSON result contract. `project-pickup` selects, claims, implements, verifies, and submits one eligible GitHub Project issue through these workflows and adds no scheduler, polling, dispatcher, or engine change to Detent.
- `.claude/skills/<name>` are relative symlinks to canonical skill directories. Never duplicate skill content or add skills outside the declared lifecycle and operator sets. Read applicable skills first. `make install-skills` creates missing symlinks idempotently without overwriting conflicts; `make verify-skills` validates lifecycle and operator skills, required metadata, shared contract coverage, relative symlinks, `AGENTS.md`, and `CLAUDE.md` read-only. `run`, `resume`, and `preflight` validate the same canonical skill tree before provider dispatch and report missing or incompatible skills with remediation; undeclared entries in `.agents/skills` or `.claude/skills` that could shadow canonical discovery are rejected.
- EGM or another external reviewer is optional, read-only independent review; it is not a runtime dependency. Do not install, port, embed, or invoke EGM internals as part of Detent, and do not couple approvals to EGM. Each provider task runs in a fresh context; same-context review is self-review and never labeled independent. Report provenance honestly.
- Independent review termination, blocking criteria, follow-up scope, remediation budget, and review records follow D17 in `docs/DECISIONS.md`; do not restate them elsewhere.
- Material architectural changes require an independent review before release/merge. Record accepted trade-offs in `docs/DECISIONS.md`.

## 4. Testing and verification

- Use the root Makefile (`make help`). Fresh clone: `make install-hooks`, `make install-skills`, `make verify`.
- `make verify` is the complete local verification gate: skill/script validation, formatting checks, `go vet`, one combined `go test -race -coverprofile=build/coverage.out ./...` pass for automated tests, race detection, and coverage, plus build verification. `make verify-linux` runs the complete platform-independent gate and, on Linux, the real Landlock/seccomp sandbox integration tests. `make verify-macos` runs only macOS-specific checks (Darwin compilation, Seatbelt `sandbox-exec` integration, workspace/process/TTY behavior, and setup-script portability) and fails on non-macOS hosts. Ubuntu CI runs the complete `make verify-linux` gate for every pull request. macOS verification is mandatory before merge for changes outside the pre-push allowlist and runs locally: run `make verify-macos` against the final pull request head and record its commit SHA in the pull request; for an allowlist-only diff (`.githooks/pre-push`, `scripts/pre-push.test.sh`), record the targeted `make test-scripts` result instead (D15). GitHub-hosted macOS CI is on demand (`gh workflow run macos.yml --ref <branch>`) and for release tags only. Never disable tests, weaken or suppress `go vet`/race detection, skip verification gates outside the documented pre-push fast paths, or silently raise retry budgets. Fix root causes or report blockers.
- Deterministic tests must not require network access, provider credentials, or local machine state. Real-provider smoke tests are opt-in and read-only (`RUN_PROVIDER_SMOKE=1` or `make smoke`) and cover both primary and fallback profiles; never run them in CI. The standalone CLI example test uses the deterministic mock provider and the real platform verification sandbox (macOS Seatbelt or Linux Landlock) when supported; it skips only when the host sandbox is unsupported and must execute in `make verify-macos` (local gate; macOS CI is on demand and for release tags) and in Ubuntu CI where supported.
- Every behavior change needs automated tests. Concurrency tests use channels and `sync` primitives rather than arbitrary sleeps. Report what was actually run and observed; if something could not run, say why.
- `internal/workflow` tests and golden subtests run concurrently with `t.Parallel()`; keep each test's repositories, workspaces, and mutable fixtures isolated per test (for example with `t.TempDir()`), and keep tests that rely on process-wide state (`t.Setenv`, `t.Chdir`, shared mutable globals) serial.

## 5. Autonomous execution policy

- Prefer the simplest solution, the standard library, and existing patterns. Avoid new dependencies and speculative abstractions.
- Work autonomously end-to-end within the approved scope and make routine engineering decisions without asking. Stop only for genuine blockers, destructive operations, security-sensitive actions, scope changes, or workspace conflicts that cannot be resolved safely.
- Human approval and clarification checkpoints are owned by the operator: never fabricate or self-approve a decision. A supervising agent may submit an explicit operator approval, rejection, or clarification answer noninteractively only when the operator issued that decision, using the pending checkpoint's token; orchestrated worker agents have no approval channel, and clarifications remain operator-only.

## 6. Security and authorization boundaries

- Never commit or log secrets. Provider credentials stay in provider configuration. Provider subprocesses receive an allowlisted environment; outputs are redacted. Provider configuration (including `.env`) is resolved only from the trusted Detent configuration directory, never from the target repository or agent workspace; `.env` is treated as data and never sourced.
- Keep provider environments isolated: native Claude uses the existing subscription login (no API key, no Ollama credentials); Ollama identity uses isolated temporary configuration and never modifies global `~/.ollama` or Claude settings. GitHub tokens are least-privilege (Issues read, plus Issues write for `--issue-publish`, Contents/Pull requests write for `detent pr`, and Pull requests/checks/status read for `detent pr-status`), stay in trusted Detent configuration, are sent only to `https://api.github.com` over HTTPS with redirects refused, and are never persisted, logged, prompted, or passed to providers; issue title/body remain untrusted input, and PR delivery never force-pushes or merges.
- Fallback applies only to eligible provider failures after the primary attempt budget is exhausted; never use it to bypass approvals, security policy, verification failures, or retry budgets. Restore a mutating task checkpoint before retry or fallback.
- High-impact actions (destructive changes, scope expansion, security-sensitive or high-impact architecture changes, release/deployment) need a human approval checkpoint bound to workflow id, plan revision, checkpoint kind, and subject hash. Agents cannot approve their own restricted actions; orchestrated worker agents cannot submit operator decisions; stale or duplicate approvals are rejected.
- Target writes must stay inside declared write scopes and operator-authorized `authorized_write_scopes`, must not touch protected paths, must pass secret scanning, write-scope/authorized-scope checks, read-only integrity, and source-fingerprint checks. Out-of-scope or protected-path edits are policy violations, not approval candidates.
- A workspace copy, worktree, or lock is not an OS security boundary; retain provider tool/sandbox restrictions, workspace integrity checks, and policy gates. The verification sandbox is platform-specific (macOS Seatbelt; Linux Landlock ABI >= 4 with a seccomp socket filter on amd64/arm64) and has documented limits; unsupported platforms, kernels, and architectures fail closed.
- Do not add authentication, network exposure, external services, Docker, Kubernetes, queues, vector databases, dashboards, enterprise RBAC/SSO, or persistence beyond the local file design without explicit authorization.
- State audit guarantees accurately: local JSON/JSONL state and artifact hashes provide local audit/traceability, not WORM storage, RBAC, or distributed immutability.

## 7. Git and pull request workflow

- Conventional Commits: `type: short imperative summary`. Do not commit or create branches unless requested; do not force-push or rewrite published history; preserve existing user work and unrelated changes.
- Hooks: `make install-hooks` sets repository-local `core.hooksPath=.githooks` without modifying global Git configuration. Hook checks and the pre-push fast paths are defined in [docs/GIT-WORKFLOW.md](docs/GIT-WORKFLOW.md); never use `--no-verify`. Do not change branch protection or rulesets; report needed changes to the operator.
- Work in a dedicated branch, keep commits logical, open a pull request for review, allow configured CI and review workflows to run, and do not merge automatically unless the operator requests it. Never push to a source or target repository unless explicitly requested.

## 8. Workspace and documentation

- Preserve user-owned changes and other agents' work. Never revert, overwrite, or restage changes you did not make; check `git status` and the target before editing. Touch only files your task needs. Stay inside this repository; do not modify global Git or agent configuration.
- Keep the tree free of build outputs, IDE files, runtime state, and temporary artifacts. Implemented orchestration workspaces must isolate agent edits from the main tree until approved `apply`.
- Update existing documents; do not create task-specific evidence documents, redundant PRDs, plans, architecture, or traceability documents. Keep authoritative docs consolidated as `docs/PRD.md`, `docs/PLAN.md`, and `docs/DECISIONS.md` plus `README.md` and `AGENTS.md`.
- Never invent command output, test results, versions, model identity, provider execution, or evidence. Label mock and controlled-fault execution as such; distinguish implemented, partial, and planned capabilities.

## 9. Git and Workspace Governance

- Follow [Git Workflow](docs/GIT-WORKFLOW.md) before making repository changes; it defines the canonical development worktree location and the separation from Detent-managed runtime workspaces.
- Never implement or commit directly on `main`.
- Create a dedicated branch for each issue.
- Use isolated Git worktrees for automated and concurrent agent execution, following the canonical development worktree location policy in [docs/GIT-WORKFLOW.md](docs/GIT-WORKFLOW.md) and reusing existing worktrees when resuming a task.
- Preserve existing user changes, active worktrees, and nonconforming worktrees.
- Open a pull request for all changes.
- Do not bypass required verification or approval gates.
- Do not merge without explicit authorization.

The referenced Git workflow is mandatory.
