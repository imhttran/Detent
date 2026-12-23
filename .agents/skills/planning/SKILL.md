---
name: planning
description: Decompose requirements and architecture into a dependency-aware task plan with verification and ownership boundaries.
---

# Planning Skill

- Responsibilities: decompose the work into executable tasks with stable keys, titles, canonical skill names, dependencies, objectives, mutating flags, write scopes, retry budgets, and high-impact flags.
- Cover implementation, testing, documentation, review, and release tasks. Use independent read-only tasks for parallel paths and explicit joins where useful. Keep mutating tasks sequential and inside declared write scopes.
- Inputs: requirements artifact, architecture/impact artifacts, verification strategy, repository context, and the operator-authorized write scopes listed in the prompt.
- Outputs: JSON `tasks` array (key, title, skill, objective, depends_on, mutating, write_scope, max_attempts, high_impact). Task keys are unique; dependencies reference existing or newly planned tasks; no cycles; `max_attempts` is between 1 and 3; every mutating task declares a write scope (repository-relative paths; a trailing `/` means directory) contained within the operator-authorized write scopes. Release depends on all other tasks.
- Verification: Detent validates the task DAG, canonical skills, write scopes, authorized scopes, and budgets, chooses verification commands from `detent.json` itself, and requires approval of the task graph according to the workflow's operator-selected approval policy.
- Do not plan commits, pushes, intermediate evidence documents, or approval bypasses. Align with the target repository's existing plan rather than creating a new plan document.
- Execution boundary: read-only task; do not edit files, execute implementation, or approve your own plan.
- Approval and retry: follow Detent retry limits; return actionable failure feedback if a plan is rejected.
