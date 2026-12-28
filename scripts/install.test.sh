#!/bin/sh
# Builds two host-platform release archives plus installer asset and checks
# clean install from the release assets, upgrade, version output, skill
# discovery through the installed symlink, stable prefix .env discovery across
# upgrades, and checksum tamper refusal.
set -eu
cd "$(dirname "$0")/.."

# Git hooks export GIT_DIR and friends; left set, the throwaway `git init`
# below would operate on (and corrupt) the real repository.
for v in $(env | sed -n 's/^\(GIT_[A-Za-z_]*\)=.*/\1/p'); do unset "$v"; done

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
host="$(go env GOOS)/$(go env GOARCH)"
plat=$(echo "$host" | tr / -)
n=0
ok() { n=$((n + 1)); echo "ok $n - $1"; }
fail() { echo "not ok - $1" >&2; exit 1; }

for v in v0.0.1 v0.0.2; do
  go run ./scripts/release -version "$v" -out "$tmp/$v" -targets "$host" >/dev/null
done
[ -f "$tmp/v0.0.1/install.sh" ] || fail "release assets omit install.sh"
[ -x "$tmp/v0.0.1/install.sh" ] || fail "release install.sh is not executable"
ok "release emits install.sh installer asset"

# Run the README's own download and install commands against the local assets.
steps=$(grep -E '^(curl |sh \./install\.sh )' README.md)
[ "$(printf '%s\n' "$steps" | wc -l)" -eq 2 ] || fail "README install commands not found: $steps"
mkdir "$tmp/readme"
(cd "$tmp/readme" && env HOME="$tmp/readme" VERSION=v0.0.1 PLAT="$plat" BASE="file://$tmp/v0.0.1" sh -euc "$steps") >/dev/null || fail "README install commands"
"$tmp/readme/.local/share/detent/bin/detent" version | grep -q '^detent v0.0.1 ' || fail "README install version"
ok "README install commands work against release assets"

prefix="$tmp/prefix"
sh "$tmp/v0.0.1/install.sh" "$tmp/v0.0.1/detent-v0.0.1-$plat.tar.gz" "$prefix" >/dev/null
"$prefix/bin/detent" version | grep -q '^detent v0.0.1 ' || fail "clean install version"
ok "clean install reports v0.0.1"

# Skill discovery must work from a target repository through the PATH symlink.
# With no providers on PATH, `run` fails closed at preflight, which is only
# reached after the bundled skills were located.
mkdir "$tmp/target" "$tmp/cfg"
/bin/cp -R examples/target-repo/. "$tmp/target/"
(cd "$tmp/target" && git init -q . && git add -A && git -c user.email=t@example.invalid -c user.name=t commit -qm init)
out=$(cd "$tmp/target" && env -i HOME="$tmp" PATH=/usr/bin:/bin DETENT_CONFIG_DIR="$tmp/cfg" "$prefix/bin/detent" run --request x 2>&1 || true)
case "$out" in
  *"cannot locate lifecycle skills"*) fail "installed binary cannot find bundled skills: $out" ;;
  *"run failed: preflight"*) ;;
  *) fail "unexpected run output: $out" ;;
esac
ok "installed binary finds bundled skills through the PATH symlink"

(umask 077 && printf 'DETENT_PRIMARY_PROVIDER=bogus\n' > "$prefix/.env")
out=$(cd "$tmp/target" && env -i HOME="$tmp" PATH=/usr/bin:/bin "$prefix/bin/detent" run --request x 2>&1 || true)
case "$out" in
  *'unsupported provider "bogus"'*) ;;
  *) fail "installed prefix .env not loaded: $out" ;;
esac
ok "installed prefix .env is discovered"

sh "$tmp/v0.0.2/install.sh" "$tmp/v0.0.2/detent-v0.0.2-$plat.tar.gz" "$prefix" >/dev/null
"$prefix/bin/detent" version | grep -q '^detent v0.0.2 ' || fail "upgrade version"
[ -d "$prefix/releases/detent-v0.0.1-$plat" ] || fail "previous release removed"
ok "upgrade switches to v0.0.2 and keeps v0.0.1 for rollback"

out=$(cd "$tmp/target" && env -i HOME="$tmp" PATH=/usr/bin:/bin "$prefix/bin/detent" run --request x 2>&1 || true)
case "$out" in
  *'unsupported provider "bogus"'*) ;;
  *) fail "installed prefix .env lost after upgrade: $out" ;;
esac
ok "operator .env survives release upgrade"

sh "$tmp/v0.0.2/install.sh" "$tmp/v0.0.2/detent-v0.0.2-$plat.tar.gz" "$prefix" >/dev/null
ok "reinstalling the same version is idempotent"

printf x >> "$tmp/v0.0.1/detent-v0.0.1-$plat.tar.gz"
if sh "$tmp/v0.0.1/install.sh" "$tmp/v0.0.1/detent-v0.0.1-$plat.tar.gz" "$tmp/prefix2" >/dev/null 2>&1; then fail "tampered archive installed"; fi
[ ! -e "$tmp/prefix2/bin/detent" ] || fail "tampered install left a binary"
ok "tampered archive is refused"
