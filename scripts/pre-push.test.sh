#!/bin/sh
# Regression tests for .githooks/pre-push using stub `make` and `uname`.
set -eu

hook=$(cd "$(dirname "$0")/.." && pwd)/.githooks/pre-push
# Under `git push` hooks these point at the real repository.
unset $(git rev-parse --local-env-vars)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/repo"
printf '#!/bin/sh\necho "$*" >>"$MAKE_LOG"\n[ "$*" != "${FAIL_TARGET-}" ]\n' >"$tmp/bin/make"
printf '#!/bin/sh\necho "$FAKE_OS"\n' >"$tmp/bin/uname"
chmod +x "$tmp/bin/make" "$tmp/bin/uname"
git init -q "$tmp/repo"
cd "$tmp/repo"

n=0
# expect <pass|fail> <description> <make targets run, in order> <OS> [failing target|-] [stdin] [remote]
expect() {
  n=$((n + 1))
  : >"$tmp/log"
  if out=$({ [ -z "${6-}" ] || printf '%s\n' "$6"; } | PATH="$tmp/bin:$PATH" MAKE_LOG="$tmp/log" FAKE_OS=$4 FAIL_TARGET=${5-} sh "$hook" "${7-}" 2>&1); then got=pass; else got=fail; fi
  ran=$(tr '\n' ' ' <"$tmp/log")
  want=$3
  [ -z "$want" ] || want="$want "
  if [ "$got" != "$1" ] || [ "$ran" != "$want" ]; then
    echo "not ok $n - $2: got $got, ran \"$ran\" (want \"$3\")"
    echo "$out"
    exit 1
  fi
  echo "ok $n - $2"
}

delete_branch="(delete) 0000000000000000000000000000000000000000 refs/heads/old 1111111111111111111111111111111111111111"
delete_branch_sha256="(delete) 0000000000000000000000000000000000000000000000000000000000000000 refs/heads/old 1111111111111111111111111111111111111111111111111111111111111111"
delete_tag="(delete) 0000000000000000000000000000000000000000 refs/tags/v1 1111111111111111111111111111111111111111"
update_main="refs/heads/main 2222222222222222222222222222222222222222 refs/heads/main 1111111111111111111111111111111111111111"

expect pass "Linux runs only make verify" "verify" Linux
expect pass "macOS runs make verify, then make verify-macos" "verify verify-macos" Darwin
expect fail "failing make verify blocks the push on Linux" "verify" Linux verify
expect fail "failing make verify skips make verify-macos" "verify" Darwin verify
expect fail "failing make verify-macos blocks the push" "verify verify-macos" Darwin verify-macos
expect pass "branch deletion skips verification" "" Linux - "$delete_branch"
expect pass "branch deletion skips verification on macOS" "" Darwin - "$delete_branch"
expect pass "SHA-256 branch deletion skips verification" "" Darwin - "$delete_branch_sha256"
expect pass "tag deletion still runs verification" "verify" Linux - "$delete_tag"
expect pass "mixed deletion and update runs verification" "verify" Linux - "$delete_branch
$update_main"

# Real history for the path-filtered fast path.
git config user.email test@example.com
git config user.name Test
mkdir -p .githooks scripts
printf '#!/bin/sh\nexit 0\n' >.githooks/pre-push
printf '#!/bin/sh\nexit 0\n' >scripts/pre-push.test.sh
printf 'base\n' >README.md
git add .githooks/pre-push scripts/pre-push.test.sh README.md
git commit -q -m base
base_oid=$(git rev-parse HEAD)
git update-ref refs/remotes/origin/main "$base_oid"
git symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/main

printf '# hook change\n' >>.githooks/pre-push
git commit -qam hook
hook_oid=$(git rev-parse HEAD)

printf '# test change\n' >>scripts/pre-push.test.sh
git commit -qam tests
tests_oid=$(git rev-parse HEAD)

printf 'docs\n' >>README.md
git commit -qam docs
docs_oid=$(git rev-parse HEAD)

zero_oid=0000000000000000000000000000000000000000
hook_update="refs/heads/main $hook_oid refs/heads/main $base_oid"
tests_update="refs/heads/main $tests_oid refs/heads/main $hook_oid"
docs_update="refs/heads/main $docs_oid refs/heads/main $tests_oid"
hook_new_branch="refs/heads/feature $hook_oid refs/heads/feature $zero_oid"

expect pass "hook-only branch update runs only script tests" "test-scripts" Linux - "$hook_update" origin
expect pass "hook-only branch update skips macOS-only gate" "test-scripts" Darwin - "$hook_update" origin
expect pass "new branch with hook-only diff uses fast path" "test-scripts" Linux - "$hook_new_branch" origin
expect pass "new branch without remote-tracking base falls back" "verify" Linux - "$hook_new_branch"
expect pass "test-script-only update runs only script tests" "test-scripts" Linux - "$tests_update" origin
expect pass "non-allowlisted path falls back to full verify" "verify" Linux - "$docs_update" origin
expect pass "non-allowlisted path still runs macOS gate" "verify verify-macos" Darwin - "$docs_update" origin
expect fail "failing test-scripts blocks hook-only push" "test-scripts" Linux test-scripts "$hook_update" origin
expect pass "mixed deletion and hook-only update uses fast path" "test-scripts" Linux - "$delete_branch
$hook_update" origin

printf 'if then\n' >.githooks/pre-push
expect fail "shell syntax error blocks hook-only fast path" "" Linux - "$hook_update" origin
printf '#!/bin/sh\nexit 0\n# hook change\n' >.githooks/pre-push
