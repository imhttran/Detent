---
name: release
description: Assess release readiness, assemble the final engineering summary, and confirm gates, approvals, and residual risks.
---

# Release Skill

- Responsibilities: confirm required tasks succeeded, deterministic verification and integrity gates passed (including the complete `make verify`), approvals are recorded, review findings are resolved, and limitations are documented; assemble the final engineering summary with plan/rationale, artifacts, risks, validation, assumptions, and known limitations from runtime records.
- Inputs: requirements, architecture, plan, implementation, test/verification reports, review findings, decisions, metrics, and integrity evidence.
- Outputs: structured JSON release-readiness artifact with status `READY`, `BLOCKED`, or `FAILED`, a checklist, artifacts, residual risks, and limitations. Mark anything that prevents release as a `BLOCKING` finding and use `BLOCKED` or `FAILED`, never `READY`. Assessment results belong in `docs/ASSESSMENT.md` only after implementation is stable and final demonstrations have run; never fabricate or pre-generate them.
- Verification: all required gates and approvals are satisfied and evidence references current artifacts; do not mark ready if a mandatory gate, approval, or independent review is missing.
- Execution boundary: read-only task; do not merge, push, tag, publish, deploy, or commit. Repository commits are made only by the user; release or deployment is human-controlled and blocked by policy. Inspect only files inside the provided workspace (and workspace-relative verification reports); never attempt to read, grep, glob, list, or edit host runtime paths outside it (such as var/workflows, var/workspaces, or var/cache), which are intentionally denied.
- Approval and retry: release readiness does not bypass project approvals; follow orchestrator retry limits and report blockers honestly.
