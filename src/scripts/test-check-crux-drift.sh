#!/usr/bin/env bash
# Regression coverage for the crux drift report (#28905).
#
# Pins check-crux-drift.sh against a fixture hive tree and a fixture
# hivecommons/crux repository, with no network: --crux accepts the fixture
# git repository, so every verdict of the report is exercised hermetically.
#
#   report   a faithful port of every file yields drift-total: 0 — the
#            module-path rewrite (applied FORWARD to the v6 side, so a v6
#            file already carrying the public path in a quoted string —
#            what the publish's grep-gated sed leaves unchanged — compares
#            identical instead of being inverted into false divergence),
#            the README.md -> docs/MODULE.md mapping (sync header,
#            ../docs/ link re-anchoring), the KEEP scaffolding exclusions
#            and the un-portable nested README.md (the publish's rsync
#            excludes the basename at any depth) are all invisible to the
#            count.
#   drift    a crux-side behaviour refinement in a shared file, a shared
#            test file edit, crux-only files (the reverse direction) and a
#            v6-only file are each counted and named, never fatal (exit 0);
#            hostile file names (a '::'-prefixed workflow-command shape and
#            a bare-backtick fence closer) are listed inertly, bulleted.
#   bound    --max-list caps the report file's lists while stdout keeps
#            every entry.
#   broken   operational failures fail loudly — a hive tree without
#            src/scripts/crux-publish.sh, a KEEP list spanning lines, a
#            non-git tree on either side, a failed clone, a crux module
#            path carrying sed syntax (code injection, not drift) — as do
#            usage errors (--max-list not a number, an unknown flag); drift
#            never does.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
CHECKER="${SCRIPT_DIR}/check-crux-drift.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

OLD_MODULE="github.com/hivecommons/hive/crux"
NEW_MODULE="github.com/hivecommons/crux"

fixture_repo() {
  git init --quiet --initial-branch=main "$1"
  git -C "$1" config user.email fixture@example.com
  git -C "$1" config user.name "Fixture"
}

# ── Fixture hive tree ───────────────────────────────────────────────────────
# The checker reads the KEEP list from src/scripts/crux-publish.sh, so the
# fixture carries a minimal stand-in with the same KEEP=(...) line shape.
HIVE="${TMP}/hive"
fixture_repo "${HIVE}"
mkdir -p "${HIVE}/src/scripts" "${HIVE}/src/crux/agent" "${HIVE}/src/crux/sandbox" "${HIVE}/src/crux/conformance"
cat > "${HIVE}/src/scripts/crux-publish.sh" <<'EOF'
#!/usr/bin/env bash
# fixture stand-in: only the KEEP list is read by the checker.
KEEP=(.git .github .goreleaser.yaml Dockerfile Dockerfile.goreleaser LICENSE README.md .gitignore .golangci.yml .dockerignore runbooks)
EOF
cat > "${HIVE}/src/crux/go.mod" <<EOF
module ${OLD_MODULE}

go 1.27
EOF
cat > "${HIVE}/src/crux/README.md" <<EOF
# Crux module

See [the architecture](../docs/architecture.md) for the layout.
Module path: ${OLD_MODULE}
EOF
cat > "${HIVE}/src/crux/Makefile" <<EOF
install:
	go install ${OLD_MODULE}/cmd/crux
EOF
cat > "${HIVE}/src/crux/runtime.go" <<EOF
package crux

import "${OLD_MODULE}/agent"

func Start() { agent.New() }
EOF
cat > "${HIVE}/src/crux/runtime_test.go" <<'EOF'
package crux

func TestStart(t *testing.T) { Start() }
EOF
cat > "${HIVE}/src/crux/agent/agent2.go" <<'EOF'
package agent

func A() {}
EOF
cat > "${HIVE}/src/crux/agent/antigravity_perm_guard_test.go" <<'EOF'
package agent

