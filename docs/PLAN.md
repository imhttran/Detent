# Implementation Plan and Roadmap

Related: [PRD](PRD.md), [DECISIONS](DECISIONS.md), [README](../README.md), [AGENTS](../AGENTS.md).

## 1. Completed migration

Detent was extracted from its previous monorepo into a standalone Go project:

1. Extracted the Go orchestration source, tests, provider adapters, workflow engine, state/events/metrics, approvals, workspace/sandbox, lifecycle skills, installation script, hooks, and CI into the standalone repository.
2. Renamed the module to `github.com/imhttran/Detent`, the executable to `detent`, and the target layout to `cmd/detent` and `internal/`.
3. Added `detent.json` target configuration for verification commands, reports, authorized write scopes, extra protected paths, and brownfield paths.
4. Removed monorepo-specific module paths, verification commands, report paths, workflow scenarios, write scopes, and source repository references.
5. Generalized verification, infrastructure-failure classification, brownfield detection, policy checks, and prompts to be target-agnostic.
6. Added a minimal language-independent example target repository and deterministic mock script, plus an end-to-end CLI test using the macOS verification sandbox. Added Go, Java, Rust, and Python `detent.json` examples under `examples/stacks` with deterministic config checks and an opt-in macOS sandbox test (`make verify-stacks`); Rust is unvalidated where the toolchain is not on the sandbox PATH.
7. Established standalone Makefile, CI, `.gitignore`, `.editorconfig`, hooks, skills, and consolidated documentation.

## 1a. Engine simplification (issue #9)

