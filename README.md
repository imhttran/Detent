# Detent

Detent is a lightweight agentic software-engineering workflow orchestrator written in Go using only the standard library. It turns a requirement for an **external target repository** into a reviewable engineering outcome: requirements interpretation, architecture and optional brownfield impact analysis, a validated dependency graph, bounded parallel read-only execution, sequential mutating execution, human approval and clarification checkpoints, deterministic verification and policy gates, durable local state and audit events, bounded retries, eligible-failure provider fallback, Git checkpoints and rollback, safe stop/resume, bounded replanning, and approved workspace output application.

Deterministic Go code owns scheduling, state transitions, approvals, budgets, policy, verification, audit, and metrics. Claude Code performs the engineering work. Detent contains no target application business logic; each target repository declares its verification commands and authorized write scopes in `detent.json`.

## Capability status

**Implemented** means covered by production code and deterministic tests; **Partial** means implemented with a documented limit; **Planned** means not implemented today. Deferred enhancements are recorded in [docs/PLAN.md](docs/PLAN.md).

| Area                                                                                                                                       | Status                 | Current state                                                                                                                                                                                                                                                            |
| ------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| CLI and workflow engine                                                                                                                    | Implemented            | Single Go standard-library executable `detent` (`preflight`, `run`, `resume`, `approve`, `reject`, `apply`, `status`, `metrics`). No HTTP/REST API, daemon, or plugin system.                                                                                            |
| Lifecycle and task graph                                                                                                                   | Implemented            | Seed stages (`requirements`, optional `impact`, `architecture`, `planning`), strict plan validation, dependency-ready scheduling, required lifecycle coverage, release join.                                                                                             |
| Parallel execution                                                                                                                         | Implemented            | Up to two dependency-ready read-only tasks execute concurrently per batch; mutating tasks run exclusively; joins use explicit dependencies. Limit is fixed in code, not configurable.                                                                                    |
| Providers                                                                                                                                  | Implemented            | One-shot Claude Code `-p` primary (Sonnet, native subscription), Ollama-hosted Claude fallback (DeepSeek), and deterministic mock. Preflight is fail-closed. Real runs require local CLIs and macOS for the verification sandbox.                                        |
| Target configuration                                                                                                                       | Implemented            | `detent.json` in the target repository root configures format/verify/verify-all/baseline/warm commands, report paths, authorized write scopes, extra protected paths, and brownfield paths. Commands are argv arrays executed without a shell.                           |
| Human approvals                                                                                                                            | Implemented            | TTY prompts and noninteractive `approve`/`reject` with a per-checkpoint operator token bound to workflow, revision, kind, subject hash, and task where present.                                                                                                          |
| Clarifications                                                                                                                             | Partial                | Blocking `open_questions` checkpoint with max two rounds, state/event recording, and requirements rerun. Clarification answers still require a TTY.                                                                                                                      |
| Retry, fallback, rollback                                                                                                                  | Implemented            | Bounded attempts, corrective feedback, one eligible-failure fallback attempt, checkpoint rollback, configurable infrastructure-failure fail-fast.                                                                                                                        |
| Stop, resume, recovery                                                                                                                     | Implemented            | Process-group cancellation, graceful stop budget restore, dirty-workspace recovery, failed-workflow resume with remaining budget for eligible tasks; non-recoverable policy/security/limit/infrastructure failures refuse reopen. Single-writer; no distributed locking. |
| Replanning                                                                                                                                 | Implemented            | Review `CHANGES_REQUIRED` or changed upstream digest triggers a bounded replan (max two plan revisions); all plan tasks rerun.                                                                                                                                           |
| Policy and verification                                                                                                                    | Implemented            | Write-scope, authorized-scope, protected-path, secret scan, read-only integrity, source fingerprint, sandboxed formatting and configured verification, release evidence. Verification sandbox is macOS-only.                                                             |
| State, audit, metrics                                                                                                                      | Implemented            | Atomic local `state.json`, append-only `events.jsonl`, hashed artifacts, redacted provider outputs, `status`, event-derived `metrics`. No reporting UI/export.                                                                                                           |
| Skills                                                                                                                                     | Implemented            | Eight canonical skills in `.agents/skills/`, relative Claude Code symlinks in `.claude/skills/`, `AGENTS.md` canonical, `CLAUDE.md` imports it. EGM remains external and optional.                                                                                       |
| Standalone packaging                                                                                                                       | Implemented            | Extracted Go module `github.com/imhttran/Detent`, executable `detent`, standalone Makefile/CI/hooks/skills/docs, example target repository, mock end-to-end test.                                                                                                        |
| HTTP API / web UI                                                                                                                          | Planned / out of scope | No HTTP interface, dashboard, database, queue, RBAC/SSO, or external services.                                                                                                                                                                                           |
| Noninteractive clarification, enhanced metrics, configurable approval policies, selective replanning, adaptive routing, GitHub integration | Planned                | See [docs/PLAN.md](docs/PLAN.md) deferred roadmap.                                                                                                                                                                                                                       |