func TestAntigravityPermGuard(t *testing.T) {}
EOF
# A v6 file that already carries the PUBLIC module path in a quoted string
# alongside an old-path import — the real shape of
# src/crux/sandbox/substratebroker/metrics.go: the publish's grep-gated sed
# rewrites the import but leaves the instrumentation name alone, so the
# crux copy keeps the public path verbatim.
cat > "${HIVE}/src/crux/sandbox/metrics.go" <<EOF
package sandbox

import "${OLD_MODULE}/agent"

const instrumentationName = "${NEW_MODULE}/sandbox"
EOF
# A nested README.md: the publish's rsync --exclude 'README.md' matches the
# basename at ANY depth, so no port can ever carry it to crux.
cat > "${HIVE}/src/crux/conformance/README.md" <<'EOF'
# Conformance suite

Un-portable by construction: crux-publish.sh's rsync excludes README.md at
any depth, so this file can only live in v6.
EOF
git -C "${HIVE}" add -A
git -C "${HIVE}" commit --quiet -m "fixture hive tree"

# publish_fixture DIR — the mechanical port of the fixture hive tree into a
# crux-shaped tree, applying exactly the rewrites crux-publish.sh defines:
# the path mapping (README.md -> docs/MODULE.md behind a sync header, with
# ../docs/ links re-anchored to a sha-pinned hive URL), the go.mod module
# line, the quote-anchored *.go imports, and the full-path rewrite for
# Makefile and docs/MODULE.md. The nested conformance/README.md is NOT
# ported (rsync excludes the basename at any depth), and the sed on
# sandbox/metrics.go leaves its public-path string alone — the grep gate
# means only old-path occurrences are rewritten.
publish_fixture() {
  local dest="$1"
  fixture_repo "${dest}"
  mkdir -p "${dest}/docs" "${dest}/agent" "${dest}/sandbox"
  sed -e "s#^module ${OLD_MODULE}\$#module ${NEW_MODULE}#" \
    "${HIVE}/src/crux/go.mod" > "${dest}/go.mod"
  sed -e "s#\"${OLD_MODULE}/#\"${NEW_MODULE}/#g" -e "s#\"${OLD_MODULE}\"#\"${NEW_MODULE}\"#g" \
    "${HIVE}/src/crux/runtime.go" > "${dest}/runtime.go"
  sed -e "s#\"${OLD_MODULE}/#\"${NEW_MODULE}/#g" -e "s#\"${OLD_MODULE}\"#\"${NEW_MODULE}\"#g" \
    "${HIVE}/src/crux/runtime_test.go" > "${dest}/runtime_test.go"
  sed -e "s#\"${OLD_MODULE}/#\"${NEW_MODULE}/#g" -e "s#\"${OLD_MODULE}\"#\"${NEW_MODULE}\"#g" \
    "${HIVE}/src/crux/agent/agent2.go" > "${dest}/agent/agent2.go"
  sed -e "s#\"${OLD_MODULE}/#\"${NEW_MODULE}/#g" -e "s#\"${OLD_MODULE}\"#\"${NEW_MODULE}\"#g" \
    "${HIVE}/src/crux/agent/antigravity_perm_guard_test.go" > "${dest}/agent/antigravity_perm_guard_test.go"
  sed -e "s#\"${OLD_MODULE}/#\"${NEW_MODULE}/#g" -e "s#\"${OLD_MODULE}\"#\"${NEW_MODULE}\"#g" \
    "${HIVE}/src/crux/sandbox/metrics.go" > "${dest}/sandbox/metrics.go"
  sed -e "s#${OLD_MODULE}#${NEW_MODULE}#g" "${HIVE}/src/crux/Makefile" > "${dest}/Makefile"
  {
    echo "<!-- Synced from hivecommons/hive src/crux/README.md at 0000000000000000000000000000000000000000; edit it there. -->"
    echo
    sed -e "s#${OLD_MODULE}#${NEW_MODULE}#g" \
        -e "s#](\.\./docs/#](https://github.com/hivecommons/hive/blob/0000000000000000000000000000000000000000/src/docs/#g" \
      "${HIVE}/src/crux/README.md"
  } > "${dest}/docs/MODULE.md"
}

