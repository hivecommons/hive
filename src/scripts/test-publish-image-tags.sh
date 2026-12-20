#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
publisher="$script_dir/publish-image-tags.sh"
tmp_root=${TMPDIR:-"$script_dir/../.test-tmp"}
mkdir -p "$tmp_root"
tmp=$(mktemp -d "$tmp_root/publish-tags.XXXXXX")
trap 'rm -rf "$tmp"; rmdir "$tmp_root" 2>/dev/null || true' EXIT
mkdir -p "$tmp/bin" "$tmp/digests"
touch "$tmp/digests/aaaaaaaa" "$tmp/digests/bbbbbbbb"

cat >"$tmp/bin/docker" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == buildx && $2 == imagetools && $3 == inspect ]]; then
  ref=${@: -1}
  if [[ -e ${MOCK_CAPTURE}.created ]]; then
    case "${MOCK_INSPECT_MODE:-legacy}" in
      publish-missing-arm64)
        if [[ $* == *'linux/arm64'* ]]; then echo 'null'; else echo '{"config":{"Labels":{}}}'; fi
        ;;
      *) echo '{"config":{"Labels":{}}}' ;;
    esac
    exit 0
  fi
  case "${MOCK_INSPECT_MODE:-legacy}" in
    missing) echo "ERROR: $ref: not found" >&2; exit 1 ;;
    failure) echo 'dial tcp: registry unavailable' >&2; exit 1 ;;
    transient-then-success)
      count_file="${MOCK_CAPTURE}.inspect-fails"
      count=$(cat "$count_file" 2>/dev/null || echo 0)
      if (( count < 2 )); then
        echo $((count + 1)) >"$count_file"
        echo 'failed to do request: read tcp 10.1.0.225:35154->185.199.109.154:443: read: connection reset by peer' >&2
        exit 1
      fi
      echo '{"config":{"Labels":{}}}'
      ;;
    legacy) echo '{"config":{"Labels":{}}}' ;;
    sha-missing-moving-newer)
      if [[ $ref == *':abcdef1' ]]; then echo 'manifest unknown' >&2; exit 1; fi
      printf '{"config":{"Labels":{"io.kubestellar.hive.github-actions-run-number":"101"}}}\n'
      ;;
    mixed)
      if [[ $ref == *':latest' ]]; then value=101; else value=99; fi
      printf '{"config":{"Labels":{"io.kubestellar.hive.github-actions-run-number":"%s"}}}\n' "$value"
      ;;
    publish-missing-arm64) echo '{"config":{"Labels":{}}}' ;;
    *) printf '{"config":{"Labels":{"io.kubestellar.hive.github-actions-run-number":"%s"}}}\n' "$MOCK_INSPECT_MODE" ;;
  esac
  exit 0
fi
printf '%q ' "$@" >"$MOCK_CAPTURE"
printf '\n' >>"$MOCK_CAPTURE"
touch "${MOCK_CAPTURE}.created"
MOCK
chmod +x "$tmp/bin/docker"

run_case() {
  local mode=$1 run=$2 capture=$3
  PATH="$tmp/bin:$PATH" MOCK_INSPECT_MODE=$mode MOCK_CAPTURE="$capture" \
    PUBLISH_INSPECT_RETRY_DELAY=0 \
    "$publisher" ghcr.io/hivecommons/hive "$tmp/digests" v5 abcdef123456 "$run" v5 true candidate
}

run_custom_case() {
  local mode=$1 run=$2 capture=$3 branch=$4 include_latest=$5
  PATH="$tmp/bin:$PATH" MOCK_INSPECT_MODE=$mode MOCK_CAPTURE="$capture" \
    PUBLISH_INSPECT_RETRY_DELAY=0 \
    "$publisher" ghcr.io/hivecommons/hive-hub "$tmp/digests" "$branch" abcdef123456 "$run" v4 "$include_latest"
}

capture="$tmp/create-new"
run_case missing 100 "$capture"
grep -q 'hive:abcdef1' "$capture"
grep -q 'hive:v5-latest' "$capture"
grep -q 'hive:candidate' "$capture"
grep -q 'hive:latest' "$capture"
if grep -q 'hive:stable\|hive:edge' "$capture"; then
  echo "v5 publish moved soak-gated stable or v6-owned edge" >&2
  exit 1
fi

capture="$tmp/create-forward"
run_case 99 100 "$capture"
grep -q 'hive:v5-latest' "$capture"
grep -q 'hive:candidate' "$capture"

