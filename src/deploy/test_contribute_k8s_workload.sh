#!/usr/bin/env bash
# Tests the `just contribute-k8s` contributor WORKLOAD generation (#2549).
#
# Before #2549 the recipe emitted only Namespace + ConfigMap + Secret and
# nothing ran. It now ALSO emits a Deployment that runs the relay HEADLESS
# (#2660) — a headless pod has no TTY, so it MUST set CONTRIBUTOR_MODE=headless
# or the interactive tmux path stalls forever. This executes the real recipe
# against a synthetic contributor.env and asserts the workload it produces,
# rather than grepping the Justfile, so a regression fails the PR.
#
# Run: bash src/deploy/test_contribute_k8s_workload.sh
set -euo pipefail

PASS=0
FAIL=0

# Shared skip discipline (#5388): hive_test_skip is permissive by default and
# FATAL under HIVE_TEST_REQUIRE_BEHAVIOURAL=1, so a lane whose runner GUARANTEES
# the precondition below turns a silent skip into a red build.
# shellcheck source=src/deploy/test_lib.sh
. "$(cd "$(dirname "$0")" && pwd)/test_lib.sh"

check() {
  local label="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label"
    echo "        want: '$want'"
    echo "        got:  '$got'"
    FAIL=$((FAIL + 1))
  fi
}

contains() {
  local label="$1" haystack="$2" needle="$3"
  # Bash substring match: `printf | grep -q` races on large haystacks (grep
  # exits on the first match, printf gets EPIPE, pipefail flips a real match
  # into a spurious FAIL).
  if [[ "$haystack" == *"$needle"* ]]; then
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $label (missing: '$needle')"
    FAIL=$((FAIL + 1))
  fi
}

# Locate the repo root (this script lives in src/deploy/) and require `just`.
REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
if ! command -v just >/dev/null 2>&1; then
  hive_test_skip "'just' not installed; cannot exercise the recipe"
  hive_test_report; exit $?
fi

echo "=== contribute-k8s workload generation tests ==="

# Synthetic contributor config under a throwaway HOME (config_dir is
# $HOME/.config/hive). Placeholder token values only — never a real credential.
FAKE_HOME="$(mktemp -d)"
trap 'rm -rf "$FAKE_HOME"' EXIT
mkdir -p "$FAKE_HOME/.config/hive"
cat > "$FAKE_HOME/.config/hive/contributor.env" <<'EOF'
HIVE_HUB=wss://hive.example.io:3001/contribute
CONTRIBUTOR_ID=c-test01
CONTRIBUTOR_USERNAME=testuser
AGENT_BACKEND=claude
HIVE_REGISTRATION_TOKEN=placeholder-reg-token
EOF
cat > "$FAKE_HOME/.config/hive/gh-auth.env" <<'EOF'
GH_TOKEN=placeholder-gh-token
EOF
# A logged-in Claude credential file (#5103): the generator refuses to emit a
# claude workload without one (or ANTHROPIC_API_KEY), so the happy path seeds
# a placeholder. Never a real credential.
mkdir -p "$FAKE_HOME/.claude"
printf '%s' '{"claudeAiOauth":{"accessToken":"placeholder-claude-oauth","refreshToken":"placeholder-claude-refresh"}}' \
  > "$FAKE_HOME/.claude/.credentials.json"

# ── Supported backend (claude): full workload on stdout ──
OUT="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" just contribute-k8s hive-contributor 2>/dev/null)"

contains "emits a Deployment"                 "$OUT" "kind: Deployment"
contains "workload runs headless (#2660)"     "$OUT" "CONTRIBUTOR_MODE: \"headless\""
contains "status file env for the probe"      "$OUT" "HIVE_HEADLESS_STATUS_FILE:"
contains "uses the published contributor image" "$OUT" "image: ghcr.io/hivecommons/hive-contributor:candidate"
contains "wires the ConfigMap via envFrom"    "$OUT" "configMapRef:"
contains "wires the Secret via secretRef"     "$OUT" "secretRef:"
contains "has a readiness probe"              "$OUT" "readinessProbe:"
contains "has a liveness probe"               "$OUT" "livenessProbe:"
contains "probe reads the status file"        "$OUT" "contributor-headless-status.json"
contains "requests realistic memory"          "$OUT" "memory: \"1Gi\""
contains "limits memory to the shared ceiling" "$OUT" "memory: \"4Gi\""
contains "requests half a CPU"                 "$OUT" "cpu: \"500m\""
contains "limits CPU to the shared ceiling"    "$OUT" "cpu: \"2\""
contains "single replica"                     "$OUT" "replicas: 1"
contains "interim credential note defers to #2537" "$OUT" "#2537"

# HIVE_K8S_RUNTIME_CLASS is optional: absent by default, emitted when set.
if printf '%s' "$OUT" | grep -q "runtimeClassName"; then
  echo "  FAIL: runtimeClassName emitted without HIVE_K8S_RUNTIME_CLASS"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: no runtimeClassName when HIVE_K8S_RUNTIME_CLASS is unset"
  PASS=$((PASS + 1))
fi
RC_OUT="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_RUNTIME_CLASS=gvisor just contribute-k8s hive-contributor 2>/dev/null)"
contains "HIVE_K8S_RUNTIME_CLASS sets runtimeClassName" "$RC_OUT" "      runtimeClassName: gvisor"