# ── report: a faithful port of every file yields zero drift ────────────────

CRUX_FAITHFUL="${TMP}/crux-faithful"
publish_fixture "${CRUX_FAITHFUL}"
# Hand-maintained scaffolding (KEEP) plus the retired mirror's bookkeeping
# file: none of it may count as drift.
mkdir -p "${CRUX_FAITHFUL}/.github/workflows" "${CRUX_FAITHFUL}/runbooks"
echo "scaffolding" > "${CRUX_FAITHFUL}/README.md"
echo "workflow" > "${CRUX_FAITHFUL}/.github/workflows/ci.yml"
echo "runbook" > "${CRUX_FAITHFUL}/runbooks/ops.md"
echo "goreleaser" > "${CRUX_FAITHFUL}/.goreleaser.yaml"
echo "hive_sha 0000000000000000000000000000000000000000" > "${CRUX_FAITHFUL}/.hive-sync"
git -C "${CRUX_FAITHFUL}" add -A
git -C "${CRUX_FAITHFUL}" commit --quiet -m "faithful port"

output="$(bash "${CHECKER}" --hive "${HIVE}" --crux "${CRUX_FAITHFUL}")"
grep -qF "identical after the rewrite: 8" <<< "${output}"
grep -qF "drift-total: 0 " <<< "${output}"
# Counts only: with zero drift no list section is printed at all.
if grep -qF "### Only in" <<< "${output}"; then
  echo "a faithful port still produced list sections:" >&2
  grep -nF "### Only in" <<< "${output}" >&2
  exit 1
fi
# The public-path file compares identical (forward normalization, never an
# inversion that would rewrite its crux-side twin back into divergence),
# and the un-portable nested README.md is not listed as a missed port:
# with zero drift neither name may appear in the report at all.
if grep -qE 'sandbox/metrics\.go|conformance/README\.md' <<< "${output}"; then
  echo "a faithful port still named the public-path file or the un-portable nested README:" >&2
  grep -nE 'sandbox/metrics\.go|conformance/README\.md' <<< "${output}" >&2
  exit 1
fi

# ── drift: both directions are counted and named, never fatal ──────────────

CRUX_DRIFTED="${TMP}/crux-drifted"
publish_fixture "${CRUX_DRIFTED}"
# A crux-side behaviour refinement in a shared non-test file (the class
# v7-sync cannot see: no new symbol, compiles cleanly everywhere).
cat > "${CRUX_DRIFTED}/agent/agent2.go" <<EOF
package agent

func A() {}

// BackgroundLoopStatus is the crux#260 liveness fix v6 never got.
func BackgroundLoopStatus() string { return "wedged" }
EOF
# A shared test file refined crux-side.
printf '\nfunc TestExtra(t *testing.T) {}\n' >> "${CRUX_DRIFTED}/runtime_test.go"
# Reverse-direction files that exist only crux-side.
cat > "${CRUX_DRIFTED}/agent/loop_heartbeats.go" <<'EOF'
package agent

func Heartbeat() {}
EOF
cat > "${CRUX_DRIFTED}/agent/reap_scan.go" <<'EOF'
package agent

