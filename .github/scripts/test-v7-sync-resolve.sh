#!/usr/bin/env bash
# test-v7-sync-resolve.sh — exercises .github/scripts/v7-sync-resolve.sh
# against throwaway repositories that reproduce the v6 -> v7 conflict shape
# (v7 = v6 with the Crux module cut), plus the cases that must still go to a
# human, and .github/scripts/v7-sync-stale-pin.sh against captured post-
# resolve build failures (the stale external Crux pin class, #24038).
#
# v7-owned coverage (#25247): a conflicted v7-owned file (a V7_KEEP .go
# adaptation, a Crux-naming Dockerfile) keeps v7's side of its hunks while
# v6's non-conflicting changes still merge, and a v7-only .go edit beyond
# the import rewrite outside V7_KEEP is refused instead of reset silently,
# unless V7_SUPERSEDED records that exact content as a reviewed stopgap.
# Stale-pin coverage: a delta already landed on crux main by hand is
# detected by shape and not re-ported, and a partly ported window is ported
# commit by commit, naming only the commits that do not apply (#27573).
# Repeated ports, partial or complete, use one branch and one PR (#28873), and
# a port branch with someone else's commits is never overwritten.
# Missing-port coverage (#27855): a crux package only v6 has is the stale-pin
# class, and --missing ports what crux main lacks when v7 builds.
# Pin coverage (#27380): the build pins crux main's tip by commit, never by
# branch name.
set -euo pipefail

RESOLVER="$(cd "$(dirname "$0")" && pwd)/v7-sync-resolve.sh"
DIAG="$(cd "$(dirname "$0")" && pwd)/v7-sync-stale-pin.sh"
PIN_CRUX="$(cd "$(dirname "$0")" && pwd)/v7-sync-pin-crux.sh"
SYNC_WORKFLOW="$(cd "$(dirname "$0")/../workflows" && pwd)/v7-sync.yml"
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
  cat > src/internal/testutil/sleep_ratchet_test.go <<'EOF'
package testutil

// sleepBaseline is the ratchet: the number of time.Sleep calls the tree may
// carry. v6 counts the nested Crux module's agent tests too.
const sleepBaseline = 203

// sleepRatchetRoots are the trees the ratchet walks.
var sleepRatchetRoots = []string{
	"..",
	"../crux",
}

// sleepBudget reports the ratchet's budget. Shared filler so v6's and v7's
// edits to this file land in separate merge hunks instead of one conflict.
func sleepBudget() int { return sleepBaseline }

// sleepAudit names the audit log. Shared filler, unchanged on both lines.
func sleepAudit() string { return "audit.log" }

// sleepVerbose toggles trace output. Shared filler, unchanged on both lines.
func sleepVerbose() bool { return false }
EOF
  cat > src/Dockerfile.contributor <<'EOF'
FROM golang:1.26
COPY src/go.mod src/go.sum ./
COPY src/crux/go.mod src/crux/go.sum ./crux/
RUN go build ./crux/cmd/crux

# Filler stage one, unchanged on both lines so v6's and v7's edits stay in
# separate merge hunks.
FROM alpine:3
RUN echo filler-one

# Filler stage two, unchanged on both lines.
FROM busybox:1
RUN echo filler-two
EOF
  # src/scripts must carry a committed file: pin_governance records the
  # subtree's tree hash, and the resolver re-pins it the same way.
  cat > src/scripts/generate-notice.sh <<'EOF'
#!/usr/bin/env bash
# Regenerates NOTICE from the module graph (fixture stand-in).
set -euo pipefail
printf 'NOTICE generated from the fixture module graph\n' > "${1:-NOTICE}"
EOF
  # The base carries the in-tree crux/agent test shard; the v7 cut removes
  # it, so v6's continued edits to the shard meet v7's deletion as a
  # conflict the resolver must settle on v7's side.
  cat > .github/workflows/v2-tests.yml <<'EOF'
name: v2 tests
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
  printf 'name: crux sync\non:\n  push:\n    branches: [v6]\n' > .github/workflows/crux-sync.yml
  printf 'name: crux size\non: push\n' > .github/workflows/crux-file-size-ratchet.yml
  printf 'name: retired\non: push\n' > .github/workflows/old.yml
  cat > .github/release-lines.yml <<'EOF'
release_lines: [v6, v7]
pinned:
  # Publishes src/crux to hivecommons/crux.
  crux-sync.yml: [ -v5]
  v2-tests.yml: []
  old.yml: []
EOF
  echo "100755 0000000000000000000000000000000000000000 src/scripts/stale.sh" \
    > .github/scripts/trusted-scripts.pin
  echo "# Changelog" > CHANGELOG.md
}

