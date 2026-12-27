#!/usr/bin/env bash
# Exercises the real `just contribute-hive` container recipe against stubbed
# Docker and Podman CLIs. No image, daemon, credential, or network is used.
#
# The regression in #6485 was behavioral: the actual runtime argv had no
# resource ceiling, and exit 137 did not distinguish a cgroup OOM from another
# SIGKILL. Source-text checks can pass while flags sit outside the run command,
# lose their override value through word splitting, or inspect the wrong state.
#
# Run: bash src/deploy/test_contributor_container_resources.sh
set -uo pipefail

PASS=0
FAIL=0
# Shared skip discipline (#5388): CI guarantees `just`, so a missing binary
# there is a broken test rather than a permissible skip.
# shellcheck source=src/deploy/test_lib.sh
. "$(cd "$(dirname "$0")" && pwd)/test_lib.sh"
pass() { echo "  PASS: $1"; PASS=$((PASS + 1)); }
fail() {
  echo "  FAIL: $1"
  [ $# -gt 1 ] && [ -n "${2:-}" ] && echo "        $2"
  FAIL=$((FAIL + 1))
}
check() {
  local label="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then pass "$label"; else fail "$label" "want: '$want'  got: '$got'"; fi
}
contains() {
  local label="$1" haystack="$2" needle="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then pass "$label"
  else fail "$label" "missing: '$needle'"; fi
}
lacks() {
  local label="$1" haystack="$2" needle="$3"
  if grep -qF -- "$needle" <<<"$haystack"; then fail "$label" "unexpectedly present: '$needle'"
  else pass "$label"; fi
}

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
if ! command -v just >/dev/null 2>&1; then
  hive_test_skip "'just' not installed; cannot exercise the recipe"
  hive_test_report; exit $?
fi

echo "=== contributor container resource limits (#6485) ==="

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAKE_HOME="$WORK/home"
STUB_BIN="$WORK/bin"
CAPTURE="$WORK/runtime-argv"
FAKE_RUNTIME_DIR="$WORK/runtime-dir"
FAKE_TMP="$WORK/tmp"
mkdir -p "$FAKE_HOME/.config/hive" "$STUB_BIN" "$FAKE_RUNTIME_DIR" "$FAKE_TMP"

printf '%s\n' \
  'HIVE_HUB=wss://hive.example.test/contribute' \
  'HIVE_HUB_DISABLED=true' \
  'HIVE_REGISTRATION_TOKEN=placeholder-registration-token' \
  'AGENT_BACKEND=codex' \
  > "$FAKE_HOME/.config/hive/contributor.env"
printf '%s\n' 'GH_TOKEN=placeholder-github-token' \
  > "$FAKE_HOME/.config/hive/gh-auth.env"

# One implementation serves both runtime names. It records each run argument
# on its own line, making argument boundaries (and not just rendered text)
# observable. Inspect responses model startup state, final state, and OOMKilled.
cat > "$STUB_BIN/runtime" <<'EOF'
#!/usr/bin/env bash
# krun mode (#12199) adds probes the plain launch never makes: the krun
# runtime resolution, the rootless probe, the preflight smoke run (told
# apart from the contributor run by its --entrypoint override), and the
# OCIRuntime lookups contribute-stop uses.
case "${1:-}" in
  --runtime=krun)
    exit "${STUB_KRUN_INFO_RC:-0}"
    ;;
  info)
    echo "${STUB_ROOTLESS:-true}"
    ;;
  run)
    shift
    case " $* " in
      *" --entrypoint "*)
        printf '%s\n' "$@" > "$RUNTIME_CAPTURE.smoke"
        if [ -n "${STUB_SMOKE_FAIL:-}" ]; then
          echo "Error: krun: failed to start the VM" >&2
          exit 126
        fi
        echo "${STUB_GUEST_KERNEL:-6.12.68-krun-guest}"
        echo "krun-marker-${STUB_MARKER:-present}"
        exit 0
        ;;
    esac
    printf '%s\n' "$@" > "$RUNTIME_CAPTURE"
    basename "$0" > "$RUNTIME_CAPTURE.engine"
    # Inspect the staged config before the recipe removes it on exit.
    for arg in "$@"; do
      case "$arg" in
        *:/home/dev/.codex*)
          cat "${arg%%:/home/dev/.codex*}/auth.json" > "$RUNTIME_CAPTURE.auth"
          ;;
      esac
    done
    echo stub-container-id
    ;;
  inspect)
    case "$*" in
      *'.State.Running'*)   echo "${STUB_RUNNING:-true}" ;;
      *'.State.ExitCode'*)  echo "${STUB_EXIT:-0}" ;;
      *'.State.OOMKilled'*) echo "${STUB_OOM:-false}" ;;
      *'.OCIRuntime'*)
        case " ${STUB_KRUN_NAMES:-} " in
          *" ${*: -1} "*) echo krun ;;
          *) echo crun ;;
        esac
        ;;
      *) exit 1 ;;
    esac
    ;;
  ps)
    case " $* " in
      # shellcheck disable=SC2086 # names split on purpose
      *" -a "*) printf '%s\n' ${STUB_PS_ALL:-} ;;
      # shellcheck disable=SC2086
      *) printf '%s\n' ${STUB_PS_RUNNING:-} ;;
    esac
    ;;
  rm)
    shift
    if [ -n "${RUNTIME_CAPTURE:-}" ]; then
      printf '%s %s\n' "$(basename "$0")" "$*" >> "$RUNTIME_CAPTURE.rm"
    fi
    exit 0
    ;;
  # How the recipe follows the contributor: `logs -f` (relay logs) or, in
  # interactive krun mode, `wait` (#12202).
  logs|wait)
    if [ -n "${RUNTIME_CAPTURE:-}" ]; then
      printf '%s\n' "$*" >> "$RUNTIME_CAPTURE.follow"
    fi
    exit 0
    ;;
  pull|stop) exit 0 ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$STUB_BIN/runtime"
ln -s runtime "$STUB_BIN/docker"
ln -s runtime "$STUB_BIN/podman"

cat > "$STUB_BIN/gh" <<'EOF'
#!/usr/bin/env bash
[ "${1:-} ${2:-}" = "api user" ] && echo test-contributor
exit 0
EOF
cat > "$STUB_BIN/sleep" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
# uname: -s and -r are overridable (macOS refusal, host kernel); every other
# use falls through to the real binary.
cat > "$STUB_BIN/uname" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" = "-s" ] && [ -n "${STUB_UNAME_S:-}" ]; then echo "$STUB_UNAME_S"; exit 0; fi
if [ "${1:-}" = "-r" ] && [ -n "${STUB_HOST_KERNEL:-}" ]; then echo "$STUB_HOST_KERNEL"; exit 0; fi
for d in /usr/bin /bin; do
  if [ -x "$d/uname" ]; then exec "$d/uname" "$@"; fi
done
exit 127
EOF
# systemd-detect-virt is always stubbed, so the CI runner (itself a VM) never
# decides the nested-host warning. Unset STUB_VIRT models bare metal;
# "unavailable" models a check that cannot answer.
cat > "$STUB_BIN/systemd-detect-virt" <<'EOF'
#!/usr/bin/env bash
case "${STUB_VIRT:-none}" in
  none) echo none; exit 1 ;;
  unavailable) exit 127 ;;
  *) echo "$STUB_VIRT"; exit 0 ;;
esac
EOF
chmod +x "$STUB_BIN/gh" "$STUB_BIN/sleep" "$STUB_BIN/uname" "$STUB_BIN/systemd-detect-virt"

# A PATH with every stub and host tool except podman, for the
# "podman not installed" refusal (CI runners ship a real podman).
NOPODMAN_BIN="$WORK/nopodman-bin"
mkdir -p "$NOPODMAN_BIN"
IFS=: read -ra SEARCH_DIRS <<<"$STUB_BIN:$PATH"
for d in "${SEARCH_DIRS[@]}"; do
  for f in "$d"/*; do
    n="${f##*/}"
    [ "$n" = podman ] && continue
    [ -e "$NOPODMAN_BIN/$n" ] && continue
    if [ -x "$f" ] && [ ! -d "$f" ]; then ln -s "$f" "$NOPODMAN_BIN/$n"; fi
  done
