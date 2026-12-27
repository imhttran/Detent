# Requirements and Architecture

Detent is a standalone, lightweight agentic software-engineering workflow orchestrator. It orchestrates **external target repositories** while keeping deterministic control of scheduling, approvals, verification, policy, state, recovery, and metrics in Go. Decisions and trade-offs are in [DECISIONS.md](DECISIONS.md); roadmap items are in [PLAN.md](PLAN.md).

## 1. Goals and non-goals

Goals:

- Turn a requirement into a reviewable engineering outcome through a fixed lifecycle of requirements, optional brownfield impact analysis, architecture, planning, scoped implementation, testing, documentation, review, and release readiness.
- Keep agents out of governance: they reason, design, plan, implement, review, and document; Detent owns all gates and state transitions.
- Remain target-agnostic: target verification commands, report paths, authorized write scopes, protected paths, and brownfield paths come from the target repository's `detent.json`.
- Work locally with the Go standard library, local files, Git, and Claude Code; require no database, queue, service, dashboard, authentication layer, or external orchestration platform.
- Preserve deny-by-default security boundaries: provider tool restrictions, allowlisted provider environments, secret redaction, isolated workspace copies, write-scope and protected-path checks, and sandboxed verification.

Non-goals:

- Target business implementations or hardcoded target verification commands.
- Custom LLM conversation loops, tool dispatchers, MCP servers, or shell tools for provider tasks.
- Hosted approval services, enterprise RBAC/SSO, HTTP APIs/dashboards, distributed execution, Docker/Kubernetes, or persistence beyond local files.
- Replacing the target repository's own build/test tooling.

## 2. Functional requirements

### FR-1 Workflow lifecycle and task graph

- Seed tasks are `requirements`, optional `impact` for brownfield work, `architecture`, and `planning`.
- Planning returns a task graph validated before approval or mutation: valid canonical skills, unique task keys with no seed collisions, acyclic dependencies, required lifecycle coverage (`implementation`, `testing`, `documentation`, `review`, `release`), at least one mutating implementation, exactly one read-only release task that transitively depends on every other planned task, valid retry budgets (1–3), valid write scopes, scopes within operator-authorized write scopes, satisfied configured planning constraints, and verification handoffs (testing tasks transitively depend on every implementation task; review tasks transitively depend on every mutating and testing task). Planning instructions require existing tests, fixtures, and required compilation dependencies to be included in task write scopes when needed; infeasible scope/gate combinations are rejected and scopes are never broadened automatically.
- Dependency-ready read-only tasks execute in batches of at most two; any ready mutating, `high_impact`, or approval-requiring task runs exclusively so parallel batches never create competing pending approval checkpoints. Batch results synchronize before dependency advancement.
- Each provider task runs in a fresh context and returns strict JSON matching the skill result contract.

### FR-2 Target configuration

A target repository provides `detent.json` at its root with strict JSON validation:

- `verification`: required `verify` (per mutating task) and `verify_all` (release gate) argv arrays; optional `format`, `warm` (default `verify_all`), `baseline` (default `verify`), and `infrastructure_patterns`. Commands are executed directly without a shell. All run under the verification sandbox except `warm`, which runs unsandboxed on the unmodified workspace before any provider task.
- `reports`: workspace-relative report paths included in release evidence.
- `authorized_write_scopes`: required non-empty repository-relative scope list bounding every planned write scope and changed file.
- `protected_paths`: additional paths protected from agent edits on top of the built-in protected set.
- `brownfield_paths`: existing paths that trigger optional impact analysis, together with brownfield request wording.
- `planning_constraints`: optional write-scope couplings with `name`, `when_writing`, and `requires` repository-relative path lists (trailing `/` means a directory). A mutating task whose write scope touches `when_writing` must cover every `requires` path in the same write scope; each required path must be writable within `authorized_write_scopes` and non-protected, and plans are rejected rather than expanded when a constraint is unmet.

The target repository is the current working directory; runtime state lives in its gitignored `var/`. Detent skills are loaded from the Detent checkout (`DETENT_HOME` or executable ancestors), not from the target repository. Configured command executables use the workflow's resolution rules: a relative path containing `/` must remain inside the workspace, a bare name resolves on the cache-isolated workflow PATH, and an absolute path is used as given.

### FR-3 Providers

