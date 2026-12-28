# Implementation Plan and Roadmap

Related: [PRD](PRD.md), [DECISIONS](DECISIONS.md), [README](../README.md), [AGENTS](../AGENTS.md).

## 1. Completed migration and delivered work

Section 1 is the migration; sections 1a-1p record each later issue (what shipped, with the decision or requirement that owns the detail).

Detent was extracted from its previous monorepo into a standalone Go project:

1. Extracted the Go orchestration source, tests, provider adapters, workflow engine, state/events/metrics, approvals, workspace/sandbox, lifecycle skills, installation script, hooks, and CI into the standalone repository.
2. Renamed the module to `github.com/imhttran/Detent`, the executable to `detent`, and the target layout to `cmd/detent` and `internal/`.
3. Added `detent.json` target configuration for verification commands, reports, authorized write scopes, extra protected paths, and brownfield paths.
4. Removed monorepo-specific module paths, verification commands, report paths, workflow scenarios, write scopes, and source repository references.
5. Generalized verification, infrastructure-failure classification, brownfield detection, policy checks, and prompts to be target-agnostic.
6. Added a minimal language-independent example target repository and deterministic mock script, plus an end-to-end CLI test using the platform verification sandbox. Added Go, Java, Rust, and Python `detent.json` examples under `examples/stacks` with deterministic config checks and an opt-in sandbox test (`make verify-stacks`); Rust is unvalidated where the toolchain is not on the sandbox PATH.
7. Established standalone Makefile, CI, `.gitignore`, `.editorconfig`, hooks, skills, and consolidated documentation.

## 1a. Engine simplification (issue #9)