done

# An openable stand-in for /dev/kvm (HIVE_KRUN_KVM_DEVICE).
FAKE_KVM="$WORK/kvm"
: > "$FAKE_KVM"

# Everything that could leak from the caller's environment into the run
# argv is unset, so the launch command is reproducible byte for byte.
ENV_UNSET=(
  -u HIVE_CONTAINER_MEMORY -u HIVE_CONTAINER_CPUS -u CODEX_HOME
  -u HIVE_CONTAINER_OCI_RUNTIME -u CONTRIBUTOR_MODE -u HIVE_HUB
  -u HIVE_CONTRIBUTOR_IMAGE -u AGENT_MODEL -u AGENT_REASONING_EFFORT
  -u HIVE_CODEX_AUTO_USE_BANKED_RESET -u HIVE_SESSION -u HIVE_KRUN_KVM_DEVICE
  -u HIVE_AGENT_ROLE -u HIVE_CONTRIBUTOR_QUOTA_GUARD
  -u HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED -u HIVE_CONTRIBUTOR_BUDGET_KIND -u HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD
  -u HIVE_CONTRIBUTOR_QUOTA_POOL_DIR -u HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT
  -u HIVE_OMP_HOST_NETWORK -u HIVE_CONTRIBUTOR_CONFIG_DIR -u HIVE_CONTRIBUTOR_INSTANCE
  -u HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT -u HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT
  -u HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT -u HIVE_CONTRIBUTOR_QUOTA_SIMPLE_MIN_REMAINING_PCT
  -u HIVE_CONTRIBUTOR_QUOTA_MEDIUM_MIN_REMAINING_PCT -u HIVE_CONTRIBUTOR_QUOTA_COMPLEX_MIN_REMAINING_PCT
  -u HIVE_CONTRIBUTOR_QUOTA_UNKNOWN_MIN_REMAINING_PCT
  -u TZ
)
for name in ANTHROPIC_API_KEY OPENROUTER_API_KEY OPENAI_API_KEY OPENAI_HOST \
  OPENAI_BASE_PATH GOOGLE_API_KEY GOOSE_API_KEY GOOSE_PROVIDER GOOSE_MODEL \
  KIRO_API_KEY BOBSHELL_API_KEY HIVE_LITELLM_ENDPOINT HIVE_LITELLM_API_KEY \
  KILO_AUTH_CONTENT KILO_CONFIG_CONTENT KILO_API_KEY KILO_ORG_ID META_API_KEY \
  LLM_API_KEY LLM_BASE_URL LLM_MODEL; do
  ENV_UNSET+=(-u "$name")
done

# run_recipe <runtime> "<recipe args>" [VAR=value...]: an empty runtime
# leaves HIVE_CONTAINER_RUNTIME empty, i.e. auto-detection. A later PATH=
# argument replaces the stub PATH.
run_recipe() {
  local runtime="$1" args="$2"
  shift 2
  run_launch_recipe "$runtime" contribute-hive "$args" "$@"
}

run_launch_recipe() {
  local runtime="$1" recipe="$2" args="$3"
  shift 3
  rm -f "$CAPTURE" "$CAPTURE.smoke" "$CAPTURE.engine" "$CAPTURE.follow"
  (
    cd "$ROOT" || exit 1
    # shellcheck disable=SC2086 # recipe args split on purpose
    env "${ENV_UNSET[@]}" \
      HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" TMPDIR="$FAKE_TMP" \
      XDG_RUNTIME_DIR="$FAKE_RUNTIME_DIR" \
      RUNTIME_CAPTURE="$CAPTURE" HIVE_CONTAINER_RUNTIME="$runtime" \
      HIVE_SKIP_VERSION_CHECK=true HIVE_SKIP_PULL=true \
      "$@" just "$recipe" $args 2>&1
  )
}

run_contributor() {
  local runtime="$1"
  shift
  run_recipe "$runtime" codex "$@"
}

# A krun launch that passes every check unless an argument overrides one.
run_krun() {
  local runtime="$1" args="$2"
  shift 2
  run_recipe "$runtime" "$args" \
    HIVE_CONTAINER_OCI_RUNTIME=krun CONTRIBUTOR_MODE=headless \
    HIVE_KRUN_KVM_DEVICE="$FAKE_KVM" STUB_HOST_KERNEL=6.11.0-host "$@"
}

# The same launch selected by the `krun` mode argument (#13249) instead of
# HIVE_CONTAINER_OCI_RUNTIME; the args must carry the mode.
run_krun_mode() {
  local runtime="$1" args="$2"
  shift 2
  run_recipe "$runtime" "$args" \
    CONTRIBUTOR_MODE=headless \
    HIVE_KRUN_KVM_DEVICE="$FAKE_KVM" STUB_HOST_KERNEL=6.11.0-host "$@"
}

# The captured argv with the per-run parts (work dir, container suffix)
# replaced by stable placeholders.
normalized_capture() {
  # The env-file staging dir is a per-run mktemp under TMPDIR with a random
  # suffix; fold both so the golden stays byte-stable across runs and hosts.
  sed -e "s#${WORK}#<WORK>#g" \
    -e 's/hive-contributor-\([a-z]*\)-[0-9a-f]\{8\}/hive-contributor-\1-<id>/g' \
    -e 's/\(hive-env-stage\)\.[A-Za-z0-9]\{6\}/\1.<tmp>/g' "${1:-$CAPTURE}"
}

# Drops exactly what krun mode adds: --runtime krun, krun.* annotations, and
# the isolation-class and host-kernel variables (#12200).
without_krun_flags() {
  awk '
    $0 == "--runtime"    { getline; if ($0 != "krun") print "--runtime\n" $0; next }
    $0 == "--annotation" { getline; if ($0 !~ /^krun\./) print "--annotation\n" $0; next }
    $0 == "-e"           { getline; if ($0 !~ /^HIVE_(ISOLATION_CLASS|TEAM_KERNEL_RELEASE)=/) print "-e\n" $0; next }
    { print }
  '
}

started_nothing() {
  local label="$1"
  if [ -e "$CAPTURE" ] || [ -e "$CAPTURE.smoke" ]; then
    fail "$label starts no container"
  else
    pass "$label starts no container"
  fi
}

arg_after() {
  local flag="$1"
  awk -v flag="$flag" '$0 == flag { getline; print; exit }' "$CAPTURE"
}

# The values passed with -e, one per line (NAME=value).
env_args() {
  awk '$0 == "-e" { getline; print }' "$CAPTURE"
}

# The values passed with -v, one per line (host:container[:options]).
vol_args() {
  awk '$0 == "-v" { getline; print }' "$CAPTURE"
}

echo ""
echo "-- Docker defaults --"
OUT="$(run_contributor docker)"; RC=$?
check "recipe exits successfully" "0" "$RC"
check "default memory limit matches Kubernetes" "4g" "$(arg_after --memory)"
check "combined memory+swap is capped at the memory limit" "4g" "$(arg_after --memory-swap)"
check "default CPU limit matches Kubernetes" "2" "$(arg_after --cpus)"
contains "the active limits are visible to the operator" "$OUT" "Limits:    4g memory, 2 CPUs"

echo ""
echo "-- Podman operator overrides --"
OUT="$(run_contributor podman HIVE_CONTAINER_MEMORY=6g HIVE_CONTAINER_CPUS=3.5)"; RC=$?
check "recipe exits successfully with overrides" "0" "$RC"
check "memory override reaches Podman as one argument" "6g" "$(arg_after --memory)"
check "swap ceiling follows the memory override" "6g" "$(arg_after --memory-swap)"
check "fractional CPU override reaches Podman" "3.5" "$(arg_after --cpus)"
contains "the overridden limits are visible" "$OUT" "Limits:    6g memory, 3.5 CPUs"

echo ""
echo "-- unsupported-controller opt-outs --"
OUT="$(run_contributor podman HIVE_CONTAINER_MEMORY=none HIVE_CONTAINER_CPUS=none)"; RC=$?
check "recipe exits successfully with both limits omitted" "0" "$RC"
if grep -qxF -- '--memory' "$CAPTURE"; then
  fail "memory opt-out omits --memory"