- Claude Code is the single noninteractive `-p` harness for real provider tasks; every task runs in a fresh context with strict JSON schema output, restricted tools, no shell/MCP, allowlisted environment, and redacted output.
- Provider identity is independent of execution role: `claude` or `ollama` may be bound to either primary or fallback. Native `claude` uses `claude --model <model>` with the existing subscription login and no Anthropic API key; `ollama` uses `ollama launch claude --model <model> --yes -- <same Claude Code flags>` with isolated temporary HOME/Claude configuration and existing Ollama authentication. Authentication and environment isolation follow provider identity, not role.
- Lifecycle `review` tasks can use a separately configured reviewer provider identity and model (`DETENT_REVIEWER_PROVIDER`/`DETENT_REVIEWER_MODEL` or CLI overrides) resolved with the same precedence and validated at the trust boundary; reviews remain read-only and reuse provider identity, binary resolution, authentication, and environment isolation. Reviewer settings unset keep primary review routing and label the review not independent (same-model review). Configured reviewer bindings persist with workflow state (with a configured flag) and are reused on resume; a review is independent only when its effective binding differs from the primary binding, the enabled fallback binding, and every non-review task's effective binding. Invalid or partial reviewer settings fail validation, and configured reviewers require a current passing `reviewer`-profile preflight record. Reviewer failures fail the review gate closed; review tasks never fall back to the implementation primary or fallback provider and have no reviewer-specific fallback configuration.
- Operators can define optional validated named provider profiles and explicit task/skill routing overrides through JSON-valued `DETENT_PROVIDER_PROFILES`, `DETENT_SKILL_OVERRIDES`, and `DETENT_TASK_OVERRIDES` in process environment or the trusted `.env`. Profiles bind only a validated provider identity and model (no commands, binaries, or extra arguments), and overrides reference validated profile names for primary and/or fallback attempts. Routing precedence is task override > skill override > role default (other skills default to primary; review defaults to the configured reviewer profile when set); omitted fields retain lower-precedence values. Review tasks are never fallback-eligible, and a task override that selects fallback for a review task fails the workflow closed. Effective profiles and overrides persist in workflow state and are reused on resume; later configuration changes do not alter a started workflow, and invalid persisted routing fails resume closed. Real runs require current passing preflight records for explicitly referenced override profiles (missing explicit fallback profiles fail closed; a missing default fallback record disables fallback as before), and events/metrics record the resolved profile, provider identity, and model plus fallback `from`/`to` profiles.
- Built-in defaults: primary `ollama` / `deepseek-v4.1-flash:1214-cloud`; fallback `claude` / `sonnet`; fallback enabled; reviewer unset. Configuration precedence: explicit CLI options > process `DETENT_*` environment > operator-controlled `.env` in the trusted Detent configuration directory > legacy `ORCHESTRATOR_*` environment > built-in defaults. `.env` is parsed as data (never executed), ignored keys are never forwarded, and the target repository or workspace never supplies it. The trusted config directory must be absolute and must not resolve inside the target repository or `var/` state tree (except an auto-discovered Detent home equal to the checkout root for self-checkout); `.env` symlinks/non-regular files are rejected. When any legacy setting is the effective source, unspecified role values use the original legacy defaults (primary `claude`/`sonnet`, fallback `ollama`/`deepseek-v4.1-flash:1214-cloud`), while explicit higher-precedence values still win per field. Provider cooldown bounds resolve with the same precedence: `DETENT_MAX_COOLDOWN` (default `2m`) caps retry-after/reset waits and `DETENT_QUOTA_COOLDOWN` (default `30s`) supplies the default for quota errors without hints (clamped to the max).
- Provider names, models, and binaries are validated before dispatch; binary paths containing a separator must be absolute and outside target/state trees. Effective role bindings, named profiles, task/skill routing overrides, and the configured fallback flag are persisted with workflow state and reused on resume; a scheduled fallback cannot dispatch without fallback enabled and a current passing fallback preflight. Every attempt records its resolved profile, provider identity, and model in events/state; review attempts record `review_independent`, duration, and outcome, and metrics aggregate attempts by origin, provider, model, and profile plus reviewer attempts, outcomes, and duration.
- Mock: deterministic scripted provider for tests and dry runs, labeled `MOCK`; injected faults are labeled `CONTROLLED_FAULT`.
- `preflight` fails closed and keys records by profile, provider identity, CLI version, model, arguments, and sandbox profile digest. A missing/stale primary record refuses real runs; a configured reviewer also requires its own current passing reviewer-profile record; fallback is disabled when configured off, its provider CLI is unavailable, or no passing fallback record exists.
- `make install-config` idempotently creates a gitignored local `.env` from tracked `.env.example` (mode `0600`) without overwriting an existing file or modifying global shell configuration.

