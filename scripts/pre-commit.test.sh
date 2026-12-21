#!/bin/sh
# Regression tests for .githooks/pre-commit, run in a throwaway repository.
set -eu

repo_root=$(CDPATH= cd "$(dirname "$0")/.." && pwd)
hook=$repo_root/.githooks/pre-commit
pre_push=$repo_root/.githooks/pre-push

grep -q 'exec make verify' "$pre_push" || {
  printf 'pre-commit test: pre-push no longer runs make verify\n' >&2
  exit 1
}
grep -q 'git config --local core.hooksPath .githooks' "$repo_root/Makefile" || {
  printf 'pre-commit test: install-hooks no longer configures repository-local hooks\n' >&2
  exit 1
}

# Under `git push` hooks these point at the real repository.
unset $(git rev-parse --local-env-vars)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
cd "$tmp"
git init -q .

n=0
# expect <pass|fail> <description> [required output...]
expect() {
  n=$((n + 1))
  want=$1
  desc=$2
  shift 2
  before=$(git ls-files -s; git status --porcelain=v1; git diff)
  if out=$(sh "$hook" 2>&1); then got=pass; else got=fail; fi
  after=$(git ls-files -s; git status --porcelain=v1; git diff)
  if [ "$before" != "$after" ]; then
    got="$got with modified index or working tree"
  fi
  for needle in "$@"; do
    case $out in
      *"$needle"*) ;;
      *) got="$got without \"$needle\"" ;;
    esac
  done
  if [ "$got" != "$want" ]; then
    printf 'not ok %s - %s: got %s\n%s\n' "$n" "$desc" "$got" "$out" >&2
    exit 1
  fi
  printf 'ok %s - %s\n' "$n" "$desc"
}
reset() { git rm -rfq --cached . >/dev/null 2>&1 || true; rm -rf ./*; }

good='package a\n\nfunc F() {}\n'
bad='package a\nfunc  F( ){}\n'

expect pass "empty index"

printf "$good" >a.go
printf '#!/bin/sh\necho ok\n' >a.sh
git add .
expect pass "formatted Go and valid shell"

reset
printf "$bad" >"sp ace.go"
git add .
expect fail "unformatted Go with a space in its name" 'gofmt -w "sp ace.go"' 'git add'

reset
printf 'package\n' >a.go
git add .
expect fail "unparsable Go" "does not parse" "gofmt -w \"a.go\""

reset
printf 'if true; then\n' >a.sh
git add .
expect fail "shell syntax error by extension" "a.sh: staged content has a shell syntax error" "git add"

reset
printf '#!/usr/bin/env bash\nfor x in; do\n' >tool
git add .
expect fail "shell syntax error by bash shebang" "bash -n"

reset
printf '#!/usr/bin/env sh\nif true; then\n' >tool
git add .
expect fail "shell syntax error by env sh shebang" "sh -n"

reset
printf '#!/bin/sh\necho ok\n' >tool
printf '#!/usr/bin/env bash\nfor x in 1; do echo "$x"; done\n' >bashtool
git add .
expect pass "valid non-extension shell scripts"

reset
printf '#!/usr/bin/env python3\nif True:\n' >tool.sh
git add .
expect pass "non-shell shebang is not parsed as shell"

reset
printf "$bad" >a.go
printf 'fi\n' >b.sh
git add .
expect fail "every failing file is reported" "a.go" "b.sh"

reset
printf "$good" >a.go
git add .
printf "$bad" >a.go
expect pass "partially staged: bad working tree, good index"

reset
printf "$bad" >a.go
git add .
printf "$good" >a.go
expect fail "partially staged: good working tree, bad index" "a.go"

reset
printf 'echo ok\n' >a.sh
git add .
printf 'fi\n' >a.sh
expect pass "partially staged shell: index is checked"

reset
ln -s 'no such(' link.sh
ln -s missing link.go
git add .
expect pass "symlinks are skipped"

reset
printf 'x \n' >a.txt
git add .
expect fail "trailing whitespace" "whitespace"

reset
printf '%s\n' '<<<<<<< ours' >a.txt
git add .
expect fail "conflict marker" "conflict"

reset
printf "$good" >a.go
git add .
git rm -q --cached a.go
expect pass "deleted staged file is skipped"
