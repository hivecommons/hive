#!/usr/bin/env bash
# Enforced shellcheck ratchet over the production shell trees (#26040).
#
# CI gates Go code (coverage floor with a ratchet), the dashboard's inline
# JavaScript (dashboard-lint.yml), and deploy artifacts per surface
# (quadlet-gate.yml, podman-contract.yml, ...) — but until this guard nothing
# required a production shell script outside the Go module to be linted at
# all. Each blind spot had to be found and filed one at a time (#26014,
# #26016), and the one place the class was fixed, it was fixed per-lane
# (stream-image.yml shellchecks its own supervisor scripts with the comment
# "The supervisor scripts have no Go test lane; shellcheck them").
#
# This is the gate over the class. Every .sh file under bin/, dashboard/,
# scripts/, src/scripts/ and hack/ (which joined in #28216) plus the root
# install.sh/uninstall.sh is linted
# by shellcheck at warning severity on every change to a shell script
# (.github/workflows/shell-gate.yml). src/scripts/ joined in #28039: its 83
# shell scripts are production code (CI gate scripts, release tooling,
# operator runbooks), and the "own lanes" that once justified leaving the
# tree out were per-script at best — about 8 of them get a `bash -n` syntax
# check inside their own workflow, which is exactly the per-lane pattern the
# header above says this gate replaced.
#
# (No comment line in this file may begin with the word "shellcheck": the
# linter reads that as the header of a shellcheck directive, cannot parse
# the rest of the sentence as one, and fails the whole file with SC1072 +
# SC1073 — a parse error, not a style finding.)
# The existing findings are not fixed here — most live in production scripts
# this lane must not rewrite — they are pinned in .shellcheck-ratchet.txt:
#
#   - a finding with no baseline entry FAILS (a new script arrives clean, or
#     its findings are a written-down decision in the baseline, not an
#     accident);
#   - a count over the baseline FAILS;
#   - a count under the baseline passes with a ::notice carrying the exact
#     line to ratchet down to;
#   - an entry whose file no longer exists FAILS (a deleted script's lines
#     are removed with it).
#
# Baseline format: one "<path> <SCxxxx> <count>" entry per line; blank lines
# and lines starting with # are ignored. Paths are repo-relative.
#
# Run: bash bin/test_shellcheck_ratchet.sh
# Exit codes: 0 within the ratchet, 1 at least one finding is new or over.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASELINE="${ROOT}/.shellcheck-ratchet.txt"
cd "$ROOT" || exit 1

# A UTF-8 locale is required: with non-ASCII comments in the corpus, a POSIX
# locale makes the linter die with "commitBuffer: invalid argument" instead
# of reporting findings (which would look like a clean run).
if ! locale charmap 2>/dev/null | grep -qi 'utf'; then
  LC_ALL=C.UTF-8
  export LC_ALL
fi

echo "=== shellcheck ratchet over the production shell trees (#26040) ==="

if ! command -v shellcheck >/dev/null 2>&1; then
  echo "::error::shellcheck is not installed; the ratchet never skips (a missing linter would report a clean run)"
  exit 1
fi
echo "shellcheck $(shellcheck --version 2>/dev/null | sed -n 's/^version: //p')"

if [ ! -f "$BASELINE" ]; then
  echo "::error::baseline $BASELINE not found; the ratchet has nothing to compare against"
  exit 1
fi

# Every shell script in the repository, minus the written exceptions in
# .shellcheck-exclude.txt. The scope is inverted on purpose (#28543): the old
# enumerated list of covered trees left every unlisted tree blind until
# someone filed an issue, three times over. A new tree now arrives covered.
# The scope is spelled with finds and globs, never with script names: this
# file is a reference source for the wired-or-declared inventory guard, and a
# name written here would count as that script being wired.
EXCLUDE="${ROOT}/.shellcheck-exclude.txt"
files=()
while IFS= read -r f; do
  f="${f#./}"
  skip=0
  if [ -f "$EXCLUDE" ]; then
    while IFS= read -r pat; do
      case "$pat" in ''|'#'*) continue ;; esac
      # shellcheck disable=SC2254
      case "$f" in $pat) skip=1; break ;; esac
    done < "$EXCLUDE"
  fi
  [ "$skip" -eq 1 ] || files+=("$f")
