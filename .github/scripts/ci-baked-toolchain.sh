#!/usr/bin/env bash
# Detect a Go toolchain and Node baked into the runner image (hot-CI phase 1)
# and tell the workflow whether it may skip setup-go / setup-node.
#
# Writes `go=true|false` and `node=true|false` to $GITHUB_OUTPUT. It never
# fails the job: on an older image, or on a hosted runner, both are false and
# the job runs exactly the steps it ran before.
#
#   go    true only when the baked go is EXACTLY the version src/go.mod asks
#         for (toolchain line first, then the go directive), so a go.mod bump
#         falls back to setup-go instead of silently testing on the old Go.
#   node  true only when the baked node is the major in CI_BAKED_NODE_MAJOR
#         (default 22) and npm is present.
set -uo pipefail

GO_MOD="${GITHUB_WORKSPACE:-.}/src/go.mod"
BAKED_GO_ROOT="${CI_BAKED_GO_ROOT:-/usr/local/go}"
NODE_MAJOR="${CI_BAKED_NODE_MAJOR:-22}"
OUT="${GITHUB_OUTPUT:-/dev/stdout}"
PATH_FILE="${GITHUB_PATH:-/dev/null}"

go_ok=false
node_ok=false

want="$(sed -n 's/^toolchain[[:space:]]\{1,\}go\([0-9][0-9.]*\)[[:space:]]*$/\1/p' "$GO_MOD" 2>/dev/null | head -n1)"
[ -n "$want" ] || want="$(sed -n 's/^go[[:space:]]\{1,\}\([0-9][0-9.]*\)[[:space:]]*$/\1/p' "$GO_MOD" 2>/dev/null | head -n1)"
if [ -n "$want" ] && [ -x "$BAKED_GO_ROOT/bin/go" ] && [ -x "$BAKED_GO_ROOT/bin/gofmt" ]; then
  have="$(GOTOOLCHAIN=local "$BAKED_GO_ROOT/bin/go" env GOVERSION 2>/dev/null | sed 's/^go//')"
  if [ "$have" = "$want" ]; then
    echo "$BAKED_GO_ROOT/bin" >> "$PATH_FILE"
    go_ok=true
  else
    echo "baked go '$have' does not match go.mod '$want'; using setup-go"
  fi
fi

if command -v node >/dev/null 2>&1 && command -v npm >/dev/null 2>&1 \
  && [ "$(node --version 2>/dev/null | sed -n 's/^v\([0-9]*\)\..*/\1/p')" = "$NODE_MAJOR" ]; then
  node_ok=true
fi

echo "baked toolchain: go=$go_ok node=$node_ok gotestsum=$(command -v gotestsum >/dev/null 2>&1 && echo yes || echo no)"
{
  echo "go=$go_ok"
  echo "node=$node_ok"
} >> "$OUT"
exit 0