capture="$tmp/create-stale"
run_case sha-missing-moving-newer 100 "$capture"
grep -q 'hive:abcdef1' "$capture"
if grep -q 'hive:v5-latest\|hive:latest\|hive:stable\|hive:candidate\|hive:edge' "$capture"; then
  echo "stale run moved a mutable tag" >&2
  exit 1
fi

capture="$tmp/create-idempotent"
run_case 100 100 "$capture"
if [ -e "$capture" ]; then
  echo "rerun of an already-published workflow generation published tags again" >&2
  exit 1
fi

capture="$tmp/create-legacy"
run_case legacy 100 "$capture"
grep -q 'hive:v5-latest' "$capture"
grep -q 'hive:candidate' "$capture"

if run_case failure 100 "$tmp/create-failure"; then
  echo "registry inspection failure did not fail closed" >&2
  exit 1
fi

capture="$tmp/create-transient"
run_case transient-then-success 100 "$capture"
grep -q 'hive:v5-latest' "$capture"
if [[ $(cat "$capture.inspect-fails") != 2 ]]; then
  echo "transient inspect failures were not retried" >&2
  exit 1
fi

if run_case publish-missing-arm64 100 "$tmp/create-missing-arm64"; then
  echo "post-publish platform assertion did not fail closed" >&2
  exit 1
fi

capture="$tmp/create-feature"
run_custom_case missing 100 "$capture" feat/demo true
grep -q 'hive-hub:feat-demo-latest' "$capture"
grep -q 'hive-hub:latest' "$capture"
if grep -q 'hive-hub:stable\|hive-hub:candidate\|hive-hub:edge' "$capture"; then
  echo "non-release branch moved a release channel" >&2
  exit 1
fi

# Moving tags are independent: a newer global :latest published from another
# branch must not block this branch's own -latest tag.
capture="$tmp/create-partial"
run_custom_case mixed 100 "$capture" feat/demo true
grep -q 'hive-hub:feat-demo-latest' "$capture"
if grep -q 'hive-hub:latest' "$capture"; then
  echo "older run regressed the independently newer global latest tag" >&2
  exit 1
fi

# Pin all four workflow integrations (hive, contributor, hub, hive-mx). The publisher test alone would still
# pass if a later workflow edit bypassed it or forgot to stamp build metadata.
workflow="$script_dir/../../.github/workflows/docker.yml"
# Each of the four builds has a docker.io retry copy (#20622) that must stamp
# the same metadata, so the label appears twice per image.
[[ $(grep -c 'io.kubestellar.hive.github-actions-run-number=' "$workflow") -eq 8 ]]
[[ $(grep -c 'src/scripts/publish-image-tags.sh' "$workflow") -eq 4 ]]
# #7721 Phase 1, after the release-line cut: v5 publishes no :latest (#25245:
# promote-stable.sh moves :latest with :stable). The
# candidate channel belongs to the v6 lane and stable is moved only by
# promote-stable.yml after soak, so no image row may publish either from v5.
[[ $(grep -c 'v5 false ""' "$workflow") -eq 4 ]]
[[ $(grep -c 'SIGN_LATEST_TAG: "false"' "$workflow") -eq 4 ]]
if grep -q 'SIGN_LATEST_TAG: "true"' "$workflow"; then
  echo "docker workflow still signs :latest from the v5 lane" >&2
  exit 1
fi
if grep -q 'v5 true\|v5 true candidate\|v5 true stable\|v5 true candidate,stable\|CHANNELS: "candidate\|CHANNELS: "stable' "$workflow"; then
  echo "docker workflow still publishes a channel tag from the v5 lane" >&2
  exit 1
fi
if grep -q 'v5 true edge\|v5 false edge\|CHANNELS: "edge' "$workflow"; then
  echo "docker workflow publishes v6-owned edge from the v5 lane" >&2
  exit 1
fi
# The cross-org mirror to ghcr.io/kubestellar was removed (#20944): no
# workflow may log in to, or push to, another org's registry again.
if grep -rqE 'GHCR_KUBESTELLAR_PAT|cross_secret|ghcr\.io/kubestellar' "$script_dir/../../.github/workflows"; then
  echo "a workflow references the removed kubestellar GHCR mirror" >&2
  exit 1
fi
if grep -q 'head-check\|Verify build commit is still HEAD' "$workflow"; then
  echo "HEAD-only publication guard was reintroduced" >&2
  exit 1
fi

echo "publish-image-tags tests: PASS"