func ReapScan() {}
EOF
mkdir -p "${CRUX_DRIFTED}/notes"
echo "design note" > "${CRUX_DRIFTED}/notes/design.md"
# Hostile file names: the report lists crux-side names, and a name can try
# two forgeries downstream — a workflow command ('::error::' /
# '::stop-commands::', honoured by the runner when crux-drift-report.yml
# echoes the report back into the run log) and a code-fence closer (a bare
# run of backticks ends the list's ``` fence in the job summary and the
# tracking-issue comment). Both must come out bulleted and inert.
echo "command forgery" > "${CRUX_DRIFTED}/::error::forged"
echo "fence breaker" > "${CRUX_DRIFTED}/"'```'
# Drop the v6-only file from the crux side (it was ported above; removing it
# again leaves it v6-only).
rm "${CRUX_DRIFTED}/agent/antigravity_perm_guard_test.go"
git -C "${CRUX_DRIFTED}" add -A
git -C "${CRUX_DRIFTED}" commit --quiet -m "crux-side drift"

report_file="${TMP}/drift.md"
output="$(bash "${CHECKER}" --hive "${HIVE}" --crux "${CRUX_DRIFTED}" \
  --report-file "${report_file}" --max-list 1)"
# Exit 0 with drift present: the report is advisory on purpose.
grep -qF "diverged beyond the rewrite: 2 (1 non-test Go, 1 test Go, 0 other)" <<< "${output}"
grep -qF "only in hivecommons/crux (v6 \`src/crux\` lacks them): 5 (2 Go, 3 non-Go)" <<< "${output}"
grep -qF "only in v6 \`src/crux\` (hivecommons/crux lacks them): 1" <<< "${output}"
grep -qF "drift-total: 8 " <<< "${output}"
# Every drifted file is named on stdout (the run log's record).
grep -qF "agent/agent2.go" <<< "${output}"
grep -qF "runtime_test.go" <<< "${output}"
grep -qF "agent/loop_heartbeats.go" <<< "${output}"
grep -qF "agent/reap_scan.go" <<< "${output}"
grep -qF "notes/design.md" <<< "${output}"
grep -qF "agent/antigravity_perm_guard_test.go" <<< "${output}"
# The hostile names are listed inertly: bulleted, never bare.
grep -qF -- '- ::error::forged' <<< "${output}"
grep -qF -- '- ```' <<< "${output}"
if grep -qE '^::' <<< "${output}"; then
  echo "a crux file name reached the log as a bare workflow command:" >&2
  grep -nE '^::' <<< "${output}" >&2
  exit 1
fi
# The scaffolding never appears (entries are bulleted, so match the bullet).
if grep -qE '^- (README\.md|runbooks/|\.github/|\.goreleaser\.yaml|\.hive-sync)' <<< "${output}"; then
  echo "KEEP scaffolding counted as drift unexpectedly:" >&2
  grep -nE '^- (README\.md|runbooks/|\.github/|\.goreleaser\.yaml|\.hive-sync)' <<< "${output}" >&2
  exit 1
fi
# The bounded report file caps its lists and says so.
grep -qF "agent/loop_heartbeats.go" "${report_file}"
grep -qF "… and 1 more (full list in this run's log)" "${report_file}"

# ── broken: operational failures are loud, drift never is ──────────────────

HIVE_BROKEN="${TMP}/hive-broken"
cp -a "${HIVE}" "${HIVE_BROKEN}"
rm "${HIVE_BROKEN}/src/scripts/crux-publish.sh"
if output="$(bash "${CHECKER}" --hive "${HIVE_BROKEN}" --crux "${CRUX_DRIFTED}" 2>&1)"; then
  echo "a hive tree without crux-publish.sh passed unexpectedly" >&2
  exit 1
fi
grep -qF "crux-publish.sh::not found" <<< "${output}"

HIVE_NOKEEP="${TMP}/hive-nokeep"
cp -a "${HIVE}" "${HIVE_NOKEEP}"
sed -i '/^KEEP=(/d' "${HIVE_NOKEEP}/src/scripts/crux-publish.sh"
if output="$(bash "${CHECKER}" --hive "${HIVE_NOKEEP}" --crux "${CRUX_DRIFTED}" 2>&1)"; then
  echo "a crux-publish.sh without a KEEP list passed unexpectedly" >&2
  exit 1
fi
grep -qF "no KEEP=(...) list found" <<< "${output}"

