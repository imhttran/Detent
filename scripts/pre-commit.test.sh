#!/bin/sh
# Regression tests for .githooks/pre-commit, run in a throwaway repository.
set -eu

hook=$(cd "$(dirname "$0")/.." && pwd)/.githooks/pre-commit
# Under `git push` hooks these point at the real repository.
unset $(git rev-parse --local-env-vars)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
git init -q .

n=0
# expect <pass|fail> <description> [required output]
expect() {
  n=$((n + 1))
  before=$(git ls-files -s; git diff)
  if out=$(sh "$hook" 2>&1); then got=pass; else got=fail; fi
  after=$(git ls-files -s; git diff)
  case $out in *"${3-}"*) ;; *) got="$got without \"$3\"" ;; esac
  if [ "$got" != "$1" ] || [ "$before" != "$after" ]; then
    echo "not ok $n - $2: got $got"
    echo "$out"
    exit 1
  fi
  echo "ok $n - $2"
}
reset() { git rm -rfq --cached . >/dev/null 2>&1 || true; rm -rf ./*; }

good='package a\n\nfunc F() {}\n'
bad='package a\nfunc  F( ){}\n'

expect pass "empty index"

printf "$good" >a.go; printf '#!/bin/sh\necho ok\n' >a.sh; git add .
expect pass "formatted Go and valid shell"

reset; printf "$bad" >"sp ace.go"; git add .
expect fail "unformatted Go with a space in its name" 'gofmt -w "sp ace.go"'

reset; printf 'package\n' >a.go; git add .
expect fail "unparsable Go" "does not parse"

reset; printf 'if true; then\n' >a.sh; git add .
expect fail "shell syntax error by extension" "a.sh: staged content has a shell syntax error"

reset; printf '#!/usr/bin/env bash\nfor x in; do\n' >tool; git add .
expect fail "shell syntax error by shebang" "bash -n"

reset; printf '#!/usr/bin/env python3\nif True:\n' >tool.sh; git add .
expect pass "non-shell shebang is not parsed as shell"

reset; printf "$bad" >a.go; printf 'fi\n' >b.sh; git add .
expect fail "every failing file is reported" "b.sh"

reset; printf "$good" >a.go; git add .; printf "$bad" >a.go
expect pass "partially staged: bad working tree, good index"

reset; printf "$bad" >a.go; git add .; printf "$good" >a.go
expect fail "partially staged: good working tree, bad index" "a.go"

reset; printf 'echo ok\n' >a.sh; git add .; printf 'fi\n' >a.sh
expect pass "partially staged shell: index is checked"

reset; ln -s 'no such(' link.sh; ln -s missing link.go; git add .
expect pass "symlinks are skipped"

reset; printf 'x \n' >a.txt; git add .
expect fail "trailing whitespace" "whitespace"

reset; printf '%s\n' '<<<<<<< ours' >a.txt; git add .
expect fail "conflict marker" "conflict"
