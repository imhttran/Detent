# Implementation Plan and Roadmap

Related: [PRD](PRD.md), [DECISIONS](DECISIONS.md), [README](../README.md), [AGENTS](../AGENTS.md).

## 1. Completed migration

Detent was extracted from its previous monorepo into a standalone Go project:

1. Extracted the Go orchestration source, tests, provider adapters, workflow engine, state/events/metrics, approvals, workspace/sandbox, lifecycle skills, installation script, hooks, and CI into the standalone repository.
2. Renamed the module to `github.com/imhttran/Detent`, the executable to `detent`, and the target layout to `cmd/detent` and `internal/`.
3. Added `detent.json` target configuration for verification commands, reports, authorized write scopes, extra protected paths, and brownfield paths.
4. Removed monorepo-specific module paths, verification commands, report paths, workflow scenarios, write scopes, and source repository references.
5. Generalized verification, infrastructure-failure classification, brownfield detection, policy checks, and prompts to be target-agnostic.
6. Added a minimal language-independent example target repository and deterministic mock script, plus an end-to-end CLI test using the platform verification sandbox. Added Go, Java, Rust, and Python `detent.json` examples under `examples/stacks` with deterministic config checks and an opt-in sandbox test (`make verify-stacks`); Rust is unvalidated where the toolchain is not on the sandbox PATH.
7. Established standalone Makefile, CI, `.gitignore`, `.editorconfig`, hooks, skills, and consolidated documentation.

## 2. Delivered work

One row per delivered backlog issue. The linked decision or requirement owns the behavior and its limits; do not restate it here.

| Issue | Delivered | Owner |
| --- | --- | --- |
| #2 | Task approval reuse and empty-diff skip | D19 |
| #3 | Approval policies `strict`, `standard`, `bounded_autonomous` | D22 |
| #4 | Quota-aware cooldown and early fallback | D8, FR-7 |
| #5 | Pre-dispatch infrastructure preflight | D21, FR-6 |
| #6 | Planning constraints and verification handoffs | D23 |
| #7 | Concurrent workflow isolation and path-scoped apply | D20 |
| #8 | Selective replanning | D26 |
| #9 | Engine simplification (see the golden-trace notes below) | PRD section 3 |
| #10 | Human-readable workflow names | FR-8 |
| #11 | Single run entry point, progress lines, and recovery output | [README](../README.md#cli-commands) |
| #12 | Noninteractive clarification answers | D4, FR-4 |
| #13 | `detent graph` | D29 |
| #15 | GitHub issue input and authorized comments | D25, FR-10 |
| #16 | GitHub pull request delivery and status | D27, FR-11 |
| #17 | Go, Java, Rust, and Python verification examples (Rust not validated) | [README](../README.md#known-limitations) |
| #18 | Skill discovery and compatibility validation | D9, D10, FR-9 |
| #20 | Bounded task context with provenance, redaction, and size reporting | [README](../README.md#task-context) |
| #21 | Provider bindings, named profiles, and task/skill routing | D6, D28, FR-3 |
| #22-#27 | Provider performance, token usage and cost, operator waits, observed concurrency, `detent timeline`, and `detent report` | FR-8 |
| #29 | Release archives and installer | D31, FR-9 |
| #30 | macOS and Linux verification sandboxes | D30, FR-5 |
| #47 | Bounded independent review and remediation | D17 |
| #50, #56 | Nonblocking review follow-ups | D17 |
| #51 | Independent reviewer binding | D18 |
| #54, #55, #57 | Parallel workflow tests, one combined race and coverage pass, and no duplicate gate runs in `project-pickup` | [Git workflow](GIT-WORKFLOW.md) |
| #73, #74 | Actionable preflight failures for unsupported target locations and probe errors reported on stdout | FR-3 |
| #91 | Go toolchain 1.27.5 | `go.mod` |

Golden event and state traces in `internal/workflow/testdata/golden` pin engine behavior (#9). Regenerate them only for a deliberate behavior change (`go test ./internal/workflow -run TestGoldenTraces -update`). They do not cover planted Claude settings or provider ignore-rule violations (covered by `hardening_test.go`), resuming a failed workflow (`reopenFailedTasks`), two tasks awaiting a decision in one parallel batch, or exhausted-fallback failures in `prepareBatch`. The golden hashes are masked, so a change to what is hashed is caught only through approval-binding behavior.

## 3. Deferred scope

No open backlog issue remains. The issues below were closed as not planned ("parked"). None is implemented, and each needs explicit authorization and a new design decision before work starts (D12).

| Item | Issue | Today |
| --- | --- | --- |
| Reusable workflow templates | #14 | Not available. |
| EGM integration | #19 | External reviewers stay optional and outside Detent (D9). |
| Metrics filters, time windows, and telemetry export | #28 | `detent metrics` covers all local event logs; `detent report` covers one workflow. |
| Pluggable workflow persistence | #31 | Local JSON/JSONL only (D3). |
| HTTP API and dashboard | #32 | CLI only (D1). |
| Distributed execution | #33 | One host, with per-workflow file locks. |
| Adaptive model routing | #34 | Explicit operator-configured profiles and overrides only (D28). |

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