# Golden (#12227): the full unset YAML is pinned byte for byte, and an empty
# value must be indistinguishable from unset. Files, not $(...), so trailing
# newlines are compared too.
GOLDEN="$REPO_ROOT/src/deploy/testdata/contribute_k8s_unset.golden"
(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" just contribute-k8s hive-contributor 2>/dev/null) > "$FAKE_HOME/unset.yaml"
(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_RUNTIME_CLASS="" just contribute-k8s hive-contributor 2>/dev/null) > "$FAKE_HOME/empty.yaml"
for value in unset empty; do
  if cmp -s "$GOLDEN" "$FAKE_HOME/$value.yaml"; then
    echo "  PASS: HIVE_K8S_RUNTIME_CLASS $value output matches the golden byte for byte"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: HIVE_K8S_RUNTIME_CLASS $value output differs from the golden"
    diff "$GOLDEN" "$FAKE_HOME/$value.yaml" | head -20 || true
    FAIL=$((FAIL + 1))
  fi
done

# Invalid names are refused: nonzero exit, a message on stderr, NO YAML on stdout.
for bad in Kata_QEMU -kata kata- a..b a-.b a.-b "kata qemu" "$(printf 'a%.0s' $(seq 1 254))"; do
  set +e
  (cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_RUNTIME_CLASS="$bad" just contribute-k8s hive-contributor >"$FAKE_HOME/bad.out" 2>"$FAKE_HOME/bad.err")
  BAD_RC=$?
  set -e
  if [ "$BAD_RC" -ne 0 ] && [ ! -s "$FAKE_HOME/bad.out" ]; then
    echo "  PASS: invalid HIVE_K8S_RUNTIME_CLASS '${bad:0:20}' refused with empty stdout"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: invalid HIVE_K8S_RUNTIME_CLASS '${bad:0:20}' (exit $BAD_RC, stdout $(wc -c < "$FAKE_HOME/bad.out") bytes)"
    FAIL=$((FAIL + 1))
  fi
done
contains "refusal names the variable" "$(cat "$FAKE_HOME/bad.err")" "HIVE_K8S_RUNTIME_CLASS"
for good in kata-qemu kata-clh gvisor kata.v2 a; do
  GOOD_OUT="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_RUNTIME_CLASS="$good" just contribute-k8s hive-contributor 2>/dev/null)"
  contains "valid name '$good' is emitted" "$GOOD_OUT" "      runtimeClassName: $good"
done

# ── Isolation option (opt-in, src/docs/clanker-isolation.md) ──
# HIVE_K8S_ISOLATION is off by default: the golden above pins that the unset
# manifest did not change by a byte. These pin what "hardened" adds.
absent() {
  local label="$1" haystack="$2" needle="$3"
  if [[ "$haystack" == *"$needle"* ]]; then
    echo "  FAIL: $label (found: '$needle')"
    FAIL=$((FAIL + 1))
  else
    echo "  PASS: $label"
    PASS=$((PASS + 1))
  fi
}
for needle in "kind: NetworkPolicy" "securityContext:" "automountServiceAccountToken" "readOnlyRootFilesystem" "volumeMounts:"; do
  absent "default manifest has no '$needle'" "$OUT" "$needle"
done
ISO_OUT="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened HIVE_K8S_RUNTIME_CLASS=gvisor just contribute-k8s hive-contributor 2>"$FAKE_HOME/iso.err")"
contains "hardened: sandbox runtime on the pod"       "$ISO_OUT" "      runtimeClassName: gvisor"
contains "hardened: no service-account token"         "$ISO_OUT" "      automountServiceAccountToken: false"
contains "hardened: no service environment variables" "$ISO_OUT" "      enableServiceLinks: false"
contains "hardened: runs as non-root"                 "$ISO_OUT" "        runAsNonRoot: true"
contains "hardened: runs as the image's user"         "$ISO_OUT" "        runAsUser: 1000"
contains "hardened: default seccomp profile"          "$ISO_OUT" "          type: RuntimeDefault"
contains "hardened: no privilege escalation"          "$ISO_OUT" "            allowPrivilegeEscalation: false"
contains "hardened: read-only root filesystem"        "$ISO_OUT" "            readOnlyRootFilesystem: true"
contains "hardened: every capability dropped"         "$ISO_OUT" "                - ALL"
contains "hardened: writable home on a scratch volume" "$ISO_OUT" "              mountPath: /home/dev"
contains "hardened: resource limits kept"             "$ISO_OUT" "memory: \"4Gi\""
contains "hardened: emits a NetworkPolicy"            "$ISO_OUT" "kind: NetworkPolicy"
contains "hardened: policy denies inbound"            "$ISO_OUT" "  ingress: []"
contains "hardened: policy allows the hive's port"    "$ISO_OUT" "          port: 3001"
contains "hardened: policy allows https"              "$ISO_OUT" "          port: 443"
contains "hardened: policy blocks the metadata range" "$ISO_OUT" "              - 169.254.0.0/16"
contains "hardened: policy blocks private ranges"     "$ISO_OUT" "              - 10.0.0.0/8"
contains "hardened: says what the address rule is not" "$(cat "$FAKE_HOME/iso.err")" "A NetworkPolicy cannot name hosts"
CIDR_OUT="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened HIVE_K8S_EGRESS_CIDRS="203.0.113.7/32, 198.51.100.0/24" HIVE_K8S_READONLY_ROOT=0 just contribute-k8s hive-contributor 2>"$FAKE_HOME/cidr.err")"
contains "explicit CIDRs are the only destinations"   "$CIDR_OUT" "            cidr: \"203.0.113.7/32\""
contains "second explicit CIDR is emitted"            "$CIDR_OUT" "            cidr: \"198.51.100.0/24\""
absent   "explicit CIDRs replace the public fallback" "$CIDR_OUT" "0.0.0.0/0"
absent   "HIVE_K8S_READONLY_ROOT=0 drops only the read-only root" "$CIDR_OUT" "readOnlyRootFilesystem"
contains "HIVE_K8S_READONLY_ROOT=0 keeps the capability drop" "$CIDR_OUT" "                - ALL"
contains "no runtime class: says the kernel is shared" "$(cat "$FAKE_HOME/cidr.err")" "shares the node's kernel"

# ── Host-name egress policy (opt-in, #26332): HIVE_K8S_EGRESS_FQDN_POLICY ──
# Off by default: the hardened outputs above carry no CiliumNetworkPolicy.
# On: the destinations are NAMED (a Cilium FQDN policy), the standard
# NetworkPolicy keeps DNS and drops its address rule entirely, and the extra
# hosts an operator names are carried too.
for needle in "kind: CiliumNetworkPolicy" "toFQDNs"; do
  absent "hardened without the knob has no '$needle'" "$ISO_OUT" "$needle"
done
FQDN_OUT="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY=cilium HIVE_K8S_EGRESS_FQDN_HOSTS=proxy.example.org \
  just contribute-k8s hive-contributor 2>"$FAKE_HOME/fqdn.err")"
contains "fqdn: emits a CiliumNetworkPolicy"                "$FQDN_OUT" "kind: CiliumNetworkPolicy"
contains "fqdn: names the hive host"                        "$FQDN_OUT" 'matchName: "hive.example.io"'
contains "fqdn: names the claude backend's default model host" "$FQDN_OUT" 'matchName: "api.anthropic.com"'
contains "fqdn: names GitHub"                               "$FQDN_OUT" 'matchName: "api.github.com"'
contains "fqdn: carries an operator-named host"             "$FQDN_OUT" 'matchName: "proxy.example.org"'
contains "fqdn: Cilium DNS rule lists the named hosts"      "$FQDN_OUT" 'matchPattern: "api.github.com"'
contains "fqdn: keeps cluster DNS"                          "$FQDN_OUT" "kubernetes.io/metadata.name"
absent   "fqdn: manifest does not say DNS is limited to the listed names" "$FQDN_OUT" "listed names only"
absent   "fqdn: DNS rule comment does not say names-only"                 "$FQDN_OUT" "names below only"
contains "fqdn: manifest says the DNS name list is not a limit"           "$FQDN_OUT" "is not a limit on DNS lookups"
contains "fqdn: keeps the hive's port"                      "$FQDN_OUT" 'port: "3001"'
absent   "fqdn: no public-address fallback in the standard policy" "$FQDN_OUT" "0.0.0.0/0"
absent   "fqdn: no private-range block list either"         "$FQDN_OUT" "169.254.0.0/16"
contains "fqdn: says it needs Cilium"                       "$(cat "$FAKE_HOME/fqdn.err")" "Cilium"
contains "fqdn: says egress fails closed without Cilium"    "$(cat "$FAKE_HOME/fqdn.err")" "fails closed"

# A comma-separated HIVE_HUB (multi-hub, bin/contributor-relay.js) must name
# EVERY hub's host: with the knob on, the standard policy carries no address
# rule, so a hub the FQDN policy does not name is a hub the pod cannot reach,
# silently.
FQDN_MULTI_HOME="$(mktemp -d)"
mkdir -p "$FQDN_MULTI_HOME/.config/hive" "$FQDN_MULTI_HOME/.claude"
sed 's|^HIVE_HUB=.*|HIVE_HUB=wss://hive.example.io:3001/contribute,wss://second.example.org/contribute|' \
  "$FAKE_HOME/.config/hive/contributor.env" > "$FQDN_MULTI_HOME/.config/hive/contributor.env"
cp "$FAKE_HOME/.config/hive/gh-auth.env" "$FQDN_MULTI_HOME/.config/hive/"
printf '%s' '{"claudeAiOauth":{"accessToken":"placeholder-claude-oauth","refreshToken":"placeholder-claude-refresh"}}' \
  > "$FQDN_MULTI_HOME/.claude/.credentials.json"
FQDN_MULTI_OUT="$(cd "$REPO_ROOT" && HOME="$FQDN_MULTI_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY=cilium just contribute-k8s hive-contributor 2>"$FQDN_MULTI_HOME/err")"
contains "fqdn: names the first hub of a comma-separated HIVE_HUB"  "$FQDN_MULTI_OUT" 'matchName: "hive.example.io"'
contains "fqdn: names the second hub of a comma-separated HIVE_HUB" "$FQDN_MULTI_OUT" 'matchName: "second.example.org"'
rm -rf "$FQDN_MULTI_HOME"