Simplified the workflow engine (issue #9) without changing behavior: split the 2,289-line `engine.go` into `lifecycle.go`, `attempt.go`, `result.go`, and `checkpoint.go`; removed dead `attemptInfo` fields and redundant branches; routed the six unrecoverable task failures through one function and the format, verify, and verify_all failures through one handler; and reduced `processAttemptResult` from 169 lines (cyclomatic complexity 49) to 65 lines (23). Behavior is pinned by golden event and state traces in `internal/workflow/testdata/golden`; regenerate them only for a deliberate behavior change (`go test ./internal/workflow -run TestGoldenTraces -update`). At the time of the change, production code grew by 31 lines (0.33%) and the engine files by 31 lines (1.35%); the gain is lower per-function complexity and clearer ownership, not size. The 38 golden scenarios do not cover planted Claude settings or provider ignore-rule violations (covered separately by `hardening_test.go`), resuming a failed workflow (`reopenFailedTasks`), two tasks awaiting a decision in one parallel batch, or exhausted-fallback failures in `prepareBatch`; the golden hashes are masked, so a change to what is hashed is caught only through approval-binding behavior.

## 1b. Human-readable workflow names (issue #10)

Added optional descriptive workflow names alongside immutable unique IDs. `run --name` validates a trimmed UTF-8 display label of at most 80 characters with no control, formatting, line, or paragraph separator characters; blank names are rejected and duplicates are allowed. Names are persisted in `state.json`, exposed by `detent list` and `detent status`, recorded on the `workflow_started` event for `detent metrics`, and accepted as `<workflow-id|name>` references (exact ID first, then a unique exact name; ambiguous names fail with matching IDs). Identity, workspace, artifact, and state paths remain ID-based, and legacy records without a name remain readable and resolvable by ID.

## 1c. Configurable independent review provider (issue #51)

Added an optional reviewer provider/model binding (`DETENT_REVIEWER_PROVIDER`/`DETENT_REVIEWER_MODEL`, `--reviewer-provider`/`--reviewer-model`) resolved with the existing configuration precedence and validated before use. Lifecycle `review` tasks (including retries and post-remediation follow-up reviews) dispatch through the `reviewer` profile using existing provider identities, binary resolution, authentication, environment isolation, and read-only gates; unset reviewer settings keep primary routing and label the review not independent. Configured reviewer bindings persist in workflow state for resume, require their own passing `reviewer`-profile preflight record for real runs, and never fall back to the implementation primary or fallback provider. Task/attempt events and event-derived metrics record reviewer provider, model, duration, outcome, and independence.

## 1d. Concurrent workflow isolation (issue #7)

Added owned per-workflow source baseline snapshots (`var/workflows/<id>/baseline.json`) with a canonical identity (the existing `source_fingerprint`), workspace baseline commit, and path manifest. New state records use schema version 2 and require the baseline record; legacy version 1 records retain strict whole-tree fingerprint checks. Concurrent workflows keep isolated workspaces and per-workflow locks. Mutating verification allows unrelated source divergence outside the workflow's changed paths and protected paths (recording `source_diverged`), while overlapping or protected changes fail closed. `apply` allows unrelated source changes when the patch applies cleanly, rejects overlapping or protected changes and stale patches with a fresh-workflow/review requirement, and uses non-blocking per-path locks under `var/locks/paths` instead of a repository-wide lock. Deterministic tests cover simultaneous workflows, concurrent and sequential conflicting applies, unrelated documentation edits during tasks and before apply, legacy compatibility, and fail-closed missing/corrupt/ownership-mismatched baseline records.

## 1e. Quota-aware provider fallback (issue #4)

Classified provider failures into quota (429/rate-limit/usage-limit), availability (transient 5xx/network/timeout), and task failures, and parsed structured `retry_after`/`resets_at` fields plus common error-text/header retry/reset hints (including Claude usage-limit epoch messages) without classifying successful model prose. Quota/availability errors produce a bounded per-profile cooldown (`DETENT_MAX_COOLDOWN`, default `2m`; `DETENT_QUOTA_COOLDOWN`, default `30s` for unhinted quota errors, clamped to the maximum), persisted in workflow state and shared across concurrent tasks; cooldown expiry returns dispatch to the profile, while a reset beyond the bound triggers eligible configured fallback early without increasing attempt budgets. Audit events (`provider_cooldown`, `retry`, `fallback`, `task_failed`) record classification and cooldown metadata; golden traces were deliberately regenerated for the new classification/timing event fields. Deterministic tests cover 429s, transient 5xx, retry-after/reset parsing, cooldown expiry, capped fallback, concurrent dispatch, both providers unavailable, task-failure classification, and mock retry hints.

## 1f. Pre-dispatch infrastructure preflight (issue #5)

Added a deterministic infrastructure preflight that runs in `run` and `resume` before warm-up, baseline, or provider dispatch against the actual workflow workspace and verification configuration. It validates the verification configuration, workspace/cache/temp paths and host writability, every configured command executable using the workflow's workspace-relative and cache-isolated PATH rules, fixed sandbox probes for profile validity, writable workspace/cache/temp/tool-cache directories and denied outside writes, and sandboxed executable visibility in the actual profile. Failures emit an `infrastructure_failure` verification event with stage `infrastructure-preflight` and fail the workflow as an infrastructure failure before provider dispatch; warm-up failures are classified the same way. Deterministic regression tests cover missing tooling, invalid configuration, workspace paths, and sandbox failures, with the real platform sandbox exercised by the opt-in integration tests and the standalone CLI tests.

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

## 1o. Cross-platform verification sandboxing (issue #30)

Replaced the macOS-only sandbox with explicit platform backends and fail-closed capability checks (D30). macOS keeps the Seatbelt profile with targeted denials and runtime probes. Linux uses an unprivileged re-exec helper that applies `PR_SET_NO_NEW_PRIVS`, a Landlock ABI >= 4 allowlist (system roots read/execute, workspace/cache/temp read/write, selected devices, TCP bind/connect denied on all addresses) and a seccomp filter (denies non-native compat/x32 syscall tables, UDP/raw/non-TCP socket protocols, ptrace/process_vm, mount API/namespace entry, bpf, io_uring, and path- and fd-based chmod/chown/utime, xattr set/remove, and inode-flag ioctls; see D30) before replacing itself with the configured command; no writable profile file is used. Unsupported operating systems, kernels, and architectures fail closed; Linux requires amd64 or arm64 and Linux 6.7+ with Landlock enabled. Provider and workflow preflight now probe profile validity, workspace/cache writes, denied outside/shared-temp writes, denied external and Ollama TCP connections (with permission-denial evidence and zero accepted connections), and sandboxed executable visibility, with Linux path-membership checks; provider preflight additionally probes read denial with a canary. Deterministic tests cover profile/spec validation, seccomp filter policy evaluation, probe failures, and preflight behavior; opt-in integration tests cover baseline verification, confinement, process cleanup, real toolchain execution (Python), Linux `/proc` secret isolation and UDP denial, and standalone CLI workflows on both platforms. Preflight digests include platform backend identity (Linux includes architecture), so existing `detent preflight` records must be refreshed after upgrading.

## 1p. Standalone packaging and distribution (issue #29)

Added `detent version`/`--version` (stamped via `-ldflags -X main.version`; `dev` for source builds), `make dist VERSION=vX.Y.Z` (`scripts/release`, stdlib Go) producing deterministic `detent-<version>-<os>-<arch>.tar.gz` archives for darwin/linux on amd64/arm64 plus the published `install.sh` installer asset with `SHA256SUMS`, and a tag-triggered `release.yml`. Archives bundle the binary with the tracked skill tree; skill discovery resolves executable symlinks, and installed releases auto-discover operator `.env` from the stable install prefix so configuration survives upgrades. Tests cover version output, byte-identical rebuilds, archive/installer contents, clean install from release assets, upgrade with rollback copy, symlink skill discovery, stable prefix `.env` discovery across upgrades, idempotent reinstall, and checksum tamper refusal. Unsigned archives and no Windows support are documented limits; Linux archives use the Landlock/seccomp verification sandbox (D30) when supported. See D31.

## 1q. Approval reuse and empty-diff skip (issue #2)

Reuse of an unchanged task approval and skipping approval for an empty diff, disabled under `strict`. See D19 and PRD FR-4.

## 1r. One-shot workflow execution (issue #11)

`detent run`/`resume` is the single documented entry point through release readiness, pausing only at approval/clarification checkpoints, safe stop, or failure. `Engine.Progress` writes generic `progress:` lines (task started/completed/failed, retry, fallback, replan) to stderr without provider output, and failed runs print a `Recovery:` line naming `detent timeline`/`status`/`resume`. Progress is task-level only; gates are unchanged.

## 1s. Metrics, usage, timeline, and report (issues #22-#27)

Provider performance by origin/provider/model/profile/skill with latency distributions and recovery rates (#22, `internal/state/performance.go`); provider-reported token usage and cost with reported, estimated, and unavailable cost kept separate (#23, `usage.go`); operator wait for approvals and clarifications (#24, `waits.go`); observed concurrency with labeled critical-path and potential-parallelism estimates (#25, `parallel.go`); `detent timeline` (#26, `timeline.go`); and `detent report` (#27, `report.go`). All are derived from `events.jsonl`; see PRD FR-8. Filters, time windows, and telemetry export (#28) are parked (section 3).

## 1t. Verification and workflow-cost improvements (issues #17, #54, #55, #57, #73, #74, #91)

Language-independent verification examples (`examples/stacks`, `make verify-stacks`, #17); parallel independent workflow tests and golden scenarios (#54); one combined race-and-coverage test pass in `make verify` (#55); no duplicate full gate runs in `project-pickup` (#57); preflight diagnostics for sandbox and Claude fallback failures (#73, #74); Go toolchain 1.27.5 (#91). See D14, D15, and `docs/GIT-WORKFLOW.md`.

## 2. Current verification gates

- `make verify` (alias of `make verify-linux`): the complete platform-independent gate used by Ubuntu CI and the release workflow: skill/symlink validation, setup-script tests, gofmt check, `go vet`, one combined `go test -race -coverprofile=build/coverage.out ./...` pass, and build verification; on Linux it also runs the real Landlock/seccomp sandbox integration tests.
- `make verify-macos`: macOS-only checks (Seatbelt sandbox, workspace/process/TTY, setup-script portability). Run locally by the pre-push hook and recorded against the final PR head; macOS CI is on demand and for release tags only (D14, D15, `docs/GIT-WORKFLOW.md`).
- `make install-hooks`, `make install-skills`, `make install-config`: repository-local hooks, idempotent skill symlinks, and `.env` creation.
- `make dist VERSION=vX.Y.Z`: reproducible release archives (D31). `make verify-stacks`: opt-in stack-example sandbox verification.
- `make smoke`: opt-in read-only real-provider smoke test; consumes provider quota and is never run automatically.
- `make preflight`: builds and runs the fail-closed real-provider and sandbox preflight inside the Detent checkout; run `detent preflight` from a target repository root for that target.
- Deterministic tests must not require network, credentials, or local machine state; real-sandbox integration tests are opt-in (`RUN_SANDBOX_VERIFY=1`) on macOS and run in `make verify-linux` on Linux, while the standalone CLI test skips only when the host platform sandbox is unsupported.

## 3. Roadmap status

Every backlog issue is closed. Items marked **Implemented** are delivered (sections 1a-1t and the cited decisions). Items marked **Parked** were closed as not planned: Detent is staying small and focused on working one issue end to end, and each can be reopened if a concrete need appears. Parked items are not implemented and have no design commitment.

| Item | Status | Scope summary |
| --- | --- | --- |
| GitHub Issues and pull request integration | Implemented | Issue input and authorized comments (#15, D25); approved branch/PR delivery and status reporting (#16, D27). Issue edits remain out of scope. |
| One-shot execution | Implemented | Single documented run entry point, progress lines, and recovery output (#11, section 1r). |
| Noninteractive clarification | Implemented | Operator answers bound to a per-checkpoint token (#12, D4). |
| Workflow visualization | Implemented | Read-only `detent graph` (#13, D29). |
| Metrics and provider performance | Implemented | Performance, token usage/cost, wait times, parallelism, timeline, and report (#22-#27, section 1s). |
| Metrics filters, time windows, telemetry export | Parked | #28. |
| Cross-platform sandboxing | Implemented | macOS Seatbelt and Linux Landlock + seccomp with fail-closed probes (#30, D30). |
| Standalone distribution | Implemented | Reproducible archives and checksum-verified install (#29, D31). |
| Reusable workflow templates | Parked | #14. |
| EGM integration as a Detent feature | Parked | #19. EGM remains optional, external, read-only review (D9, D17). |
| Pluggable workflow persistence | Parked | #31. State stays local JSON/JSONL. |
| HTTP API and dashboard | Parked | #32. Outside the CLI-only design. |
| Distributed execution | Parked | #33. State is a single-writer local store. |
| Adaptive model routing | Parked | #34. Explicit operator-configured profiles and task/skill overrides are implemented (#21, D28). |

## 4. Near-term follow-ups (not scheduled)

- Track Apple's deprecation of `sandbox-exec` and evaluate a supported macOS replacement if one becomes available without containers or signing requirements.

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