else
  pass "memory opt-out omits --memory"
fi
if grep -qxF -- '--memory-swap' "$CAPTURE"; then
  fail "memory opt-out omits --memory-swap"
else
  pass "memory opt-out omits --memory-swap"
fi
if grep -qxF -- '--cpus' "$CAPTURE"; then
  fail "CPU opt-out omits --cpus"
else
  pass "CPU opt-out omits --cpus"
fi

echo ""
echo "-- runtime-confirmed startup OOM --"
OUT="$(run_contributor podman STUB_RUNNING=false STUB_EXIT=137 STUB_OOM=true)"; RC=$?
check "startup OOM exits non-zero" "1" "$RC"
contains "diagnostic identifies an OOM kill" "$OUT" "container was OOM-killed"
contains "diagnostic names the active memory limit" "$OUT" "Memory:    4g"
contains "diagnostic points to the override" "$OUT" "HIVE_CONTAINER_MEMORY"

echo ""
echo "-- exit 137 without runtime OOM evidence --"
OUT="$(run_contributor docker STUB_RUNNING=true STUB_EXIT=137 STUB_OOM=false)"; RC=$?
check "post-start exit keeps the recipe's existing status" "0" "$RC"
contains "diagnostic decodes exit 137 as SIGKILL" "$OUT" "SIGKILL (exit 137)"
contains "diagnostic points to host OOM evidence" "$OUT" "host's OOM logs"
lacks "diagnostic does not claim an unreported OOM" "$OUT" "container was OOM-killed"

echo ""
echo "-- golden: unset krun leaves the launch command byte for byte (#12199) --"
GOLDEN_DIR="$ROOT/src/deploy/testdata"
for runtime in docker podman; do
  for value in unset empty; do
    # TZ is pinned, not just unset: with TZ empty the recipe falls back to
    # /etc/localtime, whose zone differs per host, and the golden is byte
    # for byte (#25504).
    if [ "$value" = unset ]; then
      OUT="$(run_contributor "$runtime" TZ=UTC)"; RC=$?
    else
      OUT="$(run_contributor "$runtime" HIVE_CONTAINER_OCI_RUNTIME= TZ=UTC)"; RC=$?
    fi
    check "$runtime launch with krun $value succeeds" "0" "$RC"
    GOT="$(normalized_capture)"
    WANT="$(cat "$GOLDEN_DIR/contributor_run_${runtime}.golden")"
    if [ "$GOT" = "$WANT" ]; then
      pass "$runtime run argv with krun $value matches the golden"
    else
      fail "$runtime run argv with krun $value matches the golden" \
        "$(diff <(printf '%s\n' "$WANT") <(printf '%s\n' "$GOT") | head -20)"
    fi
    lacks "$runtime banner has no Isolation line with krun $value" "$OUT" "Isolation:"
    contains "$runtime attach hint is unchanged with krun $value" "$OUT" "exec -it"
  done
done

echo ""
echo "-- krun refusals start nothing (#12199) --"
OUT="$(run_krun "" codex HIVE_CONTAINER_OCI_RUNTIME=kata)"; RC=$?
check "kata exits non-zero" "1" "$RC"
contains "kata refusal names the accepted value" "$OUT" "The only accepted value is 'krun'"
contains "kata refusal explains Kata under podman" "$OUT" "Kata Containers is not supported here: it does not run under podman"
started_nothing "kata"

OUT="$(run_krun docker codex)"; RC=$?
check "krun with HIVE_CONTAINER_RUNTIME=docker exits non-zero" "1" "$RC"
contains "docker refusal gives the reason" "$OUT" "runs only under rootless podman"
started_nothing "krun with docker"

OUT="$(run_krun "" codex PATH="$NOPODMAN_BIN")"; RC=$?
check "krun without podman exits non-zero" "1" "$RC"
contains "no-podman refusal gives the reason" "$OUT" "podman is not installed"
started_nothing "krun without podman"

OUT="$(run_krun "" codex STUB_ROOTLESS=false)"; RC=$?
check "krun under rootful podman exits non-zero" "1" "$RC"
contains "rootful refusal gives the reason" "$OUT" "Rootless=false"
started_nothing "krun under rootful podman"

OUT="$(run_krun "" "codex local")"; RC=$?
check "krun with local mode exits non-zero" "1" "$RC"
contains "local refusal gives the reason" "$OUT" "cannot be combined with local mode"
started_nothing "krun with local mode"

OUT="$(run_krun "" pi)"; RC=$?
check "krun with pi exits non-zero" "1" "$RC"
contains "pi refusal names the backend and reason" "$OUT" "does not support backend 'pi'"
contains "pi refusal explains host networking" "$OUT" "host networking"
started_nothing "krun with pi"

OUT="$(run_krun "" omp)"; RC=$?
check "krun with a backend without headless entry exits non-zero" "1" "$RC"
contains "no-headless refusal names the backend" "$OUT" "no headless entry for 'omp'"
contains "no-headless refusal points at interactive mode" "$OUT" "Unset CONTRIBUTOR_MODE"
started_nothing "krun with omp"

OUT="$(run_krun "" codex STUB_UNAME_S=Darwin)"; RC=$?
check "krun on macOS exits non-zero" "1" "$RC"
contains "macOS refusal explains podman's VM" "$OUT" "already run inside a Linux VM"
started_nothing "krun on macOS"

OUT="$(run_krun "" codex HIVE_CONTAINER_CPUS=abc)"; RC=$?
check "krun with HIVE_CONTAINER_CPUS=abc exits non-zero" "1" "$RC"
contains "bad CPU value is named" "$OUT" "got 'abc'"
started_nothing "krun with HIVE_CONTAINER_CPUS=abc"

echo ""
echo "-- unknown backend or mode is refused before anything starts (#13249) --"
OUT="$(run_recipe docker krun-typo)"; RC=$?
check "unknown backend exits non-zero" "1" "$RC"
contains "unknown backend is named" "$OUT" "Unknown backend 'krun-typo'"
contains "unknown backend refusal shows the usage" "$OUT" "Usage: just contribute-hive [backend] [docker|local|krun]"
lacks "unknown backend never reaches the container's CLI check" "$OUT" "CLI not found"
started_nothing "unknown backend"

OUT="$(run_recipe docker "codex kurn")"; RC=$?
check "unknown mode exits non-zero" "1" "$RC"
contains "unknown mode is named" "$OUT" "Unknown mode 'kurn'"
contains "unknown mode refusal lists the accepted modes" "$OUT" "Accepted: docker (default), local, krun"
started_nothing "unknown mode"

OUT="$(run_recipe docker "codex docker")"; RC=$?
check "explicit docker mode still launches" "0" "$RC"

OUT="$(run_krun_mode "" "codex krun" HIVE_CONTAINER_OCI_RUNTIME=kata)"; RC=$?
check "krun mode with HIVE_CONTAINER_OCI_RUNTIME=kata exits non-zero" "1" "$RC"
contains "krun-vs-kata conflict is named" "$OUT" "mode 'krun' conflicts with HIVE_CONTAINER_OCI_RUNTIME=kata"
started_nothing "krun mode with HIVE_CONTAINER_OCI_RUNTIME=kata"

OUT="$(run_krun_mode "" "codex krun" HIVE_CONTAINER_OCI_RUNTIME=krun)"; RC=$?
check "krun mode agreeing with HIVE_CONTAINER_OCI_RUNTIME=krun launches" "0" "$RC"
check "agreeing krun mode sets the krun runtime" "krun" "$(arg_after --runtime)"

# The pre-fix error told operators to run exactly this; it must refuse, not
# drop `local` and launch a krun container.
OUT="$(run_krun_mode "" "krun local")"; RC=$?
check "krun local exits non-zero" "1" "$RC"
contains "krun local is refused as two modes" "$OUT" "'krun' and 'local' are both modes"
started_nothing "krun local"

OUT="$(run_krun_mode "" "local krun")"; RC=$?
check "local krun exits non-zero" "1" "$RC"
contains "local krun is refused as two modes" "$OUT" "'local' and 'krun' are both modes"
started_nothing "local krun"