pin_governance() {
  git add -A
  git ls-tree -r -z --format='%(objectmode) %(objectname) %(path)' "$(git write-tree)" -- src/scripts \
    | tr '\0' '\n' | LC_ALL=C sort -t' ' -k3 > .github/scripts/trusted-scripts.pin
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
  git rm -q -r src/crux .github/workflows/crux-sync.yml .github/workflows/crux-file-size-ratchet.yml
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
  # The cut removes the in-tree agent shard and keeps v7's side of the
  # v2-tests hunk (the external-module run line).
  cat > .github/workflows/v2-tests.yml <<'EOF'
name: v2 tests
on: push
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo "./... (crux external)"
EOF
  drop_crux_entry .github/release-lines.yml
  cat > .github/workflows/dupl.yml <<'EOF'
name: dupl
on: push
jobs:
  dupl:
    runs-on: ubuntu-latest
    steps:
      - run: dupl ./... # external crux
  v7-only:
    runs-on: v7-only-pool
    steps:
      - run: echo v7
EOF
  printf '# Home (cmd/hive).\n/data/home\n' > src/internal/testutil/wire_contract_allowlist.txt
  echo "# go-module-crux-dependency" > src/docs/knowledge/go-module-crux-dependency.md
  echo "Consumes github.com/hivecommons/crux." >> src/docs/knowledge/go-module-crux-dependency.md
  pin_governance
  git add -A && git commit -qm "v7 cuts crux over to the external module"

  git checkout -q base
  git checkout -qb v6
  # A ratchet entry for a script only v6 has, beside one both lines have.
  printf 'src/crux/agent/record.sh SC2010 1\nbin/tool.sh SC2086 2\n' > .shellcheck-ratchet.txt
  # The wire-contract list as v6 has it; its comments name Crux.
  printf '# Home (cmd/hive, crux/agent, pkg/new).\n/data/home\n/data/new\n' \
    > src/internal/testutil/wire_contract_allowlist.txt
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
  # The in-tree agent shard v7 removed, still developing on v6: the merge
  # must conflict on it (v6's edit against v7's deletion) so the resolver
  # settles it on v7's side while v6's other changes to the file merge.
  cat > .github/workflows/v2-tests.yml <<'EOF'
name: v2 tests
# v6-only comment
on: push
jobs:
  test-agent:
    runs-on: ubuntu-latest
    steps:
      - run: echo "agent shard developed on v6"
  test:
    runs-on: ${{ fromJSON(vars.POOL_SPLIT || '["ubuntu-latest"]') }}
    steps:
      - run: echo "./..."
EOF
  # v6 still edits a workflow that went with src/crux on v7.
  printf 'name: crux size\non: push\n# v6 moved its runner\n' > .github/workflows/crux-file-size-ratchet.yml
  # A second v7-owned workflow, as v6 has it.
  cat > .github/workflows/dupl.yml <<'EOF'
name: dupl
on: push
jobs:
  dupl: # report only
    runs-on: ${{ vars.LIGHT }}
    steps:
      - run: dupl ./... ./crux/...
EOF
  # v6 adds an allowlist entry inside the Crux block while v7 rewrote the
  # block's module paths: the file must conflict, and the resolver must take
  # v6's side so the sed converts the new entry too — keeping v7's hunks
  # dropped it and TestDashboardImportRatchet failed on the merged tree
  # (#28450's metricscache, #28430).
  cat > src/internal/testutil/dashboard_import_allowlist.txt <<'EOF'
github.com/hivecommons/hive/crux
# metricscache: v6 added this inside the Crux block (#28450).
github.com/hivecommons/hive/crux/metricscache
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
  [ ! -e .github/workflows/crux-file-size-ratchet.yml ] || { echo "the crux size ratchet survived"; return 1; }
  grep -q 'github.com/hivecommons/crux/agent' src/pkg/app/app.go || { echo "app.go not rewritten"; return 1; }
  grep -q 'fmt.Sprint' src/pkg/app/app.go || { echo "app.go lost v6's edit"; return 1; }
  ! grep -q 'hivecommons/hive/crux' src/pkg/app/extra.go || { echo "extra.go not rewritten"; return 1; }
  ! grep -q '\./crux' src/go.work || { echo "go.work still lists ./crux"; return 1; }
  ! grep -q 'hivecommons/hive/crux' src/go.mod || { echo "go.mod still nested"; return 1; }
  grep -q 'github.com/hivecommons/crux v' src/go.mod || { echo "go.mod lacks external require"; return 1; }
  ! grep -q 'hivecommons/hive/crux' src/internal/testutil/dashboard_import_allowlist.txt \
    || { echo "allowlist not rewritten"; return 1; }
  grep -q 'github.com/hivecommons/crux/metricscache' src/internal/testutil/dashboard_import_allowlist.txt \
    || { echo "v6's allowlist entry added inside the Crux block was dropped"; return 1; }
  ! grep -q 'crux-sync' .github/release-lines.yml || { echo "crux-sync entry survived"; return 1; }
  git diff --cached --quiet v6 -- src/internal/testutil/wire_contract_allowlist.txt \
    || { echo "the wire-contract allowlist is not v6's"; return 1; }
  [ "$(cat .shellcheck-ratchet.txt)" = 'bin/tool.sh SC2086 2' ] \
    || { echo "the shellcheck ratchet kept a src/crux entry or lost another"; return 1; }
  ! grep -q 'test-agent' .github/workflows/v2-tests.yml || { echo "agent shard survived"; return 1; }
  grep -q 'v6-only comment' .github/workflows/v2-tests.yml || { echo "lost v6's other change"; return 1; }
  grep -q 'crux external' .github/workflows/v2-tests.yml || { echo "lost v7's hunk"; return 1; }
  # Each kept workflow still gets v6's runner line for every job it has.
  [ "$(grep 'runs-on' .github/workflows/v2-tests.yml)" = "    runs-on: \${{ fromJSON(vars.POOL_SPLIT || '[\"ubuntu-latest\"]') }}" ] \
    || { echo "v2-tests.yml lost v6's runner line"; return 1; }
  [ "$(grep 'runs-on' .github/workflows/dupl.yml)" = "    runs-on: \${{ vars.LIGHT }}
    runs-on: v7-only-pool" ] || { echo "dupl.yml lost v6's runner line, or a v7-only job's"; return 1; }
  grep -q 'dupl ./... # external crux' .github/workflows/dupl.yml || { echo "dupl.yml lost v7's step"; return 1; }
  [ -f src/docs/knowledge/go-module-crux-dependency.md ] || { echo "v7-only crux doc dropped"; return 1; }
  ! grep -rqE '^(<<<<<<<|=======|>>>>>>>)' src .github CHANGELOG.md || { echo "markers remain"; return 1; }
  # `:src/scripts` cannot name a directory (it is index-entry syntax), so
  # read the subtree the same way the resolver does: from the written tree.
  git ls-tree -r -z --format='%(objectmode) %(objectname) %(path)' "$(git write-tree)" -- src/scripts \
    | tr '\0' '\n' | LC_ALL=C sort -t' ' -k3 | cmp -s - .github/scripts/trusted-scripts.pin \
    || { echo "pin not re-pinned"; return 1; }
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
  # instead of stopping at "no conflicts": v6 reorganizes the import block
  # v7's cut rewrote, so the two sides' edits overlap.
  cat > src/pkg/app/app.go <<'EOF'
package app

import (
	"fmt"

	"github.com/hivecommons/hive/crux/agent"
)

func Run() string { return fmt.Sprint("v6:" + agent.Name()) }
EOF
  git add -A && git commit -qm "v6 edits app"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  ! CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
}

# changelog.d is v7's release-notes backlog, not v6 content to reset (#27380).
# v6's releases consume fragments (compile them into CHANGELOG.md and delete
# them) while v7 has not compiled them yet, so the forward-merge carries v6's
# deletion and v7 would silently lose notes it still owes — the docs-currency
# review of #26961; its hand restore (e4ca0342ce) is what made every later
# sync die on "v7-only addition outside the Crux externalization". The
# resolver must restore a fragment v6 consumed, keep a v7-only fragment v6
# never had, take v6's newly added fragment, and leave deleted a fragment
# v7's own release already consumed.
case_changelog_fragments_kept() {
  new_repo "$WORK/frag" && cd "$WORK/frag"
  git checkout -q base
  # Two fragments on the shared base, so both lines inherit them.
  mkdir -p changelog.d
  echo "- fixed: both lines still owe this note (#1)" > changelog.d/fixed-1-both.md
  echo "- fixed: v7's release consumes this one (#2)" > changelog.d/fixed-2-v7consumes.md
  git add -A && git commit -qm "base: two fragments"
  git checkout -q v6
  git merge -q --no-edit base
  # v6's release consumed fixed-1 (compiled into CHANGELOG.md, deleted) and
  # v6 gained a brand new fragment.
  git rm -q changelog.d/fixed-1-both.md
  echo "- v6 entry" >> CHANGELOG.md
  echo "- added: v6's new fragment (#3)" > changelog.d/added-3-v6new.md
  git add -A && git commit -qm "v6 consumes fixed-1 and adds a fragment"
  git checkout -q v7
  git merge -q --no-edit base
  # v7's own release consumed fixed-2 while v6 still carries it, and v7
  # restored a fragment v6 never had (the #26961 hand-restore shape).
  git rm -q changelog.d/fixed-2-v7consumes.md
  echo "- v7 entry" >> CHANGELOG.md
  echo "- fixed: restored on v7 only (#4)" > changelog.d/fixed-4-v7only.md
  git add -A && git commit -qm "v7 consumes fixed-2 and carries a v7-only fragment"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"

  [ -f changelog.d/fixed-1-both.md ] \
    || { echo "the fragment v6 consumed was not restored"; return 1; }
  grep -qF 'both lines still owe this note' changelog.d/fixed-1-both.md \
    || { echo "the restored fragment lost v7's content"; return 1; }
  [ -f changelog.d/added-3-v6new.md ] \
    || { echo "v6's new fragment did not merge"; return 1; }
  [ -f changelog.d/fixed-4-v7only.md ] \
    || { echo "the v7-only fragment was dropped"; return 1; }
  [ ! -e changelog.d/fixed-2-v7consumes.md ] \
    || { echo "the fragment v7's release consumed was resurrected"; return 1; }
  ! grep -rqE '^(<<<<<<<|=======|>>>>>>>)' src .github CHANGELOG.md || { echo "markers remain"; return 1; }
}

# A fragment v6 both added and released since the last sync never existed on
# v7, so there is no v7 copy to keep: the resolver must take it from v6's
# history (#27408 lost 161 notes this way). One v6 dropped without releasing it
# (a revert) and one v7 already released stay deleted.
case_changelog_fragments_released_between_syncs() {
  new_repo "$WORK/frag-between" && cd "$WORK/frag-between"
  git checkout -q v6
  mkdir -p changelog.d
  echo "- fixed: first wording (#5)" > changelog.d/fixed-5-between.md
  echo "- fixed: reverted on v6 (#6)" > changelog.d/fixed-6-reverted.md
  echo "- fixed: v7 already released this (#7)" > changelog.d/fixed-7-v7released.md
  git add -A && git commit -qm "v6 adds three fragments"
  echo "- fixed: released wording (#5)" > changelog.d/fixed-5-between.md
  git rm -q changelog.d/fixed-6-reverted.md
  git add -A && git commit -qm "v6 rewords fixed-5 and reverts fixed-6"
  # The release lands as a merge commit, like the release-gate PRs do.
  git checkout -qb release-gate
  git rm -q changelog.d/fixed-5-between.md changelog.d/fixed-7-v7released.md
  echo "- v6 release" >> CHANGELOG.md
  git add -A && git commit -qm "release v6"
  git checkout -q v6
  git merge -q --no-ff --no-edit release-gate
  git checkout -q v7
  mkdir -p changelog.d
  echo "- fixed: v7 already released this (#7)" > changelog.d/fixed-7-v7released.md
  git add -A && git commit -qm "v7 restores fixed-7"
  git rm -q changelog.d/fixed-7-v7released.md
  echo "- v7 release" >> CHANGELOG.md
  git add -A && git commit -qm "release v7"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"

  [ -f changelog.d/fixed-5-between.md ] \
    || { echo "the fragment v6 added and released between syncs was not restored"; return 1; }
  grep -qxF -- '- fixed: released wording (#5)' changelog.d/fixed-5-between.md \
    || { echo "the restored fragment is not the text v6 released"; return 1; }
  git ls-files --error-unmatch changelog.d/fixed-5-between.md >/dev/null \
    || { echo "the restored fragment is not staged"; return 1; }
  [ ! -e changelog.d/fixed-6-reverted.md ] \
    || { echo "a fragment v6 dropped without releasing was restored"; return 1; }
  [ ! -e changelog.d/fixed-7-v7released.md ] \
    || { echo "the fragment v7's release consumed was resurrected"; return 1; }
}

# A sync can leave a v6 note out on purpose, because v7 does not carry the
# fix yet (#27408 held back two). It is on the next merge base, so v6 releasing
# it later must not bring it back: v7's release notes would claim the fix.
case_changelog_fragment_held_back_stays_out() {
  new_repo "$WORK/frag-held" && cd "$WORK/frag-held"
  git checkout -q v6
  mkdir -p changelog.d
  echo "- fixed: held back on v7 (#8)" > changelog.d/fixed-8-held.md
  git add -A && git commit -qm "v6 adds fixed-8"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
  git rm -q -f changelog.d/fixed-8-held.md
  git commit -qm "sync v6, holding fixed-8 back"
  git checkout -q v6
  git rm -q changelog.d/fixed-8-held.md
  echo "- v6 release" >> CHANGELOG.md
  echo "// v6 edit" >> src/crux/agent/m.go
  git add -A && git commit -qm "release v6"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"

  [ ! -e changelog.d/fixed-8-held.md ] \
    || { echo "a fragment the last sync held back was restored"; return 1; }
}

expect changelog-fragments-released-between-syncs ok case_changelog_fragments_released_between_syncs
expect changelog-fragment-held-back-stays-out ok case_changelog_fragment_held_back_stays_out

# v7 owns files beyond the import rewrite (the external-module adaptations).
# When v6 edits the same regions the resolver must keep v7's side of those
# conflict hunks instead of taking v6's, while v6's changes outside the
# conflicting hunks still merge (#25247: the adaptations were reset to v6's
# side on every sync and re-applied by hand four times).
case_v7_owned_conflict_kept() {
  new_repo "$WORK/keep" && cd "$WORK/keep"
  # v7 adapts the sleep ratchet to the external module: a beyond-import
  # change at a V7_KEEP path.
  git checkout -q v7
  cat > src/internal/testutil/sleep_ratchet_test.go <<'EOF'
package testutil

// sleepBaseline is the ratchet. Crux is the external module
// github.com/hivecommons/crux on this line, so its agent tests are not in
// this checkout and the count is lower.
const sleepBaseline = 141

// sleepRatchetRoots are the trees the ratchet walks: no ../crux here.
var sleepRatchetRoots = []string{
	"..",
}

// sleepBudget reports the ratchet's budget. Shared filler so v6's and v7's
// edits to this file land in separate merge hunks instead of one conflict.
func sleepBudget() int { return sleepBaseline }

// sleepAudit names the audit log. Shared filler, unchanged on both lines.
func sleepAudit() string { return "audit.log" }

// sleepVerbose toggles trace output. Shared filler, unchanged on both lines.
func sleepVerbose() bool { return false }

// probe locates the external module's source checkout.
func probe() string { return ".crux-src" }
EOF
  # v7 adapts Dockerfile.contributor to build crux from the external module.
  cat > src/Dockerfile.contributor <<'EOF'
FROM golang:1.26
COPY src/go.mod src/go.sum ./
RUN go build github.com/hivecommons/crux/cmd/crux

# Filler stage one, unchanged on both lines so v6's and v7's edits stay in
# separate merge hunks.
FROM alpine:3
RUN echo filler-one

# Filler stage two, unchanged on both lines.
FROM busybox:1
RUN echo filler-two
EOF
  git add -A && git commit -qm "v7 adapts the ratchet and the contributor image"
  # v6 bumps its own baseline (conflicts with the adaptation) and adds an
  # unrelated helper in the middle of the shared filler (must survive the
  # merge as its own hunk, away from both conflicting regions).
  git checkout -q v6
  cat > src/internal/testutil/sleep_ratchet_test.go <<'EOF'
package testutil

// sleepBaseline is the ratchet: the number of time.Sleep calls the tree may
// carry. v6 counts the nested Crux module's agent tests too.
const sleepBaseline = 204

// sleepRatchetRoots are the trees the ratchet walks.
var sleepRatchetRoots = []string{
	"..",
	"../crux",
}

// sleepBudget reports the ratchet's budget. Shared filler so v6's and v7's
// edits to this file land in separate merge hunks instead of one conflict.
func sleepBudget() int { return sleepBaseline }

// helper is v6's unrelated addition to the same file.
func helper() string { return "v6-helper" }

// sleepAudit names the audit log. Shared filler, unchanged on both lines.
func sleepAudit() string { return "audit.log" }

// sleepVerbose toggles trace output. Shared filler, unchanged on both lines.
func sleepVerbose() bool { return false }
EOF
  # v6 edits the build line (conflicts with v7's external form) and appends
  # an unrelated stage after the shared filler (must survive the merge).
  cat > src/Dockerfile.contributor <<'EOF'
FROM golang:1.26
COPY src/go.mod src/go.sum ./
COPY src/crux/go.mod src/crux/go.sum ./crux/
RUN go build -trimpath ./crux/cmd/crux

# Filler stage one, unchanged on both lines so v6's and v7's edits stay in
# separate merge hunks.
FROM alpine:3
RUN echo filler-one

# Filler stage two, unchanged on both lines.
FROM busybox:1
RUN echo filler-two

COPY node:26-slim /opt/node
EOF
  git add -A && git commit -qm "v6 bumps the baseline and edits the contributor image"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"

  grep -q 'sleepBaseline = 141' src/internal/testutil/sleep_ratchet_test.go \
    || { echo "v7's ratchet adaptation was reset to v6's side"; return 1; }
  grep -q '\.crux-src' src/internal/testutil/sleep_ratchet_test.go \
    || { echo "v7's external-module probe was dropped"; return 1; }
  ! grep -q '"\.\./crux"' src/internal/testutil/sleep_ratchet_test.go \
    || { echo "v6's crux ratchet root survived into v7's ratchet"; return 1; }
  grep -q 'v6-helper' src/internal/testutil/sleep_ratchet_test.go \
    || { echo "v6's non-conflicting Go change did not merge"; return 1; }
  ! grep -q 'sleepBaseline = 204' src/internal/testutil/sleep_ratchet_test.go \
    || { echo "v6's conflicting baseline won over v7's"; return 1; }
  grep -q 'go build github.com/hivecommons/crux/cmd/crux' src/Dockerfile.contributor \
    || { echo "v7's external-module build was reset to v6's side"; return 1; }
  ! grep -q '\-trimpath' src/Dockerfile.contributor \
    || { echo "v6's conflicting build flag won over v7's"; return 1; }
  ! grep -q 'COPY src/crux' src/Dockerfile.contributor \
    || { echo "v6's nested-module COPY survived into v7's image"; return 1; }
  grep -q 'node:26-slim' src/Dockerfile.contributor \
    || { echo "v6's non-conflicting Dockerfile change did not merge"; return 1; }
  ! grep -rqE '^(<<<<<<<|=======|>>>>>>>)' src .github CHANGELOG.md || { echo "markers remain"; return 1; }
}

# A v7-only .go edit beyond the Crux import rewrite at a path that is not in
# V7_KEEP: reset-to-v6 would drop it with no diff left to see, so the
# resolver must refuse instead (#25247).
case_unknown_go_adaptation_refused() {
  new_repo "$WORK/unknown" && cd "$WORK/unknown"
  git checkout -q v7
  cat >> src/pkg/app/app.go <<'EOF'

// V7Only is a v7-only edit beyond the import rewrite.
func V7Only() string { return "v7-only" }
EOF
  git add -A && git commit -qm "v7-only go edit outside V7_KEEP"
  git checkout -q v6
  cat > src/pkg/app/app.go <<'EOF'
package app

import "github.com/hivecommons/hive/crux/agent"

func Run() string { return "v6:" + agent.Name() }
EOF
  git add -A && git commit -qm "v6 edits app"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  ! CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER" 2>"$WORK/unknown.err" \
    || { echo "resolver accepted an unknown v7-only Go edit"; return 1; }
  grep -q 'not in V7_KEEP' "$WORK/unknown.err" \
    || { echo "the refusal does not name V7_KEEP"; cat "$WORK/unknown.err"; return 1; }
}

# A v7 stopgap v6 already supersedes (PR 27746): V7_SUPERSEDED takes v6's side
# of the exact reviewed content, and any other v7 content is still refused —
# pointing at the stale recorded blob, not at V7_KEEP, whose remedy would keep
# the stopgap and drop v6's version of the file.
case_superseded_stopgap_takes_v6() {
  new_repo "$WORK/superseded" && cd "$WORK/superseded"
  local path=src/pkg/app/app.go resolver="$WORK/superseded-resolver.sh" blob
  git checkout -q v7
  cat >> "$path" <<'EOF'

// Stopgap is v7's temporary version of what v6 has.
func Stopgap() string { return "stopgap" }
EOF
  git add -A && git commit -qm "v7 stopgap"
  blob="$(git rev-parse "HEAD:$path")"
  sed "s#^V7_SUPERSEDED=(#&\"$path@$blob\"#" "$RESOLVER" > "$resolver"
  git checkout -q v6
  cat > "$path" <<'EOF'
package app

import "github.com/hivecommons/hive/crux/agent"

func Run() string { return "v6:" + agent.Name() }

// Stopgap is v6's full version.
func Stopgap() string { return "real" }
EOF
  git add -A && git commit -qm "v6 has the real version"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$resolver" || return 1
  diff <(git show "v6:$path" | sed 's#hivecommons/hive/crux#hivecommons/crux#') "$path" \
    || { echo "the result is not v6's version"; return 1; }

  git reset -q --hard v7
  echo '// a later v7 edit' >> "$path"
  git add -A && git commit -qm "v7 edits the file again"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  ! CRUX_MODULE_VERSION=v0.4.1-test bash "$resolver" 2>"$WORK/superseded.err" \
    || { echo "resolver accepted a v7 edit the entry does not record"; return 1; }
  grep -qxF "$path" "$WORK/superseded.err" \
    || { echo "the refusal does not name $path"; cat "$WORK/superseded.err"; return 1; }
  grep -q 'no longer matches its recorded blob' "$WORK/superseded.err" \
    || { echo "the refusal does not name the stale V7_SUPERSEDED blob"; cat "$WORK/superseded.err"; return 1; }
  ! grep -q 'Add them to V7_KEEP' "$WORK/superseded.err" \
    || { echo "the drifted refusal recommends the V7_KEEP remedy"; cat "$WORK/superseded.err"; return 1; }
}

# The sync scripts name Crux but belong to v6: v7 must get v6's copy, content
# and mode, not a mix that keeps v7's side of the conflict hunks.
case_sync_scripts_take_v6() {
  new_repo "$WORK/sync-scripts" && cd "$WORK/sync-scripts"
  local path files=(.github/scripts/v7-sync-resolve.sh .github/scripts/test-v7-sync-resolve.sh)
  git checkout -q v7
  for path in "${files[@]}"; do echo '# crux: stale v7 copy' > "$path"; done
  git add -A && git commit -qm "v7 has stale sync scripts"
  git checkout -q v6
  for path in "${files[@]}"; do echo '# crux: v6 copy' > "$path"; chmod +x "$path"; done
  git add -A && git commit -qm "v6 updates the sync scripts"
  git checkout -q v7
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER" || return 1
  git diff --cached --exit-code v6 -- "${files[@]}" \
    || { echo "v7 did not get v6's sync scripts"; return 1; }
}

# The stale-pin diagnostic (#24038): v6 added Crux API the external pin
# lacks, so the post-resolve build fails on undefined Crux symbols. The
# diagnostic must name the symbols, the v6 src/crux commits since the pinned
# version, and the port / pin / NOTICE recipe, and must leave non-Crux
# undefined symbols out of the Crux list.
case_stale_pin_diagnosed() {
  new_repo "$WORK/pin" && cd "$WORK/pin"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
  cat > "$WORK/pin-build.log" <<'EOF'
# github.com/hivecommons/hive/pkg/app
pkg/app/app.go:9:15: undefined: agent.HeadlessPromptCommandWithEffort
pkg/app/extra.go:6:22: c.SetResponseBodyTaint undefined (type agent.Client has no field or method SetResponseBodyTaint)
pkg/app/app.go:10:9: undefined: localpkg.Missing
EOF
  CRUX_PINNED_SUBJECT="base" bash "$DIAG" "$WORK/pin-build.log" > "$WORK/pin-report.md"
  grep -q 'agent.HeadlessPromptCommandWithEffort' "$WORK/pin-report.md" \
    || { echo "crux symbol missing from the report"; return 1; }
  grep -q 'SetResponseBodyTaint' "$WORK/pin-report.md" \
    || { echo "field/method error missing from the report"; return 1; }
  ! grep -q 'localpkg.Missing' "$WORK/pin-report.md" \
    || { echo "non-crux symbol listed as a crux symbol"; return 1; }
  grep -q 'v6 keeps developing src/crux' "$WORK/pin-report.md" \
    || { echo "v6 src/crux delta missing from the report"; return 1; }
  grep -q 'v0.4.1-0.20261212080639-08aaf1b8a6a4' "$WORK/pin-report.md" \
    || { echo "pinned version missing from the report"; return 1; }
  grep -q 'apply --index /tmp/crux-port.patch' "$WORK/pin-report.md" \
    || { echo "port recipe missing from the report"; return 1; }
  grep -q 'generate-notice.sh NOTICE' "$WORK/pin-report.md" \
    || { echo "NOTICE regen missing from the report"; return 1; }
}

# A build failure that is not about Crux symbols is not the stale-pin class:
# the diagnostic refuses so the workflow fails with the bare build error.
case_stale_pin_other_failure_refused() {
  new_repo "$WORK/nopin" && cd "$WORK/nopin"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
  cat > "$WORK/nopin-build.log" <<'EOF'
pkg/app/app.go:10:9: undefined: localpkg.Missing
EOF
  ! bash "$DIAG" "$WORK/nopin-build.log"
}

# v6 added a whole package, so `go mod tidy` fails before `go build` runs and
# the log holds only its message (#27926). That is the stale-pin class too, but
# the same message about another module is not. The workflow must send the
# output of all three commands to the log the diagnostic reads.
case_stale_pin_new_package() {
  new_repo "$WORK/newpkg" && cd "$WORK/newpkg"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
  cat > "$WORK/newpkg.log" <<'EOF'
go: upgraded github.com/hivecommons/crux v0.6.1-0.20261229133545-40b30bfe5769 => v0.6.1-0.20261230021720-9eb1eb8571b3
go: finding module for package github.com/hivecommons/crux/cmdguard
go: github.com/hivecommons/hive/cmd/hive-bob-guard imports
	github.com/hivecommons/crux/cmdguard: module github.com/hivecommons/crux@latest found (v0.6.0), but does not contain package github.com/hivecommons/crux/cmdguard
EOF
  CRUX_PINNED_SUBJECT=base bash "$DIAG" "$WORK/newpkg.log" > "$WORK/newpkg-report.md" \
    || { echo "a missing crux package was not taken for the stale-pin class"; return 1; }
  grep -qF 'github.com/hivecommons/crux/cmdguard: package not in' "$WORK/newpkg-report.md" \
    || { echo "the missing package is not named in the report"; return 1; }
  sed 's#hivecommons/crux#example/other#g' "$WORK/newpkg.log" > "$WORK/otherpkg.log"
  if bash "$DIAG" "$WORK/otherpkg.log" >/dev/null; then
    echo "a package missing from another module was taken for the stale-pin class"; return 1
  fi
  awk '/v7-sync-pin-crux.sh/ { on = 1 } on && /^ *\) >"\$\{build_log\}" 2>&1; then/ { ok = 1 } END { exit !ok }' \
    "$SYNC_WORKFLOW" || { echo "v7-sync.yml does not log the pin, tidy and build output"; return 1; }
}

# --missing: the tree builds, but crux main lacks v6 commits (#27855).
missing_run() {
  local d="$1" want="$2" rc=0
  CRUX_PORTED_THROUGH="$(git rev-parse 'v6~3')" CRUX_REMOTE="$d.crux" STUB_GH_LOG="$d.gh.log" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" --missing > "$d.missing.md" 2> "$d.missing.err" || rc=$?
  [ "$rc" -eq "$want" ] || { echo "want rc $want, got $rc"; cat "$d.missing.err"; return 1; }
}

case_missing_ported_without_build_failure() {
  local d="$WORK/missing" pin tip first
  stale_pin_fixture "$d" add_v6_window || return 1
  cd "$d"
  pin="$(git hash-object src/go.mod)"
  first="$(git rev-parse 'v6~2')"
  missing_run "$d" 0 || return 1
  [ "$(git --git-dir="$d.crux" rev-list --count main..v6-port-missing)" -eq 3 ] \
    || { echo "want all three missing commits on v6-port-missing"; return 1; }
  grep -qF 'https://github.com/hivecommons/crux/pull/1' "$d.missing.md" \
    || { echo "the port PR is not named"; return 1; }
  [ "$(git hash-object src/go.mod)" = "$pin" ] || { echo "--missing changed the v7 pin"; return 1; }

  # Same commits on the same crux main: neither the branch nor the PR changes.
  tip="$(git --git-dir="$d.crux" rev-parse v6-port-missing)"
  : > "$d.gh.log"
  missing_run "$d" 0 || return 1
  [ "$(git --git-dir="$d.crux" rev-parse v6-port-missing)" = "$tip" ] \
    || { echo "an up-to-date port branch was pushed again"; return 1; }
  ! grep -qxE 'edit|create' "$d.gh.log" || { echo "an up-to-date port PR was touched"; return 1; }

  # crux main moved: the branch is rebuilt on its new tip, in the same PR.
  git clone -q "$d.crux" "$d.other"
  echo unrelated > "$d.other/unrelated.txt"
  git -C "$d.other" add -A
  git -C "$d.other" -c user.name=test -c user.email=test@example.com commit -qm "crux moves on"
  git -C "$d.other" push -q origin HEAD:main
  missing_run "$d" 0 || return 1
  git --git-dir="$d.crux" merge-base --is-ancestor main v6-port-missing \
    && [ "$(git --git-dir="$d.crux" rev-list --count main..v6-port-missing)" -eq 3 ] \
    || { echo "the port branch was not rebuilt on crux main"; return 1; }
  [ "$(wc -l < "$d.tools/bin/open-prs")" -eq 1 ] || { echo "the rebuild opened a second PR"; return 1; }

  # Merged as a squash that keeps the Hive-Commit lines: nothing is missing.
  git -C "$d.other" fetch -q origin
  git -C "$d.other" -c user.name=test -c user.email=test@example.com merge -q --squash origin/v6-port-missing >/dev/null
  git -C "$d.other" -c user.name=test -c user.email=test@example.com commit -qm "port" \
    -m "$(git --git-dir="$d.crux" log --format=%B main..v6-port-missing)"
  git -C "$d.other" push -q origin HEAD:main
  git -C "$d.other" log -1 --format=%B | grep -qx "Hive-Commit: ${first}" || { echo "bad fixture"; return 1; }
  : > "$d.gh.log"
  # With v7 level the checkout can be a line that has no crux pin to read.
  rm src/go.mod
  missing_run "$d" 0 || return 1
  grep -qF 'main has every v6' "$d.missing.md" || { echo "a finished port is still reported"; cat "$d.missing.md"; return 1; }
  ! grep -qxE 'edit|create' "$d.gh.log" || { echo "a PR was opened with nothing missing"; return 1; }
}

# The two sandbox admission policies live outside src/crux, but crux keeps
# byte-identical copies in kubejob/testdata, so a port carries them too.
add_v6_policy_change() {
  mkdir -p src/deploy/k8s
  echo 'policy: job' > src/deploy/k8s/sandbox-job-admission.yaml
  echo 'policy: copy' > src/deploy/k8s/sandbox-job-copy-admission.yaml
  echo 'policy: other' > src/deploy/k8s/other-admission.yaml
  git add -A && git commit -qm "v6 changes the admission policies"
}

case_missing_ports_admission_policies() {
  local d="$WORK/missing-policy" name copy
  stale_pin_fixture "$d" add_v6_policy_change || return 1
  cd "$d"
  CRUX_PORTED_THROUGH="$(git rev-parse 'v6^')" CRUX_REMOTE="$d.crux" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" --missing > "$d.md" 2> "$d.err" || { cat "$d.err"; return 1; }
  copy="$(git --git-dir="$d.crux" ls-tree -r --name-only v6-port-missing -- kubejob src)"
  [ "$copy" = "$(printf 'kubejob/testdata/%s\n' sandbox-job-admission.yaml sandbox-job-copy-admission.yaml)" ] \
    || { echo "want only the two policies, in kubejob/testdata; got: $copy"; return 1; }
  for name in sandbox-job-admission.yaml sandbox-job-copy-admission.yaml; do
    diff "src/deploy/k8s/$name" <(git --git-dir="$d.crux" show "v6-port-missing:kubejob/testdata/$name") \
      || { echo "$name is not byte-identical in crux"; return 1; }
  done
}

# A commit that does not apply stays named on every run, also after the ones
# that did apply have merged and become crux main's tip.
case_missing_names_failed_commits() {
  local d="$WORK/missing-failed" second run
  stale_pin_fixture "$d" add_v6_window || return 1
  cd "$d"
  second="$(git rev-parse 'v6^')"
  hand_port_on_main "$d" ''
  for run in before-merge after-merge; do
    missing_run "$d" 4 || return 1
    grep -qF "\`${second}\` v6 adds Second" "$d.missing.md" \
      || { echo "$run: the commit that does not apply is not named"; return 1; }
    git --git-dir="$d.crux" update-ref refs/heads/main refs/heads/v6-port-missing
  done
}

# The pinned crux commit cannot be mapped to a v6 src/crux commit (the
# subject lookup fails): the report falls back to every v6 src/crux commit
# since the last sync and says so.
case_stale_pin_unmapped_fallback() {
  new_repo "$WORK/unmapped" && cd "$WORK/unmapped"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER"
  cat > "$WORK/unmapped-build.log" <<'EOF'
pkg/app/app.go:9:15: undefined: agent.Headless
EOF
  CRUX_PINNED_SUBJECT="a subject no v6 commit has" bash "$DIAG" "$WORK/unmapped-build.log" \
    > "$WORK/unmapped-report.md"
  grep -q 'v6 keeps developing src/crux' "$WORK/unmapped-report.md" \
    || { echo "fallback delta missing from the report"; return 1; }
  grep -q 'since the last sync' "$WORK/unmapped-report.md" \
    || { echo "fallback caveat missing from the report"; return 1; }
}

# A bare repository standing in for hivecommons/crux main, seeded with the
# module as it looked when the v7 pin was cut (the base tree's src/crux).
make_crux_remote() {
  local remote="$1" seed="$1.seed"
  # HEAD must name main, as on GitHub: a clone of a bare repository whose
  # HEAD is the default master checks out nothing.
  git init -q --bare -b main "$remote"
  git init -q -b main "$seed"
  cd "$seed"
  git config user.name test
  git config user.email test@example.com
  mkdir -p agent
  cat > go.mod <<'EOF'
module github.com/hivecommons/crux

go 1.26.12
EOF
  cat > agent/m.go <<'EOF'
package agent

func Name() string { return "agent" }
EOF
  git add -A && git commit -qm "crux main at the pinned commit"
  git push -q "$remote" HEAD:main
  cd - >/dev/null
}

# Stub toolchain for the --apply path: `go get` records the requested commit
# in the require line the way the real command does, `gh` returns a PR URL,
# and each has a failure switch so the test can stop one step at a time.
make_stubs() {
  local bin="$1/bin"
  mkdir -p "$bin"
  cat > "$bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  get)
    [ "${STUB_GO_FAIL:-}" = pin ] && { echo "stub: go get failed" >&2; exit 1; }
    spec="$2"; sha="${spec##*@}"; mod="${spec%@*}"
    new="v0.5.0-0.20261215000000-${sha:0:12}"
    esc="$(printf '%s' "$mod" | sed 's#\.#\\.#g')"
    sed -i.bak -E "s#^require ${esc} v[^[:space:]]+\$#require ${mod} ${new}#" go.mod
    rm -f go.mod.bak
    ;;
  mod) : ;;
  build)
    [ "${STUB_GO_FAIL:-}" = verify ] && { echo "stub: go build failed" >&2; exit 1; }
    : ;;
  *) : ;;
