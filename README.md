# Detent

Detent is a lightweight agentic software-engineering workflow orchestrator written in Go using only the standard library. It turns a requirement for an **external target repository** into a reviewable engineering outcome: requirements interpretation, architecture and optional brownfield impact analysis, a validated dependency graph, bounded parallel read-only execution, sequential mutating execution, human approval and clarification checkpoints, deterministic verification and policy gates, durable local state and audit events, bounded retries, eligible-failure provider fallback, Git checkpoints and rollback, safe stop/resume, bounded replanning, and approved workspace output application.

Deterministic Go code owns scheduling, state transitions, approvals, budgets, policy, verification, audit, and metrics. Claude Code performs the engineering work. Detent contains no target application business logic; each target repository declares its verification commands and authorized write scopes in `detent.json`.

## Capability status

**Implemented** means covered by production code and deterministic tests; **Partial** means implemented with a documented limit; **Parked** means closed as not planned and not implemented. [docs/PLAN.md](docs/PLAN.md) lists parked items.

| Area                                                                                                                                       | Status                 | Current state                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| ------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| CLI and workflow engine | Implemented | Single Go standard-library executable `detent` (`version`, `preflight`, `run`, `resume`, `approve`, `reject`, `answer`, `apply`, `publish`, `pr`, `pr-status`, `list`, `status`, `metrics`, `timeline`, `report`, `graph`). No HTTP/REST API, daemon, or plugin system. |
| Lifecycle and task graph                                                                                                                   | Implemented            | Seed stages (`requirements`, optional `impact`, `architecture`, `planning`), strict plan validation, dependency-ready scheduling, required lifecycle coverage, release join.                                                                                                                                                                                                                                                                                                                                                                                    |
| Parallel execution | Implemented | Up to two dependency-ready read-only tasks execute concurrently per batch; mutating, high-impact, and approval-requiring tasks run exclusively; joins use explicit dependencies. Limit is fixed in code, not configurable. |
| Providers                                                                                                                                  | Implemented            | One-shot Claude Code `-p` harness with role-configurable provider identity: default primary Ollama-hosted Claude (DeepSeek `deepseek-v4.1-flash:1214-cloud`), default fallback native Claude Code (`sonnet`); either identity can fill either role. Optional independent reviewer provider and ordered comma-separated model list route lifecycle `review` tasks through a separate binding, cycling models in configured order; unset keeps primary routing and labels review not independent. Optional validated named provider profiles and task/skill routing overrides select profiles by precedence with persisted resume routing and fail-closed preflight. Deterministic mock included. Preflight is fail-closed. Real runs require local CLIs and a supported verification sandbox (macOS Seatbelt; Linux Landlock ABI >= 4 plus seccomp on amd64/arm64). |
| Target configuration                                                                                                                       | Implemented            | `detent.json` in the target repository root configures format/verify/verify-all/baseline/warm commands, report paths, authorized write scopes, extra protected paths, and brownfield paths. Commands are argv arrays executed without a shell.                                                                                                                                                                                                                                                                                                                  |
| Human approvals | Implemented | TTY prompts and noninteractive `approve`/`reject` with a per-checkpoint operator token bound to workflow, revision, kind, subject hash, and task where present. Operator-selected approval policies (`--approval-policy strict|standard|bounded_autonomous`) validate before execution and persist with each workflow and approval decision; write-scope, apply, stale-approval, high-impact task, and release boundaries stay unconditional. |
| Clarifications                                                                                                                             | Implemented            | Blocking `open_questions` checkpoint with max two rounds, state/event recording, and requirements rerun. TTY prompts and noninteractive `answer` with a per-checkpoint operator token bound to workflow, revision, task, round, and per-question identity.                                                                                                                                                                                                                                                                                                           |
| Retry, fallback, rollback                                                                                                                  | Implemented            | Bounded attempts, corrective feedback, quota/availability classification with bounded retry-after/reset cooldowns, one eligible-failure fallback attempt (including early fallback when a provider reset exceeds the cooldown bound), checkpoint rollback, configurable infrastructure-failure fail-fast.                                                                                                                                                                                                                                                       |
| Stop, resume, recovery                                                                                                                     | Implemented            | Process-group cancellation, graceful stop budget restore, dirty-workspace recovery, failed-workflow resume with remaining budget for eligible tasks; non-recoverable policy/security/limit/infrastructure failures refuse reopen. Single-writer; no distributed locking.                                                                                                                                                                                                                                                                                        |
| Replanning                                                                                                                                 | Implemented            | Review `CHANGES_REQUIRED` or changed upstream digest triggers a bounded replan (max two plan revisions); a rejecting review can name affected tasks so unaffected ones are reused.                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| Policy and verification                                                                                                                    | Implemented            | Write-scope, authorized-scope, protected-path, secret scan, read-only integrity, isolated source baseline snapshots with conflict-aware source checks, sandboxed formatting and configured verification, release evidence. Verification sandbox supports macOS Seatbelt and Linux Landlock + seccomp with fail-closed capability checks.                                                                                                                                                                                                                                                                                                  |
| State, audit, metrics                                                                                                                      | Implemented            | Atomic local `state.json`, per-workflow baseline snapshot ownership, append-only `events.jsonl`, hashed artifacts, redacted provider outputs, optional immutable-ID display names, `list`, `status`, event-derived `metrics`, per-workflow `report` (Markdown/JSON). No reporting UI.                                                                                                                                                                                                                                                                                                           |
| Skills                                                                                                                                     | Implemented            | Eight canonical lifecycle skills plus the manually invoked operator skills `skill-review` (read-only review utility) and `project-pickup` (GitHub Project issue workflow) in `.agents/skills/`, relative Claude Code symlinks in `.claude/skills/`, `AGENTS.md` canonical, `CLAUDE.md` imports it. EGM remains external and optional.                                                                                                                                                                                                                           |
| Standalone packaging | Implemented | Extracted Go module `github.com/imhttran/Detent`, executable `detent`, standalone Makefile/CI/hooks/skills/docs, example target repository, mock end-to-end test, and reproducible darwin/linux release archives with a checksum-verified installer (`make dist`, D31). |
| HTTP API / web UI | Parked (out of scope) | No HTTP interface, dashboard, database, queue, RBAC/SSO, or external services (issue #32 closed as not planned). |
| GitHub integration                                                                                                                         | Implemented            | Optional explicit issue input (`run --issue <owner>/<repo>#<number>`), operator-authorized idempotent progress/result comments (`--issue-publish`) on only that issue, and explicitly approved branch/pull request delivery (`detent pr`) with live CI and review status (`detent pr-status`); untrusted issue text framing, least-privilege token from trusted configuration, offline mock (`--github-mock`). No issue editing/closing/assignment, force-push, or auto-merge.                                                                                                                                                                                                                                      |
| Workflow templates, EGM integration, metrics filters and telemetry export, pluggable persistence, distributed execution, adaptive routing | Parked | Closed as not planned (issues #14, #19, #28, #31, #33, #34). |

## Architecture

```mermaid
flowchart LR
    OP([Operator or supervising agent]) --> CLI[detent CLI]
    CLI --> ENG[Workflow engine]
    ENG --> CFG[detent.json target config]
    ENG --> SKILLS[Canonical lifecycle skills]
    ENG --> PROV[Provider adapter]
    PROV -->|primary role (default Ollama DeepSeek)| PRIMARY[Ollama-hosted Claude one-shot]
    PROV -->|eligible failure fallback (default Claude Sonnet)| FALLBACK[Claude Code one-shot]
    PROV -->|tests and dry runs| MOCK[Deterministic mock provider]
    ENG --> WS[Isolated Git workspace copy]
    WS --> VERIFY[Configured format and verification commands]
    VERIFY --> SB[Platform verification sandbox]
    WS -->|release-approved apply| REPO[(Target repository)]
    ENG -->|explicitly approved PR delivery| GHAPI[GitHub Issues and PR API]
    ENG --> STATE[State, events, artifacts, metrics]
    OP -->|status, approve, reject, answer| STATE
```

Detent is organized into small standard-library packages:

| Package              | Responsibility                                                                                                                                                                                             |
| -------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `cmd/detent`         | CLI parsing, exit codes, signal context, target config and skills discovery, operator commands.                                                                                                            |
| `internal/config`    | Strict `detent.json` loading and validation for verification commands, reports, authorized write scopes, protected paths, and brownfield paths.                                                            |
| `internal/github`    | Least-privilege GitHub Issues and pull request REST client (linked issue read/comments, approved commit/branch/PR creation, CI/review read), trusted token resolution, explicit reference/branch validation, and deterministic offline mock. |
| `internal/workflow`  | Workflow lifecycle, task graph validation, scheduling, approvals, clarifications, retries, fallback, rollback, replanning, stop/resume, release gate, apply, prompt construction, sandbox verifier.        |
| `internal/provider`  | Provider request/response contract, role-bound Claude Code and Ollama invocation, provider-specific environment isolation, preflight, error classification, redaction, deterministic mock script provider. |
| `internal/workspace` | Isolated workspace copy, baseline snapshots, Git checkpoints/rollback/conflict-aware apply, policy checks, secret scan, process-group runner, platform sandbox profiles (macOS Seatbelt, Linux Landlock + seccomp), sandbox probes.                       |
| `internal/state`     | Atomic `state.json`, append-only event log, artifact storage/digests, workflow IDs, event-derived metrics.                                                                                                 |
| `internal/skill`     | Canonical lifecycle skill loading/validation, strict result parsing, result status rules, Claude JSON schema generation.                                                                                   |

Detent does not implement a custom LLM conversation loop, tool dispatcher, MCP server, or shell tool. Each task is one fresh-context provider invocation; deterministic code owns all workflow decisions.

### Workflow state machine

```mermaid
stateDiagram-v2
    [*] --> running
    running --> running: task batch / retry / replan
    running --> awaiting_human: approval or clarification checkpoint
    awaiting_human --> running: decision recorded or clarification answered
    running --> stopped: SIGINT/SIGTERM
    stopped --> running: resume
    running --> completed: release approved
    running --> failed: exhausted budget / policy / infrastructure
    failed --> running: resume with remaining budget
    completed --> [*]
```

### Workflow dependency and parallelism

A planned workflow such as the example target has independent read-only tasks that run concurrently and mutating tasks that run exclusively:

```mermaid
flowchart TD
    REQ[requirements · read-only] --> ARCH[architecture · read-only]
    ARCH --> PLAN[planning · read-only]
    PLAN --> IMPL[impl · mutating]
    IMPL --> TESTS[tests · read-only]
    IMPL --> DOCS[docs · mutating]
    TESTS --> RA[review-a · read-only]
    TESTS --> RB[review-b · read-only]
    DOCS --> RA
    DOCS --> RB
    RA --> REL[release · read-only]
    RB --> REL
```

- Only tasks whose dependencies are `done` are eligible. Incomplete seed tasks block planned tasks until seed stages finish.
- If any ready task is mutating, `high_impact`, or requires an approval checkpoint under the active policy, exactly one runs exclusively. Approval-requiring tasks never share a batch, so two results cannot compete for the single pending checkpoint.
- If only read-only tasks that need no approval are ready, at most two run concurrently in one batch; batches synchronize before results are processed; dependencies implement joins.
- Planned tasks must include at least one task of each of `implementation`, `testing`, `documentation`, `review`, and `release`, with exactly one `release` task; at least one `implementation` task must be mutating, and `review` and `release` tasks are always read-only; `release` must transitively depend on every other planned task. Testing tasks must transitively depend on every implementation task, and review tasks must transitively depend on every mutating and testing task. Mutating task write scopes must cover every path required by any configured planning constraint they trigger; Detent rejects the plan instead of broadening a scope. Invalid DAGs (unknown dependencies, cycles, duplicate keys, seed-key collisions, invalid skills or write scopes, scopes outside authorized scopes, unmet planning constraints, missing verification handoffs, missing required stages, or a release task that is not the join) are rejected before approval or mutation.
- `detent graph <workflow-id|name> [--format mermaid|json]` renders the persisted validated plan as a local dependency graph with task status, revision, joins, computed ready/parallel-ready eligibility, and pending checkpoints; it reads state only and never implies execution that did not occur.

## Installation and setup

### Prerequisites

- Go matching [`go.mod`](go.mod) (verified locally with Go 1.27.5).
- Git and GNU Make.
- For real-provider runs: `ollama` with existing Ollama authentication (default primary role) and `claude` (Claude Code) with an existing subscription login (default fallback role). Either provider identity can be bound to either role. No Anthropic API key or Codex CLI is required.
- Sandboxed verification requires a supported sandbox: on macOS, `/usr/bin/sandbox-exec` (Seatbelt); on Linux, kernel 6.7+ with Landlock ABI >= 4 (`CONFIG_SECURITY_LANDLOCK`) and amd64 or arm64. Unsupported platforms, kernels, and architectures fail closed at preflight with an actionable error. Sandbox network probes require `/usr/bin/curl` or `/bin/curl` (or `/usr/bin/nc` or `/bin/nc`); hosts without one fail closed with an actionable probe detail. Deterministic tests, the mock provider, and the engine itself work without network, credentials, or local machine state; real-sandbox integration tests are opt-in (`RUN_SANDBOX_VERIFY=1`), also run in `make verify-linux` on Linux and `make verify-macos` on macOS, and require `python3` on the sandbox PATH.

### Fresh clone

```sh
make install-hooks     # repository-local core.hooksPath=.githooks
make install-skills    # idempotent Claude skill symlinks
make verify            # complete local gate (skills/scripts, format, vet, race+coverage tests, build)
make build             # builds bin/detent
./bin/detent help
```

`make setup` runs hooks, skills, and local config installation/validation. See [Provider configuration](#provider-configuration) for `.env` handling. `make clean` removes build artifacts and preserves `var/` runtime data. No third-party Go dependencies are used, so `go.sum` is not required.

## Target repository configuration

Run Detent from the target repository root (the directory containing the target Git repository and its `detent.json`). Runtime state is written under the target repository's gitignored `var/` directory. The minimal real example is [examples/target-repo/detent.json](examples/target-repo/detent.json); the block below is an illustrative file showing every field (its `warm`, `baseline`, and `infrastructure_patterns` entries are placeholders that must name executables that exist in your target):

```json
{
    "verification": {
        "warm": ["./scripts/warm.sh"],
        "baseline": ["./scripts/baseline.sh"],
        "format": ["./scripts/format.sh"],
        "verify": ["./scripts/verify.sh"],
        "verify_all": ["./scripts/verify-all.sh"],
        "infrastructure_patterns": ["runner unavailable"]
    },
    "reports": ["reports/verify.txt"],
    "authorized_write_scopes": ["README.md", "notes/"],
    "protected_paths": ["scripts/", "vendor/"],
    "brownfield_paths": ["src/"],
    "planning_constraints": [
        {
            "name": "README changes include change notes",
            "when_writing": ["README.md"],
            "requires": ["notes/changes.md"]
        }
    ]
}
```

- **Commands are argv arrays**, executed directly without a shell with a cleared, cache-isolated environment. `format`, `baseline`, `verify`, and `verify_all` run under the verification sandbox. **`warm` runs outside the sandbox**, with host filesystem and network access, on the unmodified workspace before any agent runs; because it defaults to `verify_all`, set `warm` to a narrow dependency-fetch command if that is not acceptable. `verification.verify` (per mutating task) and `verification.verify_all` (release gate) are required. `format` is optional; `warm` defaults to `verify_all`; `baseline` defaults to `verify`. A relative executable containing `/` is resolved inside the workspace and must not escape it; PATH executables are resolved with the workflow's cache-isolated PATH.
- **`authorized_write_scopes`** is required and non-empty. Planned mutating-task write scopes must be contained within a configured scope, and policy checks reject changed files outside them.
- **`protected_paths`** adds to the built-in protected paths. Each entry covers itself and everything below it, matched without regard to case. `.git`, `.gitignore`, and `.gitattributes` are protected at any depth. Built-ins always include `.git/`, `.github/`, `.githooks/`, `.agents/`, `.claude/`, `scripts/`, `config/`, `var/`, `.detent/`, `Makefile`, `detent.json`, `AGENTS.md`, `CLAUDE.md`, `.gitignore`, `.editorconfig`, and `.gitattributes`.
- **`reports`** lists workspace-relative report paths shown in the release prompt. **`brownfield_paths`** lists existing paths that trigger optional impact analysis, together with requests mentioning "brownfield" or "existing codebase".
- **`planning_constraints`** is optional and declares write-scope couplings (for example, schema changes that require fixture updates, tests, or compilation/build dependencies). Each entry has a `name`, `when_writing`, and `requires` list of repository-relative paths using write-scope syntax (`"/"` means a directory prefix). A mutating task whose write scope touches `when_writing` must cover every `requires` path in that same write scope; otherwise the plan is rejected before approval or mutation, and Detent never broadens a scope automatically. Every `requires` path must be writable within `authorized_write_scopes` and must not be protected. The planning prompt lists configured constraints and instructs the planner to include existing tests, fixtures, and required compilation dependencies.
- The target directory must be the top level of its Git repository and must gitignore `var/`.
- **Infrastructure preflight:** before warm-up, baseline, or any provider dispatch, `run` and `resume` validate the actual workflow workspace and verification configuration: the workspace, cache, and temp paths; every configured command executable using the workflow's workspace-relative and PATH resolution; the verification sandbox profile; writable workspace, cache, temp, and tool cache directories under the sandbox; denial of writes outside them and to shared temp; denial of external and Ollama-port connections; sandboxed executable visibility; and, on Linux, executable membership in the sandbox-readable roots. A failure is recorded as an `infrastructure_failure` verification event and fails the workflow as an infrastructure failure before provider dispatch; it is never retried or passed to fallback. Because preflight runs before `warm`, every configured command executable must already resolve in the workspace copy or workflow PATH.
- Strict JSON is enforced: unknown fields, trailing data, empty commands, escaping paths, and missing required fields are rejected before any task runs.

Skills are loaded from the Detent checkout, not from the target repository. Detent finds `.agents/skills` via `DETENT_HOME` (recommended when running a built binary outside this repository), then ancestors of the executable. The target repository (the working directory) never supplies them implicitly. Keep `DETENT_HOME` pointing at this repository when orchestrating external projects.

## Provider configuration

Provider selection is independent of execution role: primary and fallback each bind a provider identity (`claude` or `ollama`) and a model. Lifecycle `review` tasks can additionally bind a separate reviewer provider identity and an ordered list of reviewer models; when reviewer settings are unset, review tasks keep the primary routing. Operators can also define validated named provider profiles and explicit task/skill routing overrides. Built-in defaults are:

| Role     | Provider | Model                            | Invocation                                                                  |
| -------- | -------- | -------------------------------- | --------------------------------------------------------------------------- |
| Primary  | `ollama` | `deepseek-v4.1-flash:1214-cloud` | `ollama launch claude --model <model> --yes -- <same Claude Code flags>`    |
| Fallback | `claude` | `sonnet`                         | `claude --model <model> <Claude Code flags>`                                |
| Reviewer | unset    | unset                            | Optional provider with one model or comma-separated ordered list cycling in order; unset routes review through primary and labels it not independent |

Configuration resolves in this precedence order (highest first): explicit CLI options (`--primary-provider`, `--primary-model`, `--fallback-provider`, `--fallback-model`, `--reviewer-provider`, `--reviewer-model`, `--fallback-enabled`), existing process `DETENT_*` environment variables, Detent's operator-controlled `.env`, legacy `ORCHESTRATOR_*` environment variables, then built-in defaults.

| Variable                   | Default                          | Notes                                                                                                                                                          |
| -------------------------- | -------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DETENT_PRIMARY_PROVIDER`  | `ollama`                         | Primary provider identity: `claude` or `ollama`.                                                                                                               |
| `DETENT_PRIMARY_MODEL`     | `deepseek-v4.1-flash:1214-cloud` | Primary model argument.                                                                                                                                        |
| `DETENT_FALLBACK_PROVIDER` | `claude`                         | Fallback provider identity: `claude` or `ollama`.                                                                                                              |
| `DETENT_FALLBACK_MODEL`    | `sonnet`                         | Fallback model argument.                                                                                                                                       |
| `DETENT_REVIEWER_PROVIDER` | unset                            | Optional reviewer provider identity (`claude` or `ollama`); must be set together with `DETENT_REVIEWER_MODEL`.                                                 |
| `DETENT_REVIEWER_MODEL`    | unset                            | Optional reviewer model or comma-separated ordered list; must be set together with `DETENT_REVIEWER_PROVIDER`. Entries are whitespace-trimmed; empty or invalid entries are rejected; order and duplicates are preserved; review dispatches cycle in order and wrap. |
| `DETENT_PROVIDER_PROFILES` | unset                            | Optional JSON object defining validated named profiles as `{"<name>":{"provider":"claude" or "ollama","model":"<model>"}}`; profile names are lowercase letters, digits, and hyphens (max 32, not reserved built-ins). |
| `DETENT_SKILL_OVERRIDES`   | unset                            | Optional JSON object mapping a lifecycle skill name to `{"primary":"<profile>","fallback":"<profile>"}`; either field may be omitted.                           |
| `DETENT_TASK_OVERRIDES`    | unset                            | Optional JSON object mapping a task key to `{"primary":"<profile>","fallback":"<profile>"}`; either field may be omitted.                                        |
| `DETENT_MODEL_PRICING`     | unset                            | Optional JSON object mapping a provider-reported model name to rates in USD per million tokens (`input_per_mtok`, `output_per_mtok`, `cache_read_per_mtok`, `cache_creation_per_mtok`, each optional and non-negative). Used only to estimate cost when a provider reports tokens but no cost; unset means no estimates. |
| `DETENT_FALLBACK_ENABLED`  | `true`                           | Disables eligible-failure fallback when `false`; still requires a passing fallback preflight record.                                                           |
| `DETENT_MAX_COOLDOWN`      | `2m`                             | Upper bound for provider retry-after/reset cooldowns; longer quota/availability hints trigger eligible fallback early instead of waiting unbounded.            |
| `DETENT_QUOTA_COOLDOWN`    | `30s`                            | Default bounded cooldown for quota errors without retry-after/reset information; clamped to `DETENT_MAX_COOLDOWN`.                                             |
| `DETENT_CLAUDE_BIN`        | `claude`                         | Native Claude Code executable. Bare names resolve via `PATH`; paths containing a separator must be absolute and outside the target/state trees.                |
| `DETENT_OLLAMA_BIN`        | `ollama`                         | `ollama` executable for Ollama-hosted Claude. Bare names resolve via `PATH`; paths containing a separator must be absolute and outside the target/state trees. |
| `DETENT_TASK_TIMEOUT`      | `15m`                            | Go duration for a provider task; invalid/non-positive values fall back to default.                                                                             |
| `DETENT_MAX_TURNS`         | `50`                             | Positive integer max turns; invalid values fall back to default.                                                                                               |
| `DETENT_CONFIG_DIR`        | auto-discovered                  | Optional absolute trusted directory containing `.env`; must not resolve inside the target repository or `var/` workspace state.                                |
| `DETENT_GITHUB_TOKEN`      | unset                            | Optional least-privilege GitHub token for `--issue`/`--issue-publish`, read from process env or trusted `.env`; `GH_TOKEN` then `GITHUB_TOKEN` are fallbacks. Never persisted, logged, prompted, or passed to providers. |
| `DETENT_JAVA_HOME`         | auto-detected Java 21            | Used by sandboxed verification when present.                                                                                                                   |
| `DETENT_HOME`              | auto-discovered                  | Detent checkout containing `.agents/skills`; also the default trusted `.env` directory.                                                                        |
| `OLLAMA_API_KEY`           | unset                            | Forwarded only to the isolated Ollama identity environment when present; never sent to the native Claude identity.                                             |

- **Claude Code for Ollama:** `ollama launch claude` runs the `claude` it finds on Detent's fixed `PATH` (`/opt/homebrew/bin`, `/usr/local/bin`, `/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`), not `DETENT_CLAUDE_BIN`. Install or link Claude Code there; an install only under your home directory is not used. If there is none, Detent never launches Ollama (which would download one): runs that need it are refused, and a default Ollama fallback is disabled.
- **Provider identity vs role:** `claude` and `ollama` may be selected for either primary or fallback. Authentication, binary resolution, and environment isolation follow the provider identity, not the role. Effective role bindings and the configured fallback flag are persisted in workflow state and reused on `resume` so an approved workflow keeps its selected provider/model/fallback policy; a scheduled fallback attempt refuses dispatch if fallback is disabled or no current passing fallback preflight exists. Real-provider workflows created before bindings were saved cannot be resumed; finish them with the version that started them, or start a new run.
- **Quota-aware cooldown and fallback:** Provider errors are classified as `quota` (HTTP 429, rate limit, usage limit), `unavailable` (transient 5xx/network/overload), or `timeout`, distinct from task failures such as `invalid_output`, `verify_fail`, and `result_failed`. Provider `retry_after`/`resets_at` fields and common text retry-after/reset messages are parsed into cooldown hints. Cooldown deadlines are bounded by `DETENT_MAX_COOLDOWN`, persisted in workflow state, and shared across concurrent tasks; a quota error without a hint uses `DETENT_QUOTA_COOLDOWN` (clamped to the max). When a provider reset exceeds the bound, an eligible configured fallback runs before remaining primary attempts instead of waiting; cooldown waits never increase per-task attempt budgets or the existing single fallback attempt. Review tasks still never fall back.
- **Independent reviewer binding:** Lifecycle `review` tasks (including retries and follow-up reviews after remediation or replanning) can use a separately configured provider identity and ordered model list through `DETENT_REVIEWER_PROVIDER`/`DETENT_REVIEWER_MODEL` or `--reviewer-provider`/`--reviewer-model`, resolved with the same precedence and validated with the trusted configuration. `DETENT_REVIEWER_MODEL` accepts one model or a comma-separated ordered list under one provider; entries are whitespace-trimmed, empty or invalid entries fail validation, and configured order and duplicates are preserved. Every lifecycle `review` dispatch whose effective route is the configured `reviewer` profile advances to the next entry in exact configured order and wraps; the next index is persisted in workflow state, continues deterministically on `resume`, and is not reset by replanning, while retries advance like any other dispatch. Reviews remain read-only and reuse provider identity, binary resolution, authentication, and environment isolation. When reviewer settings are unset, review tasks keep the primary routing and the review record labels the review not independent (same-model review). When configured, the reviewer provider and ordered model list are persisted in workflow state and reused on `resume`; each review is labeled independent only when its selected binding differs from the primary binding, the enabled fallback binding, and every non-review task's effective binding. Invalid or partial reviewer settings fail validation, and a configured reviewer requires a current passing `detent preflight` record for every listed model (profile `reviewer`); a missing, stale, unavailable, or failed record for any entry refuses real runs. Unavailable reviewer providers, timeouts, invalid output, and other reviewer failures fail the review task closed with an actionable error: review tasks never fall back to the implementation primary or fallback provider and have no reviewer-specific fallback configuration. Mock runs record the actual `mock` provider/model and `MOCK` (or `CONTROLLED_FAULT`) origin while dispatching through the configured reviewer profile.
- **Provider profiles and task/skill routing overrides:** `DETENT_PROVIDER_PROFILES`, `DETENT_SKILL_OVERRIDES`, and `DETENT_TASK_OVERRIDES` are optional JSON-valued settings resolved from process `DETENT_*` environment variables or the trusted `.env` (legacy `ORCHESTRATOR_*` names remain fallback compatibility). Named profiles bind only a validated provider identity (`claude` or `ollama`) and model with the same rules as primary/fallback/reviewer bindings; profile names must match `^[a-z][a-z0-9-]{0,31}$` and cannot be reserved built-in or adapter names (`primary`, `fallback`, `reviewer`, `mock`, `controlled_fault`). Unknown JSON fields, trailing data, invalid skill or task-key names, empty overrides, unknown profile references, and fallback overrides for the `review` skill fail validation before any workspace or provider work; profiles cannot define commands, binaries, or extra arguments, and model validation rejects flags, whitespace, and control characters so configuration cannot inject provider arguments. Overrides select optional `primary` and/or `fallback` profile names; the omitted field keeps the lower-precedence value. Routing precedence is task override > skill override > role default: other skills default to `primary` and `review` defaults to the configured `reviewer` profile when set, else `primary`; fallback attempts default to `fallback` and a task or skill fallback override replaces it. Review tasks are never fallback-eligible, and a task override that selects fallback for a review task fails the workflow closed. Effective profiles and overrides persist in workflow state and are reused on `resume`; later environment or `.env` changes never alter a started workflow, and invalid persisted routing fails resume closed. `detent preflight` probes override-referenced profiles, and real runs require current passing records for primary, a configured reviewer, and every explicitly referenced override profile; a missing or unavailable explicitly referenced fallback profile fails closed, while a missing default fallback record disables fallback as before. Task, fallback, and error events record the resolved profile name, provider identity, and model (fallback events record the resolved `from`/`to` profiles), and event-derived metrics group attempts by profile.
- **Native Claude identity:** `claude --model <model>` uses the existing Claude Code subscription login. No Anthropic API key is required or read; `ANTHROPIC_API_KEY` and `ANTHROPIC_AUTH_TOKEN` are never forwarded.
- **Ollama identity:** `ollama launch claude --model <model> --yes -- <same Claude Code flags>` runs with an isolated temporary `HOME`, `CLAUDE_CONFIG_DIR`, and `TMPDIR`; global `~/.ollama` and Claude settings are not modified. `OLLAMA_API_KEY` is forwarded only for this identity when present in the process environment.
- **Mock:** deterministic script provider selected with `--provider mock --mock-script <file>` for automated tests and dry runs, labeled `MOCK`; controlled faults are labeled `CONTROLLED_FAULT`. Error entries accept `timeout`, `unavailable`, `quota`, `policy`, `invalid_output`, or `provider`; quota/unavailable entries may set `retry_after` (Go duration or seconds) and `reset_at` (RFC3339) to exercise cooldown and early-fallback paths deterministically.
- **`.env` handling:** `make install-config` creates `.env` from the tracked `.env.example` when missing, preserves existing content, sets `0600`, and never touches global shell configuration. `.env` is gitignored; `.env.example` is tracked and contains no credentials. Detent parses `.env` as data (`KEY=value`, comments, optional `export` and quotes); it never sources or executes it, ignores unknown keys, and never copies them into provider environments. The file is loaded only from the trusted Detent configuration directory (`DETENT_CONFIG_DIR`, else `DETENT_HOME`, else the stable install prefix `<prefix>` for a binary installed via `<prefix>/bin/detent`, else an executable ancestor containing `.agents/skills`). `DETENT_CONFIG_DIR`/`DETENT_HOME` and explicit config directories must be absolute; explicit config directories equal to, inside, or symlinked into the target repository or `var/` workspace state are rejected, and `.env` symlinks or non-regular files are refused. An auto-discovered Detent home may equal the checkout root when Detent is run on itself; the target repository or workspace never supplies `.env`.
- **Legacy compatibility:** legacy `ORCHESTRATOR_*` variables are read at precedence level 4. When any legacy setting (role or reviewer model/provider, binary, timeout, max-turns, fallback-enabled, or cooldown) is the effective source and no higher-precedence value overrides a field, unspecified role defaults use the original legacy pairing: primary `claude`/`sonnet`, fallback `ollama`/`deepseek-v4.1-flash:1214-cloud`. Explicit CLI, process `DETENT_*`, or `.env` values still win per field. Legacy bin, timeout, max-turn, fallback-enabled, and cooldown names map directly.
- **Watcher / LaunchAgent:** Detent has no built-in watcher, daemon, or macOS LaunchAgent. Any external watcher or optional LaunchAgent wrapper must set `DETENT_HOME` (or `DETENT_CONFIG_DIR`) to the same trusted Detent directory and invoke `detent`, so it resolves the same provider configuration; it must not duplicate or inject secrets.

Per-task invocation (prompt on stdin):

```text
# Native Claude identity
claude --model <model> -p --output-format json --json-schema <schema> \
  --safe-mode --setting-sources project --strict-mcp-config \
  --tools Read,Grep,Glob --permission-mode dontAsk \
  --no-session-persistence --max-turns <n>

# Ollama identity (model is supplied to ollama; Claude flags follow --)
ollama launch claude --model <model> --yes -- \
  -p --output-format json --json-schema <schema> \
  --safe-mode --setting-sources project --strict-mcp-config \
  --tools Read,Grep,Glob --permission-mode dontAsk \
  --no-session-persistence --max-turns <n>
```

Mutating tasks add `Edit,Write` to `--tools` and keep `--permission-mode dontAsk`. `--allowedTools` lists one `Edit(...)` rule per entry of the task's approved write scope (Claude Code applies `Edit` rules to `Write` too), and `--disallowedTools` lists the protected paths, so an edit outside the scope is refused before it happens. A write scope that cannot be written as a literal rule (it contains `?`, a backslash, a control character, a comma or space after a closing parenthesis, or a path segment that starts or ends with a space, or it lists a path below an entry without a trailing slash) is rejected when the plan is validated. The diff check after the run is unchanged and stays authoritative (D32). There is no shell tool and no MCP server. Provider subprocess environments are allowlisted; outputs, errors, and prompts are redacted for secret values and token-shaped strings before storage or audit. Every attempt records its profile, provider identity, and model in events and state; ordered reviewer-model cycling persists its next index in workflow state and records the selected model per attempt; review tasks also record `review_independent` and `duration_ms` in task/attempt events. Metrics aggregate attempts by origin, provider, and model and expose reviewer attempts by origin, provider, and model plus reviewer outcomes and total reviewer duration.

`detent preflight` is mandatory before any real-provider workflow and fails closed with no override. It validates the canonical skill tree before provider probes (metadata, shared contract coverage, relative Claude symlinks, discovery precedence, and `AGENTS.md`/`CLAUDE.md` compatibility), then validates authentication and a schema-valid reply, reported tools/MCP/plugins/hooks, denied read and write canaries outside the workspace, enforcement of a task write scope for both `Edit` and `Write`, clean cancellation, and the platform sandbox probes. A failed provider probe reports an actionable, redacted reason, including structured error text returned on stdout when stderr is empty. Tool-call probes report a required call that was not attempted separately from a forbidden action that succeeded or was not denied. Not-attempted probes and read-only probes that hit the turn limit retry a small fixed number of times (three total attempts) and still fail closed when unproven; a forbidden action that succeeds or is not denied fails immediately without retry. An unproven failed rerun preserves an existing passing record with the same key, while a real enforcement failure always replaces it (D35). Records are saved to `var/preflight.json`, keyed by profile, provider identity, CLI version, model, argument templates, and sandbox profile digest. For an Ollama profile the CLI version covers both Ollama and the Claude Code that `ollama launch claude` runs, so upgrading either makes the record stale. A missing or stale primary record refuses real runs; when reviewer settings are configured, a missing, stale, unavailable, or failed `reviewer`-profile record for any listed reviewer model also refuses real runs; fallback is disabled when `DETENT_FALLBACK_ENABLED=false`, its provider CLI is unavailable, or no passing fallback record exists. This provider preflight is separate from the automatic infrastructure preflight that `run` and `resume` run against the actual workspace and verification configuration before any provider dispatch. Real-provider smoke tests are opt-in and read-only:

```sh
make smoke
# or: RUN_PROVIDER_SMOKE=1 go test ./internal/provider -run TestProviderSmokeReadOnly -v
```

## CLI commands

```text
detent preflight [--primary-provider claude|ollama] [--primary-model <model>] \
  [--fallback-provider claude|ollama] [--fallback-model <model>] \
  [--reviewer-provider claude|ollama] [--reviewer-model <model[,model...]>] [--fallback-enabled <true|false>]
detent run --request <text|@file> | --issue <owner>/<repo>#<number> [--issue-publish] [--github-mock <file>] \
  [--name <name>] [--approval-policy strict|standard|bounded_autonomous] [--provider claude|mock] [--mock-script <file>] \
  [--primary-provider claude|ollama] [--primary-model <model>] \
  [--fallback-provider claude|ollama] [--fallback-model <model>] \
  [--reviewer-provider claude|ollama] [--reviewer-model <model[,model...]>] [--fallback-enabled <true|false>] \
  [--inject-fault <skill>:<attempt>:<timeout|invalid_output|verify_fail|out_of_scope|changes_required>]...
detent list
detent version
detent resume <workflow-id|name>
detent approve <workflow-id|name> --kind <design|plan|task|release> \
  --revision <n> --subject-hash <hash> --token <token> [--task <key>] [--feedback <text>]
detent reject <workflow-id|name> --kind <design|plan|task|release> \
  --revision <n> --subject-hash <hash> --token <token> --feedback <text> [--task <key>]
detent answer <workflow-id|name> --revision <n> --task <key> --round <n> --token <token> \
  --answer <question-id>=<answer> [--answer <question-id>=<answer>]...
detent apply <workflow-id|name>
detent publish <workflow-id|name>
detent pr <workflow-id|name> --base <branch> [--head <branch>] [--repository <owner>/<repo>] \
  [--title <title>] [--approve --subject-hash <hash>] [--github-mock <file>]
detent pr-status <workflow-id|name> [--repository <owner>/<repo>] [--github-mock <file>]
detent status <workflow-id|name>
detent metrics
detent timeline <workflow-id|name>
detent report <workflow-id|name> [--format markdown|json]
detent graph <workflow-id|name> [--format mermaid|json]
```

Exit codes: `0` for success, awaiting-human, or safe stop; `1` for an operational failure; `2` for usage or unknown-command/flag errors.

- `--provider` selects the execution adapter: `claude` (the real Claude Code `-p` harness; primary/fallback identities come from provider configuration) or `mock`. The deterministic mock provider is selected with `--provider mock --mock-script <file>`.
- `--issue <owner>/<repo>#<number>` (or `https://github.com/<owner>/<repo>/issues/<number>`) imports one explicit GitHub issue as the workflow requirement instead of `--request`; the two flags are mutually exclusive. The issue is resolved before any workflow state, workspace, or provider work, so fetch failures fail closed with no partial state. Issue title and body are sanitized, bounded, and explicitly framed as untrusted external requirement data in the workflow request and prompts; they are never used to target API calls or commands.
- `--issue-publish` authorizes idempotent progress updates (started, awaiting human checkpoint, stopped) and result updates (completed, failed) as comments on only the linked issue. Comments contain only workflow identity, status, plan revision, and generic stage text — never issue content, diffs, artifacts, provider outputs, or secrets. Duplicate invocations are deduplicated by persisted update key and hidden comment marker; failed updates are recorded (redacted) and retried on the next matching invocation without failing the workflow. A completed or failed workflow cannot rerun that step, so `detent publish <workflow-id|name>` retries its recorded result comment without running any tasks. Without `--issue-publish`, the linked issue is read-only. No issue state, labels, assignment, or other issue is changed. GitHub tokens resolve from `DETENT_GITHUB_TOKEN` (process env or trusted `.env`), then `GH_TOKEN`, then `GITHUB_TOKEN`; a fine-grained token with Issues read access is sufficient without `--issue-publish`, and Issues write access is needed only to publish. Tokens are sent only to `https://api.github.com` over HTTPS; redirects are refused.
- `--github-mock <file>` provides a deterministic offline issue fixture (no token or network). The workflow records the mock path so offline `resume` continues publishing to the mock; use [examples/github-issue-mock.json](examples/github-issue-mock.json). The same file format can include `pull_requests` and `branch_refs` for offline `pr`/`pr-status` tests; see [examples/github-pull-request-mock.json](examples/github-pull-request-mock.json).
- `pr` previews or explicitly approves delivery of a completed, applied workflow as a branch and GitHub pull request. Preview prints the resolved repository, target base and head branches, title, applied diff hash, source HEAD, and approval subject hash without mutating state or calling GitHub; rerun with `--approve --subject-hash <hash>` to record the operator approval bound to that applied diff and target branch and create the branch and PR. Delivery requires the workspace diff and release approval to match the applied record and the source HEAD, fingerprint, and changed-path baseline to be unchanged; it verifies the remote base branch still matches the applied baseline, creates a commit containing exactly the approved changes on top of that baseline, creates a new head branch ref without overwriting, and opens a non-draft pull request associated with the workflow and linked issue URL. It persists pending/failed state for safe retries, adopts marker-matching PRs to prevent duplicates, refuses unrelated open PRs on the same head/base pair, and never force-pushes, merges, or enables auto-merge. The repository resolves from `--repository`, a configured credential-free GitHub `origin` remote (failing closed if origin is configured but invalid), or the linked issue repository when no origin remote is configured; the head branch defaults to `detent/<workflow-id>`.
- `pr-status` reports live pull request state, mergeability, check runs, latest commit status per context, reviews (without bodies), and review-state counts as JSON without mutating state. Tokens for `pr` need Contents and Pull requests write access in addition to Issues read; `pr-status` needs read access to Pull requests, checks, and commit statuses. Tokens are sent only to `https://api.github.com` over HTTPS with redirects refused and are never persisted, logged, prompted, or passed to providers. `--github-mock <file>` supports deterministic offline pull request fixtures and reuses a linked issue mock when omitted.
- `--name` attaches an optional human-readable display label to a workflow without changing its immutable unique ID or any `var/` path. Names are trimmed, must be valid UTF-8, at most 80 characters, and free of control, formatting, line, and paragraph separator characters; blank names are rejected. Duplicate names are allowed. Commands accepting `<workflow-id|name>` match an exact ID first and otherwise require a unique exact name; an ambiguous name fails and lists the matching IDs. Legacy workflows without a name load and resolve by ID as before.
- `--approval-policy` selects the approval profile for a new workflow: `strict`, `standard` (default), or `bounded_autonomous`. The value is validated before any workspace or provider work and persisted with the workflow, every approval decision, and audit events; `resume` reuses the persisted profile. See Approvals and clarifications for the profile rules.

- `run` initializes a workflow under `var/workflows/<id>/`, records its owned immutable source baseline snapshot in `baseline.json`, creates an isolated workspace copy under `var/workspaces/<id>/` (Git directory at `var/workspaces/<id>.git/`), runs the infrastructure preflight, warms and baselines the configured verification commands, then runs the seed stages and validated task graph.
- **One-shot entry point:** `detent run` (then `detent resume` after any pause) is the single entry point from requirement through the release-readiness review. It runs without interruption and pauses only at a required approval or clarification checkpoint (`awaiting_human`, exit `0`), a safe stop, or a failure; every approval, policy, write-scope, and `apply` gate is unchanged. Progress lines (`progress: task_started|task_completed|task_failed|retry|fallback|replan task=<key> attempt=<n> outcome=<o>`) stream to stderr and carry no provider output, feedback, or diffs; stdout stays the status and checkpoint commands. A failed run prints a `Recovery:` line naming `detent timeline` and `detent status`; it names `detent resume` only when the failed workflow is eligible for recovery and otherwise reports why recovery is prohibited and directs the operator to start a new workflow. Deterministic mock-provider tests cover success, clarification, rejection, provider failure, and interrupted execution.
- `resume` continues a stopped, failed-with-budget, or human-pending workflow, consuming recorded approvals and clarification answers noninteractively until the next checkpoint.
- `approve`/`reject` record an explicit operator decision using the pending checkpoint's token and do not advance the workflow; `resume` consumes it. `reject` requires `--feedback`.
- `answer` records explicit operator clarification answers keyed by question identity using the pending checkpoint's token and does not advance the workflow; `resume` consumes them. Answers map to the pending question order, and missing, duplicate, stale, mismatched, or unauthorized submissions are rejected without changing state.
- `apply` applies the release-approved baseline-to-HEAD diff to the target repository with `git apply`; it never commits or stages, and records the applied diff hash and source HEAD in `applied.json`. It allows unrelated source changes when the patch still applies cleanly, rejects conflicting or protected-path changes (requiring a fresh workflow and review), and takes only non-blocking per-path locks for paths in its diff. Pull request delivery rejects source changes after apply.
- `list` prints persisted workflows as JSON in deterministic creation order with ID, optional name, status, plan revision, and timestamps. `status` and `metrics` are read-only JSON output; `metrics` includes the optional name in each workflow summary when recorded at workflow start.
- `report <workflow-id|name> [--format markdown|json]` prints a portable per-workflow report (Markdown by default) built from that workflow's `state.json` and `events.jsonl`: request, requirements task result and task mapping (skill, dependencies, status, attempts, origin, provider/model), approvals, verification and policy-violation counts, outcome, event-derived metrics (the same calculations as `detent metrics`: attempts by origin, provider/verification/operator-wait/parallelism figures, end-to-end and active latency), and limitations such as mock origin, partial status, or open waits. Failed and stopped workflows are reported as such. Request, name, summaries, and errors are redacted (including provider API keys set in the environment) and capped at 300 characters, terminal control and bidirectional characters are shown as `\uXXXX`, and Markdown output escapes markup, HTML, and autolinks; artifact contents, provider output, approval and clarification text, and verification output are never copied, and artifacts appear only as relative path, size, and SHA-256 digest. Requirements have no structured identifiers, so the mapping is the request, the requirements task result, and the plan tasks with their dependencies. Redirect stdout to export a file; the command reads state and writes nothing.
- `graph <workflow-id|name> [--format mermaid|json]` renders the persisted validated plan as a local dependency graph (Mermaid by default, portable JSON with `--format json`): seed and current-revision tasks (plus validated candidate tasks while a plan approval checkpoint is pending) with skill, status, revision, attempts, mutating/high-impact flags, dependency edges and joins, computed `ready_now` and `parallel_ready` eligibility, pending approval/clarification checkpoint markers, and limitations. Edges show required ordering, not observed execution; `ready_now` and `parallel_ready` are computed from persisted statuses, completed dependencies, seed completion, pending checkpoints, and the persisted approval policy, and indicate eligibility rather than dispatched or observed concurrent execution. Titles, names, errors, and checkpoint summaries are redacted and capped at 120 characters; tokens, subject hashes, clarification questions, provider output, and artifacts are never rendered. Text is escaped for Mermaid/JSON and control or bidirectional characters are shown as `\uXXXX`. The command reads state and writes nothing; earlier replan revisions are not reconstructed.
- `timeline <workflow-id|name> [--task <key>]` prints one workflow's events as JSON in durable sequence order: time, type, task, attempt, plan revision, outcome, origin, and selected details. Text details are redacted and capped at 200 characters; feedback, verification output and commands, and subject hashes are never shown. `missing_before` counts sequence numbers absent from the log, and logs that never recorded a plan revision omit it.

Runtime state layout:

```text
var/
  preflight.json
  preflight/
  workflows/<workflow-id>/
    state.json
    baseline.json
    events.jsonl
    artifacts/r<rev>/<task>/a<n>/<name>
    provider/<task>-r<rev>-a<n>-<profile>.stdout.json
    provider/<task>-r<rev>-a<n>-<profile>.stderr.txt
    applied.json
  workspaces/<workflow-id>/
  workspaces/<workflow-id>.git/
  cache/<workflow-id>/
  locks/paths/
```

## Skills installation and discovery

- Canonical lifecycle skills live at [.agents/skills/](.agents/skills/) (the eight Detent-managed task skills plus [CONTRACT.md](.agents/skills/CONTRACT.md)). Detent's planner, result validator, JSON schema, and automatic scheduling accept only these eight lifecycle skills.
- Operator skills are manually invoked skills under [.agents/skills/](.agents/skills/) and set `disable-model-invocation: true` so agent harnesses do not select them automatically; [`skill-review`](.agents/skills/skill-review/SKILL.md) is the read-only review utility and [`project-pickup`](.agents/skills/project-pickup/SKILL.md) is the operator-invoked Phase 1 workflow skill (Preview, Pickup, and Resume modes) for selecting, claiming, implementing, verifying, and opening a pull request for one eligible GitHub Project issue in `Ready` status. `project-pickup` reuses the canonical lifecycle skills and repository verification gates, adds no scheduler, polling service, dispatcher, or Go engine change, and cannot guarantee atomic claiming across concurrent agents. Operator skills are never accepted by the task planner or dispatched automatically.
- [.claude/skills/](.claude/skills/) contains relative symlinks to the skill directories. Claude Code, Ollama-backed Claude Code, and other agents using `AGENTS.md` consume the same canonical content. Provider invocations use `--safe-mode`, so no `CLAUDE.md`, `AGENTS.md`, or rule file is loaded automatically: not from the directories above the workspace, and not from the target itself, whose root instruction file agents are told to read (D34); Ollama-backed Claude uses an isolated temporary `HOME`/`CLAUDE_CONFIG_DIR`, so global `~/.claude` and `~/.ollama` configuration is not modified.
- [AGENTS.md](AGENTS.md) is the authoritative instruction file; [CLAUDE.md](CLAUDE.md) imports it with `@AGENTS.md`.
- `make install-skills` creates missing symlinks idempotently without overwriting conflicts; `make verify-skills` validates lifecycle and operator skills, metadata, shared contract coverage, relative symlinks, `AGENTS.md`, and `CLAUDE.md` read-only. `detent run`, `detent resume`, and `detent preflight` validate the same canonical skill tree before provider dispatch and report all missing or incompatible skills together with remediation (`make install-skills` and `make verify-skills`). Validation rejects undeclared entries in `.agents/skills` or `.claude/skills` that could shadow canonical discovery and requires operator skills to be manual-only while lifecycle skills remain automatically discoverable. Skill-root discovery precedence is `DETENT_HOME`, then executable ancestors, never the target working directory.
- EGM or another external reviewer remains an optional, read-only independent-review mechanism; Detent does not install or run the EGM lifecycle.

## Approvals and clarifications

Approval checkpoints are selected by an operator-chosen profile (`detent run --approval-policy <strict|standard|bounded_autonomous>`, default `standard`):

| Checkpoint | Bound subject |
| ---------- | ------------- |
| `design`   | Architecture result artifact hash |
| `plan`     | SHA-256 digest of the normalized task graph, once per plan revision |
| `task`     | For a `high_impact` read-only task, a hash of its status, summary, findings, and artifacts; for a `high_impact` mutating task, its staged diff hash; under `strict`, every task uses these subjects (mutating tasks use the staged diff hash, including an empty diff) |
| `release`  | SHA-256 hash of the cumulative baseline-to-HEAD workspace diff |

- **`strict`:** every checkpoint kind, including every task (read-only and mutating, high-impact or not), requires a human decision. D19 task approval reuse and empty-diff skips are disabled.
- **`standard` (default):** design, plan, high-impact task, and release checkpoints require a human decision; routine non-high-impact tasks proceed without a checkpoint. D19 task approval reuse and empty-diff skip apply.
- **`bounded_autonomous`:** design and plan checkpoints are auto-approved by the engine as explicit engine-actor approvals bound to the same plan revision and subject hash (recorded with `approval` event `channel: policy`); high-impact task checkpoints and release remain mandatory human decisions. D19 reuse and empty-diff skip apply.
- **Non-bypassable boundaries:** every profile keeps write-scope, authorized-scope, protected-path, secret, read-only integrity, and source-baseline policy checks; stale, duplicate, mismatched, and unauthorized decision rejection; `apply`'s completed-status, release-approval, clean-workspace, and source-conflict checks; and human approval for high-impact task checkpoints and release readiness. Out-of-scope edits are policy violations, never approval candidates.
- **Policy identity:** `--approval-policy` is validated before any workspace or provider work and is persisted on the workflow (`state.json` `approval_policy`), every approval record (`policy`), and start/resume/approval events. `resume` reuses the persisted profile and fails closed if it is invalid; workflows created before policies existed default to `standard`. Policy selection is operator CLI only and is never read from the target repository's `detent.json`.

Every decision binds to workflow ID, plan revision, checkpoint kind, subject hash, and task where present, and records the workflow's approval policy. After a replan under `standard` or `bounded_autonomous`, a `task` checkpoint with the same task and an identical subject hash as an earlier approval is not prompted again: the engine records a new approval at the current revision (actor `engine`, with an `approval` event `channel: reuse`). Under those profiles a high-impact mutating task with an empty diff skips its `task` checkpoint (`approval` event `skipped`); `strict` requires the checkpoint. A later rejection of the same subject blocks reuse; `design`, `plan`, and `release` are never reused or skipped (D19). Stale subjects or old revisions are rejected under every profile; rejection with feedback reruns the producing task within its attempt budget and exhausting the budget fails the workflow. Out-of-scope edits are policy violations, never approval candidates.

- **TTY path:** `run`/`resume` prompt on stdin showing checkpoint details and the staged/cumulative diff where applicable. Typing `yes` approves; non-empty feedback rejects; clarification prompts read one non-empty answer per question. Without a TTY, the workflow persists `awaiting_human` and prints the exact commands.
- **Noninteractive operator path:** per-checkpoint token generated with `crypto/rand`, stored in engine state outside the workspace, shown in `status` and the awaiting message, and never placed in prompts or provider environments. `approve`/`reject` reject missing/wrong tokens, duplicate decisions, stale revisions/subjects, and mismatched workflow/kind/revision/subject/task values without changing state. `answer` binds answers to workflow, revision, task, round, and per-question identity; missing/wrong tokens, duplicate answers, stale revisions/pending states, and mismatched task/round/question values are rejected without changing state. Recorded answers are attributed to the human actor and the task reruns with them after `resume`. The post-apply `pr --approve --subject-hash` command is a separate explicit operator approval bound to the applied diff and target branch; it does not use a pending workflow checkpoint token.
- **Clarifications:** any task result with non-empty `open_questions` blocks downstream work, rolls back mutating tasks, and does not consume an attempt (max two clarification rounds per task per revision). Answers are recorded with question identities and the task reruns with them through either the TTY prompt or noninteractive `answer`; concurrent clarification requests from parallel tasks preserve the pending checkpoint and defer the sibling task.

## Task context

Each provider prompt is assembled and bounded per task: the request, the task objective and write scope, recorded clarifications and prior-failure feedback (never dropped), the approvals recorded for the current plan revision, ancestor artifacts, and workspace context. Each artifact gets up to 12 000 B and may exceed that only with total budget (48 000 B) that later artifacts do not need. Artifacts over budget are truncated or omitted with a notice that keeps their provenance (task, name, plan revision, attempt, sha256) and says the rest is unavailable to the task, since `var/` stays off limits to agents; only tracked-file and diff notices point to the workspace. an artifact from an earlier plan revision is labeled as possibly stale. The assembled prompt is redacted with the provider secret patterns before it leaves Detent. Each attempt records a `prompt` event with `bytes`, `truncated`, and `omitted_artifacts` (shown by `detent timeline`); the prompt text itself is never logged.

## Retry, fallback, rollback, and recovery

- **Attempts:** per task per plan revision, 1–3 (default 2); retries receive corrective feedback and emit `retry` plus recovery events. Verification, invalid-output, and other deterministic failures retry the primary provider only; rejected approvals and `result_failed` never trigger fallback. Provider policy failures fail immediately, including denied reads. A denied `Edit` or `Write` changed nothing, wherever it pointed, so it does not fail the task: the result and the normal gates decide, and a retry is told which edits were denied (D32). Provider errors are classified as quota, availability, or timeout in retry, fallback, `task_failed`, and `provider_cooldown` event details, separate from task-failure classification.
- **Infrastructure failures:** infrastructure preflight, warm-up, baseline, runner errors, and configured `infrastructure_patterns` fail the workflow without retry or fallback. Preflight, warm-up, and baseline failures occur on the unmodified workspace before any provider dispatch; task verification infrastructure failures roll back, emit `task_failed` outcome `infrastructure`, and stop the workflow.
- **Fallback and cooldown:** only `timeout`, `unavailable`, and `quota` are eligible. Quota/availability hints request a bounded cooldown (clamped to `DETENT_MAX_COOLDOWN`; quota errors without a hint use `DETENT_QUOTA_COOLDOWN`); concurrent or resumed tasks wait for the shared profile deadline instead of immediately re-dispatching to a cooling-down provider. If primary attempts are exhausted, or the requested cooldown exceeds the bound, and fallback is enabled (`DETENT_FALLBACK_ENABLED=true`) with a passing fallback preflight record (or the mock test flag), one fallback attempt runs on the configured fallback provider/model without waiting on the primary cooldown. A fallback failure is terminal; the existing attempt budget and single fallback attempt are not increased.
- **Rollback and checkpoints:** successful non-high-impact mutating tasks commit a workspace checkpoint. Any mutating failure, policy violation, verification failure, rejection, stale approval, or graceful stop restores the workspace to its last checkpoint (`git reset --hard` plus clean of untracked non-ignored files). Read-only tasks must leave the workspace clean.
- **Replanning:** review `CHANGES_REQUIRED` or a changed upstream artifact digest after a rerun triggers replanning with a fresh plan approval. At most two plan revisions (initial plus one replan); exceeding the limit fails the workflow. A rejecting review may name the affected code-changing tasks; completed ones it did not name are reused when their spec, inputs, dependencies, write scope, and approval still hold. Read-only tasks always rerun, and `strict` policy reruns everything (D26).
- **Safe stop/resume:** `SIGINT`/`SIGTERM` cancels provider and verification process groups, restores in-flight mutating checkpoints and attempt budgets, persists `stopped`, and is resumable. Failed workflows can resume only when they have no pending checkpoint and every failed task has remaining attempt budget and is recoverable.

## Example execution against an external repository

[examples/target-repo](examples/target-repo/) is a minimal language-independent (shell scripts only) target repository with `detent.json`, verification scripts, and a README/change-note write scope. [examples/mock-script.json](examples/mock-script.json) is a deterministic mock provider script whose plan includes two parallel read-only review tasks.

```sh
make build
export DETENT_HOME="$PWD"            # Detent checkout providing .agents/skills
demo=$(mktemp -d)
cp -R examples/target-repo/. "$demo/"
cd "$demo"
git init -b main && git add -A && git commit -m baseline

# Mock provider; injects one controlled verification fault to exercise rollback + retry.
# Approval policy defaults to standard; --approval-policy strict|bounded_autonomous changes checkpoint friction.
"$DETENT_HOME/bin/detent" run \
  --name "example-readme-update" \
  --provider mock --mock-script "$DETENT_HOME/examples/mock-script.json" \
  --request "Update the example README and record a change note." \
  --inject-fault implementation:1:verify_fail

# Inspect the pending design checkpoint and its operator token (use the ID or its unique name).
"$DETENT_HOME/bin/detent" list
"$DETENT_HOME/bin/detent" status <workflow-id|name>

# After explicit owner approval:
"$DETENT_HOME/bin/detent" approve <workflow-id|name> --kind design --revision 1 \
  --subject-hash <hash> --task architecture --token <token>
"$DETENT_HOME/bin/detent" resume <workflow-id|name>

# Repeat approve + resume for the plan and release checkpoints, then:
"$DETENT_HOME/bin/detent" apply <workflow-id|name>
"$DETENT_HOME/bin/detent" metrics
```

For an offline mock of GitHub issue input and authorized progress/result updates (no token or network):

```sh
"$DETENT_HOME/bin/detent" run --issue imhttran/Detent#15 \
  --github-mock "$DETENT_HOME/examples/github-issue-mock.json" --issue-publish \
  --provider mock --mock-script "$DETENT_HOME/examples/mock-script.json"
```

After applying a completed workflow, preview and explicitly approve pull request delivery. `pr` needs a GitHub token with Contents and Pull requests write access, or pass `--github-mock <file>` for an offline fixture:

```sh
"$DETENT_HOME/bin/detent" pr <workflow-id|name> --repository <owner>/<repo> --base main
"$DETENT_HOME/bin/detent" pr <workflow-id|name> --repository <owner>/<repo> --base main \
  --approve --subject-hash <hash>
"$DETENT_HOME/bin/detent" pr-status <workflow-id|name>
```

For a real-provider run on the same external repository, run `detent preflight` first and start `run` without `--provider mock` after the owner has authorized provider quota. The automated deterministic equivalent runs during `make verify` on macOS and Linux when the platform sandbox is supported:

```sh
go test ./cmd/detent -run TestStandaloneCLIWorkflowExample -v
```

It verifies workflow initialization, skill discovery, dependency validation, parallel read-only and serialized mutating execution, human approval enforcement, retry/rollback, workspace isolation, event logging, metrics, approved output application, and target verification configuration with the mock provider. It skips only when the host platform verification sandbox is unsupported.

## Metrics and reporting

`detent metrics` computes metrics solely from all `var/workflows/*/events.jsonl` files and prints JSON: workflow counts and success rate, task outcomes, retry/fallback/rollback frequencies, recovery MTTR/counts, end-to-end latency, task attempts by origin/provider/model, per-dimension attempt performance, observed task concurrency with labeled critical-path and potential-parallelism estimates, controlled-fault and infrastructure-failure counts, and per-workflow details (including the optional workflow name recorded on the start event). Origin values separate `REAL_PROVIDER`, `MOCK`, and `CONTROLLED_FAULT`.

`attempt_performance` groups attempts by origin, then by `provider`, `model`, `profile`, and `skill`. Each group reports:

- `outcomes`: `completed`, `changes_required`, `failed`, `rejected` (a human rejected the result), `interrupted` (stopped by a signal and not restarted), and `incomplete` (no result recorded, for example still running, awaiting a human, or crashed). A stopped attempt that restarts counts once.
- `latency_ms`: nearest-rank min, p50, p95, and max of the recorded provider duration. `count` is the number of samples. Failed attempts record a duration only for review tasks, and attempts completed after an approval pause record none, so this mostly describes successful attempts.
- `recoveries`, `recovered`, `recovery_rate`: retry, fallback, or replan episodes that followed a failed or rejected attempt in the group, and how many completed. Unfinished workflows count as not yet recovered. One episode can appear in several groups, so do not add them up.

Small samples are not comparable: with fewer than 20 latency samples, p95 is simply the maximum. Check `attempts`, `count`, and `recoveries` before comparing providers or models; the figures are observations, not a controlled benchmark.

`operator_wait` reports time spent waiting for approvals and clarifications, per workflow and in total, apart from `provider_seconds` and `verification_seconds`. A wait runs from its first request to its decision or answer; resumes and repeated decisions or answers do not count twice, and waits still open are counted in `open` but add no time. `active_latency_seconds` is `end_to_end_latency_seconds` without operator waiting; it still includes time a stopped workflow sat before being resumed. `provider_seconds` and `verification_seconds` total only recorded durations, so failed attempts and verifications without one are missing, and parallel work is added up rather than measured as elapsed time; see `parallelism` for observed elapsed overlap.

`usage` (per workflow and aggregated) reports only what providers reported, from `usage` events recorded for each attempt (including failed attempts, which still spend tokens) whose provider output carried usage. Native Claude Code and Ollama-hosted Claude report through the Claude Code JSON result; the mock provider and controlled faults report nothing. Per record: `input_tokens`, `output_tokens`, `cache_creation_input_tokens` and `cache_read_input_tokens` appear only when reported (a missing field is absent, never zero), `usage_source` names where they came from, and the usage is attributed to the provider and model that ran the attempt, so a fallback's tokens are not charged to the primary. Cost is recorded in one of three kinds and totaled separately: `reported` (the provider's own `total_cost_usd`; for a subscription login this is an API-equivalent figure from Claude Code, not a charge), `estimated` (reported tokens priced with `DETENT_MODEL_PRICING`, requiring a rate for every reported token field and recording the pricing model), and `unavailable` (neither, so no cost is invented). `usage` reports `attempts` with usage, `attempts_without_usage`, token totals, `reported_cost_usd` and `estimated_cost_usd` with their attempt counts, `cost_unavailable_attempts`, and `by_provider_model`; do not add the two cost totals without saying so. When an invocation used more than one model (the result lists several in `modelUsage`), its tokens and cost belong to none of them: they are recorded under the model `multiple`, a reported cost is kept as reported, and no estimate is made. Records repeating a provider response id count once; records without one are all counted, because an attempt can be invoked again (for example after a clarification). `detent timeline` shows the usage fields but not the response id.

`parallelism` (per workflow and aggregated) reports observed task concurrency and estimates derived from approved plan events. Per-workflow entries include `task_intervals` and `estimated_critical_paths`; the aggregate sums measured times and estimates, keeps the maximum peak concurrency, and omits per-task lists:

- `task_intervals` lists each closed execution stretch (`task`, `attempt`, `plan_revision`, `started_at`, `ended_at`, `seconds`) from `task_started` to its `task_execution_ended` boundary. Each attempt captures its finish timestamp before the batch barrier so parallel siblings with different runtimes remain distinct and post-execution verification, result processing, human waits, retries/fallbacks, and replan handling are excluded. Legacy logs without `task_execution_ended` fall back to the first result, failure, retry, fallback, approval or clarification request, replan, or workflow stop/terminal event. `open_intervals` counts attempts with no recorded end, such as a crash while a task was running; they are excluded from time totals and are never closed at a replacement attempt's start after resume.
- `task_seconds` sums closed interval durations (worker-seconds). `busy_seconds` is wall time with at least one task running, `elapsed_seconds` spans the earliest task start to the latest task end, and `overlap_seconds` is wall time with at least two tasks running. `peak_concurrency` is the highest simultaneous task count and `average_concurrency` is `task_seconds / elapsed_seconds`.
- `estimated_savings_seconds` is `task_seconds - busy_seconds`: the estimated wall-clock time saved versus executing the same observed intervals serially. It is derived from recorded event times and is an estimate, not a controlled measurement.
- `estimated_critical_path_seconds` sums the longest dependency-weighted path over `estimated_critical_paths` (one per plan revision), using task dependencies from `plan` events and observed task durations as weights. `estimated_potential_parallelism` is `task_seconds / estimated_critical_path_seconds`, and `estimated_potential_savings_seconds` is `task_seconds - estimated_critical_path_seconds`. These are explicitly labeled estimates: they ignore mutating-task serialization, the two-task batch cap, human wait, and future schedule or duration changes. Retries add their observed intervals to a task's weight; replan revisions are evaluated separately and summed. Legacy logs without `plan` events report measured concurrency but no plan estimates.

Artifacts are stored under `artifacts/r<rev>/<task>/a<attempt>/<name>` with SHA-256 digests and sizes; reads reject path escapes and digest mismatches. Provider stdout/stderr is stored after redaction. State and event history provide local audit and traceability, not WORM storage, RBAC, or distributed immutability. Per-workflow Markdown/JSON export is `detent report`; a reporting UI is not implemented.

## Security boundaries

- **Workspace isolation:** `workspace.Create` copies files listed by `git ls-files -co --exclude-standard` (skipping deleted files, preserving modes and symlinks) to `var/workspaces/<id>` and keeps the Git directory at `var/workspaces/<id>.git`. Ignored files are not copied. This isolates edits from the target working tree but is **not an OS security boundary**.
- **Policy gates:** changed paths are checked against built-in and configured protected paths, declared write scopes, operator-authorized write scopes, read-only integrity, and secret-like added lines (scanned as text, including binary-looking files) before agent-written code is executed. A provider that adds or changes a `.gitignore`, or a nested Git repository appearing in the workspace, is a policy failure. Only the checked index is committed, and command process groups are killed when the command ends. Each workflow owns an immutable source baseline snapshot; source changes are checked before/after workspace creation, after mutating verification, and before `apply`. Unrelated changes outside the workflow's changed paths and protected paths are allowed and recorded (`source_diverged`); overlapping or protected changes fail closed with conflicting paths.
- **Provider confinement:** `.claude/settings.json` and `.claude/settings.local.json` from the target are not copied into the workspace (a `.claude` that is a file or symlink is refused), and settings that appear in the workspace later stop the workflow before the next provider launch, so target-committed hooks and permission grants do not load. Claude Code runs with no shell, no MCP servers, restricted tools, edits limited to the task write scope (D32), `--safe-mode` (no instruction files loaded from the target or from directories above the workspace, D34), `--setting-sources project`, strict JSON schema output, and an allowlisted environment. Preflight proves read/write canaries outside the workspace are denied and tools/hooks/MCP match the restriction. A failed or stale preflight fails closed.
- **Unsandboxed step:** the `warm` command runs target repository code outside the sandbox (see target configuration).
- **Verification sandbox:** configured verification commands run under a fail-closed platform sandbox with a cleared, cache-isolated environment, timeout, and process-group kill (D30). **macOS:** `/usr/bin/sandbox-exec` (Seatbelt) with an allow-by-default profile and targeted denials: external network (loopback allowed), Ollama port `localhost:11434`, Apple events, keychain/security services, writes to the workspace `.claude/` and `.git` paths, reads under `/Users` and `/Volumes` except workspace/cache/temp, writes outside workspace/cache/temp (with `/dev/null` and JVM attach files allowed), and metadata reads limited to literal ancestor directories for tool canonicalization. System files and shared temporary directories remain readable, other loopback services remain reachable, and the workflow cache is writable by generated code; keep target repositories under `/Users` or `/Volumes`, or the read-denial probe reports the location as unsupported. **Linux:** an unprivileged re-exec helper applies `PR_SET_NO_NEW_PRIVS`, a Landlock ABI >= 4 allowlist, and a seccomp filter before replacing itself with the target command (no profile file is written to the writable cache). Read/execute is allowed on `/usr`, `/bin`, `/sbin`, `/lib*`, `/opt`, read-only on `/etc`, `/sys`, and selected `/proc` files plus the helper's own `/proc/self` (which covers the top-level verification command after `exec`; descendant processes have different PIDs and cannot open their own `/proc/self`, and other processes' `/proc` entries, including their environments, are denied); read/write/execute is allowed on the workspace, cache, and temp roots; `/dev/null`, `/dev/zero`, `/dev/full`, `/dev/random`, `/dev/urandom`, and `/dev/tty` are allowed. All other filesystem access, all TCP bind/connect and `listen` (including loopback and Unix-domain socket listeners), `sendto`/`sendmsg`/`sendmmsg` with `MSG_FASTOPEN`, `setsockopt` with `TCP_ULP`, UDP/raw/non-TCP sockets, compat/x32 syscall tables, ptrace/process_vm, mount API/namespace entry, bpf, and io_uring are denied. Every `chmod`/`chown`/`utime`/xattr change and the common inode-flag ioctls are also denied everywhere, including inside the workspace, because Landlock cannot confine them to a path; other filesystem-specific attribute ioctls are not denied (D30 has the full list and rationale). A verification command that must chmod or touch files (for example `touch` or `cp -p` in a Makefile) fails on Linux; a `metadata_mutation_outside_denied` probe proves an outside file keeps its mode and mtime. Unix domain sockets remain reachable for connect and socket operations (including abstract sockets), but Linux denies `listen` for every socket type because seccomp cannot inspect a socket's type from its file descriptor, so Unix-domain socket servers fail; Landlock's allowlist model cannot subtract the macOS `.git`/`.claude` write denials; workspace hardening (external GitDir, nested-repository refusal, planted-settings removal before provider launch) and protected-path policy mitigate that gap. Running Detent as root or with CAP_MKNOD can let verification code create device nodes in the writable roots; run Detent as an unprivileged user. On both platforms, writes to ignored paths do not appear in the diff, and code applied to the target repository runs unsandboxed like any other repository code.
- **Approval boundary:** worker agents have no approval channel; approval decisions and clarification answers require a TTY prompt or the operator-side pending token. Workers cannot run commands or read engine state outside the workspace under the confinement proven by preflight. The token is not a substitute for OS RBAC. `resume`, `approve`/`reject`, `answer`, and `apply` take a per-workflow file lock, so a second process is refused. `apply` also takes non-blocking advisory locks on only the paths in its diff under `var/locks/paths`, so disjoint workflows can apply concurrently while overlapping applies fail closed. Approval policy profiles are operator-selected at workflow start (`--approval-policy`), never from the target repository's `detent.json`, and cannot bypass write-scope, stale-approval, apply-authorization, high-impact task, or release boundaries.
- **GitHub integration:** optional and operator-invoked only. Issue text is untrusted requirement data and cannot change policy, approvals, write scopes, or API targets. Issue comments, pull request bodies, and commit messages never contain issue text, diffs, artifacts, provider output, or secrets; responses are size-limited, and failures are recorded redacted. [CLI commands](#cli-commands) describes the publication, delivery, and token rules.
- **Out of scope:** no authentication, network exposure, external services, Docker/Kubernetes, queues, vector databases, dashboards, enterprise RBAC/SSO, or persistence beyond local files is implemented.

## Known limitations

- Real verification requires a supported sandbox host (see [Prerequisites](#prerequisites)) and fails closed elsewhere; unsupported hosts can still run deterministic unit tests and mock engine tests with injected verifiers. The sandbox is not complete OS isolation: [Security boundaries](#security-boundaries) lists the gaps on each platform.
- Approval policies are three fixed operator-selected profiles chosen with `--approval-policy` at workflow start; there is no custom policy language or `detent.json` policy setting, and a workflow's persisted policy cannot be changed on resume.
- Target verification commands and scopes are operator-trusted configuration; there is no custom policy language, per-command allowlist beyond the configured argv arrays, or network policy beyond the platform sandbox.
- The workflow state store is local JSON/JSONL with a per-host file lock per workflow; distributed execution is unsupported.
- A replan keeps the already approved design, even when requirements changed; only the task plan is re-approved.
- Claude Code refuses edits to some files whatever the write scope says, such as `.vscode/settings.json`, `.mcp.json`, and `.gitmodules`. Such a denial is recorded but does not fail the task, so check `permission_denied` events when a task was meant to change one.
- Provider edit rules match paths case-insensitively, so on a case-sensitive filesystem an edit to a path that differs from the write scope only by case is caught by the diff check, not by the provider.
- A failure from a provider permission denial or authentication error can be resumed by the operator while attempt budget remains; engine policy violations cannot.
- Language-independent verification across target stacks: [examples/stacks](examples/stacks/) holds small `detent.json` targets for Go (`go test`), Java (`java -ea Calc.java`, single-file source launch), Rust (`cargo test --offline`), and Python (`python3 -B -m unittest`). Each is plain argv configuration; Detent contains no language-specific logic. `make verify` checks deterministically that every example loads, names its own toolchain directly rather than a shell, gitignores `var/`, and that unsafe argv, report, and scope entries are rejected. `make verify-stacks` (opt-in, not part of `make verify`) runs each example's `verify` argv in the real verification sandbox and checks that it resolves, passes, fails on a deliberate defect, and times out; a stack whose toolchain is not on the sandbox PATH is skipped, never counted as passed. Observed on macOS with Go 1.27.4, OpenJDK 21, and Python 3.9.6 (Xcode): Go, Java, and Python pass all four cases. Rust was not validated: a rustup `cargo` under `~/.cargo` cannot run because the macOS sandbox denies reading `/Users` and the workflow PATH is `/usr/bin:/bin:/usr/sbin:/sbin:/usr/local/bin:/usr/local/go/bin:/opt/homebrew/bin`; a toolchain installed on that PATH outside `/Users` (for example Homebrew) is untested. Prerequisites and unsupported combinations: on macOS the toolchain must be installed on the sandbox PATH outside `/Users` and `/Volumes` (jenv/rbenv-style shims, rustup under `$HOME`, and `pyenv` are unsupported); on Linux the toolchain must resolve under the sandbox-readable roots (`/usr`, `/bin`, `/sbin`, `/lib*`, `/opt`, or the workflow roots) and is refused otherwise. The sandbox denies network and uses `GOPROXY=off`, so dependencies must be vendored or fetched by `warm` (unsandboxed) into the cache directories beforehand, which the examples avoid by having none; Java needs JDK 21 (`DETENT_JAVA_HOME`) and the example avoids Maven/Gradle, which are not validated. `make verify-linux` runs the deterministic checks everywhere and the Linux Landlock/seccomp sandbox integration tests (which require `python3` on the sandbox PATH) on Linux.
- Real provider execution requires local provider CLIs and existing authentication; CI does not require Claude or Ollama credentials, and provider quota is never consumed unless the operator explicitly runs real providers or `make smoke`.
- `apply` never commits or stages target changes. It rejects changes that overlap the workflow's changed paths or protected paths, or patches that no longer apply cleanly, and requires a fresh workflow and review; changes on unrelated paths are allowed and recorded.
- GitHub integration does not edit issues, labels, assignees, milestones, or issue state; pull request delivery never merges or enables auto-merge and reports observed check/review data rather than computing branch-protection review decisions or asserting merge readiness. PR delivery requires a fine-grained token with Contents and Pull requests write access (status observation needs read access to Pull requests, checks, and commit statuses) and the remote base branch must not have advanced since the applied source baseline; stale local or remote baselines fail closed and require a fresh workflow, review, and apply. The local target working tree remains applied and uncommitted after `detent pr` because the remote commit and branch are created through the GitHub API. Offline mock comments and pull requests live in memory per process; persisted workflow update keys and linked PR state still deduplicate across invocations. GitHub API rate limits and token scope limits surface as recorded redacted failures (or a fail-closed fetch error before workflow creation).

## Git workflow and governance

All repository changes must follow [docs/GIT-WORKFLOW.md](docs/GIT-WORKFLOW.md): `main` is protected, never implement or commit directly on `main`, create a dedicated issue branch and isolated worktree, preserve existing user work and active worktrees, open a pull request for every change, and do not bypass verification, approval, or review gates. Detent does not merge on your behalf, and pushes to a target repository only through the explicit operator-approved `detent pr --approve` delivery.

## Development and verification

```sh
make help            # list targets
make build           # build bin/detent
make run ARGS="help" # run from source
make format          # go fmt
make lint            # gofmt check + go vet
make test            # go test ./...
make race            # go test -race ./...
make coverage        # coverage report under build/coverage.out
make race-coverage   # one combined race-detector and coverage test pass (used by verify)
make verify          # complete local gate (skills/scripts, format, vet, race+coverage tests, build)
make verify-linux    # platform-independent gate used by Ubuntu CI (plus Linux sandbox integration tests on Linux)
make verify-build    # build verification only
make test-scripts    # setup/hook/CI/installer script tests
make setup           # hooks + skills + local config
make verify-macos    # macOS Seatbelt sandbox, workspace, process/TTY, and setup-script checks (run locally before merge outside the pre-push allowlist)
make install-hooks   # repository-local Git hooks
make install-skills  # idempotent Claude skill symlinks
make install-config  # create local .env from .env.example when missing (0600)
make dist VERSION=vX.Y.Z  # reproducible release archives and SHA256SUMS in dist/
make verify-skills   # validate skills + symlinks
make preflight       # build + preflight in this checkout (for a target, run `detent preflight` from its root)
make verify-permissions  # opt-in write-scope and instruction-file checks of the installed Claude Code and Ollama CLIs (no quota)
make smoke           # opt-in read-only real-provider smoke tests (quota)
make verify-stacks   # opt-in sandbox verification of the stack examples (local toolchains)
make clean           # remove build outputs; preserve var/
git diff --check
```

### Installing a release archive

Tagged releases (`vMAJOR.MINOR.PATCH`, built by `.github/workflows/release.yml`) publish one archive per target, `install.sh`, and `SHA256SUMS` (covering the archives and installer):

| Target | Archive | Runtime support |
| --- | --- | --- |
| macOS arm64 / amd64 | `detent-<version>-darwin-<arch>.tar.gz` | Full, including the `sandbox-exec` verification sandbox |
| Linux amd64 / arm64 | `detent-<version>-linux-<arch>.tar.gz` | Full on supported kernels (Linux 6.7+ with Landlock ABI >= 4); verification uses the Landlock/seccomp sandbox and fails closed on unsupported kernels or architectures |
| Windows | none | Unsupported (the workspace layer needs POSIX `flock`) |

Each archive holds `bin/detent` (static, `CGO_ENABLED=0`) and the tracked skill tree (`.agents/`, `.claude/`, `AGENTS.md`, `CLAUDE.md`), `README.md`, and `.env.example`, so skill discovery works from the unpacked directory without `DETENT_HOME`. The binary resolves symlinks before searching executable ancestors, so a link on `PATH` still finds its skills.

```sh
VERSION=v1.2.3
PLAT=darwin-arm64   # or linux-amd64 / linux-arm64 / darwin-amd64
BASE="https://github.com/imhttran/Detent/releases/download/$VERSION"
curl -fsSL --remote-name-all "$BASE/install.sh" "$BASE/SHA256SUMS" "$BASE/detent-$VERSION-$PLAT.tar.gz"
sh ./install.sh "detent-$VERSION-$PLAT.tar.gz" "$HOME/.local/share/detent"   # checks SHA256SUMS beside the archive
export PATH="$HOME/.local/share/detent/bin:$PATH"
detent version                                   # detent v1.2.3 (go1.27.5 darwin/arm64)
```

`install.sh` verifies the archive against the `SHA256SUMS` beside it, unpacks it to `<prefix>/releases/<name>`, and atomically repoints `<prefix>/bin/detent`. Installing a newer archive is the upgrade path; earlier releases stay in `<prefix>/releases` for rollback (delete them manually). It writes only under the prefix and never edits shell or global configuration. For an installed release, the trusted configuration directory is the stable install prefix: place the operator `.env` at `<prefix>/.env` (copy the archive's `.env.example` there) so provider, model, and GitHub settings survive upgrades; `DETENT_CONFIG_DIR` and `DETENT_HOME` still override discovery. Provider CLIs and authentication remain operator setup.

Build archives locally with `make dist VERSION=v1.2.3` (`dist/`, gitignored). Builds use `-trimpath`, a fixed archive order, ownership and mode, and a timestamp from `SOURCE_DATE_EPOCH` (else the HEAD commit time), so the same source and Go toolchain produce byte-identical archives (`go test ./scripts/release` checks two consecutive builds on one host). Limitations: checksums protect against corruption and tampering only when `SHA256SUMS` is obtained over a trusted channel separate from the archive; archives are not signed or notarized and carry no provenance attestation; cross-host reproducibility is expected but not tested.

- Git hooks, the CI split, and the macOS verification record required before merge are described in [docs/GIT-WORKFLOW.md](docs/GIT-WORKFLOW.md).
- Never claim real-provider execution unless it was actually performed; label mock and controlled-fault runs as such.

## Related documentation

- [AGENTS.md](AGENTS.md) — authoritative agent rules and boundaries; [CLAUDE.md](CLAUDE.md) imports it.
- [docs/PRD.md](docs/PRD.md) — requirements and architecture.
- [docs/PLAN.md](docs/PLAN.md) — delivered work, deferred scope, and follow-ups.
- [docs/DECISIONS.md](docs/DECISIONS.md) — architectural decisions and trade-offs.
- [docs/GIT-WORKFLOW.md](docs/GIT-WORKFLOW.md) — branching, worktree isolation, hooks, and verification/CI responsibilities.
- [.agents/skills/CONTRACT.md](.agents/skills/CONTRACT.md) — shared lifecycle skill contract.
- [examples/target-repo](examples/target-repo/) — minimal external target example.