OUT="$(run_krun_mode "" "codex krun" STUB_UNAME_S=Darwin)"; RC=$?
check "krun mode goes through the krun preflight" "1" "$RC"
contains "krun mode on macOS gets the krun refusal" "$OUT" "already run inside a Linux VM"
started_nothing "krun mode on macOS"

# Defence in depth for an image launched by hand with an unknown backend: the
# entrypoint must not suggest `just contribute-hive krun local`, since there
# is no host CLI for it to fall back to (#13249). Simulate a runner without
# usable Node to ensure admission cannot mask the unsupported-backend error.
NO_ADMISSION_BIN="$WORK/no-admission-bin"
mkdir -p "$NO_ADMISSION_BIN"
printf '%s\n' '#!/bin/sh' 'exit 127' > "$NO_ADMISSION_BIN/node"
chmod +x "$NO_ADMISSION_BIN/node"
OUT="$(cd "$ROOT" && env "${ENV_UNSET[@]}" HOME="$FAKE_HOME" PATH="$NO_ADMISSION_BIN:$STUB_BIN:/usr/bin:/bin" \
  AGENT_BACKEND=krun HIVE_HUB=wss://hive.example.test/contribute \
  HIVE_REGISTRATION_TOKEN=placeholder-registration-token \
  timeout 60 bash bin/contributor-agent.sh 2>&1)"; RC=$?
check "entrypoint with an unknown backend exits non-zero" "1" "$RC"
contains "entrypoint names the unknown backend" "$OUT" "'krun' is not a supported backend. Supported:"
lacks "entrypoint suggests no local fallback for it" "$OUT" "just contribute-hive krun local"

echo ""
echo "-- krun picks podman without changing docker-first detection (#12199) --"
OUT="$(run_krun "" codex)"; RC=$?
check "krun launch with auto-detection succeeds" "0" "$RC"
check "krun launch uses podman with docker also installed" "podman" "$(cat "$CAPTURE.engine" 2>/dev/null)"
OUT="$(run_contributor "")"; RC=$?
check "plain launch with auto-detection succeeds" "0" "$RC"
check "plain launch still prefers docker" "docker" "$(cat "$CAPTURE.engine" 2>/dev/null)"

echo ""
echo "-- krun preflight failures never start the contributor (#12199) --"
OUT="$(run_krun "" codex STUB_KRUN_INFO_RC=125)"; RC=$?
check "unresolvable krun exits non-zero" "1" "$RC"
contains "unresolvable krun is named" "$OUT" "cannot resolve the 'krun' OCI runtime"
started_nothing "unresolvable krun"

OUT="$(run_krun "" codex HIVE_KRUN_KVM_DEVICE="$WORK/missing-kvm")"; RC=$?
check "missing /dev/kvm exits non-zero" "1" "$RC"
contains "missing /dev/kvm is named" "$OUT" "cannot open $WORK/missing-kvm for reading and writing"
started_nothing "missing /dev/kvm"

# A directory cannot be opened read-write, even by root.
OUT="$(run_krun "" codex HIVE_KRUN_KVM_DEVICE="$FAKE_RUNTIME_DIR")"; RC=$?
check "unopenable /dev/kvm exits non-zero" "1" "$RC"
contains "unopenable /dev/kvm is named" "$OUT" "cannot open $FAKE_RUNTIME_DIR for reading and writing"
started_nothing "unopenable /dev/kvm"

rm -f "$CAPTURE"
OUT="$(run_krun "" codex STUB_SMOKE_FAIL=1)"; RC=$?
check "failed smoke run exits non-zero" "1" "$RC"
contains "failed smoke run is named" "$OUT" "the smoke run of"
if [ -e "$CAPTURE" ]; then fail "failed smoke run starts no contributor"; else pass "failed smoke run starts no contributor"; fi
SMOKE="$(cat "$CAPTURE.smoke" 2>/dev/null)"
for want in --rm --runtime krun --memory 1g --memory-swap --cpus 1 krun.cpus=1 krun.ram_mib=768 --entrypoint; do
  if grep -qxF -- "$want" <<<"$SMOKE"; then pass "smoke run carries $want"
  else fail "smoke run carries $want" "argv: $(tr '\n' ' ' <<<"$SMOKE")"; fi
done

OUT="$(run_krun "" codex STUB_GUEST_KERNEL=6.11.0-host)"; RC=$?
check "guest kernel equal to host exits non-zero" "1" "$RC"
contains "equal kernel is named" "$OUT" "the same as the host's"
if [ -e "$CAPTURE" ]; then fail "equal kernel starts no contributor"; else pass "equal kernel starts no contributor"; fi

OUT="$(run_krun "" codex STUB_MARKER=absent)"; RC=$?
check "absent krun marker exits non-zero" "1" "$RC"
contains "absent marker is named" "$OUT" "/.krun_config.json is absent"
if [ -e "$CAPTURE" ]; then fail "absent marker starts no contributor"; else pass "absent marker starts no contributor"; fi

echo ""
echo "-- the krun launch (#12199) --"
OUT="$(run_recipe podman codex CONTRIBUTOR_MODE=headless)"; RC=$?
check "headless podman reference launch succeeds" "0" "$RC"
REFERENCE="$(normalized_capture)"
OUT="$(run_krun "" codex)"; RC=$?
check "krun launch succeeds" "0" "$RC"
check "krun launch sets the krun runtime" "krun" "$(arg_after --runtime)"
contains "guest gets 75% of the 4g limit" "$(cat "$CAPTURE")" "krun.ram_mib=3072"
contains "vCPUs follow HIVE_CONTAINER_CPUS" "$(cat "$CAPTURE")" "krun.cpus=2"
check "krun keeps the container memory limit" "4g" "$(arg_after --memory)"
GOT="$(normalized_capture | without_krun_flags)"
if [ "$GOT" = "$REFERENCE" ]; then
  pass "krun launch otherwise matches a podman launch"
else
  fail "krun launch otherwise matches a podman launch" \
    "$(diff <(printf '%s\n' "$REFERENCE") <(printf '%s\n' "$GOT") | head -20)"
fi
contains "krun launch passes the isolation class (#12200)" "$(cat "$CAPTURE")" "HIVE_ISOLATION_CLASS=microvm-krun"
contains "krun launch passes the host kernel release (#12200)" "$(cat "$CAPTURE")" "HIVE_TEAM_KERNEL_RELEASE=6.11.0-host"
lacks "plain launch passes no isolation class (#12200)" "$REFERENCE" "HIVE_ISOLATION_CLASS"
lacks "plain launch passes no host kernel release (#12200)" "$REFERENCE" "HIVE_TEAM_KERNEL_RELEASE"
lacks "krun output has no exec attach command" "$OUT" "exec -it"
contains "krun banner has the Isolation line" "$OUT" "Isolation: microVM (krun), guest kernel 6.12.68-krun-guest, 3072 MiB guest of a 4g container limit, 2 vCPUs"
lacks "bare-metal host gets no nested warning" "$OUT" "nested krun is untested"
lacks "headless krun launch gets no TTY (#12202)" "$(cat "$CAPTURE")" "--tty"
lacks "headless krun launch keeps stdin closed (#12202)" "$(cat "$CAPTURE")" "--interactive"
contains "headless krun output still says there is nothing to attach to" "$OUT" "Attach:    none in krun mode (headless; the krun handler refuses exec)."
lacks "headless krun output has no console attach command (#12202)" "$OUT" "podman attach"
lacks "headless krun output has no detach keys (#12202)" "$OUT" "Ctrl-P Ctrl-Q"
contains "headless krun output still shows the relay logs" "$OUT" "Relay logs:"
check "headless krun recipe follows the relay logs" "logs" "$(cut -d' ' -f1 "$CAPTURE.follow" 2>/dev/null)"

OUT="$(run_krun "" codex HIVE_CONTAINER_CPUS=1.5)"; RC=$?
check "krun with 1.5 CPUs succeeds" "0" "$RC"
contains "1.5 CPUs round up to 2 vCPUs" "$(cat "$CAPTURE")" "krun.cpus=2"
check "--cpus keeps the operator's value" "1.5" "$(arg_after --cpus)"

OUT="$(run_krun "" codex HIVE_CONTAINER_CPUS=32)"; RC=$?
check "krun with 32 CPUs succeeds" "0" "$RC"
contains "32 CPUs cap at 16 vCPUs" "$(cat "$CAPTURE")" "krun.cpus=16"

