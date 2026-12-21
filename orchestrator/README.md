# Detent

Detent is the lightweight agentic software-engineering workflow orchestrator
currently implemented as the `orchestrator/` Go module in this repository. The
executable is named `orchestrator` today; **Detent** is the intended standalone
project name. This document is written as the standalone Detent README so it can
move with minimal changes when extracted from the assessment monorepo.

Detent turns a requirement into a reviewable engineering outcome: requirements
interpretation and ambiguity detection, architecture and optional brownfield
impact analysis, task decomposition with a validated dependency graph, bounded
parallel read-only execution, sequential mutating execution, human approval and
clarification checkpoints, deterministic verification and policy gates, durable
local state and audit events, bounded retries, eligible-failure provider
fallback, Git checkpoints and rollback, safe stop/resume, and bounded replanning.
Deterministic Go code owns scheduling, state transitions, approvals, budgets,
policy, verification, audit, and metrics; Claude Code performs the engineering
work.

> **Current location:** the module is `assessment/orchestrator` in
> `go.mod`. Commands below use `orchestrator` as the binary name. In this
> repository, build with `make build` and either add `orchestrator/bin` to
> `PATH` or substitute `./orchestrator/bin/orchestrator`. See
> [Current coupling and Detent migration](#current-coupling-and-detent-migration)
> for the small set of assessment-specific assumptions that remain.

## Capability status

Status is intentionally explicit: **Implemented** means covered by production
code and deterministic tests; **Partial** means implemented with documented
limits or an environment constraint; **Planned** means not implemented today.

| Area                         | Status                 | Current state                                                                                                                                                                                                                                                            |
| ---------------------------- | ---------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| CLI and workflow engine      | Implemented            | Single Go standard-library executable (`preflight`, `run`, `resume`, `approve`, `reject`, `apply`, `status`, `metrics`). No HTTP/REST API, daemon, or plugin system.                                                                                                     |
| Lifecycle and task graph     | Implemented            | Seed tasks (`requirements`, optional brownfield `impact`, `architecture`, `planning`), strict plan validation, dependency-ready scheduling, required lifecycle coverage, release join.                                                                                   |
| Parallel execution           | Implemented            | Up to two dependency-ready read-only tasks execute concurrently per batch; mutating tasks run exclusively; joins use explicit dependencies. Limit is fixed in code, not configurable.                                                                                    |
| Providers                    | Implemented            | One-shot Claude Code `-p` primary, Ollama-hosted Claude fallback, and deterministic mock. Preflight is fail-closed. Real runs require local CLIs; verification requires macOS.                                                                                           |
| Human approvals              | Implemented            | TTY prompts and noninteractive `approve`/`reject` with per-checkpoint operator token, bound to workflow, revision, kind, subject hash, and token.                                                                                                                        |
| Clarifications               | Partial                | Blocking `open_questions` checkpoint with max two rounds, state/event recording, and requirements rerun; clarification answers still require a TTY.                                                                                                                      |
| Retry, fallback, rollback    | Implemented            | Bounded attempts, corrective feedback, one eligible-failure fallback attempt, checkpoint rollback, infrastructure-failure fail-fast.                                                                                                                                     |
| Stop, resume, recovery       | Implemented            | Process-group cancellation, graceful stop budget restore, dirty-workspace recovery, failed-workflow resume with remaining budget for eligible tasks; non-recoverable policy/security/limit/infrastructure failures refuse reopen. Single-writer; no distributed locking. |
| Replanning                   | Implemented            | Review `CHANGES_REQUIRED` or changed upstream digest triggers a bounded replan (max two plan revisions); all plan tasks rerun.                                                                                                                                           |
| Policy and verification      | Implemented            | Write-scope, protected paths, secret scan, read-only integrity, source fingerprint, sandboxed formatting and verification, release evidence. macOS-only verification sandbox.                                                                                            |
| State, audit, metrics        | Implemented            | Atomic local `state.json`, append-only `events.jsonl`, hashed artifacts, redacted provider outputs, `status`, event-derived `metrics`. Reporting UI/export is not implemented.                                                                                           |
| HTTP API / web UI            | Planned / out of scope | No HTTP interface, port 8081 use, dashboard, database, queue, RBAC/SSO, or external services.                                                                                                                                                                            |
| Target-agnostic verification | Planned                | Verification commands and report paths are currently shortener/assessment-specific.                                                                                                                                                                                      |
| Standalone Detent extraction | Planned                | Rename module/imports, decouple target verification and docs links, and provide a standalone build.                                                                                                                                                                      |

## Quick start

### Verified prerequisites

- Go matching [`go.mod`](go.mod) (Go 1.27.4 locally).
- Git and GNU Make.
- Java 21 and the Gradle Wrapper (`./gradlew`) for the current shortener target
  verification; no system Gradle is required.
- For real-provider runs: `claude` (Claude Code) with an existing subscription
  login, and `ollama` with existing Ollama authentication for the fallback
  profile. No Anthropic API key or Codex CLI is required.
- Real-provider and sandboxed verification runs are macOS-only because
  verification uses `/usr/bin/sandbox-exec`. Deterministic tests and the mock
  provider do not require network, credentials, or local machine state.

From the current repository root:

```sh
make setup               # configure repository-local Git hooks and Claude skill symlinks
make help                # list Makefile targets
make build               # builds orchestrator/bin/orchestrator and the shortener jar
./orchestrator/bin/orchestrator help
./orchestrator/bin/orchestrator preflight
```

`preflight` is mandatory before any real-provider workflow task and writes
`var/preflight.json`. It fails closed and has no override. Real runs also need
the target repository and its verification commands to be available. See
[Provider integration and preflight](#provider-integration-and-preflight).

### Standalone module commands

The Go module itself builds and tests without the root Makefile:

```sh
cd orchestrator
go build -o bin/orchestrator ./cmd/orchestrator
go vet ./...
go test ./...
go test -race ./...
```

In the current monorepo, the root Makefile wraps the same checks:

```sh
make verify-module MODULE=orchestrator   # gofmt check, go vet, race tests, coverage, build
make test-module MODULE=orchestrator     # go test ./...
make verify                              # both applications
```

## Architecture

```mermaid
flowchart LR
    OP([Operator or supervising agent]) --> CLI[orchestrator CLI]
    CLI --> ENG[Workflow engine]
    ENG --> SKILLS[Canonical lifecycle skills]
    ENG --> PROV[Provider adapter]
    PROV -->|primary profile| PRIMARY[Claude Code one-shot -p]
    PROV -->|eligible failure fallback| FALLBACK[Ollama-hosted Claude one-shot]
    PROV -->|tests and dry runs| MOCK[Deterministic mock provider]
    ENG --> WS[Isolated Git workspace copy]
    WS --> VERIFY[Sandboxed format and verification]
    WS -->|release-approved apply| REPO[(Source repository)]
    ENG --> STATE[State, events, artifacts, metrics]
    OP -->|status, approve, reject| STATE
```

The codebase is organized into small standard-library packages:

| Package              | Responsibility                                                                                                                                                                                      |
| -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `cmd/orchestrator`   | CLI parsing, exit codes, signal context, operator commands.                                                                                                                                         |
| `internal/workflow`  | Workflow lifecycle, task graph validation, scheduling, approvals, clarifications, retries, fallback, rollback, replanning, stop/resume, release gate, apply, prompt construction, sandbox verifier. |
| `internal/provider`  | Provider request/response contract, Claude Code primary and Ollama fallback invocation, preflight, error classification, redaction, deterministic mock script provider.                             |
| `internal/workspace` | Isolated workspace copy, Git checkpoints/rollback/apply, policy checks, secret scan, process-group runner, macOS sandbox profile, sandbox probes.                                                   |
| `internal/state`     | Atomic `state.json`, append-only event log, artifact storage/digests, workflow IDs, event-derived metrics.                                                                                          |
| `internal/skill`     | Canonical skill loading/validation, strict result parsing, result status rules, Claude JSON schema generation.                                                                                      |

The orchestrator does not implement a custom LLM conversation loop, tool
dispatcher, MCP server, or shell tool. Each task is one fresh-context provider
invocation; deterministic code owns all workflow decisions.

### Local state layout

Runtime state lives under gitignored `var/` relative to the current working
directory (currently the repository root):

```text
var/
  preflight.json
  preflight/                         # transient probe directories
  workflows/<workflow-id>/
    state.json                       # atomic workflow state
    events.jsonl                     # append-only audit events
    artifacts/r<rev>/<task>/a<n>/<name>
    provider/<task>-r<rev>-a<n>-<profile>.stdout.json
    provider/<task>-r<rev>-a<n>-<profile>.stderr.txt
    applied.json                     # written after successful apply
  workspaces/<workflow-id>/          # isolated copy of non-ignored source files
  workspaces/<workflow-id>.git/      # Git directory kept outside the copy
  cache/<workflow-id>/               # per-workflow Gradle/Go/temp caches
```

The source repository is fingerprinted before and after workspace creation and
checked again during mutating task verification and before `apply`. The
source tree is not modified until an operator runs `apply` after a completed,
approved workflow.

## Workflow lifecycle

```mermaid
flowchart TD
    IN([Requirement input]) --> REQ[requirements]
    IN -.->|brownfield| IMP[impact analysis]
    REQ --> Q{open_questions?}
    Q -->|yes| CLAR[Human clarification checkpoint]
    CLAR -->|answer, max 2 rounds| REQ
    Q -->|no| ARCH[architecture]
    IMP --> ARCH
    ARCH --> DA{Design approval}
    DA -->|rejected, budget remains| ARCH
    DA -->|approved| PLAN[planning]
    PLAN --> PV{Plan valid?}
    PV -->|no, retry within budget| PLAN
    PV -->|yes| PA{Plan approval}
    PA -->|rejected, budget remains| PLAN
    PA -->|approved| SCH[Scheduler: dependency-ready tasks]
    SCH --> KIND{Task type}
    KIND -->|mutating| MUT[Mutating task: scope and policy checks, format, sandbox verify]
    MUT --> HI{High-impact approval?}
    HI -->|yes| TA[Task approval]
    HI -->|no| CP[Checkpoint commit]
    TA --> CP
    KIND -->|read-only| RO[Read-only task: integrity check]
    RO --> RV{Review changes required?}
    RV -->|yes| RP[Bounded replan, max 2 revisions]
    RP --> PLAN
    RV -->|no| NEXT{More tasks ready?}
    CP --> NEXT
    NEXT -->|yes| SCH
    NEXT -->|no| REL[release: sandboxed make verify and evidence]
    REL --> RA{Release approval}
    RA -->|rejected, budget remains| REL
    RA -->|approved| DONE([Completed])
    DONE --> APPLY[Operator apply: git apply, no commit]
    SCH -.->|eligible failure or verification failure| REC[Rollback and retry or fallback]
    REC --> SCH
```

The engine uses a seed stage (`requirements`, optional `impact`, `architecture`,
`planning`) and then runs the validated task graph produced by `planning`.
Planned tasks must include at least one mutating `implementation`, `testing`,
`documentation`, `review`, and exactly one read-only `release` task; `release`
must transitively depend on every other planned task. Invalid DAGs (unknown
dependencies, cycles, duplicate keys, seed-key collisions, invalid skills or
write scopes, missing required stages, or a release task that is not the join)
are rejected before approval.

### Parallel execution and joins

- Only tasks whose dependencies are `done` are eligible. Incomplete seed tasks
  block planned tasks until the seed stages finish.
- If any ready task is mutating, exactly one mutating task runs exclusively.
- If only read-only tasks are ready, at most two run concurrently in one batch.
- Batches synchronize before results are processed; dependencies implement the
  joins. Parallel clarifications do not overwrite a pending clarification for
  another task; sibling tasks are deferred and rerun later.

## CLI reference and API examples

There is no HTTP or REST interface in the current implementation; `orchestrator`
is the operator interface. Exit codes observed from the CLI: `0` for success,
awaiting-human, or safe stop; `1` for an operational failure; `2` for usage or
unknown-command/flag errors.

### Commands

```text
orchestrator preflight
orchestrator run --request <text|@file> [--provider claude|mock] [--mock-script <file>] \
  [--inject-fault <skill>:<attempt>:<timeout|invalid_output|verify_fail|out_of_scope|changes_required>]...
orchestrator resume <workflow-id>
orchestrator approve <workflow-id> --kind <design|plan|task|release> \
  --revision <n> --subject-hash <hash> --token <token> [--task <key>] [--feedback <text>]
orchestrator reject <workflow-id> --kind <design|plan|task|release> \
  --revision <n> --subject-hash <hash> --token <token> --feedback <text> [--task <key>]
orchestrator apply <workflow-id>
orchestrator status <workflow-id>
orchestrator metrics
```

Run commands from the directory whose `var/` and Git repository should host the
workflow (currently the repository root). `run` accepts inline request text or
`@path` to a Markdown/text file. `preflight` writes preflight records; `status`
and `metrics` are read-only JSON output; `apply` writes the reviewed diff into
the source working tree and never commits.

### Example: real-provider workflow and operator decisions

```sh
# 1. Build and prove provider/sandbox preflight (fail closed)
make build
./orchestrator/bin/orchestrator preflight

# 2. Start a workflow; without a TTY it stops at the first checkpoint
./orchestrator/bin/orchestrator run --request @scenarios/greenfield.md

# 3. Inspect the pending checkpoint (state.json includes pending token)
./orchestrator/bin/orchestrator status <workflow-id>

# 4. After the owner explicitly issues a decision, record it
./orchestrator/bin/orchestrator approve <workflow-id> \
  --kind design --revision 1 --subject-hash <hash> \
  --task architecture --token <approval-token>

# 5. Continue noninteractively until the next mandatory checkpoint
./orchestrator/bin/orchestrator resume <workflow-id>

# 6. Repeat approve/reject + resume at the next checkpoints; after completion:
./orchestrator/bin/orchestrator apply <workflow-id>
./orchestrator/bin/orchestrator metrics
```

`approve`/`reject` record the decision but do not advance the workflow. A
recorded decision is consumed by `resume`; without a TTY, `resume` stops again
at the next approval or clarification checkpoint. `reject` requires
`--feedback`. Duplicate, stale, mismatched, and unauthorized decisions change
nothing.

### Provider result contract

Providers must return one strict JSON object with exactly these fields:

```json
{
    "status": "COMPLETED",
    "summary": "Short explanation of the result.",
    "artifacts": [{ "name": "design.md", "content": "Artifact text" }],
    "findings": [],
    "open_questions": [],
    "tasks": []
}
```

- Allowed `status` values are `COMPLETED`, `BLOCKED`, `FAILED` for most skills;
  `APPROVED`, `CHANGES_REQUIRED`, `BLOCKED`, `FAILED` for `review`; and
  `READY`, `BLOCKED`, `FAILED` for `release`.
- Unknown fields, missing fields, JSON `null` arrays, trailing data, duplicate
  artifact names, non-empty `tasks` outside `planning`, empty `planning` tasks,
  and blocking findings on `APPROVED`/`READY`/`COMPLETED` results are rejected.
- `open_questions` must be answered by a clarification checkpoint; review and
  release tasks must use `BLOCKED` when questions remain.
- The `planning` task returns the task graph with `{key, title, skill,
objective, depends_on, mutating, write_scope, max_attempts, high_impact}`.

### Mock provider script example

`--provider mock --mock-script <file>` uses a deterministic script. Entries are
selected by exact task key first, then by skill; the attempt number indexes the
entry list (clamped to the last entry). Paths in `writes`/`deletes` must be
workspace-relative and cannot escape the workspace. Allowed `error` values are
`timeout`, `unavailable`, `policy`, `invalid_output`, and `provider`.

```json
{
    "tasks": {
        "requirements": [
            {
                "result": {
                    "status": "COMPLETED",
                    "summary": "Mock requirements",
                    "artifacts": [
                        { "name": "requirements.md", "content": "Requirements" }
                    ],
                    "findings": [],
                    "open_questions": [],
                    "tasks": []
                },
                "writes": { "notes.txt": "written by mock" }
            },
            { "error": "timeout", "message": "simulated timeout" }
        ]
    },
    "skills": {
        "architecture": [
            {
                "result": {
                    "status": "COMPLETED",
                    "summary": "Mock architecture",
                    "artifacts": [],
                    "findings": [],
                    "open_questions": [],
                    "tasks": []
                }
            }
        ]
    }
}
```

Mock runs are labeled `MOCK`. Injected faults (`--inject-fault`, repeatable,
matching the first task with the skill on the specified primary attempt 1–3) are
labeled `CONTROLLED_FAULT`. `changes_required` applies only to `review`;
`verify_fail` and `out_of_scope` apply to mutating lifecycle skills
(`implementation`, `testing`, `documentation`). Retry/fallback after a controlled
fault runs the real provider.

## Provider integration and preflight

### Provider invocation

Models and binaries are configured through environment variables; there is no
config file in the current implementation.

| Variable                      | Default                          | Notes                                                                                                                           |
| ----------------------------- | -------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| `ORCHESTRATOR_PRIMARY_MODEL`  | `sonnet`                         | Primary Claude model argument.                                                                                                  |
| `ORCHESTRATOR_FALLBACK_MODEL` | `deepseek-v4.1-flash:1214-cloud` | Ollama fallback model.                                                                                                          |
| `ORCHESTRATOR_CLAUDE_BIN`     | `claude`                         | Primary Claude Code executable.                                                                                                 |
| `ORCHESTRATOR_OLLAMA_BIN`     | `ollama`                         | Fallback `ollama` executable.                                                                                                   |
| `ORCHESTRATOR_TASK_TIMEOUT`   | `15m`                            | Go duration for a provider task; invalid/non-positive values fall back to default.                                              |
| `ORCHESTRATOR_MAX_TURNS`      | `50`                             | Positive integer max turns; invalid values fall back to default.                                                                |
| `ORCHESTRATOR_JAVA_HOME`      | auto-detected Java 21            | Used by sandboxed verification; auto-detection uses `/usr/libexec/java_home -v 21` and `Library/Java/JavaVirtualMachines/*21*`. |
| `OLLAMA_API_KEY`              | unset                            | Forwarded only to the isolated fallback environment when present; never sent to the primary profile and redacted from outputs.  |

Primary invocation (per task, prompt on stdin):

```text
claude --model <primary> -p --output-format json --json-schema <schema> \
  --setting-sources project --strict-mcp-config \
  --tools Read,Grep,Glob --permission-mode dontAsk \
  --no-session-persistence --max-turns <n>
```

Mutating tasks use `--tools Read,Grep,Glob,Edit,Write` and
`--permission-mode acceptEdits`. There is no shell tool and no MCP server. The
fallback profile runs `ollama launch claude --model <fallback> --yes --` with
the same Claude Code flags in a temporary HOME/Claude configuration directory;
global `~/.ollama` and Claude settings are not modified.

Provider subprocess environments are allowlisted. Outputs, errors, and prompts
are redacted for known secret values and token-shaped strings before storage or
audit. Raw provider stdout/stderr is stored under the workflow `provider/`
directory after redaction. Error kinds are `timeout`, `unavailable`, `policy`,
`invalid_output`, and `provider`.

### Preflight (fail closed)

`orchestrator preflight` checks both profiles and saves records to
`var/preflight.json`. Records are keyed by profile, Claude Code version, model,
read/write argument templates, and sandbox profile digest. `RequirePreflight`
rechecks `claude --version`; a missing or stale primary record refuses real
runs with no override. A failed fallback record disables fallback.

Checks include:

- Claude CLI version and a schema-valid authenticated reply.
- Global Claude/Ollama configuration snapshots unchanged.
- Permitted `Grep`/`Glob` inside the workspace; session tools restricted to
  `Read,Grep,Glob,StructuredOutput` (mutating adds `Edit,Write`), zero MCP
  servers, builtin plugins only, zero registered hooks.
- Denied `Read` canary and denied `Write`/`Edit` canary outside the workspace,
  judged from both tool-call records and the filesystem.
- Clean cancellation after 200 ms/50 ms with no surviving process-group member
  and no later workspace file change.
- macOS sandbox probes: profile validity, workspace write allowed, write outside
  denied, user-file read denied, shared temp write denied, external network
  denied, and `localhost:11434` (Ollama port) denied.

Real-provider smoke tests are opt-in and read-only:

```sh
make smoke
# or: cd orchestrator && RUN_PROVIDER_SMOKE=1 go test ./internal/provider -run TestProviderSmokeReadOnly -v
```

## Human approvals and clarifications

Approval checkpoints are always required for:

| Checkpoint | Bound subject                                                                                                          |
| ---------- | ---------------------------------------------------------------------------------------------------------------------- |
| `design`   | Architecture result artifact hash (`resultSubjectHash` of the architecture task).                                      |
| `plan`     | SHA-256 digest of the normalized task graph (`PlanDigest`), once per plan revision.                                    |
| `task`     | For a `high_impact` read-only task, its result artifact hash; for a `high_impact` mutating task, its staged diff hash. |
| `release`  | SHA-256 hash of the cumulative baseline-to-HEAD workspace diff.                                                        |

Each decision binds to workflow ID, plan revision, checkpoint kind, and subject
hash (plus task for task checkpoints). Stale subjects or old revisions are
rejected; rejection with feedback reruns the producing task within its attempt
budget and exhausting the budget fails the workflow. Out-of-scope edits are
policy violations, never approval candidates.

### TTY path

With a TTY, `run`/`resume` prompts on stdin showing kind, task, revision,
subject hash, summary, and the staged/cumulative diff where applicable. Typing
`yes` approves; non-empty rejection feedback rejects. Without a TTY the workflow
persists `awaiting_human` and prints the exact `resume` command and
noninteractive decision commands.

### Noninteractive operator path

The operator (or a supervising agent submitting an explicit owner decision) can
run `approve` or `reject` with the pending checkpoint token:

```sh
orchestrator approve <workflow-id> --kind design --revision 1 \
  --subject-hash <hash> --task architecture --token <token>
orchestrator reject <workflow-id> --kind plan --revision 1 \
  --subject-hash <hash> --feedback "Needs a smaller task graph" --token <token>
```

- A per-checkpoint token is generated with `crypto/rand` when the pending
  checkpoint is created, stored in engine state outside the workspace, and shown
  in `status` and the awaiting message. It is never placed in provider prompts
  or provider environments.
- The command rejects missing/wrong tokens as `unauthorized`, duplicate
  decisions on the same pending checkpoint, stale revisions/subjects, and
  mismatched workflow/kind/revision/subject/task values without changing state.
- A valid decision is appended to `state.Approvals` with actor `human` and an
  `approval` event (`channel=operator_command`; TTY decisions use
  `channel=tty`), then consumed by `resume`. The token is cleared when the
  pending checkpoint is consumed or resolved stale.
- Duplicate or stale recorded approvals remain audit history only; a stale
  pending approval marks the task pending so it reruns instead of applying old
  work.

Orchestrated worker agents have no shell and only workspace-confined file tools
proven by preflight, so they cannot invoke the operator command or read the
token. If preflight cannot prove that confinement, real runs refuse to start and
the TTY prompt remains the only approval path. Local state is single-writer and
is not RBAC or WORM storage.

### Clarifications

Any task result with non-empty `open_questions` blocks downstream work and
creates a clarification checkpoint. Mutating tasks roll back their workspace
and the attempt is not consumed (max two clarification rounds per task per
revision). Answers are recorded in `state.Clarifications` and `events.jsonl`;
the task reruns with the answers. For `implementation` and `review`
clarifications, the completed `requirements` task is rerun as an upstream
change and can trigger replanning if its artifact digest changes. Clarification
answers currently require a TTY; they are not part of the noninteractive
approval command.

## Retry, fallback, rollback, and recovery

### Attempts and failure classification

- Attempt budgets are per task per plan revision: 1–3 for planned tasks
  (default task specs use 2); seed tasks use 2. Retries receive corrective
  feedback in the prompt and emit `retry` plus recovery events.
- `verify_fail`, `invalid_output`, and other deterministic failures retry the
  primary provider only; they never trigger provider fallback. Rejected human
  approvals and `result_failed` are non-fallbackable.
- Provider policy or permission denials fail immediately with no fallback.
- Infrastructure failures (Gradle wrapper/classpath, lock/cache/daemon, cache or
  runner-start failures) are classified separately, roll back, emit a
  `task_failed` outcome `infrastructure`, and fail the workflow without further
  provider attempts or fallback.
- Only `timeout` and `unavailable` are fallback-eligible. After the primary
  attempt budget is exhausted, and only if fallback is enabled by a passing
  fallback preflight record and the task is not non-fallbackable, one fallback
  attempt runs with the fallback profile. A fallback failure is terminal.

### Rollback and checkpoints

Mutating tasks are staged and checked after execution. Successful non-high-impact
mutating tasks commit a workspace checkpoint. Any mutating failure, policy
violation, verification failure, rejection, stale approval, or graceful stop
restores the workspace to its last checkpoint (`git reset --hard` plus clean of
untracked non-ignored files) and records a `rollback` event when there was
something to discard. Read-only tasks must leave the workspace clean; otherwise
the read-only integrity policy fails and rolls back.

### Replanning

Review `CHANGES_REQUIRED` or a changed upstream artifact digest after a rerun
triggers a replan. Planning reruns with feedback and a fresh plan approval is
required. The engine permits at most two plan revisions (initial revision 1 plus
one replan); previous plan tasks are removed, seed tasks remain, artifact
history is preserved, and every task in the new graph runs. Exceeding the limit
fails the workflow.

### Safe stop, resume, and failed-workflow recovery

- `SIGINT`/`SIGTERM` cancels provider and verification process groups. A graceful
  stop restores in-flight mutating checkpoints and attempt budgets, records
  rollback/stopped events, persists `stopped`, and is resumable with `resume`.
  Read-only pending approvals keep their pending checkpoint; a pending mutating
  task approval rolls back and clears the pending checkpoint.
- On resume, stale/dirty workspace state is cleaned before continuing. Pending
  approvals are kept only if their subject is still valid; a hard crash leaves
  in-flight attempt counts conservatively counted and marks running tasks
  pending.
- A failed workflow can be resumed only when it has no pending checkpoint and
  every failed task still has an unconsumed attempt within its existing budget.
  Reopening preserves attempt counts, approvals, artifacts, checkpoints, and
  history, appends the failure feedback, and emits recovery events. If the
  budget is exhausted, resume refuses without changing state.

## Security boundaries

- **Workspace isolation:** `workspace.Create` copies files listed by
  `git ls-files -co --exclude-standard` (skipping deleted files, preserving
  modes and symlinks) to `var/workspaces/<id>` and keeps the Git directory at
  `var/workspaces/<id>.git`. Ignored files are not copied. This copy isolates
  edits from the user's working tree, but it is **not an OS security boundary**.
- **Policy gates:** `CheckDiff` rejects protected paths, out-of-scope changes,
  read-only task changes, and secret-like added lines (private key, AWS access
  key, GitHub token, API secret key, Google API key) before agent-written code
  is executed. Protected paths include `.git/**`, `.github/**`, `.githooks/**`,
  `.agents/**`, `.claude/**`, `gradle/**`, `gradlew*`, `settings.gradle`,
  `build.gradle`, `shortener/build.gradle`, `go.mod`, `orchestrator/**`,
  `scripts/**`, `config/**`, `var/**`, `Makefile`, `AGENTS.md`, `CLAUDE.md`,
  `.gitignore`, `.editorconfig`, `.gitattributes`, `.java-version`, and
  `docs/ASSESSMENT.md`. Mutating tasks must stay in their declared write scope.
  The source repository fingerprint is checked before/after workspace creation
  and after mutating verification; a changed source repository fails the
  workflow.
- **Provider confinement:** Claude Code runs with no shell, no MCP servers,
  restricted tools, `--setting-sources project`, strict JSON schema output, and
  an allowlisted environment. Preflight proves read/write canaries outside the
  workspace are denied and tools/hooks/MCP match the restriction. A failed or
  stale preflight fails closed.
- **Verification sandbox:** every verification command runs under
  `/usr/bin/sandbox-exec` with a cleared cache-isolated environment, no Gradle
  daemon, `--offline` where applicable, timeout, and process-group kill. The
  profile allows by default with targeted denials: external network (loopback
  allowed), Ollama port `localhost:11434`, Apple events, keychain/security
  services, reads under `/Users` and `/Volumes` except workspace/cache/temp,
  writes outside workspace/cache/temp (`/dev/null` and JVM attach files are
  allowed), and metadata reads on literal ancestor directories for JVM
  classpath canonicalization. macOS `sandbox-exec` is deprecated; system files
  and shared temporary directories remain readable, other loopback services
  remain reachable, the workflow cache is writable by generated code, writes to
  ignored paths do not appear in the diff, and code applied to the source
  repository runs unsandboxed like any other repository code.
- **Approval boundary:** worker agents have no approval channel; approval
  decisions require either a TTY prompt or the operator-side pending token.
  Workers cannot run commands or read engine state outside the workspace under
  the confinement proven by preflight. The token is not a substitute for OS
  RBAC; local state is single-writer local audit.
- **Out of scope:** no authentication, network exposure, external services,
  Docker/Kubernetes, queues, vector databases, dashboards, enterprise
  RBAC/SSO, or persistence beyond local files are implemented.

## Observability

### State and audit events

`state.json` records workflow identity, request, provider/origin, status, plan
revision, source fingerprint, baseline commit, brownfield flag, fallback
enablement, plan digest/upstream hashes, candidate plan, timestamps, tasks,
approvals, clarifications, artifacts, pending checkpoint, and fault specs.
Task state records spec, status, attempts, revision, clarification rounds,
fallback flags, feedback, last error, result status/summary/findings, provider,
model, origin, last artifact hash, and recovery ID.

`events.jsonl` is append-only with monotonically increasing `seq`. Each event
contains `seq`, `time`, `actor` (`engine`, `provider`, `human`), `workflow`,
optional `task`/`attempt`, `type`, `outcome`, `origin`, and `detail`. Event
types are `workflow_started`, `workflow_completed`, `workflow_failed`,
`workflow_stopped`, `task_started`, `task_completed`, `task_failed`, `retry`,
`fallback`, `rollback`, `recovery_started`, `recovery_completed`,
`verification`, `policy`, `approval`, `clarification`, and `replan`.

`orchestrator status <workflow-id>` prints persisted `state.json` as JSON.
Artifacts are stored under `artifacts/r<rev>/<task>/a<attempt>/<name>` with
SHA-256 digests and sizes; reads reject path escapes and digest mismatches.
Provider stdout/stderr is stored after redaction. Artifacts, events, and state
hashes provide local traceability, not WORM immutability or distributed audit.

### Implemented metrics (`orchestrator metrics`)

Metrics are computed solely from all `var/workflows/*/events.jsonl` files and
printed as JSON:

- Workflow counts: `workflows`, `terminal_workflows`, `completed_workflows`,
  `failed_workflows`, `success_rate` (completed / terminal; `null` when no
  terminal workflows).
- Task outcomes: `tasks_completed`, `tasks_failed`, `task_success_rate`
  (completed / completed+failed; final outcome per task key).
- Retry: `retry_events`, `retry_workflows`,
  `retry_frequency` (terminal workflows with a retry / terminal workflows).
- Fallback: `fallback_events`, `fallback_workflows`, `fallback_frequency`.
- Rollback: `rollback_events`, `rollback_workflows`, `rollback_frequency`.
- Recovery: `mttr_seconds` (mean first recovery-start to matching
  recovery-completed; recovery IDs are retained until task success),
  `recovered_count`, `unrecovered_recoveries`. Historical events are not
  rewritten when metric rules are corrected.
- Latency: `end_to_end_latency_seconds` (mean workflow start to terminal event).
- Volume/origin: `task_attempts` (deduplicated per task, plan revision, and
  attempt), `attempts_by_origin`, `workflows_by_origin`,
  `controlled_fault_workflows`, `infrastructure_failures`.
- Details: `workflow_details` (per-workflow status, origin, start/end, task
  counts, retry/fallback/rollback counts, attempts, origin counts) when present.

Origin values separate `REAL_PROVIDER`, `MOCK`, and `CONTROLLED_FAULT`.

### Pending reporting enhancements

Not implemented today:

- CLI filtering or windows for `metrics` (all workflows are aggregated; no
  `--workflow`, `--since`, or `--format` flags).
- Per-skill, per-model, per-provider/profile latency and attempt breakdowns, or
  token/cost accounting, even though events record model and duration.
- Approval/clarification wait-time metrics, latency percentiles, and
  failure-kind or retry-budget diagnostics.
- Export beyond JSON stdout (no CSV/HTML report, HTTP endpoint, dashboard,
  Prometheus/OpenTelemetry export, or remote storage).
- Automated generation of the final assessment report (`docs/ASSESSMENT.md` is
  written only from actual final results under the assessment process).
- A human-friendly non-JSON status rendering; `status` prints full state JSON.

## Verification and tests

The deterministic suite covers CLI decisions, skill validation, provider
mocking/failure classification/preflight/redaction, state atomicity/events/
artifacts/metrics, graph validation, workflow approvals/rejections/staleness,
clarification limits and parallel behavior, retries/fallback/rollback, policy
violations and controlled faults, parallel read/mutating exclusivity, safe
stop/resume, infrastructure fail-fast, failed-workflow recovery, replanning,
release evidence, workspace isolation/apply, policy checks, and sandbox profile
assertions.

```sh
# Current monorepo, from repository root:
make verify-module MODULE=orchestrator
make test-module MODULE=orchestrator
make verify
make test
make format
make lint
make coverage
make smoke

# Module-level equivalents:
cd orchestrator
go vet ./...
go test ./...
go test -race ./...
go test -coverprofile=build/coverage.out ./...
go tool cover -func=build/coverage.out

# Opt-in macOS sandbox integration test:
RUN_SANDBOX_VERIFY=1 go test ./internal/workspace -run TestSandboxBaselineVerify -v
```

`make verify-module MODULE=orchestrator` checks gofmt, runs `go vet`, race tests,
coverage, and a build. `make verify` additionally runs the shortener Gradle
build (tests, Spotless, SpotBugs, JaCoCo). Real-provider smoke tests are opt-in
and read-only; sandbox integration is opt-in and macOS-only. `make clean`
preserves `var/` runtime data. Final verified results: `make verify` exit 0
(64.3% Go statement coverage; 149 Java tests, 0 failures, SpotBugs 0 bugs),
preflight passed both profiles, `make smoke` passed both read-only profiles, and
the opt-in sandbox integration test passed; see `../docs/ASSESSMENT.md`.

## Current coupling and Detent migration

The following are known coupling points to address when extracting Detent. They
are documentation/implementation gaps, not hidden behavior:

- Go module/import path is `assessment/orchestrator`; rename the module and
  internal imports for the standalone project.
- Commands assume the current working directory is the target repository root
  and that runtime state lives in `var/` under it. A standalone Detent should
  either keep this convention or add an explicit target-root/state-root option.
- Verification is shortener-specific: `./gradlew --offline --no-daemon
:shortener:spotlessApply`, `make verify-module MODULE=shortener`, `make
verify`, and release evidence paths under `shortener/build/reports/...`.
  A target-agnostic Detent needs configurable verification commands and report
  paths.
- Canonical skills and Claude symlinks are read from the repository root
  (`.agents/skills/<name>/SKILL.md`, `.claude/skills/<name>`). Standalone Detent
  needs its own installed/bundled skill location.
- Sandboxed verification requires macOS `/usr/bin/sandbox-exec` and local Java
  21/Gradle toolchains. Other platforms can run deterministic mock tests but not
  the real verification sandbox.
- The root Makefile, Gradle build, scenarios, and assessment docs belong to the
  assessment monorepo; Detent should provide its own build/CI entry point and
  documentation set.
- Links below point to the current monorepo; move or update the
  "Related documentation" section when Detent is extracted.

## Related documentation

Detailed assessment documentation is intentionally linked rather than
duplicated here:

- [Repository README](../README.md) — monorepo overview, shortener, scenarios, verification
- [PRD](../docs/PRD.md) — requirements, architecture, risks, and assessment scope
- [PLAN](../docs/PLAN.md) — contracts, verification plan, metric definitions, traceability
- [DECISIONS](../docs/DECISIONS.md) — D1–D13 architecture and policy decisions
- [AGENTS](../AGENTS.md) — authoritative engineering and approval rules
- [Scenario definitions](../scenarios/greenfield.md) — greenfield, [brownfield](../scenarios/brownfield.md), and [ambiguous](../scenarios/ambiguous.md) acceptance inputs
- [Skill contract](../.agents/skills/CONTRACT.md) and canonical skills under `../.agents/skills/`
- [Shortener API and documentation](../shortener/README.md) and [`openapi.yaml`](../shortener/openapi.yaml) (target application, not orchestrator API)