# Without HIVE_HUB the relay dials the default public hive, so that host is
# what the FQDN policy must name: a policy with no hive host at all blocks
# the pod's first dial while the manifest looks fine.
FQDN_NOHUB_HOME="$(mktemp -d)"
mkdir -p "$FQDN_NOHUB_HOME/.config/hive" "$FQDN_NOHUB_HOME/.claude"
grep -v '^HIVE_HUB=' "$FAKE_HOME/.config/hive/contributor.env" > "$FQDN_NOHUB_HOME/.config/hive/contributor.env"
cp "$FAKE_HOME/.config/hive/gh-auth.env" "$FQDN_NOHUB_HOME/.config/hive/"
printf '%s' '{"claudeAiOauth":{"accessToken":"placeholder-claude-oauth","refreshToken":"placeholder-claude-refresh"}}' \
  > "$FQDN_NOHUB_HOME/.claude/.credentials.json"
FQDN_NOHUB_OUT="$(cd "$REPO_ROOT" && HOME="$FQDN_NOHUB_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY=cilium just contribute-k8s hive-contributor 2>"$FQDN_NOHUB_HOME/err")"
contains "fqdn: names the default public hive when HIVE_HUB is unset" "$FQDN_NOHUB_OUT" 'matchName: "hive.hivecommons.dev"'
rm -rf "$FQDN_NOHUB_HOME"

# A HIVE_HUB the generator cannot read a host from is refused, not silently
# dropped: the relay would dial a hub the policy does not name.
FQDN_BADHUB_HOME="$(mktemp -d)"
mkdir -p "$FQDN_BADHUB_HOME/.config/hive" "$FQDN_BADHUB_HOME/.claude"
sed 's|^HIVE_HUB=.*|HIVE_HUB=hive.example.io:3001|' \
  "$FAKE_HOME/.config/hive/contributor.env" > "$FQDN_BADHUB_HOME/.config/hive/contributor.env"
cp "$FAKE_HOME/.config/hive/gh-auth.env" "$FQDN_BADHUB_HOME/.config/hive/"
printf '%s' '{"claudeAiOauth":{"accessToken":"placeholder-claude-oauth","refreshToken":"placeholder-claude-refresh"}}' \
  > "$FQDN_BADHUB_HOME/.claude/.credentials.json"