## Architecture

```mermaid
flowchart LR
    OP([Operator or supervising agent]) --> CLI[detent CLI]
    CLI --> ENG[Workflow engine]
    ENG --> CFG[detent.json target config]
    ENG --> SKILLS[Canonical lifecycle skills]
    ENG --> PROV[Provider adapter]
    PROV -->|primary profile| PRIMARY[Claude Code one-shot -p]
    PROV -->|eligible failure fallback| FALLBACK[Ollama-hosted Claude one-shot]
    PROV -->|tests and dry runs| MOCK[Deterministic mock provider]
    ENG --> WS[Isolated Git workspace copy]
    WS --> VERIFY[Configured format and verification commands]
    VERIFY --> SB[macOS sandbox-exec]
    WS -->|release-approved apply| REPO[(Target repository)]
    ENG --> STATE[State, events, artifacts, metrics]
    OP -->|status, approve, reject| STATE
```

Detent is organized into small standard-library packages:

| Package              | Responsibility                                                                                                                                                                                      |
| -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `cmd/detent`         | CLI parsing, exit codes, signal context, target config and skills discovery, operator commands.                                                                                                     |
| `internal/config`    | Strict `detent.json` loading and validation for verification commands, reports, authorized write scopes, protected paths, and brownfield paths.                                                     |
| `internal/workflow`  | Workflow lifecycle, task graph validation, scheduling, approvals, clarifications, retries, fallback, rollback, replanning, stop/resume, release gate, apply, prompt construction, sandbox verifier. |
| `internal/provider`  | Provider request/response contract, Claude Code primary and Ollama fallback invocation, preflight, error classification, redaction, deterministic mock script provider.                             |
| `internal/workspace` | Isolated workspace copy, Git checkpoints/rollback/apply, policy checks, secret scan, process-group runner, macOS sandbox profile, sandbox probes.                                                   |
| `internal/state`     | Atomic `state.json`, append-only event log, artifact storage/digests, workflow IDs, event-derived metrics.                                                                                          |
| `internal/skill`     | Canonical skill loading/validation, strict result parsing, result status rules, Claude JSON schema generation.                                                                                      |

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
- If any ready task is mutating or `high_impact`, exactly one runs exclusively.
- If only read-only tasks are ready, at most two run concurrently in one batch; batches synchronize before results are processed; dependencies implement joins.
- Planned tasks must include at least one mutating `implementation`, `testing`, `documentation`, `review`, and exactly one read-only `release` task; `release` must transitively depend on every other planned task. Invalid DAGs (unknown dependencies, cycles, duplicate keys, seed-key collisions, invalid skills or write scopes, scopes outside authorized scopes, missing required stages, or a release task that is not the join) are rejected before approval.

## Installation and setup

### Prerequisites

- Go matching [`go.mod`](go.mod) (verified locally with Go 1.27.4).
- Git and GNU Make.
- For real-provider runs: `claude` (Claude Code) with an existing subscription login, and `ollama` with existing Ollama authentication for the fallback profile. No Anthropic API key or Codex CLI is required.
- Real-provider and sandboxed verification runs require macOS because verification uses `/usr/bin/sandbox-exec`. Deterministic tests, the mock provider, and the engine itself work without network, credentials, or local machine state.

