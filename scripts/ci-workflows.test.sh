#!/bin/sh
# Guards the CI split: Ubuntu on every pull request, macOS only on demand/release.
set -eu
cd "$(dirname "$0")/.."

n=0
check() { # check <description> <command...>
  n=$((n + 1))
  desc=$1
  shift
  if "$@" >/dev/null 2>&1; then echo "ok $n - $desc"; else echo "not ok $n - $desc"; exit 1; fi
}

check "ci.yml runs on pull requests" grep -q '^  pull_request:' .github/workflows/ci.yml
check "ci.yml verifies Ubuntu with make verify-linux" grep -q 'make verify-linux' .github/workflows/ci.yml
check "ci.yml allocates no macOS runner" sh -c '! grep -qi macos .github/workflows/ci.yml'
check "macos.yml is on demand" grep -q '^  workflow_dispatch:' .github/workflows/macos.yml
check "macos.yml runs for release tags" grep -q "tags: \['v\*'\]" .github/workflows/macos.yml
check "macos.yml does not run on pull requests" sh -c '! grep -q "pull_request" .github/workflows/macos.yml'
check "macos.yml runs make verify-macos" grep -q 'make verify-macos' .github/workflows/macos.yml
check "no workflow tolerates failure" sh -c '! grep -rq continue-on-error .github/workflows'
