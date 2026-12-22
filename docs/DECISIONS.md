# Decisions

Architectural and policy decisions for Detent. Requirements and architecture are in [PRD](PRD.md); plan and roadmap are in [PLAN](PLAN.md).

| ID  | Decision                                                                                  | Status                                                       |
| --- | ----------------------------------------------------------------------------------------- | ------------------------------------------------------------ |
| D1  | Single Go standard-library CLI (`github.com/imhttran/Detent`, executable `detent`)        | Accepted (implemented)                                       |
| D2  | Target-agnostic `detent.json` configuration for external repositories                     | Accepted (implemented)                                       |
| D3  | Local JSON state, JSONL event log, hashed artifacts, event-derived metrics                | Accepted (implemented)                                       |
| D4  | CLI human approval and clarification checkpoints with per-checkpoint operator token       | Accepted (implemented; clarifications partially interactive) |
| D5  | Isolated Git-backed workspace copy for checkpoints, rollback, and approved apply          | Accepted (implemented)                                       |
| D6  | Role-independent Claude Code/Ollama provider identities and deterministic mock            | Accepted (implemented)                                       |
| D7  | Engine-owned deterministic verification and policy gates using configured argv commands   | Accepted (implemented)                                       |
| D8  | Bounded retries, eligible fallback, rollback, safe stop/resume, and controlled replanning | Accepted (implemented)                                       |
| D9  | Canonical lifecycle and operator skills; EGM external and optional                        | Accepted (implemented)                                       |
| D10 | Separate bundled skills location for orchestrating external targets                       | Accepted (implemented)                                       |
| D11 | macOS-only `sandbox-exec` verification sandbox with documented limits                     | Accepted (implemented)                                       |
| D12 | Deferred enhancements tracked as roadmap items, not implemented during migration          | Accepted                                                     |
| D13 | Workspace hardening against target and agent content                                      | Accepted (implemented)                                       |
| D14 | macOS verification runs locally; macOS CI is on demand and for releases                   | Accepted (implemented)                                       |
| D15 | Path-filtered pre-push fast path                                                          | Accepted (implemented)                                       |
| D16 | Skill-only GitHub Project pickup workflow (Phase 1)                                       | Accepted (implemented)                                       |
| D17 | Bounded independent review and remediation                                                | Accepted (implemented)                                       |
| D18 | Configurable independent review provider binding                                          | Accepted (implemented)                                       |
| D19 | Task approval reuse and empty-diff skip                                                   | Accepted (implemented)                                       |
| D20 | Isolated per-workflow source baselines and path-scoped apply concurrency                  | Accepted (implemented)                                       |

## D1: Single Go standard-library CLI

- **Context:** Detent needs deterministic orchestration with state, dependency graphs, gates, approvals, policy, audit, metrics, and recovery without unnecessary operational surface.
- **Decision:** Implement one cohesive Go executable using the standard library, organized into small internal packages (`config`, `workflow`, `provider`, `state`, `workspace`, `skill`). Operator interaction is CLI-based. No HTTP API, dashboard, framework, broker, database, or plugin system is implemented.
- **Rationale:** The standard library covers processes, contexts, JSON, files, and testing; a single CLI minimizes operational requirements and dependencies.
- **Consequences:** No third-party Go dependencies or `go.sum`. Abstractions are introduced only where they provide measurable value such as deterministic testing or provider substitution.

## D2: Target-agnostic `detent.json` configuration

- **Context:** A reusable orchestrator must not embed target business logic, hardcoded build commands, target report paths, or monorepo-specific scopes.
- **Decision:** The target repository root provides strict JSON `detent.json` with `verification` argv commands (`verify`, `verify_all`, optional `format`, `warm`, `baseline`, `infrastructure_patterns`), `reports`, required `authorized_write_scopes`, optional extra `protected_paths`, and `brownfield_paths`. Commands are executed directly without a shell. The target must be its Git top level and gitignore `var/`. Built-in protected paths always protect VCS/agent/hook/script/config/state paths and core project files; target-specific protection is additive. The target repository is the current working directory and runtime state lives under its `var/`.
- **Rationale:** Explicit argv configuration preserves deny-by-default execution and avoids shell injection while allowing Detent to orchestrate arbitrary repositories.
- **Consequences:** Weak target verification commands can weaken target outcomes; configuration is operator-trusted. Changing verification commands no longer requires an engine code change.

## D3: Local JSON state, JSONL events, and event-derived metrics