### Fresh clone

```sh
make install-hooks     # repository-local core.hooksPath=.githooks
make install-skills    # idempotent Claude skill symlinks
make verify            # complete local gate (skills/scripts, format, vet, tests, race, coverage, build)
make build             # builds bin/detent
./bin/detent help
```

`make setup` runs hooks and skills installation/validation. `make clean` removes build artifacts and preserves `var/` runtime data. No third-party Go dependencies are used, so `go.sum` is not required.

## Target repository configuration

Run Detent from the target repository root (the directory containing the target Git repository and its `detent.json`). Runtime state is written under the target repository's gitignored `var/` directory. The example is [examples/target-repo/detent.json](examples/target-repo/detent.json):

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
    "brownfield_paths": ["src/"]
}
```

- **Commands are argv arrays**, executed directly without a shell with a cleared, cache-isolated environment. `format`, `baseline`, `verify`, and `verify_all` run under the verification sandbox. **`warm` runs outside the sandbox**, with host filesystem and network access, on the unmodified workspace before any agent runs; because it defaults to `verify_all`, set `warm` to a narrow dependency-fetch command if that is not acceptable. `verification.verify` (per mutating task) and `verification.verify_all` (release gate) are required. `format` is optional; `warm` defaults to `verify_all`; `baseline` defaults to `verify`. A relative executable containing `/` is resolved inside the workspace.
- **`authorized_write_scopes`** is required and non-empty. Planned mutating-task write scopes must be contained within a configured scope, and policy checks reject changed files outside them.
- **`protected_paths`** adds to the built-in protected paths. Each entry covers itself and everything below it, matched without regard to case. `.git`, `.gitignore`, and `.gitattributes` are protected at any depth. Built-ins always include `.git/`, `.github/`, `.githooks/`, `.agents/`, `.claude/`, `scripts/`, `config/`, `var/`, `.detent/`, `Makefile`, `detent.json`, `AGENTS.md`, `CLAUDE.md`, `.gitignore`, `.editorconfig`, and `.gitattributes`.
- **`reports`** lists workspace-relative report paths shown in the release prompt. **`brownfield_paths`** lists existing paths that trigger optional impact analysis, together with requests mentioning "brownfield" or "existing codebase".
- The target directory must be the top level of its Git repository and must gitignore `var/`.
- Strict JSON is enforced: unknown fields, trailing data, empty commands, escaping paths, and missing required fields are rejected before any task runs.

Skills are loaded from the Detent checkout, not from the target repository. Detent finds `.agents/skills` via `DETENT_HOME` (recommended when running a built binary outside this repository), then ancestors of the executable. The target repository (the working directory) never supplies them implicitly. Keep `DETENT_HOME` pointing at this repository when orchestrating external projects.

## Provider configuration

Models and binaries are configured through environment variables. `DETENT_*` names are canonical; legacy `ORCHESTRATOR_*` names are accepted as fallbacks.

| Variable                | Default                          | Notes                                                                                                                          |
| ----------------------- | -------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| `DETENT_PRIMARY_MODEL`  | `sonnet`                         | Primary Claude model argument.                                                                                                 |
| `DETENT_FALLBACK_MODEL` | `deepseek-v4.1-flash:1214-cloud` | Ollama fallback model.                                                                                                         |
| `DETENT_CLAUDE_BIN`     | `claude`                         | Primary Claude Code executable.                                                                                                |
| `DETENT_OLLAMA_BIN`     | `ollama`                         | Fallback `ollama` executable.                                                                                                  |
| `DETENT_TASK_TIMEOUT`   | `15m`                            | Go duration for a provider task; invalid/non-positive values fall back to default.                                             |
| `DETENT_MAX_TURNS`      | `50`                             | Positive integer max turns; invalid values fall back to default.                                                               |
| `DETENT_JAVA_HOME`      | auto-detected Java 21            | Used by sandboxed verification when present.                                                                                   |
| `DETENT_HOME`           | auto-discovered                  | Detent checkout containing `.agents/skills`.                                                                                   |
| `OLLAMA_API_KEY`        | unset                            | Forwarded only to the isolated fallback environment when present; never sent to the primary profile and redacted from outputs. |

- **Primary:** native Claude Code `claude` subscription login; no Anthropic API key is required or read.
- **Fallback:** `ollama launch claude --model deepseek-v4.1-flash:1214-cloud --yes -- <same flags>` with a temporary `HOME`/Claude configuration directory; global `~/.ollama` and Claude settings are not modified.
- **Mock:** deterministic script provider selected with `--provider mock --mock-script <file>` for automated tests and dry runs, labeled `MOCK`; controlled faults are labeled `CONTROLLED_FAULT`.

Primary invocation per task (prompt on stdin):

```text
claude --model <primary> -p --output-format json --json-schema <schema> \
  --setting-sources project --strict-mcp-config \
  --tools Read,Grep,Glob --permission-mode dontAsk \
  --no-session-persistence --max-turns <n>