OUT="$(run_krun "" codex HIVE_CONTAINER_CPUS=none HIVE_CONTAINER_MEMORY=none)"; RC=$?
check "krun with no limits succeeds" "0" "$RC"
lacks "no CPU limit sets no vCPU count" "$(cat "$CAPTURE")" "krun.cpus="
lacks "no memory limit sets no guest memory" "$(cat "$CAPTURE")" "krun.ram_mib="
contains "banner says memory falls back to krun's default" "$OUT" "krun's 1 GiB default"
contains "banner says vCPUs follow the host" "$OUT" "vCPUs follow the host's CPU count (at most 16)"

OUT="$(run_krun "" codex HIVE_CONTAINER_MEMORY=6g)"; RC=$?
check "krun with 6g succeeds" "0" "$RC"
contains "6g gives a 4608 MiB guest" "$(cat "$CAPTURE")" "krun.ram_mib=4608"

echo ""
echo "-- the krun mode argument is the env-var launch (#13249) --"
OUT="$(run_krun "" codex)"; RC=$?
check "env-var krun reference launch succeeds" "0" "$RC"
KRUN_REFERENCE="$(normalized_capture)"
for args in "codex krun" krun; do
  OUT="$(run_krun_mode "" "$args")"; RC=$?
  check "'$args' launch succeeds" "0" "$RC"
  check "'$args' launch sets the krun runtime" "krun" "$(arg_after --runtime)"
  if [ "$(normalized_capture)" = "$KRUN_REFERENCE" ]; then
    pass "'$args' run argv equals the HIVE_CONTAINER_OCI_RUNTIME=krun launch"
  else
    fail "'$args' run argv equals the HIVE_CONTAINER_OCI_RUNTIME=krun launch" \
      "$(diff <(printf '%s\n' "$KRUN_REFERENCE") <(normalized_capture) | head -20)"
  fi
  contains "'$args' banner has the Isolation line" "$OUT" "Isolation: microVM (krun)"
done

OUT="$(run_krun "" codex STUB_VIRT=kvm)"; RC=$?
check "krun on a nested host succeeds" "0" "$RC"
contains "nested host gets the warning" "$OUT" "nested krun is untested and may be unstable"
OUT="$(run_krun "" codex STUB_VIRT=unavailable)"; RC=$?
check "krun with no virt check succeeds" "0" "$RC"
lacks "unavailable virt check gives no warning" "$OUT" "nested krun is untested"

echo ""
echo "-- interactive krun mode through the VM console (#12202) --"
for mode in interactive ""; do
  OUT="$(run_krun "" codex CONTRIBUTOR_MODE="$mode")"; RC=$?
  check "krun with CONTRIBUTOR_MODE='$mode' is no longer refused" "0" "$RC"
  lacks "krun with CONTRIBUTOR_MODE='$mode' prints no headless refusal" "$OUT" "requires CONTRIBUTOR_MODE=headless"
  check "krun with CONTRIBUTOR_MODE='$mode' still runs under krun" "krun" "$(arg_after --runtime)"
  check "krun with CONTRIBUTOR_MODE='$mode' still uses podman" "podman" "$(cat "$CAPTURE.engine" 2>/dev/null)"
done
OUT="$(run_krun "" codex CONTRIBUTOR_MODE=interactive)"; RC=$?
check "interactive krun launch succeeds" "0" "$RC"
contains "interactive krun launch keeps stdin open" "$(cat "$CAPTURE")" "--interactive"
contains "interactive krun launch gets a TTY" "$(cat "$CAPTURE")" "--tty"
contains "interactive krun launch passes the isolation class" "$(cat "$CAPTURE")" "HIVE_ISOLATION_CLASS=microvm-krun"
contains "interactive krun output has the attach command" "$OUT" "podman attach hive-contributor-codex-"
contains "interactive krun output has the detach keys" "$OUT" "Ctrl-P Ctrl-Q"
lacks "interactive krun output has no exec command" "$OUT" "exec -it"
lacks "interactive krun output has no tmux attach hint" "$OUT" "tmux attach"
lacks "interactive krun output does not stream the console as relay logs" "$OUT" "Relay logs:"
check "interactive krun recipe waits on the container" "wait" "$(cut -d' ' -f1 "$CAPTURE.follow" 2>/dev/null)"
contains "interactive krun keeps the Isolation line" "$OUT" "Isolation: microVM (krun)"

OUT="$(run_krun "" omp CONTRIBUTOR_MODE=)"; RC=$?
check "interactive-only omp launches in krun mode" "0" "$RC"
check "omp in krun mode runs under krun" "krun" "$(arg_after --runtime)"
contains "omp in krun mode gets a TTY" "$(cat "$CAPTURE")" "--tty"
contains "omp in krun mode prints the attach command" "$OUT" "podman attach hive-contributor-omp-"
lacks "omp in krun mode prints no exec command" "$OUT" "exec -it"

# omp takes pi's host-networking exception only when the operator opted in
# (HIVE_OMP_HOST_NETWORK=1) and its primary model is served on this host, so
# only that omp is refused in krun; without the opt-in, or hosted, it runs.
OUT="$(run_krun "" omp CONTRIBUTOR_MODE= AGENT_MODEL=ollama/qwen3:8b HIVE_OMP_HOST_NETWORK=1)"; RC=$?
check "krun with opted-in omp on a local model exits non-zero" "1" "$RC"
contains "local-model omp refusal names the backend" "$OUT" "does not support backend 'omp' with HIVE_OMP_HOST_NETWORK=1 and a model served on this host"
contains "local-model omp refusal explains host networking" "$OUT" "omp needs host networking to reach it"
started_nothing "krun with opted-in omp on a local model"
OUT="$(run_krun "" omp CONTRIBUTOR_MODE= AGENT_MODEL=ollama/qwen3:8b)"; RC=$?
check "krun with omp on a local model but no opt-in still launches" "0" "$RC"
lacks "krun without the opt-in is not refused for networking" "$OUT" "omp needs host networking"
OUT="$(run_krun "" omp CONTRIBUTOR_MODE= AGENT_MODEL=openai-codex/gpt-5.6-luna HIVE_OMP_HOST_NETWORK=1)"; RC=$?
check "krun with omp on a hosted model still launches with the opt-in set" "0" "$RC"
lacks "krun with omp on a hosted model is not refused for networking" "$OUT" "omp needs host networking"

# Interactive krun keeps every refusal: no docker, no local, no pi.
OUT="$(run_krun docker codex CONTRIBUTOR_MODE=interactive)"; RC=$?
check "interactive krun with docker exits non-zero" "1" "$RC"
started_nothing "interactive krun with docker"
OUT="$(run_krun "" "codex local" CONTRIBUTOR_MODE=interactive)"; RC=$?
check "interactive krun with local mode exits non-zero" "1" "$RC"
started_nothing "interactive krun with local mode"
OUT="$(run_krun "" pi CONTRIBUTOR_MODE=interactive)"; RC=$?
check "interactive krun with pi exits non-zero" "1" "$RC"
started_nothing "interactive krun with pi"
OUT="$(run_krun "" codex CONTRIBUTOR_MODE=interactive STUB_ROOTLESS=false)"; RC=$?
check "interactive krun under rootful podman exits non-zero" "1" "$RC"
started_nothing "interactive krun under rootful podman"

echo ""
echo "-- krun set only in contributor.env (#12199) --"
cp "$FAKE_HOME/.config/hive/contributor.env" "$WORK/contributor.env.orig"
printf '%s\n' 'HIVE_CONTAINER_OCI_RUNTIME=krun' 'CONTRIBUTOR_MODE=headless' \
  >> "$FAKE_HOME/.config/hive/contributor.env"
OUT="$(run_recipe "" codex HIVE_KRUN_KVM_DEVICE="$FAKE_KVM" STUB_HOST_KERNEL=6.11.0-host)"; RC=$?
check "krun from contributor.env succeeds" "0" "$RC"
check "krun from contributor.env is a krun launch" "krun" "$(arg_after --runtime)"
OUT="$(run_recipe docker codex)"; RC=$?
check "krun from contributor.env with docker is refused" "1" "$RC"
started_nothing "krun from contributor.env with docker"
cp "$WORK/contributor.env.orig" "$FAKE_HOME/.config/hive/contributor.env"