- **Context:** Safe stop/resume, lineage, auditability, and reliability metrics require durable local records without infrastructure.
- **Decision:** Store one workflow directory under gitignored `var/workflows/<id>/` with atomic `state.json`, append-only `events.jsonl` (sequence, timestamp, actor, workflow/task identity, type, outcome, origin, detail), hashed artifacts, and redacted provider outputs. Compute metrics from events rather than a separate reporting subsystem.
- **Rationale:** Files and JSON/JSONL are sufficient for a local prototype and avoid databases, queues, and event-sourcing frameworks.
- **Consequences:** Single-writer local audit only; not WORM, RBAC, or distributed storage. A per-workflow `flock` refuses a concurrent resume, decision, or apply.

## D4: CLI approval and clarification checkpoints

- **Context:** Human oversight and blocking ambiguity handling are required while agents must not bypass governance.
- **Decision:** Design, task graph, high-impact task diff/artifact, and release readiness always require approval bound to workflow id, plan revision, checkpoint kind, subject hash, and task where present. TTY prompts are the default. Noninteractive `approve`/`reject` use a per-checkpoint `crypto/rand` token stored only in engine state outside the workspace and never exposed to provider prompts/environments. Rejection reruns the producing task within its budget; stale/duplicate/unauthorized decisions are rejected. `open_questions` creates a clarification checkpoint with at most two rounds; answers currently require a TTY. Out-of-scope edits are policy violations, not approval candidates.
- **Rationale:** A local terminal plus an operator token gives a simple reliable oversight boundary without adding an approval service or widening worker capabilities.
- **Consequences:** A human is needed at a terminal for clarifications or token-based approval flows. Local state is single-writer local audit, not enterprise authorization.

## D5: Git-backed workspace copy and approved apply

- **Decision:** Create `var/workspaces/<id>` by copying files listed by `git ls-files -co --exclude-standard` (skipping deleted files, preserving modes and symlinks), keeping the Git directory at `var/workspaces/<id>.git`, and running engine Git commands with hooks disabled. Commit a baseline and per-task checkpoints; compute diffs and rollbacks there. After release approval, `apply` applies the baseline-to-HEAD diff to the target with `git apply` without committing after checking baseline conflicts under D20.
- **Rationale:** Copy plus local Git preserves uncommitted user changes and avoids worktree registration complexity.
- **Consequences:** Workspace copies are not OS security boundaries; rollback discards uncommitted workspace changes since the last checkpoint by design.

## D6: Provider execution: role-independent Claude Code and Ollama identities, deterministic mock

- **Decision:** Use one noninteractive Claude Code `-p` invocation path per approved task with strict JSON schema output, restricted tools, no shell/MCP, allowlisted environment, and redacted output. Provider identity (`claude` or `ollama`) is independent of the primary/fallback role and may be selected for either. Built-in defaults are primary `ollama` with `deepseek-v4.1-flash:1214-cloud` (`ollama launch claude --model ... --yes -- <same flags>` in isolated temporary HOME/Claude configuration, existing Ollama authentication) and fallback `claude` with `sonnet` (`claude --model sonnet`, native subscription login, no API key). Authentication and environment isolation follow provider identity, not role. Configuration precedence is explicit CLI options > process `DETENT_*` environment > operator `.env` in the trusted Detent configuration directory > legacy `ORCHESTRATOR_*` environment > built-in defaults; `.env` is parsed as data, never executed, and never supplied by the target repository/workspace. The trusted config directory must be absolute and must not resolve inside the target repository or `var/` state tree (an auto-discovered Detent home may equal the checkout root for self-checkout); `.env` symlinks/non-regular files are rejected. Binary paths containing a separator must be absolute and outside those trees. Effective role bindings and the configured fallback flag persist in workflow state and are reused on resume; a scheduled fallback cannot dispatch when fallback is disabled or lacks a current passing fallback preflight. When any legacy setting is effective, unspecified role values use the legacy pairing (primary `claude`/`sonnet`, fallback `ollama`/`deepseek-v4.1-flash:1214-cloud`), while explicit higher-precedence values win per field. `make install-config` idempotently creates a gitignored local `.env` (mode `0600`) from tracked `.env.example` without modifying global shell configuration. The mock provider serves deterministic tests and dry runs. Preflight is fail-closed and keyed by profile, provider identity, CLI version, model, arguments, and sandbox digest; configured fallback disablement or a failed/missing fallback record disables fallback.
- **Rationale:** Reuses Claude Code's native reasoning and file tools while keeping Detent a deterministic control plane without a custom LLM loop, and lets operators swap provider identities per role without altering auth boundaries or retry/approval policy.
- **Consequences:** Real runs require local CLIs and authentication and are macOS-only for sandboxed verification. Mock/controlled runs are always labeled; `DETENT_*` environment variables are canonical with legacy `ORCHESTRATOR_*` fallback compatibility. Provider attribution and metrics include the actual role binding and model.

