#!/usr/bin/env bash
# Regression test for #28117: under gVisor iptables-nft is installed but cannot
# work, so the egress gate must use iptables-legacy. Any OTHER nft failure (a
# busy lock, a missing capability) must keep nft: on nft-mode nodes legacy rules
# are not the table the node consults, so settling on them would report a gate
# that is not there.

set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENTRYPOINT="$HERE/entrypoint.sh"
WORK="$HERE/.test-entrypoint-iptables-backend-$$"
BLOCK="$WORK/select.sh"
mkdir -p "$WORK"
trap 'rm -rf "$WORK"' EXIT

fail() {
  echo "FAIL: $1"
  exit 1
}

# Test the shipped function, not a copy that can drift away from it.
awk '
  index($0, "HIVE-IPTABLES-SELECT-BEGIN") { on = 1; next }
  index($0, "HIVE-IPTABLES-SELECT-END") { on = 0 }
  on { sub(/^    /, ""); print }
' "$ENTRYPOINT" > "$BLOCK"
grep -q 'hive_select_iptables()' "$BLOCK" || fail 'could not extract hive_select_iptables'

# Fake frontend: HIVE_FAKE_<name> is ok (default), nonft, busy or notable.
cat > "$WORK/shim" <<'SHIM'
#!/bin/sh
name="${0##*/}"
printf '%s %s\n' "$name" "$*" >> "$HIVE_FAKE_CALLS"
eval "mode=\${HIVE_FAKE_$(printf '%s' "$name" | tr - _):-ok}"
case "$mode" in
  ok) exit 0 ;;
  nonft) echo "$name: Failed to initialize nft: Protocol not supported" >&2; exit 1 ;;
  busy) echo "Another app is currently holding the xtables lock." >&2; exit 4 ;;
  notable) echo "$name: can't initialize table: Table does not exist" >&2; exit 3 ;;
esac
SHIM
chmod +x "$WORK/shim"
TR="$(command -v tr)"

# run_case <label> <installed> <expected> <table> <family> [VAR=mode...]
run_case() {
  local label="$1" installed="$2" expected="$3" table="$4" family="$5"
  local dir got b
  shift 5
  dir="$WORK/$label"
  mkdir -p "$dir"
  # PATH holds only this directory, and the shim needs tr.
  ln -s "$TR" "$dir/tr"
  for b in $installed; do ln -s "$WORK/shim" "$dir/$b"; done
  : > "$dir/calls"
  got="$(env "$@" PATH="$dir" HIVE_FAKE_CALLS="$dir/calls" /bin/sh -c \
    'set -e; . "$1"; hive_select_iptables "$2" "$3-nft" "$3" "$3-legacy"' \
    sh "$BLOCK" "$table" "$family" 2>"$dir/stderr")" || fail "$label: selection exited non-zero"
  [ "$got" = "$expected" ] || fail "$label: expected '$expected', got '$got'"
}

V4="iptables-nft iptables iptables-legacy"
V6="ip6tables-nft ip6tables ip6tables-legacy"
GVISOR4="HIVE_FAKE_iptables_nft=nonft HIVE_FAKE_iptables=nonft"
GVISOR6="HIVE_FAKE_ip6tables_nft=nonft HIVE_FAKE_ip6tables=nonft"

run_case nft-works "$V4" iptables-nft nat iptables HIVE_FAKE_iptables_legacy=ok
grep -q legacy "$WORK/nft-works/calls" && fail 'probed legacy although nft works'

# shellcheck disable=SC2086
run_case gvisor "$V4" iptables-legacy nat iptables $GVISOR4
grep -qx 'iptables-nft -w 10 -t nat -nL' "$WORK/gvisor/calls" || fail 'IPv4 probe is not on the nat table'

# shellcheck disable=SC2086
run_case gvisor-v6 "$V6" ip6tables-legacy filter ip6tables $GVISOR6
grep -qx 'ip6tables-nft -w 10 -t filter -nL' "$WORK/gvisor-v6/calls" || fail 'IPv6 probe is not on the filter table'

run_case busy-lock "$V4" iptables-nft nat iptables HIVE_FAKE_iptables_nft=busy
grep -q legacy "$WORK/busy-lock/calls" && fail 'a busy nft lock moved on to legacy'
run_case busy-lock-v6 "$V6" ip6tables-nft filter ip6tables HIVE_FAKE_ip6tables_nft=busy

# gVisor without raw sockets: nothing works. Keep nft so the gate fails closed,
# and say why legacy was no help.
# shellcheck disable=SC2086
run_case no-net-raw "$V4" iptables-nft nat iptables $GVISOR4 HIVE_FAKE_iptables_legacy=notable
grep -q 'Table does not exist.*NET_RAW' "$WORK/no-net-raw/stderr" || fail 'legacy error and NET_RAW hint not reported'

run_case no-nft-binary "iptables iptables-legacy" iptables nat iptables
run_case none-installed "" "" nat iptables

grep -q 'hive_select_iptables nat iptables-nft iptables iptables-legacy' "$ENTRYPOINT" \
  || fail 'IPv4 gate does not use the selector'
grep -q 'hive_select_iptables filter ip6tables-nft ip6tables ip6tables-legacy' "$ENTRYPOINT" \
  || fail 'IPv6 gate does not use the selector'
# shellcheck disable=SC2016
grep -q '"${IPT:-iptables}" -t nat -C HIVE_PROXY' "$ENTRYPOINT" \
  || fail 'owner-UID backstop check does not use the selected frontend'

echo "PASS: entrypoint iptables frontend selection"
