#!/usr/bin/env bash
# Exercises the real `just contribute-hive copilot` container recipe against a
# stubbed runtime and a populated fake ~/.copilot, and asserts that the host's
# MCP writer lock and binding are not staged into the container (#21895).
#
# The binding names the host directory and lock inodes. A byte-for-byte copy
# never matches inside the container, so Copilot rejects the lock and MCP never
# starts. The stub runtime lists the staged ~/.copilot from inside the `run`
# call, before the recipe's cleanup trap removes it.
#
# Run: bash src/deploy/test_contributor_copilot_staging.sh
set -uo pipefail

# shellcheck source=src/deploy/test_lib.sh
. "$(cd "$(dirname "$0")" && pwd)/test_lib.sh"
PASS=0
FAIL=0
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && [ -n "${2:-}" ] && echo "        $2"
  FAIL=$((FAIL + 1))
}
check() {
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1" "want: '$2'  got: '$3'"; fi
}
contains() {
  if grep -qF -- "$3" <<<"$2"; then pass "$1"; else fail "$1" "missing: '$3'"; fi
}
lacks() {
  if grep -qF -- "$3" <<<"$2"; then fail "$1" "unexpectedly present: '$3'"; else pass "$1"; fi
}

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
if ! command -v just >/dev/null 2>&1; then
  hive_test_skip "'just' not installed; cannot exercise the recipe"
  hive_test_report; exit $?
fi

echo "=== contributor container does not stage the Copilot MCP writer lock (#21895) ==="

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAKE_HOME="$WORK/home"
STUB_BIN="$WORK/bin"
CAPTURE="$WORK/runtime-argv"
FAKE_TMP="$WORK/tmp"
mkdir -p "$FAKE_HOME/.config/hive" "$STUB_BIN" "$WORK/runtime-dir" "$FAKE_TMP"

printf '%s\n' \
  'HIVE_HUB=wss://hive.example.test/contribute' \
  'HIVE_REGISTRATION_TOKEN=placeholder-registration-token' \
  'AGENT_BACKEND=copilot' \
  > "$FAKE_HOME/.config/hive/contributor.env"
printf '%s\n' 'GH_TOKEN=placeholder-github-token' > "$FAKE_HOME/.config/hive/gh-auth.env"

mkdir -p "$FAKE_HOME/.copilot"
printf '%s\n' '{"model":"settings-fixture"}' > "$FAKE_HOME/.copilot/config.json"
printf '%s\n' 'binding: {"root":{"platform":"unix","device":57,"inode":31699186}}' > "$FAKE_HOME/.copilot/.mcp-writer.binding"
: > "$FAKE_HOME/.copilot/.mcp-writer.lock"

cat > "$STUB_BIN/runtime" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
  run)
    shift
    printf '%s\n' "$@" > "$RUNTIME_CAPTURE"
    for arg in "$@"; do
      case "$arg" in
        *:/home/dev/.copilot|*:/home/dev/.copilot:*)
          src="${arg%%:/home/dev/.copilot*}"
          ( cd "$src" && find . -mindepth 1 | LC_ALL=C sort ) > "$RUNTIME_CAPTURE.copilot-tree"
          ;;
      esac
    done
    echo stub-container-id
    ;;
  inspect)
    case "$*" in
      *'.State.Running'*)   echo true ;;
      *'.State.ExitCode'*)  echo 0 ;;
      *'.State.OOMKilled'*) echo false ;;
      *) exit 1 ;;
    esac
    ;;
  logs|rm|pull) exit 0 ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$STUB_BIN/runtime"
ln -s runtime "$STUB_BIN/docker"
ln -s runtime "$STUB_BIN/podman"
printf '%s\n' '#!/usr/bin/env bash' '[ "${1:-} ${2:-}" = "api user" ] && echo test-contributor' 'exit 0' > "$STUB_BIN/gh"
printf '%s\n' '#!/usr/bin/env bash' 'exit 0' > "$STUB_BIN/sleep"
chmod +x "$STUB_BIN/gh" "$STUB_BIN/sleep"

for runtime in docker podman; do
  echo ""
  echo "-- $runtime --"
  rm -f "$CAPTURE" "$CAPTURE.copilot-tree"
  (
    cd "$ROOT" || exit 1
    env -u CONTRIBUTOR_MODE -u HIVE_CONTAINER_MEMORY -u HIVE_CONTAINER_CPUS \
      HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" TMPDIR="$FAKE_TMP" \
      XDG_RUNTIME_DIR="$WORK/runtime-dir" RUNTIME_CAPTURE="$CAPTURE" \
      HIVE_CONTAINER_RUNTIME="$runtime" HIVE_SKIP_VERSION_CHECK=true \
      HIVE_SKIP_PULL=true just contribute-hive copilot >/dev/null 2>&1
  )
  RC=$?
  check "$runtime: recipe exits successfully" "0" "$RC"
  TREE="$(cat "$CAPTURE.copilot-tree" 2>/dev/null)"
  contains "$runtime: ordinary Copilot config is still staged" "$TREE" "./config.json"
  lacks "$runtime: .mcp-writer.binding is not staged" "$TREE" ".mcp-writer.binding"
  lacks "$runtime: .mcp-writer.lock is not staged" "$TREE" ".mcp-writer.lock"
done

hive_test_report
