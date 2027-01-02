#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TOOLS="$ROOT/.tools"
TAILWIND_VERSION="v4.3.5"
DAISYUI_VERSION="v5.8.3"
DAISYUI_SHA="b1e758e7a719ca213ec51b2ebcc58678dd5b79a845b2853cb8a7426b53680762"

case "$(uname -s):$(uname -m)" in
  Linux:x86_64)
    asset="tailwindcss-linux-x64"
    tailwind_sha="e47695cee3f0d90623a91f3939b08bdee610eb5ad99340adff9d4145b284d6cc"
    ;;
  Linux:aarch64|Linux:arm64)
    asset="tailwindcss-linux-arm64"
    tailwind_sha="ffcd0d21dbd7c605dc12743ff0c0b47debc963c86b399674084c1c8f2c96ecad"
    ;;
  Darwin:x86_64)
    asset="tailwindcss-macos-x64"
    tailwind_sha="a63702686a3ed048b3135d84a73be49ea9d47f880c9b20e54b3ef60934ad8cdf"
    ;;
  Darwin:arm64)
    asset="tailwindcss-macos-arm64"
    tailwind_sha="f3f4f5d1727e2b693b8f1c9a1492b5dd87008c86ea286bee1589cb458e6235fc"
    ;;
  *)
    echo "Unsupported standalone platform: $(uname -s) $(uname -m)" >&2
    exit 1
    ;;
esac

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

verify() {
  local file="$1"
  local expected="$2"
  local actual
  actual="$(sha256 "$file")"
  if [[ "$actual" != "$expected" ]]; then
    echo "Checksum mismatch for $(basename "$file"): $actual" >&2
    exit 1
  fi
}

mkdir -p "$TOOLS"
work="$(mktemp -d /var/tmp/hive-spike-c-tools.XXXXXX)"
trap 'rm -rf "$work"' EXIT

if [[ ! -x "$TOOLS/tailwindcss" ]]; then
  curl -fsSL \
    "https://github.com/tailwindlabs/tailwindcss/releases/download/$TAILWIND_VERSION/$asset" \
    -o "$work/tailwindcss"
  verify "$work/tailwindcss" "$tailwind_sha"
  install -m 0755 "$work/tailwindcss" "$TOOLS/tailwindcss"
else
  verify "$TOOLS/tailwindcss" "$tailwind_sha"
fi

if [[ ! -f "$TOOLS/daisyui.mjs" ]]; then
  curl -fsSL \
    "https://github.com/saadeghi/daisyui/releases/download/$DAISYUI_VERSION/daisyui.mjs" \
    -o "$work/daisyui.mjs"
  verify "$work/daisyui.mjs" "$DAISYUI_SHA"
  install -m 0644 "$work/daisyui.mjs" "$TOOLS/daisyui.mjs"
else
  verify "$TOOLS/daisyui.mjs" "$DAISYUI_SHA"
fi

echo "Tailwind $TAILWIND_VERSION and daisyUI $DAISYUI_VERSION are ready in $TOOLS"
