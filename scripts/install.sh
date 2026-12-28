#!/bin/sh
# Installs a Detent release archive: install.sh <detent-VERSION-OS-ARCH.tar.gz> <prefix>
# Verifies the archive against SHA256SUMS beside it, unpacks it to
# <prefix>/releases/<name>, and atomically points <prefix>/bin/detent at it.
# Installing a newer archive upgrades; older releases stay for rollback.
# Touches nothing outside <prefix>; never edits shell or global configuration.
set -eu

[ $# -eq 2 ] || { echo "usage: $0 <archive.tar.gz> <prefix>" >&2; exit 2; }
archive=$1
prefix=$2
name=$(basename "$archive" .tar.gz)
sums="$(dirname "$archive")/SHA256SUMS"

[ -f "$archive" ] || { echo "install: $archive not found" >&2; exit 1; }
[ -f "$sums" ] || { echo "install: SHA256SUMS not found beside $archive" >&2; exit 1; }
want=$(awk -v f="$name.tar.gz" '$2 == f { print $1 }' "$sums")
[ -n "$want" ] || { echo "install: $name.tar.gz is not listed in $sums" >&2; exit 1; }
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$archive" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$archive" | awk '{ print $1 }')
fi
[ "$got" = "$want" ] || { echo "install: checksum mismatch for $archive" >&2; exit 1; }

mkdir -p "$prefix/releases" "$prefix/bin"
if [ ! -d "$prefix/releases/$name" ]; then
  stage=$(mktemp -d "$prefix/releases/.stage.XXXXXX")
  trap 'rm -rf "$stage"' EXIT
  tar -xzf "$archive" -C "$stage"
  [ -x "$stage/$name/bin/detent" ] || { echo "install: archive lacks $name/bin/detent" >&2; exit 1; }
  mv "$stage/$name" "$prefix/releases/$name"
fi
ln -s "../releases/$name/bin/detent" "$prefix/bin/.detent.$$"
mv -f "$prefix/bin/.detent.$$" "$prefix/bin/detent"
echo "installed $name; add $prefix/bin to PATH (operator .env: $prefix/.env)"
