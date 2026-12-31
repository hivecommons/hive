#!/usr/bin/env bash
# test-v6-topup-autoresolve.sh — exercises .github/scripts/v6-topup-autoresolve.sh
# against throwaway repositories that reproduce each known v5 -> v6 conflict
# pattern, plus the cases that must still fail for a human.
set -euo pipefail

RESOLVER="$(cd "$(dirname "$0")" && pwd)/v6-topup-autoresolve.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail=0

PIN=.github/scripts/trusted-scripts.pin
# Same line format as .github/scripts/trusted-scripts-pin.sh.
write_pin() { git add -A; git ls-tree -r -z --format='%(objectmode) %(objectname) %(path)' "$(git write-tree)" -- src/scripts | tr '\0' '\n' | LC_ALL=C sort -t' ' -k3 > "$PIN"; }

# new_repo DIR: a base commit on v5 with the files every pattern touches,
# then a v6 branch. Leaves the repo on v5.
new_repo() {
  local d="$1"
  git init -q -b v5 "$d"
  cd "$d"
  git config user.name test
  git config user.email test@example.com
  mkdir -p .github/scripts src/scripts src/pkg/config src/pkg/dashboard/static-src src/pkg/dashboard/static discord
  printf '# Changelog\n\n## Unreleased\n\n## 1.0.0\n\n- base\n' > CHANGELOG.md
  printf "'use strict';\nconst OTHER = 1;\n" > .github/scripts/integration-governance.cjs
  echo base > src/scripts/a.sh
  echo base > src/scripts/z.sh
  echo 'package config // base' > src/pkg/config/config.go
  printf 'a.html\n# comment\n\nb.html\n' > src/pkg/dashboard/static-src/manifest.txt
  echo A > src/pkg/dashboard/static-src/a.html
  echo B > src/pkg/dashboard/static-src/b.html
  printf 'A\nB\n' > src/pkg/dashboard/static/index.html
  echo bot > discord/bot.go
  echo other > other.txt
  git add -A && write_pin && git add -A && git commit -qm base
  git checkout -qb v6
  git rm -q -r discord && git commit -qm "v6 drops discord"
  git checkout -q v5
}

finish_pin() {
  # Re-pin each branch honestly so it is self-consistent.
  write_pin
  git add -A && git commit -qm "$1 re-pin"
}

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

case_all_known() {
  new_repo "$WORK/known" && cd "$WORK/known"
  # v5 side
  echo v5bot > discord/bot.go
  printf '# Changelog\n\n## Unreleased\n\n## 1.1.0 (v5)\n\n- v5 entry\n\n## 1.0.0\n\n- base\n' > CHANGELOG.md
  echo v5 > src/scripts/b.sh
  git add -A && git commit -qm v5 && finish_pin v5
  # v6 side
  git checkout -q v6
  printf '# Changelog\n\n## Unreleased\n\n## 6.1.0 (v6)\n\n- v6 entry\n\n## 1.0.0\n\n- base\n' > CHANGELOG.md
  echo v6 > src/scripts/c.sh
  echo 'package config // v6 slim' > src/pkg/config/config.go
  git add -A && git commit -qm v6 && finish_pin v6
  git merge --no-ff -q v5 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  git status --porcelain | grep -q "^UU $PIN\$" || { echo "pin file did not conflict"; return 1; }
  bash "$RESOLVER"
  git commit -q --no-edit
  [ ! -e discord/bot.go ] || { echo "discord not deleted"; return 1; }
  grep -q 'v6 slim' src/pkg/config/config.go || { echo "config.go lost v6's one-sided edit"; return 1; }
  grep -q '6.1.0 (v6)' CHANGELOG.md && grep -q '1.1.0 (v5)' CHANGELOG.md || { echo "changelog lost a side"; return 1; }
  ! grep -qE '^(<<<<<<<|=======|>>>>>>>)' CHANGELOG.md "$PIN" || { echo "markers left"; return 1; }
  git ls-tree -r -z --format='%(objectmode) %(objectname) %(path)' HEAD -- src/scripts | tr '\0' '\n' | LC_ALL=C sort -t' ' -k3 | cmp -s - "$PIN" || { echo "pin not merged tree"; return 1; }
  [ "$(wc -l < "$PIN")" -eq 4 ] || { echo "pin lost or gained lines"; return 1; }
}