done < <(find . \( -name .git -o -name node_modules \) -prune -o -type f -name '*.sh' -print | sort)
if [ "${#files[@]}" -eq 0 ]; then
  echo "::error::no shell scripts found in the repository — passing here would assert nothing"
  exit 1
fi
echo "${#files[@]} script(s) in scope"

# One shellcheck run over the whole corpus. Exit 1 means "findings reported"
# (expected); anything above 1 is a real failure and must not read as clean.
raw="$(mktemp)"
actual="$(mktemp)"
trap 'rm -f "$raw" "$actual"' EXIT
rc=0
shellcheck -x --severity=warning -f gcc "${files[@]}" >"$raw" 2>&1 || rc=$?
if [ "$rc" -gt 1 ]; then
  echo "::error::shellcheck exited $rc without a usable report (never counted as a clean run):"
  tail -n 20 "$raw"
  exit 1
fi

# gcc format is "path:line:col: severity: message [SCxxxx]"; the ratchet
# counts findings per file per code so a fix in one place cannot mask a new
# finding elsewhere in the same file.
sed -nE 's/^([^:]+):[0-9]+:[0-9]+: (warning|error): .*\[(SC[0-9]+)\]$/\1 \3/p' "$raw" \
  | sort | uniq -c | awk '{print $2, $3, $1}' | sort > "$actual"
echo "$(awk '{s+=$3} END{print s+0}' "$actual") finding(s) in $(wc -l < "$actual") group(s)"
echo

# The comparison itself lives in awk: the baseline and the actual counts are
# two views of the same key ("<path> <SCxxxx>"), and every difference needs
# a verdict — over, under, new, or stale — printed once.
awk '
  # ── read the baseline ──────────────────────────────────────────────────
  function load_baseline(path) {
    while ((getline line < path) > 0) {
      if (line ~ /^[[:space:]]*(#|$)/) continue
      if (line !~ /^[^[:space:]]+ SC[0-9]+ [0-9]+$/) {
        printf "::error file=.shellcheck-ratchet.txt::malformed entry (expected \"<path> <SCxxxx> <count>\"): %s\n", line
        bad++
        continue
      }
      split(line, f, " ")
      key = f[1] " " f[2]
      if (key in base) {
        printf "::error file=.shellcheck-ratchet.txt::duplicate entry for %s\n", key
        bad++
      }
      base[key] = f[3]
      if (!system("test -f \"" f[1] "\"")) continue
      printf "::error file=.shellcheck-ratchet.txt::entry names '%s' which does not exist; remove the line (or fix the path)\n", f[1]
      bad++
    }
    close(path)
  }
  function fail(msg) { printf "  FAIL: %s\n", msg; bad++ }
  BEGIN {
    bad = 0
    load_baseline(ARGV[1])
    while ((getline line < ARGV[2]) > 0) {
      split(line, f, " ")
      key = f[1] " " f[2]
      seen[key] = 1
      if (!(key in base)) {
        fail(key " reports " f[3] " finding(s) with no baseline entry — fix them, or pin them deliberately in .shellcheck-ratchet.txt as: \"" f[1] " " f[2] " " f[3] "\"")
        continue
      }
      if (f[3] > base[key]) {
        fail(key " is over its budget of " base[key] " (" f[3] " now) — fix the new findings or ratchet the baseline up deliberately")
      } else if (f[3] < base[key]) {
        printf "::notice file=.shellcheck-ratchet.txt::%s is down to %s; ratchet its baseline down: change \"%s %s\" to \"%s %s %s\"\n", key, f[3], key, base[key], f[1], f[2], f[3]
      } else {
        printf "  ok: %s (%s)\n", key, f[3]
      }
    }
    close(ARGV[2])
    # Baseline entries with no findings left are stale, not failures: they
    # are improvements waiting to be pinned. Entries for files that vanished
    # already failed above.
    for (key in base) {
      if (key in seen) continue
      split(key, kf, " ")
      if (system("test -f \"" kf[1] "\"")) continue
      printf "::notice file=.shellcheck-ratchet.txt::%s has no findings left; remove its baseline line\n", key
    }
    printf "\n"
    if (bad > 0) {
      printf "=== %d ratchet violation(s) ===\n", bad
      exit 1
    }
    print "=== shellcheck ratchet holds ==="
  }
' "$BASELINE" "$actual"
