#!/usr/bin/env bash
# test-v7-sync-map-crux-lines.sh — v7-sync-map-crux-lines.py moves a drifted
# citation to the line it means in the pinned Crux, and leaves alone what it
# cannot be sure of. The checker is a stub that reports fixed drifts.
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/v7-sync-map-crux-lines.py"
WORKFLOW="$(cd "$(dirname "$0")/../workflows" && pwd)/v7-sync.yml"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail=0
want() { # want LABEL LINE-NUMBER TEXT
  if [ "$(sed -n "$2p" src/docs/a.md)" = "$3" ]; then echo "ok   $1"; else
    echo "FAIL $1: $(sed -n "$2p" src/docs/a.md)"; fail=1; fi
}

git init -q "$WORK/repo" && cd "$WORK/repo"
git config user.name test
git config user.email test@example.com
mkdir -p src/docs src/scripts src/crux/agent "$WORK/crux/agent"
printf '%s\n' 'package agent' '' '// only on v6' 'func a() {' '	send()' '}' 'func b() {' '	send()' '	gone()' '}' \
  > src/crux/agent/k.go
cat > src/docs/a.md <<'DOC'
`send` (`src/crux/agent/k.go:8`) submits.
Both: `src/crux/agent/k.go:5` and `src/crux/agent/k.go:7-8`.
`gone` (`src/crux/agent/k.go:9`) went.
v6 text (`src/crux/agent/k.go:8`).
Fine (`src/crux/agent/k.go:4`).
DOC
git add -A && git commit -qm v6
# The merged v7 tree: no src/crux, one line already moved by an earlier sync,
# one line v7 words differently.
git rm -rq --cached src/crux && rm -rf src/crux
sed -i.bak -e '1s/:8/:7/' -e '4s/v6 text/v7 text/' src/docs/a.md && rm src/docs/a.md.bak
# The pinned Crux: a comment dropped at the top, two lines added in the middle.
printf '%s\n' 'package agent' '' 'func a() {' '	send()' '}' 'func new() {' '}' 'func b() {' '	send()' '	other()' '}' \
  > "$WORK/crux/agent/k.go"
cat > src/scripts/check-docs-citations.py <<'STUB'
import sys
for cite in ("1 src/crux/agent/k.go:7", "2 src/crux/agent/k.go:7-8", "3 src/crux/agent/k.go:9", "4 src/crux/agent/k.go:8"):
    print(f"DRIFT src/docs/a.md:{cite} -> x lacks anchor(s) near cited range: y", file=sys.stderr)
sys.exit(1)
STUB
CRUX_SRC_DIR="$WORK/crux" python3 "$SCRIPT" HEAD > "$WORK/out"

# shellcheck disable=SC2016 # backticks are Markdown
{
want "a repeated call follows its own line" 1 '`send` (`src/crux/agent/k.go:9`) submits.'
want "a range moves, the citation beside it stays" 2 'Both: `src/crux/agent/k.go:5` and `src/crux/agent/k.go:8-9`.'
want "a line the pinned Crux does not have is left" 3 '`gone` (`src/crux/agent/k.go:9`) went.'
want "a docs line that is not v6's is left" 4 'v7 text (`src/crux/agent/k.go:8`).'
want "a citation that did not drift is left" 5 'Fine (`src/crux/agent/k.go:4`).'
}
if [ "$(grep -c '^MAPPED' "$WORK/out")" -eq 2 ] && [ "$(grep -c '^UNMAPPED' "$WORK/out")" -eq 2 ]; then
  echo "ok   every drift is reported"
else
  echo "FAIL the report"; cat "$WORK/out"; fail=1
fi
if awk '/v7-sync-map-crux-lines.py/ { m = NR } /check-docs-citations.py --fix/ { f = NR } END { exit !(m && f && m < f) }' "$WORKFLOW"; then
  echo "ok   v7-sync.yml maps lines before it runs the fixer"
else
  echo "FAIL v7-sync.yml does not map lines before the fixer"; fail=1
fi
exit "$fail"
