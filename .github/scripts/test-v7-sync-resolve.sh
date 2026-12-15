#!/usr/bin/env bash
# test-v7-sync-resolve.sh — exercises .github/scripts/v7-sync-resolve.sh
# against throwaway repositories that reproduce the v6 -> v7 conflict shape
# (v7 = v6 with the Crux module cut), plus the cases that must still go to a
# human.
set -euo pipefail

RESOLVER="$(cd "$(dirname "$0")" && pwd)/v7-sync-resolve.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail=0

expect() {
  local name="$1" want="$2"
  shift 2
  local rc=0
  ( "$@" ) >"$WORK/$name.log" 2>&1 || rc=$?
  if { [ "$want" = ok ] && [ "$rc" -ne 0 ]; } || { [ "$want" = fail ] && [ "$rc" -eq 0 ]; }; then
    echo "FAIL $name (want $want, rc=$rc)"; sed 's/^/  /' "$WORK/$name.log"; fail=1
  else
    echo "ok   $name"
  fi
}

write_base() {
  mkdir -p src/crux/agent src/pkg/app src/scripts src/internal/testutil \
    .github/workflows .github/scripts src/docs/knowledge
  cat > src/crux/go.mod <<'EOF'
module github.com/hivecommons/hive/crux

go 1.26.12
EOF
  cat > src/crux/agent/m.go <<'EOF'
package agent

func Name() string { return "agent" }
EOF
  cat > src/pkg/app/app.go <<'EOF'
package app

import "github.com/hivecommons/hive/crux/agent"

func Run() string { return agent.Name() }
EOF
  cat > src/go.mod <<'EOF'
module github.com/hivecommons/hive

go 1.26.12

require github.com/hivecommons/hive/crux v0.0.0-00010101000000-000000000000

replace github.com/hivecommons/hive/crux => ./crux
EOF
  cat > src/go.work <<'EOF'
// Workspace for the two Go modules in src/: the Hive root module and ./crux.
go 1.26.12

use (
	.
	./crux
)
EOF
  echo "github.com/hivecommons/hive/crux" > src/internal/testutil/dashboard_import_allowlist.txt
  cat > .github/workflows/v2-tests.yml <<'EOF'
name: v2 tests
on: push
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo "./..."
EOF
  printf 'name: crux sync\non:\n  push:\n    branches: [v6]\n' > .github/workflows/crux-sync.yml
  printf 'name: retired\non: push\n' > .github/workflows/old.yml
  cat > .github/release-lines.yml <<'EOF'
release_lines: [v6, v7]
pinned:
  # Publishes src/crux to hivecommons/crux.
  crux-sync.yml: [ -v5]
  v2-tests.yml: []
  old.yml: []
EOF
  printf "const TRUSTED_SCRIPTS_TREE = '%s';\n" \
    0000000000000000000000000000000000000000 > .github/scripts/integration-governance.cjs
  echo "# Changelog" > CHANGELOG.md
}

pin_governance() {
  local tree
  tree="$(git rev-parse HEAD:src/scripts)"
  printf "const TRUSTED_SCRIPTS_TREE = '%s';\n" "$tree" \
    > .github/scripts/integration-governance.cjs
}

drop_crux_entry() {
  awk '
    /^  crux-sync\.yml:/ { nb = 0; next }
    /^  #/ { buf[++nb] = $0; next }
    { for (i = 1; i <= nb; i++) print buf[i]; nb = 0; print }
    END { for (i = 1; i <= nb; i++) print buf[i] }
  ' "$1" > "$1.new"
  mv "$1.new" "$1"
}