esac
EOF
  cat > "$bin/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "${STUB_GH_FAIL:-}" = 1 ] && { echo "stub: gh failed" >&2; exit 1; }
[ -z "${STUB_GH_LOG:-}" ] || printf '%s\n' "$@" >> "$STUB_GH_LOG"
# Open PRs are remembered as "<head branch> <url>" lines, and like the real
# gh a second `pr create` for the same branch fails.
state="$(dirname "$0")/open-prs"
touch "$state"
head=''
prev=''
for a in "$@"; do
  [ "$prev" = --head ] && head="$a"
  prev="$a"
done
url="$(awk -v b="$head" '$1 == b { print $2 }' "$state")"
case "$1 $2" in
  'pr list') [ -z "$url" ] || echo "$url" ;;
  'pr edit') echo "$3" ;;
  'pr create')
    [ -z "$url" ] || { echo "stub: a pull request for $head already exists" >&2; exit 1; }
    url="https://github.com/hivecommons/crux/pull/$(( $(wc -l < "$state") + 1 ))"
    echo "$head $url" >> "$state"
    echo "$url" ;;
  *) echo "stub: unexpected gh $*" >&2; exit 1 ;;
esac
EOF
  chmod +x "$bin/go" "$bin/gh"
}

# The NOTICE generator stub lives outside the repository (with the toolchain
# stubs) and is selected with NOTICE_GENERATOR: a stub inside the tree is an
# "unexpected change against v6" to the resolver and would be staged by
# --apply's `git add -A`.
make_notice_stub() {
  cat > "$1/generate-notice.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "${STUB_NOTICE_FAIL:-}" = 1 ] && { echo "stub: generate-notice failed" >&2; exit 1; }
printf 'NOTICE regenerated by the test stub\n' > "${1:-NOTICE}"
EOF
  export NOTICE_GENERATOR="$1/generate-notice.sh"
}