```

Mutating tasks use `--tools Read,Grep,Glob,Edit,Write` and `--permission-mode acceptEdits`. There is no shell tool and no MCP server. The fallback profile runs `ollama launch claude --model <fallback> --yes --` with the same Claude Code flags in a temporary environment. Provider subprocess environments are allowlisted; outputs, errors, and prompts are redacted for secret values and token-shaped strings before storage or audit.

`detent preflight` is mandatory before any real-provider workflow and fails closed with no override. It validates authentication and a schema-valid reply, reported tools/MCP/plugins/hooks, denied read and write canaries outside the workspace, clean cancellation, and the macOS sandbox probes. Records are saved to `var/preflight.json`, keyed by profile, Claude Code version, model, argument templates, and sandbox profile digest. A failed fallback record disables fallback. Real-provider smoke tests are opt-in and read-only:

```sh
make smoke
# or: RUN_PROVIDER_SMOKE=1 go test ./internal/provider -run TestProviderSmokeReadOnly -v
```

## CLI commands

```text
detent preflight
detent run --request <text|@file> [--provider claude|mock] [--mock-script <file>] \
  [--inject-fault <skill>:<attempt>:<timeout|invalid_output|verify_fail|out_of_scope|changes_required>]...
detent resume <workflow-id>
detent approve <workflow-id> --kind <design|plan|task|release> \
  --revision <n> --subject-hash <hash> --token <token> [--task <key>] [--feedback <text>]
detent reject <workflow-id> --kind <design|plan|task|release> \
  --revision <n> --subject-hash <hash> --token <token> --feedback <text> [--task <key>]
detent apply <workflow-id>
detent status <workflow-id>
detent metrics
```

Exit codes: `0` for success, awaiting-human, or safe stop; `1` for an operational failure; `2` for usage or unknown-command/flag errors.

- `run` initializes a workflow under `var/workflows/<id>/`, creates an isolated workspace copy under `var/workspaces/<id>/` (Git directory at `var/workspaces/<id>.git/`), warms and baselines the configured verification commands, then runs the seed stages and validated task graph.
- `resume` continues a stopped, failed-with-budget, or human-pending workflow, consuming recorded approvals noninteractively until the next checkpoint.
- `approve`/`reject` record an explicit operator decision using the pending checkpoint's token and do not advance the workflow; `resume` consumes it. `reject` requires `--feedback`.
- `apply` applies the release-approved baseline-to-HEAD diff to the target repository with `git apply`; it never commits or stages.
- `status` and `metrics` are read-only JSON output.

Runtime state layout:

```text
var/
  preflight.json
  preflight/
  workflows/<workflow-id>/
    state.json
    events.jsonl
    artifacts/r<rev>/<task>/a<n>/<name>
    provider/<task>-r<rev>-a<n>-<profile>.stdout.json
    provider/<task>-r<rev>-a<n>-<profile>.stderr.txt
    applied.json
  workspaces/<workflow-id>/
  workspaces/<workflow-id>.git/
  cache/<workflow-id>/
