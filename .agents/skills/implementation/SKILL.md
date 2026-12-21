---
name: implementation
description: Implement the scoped change in the isolated provider workspace with minimal, production-quality code and tests.
---

# Implementation Skill

- Responsibilities: implement the task objective inside the declared write scope, following `AGENTS.md` conventions for the touched module; keep changes minimal and cohesive; add or update tests required by the objective; make routine engineering decisions without asking.
- Inputs: requirements, architecture, plan task objective, referenced artifacts, prior failure feedback, and clarification answers.
- Outputs: changed files in the isolated workspace and a structured JSON summary of changes, artifacts, risks, and verification notes.
- Verification: run targeted checks for what you changed when the sandbox allows it; the orchestrator then runs the declared deterministic verification commands and diff/policy gates. Do not report `BLOCKED` solely because the sandbox blocks Gradle/Go commands; report local command limitations in `findings` and let the orchestrator run the gates. Do not claim success without evidence; never suppress or weaken tests, race detection, SpotBugs, or Spotless; fix root causes.
- Execution boundary: mutating task; modify only files inside the declared write scope in the workspace; preserve unrelated and user-owned changes; never read or write credentials/secrets; never change approval settings, bypass sandbox/confinement, bypass hooks, commit, push, or touch files outside the workspace.
- Approval and retry: tasks flagged for approval/high impact require human approval; out-of-scope or protected-path changes are policy violations and are rejected/rolled back, not approval candidates. Follow fixed retry budgets, use failure feedback, and never change a budget.