if (cd "$REPO_ROOT" && HOME="$FQDN_BADHUB_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY=cilium just contribute-k8s hive-contributor >"$FQDN_BADHUB_HOME/out" 2>"$FQDN_BADHUB_HOME/err"); then
  echo "  FAIL: FQDN policy accepted a HIVE_HUB it cannot name"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: FQDN policy refuses a HIVE_HUB it cannot name"
  PASS=$((PASS + 1))
fi
contains "refusal names HIVE_HUB" "$(cat "$FQDN_BADHUB_HOME/err")" "HIVE_HUB"
rm -rf "$FQDN_BADHUB_HOME"

# One schemeless entry in a comma-separated HIVE_HUB must refuse the whole
# generation too, not name the readable hubs and drop it: the relay dials
# every hub in the list, so the dropped hub is a hub the pod cannot reach,
# silently — the same outcome the all-schemeless refusal above exists to
# prevent (review note on #26359).
FQDN_MIXEDHUB_HOME="$(mktemp -d)"
mkdir -p "$FQDN_MIXEDHUB_HOME/.config/hive" "$FQDN_MIXEDHUB_HOME/.claude"
sed 's|^HIVE_HUB=.*|HIVE_HUB=wss://hive.example.io:3001/contribute,second.example.org:3001|' \
  "$FAKE_HOME/.config/hive/contributor.env" > "$FQDN_MIXEDHUB_HOME/.config/hive/contributor.env"
cp "$FAKE_HOME/.config/hive/gh-auth.env" "$FQDN_MIXEDHUB_HOME/.config/hive/"
printf '%s' '{"claudeAiOauth":{"accessToken":"placeholder-claude-oauth","refreshToken":"placeholder-claude-refresh"}}' \
  > "$FQDN_MIXEDHUB_HOME/.claude/.credentials.json"
if (cd "$REPO_ROOT" && HOME="$FQDN_MIXEDHUB_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY=cilium just contribute-k8s hive-contributor >"$FQDN_MIXEDHUB_HOME/out" 2>"$FQDN_MIXEDHUB_HOME/err"); then
  echo "  FAIL: FQDN policy accepted a HIVE_HUB with a schemeless entry"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: FQDN policy refuses a HIVE_HUB with a schemeless entry"
  PASS=$((PASS + 1))
fi
contains "refusal names the schemeless hub entry" "$(cat "$FQDN_MIXEDHUB_HOME/err")" "second.example.org:3001"
rm -rf "$FQDN_MIXEDHUB_HOME"

# An empty value is indistinguishable from unset.
FQDN_EMPTY="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY="" just contribute-k8s hive-contributor 2>/dev/null)"
absent "fqdn: empty knob emits no CiliumNetworkPolicy" "$FQDN_EMPTY" "kind: CiliumNetworkPolicy"
contains "fqdn: empty knob keeps the address fallback" "$FQDN_EMPTY" "0.0.0.0/0"
for bad_env in "HIVE_K8S_ISOLATION=strict" "HIVE_K8S_ISOLATION=hardened HIVE_K8S_EGRESS_CIDRS=github.com" \
  "HIVE_K8S_ISOLATION=hardened HIVE_K8S_EGRESS_CIDRS=10.0.0.0/33" "HIVE_K8S_ISOLATION=hardened HIVE_K8S_READONLY_ROOT=yes" \
  "HIVE_K8S_ISOLATION=hardened HIVE_K8S_DNS_NAMESPACE=Kube_System" \
  "HIVE_K8S_ISOLATION=hardened HIVE_K8S_EGRESS_FQDN_POLICY=weave" \
  "HIVE_K8S_ISOLATION=hardened HIVE_K8S_EGRESS_FQDN_POLICY=cilium HIVE_K8S_EGRESS_CIDRS=203.0.113.0/24"; do
  set +e
  # shellcheck disable=SC2086
  (cd "$REPO_ROOT" && env HOME="$FAKE_HOME" ANTHROPIC_API_KEY="" $bad_env just contribute-k8s hive-contributor >"$FAKE_HOME/bad.out" 2>"$FAKE_HOME/bad.err")
  BAD_RC=$?
  set -e
  if [ "$BAD_RC" -ne 0 ] && [ ! -s "$FAKE_HOME/bad.out" ]; then
    echo "  PASS: '$bad_env' refused with empty stdout"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: '$bad_env' (exit $BAD_RC, stdout $(wc -c < "$FAKE_HOME/bad.out") bytes)"
    FAIL=$((FAIL + 1))
  fi
done
# An address-literal hive cannot be NAMED by an FQDN rule: the generator
# refuses and points at HIVE_K8S_EGRESS_CIDRS instead of silently widening.
FQDN_LIT_HOME="$(mktemp -d)"
mkdir -p "$FQDN_LIT_HOME/.config/hive" "$FQDN_LIT_HOME/.claude"
sed 's|^HIVE_HUB=.*|HIVE_HUB=wss://203.0.113.7:3001/contribute|' \
  "$FAKE_HOME/.config/hive/contributor.env" > "$FQDN_LIT_HOME/.config/hive/contributor.env"
cp "$FAKE_HOME/.config/hive/gh-auth.env" "$FQDN_LIT_HOME/.config/hive/"
printf '%s' '{"claudeAiOauth":{"accessToken":"placeholder-claude-oauth","refreshToken":"placeholder-claude-refresh"}}' \
  > "$FQDN_LIT_HOME/.claude/.credentials.json"
if (cd "$REPO_ROOT" && HOME="$FQDN_LIT_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY=cilium just contribute-k8s hive-contributor >"$FQDN_LIT_HOME/out" 2>"$FQDN_LIT_HOME/err"); then
  echo "  FAIL: FQDN policy accepted an address-literal hive host"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: FQDN policy refuses an address-literal hive host"
  PASS=$((PASS + 1))
fi
contains "refusal names the host it cannot name" "$(cat "$FQDN_LIT_HOME/err")" "203.0.113.7"
contains "refusal points at the CIDR knob" "$(cat "$FQDN_LIT_HOME/err")" "HIVE_K8S_EGRESS_CIDRS"
rm -rf "$FQDN_LIT_HOME"
# A backend that picks its provider's host from its own configuration (goose)
# has no model host to name: refused with the override that names one.
FQDN_GOOSE_HOME="$(mktemp -d)"
mkdir -p "$FQDN_GOOSE_HOME/.config/hive" "$FQDN_GOOSE_HOME/.claude"
sed 's|^AGENT_BACKEND=.*|AGENT_BACKEND=goose|' \
  "$FAKE_HOME/.config/hive/contributor.env" > "$FQDN_GOOSE_HOME/.config/hive/contributor.env"
cp "$FAKE_HOME/.config/hive/gh-auth.env" "$FQDN_GOOSE_HOME/.config/hive/"
printf '%s' '{"claudeAiOauth":{"accessToken":"placeholder-claude-oauth","refreshToken":"placeholder-claude-refresh"}}' \
  > "$FQDN_GOOSE_HOME/.claude/.credentials.json"
if (cd "$REPO_ROOT" && HOME="$FQDN_GOOSE_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ISOLATION=hardened \
  HIVE_K8S_EGRESS_FQDN_POLICY=cilium just contribute-k8s hive-contributor >"$FQDN_GOOSE_HOME/out" 2>"$FQDN_GOOSE_HOME/err"); then
  echo "  FAIL: FQDN policy accepted a goose backend with no model host to name"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: FQDN policy refuses a backend with no model host to name"
  PASS=$((PASS + 1))
fi
contains "refusal names the backend" "$(cat "$FQDN_GOOSE_HOME/err")" "backend 'goose'"
contains "refusal names the override" "$(cat "$FQDN_GOOSE_HOME/err")" "HIVE_K8S_EGRESS_FQDN_HOSTS"
rm -rf "$FQDN_GOOSE_HOME"

# ── Brokered reviewer worker (opt-in): credentials outside the task pod ──
# Structural, not textual: the claim is about WHICH pod can reach a Secret and
# WHERE the task pod can connect, so the manifests are parsed and each object
# is inspected. Placeholder URLs only; the generator never sees a credential.
BROKERED="$FAKE_HOME/brokered.yaml"
(cd "$REPO_ROOT" && HIVE_URL=https://hive.example.io HIVE_BROKER_MODEL_URL=http://model.example.io:4000 \
  HIVE_BROKER_REPOS='acme/widget,octo/*' HIVE_K8S_RUNTIME_CLASS=gvisor \
  just contribute-k8s-brokered clanker-test >"$BROKERED" 2>"$FAKE_HOME/brokered.err")
contains "brokered: prints how to create the Secret from files" "$(cat "$FAKE_HOME/brokered.err")" "--from-file=hive-token="
absent   "brokered: emits no Secret object"                "$(cat "$BROKERED")" "kind: Secret"
absent   "brokered: names no service account by default"   "$(cat "$BROKERED")" "serviceAccountName"
absent   "brokered: names no proxy by default"             "$(cat "$BROKERED")" "HIVE_BROKER_HTTPS_PROXY"
BROKERED_KNOBS="$(cd "$REPO_ROOT" && HIVE_URL=https://hive.example.io HIVE_BROKER_MODEL_URL=https://model.example.io \
  HIVE_BROKER_REPOS='acme/widget' HIVE_K8S_SERVICE_ACCOUNT=clanker-nonroot HIVE_BROKER_HTTPS_PROXY=http://proxy.example.io:3128 \
  just contribute-k8s-brokered clanker-test 2>/dev/null)"
check "brokered: HIVE_K8S_SERVICE_ACCOUNT reaches both pods" "2" "$(grep -c '^      serviceAccountName: clanker-nonroot$' <<<"$BROKERED_KNOBS")"
check "brokered: still mounts no service-account token"      "2" "$(grep -c '^      automountServiceAccountToken: false$' <<<"$BROKERED_KNOBS")"
contains "brokered: the proxy reaches the broker's configuration" "$BROKERED_KNOBS" 'HIVE_BROKER_HTTPS_PROXY: "http://proxy.example.io:3128"'
contains "brokered: the broker may reach the proxy's port"        "$BROKERED_KNOBS" "port: 3128"
if command -v python3 >/dev/null 2>&1 && python3 -c 'import yaml' >/dev/null 2>&1; then
  BROKERED_REPORT="$(python3 - "$BROKERED" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by = {(d["kind"], d["metadata"]["name"]): d for d in docs}
task = by[("Deployment", "clanker-reviewer-task")]["spec"]["template"]["spec"]
broker = by[("Deployment", "clanker-broker")]["spec"]["template"]["spec"]
task_np = by[("NetworkPolicy", "clanker-reviewer-task")]["spec"]
broker_np = by[("NetworkPolicy", "clanker-broker")]["spec"]
task_cm = by[("ConfigMap", "clanker-reviewer-task-config")]["data"]
broker_cm = by[("ConfigMap", "clanker-broker-config")]["data"]


def secret_refs(pod):
    refs = [v for v in pod.get("volumes", []) if "secret" in v or "projected" in v]
    for c in pod["containers"] + pod.get("initContainers", []):
        refs += [e for e in c.get("envFrom", []) if "secretRef" in e]
        refs += [e for e in c.get("env", []) if "secretKeyRef" in (e.get("valueFrom") or {})]
    return refs


def hardened(pod):
    sc = pod["containers"][0]["securityContext"]
    return (pod["automountServiceAccountToken"] is False and pod["securityContext"]["runAsNonRoot"] is True
            and sc["allowPrivilegeEscalation"] is False and sc["readOnlyRootFilesystem"] is True
            and sc["capabilities"]["drop"] == ["ALL"] and "limits" in pod["containers"][0]["resources"])


peers = [p for rule in task_np["egress"] for p in rule["to"]]
dns = [p for p in peers if "namespaceSelector" in p]
pods = [p for p in peers if "podSelector" in p]
credential_words = ("TOKEN", "KEY", "SECRET", "PASSWORD")
checks = {
    "kinds": sorted(d["kind"] for d in docs) == sorted(
        ["Namespace", "ConfigMap", "ConfigMap", "Deployment", "Deployment", "Service", "NetworkPolicy", "NetworkPolicy"]),
    "task pod references no Secret": secret_refs(task) == [],
    "task pod mounts no service-account token": task["automountServiceAccountToken"] is False,
    "task config holds no credential-named key": not [k for k in task_cm if any(w in k for w in credential_words)],
    "task config points at the broker": task_cm["HIVE_CLANKER_BROKER_URL"] == "http://clanker-broker.clanker-test.svc:8377",
    # Without this the farm works every repo in the hive's reviewer lane while
    # the broker only forwards the listed ones, so a lane with unlisted repos
    # first wedges the worker on permanent claim refusals.
    "task farm allowlist matches the broker's repositories": task_cm["HIVE_REVIEWER_FARM_REPOS"] == "acme/widget,octo/*",
    "task pod runs under the sandbox runtime": task.get("runtimeClassName") == "gvisor",
    "broker pod is not given the sandbox runtime knob": "runtimeClassName" not in broker,
    "task pod is hardened": hardened(task),
    "broker pod is hardened": hardened(broker),
    "task policy is default deny both ways": task_np["policyTypes"] == ["Ingress", "Egress"] and task_np["ingress"] == [],
    "task egress has no address block at all": not [p for p in peers if "ipBlock" in p],
    "task egress peers are the broker and cluster DNS only": len(peers) == 2 and len(dns) == 1 and len(pods) == 1
        and pods[0]["podSelector"]["matchLabels"]["app.kubernetes.io/component"] == "broker",
    "task reaches the broker on its port only": [r["ports"] for r in task_np["egress"] if "podSelector" in r["to"][0]]
        == [[{"protocol": "TCP", "port": 8377}]],
    "broker accepts task pods only": len(broker_np["ingress"]) == 1 and len(broker_np["ingress"][0]["from"]) == 1
        and broker_np["ingress"][0]["from"][0]["podSelector"]["matchLabels"]["app.kubernetes.io/component"] == "task",
    "broker is the only pod with the Secret": [v["secret"]["secretName"] for v in broker["volumes"]] == ["clanker-broker-credentials"],
    "broker reads credentials from files, not env values": all(
        broker_cm[k].startswith("/var/run/clanker-broker/") for k in broker_cm if k.endswith("_FILE"))
        and not [k for k in broker_cm if k.endswith(("_TOKEN", "_KEY"))],
    "broker egress covers the hive and model ports": sorted(
        p["port"] for r in broker_np["egress"] for p in r["ports"] if "ipBlock" in r["to"][0]) == [443, 4000],
    "broker allowlist carries the repositories": broker_cm["HIVE_BROKER_REPOS"] == "acme/widget,octo/*",
}
for name, ok in checks.items():
    print(("PASS" if ok else "FAIL") + ": brokered: " + name)
PY
)"
  while IFS= read -r line; do
    echo "  $line"
    case "$line" in PASS:*) PASS=$((PASS + 1)) ;; *) FAIL=$((FAIL + 1)) ;; esac
  done <<<"$BROKERED_REPORT"
else
  hive_test_skip "PyYAML unavailable; skipping the brokered manifest structure checks"
fi
# ── Brokered scanner worker (opt-in): the same split, plus the push allowlist ──
SCANNER="$FAKE_HOME/brokered-scanner.yaml"
(cd "$REPO_ROOT" && HIVE_BROKERED_ROLE=scanner HIVE_BROKER_PUSH_PREFIX=clanker/ \
  HIVE_URL=https://hive.example.io HIVE_BROKER_MODEL_URL=http://model.example.io:4000 \
  HIVE_BROKER_REPOS='acme/widget,octo/*' just contribute-k8s-brokered clanker-test >"$SCANNER" 2>"$FAKE_HOME/scanner.err")
contains "brokered scanner: says what the GitHub token needs" "$(cat "$FAKE_HOME/scanner.err")" "pull-request write"
absent   "brokered scanner: emits no Secret object"          "$(cat "$SCANNER")" "kind: Secret"
if command -v python3 >/dev/null 2>&1 && python3 -c 'import yaml' >/dev/null 2>&1; then
  SCANNER_REPORT="$(python3 - "$SCANNER" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by = {(d["kind"], d["metadata"]["name"]): d for d in docs}
task = by[("Deployment", "clanker-scanner-task")]["spec"]["template"]["spec"]
broker = by[("Deployment", "clanker-scanner-broker")]["spec"]["template"]["spec"]
task_np = by[("NetworkPolicy", "clanker-scanner-task")]["spec"]
broker_np = by[("NetworkPolicy", "clanker-scanner-broker")]["spec"]
task_cm = by[("ConfigMap", "clanker-scanner-task-config")]["data"]
broker_cm = by[("ConfigMap", "clanker-scanner-broker-config")]["data"]
peers = [p for rule in task_np["egress"] for p in rule["to"]]
pods = [p for p in peers if "podSelector" in p]
refs = [v for v in task.get("volumes", []) if "secret" in v or "projected" in v]
refs += [e for c in task["containers"] for e in c.get("envFrom", []) if "secretRef" in e]
checks = {
    "no reviewer objects": not [k for k in by if "reviewer" in k[1]] and ("Deployment", "clanker-broker") not in by,
    "broker serves role scanner with the push prefix": broker_cm["HIVE_BROKER_ROLE"] == "scanner"
        and broker_cm["HIVE_BROKER_PUSH_PREFIX"] == "clanker/",
    "task runs the scanner worker": task["containers"][0]["command"][1:] == ["/usr/local/bin/scanner-worker.sh", "run"],
    "task pod references no Secret": refs == [] and task["automountServiceAccountToken"] is False,
    "task config holds no credential-named key": not [k for k in task_cm if any(w in k for w in ("TOKEN", "KEY", "SECRET", "PASSWORD"))],
    "task config points at the scanner broker": task_cm["HIVE_CLANKER_BROKER_URL"] == "http://clanker-scanner-broker.clanker-test.svc:8377",
    "task claims only the broker's repositories": task_cm["HIVE_SCANNER_REPOS"] == broker_cm["HIVE_BROKER_REPOS"] == "acme/widget,octo/*",
    "task tells the agent the prefix": task_cm["HIVE_CLANKER_PUSH_PREFIX"] == "clanker/",
    "task egress is the scanner broker and DNS only": len(peers) == 2 and len(pods) == 1
        and pods[0]["podSelector"]["matchLabels"]["app.kubernetes.io/component"] == "scanner-broker"
        and not [p for p in peers if "ipBlock" in p],
    "broker accepts scanner task pods only": broker_np["ingress"][0]["from"][0]["podSelector"]["matchLabels"]["app.kubernetes.io/component"] == "scanner-task",
    "broker is the only pod with the Secret": [v["secret"]["secretName"] for v in broker["volumes"]] == ["clanker-broker-credentials"],
}
for name, ok in checks.items():
    print(("PASS" if ok else "FAIL") + ": brokered scanner: " + name)
PY
)"
  while IFS= read -r line; do
    echo "  $line"
    case "$line" in PASS:*) PASS=$((PASS + 1)) ;; *) FAIL=$((FAIL + 1)) ;; esac
  done <<<"$SCANNER_REPORT"