```

## Skills installation and discovery

- Canonical skills live at [.agents/skills/](.agents/skills/) (eight skills plus [CONTRACT.md](.agents/skills/CONTRACT.md)).
- [.claude/skills/](.claude/skills/) contains relative symlinks to the canonical directories. Claude Code, Ollama-backed Claude Code, and other agents using `AGENTS.md` consume the same canonical content.
- [AGENTS.md](AGENTS.md) is the authoritative instruction file; [CLAUDE.md](CLAUDE.md) imports it with `@AGENTS.md`.
- `make install-skills` creates missing symlinks idempotently without overwriting conflicts; `make verify-skills` validates skills, symlinks, and `CLAUDE.md` read-only.
- EGM or another external reviewer remains an optional, read-only independent-review mechanism; Detent does not install or run the EGM lifecycle.

## Approvals and clarifications

Approval checkpoints are always required for:

| Checkpoint | Bound subject                                                                                                         |
| ---------- | --------------------------------------------------------------------------------------------------------------------- |
| `design`   | Architecture result artifact hash                                                                                     |
| `plan`     | SHA-256 digest of the normalized task graph, once per plan revision                                                   |
| `task`     | For a `high_impact` read-only task, its result artifact hash; for a `high_impact` mutating task, its staged diff hash |
| `release`  | SHA-256 hash of the cumulative baseline-to-HEAD workspace diff                                                        |

Every decision binds to workflow ID, plan revision, checkpoint kind, subject hash, and task where present. Stale subjects or old revisions are rejected; rejection with feedback reruns the producing task within its attempt budget and exhausting the budget fails the workflow. Out-of-scope edits are policy violations, never approval candidates.

- **TTY path:** `run`/`resume` prompt on stdin showing checkpoint details and the staged/cumulative diff where applicable. Typing `yes` approves; non-empty feedback rejects. Without a TTY, the workflow persists `awaiting_human` and prints the exact commands.
- **Noninteractive operator path:** per-checkpoint token generated with `crypto/rand`, stored in engine state outside the workspace, shown in `status` and the awaiting message, and never placed in prompts or provider environments. `approve`/`reject` reject missing/wrong tokens, duplicate decisions, stale revisions/subjects, and mismatched workflow/kind/revision/subject/task values without changing state.
- **Clarifications:** any task result with non-empty `open_questions` blocks downstream work, rolls back mutating tasks, and does not consume an attempt (max two clarification rounds per task per revision). Answers are recorded and the task reruns with them; clarification answers currently require a TTY.

## Retry, fallback, rollback, and recovery

- **Attempts:** per task per plan revision, 1–3 (default 2); retries receive corrective feedback and emit `retry` plus recovery events. Verification, invalid-output, and other deterministic failures retry the primary provider only; rejected approvals and `result_failed` never trigger fallback. Provider policy/permission denials fail immediately.
- **Infrastructure failures:** runner errors and configured `infrastructure_patterns` roll back, emit `task_failed` outcome `infrastructure`, and fail the workflow without retry or fallback. A baseline verification failure fails closed before any provider dispatch.
- **Fallback:** only `timeout` and `unavailable` are eligible; after primary attempts are exhausted and when fallback is enabled by a passing fallback preflight record (or the mock test flag), one fallback attempt runs. A fallback failure is terminal.
- **Rollback and checkpoints:** successful non-high-impact mutating tasks commit a workspace checkpoint. Any mutating failure, policy violation, verification failure, rejection, stale approval, or graceful stop restores the workspace to its last checkpoint (`git reset --hard` plus clean of untracked non-ignored files). Read-only tasks must leave the workspace clean.
- **Replanning:** review `CHANGES_REQUIRED` or a changed upstream artifact digest after a rerun triggers replanning with a fresh plan approval. At most two plan revisions (initial plus one replan); exceeding the limit fails the workflow.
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
"$DETENT_HOME/bin/detent" run \
  --provider mock --mock-script "$DETENT_HOME/examples/mock-script.json" \
  --request "Update the example README and record a change note." \
  --inject-fault implementation:1:verify_fail

# Inspect the pending design checkpoint and its operator token.
"$DETENT_HOME/bin/detent" status <workflow-id>

# After explicit owner approval:
"$DETENT_HOME/bin/detent" approve <workflow-id> --kind design --revision 1 \
  --subject-hash <hash> --task architecture --token <token>
"$DETENT_HOME/bin/detent" resume <workflow-id>

# Repeat approve + resume for the plan and release checkpoints, then:
"$DETENT_HOME/bin/detent" apply <workflow-id>
"$DETENT_HOME/bin/detent" metrics
```