### FR-4 Approvals and clarifications

- Approval checkpoints follow an operator-selected policy validated before execution and persisted with the workflow, every approval decision, and start/resume/approval events: `strict` requires a human decision at design, plan, every task, and release checkpoints (disabling D19 task reuse and empty-diff skips); `standard` (default) requires human design, plan, high-impact task, and release approvals; `bounded_autonomous` auto-approves read-only design and plan checkpoints bound to the same revision and subject hash while keeping high-impact task and release approvals human-required.
- Decisions bind to workflow ID, plan revision, checkpoint kind, subject hash, and task where present, and record the workflow approval policy; stale, duplicate, mismatched, or unauthorized approvals are rejected under every policy.
- A `task` approval may be reused across plan revisions only for the same task and identical subject hash after a prior approval, recorded as a new engine-actor approval at the current revision; an empty-diff high-impact mutating task skips its task checkpoint. Design, plan, and release approvals are never reused or skipped (D19). Reuse and empty-diff skips apply to `standard` and `bounded_autonomous`; `strict` requires fresh human decisions.
- Policy profiles never bypass write-scope, authorized-scope, protected-path, secret, read-only integrity, stale-approval, or `apply` authorization gates; high-impact task and release approvals remain mandatory human boundaries in every profile (D22).
- Interactive decisions use a TTY prompt. Noninteractive `approve`/`reject` and clarification `answer` require the pending checkpoint's per-checkpoint operator token, stored only in engine state and never exposed to provider environments or prompts.
- Any result with `open_questions` creates a clarification checkpoint, blocks dependent work, rolls back mutating edits, does not consume an attempt, and permits at most two rounds per task per revision. Answers are submitted through the TTY prompt or noninteractively with `answer`, bound to workflow, revision, task, round, and per-question identity; answers map to the pending question order, record the human actor, and stale, duplicate, mismatched, or unauthorized submissions are rejected without changing state.

### FR-5 Policy and security

- Workspace creation copies non-ignored files listed by `git ls-files -co --exclude-standard`, preserves modes and symlinks, and keeps the Git directory outside the workspace copy.
- Changed paths are checked for protected paths, declared write scope, authorized write scope, read-only integrity, and secret-like added lines before verification or execution. New ignore rules and nested Git repositories fail closed, and only the checked index is committed.
- Each workflow records an owned immutable source baseline manifest (`var/workflows/<id>/baseline.json`) with its baseline identity and workspace commit. Source changes are checked around workspace creation, during mutating verification, and before `apply`: unrelated changes outside the workflow's changed paths and protected paths are allowed and recorded, while overlapping or protected changes fail closed.
- Provider subprocesses use allowlisted environments; outputs and errors are redacted for secrets and token-shaped values.
- Verification commands run under `/usr/bin/sandbox-exec` on macOS with a cleared cache-isolated environment, process-group cancellation, timeout, and targeted denials for network, keychain, Apple events, Ollama port, reads under `/Users`/`/Volumes`, and writes outside workspace/cache/temp.

### FR-6 Verification and release

- Before warm-up, baseline, or any provider dispatch, `run` and `resume` run an infrastructure preflight against the actual workflow workspace and verification configuration: workspace, cache, and temp paths; every configured command executable with the workflow's workspace-relative and PATH resolution; the verification sandbox profile; writable workspace, cache, temp, and tool cache directories under the sandbox; and denial of writes outside them. An invalid verification configuration, missing toolchain, workspace path failure, or sandbox failure stops as an infrastructure failure before provider dispatch and is never retried or passed to fallback.
- Every mutating task runs configured `format` (if any), policy checks, configured `verify`, and baseline source-conflict checks; failures roll back and feed retry/fallback logic.
- Read-only tasks are verified to leave the workspace clean.
- Release runs configured `verify_all`, then requires human approval of the cumulative diff hash.
- `apply` checks completed status, release approval binding, clean workspace, and baseline source conflicts before applying the cumulative diff with `git apply`; unrelated source changes are allowed when the patch applies cleanly, while overlapping/protected changes or patch conflicts reject apply and require a fresh workflow and review. Apply uses non-blocking per-path locks for its changed paths rather than a repository-wide lock, and never commits.

### FR-7 Retry, fallback, rollback, replanning, and recovery