# index.html is generated, and since #23619 not by plain concatenation, so a
# conflict there must go to a human even when every other conflict is known.
case_index_conflict_refused() {
  new_repo "$WORK/index" && cd "$WORK/index"
  echo A5 > src/pkg/dashboard/static-src/a.html
  printf 'A5\nB\n' > src/pkg/dashboard/static/index.html
  printf '# Changelog\n\n## Unreleased\n\n## 1.1.0 (v5)\n\n- v5 entry\n\n## 1.0.0\n\n- base\n' > CHANGELOG.md
  git commit -qam v5
  git checkout -q v6
  echo B6 > src/pkg/dashboard/static-src/b.html
  printf 'A\nB6\n' > src/pkg/dashboard/static/index.html
  printf '# Changelog\n\n## Unreleased\n\n## 6.1.0 (v6)\n\n- v6 entry\n\n## 1.0.0\n\n- base\n' > CHANGELOG.md
  git commit -qam v6
  git merge --no-ff -q v5 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  local out rc=0
  out="$(bash "$RESOLVER" 2>&1)" || rc=$?
  printf '%s\n' "$out"
  [ "$rc" -ne 0 ] || return 0
  git status --porcelain | grep -q '^UU src/pkg/dashboard/static/index.html$' || { echo "index.html was resolved"; return 0; }
  printf '%s\n' "$out" | grep -q 'make dashboard-gen' || { echo "no regenerate hint"; return 0; }
  return 1
}

case_unknown_conflict() {
  new_repo "$WORK/unknown" && cd "$WORK/unknown"
  echo v5 > other.txt && git commit -qam v5
  git checkout -q v6 && echo v6 > other.txt && git commit -qam v6
  git merge --no-ff -q v5 -m merge >/dev/null 2>&1 || true
  bash "$RESOLVER"
}

case_pin_file_real_edit() {
  new_repo "$WORK/pinedit" && cd "$WORK/pinedit"
  sed -i.bak 's/const OTHER = 1;/const OTHER = 5;/' .github/scripts/integration-governance.cjs && rm -f .github/scripts/integration-governance.cjs.bak
  git commit -qam v5
  git checkout -q v6
  sed -i.bak 's/const OTHER = 1;/const OTHER = 6;/' .github/scripts/integration-governance.cjs && rm -f .github/scripts/integration-governance.cjs.bak
  git commit -qam v6
  git merge --no-ff -q v5 -m merge >/dev/null 2>&1 || true
  bash "$RESOLVER"
}

# v5 adds a real field to the monolith config.go while v6 has split it. The
# resolver must refuse (keeping v6's side would drop the field silently) and
# must leave config.go unmerged for the human, even when every other conflict
# is a known pattern.
case_config_real_field() {
  new_repo "$WORK/config" && cd "$WORK/config"
  printf 'package config // base\n\ntype Config struct {\n\tMeetings MeetingsConfig `yaml:"meetings"`\n}\n' > src/pkg/config/config.go
  printf '# Changelog\n\n## Unreleased\n\n## 1.1.0 (v5)\n\n- v5 entry\n\n## 1.0.0\n\n- base\n' > CHANGELOG.md
  git commit -qam "v5 adds a config field"
  git checkout -q v6
  echo 'package config // v6 slim (structs moved to types.go)' > src/pkg/config/config.go
  printf '# Changelog\n\n## Unreleased\n\n## 6.1.0 (v6)\n\n- v6 entry\n\n## 1.0.0\n\n- base\n' > CHANGELOG.md
  git commit -qam "v6 splits config.go"
  git merge --no-ff -q v5 -m merge >/dev/null 2>&1 && { echo "expected conflicts"; return 1; }
  # Exit 0 here means the resolver accepted the conflict, which is the bug;
  # `expect ... fail` turns that into a test failure.
  local out rc=0
  out="$(bash "$RESOLVER" 2>&1)" || rc=$?
  printf '%s\n' "$out"
  [ "$rc" -ne 0 ] || return 0
  git status --porcelain | grep -q '^UU src/pkg/config/config.go$' || { echo "config.go was resolved"; return 0; }
  printf '%s\n' "$out" | grep -q 'port v5.s change by hand' || { echo "no hand-port hint"; return 0; }
  return 1
}

# Edits to scripts far apart in the pin merge with no conflict at all, so the
# resolver is never needed (the point of pinning one file per line).
case_far_apart_edits_merge_clean() {
  new_repo "$WORK/far" && cd "$WORK/far"
  for i in 1 2 3 4 5 6 7 8 9; do echo base > "src/scripts/f$i.sh"; done
  write_pin && git add -A && git commit -qm "more scripts"
  git checkout -qb v6b
  echo v6 > src/scripts/f9.sh && write_pin && git add -A && git commit -qm v6
  git checkout -q v5
  echo v5 > src/scripts/f1.sh && write_pin && git add -A && git commit -qm v5
  git checkout -q v6b
  git merge --no-ff -q v5 -m merge >/dev/null 2>&1 || { echo "far-apart pins conflicted"; return 1; }
  git ls-tree -r -z --format='%(objectmode) %(objectname) %(path)' HEAD -- src/scripts | tr '\0' '\n' | LC_ALL=C sort -t' ' -k3 | cmp -s - "$PIN" || { echo "merged pin is stale"; return 1; }
}

expect far-apart-script-edits-merge-clean ok case_far_apart_edits_merge_clean
expect all-known-patterns-resolve ok case_all_known
expect index-html-conflict-refused fail case_index_conflict_refused
expect config-go-real-field-refused fail case_config_real_field
expect unknown-conflict-refused fail case_unknown_conflict
expect pin-file-real-edit-refused fail case_pin_file_real_edit

exit "$fail"