else
  hive_test_skip "PyYAML unavailable; skipping the brokered scanner manifest structure checks"
fi


# ── Brokered + host-name egress policy (#26332): the broker's destinations
# named exactly in a CiliumNetworkPolicy, and no address rule anywhere. ──
absent "brokered default: no CiliumNetworkPolicy" "$(cat "$BROKERED")" "kind: CiliumNetworkPolicy"
BROKERED_FQDN="$FAKE_HOME/brokered-fqdn.yaml"
(cd "$REPO_ROOT" && HIVE_URL=https://hive.example.io HIVE_BROKER_MODEL_URL=http://model.example.io:4000 \
  HIVE_BROKER_REPOS='acme/widget' HIVE_K8S_EGRESS_FQDN_POLICY=cilium \
  just contribute-k8s-brokered clanker-test >"$BROKERED_FQDN" 2>"$FAKE_HOME/brokered-fqdn.err")
contains "brokered fqdn: emits a CiliumNetworkPolicy" "$(cat "$BROKERED_FQDN")" "kind: CiliumNetworkPolicy"
contains "brokered fqdn: names the hive host"        "$(cat "$BROKERED_FQDN")" 'matchName: "hive.example.io"'
contains "brokered fqdn: names the model host"       "$(cat "$BROKERED_FQDN")" 'matchName: "model.example.io"'
contains "brokered fqdn: names GitHub"               "$(cat "$BROKERED_FQDN")" 'matchName: "api.github.com"'
contains "brokered fqdn: says it needs Cilium"       "$(cat "$FAKE_HOME/brokered-fqdn.err")" "Cilium"
if command -v python3 >/dev/null 2>&1 && python3 -c 'import yaml' >/dev/null 2>&1; then
  BROKERED_FQDN_REPORT="$(python3 - "$BROKERED_FQDN" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by = {(d["kind"], d["metadata"]["name"]): d for d in docs}