# stale_pin_fixture DIR [V6_HOOK]: the merge in progress with the resolver
# run, a crux remote at the pinned commit, and the stubs in DIR.tools.
# V6_HOOK, when given, runs on the v6 branch before the merge to add more
# v6 src/crux commits to the window.
stale_pin_fixture() {
  local d="$1" hook="${2:-}"
  new_repo "$d" && cd "$d"
  if [ -n "$hook" ]; then
    git checkout -q v6
    "$hook" || return 1
    git checkout -q v7
  fi
  make_crux_remote "$d.crux"
  make_stubs "$d.tools"
  make_notice_stub "$d.tools"
  git merge --no-ff --no-commit v6 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  CRUX_MODULE_VERSION=v0.4.1-test bash "$RESOLVER" || return 1
  cat > "$d-build.log" <<'EOF'
# github.com/hivecommons/hive/pkg/app
pkg/app/app.go:9:15: undefined: agent.HeadlessPromptCommandWithEffort
EOF
}

# --apply: detected stale pin -> delta ported to a crux branch -> pin bumped ->
# NOTICE regenerated -> build verified. Exit 3 is "applied"; the caller then
# commits the tree instead of aborting.
case_stale_pin_applied() {
  local d="$WORK/applied"
  stale_pin_fixture "$d" || return 1
  cd "$d"
  local rc=0
  CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" "$d-build.log" --apply > "$WORK/applied-report.md" 2> "$WORK/applied.err" || rc=$?
  [ "$rc" -eq 3 ] || { echo "want rc 3 (applied), got $rc"; cat "$WORK/applied.err"; return 1; }

  local branch sha
  branch=v6-port-missing
  git --git-dir="$d.crux" rev-parse --verify -q "refs/heads/${branch}" >/dev/null \
    || { echo "port branch ${branch} not pushed to the crux remote"; return 1; }
  sha="$(git --git-dir="$d.crux" rev-parse "refs/heads/${branch}")"
  git --git-dir="$d.crux" show "refs/heads/${branch}:agent/new.go" | grep -q 'func New' \
    || { echo "ported delta missing from the crux branch"; return 1; }
  git --git-dir="$d.crux" show "refs/heads/${branch}:agent/m.go" >/dev/null \
    || { echo "the crux branch is not rooted on crux main"; return 1; }
  grep -q "github.com/hivecommons/crux v0.5.0-0.20261215000000-${sha:0:12}" src/go.mod \
    || { echo "v7 pin was not bumped to the ported commit"; return 1; }
  [ -f NOTICE ] && grep -q 'NOTICE regenerated by the test stub' NOTICE \
    || { echo "NOTICE was not regenerated"; return 1; }
  grep -q 'auto-ported the Crux delta' "$WORK/applied-report.md" \
    || { echo "applied summary missing"; return 1; }
  git diff --cached --name-only | grep -qx 'src/go.mod' \
    || { echo "the pin bump is not staged"; return 1; }
}