# new_repo DIR: base -> v7 (crux cut) and base -> v6 (still in-tree). Leaves
# the checkout on v7.
new_repo() {
  local d="$1"
  git init -q -b base "$d"
  cd "$d"
  git config user.name test
  git config user.email test@example.com
  write_base
  git add -A && git commit -qm base

  git checkout -qb v7
  git rm -q -r src/crux .github/workflows/crux-sync.yml
  sed -i.bak 's#github.com/hivecommons/hive/crux#github.com/hivecommons/crux#g' \
    src/pkg/app/app.go src/internal/testutil/dashboard_import_allowlist.txt
  rm -f src/pkg/app/app.go.bak src/internal/testutil/dashboard_import_allowlist.txt.bak
  cat > src/go.mod <<'EOF'
module github.com/hivecommons/hive

go 1.26.12

require github.com/hivecommons/crux v0.4.1-0.20261212080639-08aaf1b8a6a4
EOF
  cat > src/go.work <<'EOF'
// Workspace for the Go module in src/. Crux is the external module.
go 1.26.12

use (
	.
)
EOF
  # v7 keeps the current branch's side of the v2-tests hunk.
  sed -i.bak 's#- run: echo "./..."#- run: echo "./... (crux external)"#' .github/workflows/v2-tests.yml
  rm -f .github/workflows/v2-tests.yml.bak
  drop_crux_entry .github/release-lines.yml
  echo "# go-module-crux-dependency" > src/docs/knowledge/go-module-crux-dependency.md
  echo "Consumes github.com/hivecommons/crux." >> src/docs/knowledge/go-module-crux-dependency.md
  pin_governance
  git add -A && git commit -qm "v7 cuts crux over to the external module"

  git checkout -q base
  git checkout -qb v6
  # New in-tree file v7 never had: the merge has nothing to conflict with.
  cat > src/crux/agent/new.go <<'EOF'
package agent

func New() string { return "new" }
EOF
  # Conflicting import line: v6 keeps the nested module.
  cat > src/pkg/app/app.go <<'EOF'
package app

import (
	"fmt"

	"github.com/hivecommons/hive/crux/agent"
)

func Run() string { return fmt.Sprint(agent.Name()) }
EOF
  # Cleanly added importer of the nested module.
  cat > src/pkg/app/extra.go <<'EOF'
package app

import "github.com/hivecommons/hive/crux/agent"

func Extra() string { return agent.Name() + "-extra" }
EOF
  # The in-tree agent shard v7 removed.
  cat > .github/workflows/v2-tests.yml <<'EOF'
name: v2 tests
# v6-only comment
on: push
jobs:
  test-agent:
    runs-on: ubuntu-latest
    steps:
      - run: echo "agent"
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo "./..."
EOF
  echo "# Changelog" > CHANGELOG.md
  echo "- v6 entry" >> CHANGELOG.md
  pin_governance
  git add -A && git commit -qm "v6 keeps developing src/crux"

  git checkout -q v7
}

case_resolves() {
  new_repo "$WORK/ok" && cd "$WORK/ok"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"

  [ ! -e src/crux ] || { echo "src/crux survived"; return 1; }
  [ ! -e .github/workflows/crux-sync.yml ] || { echo "crux-sync.yml survived"; return 1; }
  grep -q 'github.com/hivecommons/crux/agent' src/pkg/app/app.go || { echo "app.go not rewritten"; return 1; }
  grep -q 'fmt.Sprint' src/pkg/app/app.go || { echo "app.go lost v6's edit"; return 1; }
  ! grep -q 'hivecommons/hive/crux' src/pkg/app/extra.go || { echo "extra.go not rewritten"; return 1; }
  ! grep -q '\./crux' src/go.work || { echo "go.work still lists ./crux"; return 1; }
  ! grep -q 'hivecommons/hive/crux' src/go.mod || { echo "go.mod still nested"; return 1; }
  grep -q 'github.com/hivecommons/crux v' src/go.mod || { echo "go.mod lacks external require"; return 1; }
  ! grep -q 'hivecommons/hive/crux' src/internal/testutil/dashboard_import_allowlist.txt \
    || { echo "allowlist not rewritten"; return 1; }
  ! grep -q 'crux-sync' .github/release-lines.yml || { echo "crux-sync entry survived"; return 1; }
  ! grep -q 'test-agent' .github/workflows/v2-tests.yml || { echo "agent shard survived"; return 1; }
  grep -q 'v6-only comment' .github/workflows/v2-tests.yml || { echo "lost v6's other change"; return 1; }
  grep -q 'crux external' .github/workflows/v2-tests.yml || { echo "lost v7's hunk"; return 1; }
  [ -f src/docs/knowledge/go-module-crux-dependency.md ] || { echo "v7-only crux doc dropped"; return 1; }
  ! grep -rqE '^(<<<<<<<|=======|>>>>>>>)' src .github CHANGELOG.md || { echo "markers remain"; return 1; }
  grep -qF "const TRUSTED_SCRIPTS_TREE = '$(git rev-parse :src/scripts)';" \
    .github/scripts/integration-governance.cjs || { echo "pin not re-pinned"; return 1; }
}

