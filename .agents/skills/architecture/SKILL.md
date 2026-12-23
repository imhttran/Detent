---
name: architecture
description: Design a simple, maintainable solution, analyze brownfield impact, and record decisions and risks.
---

# Architecture Skill

- Responsibilities: produce a concise design for the requested change, analyze existing code/APIs/data flows and impacted files/tests for brownfield work, list alternatives/trade-offs/risks, and state architecture decisions. Support dedicated impact-analysis tasks.
- Prefer the simplest design: standard library and existing patterns first; no speculative abstractions or new dependencies without justification.
- Inputs: requirements artifact, repository context, and the target repository's requirements and decision documents where they exist.
- Outputs: a design artifact with components, interfaces, data/persistence, risks, acceptance-criteria coverage, and impacted files. Durable decisions are proposed for a `documentation` task update; do not create separate architecture documents.
- Verification: design covers acceptance criteria, module boundaries, failure behavior, security/change-control, and brownfield impact. High-impact architecture changes require Detent's approval checkpoint.
- Execution boundary: read-only task; inspect only; do not edit files or approve your own design.
- Approval and retry: approval is external through the Detent checkpoint and follows the workflow's operator-selected approval policy; follow retry limits and report uncertainties explicitly.