# The port push authenticates with a Basic extraheader, not Bearer:
# GitHub's git smart-HTTP endpoint answers Bearer with 401 and the
# credential-less runner dies with "could not read Username"
# (50640050078 / 50640449794). The GIT_BIN seam records the push's
# -c arguments; the harness's file remote ignores the github.com-scoped
# header, so the cycle still completes.
case_stale_pin_push_auth() {
  local d="$WORK/push-auth"
  stale_pin_fixture "$d" || return 1
  cd "$d"
  cat > "$d.tools/bin/git-rec" <<'EOF'
#!/usr/bin/env bash
for a in "$@"; do
  case "$a" in
    http.https://github.com/.extraheader=*) printf '%s\n' "$a" ;;
  esac
done >> "${GIT_PUSH_HEADER_LOG:?}"
exec git "$@"
EOF
  chmod +x "$d.tools/bin/git-rec"
  local want rc
  want="http.https://github.com/.extraheader=AUTHORIZATION: basic $(printf 'x-access-token:sekrit-token' | base64 | tr -d '\n')"
  rc=0
  CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" CRUX_TOKEN=sekrit-token \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" GIT_BIN="$d.tools/bin/git-rec" \
    GIT_PUSH_HEADER_LOG="$d/push-headers.log" \
    bash "$DIAG" "$d-build.log" --apply \
    > "$WORK/push-auth-report.md" 2> "$WORK/push-auth.err" || rc=$?
  [ "$rc" -eq 3 ] || { echo "want rc 3 (applied), got $rc"; cat "$WORK/push-auth.err"; return 1; }
  grep -qxF "$want" "$d/push-headers.log" \
    || { echo "the port push did not carry the Basic auth header:"; cat "$d/push-headers.log"; return 1; }
  if grep -q 'Bearer' "$d/push-headers.log"; then
    echo "the port push still carries a Bearer header"
    return 1
  fi
}

# A failure in any one step stops with a named reason and the report, and
# never proceeds to commit a half-resolved tree.
case_stale_pin_apply_failure() {
  local step d rc extra
  for step in port port-pr pin notice verify; do
    d="$WORK/fail-${step}"
    stale_pin_fixture "$d" || return 1
    cd "$d"
    extra=()
    case "$step" in
      port) extra=(CRUX_REMOTE="$d/no-such-crux") ;;
      port-pr) extra=(STUB_GH_FAIL=1) ;;
      pin) extra=(STUB_GO_FAIL=pin) ;;
      notice) extra=(STUB_NOTICE_FAIL=1) ;;
      verify) extra=(STUB_GO_FAIL=verify) ;;
    esac
    rc=0
    env CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" \
      GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" "${extra[@]}" \
      bash "$DIAG" "$d-build.log" --apply \
      > "$WORK/fail-${step}-report.md" 2> "$WORK/fail-${step}.err" || rc=$?
    [ "$rc" -eq 4 ] || { echo "${step}: want rc 4 (apply failed), got $rc"; return 1; }
    grep -qF "apply failed at ${step}" "$WORK/fail-${step}.err" \
      || { echo "${step}: failing step not named on stderr"; cat "$WORK/fail-${step}.err"; return 1; }
    grep -q 'stale Crux pin' "$WORK/fail-${step}-report.md" \
      || { echo "${step}: report not written on failure"; return 1; }
  done
}

# The delta is already on crux main (ported by hand or by an earlier run):
# --apply must not re-port it. It skips the port branch and PR, re-bumps the
# pin to main's tip, regenerates NOTICE, and still proves the build
# (#25247: the re-port collided on agent/advisor_hook.go and blocked the
# sync).
case_stale_pin_already_ported() {
  local d="$WORK/ported"
  stale_pin_fixture "$d" || return 1
  cd "$d"
  # Land the same delta on crux main by hand: the v6 src/crux delta is the
  # new agent file, path-rewritten to the crux repo root.
  git clone -q "$d.crux" "$d.crux-work"
  mkdir -p "$d.crux-work/agent"
  cat > "$d.crux-work/agent/new.go" <<'EOF'
package agent

func New() string { return "new" }
EOF
  git -C "$d.crux-work" add -A
  git -C "$d.crux-work" -c user.name=test -c user.email=test@example.com \
    commit -qm "port the v6 delta by hand"
  git -C "$d.crux-work" push -q origin HEAD:main
  local main_tip rc
  main_tip="$(git --git-dir="$d.crux" rev-parse refs/heads/main)"
  rc=0
  CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" "$d-build.log" --apply \
    > "$WORK/ported-report.md" 2> "$WORK/ported.err" || rc=$?
  [ "$rc" -eq 3 ] || { echo "want rc 3 (applied), got $rc"; cat "$WORK/ported.err"; return 1; }
  # No port branch, no port PR: the delta was already there.
  git --git-dir="$d.crux" rev-parse --verify -q "refs/heads/v6-port-missing" >/dev/null 2>&1 \
    && { echo "a port branch was pushed although the delta was already ported"; return 1; }
  grep -q "github.com/hivecommons/crux v0.5.0-0.20261215000000-${main_tip:0:12}" src/go.mod \
    || { echo "v7 pin was not bumped to crux main's tip"; return 1; }
  [ -f NOTICE ] && grep -q 'NOTICE regenerated by the test stub' NOTICE \
    || { echo "NOTICE was not regenerated"; return 1; }
  grep -qi 'already' "$WORK/ported-report.md" \
    || { echo "the report does not say the delta was already ported"; return 1; }
  git diff --cached --name-only | grep -qx 'src/go.mod' \
    || { echo "the pin bump is not staged"; return 1; }
}

