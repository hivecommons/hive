#!/usr/bin/env bash
# test-crux-tag-target.sh — proves a `crux/vX.Y.Z` tag on a hive commit later
# than the last src/crux change finds the crux commit already synced from the
# same tree. The tag for crux v0.5.0 failed because docs/MODULE.md carries the
# synced hive sha and the matcher compared it byte for byte (#22844).
#
# Usage: src/scripts/test-crux-tag-target.sh
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fail=0
pass() { echo "  ok: $*"; }
bad()  { echo "  FAIL: $*"; fail=1; }

command -v rsync >/dev/null || { echo "  skip: rsync not installed"; exit 0; }

g() { git -c user.name=t -c user.email=t@example.com "$@"; }

HIVE="$TMP/hive"; DEST="$TMP/dest"
mkdir -p "$HIVE/src/crux" "$DEST"
g -C "$HIVE" init -q
printf 'module github.com/hivecommons/hive/crux\n\ngo 1.22\n' > "$HIVE/src/crux/go.mod"
printf '# crux\n\nSee [docs](../docs/x.md).\n' > "$HIVE/src/crux/README.md"
g -C "$HIVE" add -A && g -C "$HIVE" commit -q -m crux
g -C "$DEST" init -q

publish() { CRUX_SKIP_BUILD=1 bash "$HERE/crux-publish.sh" "$HIVE" "$DEST" >/dev/null 2>&1; }

# Sync the src/crux commit onto crux main.
publish || bad "crux-publish.sh failed"
g -C "$DEST" add -A && g -C "$DEST" commit -q -m sync
synced="$(git -C "$DEST" rev-parse HEAD)"

# Hive moves on without touching src/crux; the tag lands on the later commit.
echo x > "$HIVE/other.txt"
g -C "$HIVE" add -A && g -C "$HIVE" commit -q -m later
publish || bad "crux-publish.sh failed on the tagged commit"
g -C "$DEST" add -A
if got="$(cd "$DEST" && bash "$HERE/crux-tag-target.sh" "$(git -C "$HIVE" rev-parse HEAD)")" && [ "$got" = "$synced" ]; then
  pass "tag on a later hive commit with the same src/crux finds the synced commit"
else
  bad "tag on a later hive commit did not match (got '${got:-}', want $synced)"
fi
g -C "$DEST" reset -q --hard HEAD

# A real src/crux change must not match the old sync.
echo 'package crux' > "$HIVE/src/crux/new.go"
g -C "$HIVE" add -A && g -C "$HIVE" commit -q -m change
publish || bad "crux-publish.sh failed on the changed commit"
g -C "$DEST" add -A
if got="$(cd "$DEST" && bash "$HERE/crux-tag-target.sh" "$(git -C "$HIVE" rev-parse HEAD)")"; then
  bad "a changed src/crux matched $got"
else
  pass "a changed src/crux tree finds no commit"
fi

exit $fail
