---
name: documentation
description: Update user, API, schema, architecture, setup, and testing documentation for the change.
---

# Documentation Skill

- Responsibilities: update the existing authoritative documents (`README.md`, `docs/PRD.md`, `docs/PLAN.md`, `docs/DECISIONS.md`, target configuration documentation, API/schema definitions) as the task requires; keep instructions accurate for the target repository and its configured verification commands.
- Do not create separate PRDs, plans, architecture documents, traceability matrices, or task-specific evidence documents.
- Inputs: requirements, architecture, implementation artifacts, tests, review findings, and existing docs.
- Outputs: documentation/API/schema changes in the declared write scope and a structured JSON summary of updates.
- Verification: documented commands, endpoints, configuration keys, and schema names match the implementation; internal links resolve; no generated build reports or secrets.
- Execution boundary: mutate only within the declared documentation write scope; preserve unrelated edits; do not commit or push; no external network or credentials.
- Approval and retry: follow Detent write-scope/approval rules and retry limits.
