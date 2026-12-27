#!/bin/sh
# Guards the CI split and verification Makefile wiring.
set -eu
cd "$(dirname "$0")/.."

n=0
check() { # check <description> <command...>
  n=$((n + 1))
  desc=$1
  shift
  if "$@" >/dev/null 2>&1; then echo "ok $n - $desc"; else echo "not ok $n - $desc"; exit 1; fi
}

verify_recipe=$(awk '
  /^verify-linux:/ { inside = 1; next }
  inside && substr($0, 1, 1) == "\t" { print substr($0, 2); next }
  inside { exit }
' Makefile)

check_recipe_line() { # check_recipe_line <present|absent> <line>
  n=$((n + 1))
  want=$1
  line=$2
  found=false
  if printf '%s\n' "$verify_recipe" | grep -Fxq -- "$line"; then found=true; fi
  expected=false
  if [ "$want" = present ]; then expected=true; fi
  if [ "$found" = "$expected" ]; then
    echo "ok $n - verify-linux $want: $line"
  else
    echo "not ok $n - verify-linux $want: $line"
    exit 1
  fi
}

check "ci.yml runs on pull requests" grep -q '^  pull_request:' .github/workflows/ci.yml
check "ci.yml verifies Ubuntu with make verify-linux" grep -q 'make verify-linux' .github/workflows/ci.yml
check "ci.yml allocates no macOS runner" sh -c '! grep -qi macos .github/workflows/ci.yml'
check "ci.yml publishes build/coverage.out" grep -Fq 'path: build/coverage.out' .github/workflows/ci.yml
check "macos.yml is on demand" grep -q '^  workflow_dispatch:' .github/workflows/macos.yml
check "macos.yml runs for release tags" grep -q "tags: \['v\*'\]" .github/workflows/macos.yml
check "macos.yml does not run on pull requests" sh -c '! grep -q "pull_request" .github/workflows/macos.yml'
check "macos.yml runs make verify-macos" grep -q 'make verify-macos' .github/workflows/macos.yml
check "release.yml runs only for v* tags" sh -c "grep -q \"tags: \\['v\\*'\\]\" .github/workflows/release.yml && ! grep -Eq 'pull_request|workflow_dispatch|branches:' .github/workflows/release.yml"
check "release.yml verifies before building archives" sh -c "grep -n 'make verify-linux\|make dist' .github/workflows/release.yml | sort -t: -k1,1n | head -1 | grep -q verify-linux"
check "release.yml publishes dist/* without force or auto-merge" sh -c "grep -Fq 'gh release create' .github/workflows/release.yml && ! grep -Eq -- '--force|--clobber|merge' .github/workflows/release.yml"
check "Makefile defines dist target" grep -q '^dist:' Makefile
check "no workflow tolerates failure" sh -c '! grep -rq continue-on-error .github/workflows'
check "Makefile defines race-coverage target" grep -q '^race-coverage:' Makefile
check "race-coverage runs tests once with race and coverage" grep -Fq '$(GO) test -race -coverprofile=build/coverage.out ./...' Makefile
check "Makefile keeps standalone test target" grep -q '^test:' Makefile
check "Makefile keeps standalone race target" grep -q '^race:' Makefile
check "Makefile keeps standalone coverage target" grep -q '^coverage:' Makefile
check_recipe_line present '$(MAKE) verify-skills'
check_recipe_line present '$(MAKE) test-scripts'
check_recipe_line present '$(MAKE) lint'
check_recipe_line present '$(MAKE) race-coverage'
check_recipe_line present '$(MAKE) verify-build'
check_recipe_line absent '$(MAKE) test'
check_recipe_line absent '$(MAKE) race'
check_recipe_line absent '$(MAKE) coverage'