echo ""
echo "-- HIVE_AGENT_ROLE reaches the contributor container --"
# The relay reads HIVE_AGENT_ROLE to ask for a spoke-agent lane. Inside the
# container contributor-agent.sh sources contributor.env without exporting
# it, so the recipe's -e list is the only way the role reaches the relay.
OUT="$(run_contributor docker HIVE_AGENT_ROLE=scanner)"; RC=$?
check "launch with an exported role succeeds" "0" "$RC"
check "an exported role is forwarded with -e" "HIVE_AGENT_ROLE=scanner" "$(env_args | grep "^HIVE_AGENT_ROLE=")"
OUT="$(run_contributor podman)"; RC=$?
check "launch with no role succeeds" "0" "$RC"
if env_args | grep -q '^HIVE_AGENT_ROLE='; then
  fail "no role means no HIVE_AGENT_ROLE argument"
else
  pass "no role means no HIVE_AGENT_ROLE argument"
fi
OUT="$(run_krun "" codex HIVE_AGENT_ROLE=quality)"; RC=$?
check "krun launch with a role succeeds" "0" "$RC"
check "krun forwards the role too" "HIVE_AGENT_ROLE=quality" "$(env_args | grep "^HIVE_AGENT_ROLE=")"
cp "$FAKE_HOME/.config/hive/contributor.env" "$WORK/contributor.env.orig"
printf '%s\n' 'HIVE_AGENT_ROLE=scanner' >> "$FAKE_HOME/.config/hive/contributor.env"
OUT="$(run_contributor docker)"; RC=$?
check "launch with the role only in contributor.env succeeds" "0" "$RC"
check "a role set only in contributor.env is forwarded" "HIVE_AGENT_ROLE=scanner" "$(env_args | grep "^HIVE_AGENT_ROLE=")"
cp "$WORK/contributor.env.orig" "$FAKE_HOME/.config/hive/contributor.env"

echo ""
echo "-- omp gets host networking only when opted in and the model is on this host --"
# Bridge networking makes "localhost" the container itself, so an omp whose
# primary model is on a host-local server (ollama) fell back to a hosted
# model. pi's --network host exception is opt-in for omp: it needs
# HIVE_OMP_HOST_NETWORK=1 AND a local primary, on both runtimes.
for runtime in docker podman; do
  OUT="$(run_recipe "$runtime" omp AGENT_MODEL=ollama/qwen3:8b)"; RC=$?
  check "$runtime: omp on a local model without the opt-in launches" "0" "$RC"
  check "$runtime: omp on a local model without the opt-in keeps bridge networking" "" "$(arg_after --network)"
  contains "$runtime: the launch says it stays bridged" "$OUT" "omp: selected model ollama/qwen3:8b is served on this host"
  contains "$runtime: the launch says how to opt in" "$OUT" "set HIVE_OMP_HOST_NETWORK=1 in contributor.env"
  lacks "$runtime: no host networking claimed without the opt-in" "$OUT" "uses host networking"
  OUT="$(run_recipe "$runtime" omp AGENT_MODEL=ollama/qwen3:8b HIVE_OMP_HOST_NETWORK=1)"; RC=$?
  check "$runtime: opted-in omp on a local model launches" "0" "$RC"
  check "$runtime: opted-in omp on a local model gets host networking" "host" "$(arg_after --network)"
  contains "$runtime: the launch says why" "$OUT" "the container uses host networking (as pi does)"
  OUT="$(run_recipe "$runtime" omp AGENT_MODEL=openai-codex/gpt-5.6-luna HIVE_OMP_HOST_NETWORK=1)"; RC=$?
  check "$runtime: omp on a hosted model launches with the opt-in set" "0" "$RC"
  check "$runtime: omp on a hosted model keeps bridge networking even opted in" "" "$(arg_after --network)"
  lacks "$runtime: no host-networking notice for a hosted model" "$OUT" "uses host networking"
  lacks "$runtime: no opt-in hint for a hosted model" "$OUT" "HIVE_OMP_HOST_NETWORK"
done
# The reported case: no AGENT_MODEL, config.yml's default on ollama and a
# hosted advisor, opted in through contributor.env (sourced like
# AGENT_MODEL). Only the primary decides, so a hosted default with a local
# advisor keeps bridge networking.
mkdir -p "$FAKE_HOME/.omp/agent"
printf '%s\n' 'modelRoles:' '  default: ollama/qwen3.6-35b-a3b-text:64k' '  advisor: openai-codex/gpt-5.6-luna' \
  > "$FAKE_HOME/.omp/agent/config.yml"
cp "$FAKE_HOME/.config/hive/contributor.env" "$WORK/contributor.env.orig"
printf '%s\n' 'HIVE_OMP_HOST_NETWORK=1' >> "$FAKE_HOME/.config/hive/contributor.env"
OUT="$(run_recipe docker omp)"; RC=$?
check "omp with a local config.yml default, opted in via contributor.env, launches" "0" "$RC"
check "omp with a local config.yml default, opted in via contributor.env, gets host networking" "host" "$(arg_after --network)"
printf '%s\n' 'modelRoles:' '  default: openai-codex/gpt-5.6-luna' '  advisor: ollama/qwen3:8b' \
  > "$FAKE_HOME/.omp/agent/config.yml"
OUT="$(run_recipe docker omp)"; RC=$?
check "omp with a hosted default and a local advisor launches" "0" "$RC"
check "omp with a hosted default and a local advisor keeps bridge networking" "" "$(arg_after --network)"
contains "the bridged launch names the model that decided" "$OUT" "omp: openai-codex/gpt-5.6-luna (the primary model) is not served on this host, so host networking was not granted and the container keeps bridge networking."
# prewalk: omp plans on the hosted primary and hands the edits to the smol
# role (prewalk.into's default), which is on ollama, so that model decides.
printf '%s\n' 'modelRoles:' '  default: openai-codex/gpt-6-luna:max' '  smol: ollama/qwen3.6-35b-a3b-text:64k' \
  '  advisor: openai-codex/gpt-6-luna:max' 'prewalk:' '  enabled: true' > "$FAKE_HOME/.omp/agent/config.yml"
OUT="$(run_recipe docker omp)"; RC=$?
check "omp with a hosted default and prewalk into a local smol role launches" "0" "$RC"
check "omp with prewalk into a local smol role gets host networking" "host" "$(arg_after --network)"
contains "the launch names the prewalk target that decided" "$OUT" "omp: selected model ollama/qwen3.6-35b-a3b-text:64k is served on this host (prewalk hands edits to it (prewalk.into @smol)"
OUT="$(run_krun "" omp CONTRIBUTOR_MODE=)"; RC=$?
check "krun refuses opted-in omp whose prewalk target is local" "1" "$RC"
contains "the krun refusal names the prewalk target" "$OUT" "ollama/qwen3.6-35b-a3b-text:64k is served on this host (prewalk hands edits to it"
cp "$WORK/contributor.env.orig" "$FAKE_HOME/.config/hive/contributor.env"
rm -rf "$FAKE_HOME/.omp"

echo ""
echo "-- the quota-guard switches reach the contributor container --"
# The relay's quota-guard banner tells the operator to set
# HIVE_CONTRIBUTOR_QUOTA_GUARD=off at launch, or to run `just contribute-quota
# …` against HIVE_CONTRIBUTOR_QUOTA_POOL_DIR. Like the role, neither reaches
# the relay unless the recipe passes it into the container.
OUT="$(run_contributor docker HIVE_CONTRIBUTOR_QUOTA_GUARD=off)"; RC=$?
check "launch with the guard off succeeds" "0" "$RC"
check "an exported guard mode is forwarded with -e" "HIVE_CONTRIBUTOR_QUOTA_GUARD=off" \
  "$(env_args | grep "^HIVE_CONTRIBUTOR_QUOTA_GUARD=")"
