## Git Branching and Workspace Isolation

### Protected main branch

- Treat `main` as the stable integration branch.
- Do not implement changes or create commits directly on `main`.
- Do not push directly to `main`.
- All changes must enter `main` through a pull request.
- Do not bypass repository rulesets, Git hooks, required checks, or review requirements.
- Do not force-push or rewrite shared history.

### Branch conventions

Create a dedicated branch for each issue or approved work package.

Use the following naming conventions:

```text
feat/<issue-number>-<description>
fix/<issue-number>-<description>
refactor/<issue-number>-<description>
docs/<issue-number>-<description>
test/<issue-number>-<description>
chore/<issue-number>-<description>
```

For example:

```text
feat/15-github-issues-integration
fix/7-workflow-isolation
refactor/9-simplify-engine
```

Use the latest verified `origin/main` as the starting baseline unless an approved dependency requires another branch.

### Workspace isolation

- Use a dedicated Git worktree for automated or concurrent agent execution.
- Each mutating workflow must own its branch and worktree.
- Do not share a mutable checkout between independently executing agents.
- Do not switch branches in another agent's worktree.
- Preserve existing user changes, worktrees, and active workflows.
- Never stash, reset, clean, or delete another agent's work without authorization.
- Read-only reviews may operate against an immutable commit or existing verified baseline.

### Implementation lifecycle

1. Inspect Git status and active worktrees.
2. Identify the GitHub issue and its acceptance criteria.
3. Fetch the current remote baseline.
4. Create the issue-specific branch and isolated worktree.
5. Implement the approved scope.
6. Run required verification gates.
7. Commit and push the issue branch.
8. Open a pull request linked to the issue.
9. Resolve verified review findings and CI failures.
10. Stop at merge readiness unless explicitly authorized to merge.

### Pull request requirements

Each pull request must include:

- Related GitHub issue.
- Change summary.
- Acceptance criteria covered.
- Verification results.
- Known limitations.
- Security or architectural impact, where applicable.

Keep unrelated changes out of the pull request.

### Cleanup

Remove completed worktrees only after confirming that:

- All intended changes are committed and pushed.
- No uncommitted user changes remain.
- No active workflow depends on the worktree.
- The pull request has been merged or the worktree is explicitly approved for removal.

### Automated orchestration

Detent must enforce workspace isolation programmatically rather than relying solely on agent instructions.

Automated dispatch must never perform implementation directly in the primary checkout or bypass protected-branch policies.
