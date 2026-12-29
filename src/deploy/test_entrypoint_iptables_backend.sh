#!/bin/bash
# Regression coverage for the iptables frontend selection in entrypoint.sh.
#
# The egress gate used to take the first INSTALLED frontend (iptables-nft).
# Under gVisor (GKE Sandbox) iptables-nft is installed but cannot work: the
# sandbox netstack implements only the legacy xtables API, so every call fails
# with "Failed to initialize nft: Protocol not supported", the gate cannot
# build HIVE_PROXY, and the hive refuses to start. iptables-legacy works there.
#
# Asserted here:
#   1. nft works      -> iptables-nft (nft-mode kernels: OKE, OpenShift/RHEL9).
#   2. nft broken     -> iptables-legacy (gVisor).
#   3. nothing works  -> the first installed frontend, so the gate reports
#                        that binary's real error, as before.
#   4. none installed -> empty, so the gate's "not found" path still runs.
#   5. the IPv6 gate probes the filter table (no -t flag).
#
# Run: bash src/deploy/test_entrypoint_iptables_backend.sh
# Exit codes: 0 all cases pass, 1 a case failed.

set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENTRYPOINT="$HERE/entrypoint.sh"
WORK="$HERE/.test-entrypoint-iptables-backend-$$"
BIN="$WORK/bin"
mkdir -p "$BIN"
trap 'rm -rf "$WORK"' EXIT

fail() {
  echo "FAIL: $1"
  [ $# -gt 1 ] && echo "      $2"
  exit 1
}

# Test the shipped function, not a copy that can drift away from it.
BLOCK="$WORK/select.sh"
awk '
  index($0, "HIVE-IPTABLES-SELECT-BEGIN") { on = 1; next }
  index($0, "HIVE-IPTABLES-SELECT-END") { on = 0 }
  on { sub(/^    /, ""); print }
' "$ENTRYPOINT" > "$BLOCK"

grep -q 'hive_select_iptables()' "$BLOCK" \
  || fail 'could not extract hive_select_iptables from entrypoint.sh'
grep -q 'hive_select_iptables nat iptables-nft iptables iptables-legacy' "$ENTRYPOINT" \
  || fail 'IPv4 gate does not select from iptables-nft, iptables, iptables-legacy'
grep -q 'hive_select_iptables "" ip6tables-nft ip6tables ip6tables-legacy' "$ENTRYPOINT" \
  || fail 'IPv6 gate does not select from ip6tables-nft, ip6tables, ip6tables-legacy'

# Fake frontend. A name listed in HIVE_FAKE_WORKING succeeds; any other fails
# the way iptables-nft does under gVisor. Each call is logged.
cat > "$BIN/shim" <<'SHIM'
#!/bin/bash
name="${0##*/}"
printf '%s %s\n' "$name" "$*" >> "$HIVE_FAKE_CALLS"
case " ${HIVE_FAKE_WORKING:-} " in
  *" $name "*) exit 0 ;;
esac
echo "iptables: Failed to initialize nft: Protocol not supported" >&2
exit 1
SHIM
chmod +x "$BIN/shim"

# run_case <installed> <working> <table> <expected> <candidates...>
run_case() {
  local installed="$1" working="$2" table="$3" expected="$4"
  shift 4
  local dir="$WORK/case-$RANDOM$RANDOM"
  mkdir -p "$dir"
  for b in $installed; do ln -s "$BIN/shim" "$dir/$b"; done
  local calls="$dir/calls.log"
  : > "$calls"
  local got
  got="$(PATH="$dir" HIVE_FAKE_CALLS="$calls" HIVE_FAKE_WORKING="$working" \
    /bin/sh -c ". '$BLOCK'; hive_select_iptables \"\$@\"" sh "$table" "$@")"
  [ "$got" = "$expected" ] \
    || fail "installed=[$installed] working=[$working]: expected '$expected', got '$got'" "$(cat "$calls")"
  LAST_CALLS="$calls"
}

ALL4="iptables-nft iptables iptables-legacy"

run_case "$ALL4" "iptables-nft iptables-legacy" nat iptables-nft $ALL4
grep -q '^iptables-legacy' "$LAST_CALLS" && fail 'probed iptables-legacy although iptables-nft works'

run_case "$ALL4" "iptables-legacy" nat iptables-legacy $ALL4
grep -q '^iptables-nft -w 10 -t nat -nL$' "$LAST_CALLS" || fail 'did not probe the nat table' "$(cat "$LAST_CALLS")"

run_case "$ALL4" "" nat iptables-nft $ALL4
run_case "iptables iptables-legacy" "" nat iptables $ALL4
run_case "" "" nat "" $ALL4

ALL6="ip6tables-nft ip6tables ip6tables-legacy"
run_case "$ALL6" "ip6tables-legacy" "" ip6tables-legacy $ALL6
grep -q '^ip6tables-nft -w 10 -nL$' "$LAST_CALLS" || fail 'IPv6 probe is not on the filter table' "$(cat "$LAST_CALLS")"

echo "PASS: entrypoint iptables frontend selection"
