#!/bin/sh
# Tests for scripts/install-config.sh.

set -eu

case $0 in
  */*) script_dir=${0%/*} ;;
  *) script_dir=. ;;
esac
script_dir=$(CDPATH= cd "$script_dir" && pwd)
repo_root=$(CDPATH= cd "$script_dir/.." && pwd)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

mkdir -p "$tmp/scripts"
cp "$repo_root/.env.example" "$tmp/.env.example"
cp "$repo_root/scripts/install-config.sh" "$tmp/scripts/install-config.sh"
chmod +x "$tmp/scripts/install-config.sh"

file_mode() {
  if stat -c '%a' "$1" >/dev/null 2>&1; then
    stat -c '%a' "$1"
  else
    stat -f '%Lp' "$1"
  fi
}

sh "$tmp/scripts/install-config.sh" >/dev/null || {
  printf 'install-config: first run failed\n' >&2
  exit 1
}
[ -f "$tmp/.env" ] || { printf 'install-config: .env was not created\n' >&2; exit 1; }
cmp -s "$tmp/.env.example" "$tmp/.env" || { printf 'install-config: .env does not match template\n' >&2; exit 1; }
mode=$(file_mode "$tmp/.env")
[ "$mode" = 600 ] || { printf 'install-config: .env mode = %s, want 600\n' "$mode" >&2; exit 1; }

printf '\nDETENT_PRIMARY_MODEL=operator-override\n' >>"$tmp/.env"
chmod 644 "$tmp/.env"
sh "$tmp/scripts/install-config.sh" >/dev/null || {
  printf 'install-config: second run failed\n' >&2
  exit 1
}
grep -q '^DETENT_PRIMARY_MODEL=operator-override$' "$tmp/.env" || {
  printf 'install-config: existing .env content was overwritten\n' >&2
  exit 1
}
mode=$(file_mode "$tmp/.env")
[ "$mode" = 600 ] || { printf 'install-config: existing .env mode = %s, want 600\n' "$mode" >&2; exit 1; }

if ! sh "$tmp/scripts/install-config.sh" --help >/dev/null 2>&1; then
  printf 'install-config: --help failed\n' >&2
  exit 1
fi
if sh "$tmp/scripts/install-config.sh" --unknown >/dev/null 2>&1; then
  printf 'install-config: unknown argument unexpectedly succeeded\n' >&2
  exit 1
fi

rm -f "$tmp/.env"
printf 'original\n' >"$tmp/real-env"
ln -s "$tmp/real-env" "$tmp/.env"
if sh "$tmp/scripts/install-config.sh" >/dev/null 2>&1; then
  printf 'install-config: symlink .env was not refused\n' >&2
  exit 1
fi
[ -L "$tmp/.env" ] || { printf 'install-config: symlink .env was replaced\n' >&2; exit 1; }
[ "$(cat "$tmp/real-env")" = original ] || { printf 'install-config: symlink target was modified\n' >&2; exit 1; }

rm -f "$tmp/.env"
mkdir "$tmp/.env"
if sh "$tmp/scripts/install-config.sh" >/dev/null 2>&1; then
  printf 'install-config: non-regular .env was not refused\n' >&2
  exit 1
fi
[ -d "$tmp/.env" ] || { printf 'install-config: non-regular .env was modified\n' >&2; exit 1; }

printf 'install-config script tests passed.\n'