## D7: Engine-owned verification and policy gates

- **Decision:** Detent owns entry/exit gates: dependency completion, plan validation, strict result validation, status rules, read-only integrity, write-scope/authorized-scope/protected-path/secret checks, source baseline conflict checks (D20), approvals, review status, and release readiness. Verification runs configured argv commands under sandbox-exec with a cleared environment, timeout, and process-group cancellation. Infrastructure failures are runner errors or configured output patterns and fail without retry/fallback.
- **Rationale:** Deterministic gates are auditable and keep agents from selecting or bypassing commands.
- **Consequences:** Real verification requires macOS and the target's configured toolchain. A sandbox/profile failure stops work and returns to the operator.

## D8: Bounded retry, fallback, rollback, stop/resume, and replanning

- **Decision:** Attempt budgets are per task per plan revision (1–3, default 2). Verification/invalid-output/result failures retry primary only; policy failures fail immediately; one fallback attempt follows exhausted primary attempts only for timeout/unavailable when enabled. Mutating failures restore checkpoints. `SIGINT`/`SIGTERM` stops process groups, restores in-flight checkpoints and budgets, and allows resume. Failed workflows reopen only with remaining budget and recoverable tasks. Review `CHANGES_REQUIRED` or changed upstream artifact digests trigger at most one replan with fresh approval.
- **Rationale:** Simple deterministic rules cover recovery and governance without a workflow DSL or distributed state machine.
- **Consequences:** Replanning repeats work and needs fresh approvals; unrecovered failures remain failed.

## D9: Canonical lifecycle and operator skills; optional external review

- **Decision:** Keep eight canonical lifecycle skills in `.agents/skills/` with a shared `CONTRACT.md`; `.claude/skills/<name>` are relative symlinks; `AGENTS.md` is authoritative and `CLAUDE.md` imports it. Operator skills are manually invoked skills (currently the read-only `skill-review` utility and the `project-pickup` workflow) stored under `.agents/skills/<name>/SKILL.md` with `disable-model-invocation: true` and relative Claude symlinks so agent harnesses do not select them automatically; Detent never accepts them as lifecycle tasks or dispatches them automatically, and their outputs do not change the lifecycle JSON contract. EGM or another external reviewer is optional, read-only independent review and not a runtime dependency.
- **Rationale:** One canonical location avoids duplicated skill content and works for Claude Code, Ollama-backed Claude Code, and AGENTS.md-compatible agents; separating lifecycle and operator skills keeps deterministic scheduling and the JSON result contract unchanged while allowing operator utilities.
- **Consequences:** Skill validation is part of `make verify`; lifecycle task planning and results remain limited to the eight lifecycle skills; same-context review is never labeled independent.

## D10: Bundled skills location and `DETENT_HOME`

- **Context:** When Detent orchestrates an external repository, the target repository may not contain Detent's lifecycle skills or `.claude/skills` symlinks.
- **Decision:** Load and validate skills from a separate skills root: `DETENT_HOME` when set, otherwise executable ancestors, identified by `.agents/skills/CONTRACT.md`. The current working directory (the target) is not a fallback, so a target cannot replace the governing instructions. `Engine.SkillsRoot` defaults to `RepoRoot` only for direct unit-test construction. Prompts embed canonical skill content directly.
- **Rationale:** Keeps target repositories free of Detent internals while making the built binary usable from any target directory.
- **Consequences:** Running an installed binary outside this checkout needs `DETENT_HOME` (or an adjacent `.agents/skills`) and fails with actionable guidance when not found.

## D11: macOS-only verification sandbox

- **Decision:** Run verification commands under `/usr/bin/sandbox-exec` with an allow-by-default profile and targeted denials (network except loopback/Ollama port, keychain/Apple events, reads under `/Users`/`/Volumes`, writes outside workspace/cache/temp, `.git` and `.claude` writes, JVM attach exceptions, ancestor metadata reads). Non-macOS hosts fail closed for real verification.
- **Rationale:** Reuses native macOS isolation without adding container/system dependencies.
- **Consequences:** Sandbox-exec is deprecated; system files, shared temp directories, other loopback services, and ignored workspace paths remain outside complete isolation. Cross-platform sandboxing is deferred.

