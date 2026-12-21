#!/bin/sh
# Language-independent example verification command.
set -eu

mkdir -p reports
if grep -q "controlled fault injection" README.md; then
  echo "verify: controlled fault marker present" >&2
  exit 1
fi
test -s README.md
test -s notes/changes.md
printf 'verified\n' > reports/verify.txt