For a real-provider run on the same external repository, run `detent preflight` first and start `run` without `--provider mock` after the owner has authorized provider quota. The automated deterministic equivalent runs during `make verify` on macOS:

```sh
go test ./cmd/detent -run TestStandaloneCLIWorkflowExample -v
```

It verifies workflow initialization, skill discovery, dependency validation, parallel read-only and serialized mutating execution, human approval enforcement, retry/rollback, workspace isolation, event logging, metrics, approved output application, and target verification configuration with the mock provider. It skips when the macOS verification sandbox is unavailable.

## Metrics and reporting

`detent metrics` computes metrics solely from all `var/workflows/*/events.jsonl` files and prints JSON: workflow counts and success rate, task outcomes, retry/fallback/rollback frequencies, recovery MTTR/counts, end-to-end latency, task attempts by origin, controlled-fault and infrastructure-failure counts, and per-workflow details. Origin values separate `REAL_PROVIDER`, `MOCK`, and `CONTROLLED_FAULT`.

Artifacts are stored under `artifacts/r<rev>/<task>/a<attempt>/<name>` with SHA-256 digests and sizes; reads reject path escapes and digest mismatches. Provider stdout/stderr is stored after redaction. State and event history provide local audit and traceability, not WORM storage, RBAC, or distributed immutability. Reporting UI/export is not implemented; see deferred metrics enhancements in [docs/PLAN.md](docs/PLAN.md).

## Security boundaries

- **Workspace isolation:** `workspace.Create` copies files listed by `git ls-files -co --exclude-standard` (skipping deleted files, preserving modes and symlinks) to `var/workspaces/<id>` and keeps the Git directory at `var/workspaces/<id>.git`. Ignored files are not copied. This isolates edits from the target working tree but is **not an OS security boundary**.
- **Policy gates:** changed paths are checked against built-in and configured protected paths, declared write scopes, operator-authorized write scopes, read-only integrity, and secret-like added lines (scanned as text, including binary-looking files) before agent-written code is executed. A provider that adds or changes a `.gitignore`, or a nested Git repository appearing in the workspace, is a policy failure. Only the checked index is committed, and command process groups are killed when the command ends. The target source fingerprint is checked before/after workspace creation, after mutating verification, and before `apply`.
- **Provider confinement:** `.claude/settings.json` and `.claude/settings.local.json` from the target are not copied into the workspace (a `.claude` that is a file or symlink is refused), and settings that appear in the workspace later stop the workflow before the next provider launch, so target-committed hooks and permission grants do not load. Claude Code runs with no shell, no MCP servers, restricted tools, `--setting-sources project`, strict JSON schema output, and an allowlisted environment. Preflight proves read/write canaries outside the workspace are denied and tools/hooks/MCP match the restriction. A failed or stale preflight fails closed.
- **Unsandboxed step:** the `warm` command runs target repository code outside the sandbox (see target configuration).
- **Verification sandbox:** configured verification commands run under `/usr/bin/sandbox-exec` with a cleared, cache-isolated environment, timeout, and process-group kill. The profile allows by default with targeted denials: external network (loopback allowed), Ollama port `localhost:11434`, Apple events, keychain/security services, writes to the workspace `.claude/` directory, reads under `/Users` and `/Volumes` except workspace/cache/temp, writes outside workspace/cache/temp (with `/dev/null` and JVM attach files allowed), `.git` writes, and metadata reads limited to literal ancestor directories for tool canonicalization. macOS `sandbox-exec` is deprecated; system files and shared temporary directories remain readable, other loopback services remain reachable, the workflow cache is writable by generated code, writes to ignored paths do not appear in the diff, and code applied to the target repository runs unsandboxed like any other repository code.
- **Approval boundary:** worker agents have no approval channel; approval decisions require a TTY prompt or the operator-side pending token. Workers cannot run commands or read engine state outside the workspace under the confinement proven by preflight. The token is not a substitute for OS RBAC. `resume`, `approve`/`reject`, and `apply` take a per-workflow file lock, so a second process is refused.
- **Out of scope:** no authentication, network exposure, external services, Docker/Kubernetes, queues, vector databases, dashboards, enterprise RBAC/SSO, or persistence beyond local files is implemented.