case_no_merge_refused() {
  new_repo "$WORK/nomerge" && cd "$WORK/nomerge"
  ! bash "$RESOLVER"
}

# v7 deleted a workflow v6 kept editing: that is not a Crux deletion, so a
# human has to decide whether the delete or the edit wins.
case_unrelated_delete_refused() {
  new_repo "$WORK/del" && cd "$WORK/del"
  git checkout -q v7
  git rm -q .github/workflows/old.yml
  drop_crux_entry .github/release-lines.yml 2>/dev/null || true
  sed -i.bak '/old\.yml:/d' .github/release-lines.yml && rm -f .github/release-lines.yml.bak
  git add -A && git commit -qm "v7 drops old.yml"
  git checkout -q v6
  printf 'name: retired\non: push\n# v6 edit\n' > .github/workflows/old.yml
  git add -A && git commit -qm "v6 edits old.yml"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  ! CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
}

# v7 added a file v6 does not have. It is v7-only content the resolver cannot
# re-apply, so it must refuse instead of deleting it.
case_v7_only_add_refused() {
  new_repo "$WORK/add" && cd "$WORK/add"
  echo 'package app' > src/pkg/app/v7only.go
  git add -A && git commit -qm "v7-only file"
  git checkout -q v6
  echo "- another v6 entry" >> CHANGELOG.md
  # Force a conflict so the resolver reaches the v7-only addition check
  # instead of stopping at "no conflicts".
  cat > src/pkg/app/app.go <<'EOF'
package app

import "github.com/hivecommons/hive/crux/agent"

func Run() string { return "v6:" + agent.Name() }
EOF
  git add -A && git commit -qm "v6 edits app"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  ! CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
}

# A build log with undefined crux symbols names the stale pin, the v6
# src/crux commits since it, and the pin command; any other log is left alone.
case_explains_stale_pin() {
  new_repo "$WORK/pin" && cd "$WORK/pin"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  printf '# github.com/hivecommons/hive/pkg/app\npkg/app/x.go:9:14: undefined: crux.HeadlessPromptCommandWithEffort\n' > "$WORK/pin.build"
  local rc=0
  bash "$RESOLVER" --explain-build-failure "$WORK/pin.build" >"$WORK/pin.out" 2>&1 || rc=$?
  [ "$rc" -eq 1 ] || { echo "want rc 1, got $rc"; return 1; }
  grep -q 'v0.4.1-0.20261212080639-08aaf1b8a6a4' "$WORK/pin.out" || { echo "pin not named"; cat "$WORK/pin.out"; return 1; }
  grep -q 'v6 keeps developing src/crux' "$WORK/pin.out" || { echo "v6 commit not listed"; cat "$WORK/pin.out"; return 1; }
  grep -q 'go get github.com/hivecommons/crux@' "$WORK/pin.out" || { echo "pin command missing"; return 1; }
  printf 'pkg/app/x.go:3:1: syntax error\n' > "$WORK/pin.other"
  rc=0
  bash "$RESOLVER" --explain-build-failure "$WORK/pin.other" >/dev/null 2>&1 || rc=$?
  [ "$rc" -eq 2 ] || { echo "unrelated failure: want rc 2, got $rc"; return 1; }
}

expect resolves case_resolves
expect explains-stale-pin case_explains_stale_pin
expect no-merge-refused case_no_merge_refused
expect unrelated-delete-refused case_unrelated_delete_refused
expect v7-only-add-refused case_v7_only_add_refused

[ "$fail" -eq 0 ] || exit 1
echo "v7-sync-resolve: all cases passed"