- Per-task attempts are bounded (1–3, default 2) with corrective feedback. Provider failures are classified as quota (429/rate-limit/usage-limit), availability (transient 5xx/network/timeout), or task failures (invalid output, verification, result, policy); retry, fallback, `task_failed`, and `provider_cooldown` events record the classification.
- Deterministic failures retry primary only; policy/permission failures fail immediately; infrastructure failures—including pre-dispatch preflight, warm-up, and baseline failures—fail without retry/fallback.
- Only timeout/unavailable/quota failures are fallback-eligible after primary attempts are exhausted and fallback is enabled. Provider retry-after/reset hints are respected with a bounded cooldown (`DETENT_MAX_COOLDOWN`, default 2m; `DETENT_QUOTA_COOLDOWN`, default 30s when a quota error has no hint), persisted in workflow state and shared across concurrent tasks; cooldown expiry returns dispatch to the profile, and when the requested reset exceeds the bound, eligible configured fallback can run before remaining primary attempts without increasing attempt budgets. Review tasks never use fallback: reviewer invalid configuration, unavailable providers, timeouts, invalid output, and other reviewer failures fail the review gate closed.
- Mutating failures, policy violations, verification failures, rejected/stale approvals, and graceful stops restore the last workspace checkpoint.
- Review `CHANGES_REQUIRED` or changed upstream artifact digests trigger at most one replan (two plan revisions total) with fresh approval. A rejecting review may name affected tasks so that completed, unaffected mutating tasks with unchanged inputs and valid approvals are reused (D26). Follow-up reviews after remediation or replanning use the same configured reviewer binding as the initial review.
- `SIGINT`/`SIGTERM` stop process groups, restore attempt budgets for in-flight tasks, persist stopped state, and allow resume. Failed workflows resume only with pending-free, recoverable failed tasks that have remaining budget.

### FR-8 State, audit, and metrics

- Atomic `state.json`, append-only `events.jsonl` with monotonic sequence numbers, hashed artifacts, and redacted provider raw outputs under `var/workflows/<id>/`.
- Workflows may carry an optional human-readable display name (`run --name`). Names are validated as trimmed UTF-8 labels of at most 80 characters without control, formatting, line, or paragraph separator characters; duplicates are allowed, and the immutable unique ID remains the identity and path component. Names are exposed by `detent list`, `detent status`, and event-derived `metrics`; commands accepting `<workflow-id|name>` resolve an exact ID first, then a unique exact name, and fail with the matching IDs on ambiguity. Legacy records without a name remain readable and resolvable by ID.
- `detent status <workflow-id|name>` prints persisted state JSON; `detent list` prints persisted workflow summaries; `detent metrics` derives reliability metrics from all event logs, including reviewer attempts by origin, provider, and model, reviewer outcomes, and total reviewer duration, plus per-origin attempt outcomes, provider latency distributions, and recovery rates by provider, model, profile, and skill. It also reports operator wait for approvals and clarifications separately from provider and verification time, and derives observed task concurrency from plan and execution events: closed task intervals ending at per-attempt execution boundaries captured before the batch barrier, wall-clock overlap, peak concurrency, and clearly labeled estimates of critical path, potential parallelism, and savings (abandoned attempts without an end boundary remain open/unmeasurable across crash resume). `detent timeline <workflow-id|name>` prints one workflow's events in sequence order with plan revision and origin, optionally filtered by task, exposing only allowlisted, redacted details.
- Workflows started with an explicit GitHub issue record the linked repository, issue number, canonical URL, publish authorization, and offline mock path (when used) in state and emit an `issue_linked` event; authorized issue updates are recorded as `issue_update` events and `issue_updates` state entries.
- Workflows delivered as pull requests record the repository, number, canonical URL, base/head branches, base/head commit SHAs, approval subject hash, title, attempts, and last redacted error in `pull_request` state and emit `pull_request` events; `detent pr-status` reports live pull request, CI, and review observations without mutating state.
- Audit guarantees are local traceability, not WORM, RBAC, or distributed immutability.

### FR-9 Skills and operations