broker_np = by[("NetworkPolicy", "clanker-broker")]["spec"]
cnp = by[("CiliumNetworkPolicy", "clanker-broker-fqdn")]["spec"]


def fqdn_hosts(policy):
    return sorted(f["matchName"] for r in policy["egress"] if "toFQDNs" in r for f in r["toFQDNs"])


def dns_patterns(policy):
    return sorted(p["matchPattern"] for r in policy["egress"] if "toEndpoints" in r
                 for tp in r["toPorts"] for p in tp.get("rules", {}).get("dns", []))


checks = {
    "the standard policy keeps no address rule": not [
        p for r in broker_np["egress"] for p in r["to"] if "ipBlock" in p],
    "the standard policy keeps cluster DNS": any(
        "namespaceSelector" in p for r in broker_np["egress"] for p in r["to"]),
    "the cilium policy selects the broker pod": cnp["endpointSelector"]["matchLabels"][
        "app.kubernetes.io/component"] == "broker",
    "the named hosts are exactly the four upstreams": fqdn_hosts(cnp) == sorted(
        ["github.com", "api.github.com", "hive.example.io", "model.example.io"]),
    "the cilium DNS rule lists the same names": dns_patterns(cnp) == sorted(
        ["github.com", "api.github.com", "hive.example.io", "model.example.io"]),
    "the named hosts carry the broker's ports": sorted(
        p["port"] for r in cnp["egress"] if "toFQDNs" in r for p in r["toPorts"][0]["ports"]) == ["4000", "443"],
    "the task pod's policy is untouched": not [
        d for d in docs if d["kind"] == "CiliumNetworkPolicy" and "task" in d["metadata"]["name"]],
}
for name, ok in checks.items():
    print(("PASS" if ok else "FAIL") + ": brokered fqdn: " + name)
PY
)"
  while IFS= read -r line; do
    echo "  $line"
    case "$line" in PASS:*) PASS=$((PASS + 1)) ;; *) FAIL=$((FAIL + 1)) ;; esac
  done <<<"$BROKERED_FQDN_REPORT"
else
  hive_test_skip "PyYAML unavailable; skipping the brokered FQDN structure checks"
fi
for bad_env in "HIVE_URL= HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget" \
  "HIVE_URL=https://user:pw@hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=*/*" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_K8S_RUNTIME_CLASS=Bad_Name" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_BROKERED_ROLE=fixer" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_K8S_SERVICE_ACCOUNT=Bad_Name" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_BROKER_HTTPS_PROXY=http://user:pw@proxy.example:3128" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_BROKER_HTTPS_PROXY=http://proxy.example:3128/path" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_BROKERED_ROLE=scanner HIVE_BROKER_PUSH_PREFIX=main" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_BROKER_PUSH_PREFIX=clanker/" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_K8S_EGRESS_FQDN_POLICY=calico" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_K8S_EGRESS_FQDN_POLICY=cilium HIVE_K8S_EGRESS_CIDRS=203.0.113.0/24" \
  "HIVE_URL=https://203.0.113.7 HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=acme/widget HIVE_K8S_EGRESS_FQDN_POLICY=cilium" \
  "HIVE_URL=https://hive.example HIVE_BROKER_MODEL_URL=http://cluster-internal.svc:4000 HIVE_BROKER_REPOS=acme/widget HIVE_K8S_EGRESS_FQDN_POLICY=cilium"; do
  set +e
  # shellcheck disable=SC2086
  (cd "$REPO_ROOT" && env $bad_env just contribute-k8s-brokered clanker-test >"$FAKE_HOME/bad.out" 2>"$FAKE_HOME/bad.err")
  BAD_RC=$?
  set -e
  if [ "$BAD_RC" -ne 0 ] && [ ! -s "$FAKE_HOME/bad.out" ]; then
    echo "  PASS: brokered generator refuses '${bad_env:0:60}' with empty stdout"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: brokered generator accepted '${bad_env:0:60}' (exit $BAD_RC)"
    FAIL=$((FAIL + 1))
  fi
done

# ── Brokered contributor relay (opt-in, hivecommons/hive#26330): the relay
#    keeps every credential in the broker pod, task pods hold none ──
# Structural, like the reviewer section above: the claims are WHICH container
# can reach a Secret key, WHAT the task pod can connect to, and that the relay
# container is the one that talks to the hub. The generator never sees a
# credential; placeholder URLs only.
RELAYSPLIT="$FAKE_HOME/relay-split.yaml"
(cd "$REPO_ROOT" && HIVE_HUB=wss://hive.example.io:3001/contribute HIVE_BROKER_MODEL_URL=http://model.example.io:4000 \
  HIVE_BROKER_REPOS='acme/widget' HIVE_K8S_RUNTIME_CLASS=gvisor HIVE_BROKERED_WORKERS=2 \
  just contribute-k8s-brokered-relay clanker-relay-test >"$RELAYSPLIT" 2>"$FAKE_HOME/relay-split.err")
contains "relay split: prints how to create the Secret from files" "$(cat "$FAKE_HOME/relay-split.err")" "--from-file=registration-token="
absent   "relay split: emits no Secret object"                "$(cat "$RELAYSPLIT")" "kind: Secret"
if command -v python3 >/dev/null 2>&1 && python3 -c 'import yaml' >/dev/null 2>&1; then
  RELAYSPLIT_REPORT="$(python3 - "$RELAYSPLIT" <<'PYSPLIT'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by = {(d["kind"], d["metadata"]["name"]): d for d in docs}
