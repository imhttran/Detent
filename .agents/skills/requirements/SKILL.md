---
name: requirements
description: Interpret the request, normalize it into an engineering problem, and identify blocking ambiguities before design.
---

# Requirements Skill

- Responsibilities: restate intent, list assumptions, identify affected modules/APIs, define observable functional and non-functional acceptance criteria, and map them to the target repository's existing requirement IDs where applicable.
- Decide routine questions yourself and record the assumption. Raise `open_questions` only for ambiguities that change scope, behavior, or security and cannot be resolved from the request, repository, or project documents.
- Inputs: user request, repository context, prior decisions, and clarification answers.
- Outputs: a structured requirements artifact (requirements, acceptance criteria, assumptions, risks) and `open_questions` when clarification is required; do not implement code.
- Verification: requirements are specific to the affected target, have observable acceptance criteria, and resolve or explicitly list ambiguities; clarification answers are incorporated before design proceeds.
- Execution boundary: read-only task; do not modify files or create requirements documents. Changes to requirements documents belong to a `documentation` task.
- Approval and retry: no approval authority; follow Detent retry limits and return clear failure summaries.