- Canonical lifecycle skills and contract live in `.agents/skills/`; `.claude/skills/<name>` are relative symlinks; `CLAUDE.md` imports `AGENTS.md`.
- The canonical skill tree is validated in `make verify-skills` and before provider dispatch in `run`, `resume`, and `preflight`: required skill metadata, `disable-model-invocation: true` for operator skills and no manual-only marker on lifecycle skills, shared `CONTRACT.md` coverage of every declared skill, regular non-symlink skill files, exact relative `.claude/skills/<name>` symlinks resolving to canonical `.agents/skills/<name>`, rejection of undeclared entries that could shadow canonical discovery, and required regular non-empty `AGENTS.md` with `CLAUDE.md` importing it. Missing or incompatible skills are reported together with actionable remediation. Claude Code, Ollama-backed Claude Code, and AGENTS.md-compatible discovery consume the same canonical content without modifying global `~/.claude` or `~/.ollama` configuration, and skill-root discovery precedence is `DETENT_HOME`, then executable ancestors, never the target working directory.
- Operator skills are manually invoked skills under `.agents/skills/` (currently the read-only `skill-review` utility and the `project-pickup` workflow) and set `disable-model-invocation: true` so agent harnesses do not select them automatically. Detent's planner, result validator, JSON schema, and automatic scheduling accept only the eight lifecycle skills; Detent never dispatches operator skills automatically; an operator-created external schedule may run `project-pickup` (D24). `project-pickup` selects, claims, implements, verifies, and opens a pull request for one eligible GitHub Project issue without adding engine or scheduler behavior.
- Makefile provides build, run, format, lint, test, race, coverage, race-coverage, verify, clean, install-hooks, install-skills, verify-skills, test-scripts, setup, preflight, and smoke targets.
- Git hooks are repository-local; pre-commit is staged-index-only and non-mutating; pre-push runs `make verify` and, on macOS, `make verify-macos`, with narrow fail-closed fast paths for deletion-only branch pushes and changes limited to `.githooks/pre-push` or `scripts/pre-push.test.sh` (shell syntax checks and `make test-scripts`).
- CI verifies the standalone Go module on Ubuntu for every pull request without provider credentials; macOS CI runs on demand and for release tags, and macOS verification of the final pull request head is run locally before merge outside the pre-push allowlist.

### FR-10 GitHub issue integration

- `detent run --issue <owner>/<repo>#<number>` (or canonical `https://github.com/<owner>/<repo>/issues/<number>`) resolves an explicit repository and issue identifier before any workflow state, workspace, or provider work; invalid references, missing credentials, or API failures fail closed with actionable errors and no partial state. `--request` and `--issue` are mutually exclusive.
- Issue title and body are treated as untrusted external requirement text: sanitized (control and formatting characters removed), bounded, and explicitly framed in the workflow request and prompts. Issue text never selects API targets, commands, or policy and cannot authorize publication.
- Authentication is least-privilege: a GitHub token resolves from process `DETENT_GITHUB_TOKEN`, trusted `.env` `DETENT_GITHUB_TOKEN`, `GH_TOKEN`, then `GITHUB_TOKEN`. Issue input and comments need Issues read (plus Issues write for `--issue-publish`); pull request delivery needs Contents and Pull requests write, and status observation needs read access to Pull requests, checks, and commit statuses. The REST client uses only HTTPS `api.github.com`, refuses redirects, bounds responses, and only reads the linked issue and its comments and creates comments on that same issue in issue mode; tokens are never persisted, logged, prompted, or forwarded to providers.
- `--issue-publish` persists operator authorization and publishes generic, idempotent progress (started, awaiting human, stopped) and result (completed, failed) comments to the linked issue only. Comment bodies contain workflow identity, status, plan revision, and generic stage text — never issue content, diffs, artifacts, provider output, or secrets. Duplicate invocation is deduplicated by persisted update key and hidden marker; failed updates are recorded redacted and retried on the next matching invocation without failing the workflow; `detent publish <workflow-id|name>` retries the recorded result comment of a completed or failed workflow without running tasks; no other issue is modified.
- `--github-mock <file>` provides a deterministic offline mock for issue input, updates, and pull request lifecycle operations with no token or network access. Resume reuses the persisted issue link and mock path.

### FR-11 GitHub pull request lifecycle

