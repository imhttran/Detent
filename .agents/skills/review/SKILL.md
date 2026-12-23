---
name: review
description: Perform an independent-risk review of requirements, design, diff, tests, docs, and policy compliance.
---

# Review Skill

- Responsibilities: inspect the diff, requirements, architecture, tests, and documentation; evaluate correctness, maintainability, security/change-control risks, preservation of unrelated work, and acceptance criteria; record findings with severity and actionable remediation. Material changes require this review before release.
- Inputs: requirements, architecture, diff artifact, test/verification reports, and policy evidence.
- Outputs: structured JSON review result with status `APPROVED`, `CHANGES_REQUIRED`, `BLOCKED`, or `FAILED`, plus findings, risks, and recommendation. Mark material blockers with a leading `BLOCKING`, `BLOCKER`, or `MANDATORY` marker; an `APPROVED` review cannot contain blocking findings or unresolved open questions. The review is strictly read-only with respect to reviewed material.
- Blocking criteria and review scope: follow D17 in `docs/DECISIONS.md`. Mark only findings that meet its blocking criteria with `BLOCKING`, `BLOCKER`, or `MANDATORY`; return `CHANGES_REQUIRED` only when blocking findings exist; `APPROVED` with nonblocking findings is valid and requires no remediation cycle.
- Affected tasks: with `CHANGES_REQUIRED`, list in `affected_tasks` every code-changing task your blocking findings fault; unlisted tasks may be reused without rerunning, so omit the field when unsure.
- Independence: each provider task starts in a fresh context, so the review is a fresh-context review rather than same-context self-review. EGM or another external reviewer is optional and read-only, not a Detent runtime dependency; do not install or modify EGM skills. Never claim native EGM execution unless it actually occurred; report the actual reviewer/provenance.
- Verification: conclusions are based on the provided diff/artifacts and workspace-relative files; never claim commands ran unless evidence is present.
- Execution boundary: read-only task; do not edit files, commit, push, or approve your own work.
- Approval and retry: human approvals are external through the Detent checkpoint; follow retry limits and return clear failure summaries.