## Known limitations

- Real verification sandboxing is macOS-only (`/usr/bin/sandbox-exec` is deprecated by Apple); non-macOS hosts can run deterministic unit tests and mock engine tests with injected verifiers, but real CLI verification fails closed.
- Clarification answers require a TTY; only approvals have a noninteractive operator command.
- Target verification commands and scopes are operator-trusted configuration; there is no custom policy language, per-command allowlist beyond the configured argv arrays, or network policy beyond the macOS sandbox profile.
- The workflow state store is local JSON/JSONL with a per-host file lock per workflow; distributed execution is unsupported.
- A replan keeps the already approved design, even when requirements changed; only the task plan is re-approved.
- A failure from a provider permission denial or authentication error can be resumed by the operator while attempt budget remains; engine policy violations cannot.
- Real provider execution requires local provider CLIs and existing authentication; CI does not require Claude or Ollama credentials, and provider quota is never consumed unless the operator explicitly runs real providers or `make smoke`.
- `apply` never commits or stages target changes and refuses if the source repository changed since workflow start.
- The verification sandbox is not complete OS isolation; see the security boundaries above.

## Development and verification

```sh
make help            # list targets
make build           # build bin/detent
make run ARGS="help" # run from source
make format          # gofmt
make lint            # gofmt check + go vet
make test            # go test ./...
make race            # go test -race ./...
make coverage        # coverage report under build/coverage.out
make verify          # complete local gate (skills/scripts, format, vet, tests, race, coverage, build)
make verify-linux    # platform-independent gate used by Ubuntu CI
make verify-macos    # macOS-only sandbox, workspace, process/TTY, and setup-script checks (run locally before merge)
make install-hooks   # repository-local Git hooks
make install-skills  # idempotent Claude skill symlinks
make verify-skills   # validate skills + symlinks
make preflight       # build + fail-closed real-provider preflight
make smoke           # opt-in read-only real-provider smoke tests (quota)
make clean           # remove build outputs; preserve var/
git diff --check
```

- Pre-commit checks only the staged index for whitespace errors and conflict markers without modifying or restaging files; pre-push runs `make verify` and, on macOS, `make verify-macos`.
- GitHub Actions runs `make verify-linux` (the complete platform-independent gate) on Ubuntu for every pull request, without provider credentials. macOS CI (`make verify-macos`) does not run on pull requests; start it on demand with `gh workflow run macos.yml --ref <branch>` (or the Actions tab), and it runs for release tags. Before merging, run `make verify-macos` locally on a Mac against the final pull request head and record the commit SHA in the pull request. See [docs/GIT-WORKFLOW.md](docs/GIT-WORKFLOW.md) for the verification split; optimizing workflow steps does not eliminate GitHub-hosted runner allocation delays. Live-provider `make smoke` verification is opt-in and never runs in CI.
- Never claim real-provider execution unless it was actually performed; label mock and controlled-fault runs as such.

## Related documentation

- [AGENTS.md](AGENTS.md) — authoritative agent rules and boundaries; [CLAUDE.md](CLAUDE.md) imports it.
- [docs/PRD.md](docs/PRD.md) — requirements and architecture.
- [docs/PLAN.md](docs/PLAN.md) — implementation plan and deferred roadmap.
- [docs/DECISIONS.md](docs/DECISIONS.md) — architectural decisions and trade-offs.
- [docs/GIT-WORKFLOW.md](docs/GIT-WORKFLOW.md) — branching, worktree isolation, hooks, and verification/CI responsibilities.
- [.agents/skills/CONTRACT.md](.agents/skills/CONTRACT.md) — shared lifecycle skill contract.
- [examples/target-repo](examples/target-repo/) — minimal external target example.
