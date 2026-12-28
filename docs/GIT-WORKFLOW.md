# Git Workflow

Related: [AGENTS](../AGENTS.md), [DECISIONS](DECISIONS.md) (D14, D15), [README](../README.md).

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

- Use a dedicated Git worktree for automated or concurrent agent execution at the canonical development worktree location below.
- Each mutating workflow must own its branch and worktree.
- Do not share a mutable checkout between independently executing agents.
- Do not switch branches in another agent's worktree.
- Preserve existing user changes, worktrees, and active workflows.
- Never stash, reset, clean, or delete another agent's work without authorization.
- Read-only reviews may operate against an immutable commit or existing verified baseline.

### Development worktree location

- Use `<workspace-root>/worktrees/<repository-name>/<task-name>` as the canonical location for development worktrees, where `<repository-name>` is the primary repository directory name.
- Derive `<workspace-root>` from the parent directory of the primary repository checkout. Do not hardcode a user-specific absolute path.
- Create development worktrees outside the primary repository; do not place persistent development worktrees inside it, under `var/`, or in system temporary directories.
- Use `<issue-number>-<description>` for issue-related tasks or a descriptive name for approved work without an issue.
- Inspect existing worktrees with `git worktree list` before creating a new one, and reuse the existing worktree and branch when resuming a task.
- Preserve active worktrees and existing nonconforming worktrees. Do not migrate, delete, or relocate them as part of this policy; apply the canonical location only to newly created worktrees.
- Development worktrees are separate from Detent-managed runtime workspaces such as `var/workspaces/`. This policy does not change runtime workspace configuration, isolation, or cleanup.

Example:

```text
<workspace-root>/
├── Detent/
└── worktrees/
    └── Detent/
        ├── 9-simplify-engine/
        └── git-hooks-staged-validation/
```

`git worktree list` shows existing worktrees and their branch ownership before starting or resuming work.

### Implementation lifecycle

1. Inspect Git status and active worktrees.
2. Identify the GitHub issue and its acceptance criteria.
3. Fetch the current remote baseline.
4. Create the issue-specific branch and isolated worktree at the canonical development worktree location.
5. Implement the approved scope.
6. Run required verification gates.
7. Commit and push the issue branch.
8. Open a pull request linked to the issue.
9. Resolve verified review findings and CI failures.
10. Stop at merge readiness unless explicitly authorized to merge.

### Git hooks

`make install-hooks` sets `core.hooksPath=.githooks` for this repository only; global Git configuration is not changed.

`pre-commit` checks the staged index, not the working tree, so partially staged files are judged by what will be committed. It rejects staged whitespace errors, unresolved merge-conflict markers, staged Go files that are not `gofmt`-formatted, and staged shell scripts with syntax errors. It never modifies or stages files; stage the corrected file after fixing an error (`git add -p` keeps a partial staging).

`pre-push` runs `make verify` (Go formatting, `go vet`, a single combined race-detector and coverage test pass, setup-script tests, skill checks, and build verification) and, on macOS, then `make verify-macos`. Pushes from Linux run only `make verify`. Two narrow fail-closed fast paths are allowed: a push consisting only of branch deletions exits successfully without verification, and a push whose changed paths are all `.githooks/pre-push` or `scripts/pre-push.test.sh` runs `sh -n` on both files plus `make test-scripts` instead of the full gates. Changed paths are the pushed range for branch updates and the merge base with the remote's tracking `HEAD` for new branches; any other path, tag or non-branch ref, malformed ref, mixed push containing a non-allowlisted update, force update, missing remote-tracking base, or unreachable object falls back to the full gates. The hook does not skip or weaken gates outside these documented paths; do not bypass it with `--no-verify`.

### Verification and CI

Verification responsibilities are split by platform:

- **Local verification:** `make verify` remains the complete local gate (skill and setup-script checks, Go formatting and `go vet`, a single combined race-detector and coverage Go test pass, and build verification); on Linux it also runs the real Landlock/seccomp sandbox integration tests. On macOS, `make verify-macos` additionally runs the opt-in Seatbelt `sandbox-exec` integration tests and targeted macOS checks. The pre-push fast paths documented above do not reduce these targets; they only select a narrower local hook path for deletion-only pushes and allowlist-only changes. Local verification never requires live provider credentials.
- **Ubuntu CI:** runs `make verify-linux` for the complete platform-independent gate, including the real Linux Landlock/seccomp sandbox integration tests, and `git diff --check`, and publishes the `build/coverage.out` coverage report. macOS Seatbelt tests do not compile or run on Linux by design.
- **macOS CI (on demand and release):** not part of routine pull requests, so no macOS runner is allocated for them. It runs `make verify-macos` only, covering macOS compilation, Seatbelt `sandbox-exec` integration, standalone sandbox workflow execution, workspace/filesystem handling, process lifecycle and cancellation, TTY and approval behavior, and setup-script portability. The job fails if the macOS sandbox is unavailable rather than silently skipping platform tests, and never uses `continue-on-error`. It runs when started manually and automatically for release tags (`v*`). Start it from the Actions tab (workflow "macOS verification", Run workflow, choose the branch) or with `gh workflow run macos.yml --ref <branch>`. The log records the verified revision and is uploaded as the `macos-verify-report` artifact.
- **Opt-in live providers:** `make smoke` (`RUN_PROVIDER_SMOKE=1`) is local-only, read-only, consumes provider quota, and never runs in CI. CI uses only deterministic tests, the mock provider, and injected verifiers, and exposes no Claude or Ollama credentials.

GitHub-hosted runner allocation and queueing delays are outside workflow control; keeping macOS off routine pull requests avoids them.

### macOS verification before merge

macOS verification is mandatory before merge for every pull request whose diff is outside the pre-push fast-path allowlist and runs locally, so it is an attestation by the author and not a server-enforced check. Allowlist-only pull requests record the targeted hook check result instead because their diff does not touch Go or macOS runtime code; Ubuntu CI still runs the complete `make verify-linux` gate for every pull request:

1. Run `make verify-macos` on a Mac against the **final pull request head** commit. The `pre-push` hook does this when the head is pushed from a Mac and the pushed diff is outside the allowlist. For an allowlist-only diff, run `sh -n .githooks/pre-push && sh -n scripts/pre-push.test.sh && make test-scripts` against the final head (or let the fast path run it) and record that result instead.
2. If the head changes afterwards (another push, "Update branch", or a merge commit created on GitHub), repeat it for the new head. Verification of an older revision does not count.
3. Record the full commit SHA, the result, and the date in the pull request description. A passing on-demand macOS CI run of that exact SHA is an equivalent record.

Reviewers and the operator should not merge a pull request whose recorded SHA differs from its head, or whose allowlist-only diff lacks the targeted hook check record.

### Required GitHub ruleset settings (operator)

Agents do not change branch protection or rulesets. The operator should configure the "Protected main" ruleset as follows:

- Enable enforcement (it is currently disabled).
- Require the status check `Verify Go module (ubuntu-latest)` and keep "Require branches to be up to date before merging" on.
- Do not require `Verify Go module (macos-latest)`: it does not run on pull requests, so requiring it would block every merge.
- Optionally require the pull request description to carry the macOS verification record (or the allowlist-only hook check result), using a pull request review or template; GitHub cannot verify local runs.
- Optionally add a tag ruleset for `v*` that requires the macOS verification run to pass before a release is published.

### Pull request requirements

Each pull request must include:

- Related GitHub issue.
- Change summary.
- Acceptance criteria covered.
- Verification results, including the macOS verification record (commit SHA, result, date) for the final head, or the targeted hook check result for an allowlist-only diff.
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