Simplified the workflow engine (issue #9) without changing behavior: split the 2,289-line `engine.go` into `lifecycle.go`, `attempt.go`, `result.go`, and `checkpoint.go`; removed dead `attemptInfo` fields and redundant branches; routed the six unrecoverable task failures through one function and the format, verify, and verify_all failures through one handler; and reduced `processAttemptResult` from 169 lines (cyclomatic complexity 49) to 65 lines (23). Behavior is pinned by golden event and state traces in `internal/workflow/testdata/golden`; regenerate them only for a deliberate behavior change (`go test ./internal/workflow -run TestGoldenTraces -update`). Total production code grew by 31 lines (9,490 to 9,521, 0.33%) and the engine files by 31 lines (2,289 to 2,320, 1.35%); the gain is lower per-function complexity and clearer ownership, not size. The 38 golden scenarios do not cover planted Claude settings or provider ignore-rule violations (covered separately by `hardening_test.go`), resuming a failed workflow (`reopenFailedTasks`), two tasks awaiting a decision in one parallel batch, or exhausted-fallback failures in `prepareBatch`; the golden hashes are masked, so a change to what is hashed is caught only through approval-binding behavior.

## 1b. Human-readable workflow names (issue #10)

Added optional descriptive workflow names alongside immutable unique IDs. `run --name` validates a trimmed UTF-8 display label of at most 80 characters with no control, formatting, line, or paragraph separator characters; blank names are rejected and duplicates are allowed. Names are persisted in `state.json`, exposed by `detent list` and `detent status`, recorded on the `workflow_started` event for `detent metrics`, and accepted as `<workflow-id|name>` references (exact ID first, then a unique exact name; ambiguous names fail with matching IDs). Identity, workspace, artifact, and state paths remain ID-based, and legacy records without a name remain readable and resolvable by ID.

## 1c. Configurable independent review provider (issue #51)

Added an optional reviewer provider/model binding (`DETENT_REVIEWER_PROVIDER`/`DETENT_REVIEWER_MODEL`, `--reviewer-provider`/`--reviewer-model`) resolved with the existing configuration precedence and validated before use. Lifecycle `review` tasks (including retries and post-remediation follow-up reviews) dispatch through the `reviewer` profile using existing provider identities, binary resolution, authentication, environment isolation, and read-only gates; unset reviewer settings keep primary routing and label the review not independent. Configured reviewer bindings persist in workflow state for resume, require their own passing `reviewer`-profile preflight record for real runs, and never fall back to the implementation primary or fallback provider. Task/attempt events and event-derived metrics record reviewer provider, model, duration, outcome, and independence.

## 1d. Concurrent workflow isolation (issue #7)

Added owned per-workflow source baseline snapshots (`var/workflows/<id>/baseline.json`) with a canonical identity (the existing `source_fingerprint`), workspace baseline commit, and path manifest. New state records use schema version 2 and require the baseline record; legacy version 1 records retain strict whole-tree fingerprint checks. Concurrent workflows keep isolated workspaces and per-workflow locks. Mutating verification allows unrelated source divergence outside the workflow's changed paths and protected paths (recording `source_diverged`), while overlapping or protected changes fail closed. `apply` allows unrelated source changes when the patch applies cleanly, rejects overlapping or protected changes and stale patches with a fresh-workflow/review requirement, and uses non-blocking per-path locks under `var/locks/paths` instead of a repository-wide lock. Deterministic tests cover simultaneous workflows, concurrent and sequential conflicting applies, unrelated documentation edits during tasks and before apply, legacy compatibility, and fail-closed missing/corrupt/ownership-mismatched baseline records.

## 1e. Quota-aware provider fallback (issue #4)

Classified provider failures into quota (429/rate-limit/usage-limit), availability (transient 5xx/network/timeout), and task failures, and parsed structured `retry_after`/`resets_at` fields plus common error-text/header retry/reset hints (including Claude usage-limit epoch messages) without classifying successful model prose. Quota/availability errors produce a bounded per-profile cooldown (`DETENT_MAX_COOLDOWN`, default `2m`; `DETENT_QUOTA_COOLDOWN`, default `30s` for unhinted quota errors, clamped to the maximum), persisted in workflow state and shared across concurrent tasks; cooldown expiry returns dispatch to the profile, while a reset beyond the bound triggers eligible configured fallback early without increasing attempt budgets. Audit events (`provider_cooldown`, `retry`, `fallback`, `task_failed`) record classification and cooldown metadata; golden traces were deliberately regenerated for the new classification/timing event fields. Deterministic tests cover 429s, transient 5xx, retry-after/reset parsing, cooldown expiry, capped fallback, concurrent dispatch, both providers unavailable, task-failure classification, and mock retry hints.

## 1f. Pre-dispatch infrastructure preflight (issue #5)

Added a deterministic infrastructure preflight that runs in `run` and `resume` before warm-up, baseline, or provider dispatch against the actual workflow workspace and verification configuration. It validates the verification configuration, workspace/cache/temp paths and host writability, every configured command executable using the workflow's workspace-relative and cache-isolated PATH rules, fixed sandbox probes for profile validity, writable workspace/cache/temp/tool-cache directories and denied outside writes, and sandboxed executable visibility in the actual profile. Failures emit an `infrastructure_failure` verification event with stage `infrastructure-preflight` and fail the workflow as an infrastructure failure before provider dispatch; warm-up failures are classified the same way. Deterministic regression tests cover missing tooling, invalid configuration, workspace paths, and sandbox failures, with the real macOS sandbox exercised by the opt-in integration and standalone CLI tests.

## 1g. Configurable approval policies (issue #3)

Added operator-selected approval profiles (`detent run --approval-policy strict|standard|bounded_autonomous`, default `standard`) validated before any workspace or provider work and persisted on workflow state, every approval record, and start/resume/approval events; `resume` and `approve`/`reject` reuse the persisted profile and fail closed on unknown values, while legacy states default to `standard`. `strict` requires human approval for design, plan, every task, and release and disables D19 task-approval reuse and empty-diff skips; `standard` preserves the existing checkpoints; `bounded_autonomous` records engine-actor auto-approvals for design and plan bound to the current revision and subject hash while keeping high-impact task and release approvals human-required. All profiles keep write-scope, stale-approval, apply-authorization, and mandatory human boundaries unchanged. Golden traces were deliberately regenerated for the new policy identity fields on workflow and approval events/state. Approval-requiring tasks run exclusively so parallel read-only batches cannot overwrite a pending checkpoint. Deterministic tests cover policy parsing/validation, invalid persisted policy fail-closed behavior, profile checkpoint behavior, strict reuse/skip disabling, strict serialization of parallel read-only checkpoints, bounded-autonomous write-scope and apply/stale-approval boundaries, policy persistence on operator decisions, and CLI rejection before config load.

## 1h. Dependency-aware task planning (issue #6)

Added optional `planning_constraints` to `detent.json` so operators can declare write-scope couplings such as schema changes requiring fixture updates, existing tests, or compilation/build dependencies. Plan validation now rejects mutating tasks whose write scope touches a constraint trigger without covering every required path in the same scope, validates constraint paths against protected paths and authorized write scopes, and rejects infeasible constraints. The planning prompt lists configured constraints and instructs the planner to include existing tests, fixtures, and required compilation dependencies in task write scopes; scopes are never widened automatically. Validation also enforces verification handoffs: testing tasks must transitively depend on every implementation task, and review tasks on every mutating and testing task. Deterministic tests cover fixture-coupled schema changes, cycles, missing dependencies, handoff violations, malformed/unauthorized/protected constraints, prompt constraints, and rejection before any mutating task runs.

## 1i. GitHub issue input and authorized updates (issue #15)

Added optional explicit GitHub issue input (`detent run --issue owner/repo#N` or canonical issue URL) resolved before workflow state, workspace, or provider work, with sanitized, bounded, explicitly untrusted issue-text framing in requests and prompts. Added least-privilege token resolution (`DETENT_GITHUB_TOKEN` from process env or trusted `.env`, then `GH_TOKEN`/`GITHUB_TOKEN`), a bounded standard-library GitHub REST client that only reads the linked issue and its comments and creates comments on that same issue over HTTPS with redirects refused, and workflow state/event linkage (`issue_linked`, issue record, publish authorization, offline mock path). `--issue-publish` publishes generic, idempotent progress (started, awaiting human, stopped) and result (completed, failed) comments keyed by persisted update and hidden marker; duplicate invocation is deduplicated, failed updates are recorded redacted and retried without failing workflows, and no other issue is modified. `--github-mock <file>` provides a deterministic offline mock; pull request lifecycle is covered in section 1k.

## 1j. Selective replanning (issue #8)

A rejecting review may name the affected tasks in `affected_tasks`. Completed mutating tasks it did not name are reused in the new revision when their spec, inputs, plan dependencies, write scope, and approval binding still hold; read-only tasks rerun, and `strict` policy or upstream-change replans reuse nothing. See D26.

## 1k. GitHub pull request lifecycle (issue #16)

Added explicitly approved branch and pull request delivery for applied workflows. `detent apply` records the applied source HEAD; `detent pr` previews repository, branches, diff, source HEAD, and a subject hash bound to the applied diff and target branch without mutation or network access, and `--approve --subject-hash` records the `pull_request` human approval before delivering. Delivery verifies the workspace diff, release approval, source HEAD/fingerprint, and baseline-vs-source changed paths, then uses the least-privilege GitHub REST client to confirm the remote base branch still matches the baseline, create blobs/tree/commit for exactly the approved file changes, create a new head branch ref without overwriting, and open a non-draft PR. It persists pending/error state for retries, adopts marker-matching PRs after ambiguous responses, refuses unrelated open PRs on the same head/base pair, associates the workflow and linked issue URL without untrusted issue text/diffs/artifacts, and never force-pushes, merges, or enables auto-merge. `detent pr-status` reports observed PR state, mergeability, check runs, latest commit status per context, reviews, and review-state counts. `--github-mock` supports offline PR fixtures. Deterministic tests cover explicit approval binding, duplicate prevention, marker adoption, retries after partial failure and lost responses, changed local/remote baselines, denied permissions, redaction, mock lifecycle, and status reporting. See D27.

## 1l. Configuration-driven provider profiles and task/skill routing (issue #21)

Added optional JSON-valued `DETENT_PROVIDER_PROFILES`, `DETENT_SKILL_OVERRIDES`, and `DETENT_TASK_OVERRIDES` configuration resolved from process environment or the trusted `.env`, extending the role bindings delivered earlier for issue #21. Named profiles are validated provider-identity/model bindings with no command, binary, or extra-argument surface; overrides reference validated profiles for optional `primary` and/or `fallback` attempts. Routing precedence is task override > skill override > role default (review defaults to the configured reviewer profile when set, other skills to primary); review tasks never fall back, and task-override fallback on a review task fails closed. Effective profiles and overrides persist in workflow state and are reused on resume without adopting later configuration; invalid persisted routing fails resume closed. Real runs require current passing preflight records for explicitly referenced override profiles, and events/metrics record resolved profiles and fallback `from`/`to` attribution. Deterministic tests cover trusted `.env` and environment precedence, invalid JSON/profiles/overrides/references, routing precedence, override fallback attribution, review fallback rejection, resume persistence and fail-closed validation, preflight requirements, and profile-safe argument construction. See D28.

## 1m. Skill discovery and compatibility validation (issue #18)

Strengthened canonical skill validation in Go and `scripts/install-skills.sh`. Validation requires frontmatter metadata (`name`, `description`, and `disable-model-invocation: true` only on operator skills), regular non-symlink skill files, shared `CONTRACT.md` presence and coverage of every declared skill, exact relative `.claude/skills/<name>` symlinks resolving to canonical `.agents/skills/<name>`, no undeclared entries that could shadow canonical discovery, and a required non-empty regular `AGENTS.md` plus `CLAUDE.md` importing it. `detent run`, `detent resume`, and `detent preflight` validate the skill tree before provider dispatch and report all missing or incompatible skills with remediation (`make install-skills`, `make verify-skills`); skill-root discovery precedence remains `DETENT_HOME`, then executable ancestors, never the target working directory. Deterministic tests cover Claude, Ollama-backed Claude, and AGENTS.md-compatible discovery without modifying global `~/.claude` or `~/.ollama` configuration, skill-root precedence, and rejection before provider dispatch. See D9 and D10.

## 1n. Workflow visualization (issue #13)

Added read-only `detent graph <workflow-id|name> [--format mermaid|json]`, built from persisted validated state. It renders seed tasks and current plan-revision tasks (or validated candidate tasks while a plan approval checkpoint is pending) with skill, status, revision, attempts, mutating/high-impact flags, dependency edges, and joins; pending approval/clarification checkpoint markers; computed `ready_now` and `parallel_ready` eligibility from persisted statuses, completed dependencies, seed completion, pending checkpoints, and the persisted approval policy; and limitations stating that readiness is computed eligibility rather than observed execution. Mermaid output is portable and escapes untrusted labels, JSON exposes the same safe structure, and titles, names, errors, and checkpoint summaries are redacted/truncated while tokens, subject hashes, clarification questions, provider output, and artifacts are omitted. Deterministic tests cover branching graphs, joins, parallel-ready policy/high-impact rules, replan revision filtering, failed tasks, pending plan-candidate and clarification checkpoints, stopping/blocked dispatch state, Mermaid escaping, and the CLI read-only JSON/Mermaid paths. See D29.

## 1o. Standalone packaging and distribution (issue #29)

Added `detent version`/`--version` (stamped via `-ldflags -X main.version`; `dev` for source builds), `make dist VERSION=vX.Y.Z` (`scripts/release`, stdlib Go) producing deterministic `detent-<version>-<os>-<arch>.tar.gz` archives for darwin/linux on amd64/arm64 plus the published `install.sh` installer asset with `SHA256SUMS`, and a tag-triggered `release.yml`. Archives bundle the binary with the tracked skill tree; skill discovery resolves executable symlinks, and installed releases auto-discover operator `.env` from the stable install prefix so configuration survives upgrades. Tests cover version output, byte-identical rebuilds, archive/installer contents, clean install from release assets, upgrade with rollback copy, symlink skill discovery, stable prefix `.env` discovery across upgrades, idempotent reinstall, and checksum tamper refusal. Unsigned archives, no Windows, and no Linux verification sandbox are documented limits. See D30.

## 2. Current verification gates

- `make verify`: skill/symlink validation, setup-script tests, gofmt check, `go vet`, one combined `go test -race -coverprofile=build/coverage.out ./...` pass for tests, race detection, and coverage, and build verification.
- `make install-hooks`: repository-local `core.hooksPath=.githooks`.
- `make install-skills`: idempotent relative skill symlink installation.
- `make smoke`: opt-in read-only real-provider smoke test; consumes provider quota and is never run automatically.
- `make preflight`: fail-closed real-provider and sandbox preflight before real-provider workflow execution.
- Deterministic tests must not require network, credentials, or local machine state; the macOS-only end-to-end sandbox test skips elsewhere.

## 3. Deferred roadmap

The following enhancements are explicitly deferred and are **not implemented** in this standalone migration. Backlog management is handled separately; no GitHub issues were created as part of the migration.

| Item                                                 | Status   | Scope summary                                                                                                                      |
| ---------------------------------------------------- | -------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| GitHub Issues and pull request integration           | Implemented | Explicit issue input and authorized progress/result comments (issue #15, D25) plus explicitly approved branch/PR delivery and CI/review status reporting (issue #16, D27); issue edits remain out of scope. |
| Improved one-shot execution                          | Deferred | Refine provider one-shot prompt/result handling and diagnostics without adding a custom agent loop.                                |
| Noninteractive clarification                         | Implemented | Operator-side answer submission with a per-checkpoint token bound to workflow, revision, task, round, and question identity (issue #12, D4). |
| Workflow visualization                               | Implemented | Read-only local `detent graph <workflow-id|name> [--format mermaid|json]` from the persisted validated plan and state (issue #13, D29). |
| Advanced metrics and provider performance comparison | Partial  | Attempt outcome, latency, recovery, observed concurrency, and labeled critical-path/potential-parallelism estimates are implemented; per-workflow Markdown/JSON export (`detent report`) is implemented; filters and comparison reporting remain. |
| Cross-platform sandboxing                            | Deferred | Non-macOS verification isolation to replace the deprecated macOS-only `sandbox-exec` profile.                                      |
| HTTP API and dashboard                               | Deferred | Optional operator API/UI outside the current CLI-only design.                                                                      |
| Distributed execution                                | Deferred | Multi-host scheduling or shared state beyond the single-writer local store.                                                        |
| Adaptive model routing                               | Deferred | Dynamic model selection based on measured performance, availability, or cost; explicit operator-configured profiles and task/skill routing overrides are implemented (issue #21, D28). |

## 4. Near-term follow-ups (not scheduled)

- Evaluate replacing the deprecated macOS sandbox profile with a supported isolation mechanism across platforms.
- Expand metrics reporting while keeping event-derived calculation and local state semantics.

Post-migration review backlog:

- Decide whether a requirements-driven replan must also rerun and re-approve the design.
- Decide whether `warm` should run only when explicitly configured, or be sandboxed with network access.
- Make approval finalization crash-safe (a crash after a decision is consumed can strand a one-attempt task).
- Run verification with ignored workspace files removed, so hidden inputs cannot affect results.
- Remove Java-specific sandbox allowances and let targets declare toolchain environment; Go module and user-directory toolchains are not provisionable today.
- Reconsider the built-in `scripts/` and `config/` protections for targets that keep source there.
- Deliver `CONTRACT.md` rules to agents, or drop the claim that they apply.
- Reject duplicate or wrong-case `detent.json` keys; validate workflow ids for `status`, `resume`, and `apply`.
- Embed skills in the binary and remove the legacy `ORCHESTRATOR_*` names.
