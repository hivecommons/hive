#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FIRST="$ROOT/.measure-1"
SECOND="$ROOT/.measure-2"

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

rm -rf "$FIRST" "$SECOND"
OUT_DIR="$FIRST" "$ROOT/scripts/build.sh"
OUT_DIR="$SECOND" "$ROOT/scripts/build.sh"

if diff -qr "$FIRST" "$SECOND" >/dev/null; then
  echo "Build-twice byte stability: identical"
else
  echo "Build-twice byte stability: DIFFERENT" >&2
  diff -qr "$FIRST" "$SECOND" >&2
  exit 1
fi

echo
printf '%-48s %10s %10s  %s\n' "File" "Raw" "Gzip -9" "SHA-256"
total_raw=0
total_gzip=0
while IFS= read -r file; do
  rel="${file#"$FIRST"/}"
  raw="$(wc -c < "$file" | tr -d '[:space:]')"
  gzip_bytes="$(gzip -9 -c "$file" | wc -c | tr -d '[:space:]')"
  hash="$(sha256 "$file" | awk '{print substr($1, 1, 12)}')"
  printf '%-48s %10s %10s  %s\n' "$rel" "$raw" "$gzip_bytes" "$hash"
  total_raw=$((total_raw + raw))
  total_gzip=$((total_gzip + gzip_bytes))
done < <(find "$FIRST" -type f -print | LC_ALL=C sort)
printf '%-48s %10s %10s\n' "TOTAL" "$total_raw" "$total_gzip"

echo
echo "CSP and runtime-style audit:"
"$ROOT/scripts/check-csp.sh"

echo
echo "Custom CSS:"
wc -l -c "$ROOT/src/input.css"
