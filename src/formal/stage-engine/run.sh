#!/usr/bin/env bash
# Exhaustive Spin verification of stage-engine.pml — every property, every run.
#
# Each row of the matrix below carries an EXPECTED verdict:
#   pass — the property must hold (0 errors); a violation fails this script.
#   fail — a KNOWN counterexample exists (documented design gap, accepted
#          tradeoff or pre-fix witness; see README.md). The run must still
#          find it: if a "fail" row stops failing, either the model no
#          longer encodes the gap or the shipped behavior changed. Either
#          way, a human must look, so this exits nonzero.
#
# Requirements: spin (>= 6.x, the Bell Labs model checker) and a C compiler.
set -u

cd "$(dirname "$0")" || exit 2

SPIN=${SPIN:-spin}
if ! command -v "$SPIN" >/dev/null 2>&1; then
    echo "error: spin not found (install: apt-get install spin / brew install spin)" >&2
    exit 2
fi
if ! "$SPIN" -V 2>/dev/null | grep -q "Spin Version"; then
    echo "error: '$SPIN -V' does not look like the Spin model checker" >&2
    exit 2
fi
CC=${CC:-}
if [ -z "$CC" ]; then
    CC=$(command -v gcc || command -v cc) || { echo "error: no C compiler" >&2; exit 2; }
fi
PAN_DEPTH=${PAN_DEPTH:-500000}

workdir=$(mktemp -d)
trap 'rm -rf "$workdir"' EXIT

failures=0
printf '%-28s %-10s %-10s %12s\n' "RUN" "EXPECT" "RESULT" "STATES"
printf '%-28s %-10s %-10s %12s\n' "---" "------" "------" "------"

# run <name> <expect:pass|fail> <spin-defines> <cc-extra> <pan-args>
run() {
    local name=$1 expect=$2 defines=$3 ccextra=$4 panargs=$5
    local dir="$workdir/$name"
    mkdir -p "$dir"
    # shellcheck disable=SC2086
    if ! (cd "$dir" && "$SPIN" -a $defines "$OLDPWD/stage-engine.pml" >/dev/null 2>&1 &&
          "$CC" -O2 -DCOLLAPSE $ccextra -o pan pan.c >/dev/null 2>&1); then
        printf '%-28s %-10s %-10s %12s\n' "$name" "$expect" "BUILD-ERR" "-"
        failures=$((failures + 1))
        return
    fi
    local out
    # shellcheck disable=SC2086
    out=$(cd "$dir" && ./pan -m"$PAN_DEPTH" $panargs 2>&1)
    local states result verdict
    states=$(printf '%s\n' "$out" | sed -n 's/^ *\([0-9.e+]*\) states, stored.*/\1/p' | head -1)
    if printf '%s\n' "$out" | grep -q "errors: 0"; then
        result=pass
    elif printf '%s\n' "$out" | grep -Eq "errors: [1-9]"; then
        result=fail
    else
        result=inconclusive
    fi
    if [ "$result" = "$expect" ]; then
        verdict=$result
    else
        verdict="UNEXPECTED-$result"
        failures=$((failures + 1))
    fi
    printf '%-28s %-10s %-10s %12s\n' "$name" "$expect" "$verdict" "${states:-?}"
}

SAFETY="-DSAFETY -DNOCLAIM"

# --- properties expected to HOLD -------------------------------------------
# P1: shadow mode is a pause — a shadow pass moves neither the stage label
#     nor the store's record, whatever the facts do (ADR-0025; the legacy
#     comparator that wrote in shadow was retired by #13757).
run p1_shadow_pause     pass "-DMON_SHADOW"           "$SAFETY" ""
# P2: a terminal decision (the PR merged) lands on the first pass that
#     sees it: the reversal guard disarms, the record is forgotten, no
#     debounce holds it — closing is never delayed by a display-label guard.
run p2_terminal_lands   pass "-DMON_TERMINAL"         "$SAFETY" ""
# P3: the per-head transition dampener — on one unchanged head, a move out
#     of the repair rung is refused once MAXFLAPS corridor moves sit in
#     the window, so the #16974 oscillation cannot relabel forever.
run p3_dampen_bound     pass "-DMON_DAMPEN"           "$SAFETY" ""
# P4: the same-head reversal guard — a written exact reversal of the
#     previous write, on an unchanged head and unchanged evidence, is
#     separated by at least the flap window (#16880 / #16881).
run p4_flap_guard       pass "-DMON_FLAP"             "$SAFETY" ""
# P5: the stage-label debounce — with governor.labels.stage.debounce set,
#     a non-exempt move is written only once the desired stage has held
#     for the window (#22942 / #22943).
run p5_debounce_holds   pass "-DMON_DEBOUNCE"         "$SAFETY" ""
# P6: the cross-pod merge — through a hosted-spoke rolling update, a pod's
#     save never drops the peer pod's newer persisted record (#25959,
#     fixed by #26008).
run p6_xprocess_merge   pass "-DXPROCESS"             "$SAFETY" ""

# --- witnesses expected to FAIL --------------------------------------------
# The legacy comparator (pre-#13757): shadow wrote the sweep's own
# derivation, so "shadow" still moved the label.
run w_13757_shadow_writes    fail "-DMON_SHADOW -DBUG_SHADOW_WRITES"  "$SAFETY" ""
# Pre-#16881: no same-head reversal guard, so a lane opinion flipping on
# an unchanged head relabelled the PR back and forth unboundedly (#16880).
run w_16880_no_flap_guard    fail "-DMON_FLAP -DBUG_NO_FLAP"          "$SAFETY" ""
# Pre-#16980: no transition dampener, so the flapping gate moved the label
# a 4th time inside the window (#16974 / #16607).
run w_16974_no_dampener      fail "-DMON_DAMPEN -DBUG_NO_DAMPENER"    "$SAFETY" ""
# Pre-#22943: no stage-label debounce, so a bounce that returned inside
# the window was written at once (#22942).
run w_22942_no_debounce      fail "-DMON_DEBOUNCE -DBUG_NO_DEBOUNCE"  "$SAFETY" ""
# Pre-#26008: a save wrote the pod's whole snapshot without merging, so
# the peer pod's newer record was silently dropped (#25959).
run w_25959_last_save_wins   fail "-DXPROCESS -DBUG_LAST_SAVE_WINS"   "$SAFETY" ""
# The accepted degradation: with the cross-process flock unavailable
# (NFSv3, #13046), a save's merge read that lands before the peer's write
# is overwritten by this pod's replace — one newer record can still be
# lost. Pinned as a tradeoff, like lane-claims' lock-timeout witness.
run w_no_lock_merge_race     fail "-DXPROCESS -DNO_LOCK"              "$SAFETY" ""

echo
if [ "$failures" -ne 0 ]; then
    echo "FORMAL VERIFICATION: $failures run(s) diverged from the expected verdicts."
    exit 1
fi
echo "FORMAL VERIFICATION: all runs matched their expected verdicts."