OUT="$(run_contributor podman)"; RC=$?
check "launch with no guard mode succeeds" "0" "$RC"
if env_args | grep -q '^HIVE_CONTRIBUTOR_QUOTA_GUARD='; then
  fail "no guard mode means no HIVE_CONTRIBUTOR_QUOTA_GUARD argument"
else
  pass "no guard mode means no HIVE_CONTRIBUTOR_QUOTA_GUARD argument"
fi
if env_args | grep -q '^HIVE_CONTRIBUTOR_QUOTA_POOL'; then
  fail "no pool dir means no quota-pool -e argument"
else
  pass "no pool dir means no quota-pool -e argument"
fi
if vol_args | grep -q 'hive-quota-pool'; then
  fail "no pool dir means no quota-pool mount"
else
  pass "no pool dir means no quota-pool mount"
fi
for runtime in docker podman; do
  OUT="$(run_contributor "$runtime" HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit \
    HIVE_CONTRIBUTOR_BUDGET_KIND=pay_per_use HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD=20)"; RC=$?
  check "$runtime: launch with unprovisioned/budget switches succeeds" "0" "$RC"
  check "$runtime: HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED is forwarded with -e" "HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit" \
    "$(env_args | grep '^HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=')"
  check "$runtime: HIVE_CONTRIBUTOR_BUDGET_KIND is forwarded with -e" "HIVE_CONTRIBUTOR_BUDGET_KIND=pay_per_use" \
    "$(env_args | grep '^HIVE_CONTRIBUTOR_BUDGET_KIND=')"
  check "$runtime: HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD is forwarded with -e" "HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD=20" \
    "$(env_args | grep '^HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD=')"
  OUT="$(run_contributor "$runtime")"; RC=$?
  check "$runtime: launch with no unprovisioned/budget switches succeeds" "0" "$RC"
  if env_args | grep -q '^HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=\|^HIVE_CONTRIBUTOR_BUDGET_'; then
    fail "$runtime: unset unprovisioned/budget switches add no -e argument"
  else
    pass "$runtime: unset unprovisioned/budget switches add no -e argument"
  fi
done
OUT="$(run_krun "" codex HIVE_CONTRIBUTOR_QUOTA_GUARD=pause)"; RC=$?
check "krun launch with a guard mode succeeds" "0" "$RC"
check "krun forwards the guard mode too" "HIVE_CONTRIBUTOR_QUOTA_GUARD=pause" \
  "$(env_args | grep "^HIVE_CONTRIBUTOR_QUOTA_GUARD=")"

# Stub projection so this exercises the actual named launcher and runtime
# argv without depending on a built hivectl or a container daemon.
INSTANCE_DIR="$FAKE_HOME/.config/hive/instances/acme-codex"
mkdir -p "$INSTANCE_DIR"
cp "$FAKE_HOME/.config/hive/contributor.env" "$INSTANCE_DIR/contributor.env"
printf '%s\n' 'HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=10' \
  'HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT=0' >> "$INSTANCE_DIR/contributor.env"
cat > "$STUB_BIN/hivectl" <<'EOF'
#!/usr/bin/env bash
[[ "$*" == "hives instance acme-codex" ]] || exit 1
printf '%s\n' "$HOME/.config/hive/instances/acme-codex"
EOF
chmod +x "$STUB_BIN/hivectl"
for runtime in docker podman; do
  OUT="$(run_launch_recipe "$runtime" contribute-hive-instance acme-codex \
    HIVECTL="$STUB_BIN/hivectl" HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=50 \
    HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT=30 \
    HIVE_CONTRIBUTOR_QUOTA_COMPLEX_MIN_REMAINING_PCT=40)"; RC=$?
  check "$runtime named launch with quota reserves succeeds" "0" "$RC"
  check "$runtime projected base reserve wins over the shell" "HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=10" \
    "$(env_args | grep '^HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=')"
  check "$runtime forwards an explicit zero short reserve" "HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT=0" \
    "$(env_args | grep '^HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT=')"
  check "$runtime forwards the shell's weekly reserve when no value is projected" \
    "HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT=30" \
    "$(env_args | grep '^HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT=')"
  check "$runtime forwards launch-time complexity reserves" "HIVE_CONTRIBUTOR_QUOTA_COMPLEX_MIN_REMAINING_PCT=40" \
    "$(env_args | grep '^HIVE_CONTRIBUTOR_QUOTA_COMPLEX_MIN_REMAINING_PCT=')"
done

# A Bob relay saves no model. The one this shell exports for another backend
# must not reach the relay, which would report it to the hub as Bob's; a saved
# model, and the shell's model for a backend override, still do.
cp "$INSTANCE_DIR/contributor.env" "$WORK/instance.env.orig"
grep -v '^AGENT_\(BACKEND\|MODEL\)=' "$WORK/instance.env.orig" > "$INSTANCE_DIR/contributor.env"
echo 'AGENT_BACKEND=bob' >> "$INSTANCE_DIR/contributor.env"
OUT="$(run_launch_recipe podman contribute-hive-instance acme-codex \
  HIVECTL="$STUB_BIN/hivectl" BOB_API_KEY=bob-fixture AGENT_MODEL=shell-model)"; RC=$?
check "named bob launch without a model succeeds" "0" "$RC"
check "a bob relay without a model ignores the shell's model" "" "$(env_args | grep '^AGENT_MODEL=')"
OUT="$(run_launch_recipe podman contribute-hive-instance "acme-codex codex" \
  HIVECTL="$STUB_BIN/hivectl" AGENT_MODEL=shell-model)"; RC=$?
check "named bob launch with a codex override succeeds" "0" "$RC"
check "a backend override keeps the shell's model" "AGENT_MODEL=shell-model" "$(env_args | grep '^AGENT_MODEL=')"
echo 'AGENT_MODEL=bob-saved' >> "$INSTANCE_DIR/contributor.env"
OUT="$(run_launch_recipe podman contribute-hive-instance acme-codex \
  HIVECTL="$STUB_BIN/hivectl" BOB_API_KEY=bob-fixture AGENT_MODEL=shell-model)"; RC=$?
check "named bob launch with a saved model succeeds" "0" "$RC"
check "a bob relay's saved model wins over the shell" "AGENT_MODEL=bob-saved" "$(env_args | grep '^AGENT_MODEL=')"
cp "$WORK/instance.env.orig" "$INSTANCE_DIR/contributor.env"

# The pool directory is shared state, not a setting: the host's
# `just contribute-quota` writes overrides into it and the relay reads them,
# so the host directory is mounted and the relay is pointed at the mount.
POOL_HOST="$WORK/quota pool"
for runtime in docker podman; do
  rm -rf "$POOL_HOST"
  OUT="$(run_contributor "$runtime" HIVE_CONTRIBUTOR_QUOTA_POOL_DIR="$POOL_HOST")"; RC=$?
  check "$runtime launch with a pool dir succeeds" "0" "$RC"
  if [ "$runtime" = podman ]; then suffix=":z"; else suffix=""; fi
  check "$runtime mounts the host pool dir" "$POOL_HOST:/home/dev/.hive-quota-pool$suffix" \
    "$(vol_args | grep ':/home/dev/.hive-quota-pool')"
  check "$runtime points the relay at the mounted pool dir" \
    "HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=/home/dev/.hive-quota-pool" \
    "$(env_args | grep "^HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=")"
  if [ -d "$POOL_HOST" ]; then pass "$runtime creates the host pool dir before mounting it"
  else fail "$runtime creates the host pool dir before mounting it"; fi
done
OUT="$(run_krun "" codex HIVE_CONTRIBUTOR_QUOTA_POOL_DIR="$POOL_HOST")"; RC=$?
check "krun launch with a pool dir succeeds" "0" "$RC"
check "krun mounts the host pool dir like podman" "$POOL_HOST:/home/dev/.hive-quota-pool:z" \
  "$(vol_args | grep ':/home/dev/.hive-quota-pool')"
check "krun points the relay at the mounted pool dir" \
  "HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=/home/dev/.hive-quota-pool" \
  "$(env_args | grep "^HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=")"
# A relative path would be a named volume to docker, not the host directory.
# Recipes run in the checkout, so that is where a relative path resolves.
OUT="$(run_contributor docker HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=rel-pool)"; RC=$?
check "launch with a relative pool dir succeeds" "0" "$RC"
check "a relative pool dir is mounted by its absolute path" \
  "$(cd "$ROOT" && pwd -P)/rel-pool:/home/dev/.hive-quota-pool" "$(vol_args | grep ':/home/dev/.hive-quota-pool')"