# A KEEP list reformatted across lines would be silently truncated (only
# the first line parsed), over-reporting scaffolding as drift: loud, not
# quiet.
HIVE_MULTILINE="${TMP}/hive-multiline"
cp -a "${HIVE}" "${HIVE_MULTILINE}"
sed -i 's/^KEEP=(\(.*\))/KEEP=(\n  \1)/' "${HIVE_MULTILINE}/src/scripts/crux-publish.sh"
if output="$(bash "${CHECKER}" --hive "${HIVE_MULTILINE}" --crux "${CRUX_DRIFTED}" 2>&1)"; then
  echo "a multi-line KEEP list passed unexpectedly" >&2
  exit 1
fi
grep -qF "spans more than one line" <<< "${output}"

# A tree git cannot read is an operational failure, not an empty answer:
# without the check a non-git --hive silently reports v6-only: 0 and a
# non-git --crux silently reports every count as 0.
HIVE_NOGIT="${TMP}/hive-nogit"
cp -a "${HIVE}" "${HIVE_NOGIT}"
rm -rf "${HIVE_NOGIT}/.git"
if output="$(bash "${CHECKER}" --hive "${HIVE_NOGIT}" --crux "${CRUX_DRIFTED}" 2>&1)"; then
  echo "a non-git hive tree passed unexpectedly" >&2
  exit 1
fi
grep -qF "is not a git work tree" <<< "${output}"

CRUX_NOGIT="${TMP}/crux-nogit"
cp -a "${CRUX_DRIFTED}" "${CRUX_NOGIT}"
rm -rf "${CRUX_NOGIT}/.git"
if output="$(bash "${CHECKER}" --hive "${HIVE}" --crux "${CRUX_NOGIT}" 2>&1)"; then
  echo "a non-git crux tree passed unexpectedly" >&2
  exit 1
fi
grep -qF "not a git work tree" <<< "${output}"

# A crux go.mod module path is external content interpolated into the
# checker's sed rewrites: one carrying sed syntax must be an operational
# failure, not executed. 'm#…#e;' would otherwise close the s-delimiter
# early and let GNU sed's `e` flag run the substituted line as a shell
# command (verified: this exact fixture wrote a file via `id>/tmp/…`
# before the guard existed).
CRUX_INJECT="${TMP}/crux-inject"
publish_fixture "${CRUX_INJECT}"
printf 'module m#id>%s#e;\n\ngo 1.27\n' "${TMP}/pwned" > "${CRUX_INJECT}/go.mod"
git -C "${CRUX_INJECT}" add -A
git -C "${CRUX_INJECT}" commit --quiet -m "hostile module line"
if output="$(bash "${CHECKER}" --hive "${HIVE}" --crux "${CRUX_INJECT}" 2>&1)"; then
  echo "a sed-syntax module path passed unexpectedly" >&2
  exit 1
fi
grep -qF "no go module path uses" <<< "${output}"
[ ! -e "${TMP}/pwned" ] || { echo "the hostile module line executed code" >&2; exit 1; }

# A failed clone means no measurement happened: loud, per the contract.
if output="$(bash "${CHECKER}" --hive "${HIVE}" --crux-url "${TMP}/no-such-repo" 2>&1)"; then
  echo "a failed clone passed unexpectedly" >&2
  exit 1
fi
grep -qF "could not clone" <<< "${output}"

if bash "${CHECKER}" --no-such-flag >/dev/null 2>&1; then
  echo "a usage error passed unexpectedly" >&2
  exit 1
fi

if output="$(bash "${CHECKER}" --hive "${HIVE}" --crux "${CRUX_DRIFTED}" --max-list not-a-number 2>&1)"; then
  echo "a non-numeric --max-list passed unexpectedly" >&2
  exit 1
fi
grep -qF "must be a non-negative integer" <<< "${output}"

echo "crux drift report: all checks passed."