## D12: Deferred enhancements

- **Decision:** Configurable approval policies, quota-aware fallback, selective replanning, GitHub Issues/PR integration, improved one-shot execution, noninteractive clarification, workflow visualization, advanced metrics/provider comparison, cross-platform sandboxing, HTTP API/dashboard, distributed execution, and adaptive model routing are deferred roadmap items and are not implemented by the standalone migration. Human-readable workflow names were later implemented in issue #10 (see PRD FR-8 and PLAN section 1b).
- **Consequences:** They require explicit authorization and design decisions before implementation; backlog management is handled separately.

## D13: Workspace hardening against target and agent content

- **Decision:** Do not copy the target's `.claude/settings*.json` into the workspace; fail on provider-written `.gitignore` changes and on nested Git repositories; commit only the policy-checked index; remove and fail on Claude settings found before any provider launch. A command whose descendants keep its output open is a failure.
- **Rationale:** Orchestrating external repositories makes their settings and agent-written Git metadata a trust boundary.
- **Consequences:** Tasks cannot add `.gitignore` or `.gitattributes` files. Targets whose verification creates a Git repository inside the workspace are refused.

## D14: Local macOS verification

- **Decision:** Ubuntu CI is mandatory for every pull request. macOS verification (`make verify-macos`) runs in the pre-push hook on Macs and must be recorded against the final pull request head before merge; macOS CI runs only on demand (`workflow_dispatch`) and for release tags. D15 narrows the pre-push gate for deletion-only pushes and allowlist-only diffs.
- **Rationale:** GitHub-hosted macOS runners have long and unpredictable allocation delays, and the macOS-only checks run in under a minute on a developer Mac. No test, gate, or sandbox restriction is removed.
- **Consequences:** The macOS gate is an author attestation, not a server-enforced check, so it depends on reviewers comparing the recorded SHA with the pull request head. Ruleset changes are an operator action (see `docs/GIT-WORKFLOW.md`).

## D15: Path-filtered pre-push fast path

- **Decision:** The `pre-push` hook runs the full `make verify` / `make verify-macos` gates by default, but permits two narrow fast paths: a push consisting only of branch deletions exits successfully, and a push whose changed paths are all `.githooks/pre-push` or `scripts/pre-push.test.sh` runs `sh -n` on both files plus `make test-scripts` instead. Changed paths are computed from `remote_oid..local_oid` for branch updates and from the merge base with the remote's tracking `HEAD` for new branches; any other path, tag or non-branch ref, malformed ref, mixed push containing a non-allowlisted update, force update, missing remote-tracking base, or unreachable object falls back to the full gates. Ubuntu CI still runs the complete `make verify-linux` gate for every pull request, and the macOS verification record requirement is waived only for allowlist-only diffs (amending D14).
- **Rationale:** Hook-only changes do not affect the Go or macOS runtime verification surface, so running the full Go, race, coverage, and sandbox suite before each push wastes several minutes. The allowlist is deliberately tiny and fail-closed so every code, configuration, CI, and documentation change keeps the full gate.
- **Consequences:** The local pre-push hook remains a developer quality gate, not a security boundary; the working-tree hook executes itself and CI remains the authoritative full gate. Extending the allowlist, changing the fast-path checks, or bypassing the hook with `--no-verify` requires updating this decision, the hook tests, and `docs/GIT-WORKFLOW.md`.

## D16: Skill-only GitHub Project pickup workflow (Phase 1)

- **Context:** Automating backlog execution without adding a scheduler, polling service, dispatcher, or Go engine change requires a defined coding-agent workflow over the existing GitHub Project.
- **Decision:** Add `.agents/skills/project-pickup/SKILL.md` and its `.claude/skills/project-pickup` relative symlink as a manually invoked operator skill (`disable-model-invocation: true`) with Preview, Pickup, and Resume modes. It discovers the repository-linked GitHub Project and its field, status, and priority identifiers at runtime, selects one eligible `Ready` issue deterministically (priority, oldest creation date, then issue number), revalidates and claims it with project status `In progress` plus assignment, works in an isolated branch and worktree using the existing lifecycle skills and verification gates, and opens a linked pull request with project status `In review`. It does not add engine code, a scheduler, polling, a dispatcher, or GitHub Project configuration changes; claiming is not atomic across concurrent agents.
- **Rationale:** Delivers Phase 1 backlog pickup with existing GitHub authentication and repository gates while keeping orchestration deterministic and the change surface small.
- **Consequences:** Concurrent invocations can race between revalidation and claim; operators must handle blocked escalation manually because the project has no blocked status option; priority may require the issue-body fallback while the project Priority field is unset; engine-level GitHub integration remains deferred (D12).

