#!/usr/bin/env bash
# Regression test for #28117: under gVisor iptables-nft is installed but cannot
# work, so the egress gate must use iptables-legacy. Any OTHER nft failure (a
# busy lock, a missing capability) must keep nft: on nft-mode nodes legacy rules
# are not the table the node consults, so settling on them would report a gate
# that is not there. The second half runs the whole gate with no `ip` on PATH,
# as in the shipped image, so IPv6 routability is decided from /proc.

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
  ok)
    # Chains do not exist yet, and there is no OUTPUT hook to delete.
    case "$*" in *'-nL HIVE_'* | *'-D OUTPUT'*) exit 1 ;; esac
    exit 0
    ;;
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

awk '
  /^[[:space:]]*PROXY_PORT=18443$/ { on = 1 }
  on && /^[[:space:]]*# Drop to non-root user/ { exit }
  on { sub(/^    /, ""); print }
' "$ENTRYPOINT" > "$WORK/gate.sh"
grep -q '^PROXY_PORT=18443$' "$WORK/gate.sh" || fail 'could not extract the egress gate'

# run_gate <label> <ipv6_route: empty|missing|nodefault> <sysctl|nosysctl> [VAR=mode...]
# Sets GATE (the case directory) and GATE_CODE.
run_gate() {
  local label="$1" route="$2" sysctl="$3" tool
  shift 3
  GATE="$WORK/gate-$label"
  mkdir -p "$GATE/bin" "$GATE/proc/net"
  for tool in awk cat grep tr; do ln -s "$(command -v "$tool")" "$GATE/bin/$tool"; done
  for tool in python3 sleep; do
    printf '#!/bin/sh\nexit 0\n' > "$GATE/bin/$tool"
    chmod +x "$GATE/bin/$tool"
  done
  for tool in $V4 $V6; do ln -s "$WORK/shim" "$GATE/bin/$tool"; done

  [ "$sysctl" = sysctl ] && mkdir -p "$GATE/proc/sys/net/ipv6"
  echo '20010db8000000000000000000000001 02 40 00 80 eth0' > "$GATE/proc/net/if_inet6"
  case "$route" in
    empty) : > "$GATE/proc/net/ipv6_route" ;;
    nodefault)
      echo 'fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 eth0' \
        > "$GATE/proc/net/ipv6_route"
      ;;
  esac

  {
    cat <<SCRIPT
set -e
EXIT_NET_ADMIN_REQUIRED=77
_cap_net_admin_in_bset=true
PROXY_UID=1001
HIVE_PROXY_EGRESS_MARK=0x1112
HIVE_IPTABLES_ERR_LOG="$GATE/ipt.err"
HIVE_IP6TABLES_ERR_LOG="$GATE/ip6t.err"
HIVE_PROXY_ADVISORY_OK=false
if true; then
SCRIPT
    sed -e "s#/proc/sys/net/ipv6#$GATE/proc/sys/net/ipv6#g" \
      -e "s#/proc/net/#$GATE/proc/net/#g" "$WORK/gate.sh"
  } > "$GATE/run.sh"

  : > "$GATE/calls"
  env "$@" PATH="$GATE/bin" HIVE_FAKE_CALLS="$GATE/calls" /bin/sh "$GATE/run.sh" > "$GATE/out" 2>&1
  GATE_CODE=$?
}

gate_fail() {
  cat "$GATE/out" "$GATE/calls"
  fail "$1"
}

REDIRECT4='iptables-legacy -t nat -A HIVE_PROXY -p tcp --dport 443 -j REDIRECT --to-ports 18443'
REJECT6='ip6tables-legacy -A HIVE_PROXY6 -p tcp --dport 443 -j REJECT --reject-with tcp-reset'

# gVisor serves ipv6_route empty while IPv6 works, so the IPv6 rules must go in.
# Releases from before July 2026 have no /proc/sys/net/ipv6 either.
for sysctl in sysctl nosysctl; do
  # shellcheck disable=SC2086
  run_gate "legacy-$sysctl" empty "$sysctl" $GVISOR4 $GVISOR6
  [ "$GATE_CODE" = 0 ] || gate_fail "$sysctl: gate on the legacy backend exited $GATE_CODE"
  grep -qx -- "$REDIRECT4" "$GATE/calls" || gate_fail "$sysctl: IPv4 redirect missing on legacy"
  grep -qx -- "$REJECT6" "$GATE/calls" || gate_fail "$sysctl: IPv6 left ungated with an empty ipv6_route"
  grep -qE '^ip6?tables(-nft)? .*-A ' "$GATE/calls" && gate_fail "$sysctl: appended rules outside legacy"
done

# An unreadable route table is unknown too: refuse if IPv6 cannot be gated.
# shellcheck disable=SC2086
run_gate no-ipv6-backend missing sysctl $GVISOR4 $GVISOR6 HIVE_FAKE_ip6tables_legacy=notable
[ "$GATE_CODE" = 1 ] || gate_fail "started with IPv6 ungated (exit $GATE_CODE)"
grep -q 'IPv4 redirect established: true; IPv6 gate established: false' "$GATE/out" \
  || gate_fail 'refusal does not name the IPv6 gate'

# shellcheck disable=SC2086
run_gate no-backend empty sysctl $GVISOR4 $GVISOR6 \
  HIVE_FAKE_iptables_legacy=notable HIVE_FAKE_ip6tables_legacy=notable
[ "$GATE_CODE" = 1 ] || gate_fail "started with no working backend (exit $GATE_CODE)"
grep -q 'refusing to start' "$GATE/out" || gate_fail 'no refusal with no working backend'

# A populated table with no default route still means there is nothing to gate.
# shellcheck disable=SC2086
run_gate not-routable nodefault sysctl $GVISOR4 $GVISOR6
[ "$GATE_CODE" = 0 ] || gate_fail "unroutable IPv6 exited $GATE_CODE"
grep -q '^ip6tables' "$GATE/calls" && gate_fail 'gated IPv6 that is not routable'

grep -q 'hive_select_iptables nat iptables-nft iptables iptables-legacy' "$ENTRYPOINT" \
  || fail 'IPv4 gate does not use the selector'
grep -q 'hive_select_iptables filter ip6tables-nft ip6tables ip6tables-legacy' "$ENTRYPOINT" \
  || fail 'IPv6 gate does not use the selector'
# shellcheck disable=SC2016
grep -q '"${IPT:-iptables}" -t nat -C HIVE_PROXY' "$ENTRYPOINT" \
  || fail 'owner-UID backstop check does not use the selected frontend'

echo "PASS: entrypoint iptables frontend selection"