# A partly ported window (#27573): v6 adds three src/crux commits since the
# pin; crux main already has the first by hand (no trailer) and the second
# reshaped by hand with a `Hive-Commit:` trailer. The whole-window patch
# neither reverse-applies nor applies, so the sync used to stop on all
# three. Per commit, only the third is ported.
add_v6_window() {
  cat > src/crux/agent/second.go <<'X'
package agent

func Second() string { return "second" }
X
  git add -A && git commit -qm "v6 adds Second"
  cat > src/crux/agent/third.go <<'X'
package agent

func Third() string { return "third" }
X
  git add -A && git commit -qm "v6 adds Third"
}

# hand_port_on_main DIR TRAILER: land v6's new.go as is and second.go in a
# different shape on crux main; TRAILER (may be empty) goes in the message.
hand_port_on_main() {
  local d="$1" trailer="$2"
  git clone -q "$d.crux" "$d.crux-work"
  cat > "$d.crux-work/agent/new.go" <<'X'
package agent

func New() string { return "new" }
X
  cat > "$d.crux-work/agent/second.go" <<'X'
package agent

// Second is reshaped by the hand port.
func Second() string { return "2nd" }
X
  git -C "$d.crux-work" add -A
  git -C "$d.crux-work" -c user.name=test -c user.email=test@example.com \
    commit -qm "hand port of New and Second" ${trailer:+-m "$trailer"}
  git -C "$d.crux-work" push -q origin HEAD:main
}

case_stale_pin_partly_ported() {
  local d="$WORK/partly"
  stale_pin_fixture "$d" add_v6_window || return 1
  cd "$d"
  local second third branch rc=0
  second="$(git rev-parse 'v6^')"
  third="$(git rev-parse v6)"
  branch=v6-port-missing
  hand_port_on_main "$d" "Hive-Commit: ${second}"
  CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" "$d-build.log" --apply \
    > "$WORK/partly-report.md" 2> "$WORK/partly.err" || rc=$?
  [ "$rc" -eq 3 ] || { echo "want rc 3 (applied), got $rc"; cat "$WORK/partly.err"; return 1; }
  git --git-dir="$d.crux" show "refs/heads/${branch}:agent/third.go" | grep -q 'func Third' \
    || { echo "the commit that applies was not ported"; return 1; }
  git --git-dir="$d.crux" show "refs/heads/${branch}:agent/second.go" | grep -q '"2nd"' \
    || { echo "the trailer-recorded hand port was overwritten"; return 1; }
  [ "$(git --git-dir="$d.crux" rev-list --count "main..refs/heads/${branch}")" -eq 1 ] \
    || { echo "want exactly one port commit on ${branch}"; return 1; }
  git --git-dir="$d.crux" log -1 --format=%B "refs/heads/${branch}" | grep -qx "Hive-Commit: ${third}" \
    || { echo "the port commit does not carry the Hive-Commit trailer"; return 1; }
  git --git-dir="$d.crux" log -1 --format=%s "refs/heads/${branch}" | grep -qx 'v6 adds Third' \
    || { echo "the port commit does not keep the v6 subject"; return 1; }
  grep -q 'Ported now: 1' "$WORK/partly-report.md" \
    && grep -q 'nothing left to apply): 1' "$WORK/partly-report.md" \
    && grep -q 'trailer on `hivecommons/crux`: 1' "$WORK/partly-report.md" \
    || { echo "the per-commit outcome is missing from the report"; cat "$WORK/partly-report.md"; return 1; }
}

# Without the trailer the reshaped hand port of Second neither reverse-
# applies nor applies: --apply names that commit alone, still pushes the
# one that applies as a partial port PR, and stops (exit 4).
case_stale_pin_names_failed_commits() {
  local d="$WORK/named"
  stale_pin_fixture "$d" add_v6_window || return 1
  cd "$d"
  local first second third branch rc=0
  first="$(git rev-parse 'v6~2')"
  second="$(git rev-parse 'v6^')"
  third="$(git rev-parse v6)"
  branch=v6-port-missing
  hand_port_on_main "$d" ''
  CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" STUB_GH_LOG="$WORK/named-gh.log" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" "$d-build.log" --apply \
    > "$WORK/named-report.md" 2> "$WORK/named.err" || rc=$?
  [ "$rc" -eq 4 ] || { echo "want rc 4 (apply failed), got $rc"; cat "$WORK/named.err"; return 1; }
  grep -qF "apply failed at port: 1 v6 src/crux commit(s) do not apply" "$WORK/named.err" \
    && grep -qF "${second:0:12}" "$WORK/named.err" \
    || { echo "the failing commit is not named on stderr"; cat "$WORK/named.err"; return 1; }
  grep -qF "\`${second}\` v6 adds Second" "$WORK/named-report.md" \
    || { echo "the failing commit is not named in the report"; return 1; }
  if grep -qF "\`${first}\`" "$WORK/named-report.md" || grep -qF "\`${third}\`" "$WORK/named-report.md"; then
    echo "a commit that is present or applies is listed for a hand port"; return 1
  fi
  grep -qF 'https://github.com/hivecommons/crux/pull/1' "$WORK/named-report.md" \
    || { echo "the report does not link the partial port PR"; return 1; }
  grep -qF 'Every sync run names them again' "$WORK/named-report.md" \
    && grep -qF 'Every sync run names them again' "$WORK/named-gh.log" \
    || { echo "the report or the partial port PR does not warn before merging"; return 1; }
  git --git-dir="$d.crux" show "refs/heads/${branch}:agent/third.go" | grep -q 'func Third' \
    || { echo "the commit that applies was not pushed as a partial port"; return 1; }
  ! git diff --cached --name-only | grep -qx 'src/go.mod' \
    || { echo "the pin was bumped although the port is partial"; return 1; }

  # Step 1 of the printed recipe, run for one commit, must add that commit on
  # top of crux main and leave the reshaped hand port alone.
  recipe_step_one() {
    sed -n '/^# 1\. Port/,/^# 2\. Bump/p' "$WORK/named-report.md" \
      | sed -e "s#https://github.com/hivecommons/crux /tmp/crux#$d.crux /tmp/crux#" \
        -e "s#/tmp/crux#$2#g" -e "s#<v6-sha>#$1#"
  }
  local -x GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com \
    GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com
  recipe_step_one "$third" "$d.recipe" > "$WORK/named-recipe.sh"
  git remote add origin "$PWD"
  bash -euo pipefail "$WORK/named-recipe.sh" \
    || { echo "the recipe's port step failed"; return 1; }
  [ "$(git -C "$d.recipe" diff --name-only HEAD^ HEAD)" = agent/third.go ] \
    || { echo "the recipe changed more than the ported commit"; return 1; }
  grep -q '"2nd"' "$d.recipe/agent/second.go" \
    || { echo "the recipe overwrote the reshaped hand port"; return 1; }
  git -C "$d.recipe" log -1 --format=%B | grep -qx "Hive-Commit: ${third}" \
    || { echo "the recipe's commit does not carry the Hive-Commit trailer"; return 1; }

  # A commit that only partly applies must not be committed, even pasted into
  # a shell without `set -e`. crux main lacks third.go, so git apply skips it
  # whole and leaves no *.rej behind.
  local partial
  git worktree add -q --detach "$d.v6-more" "$third"
  echo '// changed' >> "$d.v6-more/src/crux/agent/third.go"
  printf 'package agent\n' > "$d.v6-more/src/crux/agent/fourth.go"
  git -C "$d.v6-more" add -A
  git -C "$d.v6-more" commit -qm "v6 edits Third and adds fourth"
  partial="$(git -C "$d.v6-more" rev-parse HEAD)"
  recipe_step_one "$partial" "$d.recipe-partial" > "$WORK/named-recipe-partial.sh"
  bash "$WORK/named-recipe-partial.sh" > "$WORK/named-recipe-partial.log" 2>&1
  [ -f "$d.recipe-partial/agent/fourth.go" ] \
    || { echo "the recipe did not apply what it could"; cat "$WORK/named-recipe-partial.log"; return 1; }
  [ "$(git -C "$d.recipe-partial" rev-parse HEAD)" = "$(git --git-dir="$d.crux" rev-parse main)" ] \
    || { echo "the recipe committed a partly applied port"; return 1; }
  grep -qx "NOT COMMITTED: ${partial} needs a hand port" "$WORK/named-recipe-partial.log" \
    || { echo "the recipe does not say the commit needs a hand port"; return 1; }

  # Merge the partial port (rebase-merge: the port commit becomes main's tip)
  # and run again with the pin mapped from that tip. The mapping must not move
  # the window past the commit that still needs a hand port.
  git --git-dir="$d.crux" update-ref refs/heads/main "refs/heads/${branch}"
  rc=0
  CRUX_PINNED_SUBJECT="$(git --git-dir="$d.crux" log -1 --format=%s refs/heads/main)" \
    CRUX_REMOTE="$d.crux" GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" "$d-build.log" --apply \
    > "$WORK/named-again-report.md" 2> "$WORK/named-again.err" || rc=$?
  [ "$rc" -eq 4 ] || { echo "rerun: want rc 4, got $rc"; cat "$WORK/named-again.err"; return 1; }
  grep -qF "\`${second}\` v6 adds Second" "$WORK/named-again-report.md" \
    || { echo "the merged partial port hid the commit that does not apply"; cat "$WORK/named-again.err"; return 1; }
}

