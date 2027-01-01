#!/usr/bin/env bash
# Test for contribute-funnel-canary.sh. A fake curl first on PATH answers from
# files under $FAKE; there is no network access.
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/contribute-funnel-canary.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
fails=0

mkdir -p "$TMP/bin"
cat > "$TMP/bin/curl" <<'FAKE'
#!/usr/bin/env bash
# Last argument is the URL. landing.code/landing.body answer the landing page;
# <host>.seq lists one status per attempt (the last repeats); "timeout" fails
# the way curl does with --max-time.
url="${*: -1}"
key="$(printf '%s' "$url" | sed -E 's#^https://##; s#/.*$##')"
if [ "$url" = "$LANDING" ]; then
  code="$(cat "$FAKE/landing.code")"
  printf '%s' "$(cat "$FAKE/landing.body")"
  printf '\n%s' "$code"
  exit 0
fi
seq="$FAKE/$key.seq"
n="$(cat "$FAKE/$key.n" 2>/dev/null || echo 0)"
n=$((n + 1)); echo "$n" > "$FAKE/$key.n"
code="$(sed -n "${n}p" "$seq")"
[ -z "$code" ] && code="$(tail -n1 "$seq")"
if [ "$code" = timeout ]; then printf '000'; exit 28; fi
printf '%s' "$code"
FAKE
chmod +x "$TMP/bin/curl"

LANDING_URL="https://landing.example/contribute"

run_case() { # name want_exit want_substring
  local name="$1" want="$2" sub="$3" out got
  out="$(PATH="$TMP/bin:$PATH" FAKE="$TMP/fake" LANDING="$LANDING_URL" \
    HIVE_LANDING_URL="$LANDING_URL" HIVE_CANARY_RETRY_DELAY=0 \
    HIVE_CANARY_DEADLINE="${CASE_DEADLINE:-1500}" bash "$SCRIPT" 2>&1)"
  got=$?
  if [ "$got" != "$want" ]; then
    echo "FAIL $name: expected exit $want, got $got"; echo "$out"; fails=$((fails + 1)); return
  fi
  if [ -n "$sub" ] && ! grep -qF -- "$sub" <<<"$out"; then
    echo "FAIL $name: output missing '$sub'"; echo "$out"; fails=$((fails + 1)); return
  fi
  echo "ok   $name"
}

setup() { rm -rf "$TMP/fake"; mkdir -p "$TMP/fake"; echo 200 > "$TMP/fake/landing.code"; }
links() { for h in "$@"; do printf '<a href="https://%s/contribute">x</a>\n' "$h"; done; }

setup; links a.example b.example > "$TMP/fake/landing.body"
echo 200 > "$TMP/fake/a.example.seq"; echo 200 > "$TMP/fake/b.example.seq"
run_case "all healthy" 0 ""

setup; links a.example b.example > "$TMP/fake/landing.body"
echo 200 > "$TMP/fake/a.example.seq"; echo timeout > "$TMP/fake/b.example.seq"
run_case "one dead" 1 "UNREACHABLE https://b.example"

setup; links a.example b.example > "$TMP/fake/landing.body"
echo 200 > "$TMP/fake/a.example.seq"; printf 'timeout\n200\n' > "$TMP/fake/b.example.seq"
run_case "one blip" 0 ""

setup; echo "<html>nothing</html>" > "$TMP/fake/landing.body"
run_case "empty landing" 1 "no hives listed"

setup; echo oops > "$TMP/fake/landing.body"; echo 500 > "$TMP/fake/landing.code"
run_case "landing down" 1 "landing unavailable"

setup; { links a.example; printf '<a href="http://insecure.example/contribute">x</a>\n'; } > "$TMP/fake/landing.body"
echo 200 > "$TMP/fake/a.example.seq"
run_case "http link ignored" 0 ""

setup; links a.example > "$TMP/fake/landing.body"; echo 302 > "$TMP/fake/a.example.seq"
run_case "redirect is a failure" 1 "UNREACHABLE https://a.example"

# A zero deadline leaves no budget for any probe: every hive must be recorded
# as NOT PROBED and the run must still exit 1 with the list, not hang or pass.
setup; links a.example b.example > "$TMP/fake/landing.body"
echo 200 > "$TMP/fake/a.example.seq"; echo timeout > "$TMP/fake/b.example.seq"
CASE_DEADLINE=0 run_case "deadline stops probing" 1 "NOT PROBED https://b.example"

[ "$fails" -eq 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
