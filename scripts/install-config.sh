#!/bin/sh
# Create a local, gitignored .env from the tracked .env.example when missing.
# Existing .env content is always preserved. Global shell configuration is
# never modified.

set -eu

usage() {
  cat <<'EOF'
Usage: scripts/install-config.sh

Create .env from .env.example in the Detent configuration directory when it is
missing, restricting permissions to 0600. An existing .env is preserved.
EOF
}

case ${1:-} in
  "") ;;
  -h|--help)
    usage
    exit 0
    ;;
  *)
    printf 'install-config: unknown argument: %s\n' "$1" >&2
    usage >&2
    exit 2
    ;;
esac
if [ "$#" -gt 1 ]; then
  printf 'install-config: too many arguments\n' >&2
  usage >&2
  exit 2
fi

fail() {
  printf 'install-config: %s\n' "$*" >&2
  exit 1
}

case $0 in
  */*) script_dir=${0%/*} ;;
  *) script_dir=. ;;
esac
script_dir=$(CDPATH= cd "$script_dir" && pwd)
repo_root=$(CDPATH= cd "$script_dir/.." && pwd)

example=$repo_root/.env.example
target=$repo_root/.env

[ -f "$example" ] || fail "missing tracked template: .env.example"
[ -r "$example" ] || fail "cannot read .env.example"

if [ -e "$target" ] || [ -L "$target" ]; then
  if [ -L "$target" ]; then
    fail ".env is a symlink; refusing to follow it (replace it with a regular file)"
  fi
  [ -f "$target" ] || fail ".env exists but is not a regular file"
  chmod 600 "$target" || fail "failed to restrict .env permissions"
  printf 'preserved existing .env (permissions 600)\n'
  exit 0
fi

umask 077
if ! cp "$example" "$target"; then
  rm -f "$target"
  fail "failed to create .env from .env.example"
fi
chmod 600 "$target" || fail "failed to restrict .env permissions"
printf 'created .env from .env.example (permissions 600)\n'