# push_by_hand DIR BRANCH: a person adds a commit to BRANCH on crux (created
# from main when it does not exist yet).
push_by_hand() {
  local d="$1" branch="$2"
  git clone -q "$d.crux" "$d.by-hand"
  git -C "$d.by-hand" checkout -q "$branch" 2>/dev/null \
    || git -C "$d.by-hand" checkout -q -b "$branch"
  printf 'package agent\n\nfunc ByHand() {}\n' > "$d.by-hand/agent/by_hand.go"
  git -C "$d.by-hand" add -A
  git -C "$d.by-hand" -c user.name=person -c user.email=person@example.com \
    commit -qm "hand port on the bot branch"
  git -C "$d.by-hand" push -q origin "HEAD:refs/heads/$branch"
}

# While one commit keeps failing, every sync run is partial again, usually at
# a newer v6 tip. All of them must update one branch and one PR, and a run
# must not overwrite a hand port someone pushed to that branch.
case_stale_pin_partial_rerun() {
  local d="$WORK/rerun"
  stale_pin_fixture "$d" add_v6_window || return 1
  cd "$d"
  local second tip next url=https://github.com/hivecommons/crux/pull/1
  second="$(git rev-parse 'v6^')"
  hand_port_on_main "$d" ''
  partial_run() {
    local rc=0
    : > "$WORK/rerun-gh.log"
    CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" STUB_GH_LOG="$WORK/rerun-gh.log" \
      GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
      bash "$DIAG" "$d-build.log" --apply \
      > "$WORK/rerun-report.md" 2> "$WORK/rerun.err" || rc=$?
    [ "$rc" -eq 4 ] || { echo "$1: want rc 4, got $rc"; cat "$WORK/rerun.err"; return 1; }
    grep -qF "do not apply on hivecommons/crux main: ${second:0:12};" "$WORK/rerun.err" \
      || { echo "$1: the failing commit is not named"; cat "$WORK/rerun.err"; return 1; }
    grep -qF "$url" "$WORK/rerun-report.md" \
      || { echo "$1: the report does not link the open partial PR"; return 1; }
    [ "$(git --git-dir="$d.crux" for-each-ref --format='%(refname:short)' 'refs/heads/v6-port-*')" = v6-port-missing ] \
      || { echo "$1: want v6-port-missing as the only port branch"; return 1; }
    [ "$(wc -l < "$d.tools/bin/open-prs")" -eq 1 ] \
      || { echo "$1: want exactly one partial port PR"; return 1; }
  }

  partial_run first || return 1
  tip="$(git --git-dir="$d.crux" rev-parse v6-port-missing)"

  # A second later at the same v6 commit: the same port is the same commit.
  sleep 1
  partial_run same-tip || return 1
  [ "$(git --git-dir="$d.crux" rev-parse v6-port-missing)" = "$tip" ] \
    || { echo "an unchanged partial port rewrote the branch"; return 1; }

  # v6 moves on: the open PR gets the new commit and a new description.
  git worktree add -q "$d.v6-next" v6
  printf 'package agent\n\nfunc Fourth() {}\n' > "$d.v6-next/src/crux/agent/fourth.go"
  git -C "$d.v6-next" add -A
  git -C "$d.v6-next" commit -qm "v6 adds Fourth"
  next="$(git rev-parse v6)"
  echo "$next" > .git/MERGE_HEAD
  partial_run new-tip || return 1
  git --git-dir="$d.crux" cat-file -e v6-port-missing:agent/fourth.go \
    || { echo "the open partial port was not updated"; return 1; }
  grep -qx edit "$WORK/rerun-gh.log" && grep -qF "$next" "$WORK/rerun-gh.log" \
    || { echo "the open partial PR's description was not updated"; return 1; }

  push_by_hand "$d" v6-port-missing
  tip="$(git --git-dir="$d.crux" rev-parse v6-port-missing)"
  partial_run hand-port || return 1
  [ "$(git --git-dir="$d.crux" rev-parse v6-port-missing)" = "$tip" ] \
    || { echo "the run overwrote a hand port on the partial branch"; return 1; }
  grep -qF 'commits the sync did not write' "$WORK/rerun.err" \
    && grep -qF 'commits the sync did not write' "$WORK/rerun-report.md" \
    || { echo "the run does not say why it left the branch alone"; return 1; }
}

# The same protection for a complete port, both for commits already on the
# branch and for one pushed between the clone and the push.
case_stale_pin_port_branch_not_overwritten() {
  local d branch tip rc when
  for when in before during; do
    d="$WORK/foreign-$when"
    stale_pin_fixture "$d" || return 1
    cd "$d"
    branch=v6-port-missing
    if [ "$when" = before ]; then
      push_by_hand "$d" "$branch"
      ln -s "$(command -v git)" "$d.tools/bin/git-push"
    else
      export -f push_by_hand
      printf '#!/usr/bin/env bash\npush_by_hand "%s" "%s"\nexec git "$@"\n' "$d" "$branch" \
        > "$d.tools/bin/git-push"
      chmod +x "$d.tools/bin/git-push"
    fi
    rc=0
    CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" GIT_BIN="$d.tools/bin/git-push" \
      GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
      bash "$DIAG" "$d-build.log" --apply \
      > "$WORK/foreign-report.md" 2> "$WORK/foreign.err" || rc=$?
    [ "$rc" -eq 4 ] || { echo "$when: want rc 4, got $rc"; cat "$WORK/foreign.err"; return 1; }
    grep -qF 'apply failed at port:' "$WORK/foreign.err" \
      || { echo "$when: the port step is not named"; cat "$WORK/foreign.err"; return 1; }
    tip="$(git -C "$d.by-hand" rev-parse HEAD)"
    [ "$(git --git-dir="$d.crux" rev-parse "$branch")" = "$tip" ] \
      || { echo "$when: the run overwrote someone else's commit"; return 1; }
  done
}

# The open port PR is reused on the next sync run (#28873), at a newer v6 head
# too: no second branch or PR, nothing pushed or edited, and the v7 pin names
# the PR's tip. Once a person pushed to the branch, it is neither touched nor
# pinned, and the summary says so. A commit pushed under the sync's own email
# is never pinned either: with a different change the run rebuilds its own
# branch over it and exits 3.
case_stale_pin_open_port_reused() {
  local d run rc tip want pin email
  for email in person@example.com hive-release@hive.kubestellar.io; do
    d="$WORK/reused-${email%%@*}"
    stale_pin_fixture "$d" || return 1
    cd "$d"
    for run in first second foreign; do
      want=3
      case "$run" in
        second) git commit-tree "v6^{tree}" -p v6 -m "v6 moves on" > .git/MERGE_HEAD ;;
        foreign)
          git clone -q -b v6-port-missing "$d.crux" "$d.by-hand"
          printf 'package agent\n\nfunc ByHand() {}\n' > "$d.by-hand/agent/by_hand.go"
          git -C "$d.by-hand" add -A
          git -C "$d.by-hand" -c user.name=person -c user.email="$email" commit -qm "pushed by hand"
          git -C "$d.by-hand" push -q origin HEAD
          [ "$email" != person@example.com ] || want=4 ;;
      esac
      tip="$(git --git-dir="$d.crux" rev-parse -q --verify v6-port-missing || true)"
      pin="$(git hash-object src/go.mod)"
      : > "$d.gh.log"
      rc=0
      CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" STUB_GH_LOG="$d.gh.log" \
        GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
        bash "$DIAG" "$d-build.log" --apply \
        > "$d.report.md" 2> "$d.err" || rc=$?
      [ "$rc" -eq "$want" ] || { echo "$email $run: want rc $want, got $rc"; cat "$d.err"; return 1; }
      [ "$(wc -l < "$d.tools/bin/open-prs")" -eq 1 ] || { echo "$email $run: want one port PR"; return 1; }
      [ "$(git --git-dir="$d.crux" for-each-ref 'refs/heads/v6-port-*' | wc -l)" -eq 1 ] \
        || { echo "$email $run: want one port branch"; return 1; }
      if [ "$run" = second ]; then
        [ "$(git --git-dir="$d.crux" rev-parse v6-port-missing)" = "$tip" ] \
          && ! grep -qxE 'edit|create' "$d.gh.log" \
          || { echo "$email $run: the open port PR was touched"; return 1; }
        grep -q "v0.5.0-0.20261215000000-${tip:0:12}" src/go.mod \
          || { echo "$email $run: the v7 pin is not the open port's tip"; return 1; }
        grep -qF 'already open, reused' "$d.report.md" || { echo "$email $run: the report does not say so"; return 1; }
      fi
    done
    if [ "$email" = person@example.com ]; then
      [ "$(git --git-dir="$d.crux" rev-parse v6-port-missing)" = "$tip" ] \
        || { echo "$email: the run overwrote a person's commit"; return 1; }
      [ "$(git hash-object src/go.mod)" = "$pin" ] || { echo "$email: v7 was pinned to a person's commit"; return 1; }
      grep -qF 'did not pin v7 to it' "$d.report.md" || { echo "$email: the summary does not say why"; return 1; }
    else
      ! grep -q "${tip:0:12}" src/go.mod || { echo "$email: v7 was pinned to a forged commit"; return 1; }
    fi
  done
}