task_dep = by[("Deployment", "clanker-relay-task")]
task = task_dep["spec"]["template"]["spec"]
broker_pod = by[("Deployment", "clanker-relay-broker")]["spec"]["template"]["spec"]
task_np = by[("NetworkPolicy", "clanker-relay-task")]["spec"]
broker_np = by[("NetworkPolicy", "clanker-relay-broker")]["spec"]
task_cm = by[("ConfigMap", "clanker-relay-task-config")]["data"]
relay_cm = by[("ConfigMap", "clanker-relay-config")]["data"]
broker_cm = by[("ConfigMap", "clanker-relay-broker-config")]["data"]
containers = {c["name"]: c for c in broker_pod["containers"]}


def secret_refs(pod):
    refs = [v for v in pod.get("volumes", []) if "secret" in v or "projected" in v]
    for c in pod["containers"] + pod.get("initContainers", []):
        refs += [e for e in c.get("envFrom", []) if "secretRef" in e]
        refs += [e for e in c.get("env", []) if "secretKeyRef" in (e.get("valueFrom") or {})]
    return refs


def hardened(pod):
    sc = pod["containers"][0]["securityContext"]
    return (pod["automountServiceAccountToken"] is False and pod["securityContext"]["runAsNonRoot"] is True
            and sc["allowPrivilegeEscalation"] is False and sc["readOnlyRootFilesystem"] is True
            and sc["capabilities"]["drop"] == ["ALL"] and "limits" in pod["containers"][0]["resources"])


peers = [p for rule in task_np["egress"] for p in rule["to"]]
dns = [p for p in peers if "namespaceSelector" in p]
pods = [p for p in peers if "podSelector" in p]
credential_words = ("TOKEN", "KEY", "SECRET", "PASSWORD")
broker_env_keys = [e["name"] for e in containers["broker"].get("env", [])]
relay_env_keys = [e["name"] for e in containers["relay"].get("env", [])]
checks = {
    "kinds": sorted(d["kind"] for d in docs) == sorted(
        ["Namespace", "ConfigMap", "ConfigMap", "ConfigMap", "Deployment", "Deployment", "Service", "NetworkPolicy", "NetworkPolicy"]),
    "task pod references no Secret": secret_refs(task) == [],
    "task pod mounts no service-account token": task["automountServiceAccountToken"] is False,
    "task pod is hardened": hardened(task),
    "task pod runs under the sandbox runtime": task.get("runtimeClassName") == "gvisor",
    "task pod runs the task runner, not the relay entrypoint": task["containers"][0]["command"] == ["/bin/bash", "/usr/local/bin/clanker-relay-task.sh"],
    "task replicas honoured": task_dep["spec"]["replicas"] == 2,
    "task config holds no credential-named key": not [k for k in task_cm if any(w in k for w in credential_words)],
    "task config points at the broker": task_cm["HIVE_CLANKER_BROKER_URL"] == "http://clanker-relay-broker.clanker-relay-test.svc:8377",
    "relay config turns remote-task mode on": relay_cm["HIVE_CONTRIBUTOR_REMOTE_TASKS"] == "1",
    "relay config runs headless": relay_cm["CONTRIBUTOR_MODE"] == "headless",
    "relay container runs the relay entrypoint": containers["relay"]["command"] == ["/bin/bash", "/usr/local/bin/contributor-agent.sh"],
    "relay container holds the registration token from the Secret": "HIVE_REGISTRATION_TOKEN" in relay_env_keys,
    "relay container holds the GitHub token from the Secret": "GH_TOKEN" in relay_env_keys,
    "broker container holds no Secret env value": broker_env_keys == [],
    "broker pod mounts only the model key from the Secret": [
        i["key"] for v in broker_pod["volumes"] if "secret" in v for i in v["secret"].get("items", [])] == ["model-key"],
    "broker pod is hardened": hardened(broker_pod),
    "broker role is relay": broker_cm["HIVE_BROKER_ROLE"] == "relay",
    "broker forwards the hand-off to the relay on loopback": broker_cm["HIVE_BROKER_RELAY_URL"] == "http://127.0.0.1:8388",
    "broker config holds no credential value": not [k for k in broker_cm if k.endswith(("_TOKEN", "_KEY")) and not k.endswith("_FILE")],
    "task policy is default deny both ways": task_np["policyTypes"] == ["Ingress", "Egress"] and task_np["ingress"] == [],
    # relay-broker / relay-task, not the reviewer split's bare broker / task:
    # in a shared namespace the reviewer's task pods must not match these
    # selectors, or model-written code with a read-only broker could use this
    # relay's write routes (hivecommons/hive#26382 review).
    "task egress peers are the broker and cluster DNS only": len(peers) == 2 and len(dns) == 1 and len(pods) == 1
        and pods[0]["podSelector"]["matchLabels"]["app.kubernetes.io/component"] == "relay-broker",
    "broker accepts task pods only": len(broker_np["ingress"]) == 1 and len(broker_np["ingress"][0]["from"]) == 1
        and broker_np["ingress"][0]["from"][0]["podSelector"]["matchLabels"]["app.kubernetes.io/component"] == "relay-task",
    "broker egress covers the hive, GitHub and model ports": sorted(
        p["port"] for r in broker_np["egress"] for p in r["ports"] if "ipBlock" in r["to"][0]) == [443, 3001, 4000],
}
for name, ok in checks.items():
    print(("PASS" if ok else "FAIL") + ": relay split: " + name)
PYSPLIT
)"
  while IFS= read -r line; do
    echo "  $line"
    case "$line" in PASS:*) PASS=$((PASS + 1)) ;; *) FAIL=$((FAIL + 1)) ;; esac
  done <<<"$RELAYSPLIT_REPORT"
else
  hive_test_skip "PyYAML unavailable; skipping the relay-split manifest structure checks"
fi
for bad_env in "HIVE_BROKER_MODEL_URL=http://m.example" \
  "HIVE_HUB=https://hive.example HIVE_BROKER_MODEL_URL=http://m.example" \
  "HIVE_HUB=wss://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKERED_WORKERS=0" \
  "HIVE_HUB=wss://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKERED_WORKERS=11" \
  "HIVE_HUB=wss://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_BROKER_REPOS=bad" \
  "HIVE_HUB=wss://hive.example HIVE_BROKER_MODEL_URL=http://m.example HIVE_K8S_RUNTIME_CLASS=Bad_Name"; do
  set +e
  # shellcheck disable=SC2086
  (cd "$REPO_ROOT" && env $bad_env just contribute-k8s-brokered-relay clanker-relay-test >"$FAKE_HOME/bad.out" 2>"$FAKE_HOME/bad.err")
  BAD_RC=$?
  set -e
  if [ "$BAD_RC" -ne 0 ] && [ ! -s "$FAKE_HOME/bad.out" ]; then
    echo "  PASS: relay-split generator refuses '${bad_env:0:60}' with empty stdout"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: relay-split generator accepted '${bad_env:0:60}' (exit $BAD_RC)"
    FAIL=$((FAIL + 1))
  fi
done

# ── Placeholder discipline: no real token bytes leak; still base64 placeholders. ──
if printf '%s' "$OUT" | grep -q "GH_TOKEN: cGxhY2Vob2xkZXItZ2gtdG9rZW4="; then
  echo "  PASS: Secret carries the base64 placeholder token (templated, not raw)"
  PASS=$((PASS + 1))