## D17: Bounded independent review and remediation

- **Context:** Review loops that aim for zero findings instead of zero blocking findings multiplied review, push, verification, and CI cycles (PR #41 needed four independent reviews and four remediation pushes, several triggered by P3 findings).
- **Decision:** This decision is the single authoritative review-termination policy; skills and workflows reference it and do not restate it.
    - **Initial review:** one full independent review of the initial implementation at a recorded commit.
    - **Blocking findings:** P0 and P1 always block. P2 blocks only when the reviewer records evidence that it materially affects correctness, security, reliability, or the issue's acceptance criteria. P3 never blocks unless evidence establishes material impact, which makes it P2 or higher. Findings that are not blocking are nonblocking.
    - **Disposition:** `PASS` (no findings), `PASS_WITH_FINDINGS` (no blocking findings remain; this satisfies the review gate), or `FAIL` (blocking findings remain). Nonblocking findings are recorded in the review record and the pull request and become follow-up issues when worth tracking; they trigger no remediation cycle.
    - **Follow-up reviews:** limited to the remediation diff, its affected dependencies, and potential regressions. A broader review is allowed only when remediation materially changes the implementation scope, and the record states why.
    - **Remediation budget:** at most two automatic remediation cycles (remediate, verify, follow-up review). Blocking findings that remain after the second cycle escalate to the operator; agents do not self-approve or continue.
    - **No repeats:** do not repeat an independent review on an unchanged commit unless the previous review failed operationally or produced invalid evidence, recorded as such.
    - **Review record:** reviewed commit (full SHA), reviewer provenance and independence, findings with severity and blocking status, remediation status per finding, and final disposition.
    - **Unchanged:** reviewer independence, `make verify`, `make verify-macos`, CI, approvals, security checks, the lifecycle JSON result contract, and engine retry budgets (D8). Lifecycle `review` maps `CHANGES_REQUIRED` and `BLOCKING`/`BLOCKER`/`MANDATORY` findings to blocking findings and `APPROVED` to no blocking findings; its statuses do not change.
- **Rationale:** Bounds time, tokens, and verification cost while keeping every material defect, security issue, and acceptance gap blocking.
- **Consequences:** `skill-review` verdict and severity rules follow this decision; a nonblocking finding is never grounds to rerun review or hold a pull request. Operators decide escalated cases.

## D18: Configurable independent review provider binding

- **Context:** Fresh-context review on the same model that wrote the change still produces correlated errors. Review quality improves when review can use a different provider identity and model from implementation.
- **Decision:** Add an optional reviewer binding (`DETENT_REVIEWER_PROVIDER`/`DETENT_REVIEWER_MODEL`, or `--reviewer-provider`/`--reviewer-model`) resolved with the existing precedence and validated at the configuration trust boundary. Both settings must be supplied together; invalid or partial settings fail validation. Lifecycle `review` tasks (including retries and follow-up reviews after remediation or replanning) dispatch through the `reviewer` profile using the existing provider identities, binary resolution, authentication, environment isolation, and read-only controls. Reviewer settings unset keep today's primary routing and label the review not independent (same-model review). Configured reviewer bindings and a configured flag persist in workflow state and are reused on resume; a review is labeled independent only when the configured reviewer binding differs from the primary binding and, when fallback is enabled, the fallback binding. Review tasks never fall back to the implementation primary or fallback provider, and no reviewer-specific fallback configuration exists. Real runs require a current passing `reviewer`-profile preflight record when reviewer settings are configured. Reviewer failures (invalid configuration, unavailable provider, timeout, invalid output, or other provider errors) fail the review task/workflow closed with an actionable error and never bypass the review gate. Task/attempt events record the actual provider, model, duration, outcome, and `review_independent` label; event-derived metrics expose reviewer attempts by origin, provider, and model plus reviewer outcomes and total duration. Mock and controlled-fault runs keep their existing origin labels. Reviewer independence is an advisory comparison of configured bindings only; it does not compare provider-reported response models (`modelUsage`) because provider-reported model identifiers may be aliases or not directly comparable to configured bindings and mock/controlled-fault runs do not report them, while provider-reported model attribution remains recorded in task/event `model` fields.
- **Rationale:** A separately bound reviewer identity reduces correlated model errors while reusing existing provider, preflight, isolation, retry, approval, and telemetry mechanisms without adding a new provider or telemetry subsystem.
- **Consequences:** Configured reviewer identities require their own preflight records; preflight and resume fail closed if the reviewer profile is stale or unavailable. Workflows that started without reviewer settings keep primary routing on resume even if configuration later adds a reviewer. Reviewer independence is advisory accounting based on configured bindings, not an enforced guarantee of model independence; operators remain responsible for choosing distinct providers/models. Same-model review is labeled not independent rather than rejected, preserving existing behavior when reviewer settings are unset. Paused review approvals persisted in workflow state created before `TaskState.DurationMS` existed resume with completion duration `0`; Detent does not reconstruct duration from stored raw provider output.

## D19: Task approval reuse and empty-diff skip

- **Context:** After replanning, unchanged work re-requested approval, and high-impact mutating tasks that changed nothing still prompted for an empty diff (issue #2).
- **Decision:** Only the `task` checkpoint is relaxed; `design`, `plan`, and `release` approvals are never reused or skipped.
    - **Reuse:** a `task` approval is reused only when the task key and subject hash (staged diff hash, or for a read-only task a hash of its status, summary, findings, and artifact contents) are identical to the most recent decision for that task and subject across any plan revision, and that decision is an approval. A later rejection of the same subject blocks reuse. Reuse appends a new approval at the current plan revision with actor `engine` and feedback naming the source revision, and emits an `approval` event with `channel: reuse` and `reused_from_revision`, so revision binding and audit history stay explicit. A changed subject always requires a fresh human decision.
    - **Empty diff:** a high-impact mutating task whose staged diff is empty records a `skipped` approval event (`reason: empty_diff`) and checkpoints without a prompt, because there is nothing to approve. Policy, verification, and source-fingerprint checks still run first; stale-diff rejection is unchanged.
- **Rationale:** Removes redundant prompts without weakening the binding to workflow, revision, checkpoint kind, subject hash, and task, and without a configurable policy surface (configurable policies remain deferred, D12).
- **Consequences:** The approval list can contain engine-actor entries; consumers must not assume every approval is human. Release approval and `apply` binding are unchanged.

## D20: Isolated per-workflow source baselines and path-scoped apply concurrency

- **Context:** Whole-tree source fingerprint checks failed every workflow whenever any source file changed, including unrelated changes, while allowing concurrent applies without conflict detection risked overlapping or stale patches. A repository-wide lock would block unrelated workflows.
- **Decision:** Each workflow records an owned `baseline.json` under `var/workflows/<id>/` containing the immutable source snapshot manifest (path, kind, mode, size, digest, or symlink target), its SHA-256 identity (the existing `source_fingerprint`), and its workspace baseline commit. New state records use schema version 2 and require the record; version 1 records without a manifest keep strict whole-tree fingerprint checks. Concurrent workflows own separate baselines and workspaces and retain only their per-workflow lock. During mutating verification, source changes are allowed when every changed path is outside the workflow's changed paths and is not protected by policy; a `source_diverged` policy event records allowed divergence, while overlapping or protected changes fail the task closed with conflict paths. At apply, the current source is compared with the baseline manifest: changes overlapping the workflow's changed paths or protected paths, or a patch that no longer applies cleanly, reject apply with an actionable fresh-workflow/review error; unrelated changes are allowed when the patch applies cleanly. Apply takes non-blocking advisory locks only for the paths in its diff under `var/locks/paths` (case-folded hashes), so disjoint workflows proceed concurrently while overlapping applies fail closed. Missing, corrupt, mismatched-owner, or mismatched-identity baseline records fail closed.
- **Rationale:** Per-workflow baseline identity plus optimistic path-conflict detection preserves isolation without a global repository lock, and keeps approvals and security gates bound to an explicit baseline.
- **Consequences:** Conflicting source changes still require a fresh workflow and review; apply no longer refuses solely because unrelated files changed. Unrelated changes are accepted based on path and patch conflict checks without re-running verification on the combined tree. Legacy version 1 workflows without baseline records remain strict. Path locks serialize Detent applies on overlapping paths but cannot prevent external edits racing with an apply; post-apply verification fails closed on protected-path changes.
