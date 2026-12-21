---
name: testing
description: Design and validate deterministic tests and verification for target changes, including negative paths and concurrency.
---

# Testing Skill

- Responsibilities: plan verification or add/update deterministic tests covering normal behavior, boundary and negative paths, concurrency/restart behavior, and regressions. Keep test changes inside the declared write scope.
- Inputs: requirements, architecture, implementation diff/artifacts, existing test layout, target `detent.json` verification commands, and prior failure feedback.
- Outputs: test changes in the workspace when mutating, plus a structured JSON summary of tests, commands, expected results, and residual risks.
- Verification: Detent runs the configured deterministic `format`, `verify`, and `verify_all` commands from `detent.json`; Do not report `BLOCKED` solely because sandbox restrictions prevent running build or test commands; report local limitations in `findings`. Run the complete configured verification before final delivery where possible.
- Where the target's tooling has a race detector (for example Go), use it. Never suppress, skip, or narrow race detection or assertions.
- Concurrency tests are deterministic: use channels, `sync` primitives, injected clocks, and explicit synchronization instead of arbitrary sleeps wherever practical. Intermittent failures require root-cause reproduction and a regression test; a passing isolated rerun does not establish resolution.
- Tests must not depend on network access, provider credentials, or local machine state. Tests that call live services must be opt-in and must not modify global settings or credentials.
- Execution boundary: obey read-only or declared write scope; never delete, skip, or weaken tests or disable any gate; no credentials or external services.
- Approval and retry: follow engine-owned retry/fallback budgets and eligibility per `docs/DECISIONS.md`; never bypass approvals, policy, or verification failures. Report failures honestly with actionable output.
