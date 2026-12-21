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
# expect <pass|fail> <description> <make targets run, in order> <OS> [failing target]
expect() {
  n=$((n + 1))
  : >"$tmp/log"
  if out=$(PATH="$tmp/bin:$PATH" MAKE_LOG="$tmp/log" FAKE_OS=$4 FAIL_TARGET=${5-} sh "$hook" 2>&1); then got=pass; else got=fail; fi
  ran=$(tr '\n' ' ' <"$tmp/log")
  if [ "$got" != "$1" ] || [ "$ran" != "$3 " ]; then
    echo "not ok $n - $2: got $got, ran \"$ran\" (want \"$3\")"
    echo "$out"
    exit 1
  fi
  echo "ok $n - $2"
}

expect pass "Linux runs only make verify" "verify" Linux
expect pass "macOS runs make verify, then make verify-macos" "verify verify-macos" Darwin
expect fail "failing make verify blocks the push on Linux" "verify" Linux verify
expect fail "failing make verify skips make verify-macos" "verify" Darwin verify
expect fail "failing make verify-macos blocks the push" "verify verify-macos" Darwin verify-macos