else
  echo "  FAIL: expected base64-encoded placeholder token in the Secret"
  FAIL=$((FAIL + 1))
fi

# ── The generated YAML must parse. Prefer python3+yaml; fall back to a
#    kind-count sanity check if PyYAML is unavailable. ──
if command -v python3 >/dev/null 2>&1 && python3 -c 'import yaml' >/dev/null 2>&1; then
  KINDS="$(printf '%s' "$OUT" | python3 -c 'import sys,yaml; print(",".join(d["kind"] for d in yaml.safe_load_all(sys.stdin) if d))')"
  check "YAML parses to the four expected kinds" "Namespace,ConfigMap,Secret,Deployment" "$KINDS"
else
  hive_test_skip "PyYAML unavailable; skipping structural parse"
fi

# ── Backend credential delivery (#5103) ──
# The workload used to carry NO credential for the agent CLI itself: the pod
# authenticated to the hub and GitHub, then launched a backend with nothing to
# authenticate with. These pin the three claude outcomes: OAuth file shipped,
# explicit API key preferred, and an honest refusal when neither exists.
contains "Secret ships the operator's Claude credential (#5103)" "$OUT" "HIVE_CLAUDE_CREDENTIALS_B64:"
# Round-trip, not just presence: the Secret value, decoded once by Kubernetes
# (envFrom) and once by the entrypoint, must reproduce the credential file
# byte-for-byte. Presence-only checking passed an EMPTY value during
# development (the b64 helper was called before its definition), so this
# assertion is the one that actually guards the mechanism.
CRED_VAL="$(printf '%s' "$OUT" | grep 'HIVE_CLAUDE_CREDENTIALS_B64:' | awk '{print $2}')"
ROUNDTRIP="$(printf '%s' "$CRED_VAL" | base64 -d 2>/dev/null | base64 -d 2>/dev/null || true)"
check "credential round-trips byte-for-byte through Secret + entrypoint decode" \
  "$(cat "$FAKE_HOME/.claude/.credentials.json")" "$ROUNDTRIP"
if printf '%s' "$OUT" | grep -q "placeholder-claude-oauth"; then
  echo "  FAIL: raw Claude credential bytes leaked into the YAML unencoded"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: Claude credential travels encoded, never as raw bytes"
  PASS=$((PASS + 1))
fi
contains "credential note covers the backend credential" "$OUT" "#5103"

# An explicit ANTHROPIC_API_KEY beats the file — operator intent wins.
KEYED="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" ANTHROPIC_API_KEY="placeholder-anthropic-key" just contribute-k8s hive-contributor 2>/dev/null)"
contains "explicit ANTHROPIC_API_KEY is shipped" "$KEYED" "ANTHROPIC_API_KEY:"
if printf '%s' "$KEYED" | grep -q "HIVE_CLAUDE_CREDENTIALS_B64:"; then
  echo "  FAIL: API key set, but the OAuth file was shipped anyway"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: API key takes precedence over the OAuth file"
  PASS=$((PASS + 1))
fi

# No credential at all: refuse at generation, naming the fix, exiting nonzero —
# a refusal here beats a manifest that deploys cleanly and cannot work.
NOCRED_HOME="$(mktemp -d)"
mkdir -p "$NOCRED_HOME/.config/hive"
cp "$FAKE_HOME/.config/hive/contributor.env" "$NOCRED_HOME/.config/hive/"
cp "$FAKE_HOME/.config/hive/gh-auth.env" "$NOCRED_HOME/.config/hive/"
if (cd "$REPO_ROOT" && HOME="$NOCRED_HOME" ANTHROPIC_API_KEY="" just contribute-k8s hive-contributor >/dev/null 2>"$NOCRED_HOME/err"); then
  echo "  FAIL: generation succeeded with no claude credential to ship"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: generation refuses when the claude CLI would have no credential"
  PASS=$((PASS + 1))
fi
contains "refusal names the missing credential" "$(cat "$NOCRED_HOME/err")" "no credential to ship"
contains "refusal points at the tracking issue" "$(cat "$NOCRED_HOME/err")" "#5103"

# The escape hatch emits anyway (credentials provided out of band), warning on
# stderr and keeping stdout clean YAML for kubectl.
HATCH_OUT="$(cd "$REPO_ROOT" && HOME="$NOCRED_HOME" ANTHROPIC_API_KEY="" HIVE_K8S_ALLOW_MISSING_BACKEND_CREDENTIALS=1 just contribute-k8s hive-contributor 2>"$NOCRED_HOME/hatch-err")"
contains "escape hatch still emits the Deployment" "$HATCH_OUT" "kind: Deployment"
contains "escape hatch warns on stderr" "$(cat "$NOCRED_HOME/hatch-err")" "NO claude credential"
if printf '%s' "$HATCH_OUT" | grep -q "WARNING:"; then
  echo "  FAIL: escape-hatch warning leaked into stdout"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: escape-hatch stdout stays clean YAML"
  PASS=$((PASS + 1))
fi

# copilot: OAuth state directory, unverified in an unattended pod — refused
# with a pointer rather than emitted broken.
sed -i.bak 's/^AGENT_BACKEND=.*/AGENT_BACKEND=copilot/' "$NOCRED_HOME/.config/hive/contributor.env"
if (cd "$REPO_ROOT" && HOME="$NOCRED_HOME" just contribute-k8s hive-contributor >/dev/null 2>"$NOCRED_HOME/copilot-err"); then
  echo "  FAIL: copilot generation succeeded despite unverified pod auth"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: copilot refuses with its credential path unverified"
  PASS=$((PASS + 1))
fi
contains "copilot refusal names the alternative" "$(cat "$NOCRED_HOME/copilot-err")" "contribute-hive copilot"
rm -rf "$NOCRED_HOME"

# ── Unsupported headless backend (bob): warn on STDERR, keep stdout clean. ──
# bob drives an interactive TUI with no known one-shot entry point. goose used
# to be the example here, but it is headless-capable via `goose run` (#2828).
cat > "$FAKE_HOME/.config/hive/contributor.env" <<'EOF'
AGENT_BACKEND=bob
HIVE_REGISTRATION_TOKEN=placeholder-reg-token
EOF
ERR="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" just contribute-k8s hive-contributor 2>&1 >/dev/null)"
STDOUT_ONLY="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" just contribute-k8s hive-contributor 2>/dev/null)"
contains "unsupported backend warns on stderr" "$ERR" "no headless (non-interactive) mode"
# The warning must NOT pollute stdout (stdout is piped straight to kubectl).
if printf '%s' "$STDOUT_ONLY" | grep -q "WARNING:"; then
  echo "  FAIL: warning leaked into stdout (would corrupt 'kubectl apply -f -')"
  FAIL=$((FAIL + 1))
else
  echo "  PASS: stdout stays clean YAML even for an unsupported backend"
  PASS=$((PASS + 1))
fi

# ── Image pinning via the 3rd argument. ──
PINNED="$(cd "$REPO_ROOT" && HOME="$FAKE_HOME" just contribute-k8s hive-contributor "" abc1234 2>/dev/null)"
contains "3rd arg pins the image tag" "$PINNED" "image: ghcr.io/hivecommons/hive-contributor:abc1234"

echo
echo "=== $PASS passed, $FAIL failed ==="
[ "$FAIL" -eq 0 ]
