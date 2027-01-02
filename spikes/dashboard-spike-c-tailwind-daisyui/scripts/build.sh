#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${OUT_DIR:-$ROOT/dist}"

"$ROOT/scripts/install-tools.sh"
rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR/fixtures"

(
  cd "$ROOT"
  ./.tools/tailwindcss -i src/input.css -o "$OUT_DIR/styles.css" --minify
)

install -m 0644 "$ROOT/index.html" "$OUT_DIR/index.html"
install -m 0644 "$ROOT/app.js" "$OUT_DIR/app.js"
install -m 0644 "$ROOT/fixtures/tracker-activity-density.json" \
  "$OUT_DIR/fixtures/tracker-activity-density.json"

echo "Built $OUT_DIR"