rmdir "$ROOT/rel-pool" 2>/dev/null || true
# The account is part of the pool key, so the relay needs the host's value.
# It is passed by name, so the value stays out of the runtime argv.
OUT="$(run_contributor docker HIVE_CONTRIBUTOR_QUOTA_POOL_DIR="$POOL_HOST" \
  HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT=account-fixture)"; RC=$?
check "launch with a pool account succeeds" "0" "$RC"
check "the pool account is forwarded by name" "HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT" \
  "$(env_args | grep "^HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT")"
lacks "the pool account value is not in the runtime argv" "$(cat "$CAPTURE")" "account-fixture"
cp "$FAKE_HOME/.config/hive/contributor.env" "$WORK/contributor.env.orig"
printf '%s\n' 'HIVE_CONTRIBUTOR_QUOTA_GUARD=off' "HIVE_CONTRIBUTOR_QUOTA_POOL_DIR='$POOL_HOST'" \
  >> "$FAKE_HOME/.config/hive/contributor.env"
OUT="$(run_contributor docker)"; RC=$?
check "launch with the switches only in contributor.env succeeds" "0" "$RC"
check "a guard mode set only in contributor.env is forwarded" "HIVE_CONTRIBUTOR_QUOTA_GUARD=off" \
  "$(env_args | grep "^HIVE_CONTRIBUTOR_QUOTA_GUARD=")"
check "a pool dir set only in contributor.env is mounted" "$POOL_HOST:/home/dev/.hive-quota-pool" \
  "$(vol_args | grep ':/home/dev/.hive-quota-pool')"

# The host side of the command path: `just contribute-quota` must see the
# same pool dir and backend as the relay. contributor.env has no `export`
# lines, so the recipe has to export what it sources.
want_key="$(cd "$ROOT" && node -e 'process.stdout.write(require("./bin/lib/quota-pool-store.js").derivePoolKey({ backend: "codex" }))')"
OUT="$(cd "$ROOT" && env "${ENV_UNSET[@]}" -u AGENT_BACKEND HOME="$FAKE_HOME" just contribute-quota status 2>&1)"; RC=$?
check "contribute-quota finds the pool dir in contributor.env" "0" "$RC"
contains "contribute-quota keys the pool like the codex relay" "$OUT" "\"pool_key\": \"$want_key\""
cp "$WORK/contributor.env.orig" "$FAKE_HOME/.config/hive/contributor.env"

echo ""
echo "-- krun stop diagnostics (#12199) --"
OUT="$(run_krun "" codex STUB_RUNNING=false STUB_EXIT=137 STUB_OOM=true)"; RC=$?
check "krun startup OOM exits non-zero" "1" "$RC"
contains "krun OOM names VM memory" "$OUT" "VM memory"
OUT="$(run_krun "" codex STUB_RUNNING=true STUB_EXIT=137 STUB_OOM=false)"; RC=$?
check "krun exit 137 keeps the recipe's status" "0" "$RC"
contains "krun exit 137 is reported as a stop" "$OUT" "stopped (exit 137)"
lacks "krun exit 137 does not blame VM memory" "$OUT" "VM memory"
lacks "krun exit 137 does not claim an OOM kill" "$OUT" "OOM-killed"

echo ""
echo "-- contribute-stop removes krun contributors (#12199) --"
PID_RECORD="$FAKE_HOME/.config/hive/contributor-relay.pid"
printf '%s\n' '{"container_runtime":"podman","container_name":"hive-contributor-codex-aaaaaaaa"}' > "$PID_RECORD"
rm -f "$CAPTURE.rm"
OUT="$(
  cd "$ROOT" && env "${ENV_UNSET[@]}" HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" \
    RUNTIME_CAPTURE="$CAPTURE" \
    STUB_PS_RUNNING="hive-contributor-codex-aaaaaaaa" \
    STUB_PS_ALL="hive-contributor-codex-aaaaaaaa hive-contributor-codex-bbbbbbbb hive-contributor-codex-cccccccc" \
    STUB_KRUN_NAMES="hive-contributor-codex-aaaaaaaa hive-contributor-codex-bbbbbbbb" \
    just contribute-stop 2>&1
)"; RC=$?
check "contribute-stop succeeds" "0" "$RC"
REMOVED="$(cat "$CAPTURE.rm" 2>/dev/null)"
contains "running krun contributor is removed" "$REMOVED" "podman -f hive-contributor-codex-aaaaaaaa"
contains "stopped krun contributor is removed" "$REMOVED" "podman -f hive-contributor-codex-bbbbbbbb"
lacks "non-krun contributor is left alone" "$REMOVED" "cccccccc"
if [ -e "$PID_RECORD" ]; then fail "relay PID record is deleted"; else pass "relay PID record is deleted"; fi

printf '%s\n' '{"pid":4242}' > "$PID_RECORD"
rm -f "$CAPTURE.rm"
OUT="$(
  cd "$ROOT" && env "${ENV_UNSET[@]}" HOME="$FAKE_HOME" PATH="$STUB_BIN:$PATH" \
    RUNTIME_CAPTURE="$CAPTURE" \
    STUB_PS_ALL="hive-contributor-codex-cccccccc" \
    just contribute-stop 2>&1
)"; RC=$?
check "contribute-stop without krun succeeds" "0" "$RC"
check "contribute-stop without krun removes nothing" "" "$(cat "$CAPTURE.rm" 2>/dev/null)"
if [ -e "$PID_RECORD" ]; then pass "PID record kept without krun"; else fail "PID record kept without krun"; fi
rm -f "$PID_RECORD"

echo ""
echo "-- Codex config staging --"
mkdir -p "$FAKE_HOME/.codex" "$WORK/custom-codex"
printf '%s\n' 'default-auth-fixture' > "$FAKE_HOME/.codex/auth.json"
printf '%s\n' 'custom-auth-fixture' > "$WORK/custom-codex/auth.json"
for runtime in docker podman; do
  rm -f "$CAPTURE.auth"
  OUT="$(run_contributor "$runtime")"; RC=$?
  check "$runtime default config launch succeeds" "0" "$RC"
  check "$runtime stages ~/.codex when CODEX_HOME is unset" \
    "default-auth-fixture" "$(cat "$CAPTURE.auth" 2>/dev/null)"

  rm -f "$CAPTURE.auth"
  OUT="$(run_contributor "$runtime" CODEX_HOME="$WORK/custom-codex")"; RC=$?
  check "$runtime custom config launch succeeds" "0" "$RC"
  check "$runtime stages CODEX_HOME instead of ~/.codex" \
    "custom-auth-fixture" "$(cat "$CAPTURE.auth" 2>/dev/null)"
done

echo ""
echo "-- a stored GitHub sign-in replaces ~/.config/gh (#24539) --"
mkdir -p "$FAKE_HOME/.config/hive/gh"
printf '%s\n' 'github.com:' '    oauth_token: placeholder-signin-token' '    user: octocat' \
  > "$FAKE_HOME/.config/hive/gh/hosts.yml"
chmod 600 "$FAKE_HOME/.config/hive/gh/hosts.yml"
for runtime in docker podman; do
  OUT="$(run_contributor "$runtime")"; RC=$?
  check "$runtime launch with a stored sign-in succeeds" "0" "$RC"
  GOT="$(normalized_capture)"
  lacks "$runtime does not mount the host's ~/.config/gh" "$GOT" "<WORK>/home/.config/gh:"
  for target in /home/dev/.config/gh /home/dev/.config/hive/gh; do
    if printf '%s\n' "$GOT" | grep -Eq "^<WORK>/tmp/hive-gh-stage\.[A-Za-z0-9]{6}:${target}:ro(,Z)?\$"; then
      pass "$runtime mounts the staged sign-in read-only at $target"
    else
      fail "$runtime mounts the staged sign-in read-only at $target" "$(grep -n 'gh' <<<"$GOT")"
    fi
  done
done
rm -rf "$FAKE_HOME/.config/hive/gh"

hive_test_report