- `detent apply` records the applied diff hash, source baseline identity, applied source fingerprint, and source HEAD commit. `detent pr <workflow-id|name> --base <branch> [--head <branch>] [--repository <owner>/<repo>] [--title <title>]` requires a completed, applied workflow whose workspace diff matches its release approval and whose repository source HEAD, fingerprint, and changed-path baseline still match the applied record. Preview prints the resolved repository, branches, title, applied diff hash, source HEAD, and approval subject hash without mutating state or calling GitHub.
- Pull request creation requires explicit operator approval (`--approve --subject-hash <hash>`) whose subject hash binds the applied diff hash, repository, base branch, head branch, and applied source HEAD; the recorded human `pull_request` approval binds the workflow ID and plan revision. This post-apply operator command does not use a pending workflow checkpoint token. Stale, mismatched, rejected, or conflicting inputs fail closed; a recorded approval is reused for retries of the same subject and never duplicated. The repository resolves from `--repository`, then a configured credential-free GitHub `origin` remote (failing closed if an origin remote is configured but not a credential-free GitHub URL), or the linked issue repository when no origin remote is configured; the head branch defaults to `detent/<workflow-id>` and must differ from the base branch.
- Delivery uses the least-privilege GitHub REST client to verify the remote base branch still points to the applied source baseline, create a commit containing exactly the approved workspace file changes on top of that baseline, create a new head branch ref (never updating or force-pushing an existing branch), and open a non-draft pull request. It refuses an unrelated existing open pull request for the head/base pair, adopts or reconciles marker-matching pull requests after ambiguous responses, persists pending/failed delivery state and retries safely, and never merges or enables auto-merge. The generated commit message and PR body associate the workflow and linked issue URL without issue text, diffs, artifacts, provider output, or secrets.
- `detent pr-status <workflow-id|name>` reports the observed pull request state, draft/merged flags, mergeability, check runs, latest commit status per context, reviews without bodies, and review-state counts; it never claims unobserved checks passed. Missing or denied token permissions fail closed with redacted actionable errors. `--github-mock <file>` supports deterministic offline pull request fixtures and reuses a linked issue mock when omitted.

## 3. Architecture

```mermaid
flowchart LR
    OP([Operator]) --> CLI[detent CLI]
    CLI --> CFG[detent.json config]
    CLI --> ENG[workflow engine]
    ENG --> SKILLS[canonical lifecycle skills]
    ENG --> PROV[provider adapter]
    PROV --> CLAUDE[native Claude Code identity]
    PROV --> OLLAMA[Ollama-hosted Claude identity]
    PROV --> MOCK[mock provider]
    ENG --> WS[workspace copy + policy + sandbox]
    ENG --> STATE[state, events, artifacts, metrics]
    WS --> TARGET[(target repository)]
```

Package responsibilities:

- `cmd/detent`: CLI commands, config/skills discovery, operator flows, signals.
- `internal/config`: strict target config loading and validation.
- `internal/workflow`: lifecycle, graph validation, scheduling, gates, approvals, recovery, prompts, verifier. The engine is split by responsibility: `lifecycle.go` (run/resume and scheduling), `attempt.go` (attempt execution and fault injection), `result.go` (result gating, verification, failure handling, replanning), `checkpoint.go` (approvals, clarifications, recovery, stop), `clarification.go` (noninteractive clarification answer submission).
- `internal/github`: least-privilege GitHub Issues and pull request REST client, trusted token resolution, explicit issue/repository/branch validation, and deterministic offline mock.
- `internal/provider`: Claude Code/Ollama/mock adapters, preflight, classification, redaction.
- `internal/workspace`: workspace copy, baseline snapshots, Git checkpoints/conflict-aware apply, policy, secret scan, sandbox/exec runner, probes.
- `internal/state`: atomic state, event log, artifacts, metrics.
- `internal/skill`: canonical lifecycle skill loading, strict result validation, JSON schema generation.

## 4. Risks and limitations

- `/usr/bin/sandbox-exec` is macOS-only and deprecated; non-macOS hosts cannot run real verification sandboxing.
- Workspace copies are not OS security boundaries; provider tool restrictions and preflight are part of the boundary.
- The sandbox allows by default with targeted denials; system files, shared temp directories, other loopback services, and ignored workspace paths have documented limits.
- Local state is not tamper-evident beyond local files; a per-workflow file lock and path-scoped apply locks enforce one writer per workflow and serialize overlapping applies per host, without a repository-wide lock.
- Target verification commands are trusted operator configuration; a target config can weaken its own verification if the operator configures weak commands.
- Real-provider execution depends on local CLIs, authentication, and quota; CI and deterministic tests use the mock provider and injected verifiers.
- GitHub integration is optional and operator-invoked: issue input/comments are limited to the linked issue, and pull request delivery is limited to the explicitly approved repository, base/head branches, and applied diff. It depends on operator-supplied token scope (Contents and Pull requests write for PR delivery) and GitHub API availability/rate limits, never force-pushes or auto-merges, and reports CI/review observations rather than branch-protection merge readiness. Publication failures are recorded rather than failing engineering work; issue text remains untrusted prompt input.
