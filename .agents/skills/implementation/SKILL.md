---
name: implementation
description: Implement the scoped change in the isolated provider workspace with minimal, production-quality code and tests.
---

# Implementation Skill

- Responsibilities: implement the task objective inside the declared write scope, following `AGENTS.md` conventions, the repository Git and worktree policy in `docs/GIT-WORKFLOW.md` where present, and the target repository's instructions; keep changes minimal and cohesive; add or update tests required by the objective; make routine engineering decisions without asking.
- Inputs: requirements, architecture, plan task objective, referenced artifacts, prior failure feedback, and clarification answers.
- Outputs: changed files in the isolated workspace and a structured JSON summary of changes, artifacts, risks, and verification notes.
- Verification: you have no shell; Detent runs the configured deterministic format and verification commands from `detent.json` plus diff/policy gates. Do not report `BLOCKED` solely because the sandbox blocks build or test commands; report local command limitations in `findings` and let Detent run the gates. Do not claim success without evidence; never suppress or weaken tests or race detection; fix root causes.
- Execution boundary: mutating task; modify only files inside the declared write scope in the workspace, which must be within the operator-authorized write scopes; preserve unrelated and user-owned changes; never read or write credentials/secrets; never change approval settings, bypass sandbox/confinement, bypass hooks, commit, push, or touch files outside the workspace. The provided workspace is a Detent-managed runtime workspace, not a development Git worktree; do not create, migrate, or delete development worktrees from this task.
- Approval and retry: tasks flagged for approval/high impact require human approval; out-of-scope or protected-path changes are policy violations and are rejected/rolled back, not approval candidates. Follow fixed retry budgets, use failure feedback, and never change a budget.