# crux main moved while the port PR was open. The sync rebuilds its own branch
# on the new tip and pins that; when the push is refused, v7 keeps its pin and
# the summary says why.
case_stale_pin_lagging_port_rebuilt() {
  local d="$WORK/lagging" run rc want main tip pin push=git
  stale_pin_fixture "$d" || return 1
  cd "$d"
  git clone -q "$d.crux" "$d.other"
  for run in open rebuilt refused; do
    want=3
    if [ "$run" != open ]; then
      echo "$run" > "$d.other/$run.txt"
      git -C "$d.other" add -A
      git -C "$d.other" -c user.name=test -c user.email=test@example.com commit -qm "crux gains $run"
      git -C "$d.other" push -q origin HEAD:main
    fi
    if [ "$run" = refused ]; then
      want=4
      push="$d.tools/bin/git-push"
      printf '#!/usr/bin/env bash\necho "stub: push refused" >&2\nexit 1\n' > "$push"
      chmod +x "$push"
    fi
    pin="$(git hash-object src/go.mod)"
    rc=0
    CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" GIT_BIN="$push" \
      GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
      bash "$DIAG" "$d-build.log" --apply > "$d.report.md" 2> "$d.err" || rc=$?
    [ "$rc" -eq "$want" ] || { echo "$run: want rc $want, got $rc"; cat "$d.err"; return 1; }
    [ "$(wc -l < "$d.tools/bin/open-prs")" -eq 1 ] || { echo "$run: want one port PR"; return 1; }
    [ "$run" = refused ] && break
    main="$(git --git-dir="$d.crux" rev-parse main)"
    tip="$(git --git-dir="$d.crux" rev-parse v6-port-missing)"
    [ "$(git --git-dir="$d.crux" merge-base main v6-port-missing)" = "$main" ] \
      || { echo "$run: the port branch is not based on crux main's tip"; return 1; }
    grep -q "v0.5.0-0.20261215000000-${tip:0:12}" src/go.mod \
      || { echo "$run: the v7 pin is not the port's tip"; return 1; }
  done
  [ "$(git hash-object src/go.mod)" = "$pin" ] || { echo "v7 was pinned although the rebuild was refused"; return 1; }
  grep -q 'Stopped at port: cannot push' "$d.report.md" && grep -qF 'v7 keeps the Crux commit' "$d.report.md" \
    || { echo "the summary does not say why"; cat "$d.report.md"; return 1; }
}

# run_already_on_main NAME DIR: --apply must find the whole window on crux
# main: exit 3, nothing pushed.
run_already_on_main() {
  local name="$1" d="$2" rc=0
  CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" "$d-build.log" --apply \
    > "$WORK/${name}-report.md" 2> "$WORK/${name}.err" || rc=$?
  [ "$rc" -eq 3 ] || { echo "want rc 3 (applied), got $rc"; cat "$WORK/${name}.err"; return 1; }
  [ -z "$(git --git-dir="$d.crux" for-each-ref 'refs/heads/v6-port-*')" ] \
    || { echo "a port branch was pushed although the window is already on main"; return 1; }
}

# Two v6 commits on the same line, hand-ported as their final state with no
# trailer (the crux-publish.sh shape). The older one neither applies nor
# reverse-applies on its own; undoing newest-first shows both are present.
add_dependent_window() {
  mkdir -p src/crux/agent
  printf 'package agent\n\nfunc Second() string { return "second" }\n' > src/crux/agent/second.go
  git add -A && git commit -qm "v6 adds Second"
  printf 'package agent\n\nfunc Second() string { return "final" }\n' > src/crux/agent/second.go
  git add -A && git commit -qm "v6 changes Second"
}

case_stale_pin_dependent_commits_present() {
  local d="$WORK/dependent"
  stale_pin_fixture "$d" add_dependent_window || return 1
  cd "$d"
  git clone -q "$d.crux" "$d.crux-work"
  printf 'package agent\n\nfunc New() string { return "new" }\n' > "$d.crux-work/agent/new.go"
  printf 'package agent\n\nfunc Second() string { return "final" }\n' > "$d.crux-work/agent/second.go"
  git -C "$d.crux-work" add -A
  git -C "$d.crux-work" -c user.name=test -c user.email=test@example.com \
    commit -qm "hand port of the final state"
  git -C "$d.crux-work" push -q origin HEAD:main
  run_already_on_main dependent "$d"
}

# crux main has a v6 change plus its own edit inside the patch context: the
# plain and reverse checks fail, and --3way succeeds without changing anything.
add_name_change() {
  mkdir -p src/crux/agent
  printf 'package agent\n\nfunc Name() string { return "renamed" }\n' > src/crux/agent/m.go
  git add -A && git commit -qm "v6 renames the agent"
}

case_stale_pin_empty_three_way() {
  local d="$WORK/empty-3way"
  stale_pin_fixture "$d" add_name_change || return 1
  cd "$d"
  git clone -q "$d.crux" "$d.crux-work"
  printf 'package agent\n\nfunc New() string { return "new" }\n' > "$d.crux-work/agent/new.go"
  printf 'package agent\n// crux-only note\n\nfunc Name() string { return "renamed" }\n' \
    > "$d.crux-work/agent/m.go"
  git -C "$d.crux-work" add -A
  git -C "$d.crux-work" -c user.name=test -c user.email=test@example.com \
    commit -qm "hand port with a crux-only note"
  git -C "$d.crux-work" push -q origin HEAD:main
  run_already_on_main empty-3way "$d"
}

# A file added and later deleted in the window, neither on crux main: undoing
# the deletion on main "succeeds" there too, which must not count as present.
add_then_delete_window() {
  mkdir -p src/crux/agent
  printf 'package agent\n\nfunc Old() string { return "old" }\n' > src/crux/agent/old.go
  printf 'package agent\n\nfunc Name() string { return "renamed" }\n' > src/crux/agent/m.go
  git add -A && git commit -qm "v6 adds Old and renames the agent"
  git rm -q src/crux/agent/old.go && git commit -qm "v6 deletes Old"
}

case_stale_pin_later_deletion_ported() {
  local d="$WORK/deletion" rc=0 branch
  stale_pin_fixture "$d" add_then_delete_window || return 1
  cd "$d"
  branch=v6-port-missing
  CRUX_PINNED_SUBJECT=base CRUX_REMOTE="$d.crux" \
    GO_BIN="$d.tools/bin/go" GH_BIN="$d.tools/bin/gh" \
    bash "$DIAG" "$d-build.log" --apply \
    > "$WORK/deletion-report.md" 2> "$WORK/deletion.err" || rc=$?
  [ "$rc" -eq 3 ] || { echo "want rc 3 (applied), got $rc"; cat "$WORK/deletion.err"; return 1; }
  git --git-dir="$d.crux" show "refs/heads/${branch}:agent/m.go" | grep -q '"renamed"' \
    || { echo "the commit that adds the file was not ported"; return 1; }
  ! git --git-dir="$d.crux" cat-file -e "refs/heads/${branch}:agent/old.go" 2>/dev/null \
    || { echo "the port branch keeps a file v6 deleted"; return 1; }
}

# The module proxy caches what `crux@main` resolves to, so right after a port
# merges the branch name still means the commit before it (#27380). The pin
# must name the remote's tip commit, a remote without main must fail instead
# of leaving the old pin, and the workflow must use the script.
case_pin_crux_by_commit() {
  local d="$WORK/pin"
  mkdir -p "$d/src"
  make_crux_remote "$d.crux"
  make_stubs "$d"
  git clone -q "$d.crux" "$d.crux-work"
  git -C "$d.crux-work" -c user.name=test -c user.email=test@example.com \
    commit -q --allow-empty -m "a port that just merged"
  git -C "$d.crux-work" push -q origin HEAD:main
  local tip rc=0
  tip="$(git --git-dir="$d.crux" rev-parse refs/heads/main)"
  cd "$d/src"
  printf 'module example.com/hive\n\nrequire github.com/hivecommons/crux v0.4.0\n' > go.mod
  CRUX_REMOTE="$d.crux" GO_BIN="$d/bin/go" bash "$PIN_CRUX" || return 1
  grep -qx "require github.com/hivecommons/crux v0.5.0-0.20261215000000-${tip:0:12}" go.mod \
    || { echo "the pin is not crux main's tip ${tip}"; cat go.mod; return 1; }

  git init -q --bare "$d.empty"
  CRUX_REMOTE="$d.empty" GO_BIN="$d/bin/go" bash "$PIN_CRUX" 2> "$d.err" || rc=$?
  [ "$rc" -ne 0 ] || { echo "a remote without main was accepted"; return 1; }
  grep -q 'cannot read refs/heads/main' "$d.err" \
    || { echo "the unreadable tip is not named on stderr"; cat "$d.err"; return 1; }

  grep -q 'bash ../.github/scripts/v7-sync-pin-crux.sh' "$SYNC_WORKFLOW" \
    || { echo "v7-sync.yml does not pin crux by commit"; return 1; }
  if grep -qE 'go get "?github.com/hivecommons/crux@main' "$SYNC_WORKFLOW"; then
    echo "v7-sync.yml still pins crux by branch name"; return 1
  fi
}

expect resolves ok case_resolves
expect no-merge-refused ok case_no_merge_refused
expect unrelated-delete-refused ok case_unrelated_delete_refused
expect v7-only-add-refused ok case_v7_only_add_refused
expect changelog-fragments-kept ok case_changelog_fragments_kept
expect v7-owned-conflict-kept ok case_v7_owned_conflict_kept
expect unknown-go-adaptation-refused ok case_unknown_go_adaptation_refused
expect superseded-stopgap-takes-v6 ok case_superseded_stopgap_takes_v6
expect sync-scripts-take-v6 ok case_sync_scripts_take_v6
expect stale-pin-diagnosed ok case_stale_pin_diagnosed
expect stale-pin-other-failure-refused ok case_stale_pin_other_failure_refused
expect stale-pin-new-package ok case_stale_pin_new_package
expect missing-ported-without-build-failure ok case_missing_ported_without_build_failure
expect missing-ports-admission-policies ok case_missing_ports_admission_policies
expect missing-names-failed-commits ok case_missing_names_failed_commits
expect stale-pin-unmapped-fallback ok case_stale_pin_unmapped_fallback
expect stale-pin-applied ok case_stale_pin_applied
expect stale-pin-push-auth ok case_stale_pin_push_auth
expect stale-pin-apply-failure ok case_stale_pin_apply_failure
expect stale-pin-already-ported ok case_stale_pin_already_ported
expect stale-pin-partly-ported ok case_stale_pin_partly_ported
expect stale-pin-names-failed-commits ok case_stale_pin_names_failed_commits
expect stale-pin-partial-rerun ok case_stale_pin_partial_rerun
expect stale-pin-lagging-port-rebuilt ok case_stale_pin_lagging_port_rebuilt
expect stale-pin-open-port-reused ok case_stale_pin_open_port_reused
expect stale-pin-port-branch-not-overwritten ok case_stale_pin_port_branch_not_overwritten
expect stale-pin-dependent-commits-present ok case_stale_pin_dependent_commits_present
expect stale-pin-empty-three-way ok case_stale_pin_empty_three_way
expect stale-pin-later-deletion-ported ok case_stale_pin_later_deletion_ported
expect pin-crux-by-commit ok case_pin_crux_by_commit

[ "$fail" -eq 0 ] || exit 1
echo "v7-sync-resolve: all cases passed"
