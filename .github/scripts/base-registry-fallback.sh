#!/usr/bin/env bash
# Fall back to docker.io/library when mirror.gcr.io rate-limits an image build.
#
# .github/actions/docker-base-registry picks BASE_REGISTRY once, before the
# build, by sending HEAD to every base-image blob on mirror.gcr.io. The mirror
# can start answering 429 Too Many Requests after that probe passed, and the
# build's own GET for the same blob then fails with no fallback (#20622). The
# manifest-list digests are identical on both registries, so retrying the
# build once with BASE_REGISTRY=docker.io/library keeps the pin.
#
# Usage:
#   base-registry-fallback.sh match [FILE...]
#       Exit 0 when the build output (FILEs, or stdin) shows mirror.gcr.io
#       rate limiting or a failed blob fetch from it, 1 otherwise.
#   base-registry-fallback.sh run -- CMD [ARG...]
#       Run CMD (a `docker buildx build ... --build-arg BASE_REGISTRY=...`).
#       If it fails while BASE_REGISTRY is the mirror and its output matches,
#       export BASE_REGISTRY=docker.io/library via GITHUB_ENV and run CMD once
#       more with the BASE_REGISTRY build arg rewritten to docker.io/library.
#   base-registry-fallback.sh history
#       For a docker/build-push-action step that failed (continue-on-error):
#       read the latest buildx build record and, when it matches, write
#       retry=true to GITHUB_OUTPUT and BASE_REGISTRY=docker.io/library to
#       GITHUB_ENV so a second build step can run on docker.io. Otherwise
#       write retry=false and exit 1, so the job still fails on a real error.
set -uo pipefail

PRIMARY="mirror.gcr.io/library"
FALLBACK="docker.io/library"
ENV_FILE="${GITHUB_ENV:-/dev/null}"
OUTPUT_FILE="${GITHUB_OUTPUT:-/dev/null}"

# Rate limiting: the mirror is named anywhere in the output together with a
# 429. Blob fetch failure: a single line names the mirror and a fetch error.
mirror_failed() {
  local text
  text="$(cat "$@")"
  grep -qiF 'mirror.gcr.io' <<<"$text" || return 1
  if grep -qiE '429 Too Many Requests|toomanyrequests' <<<"$text"; then
    return 0
  fi
  # Here-strings, not a pipe: grep -q closing early would SIGPIPE the first
  # grep and pipefail would turn a match into a miss.
  local lines
  lines="$(grep -iF 'mirror.gcr.io' <<<"$text")"
  grep -qiE 'failed to resolve source metadata|could not fetch content descriptor|failed to copy|failed to fetch|failed to do request|unexpected status' <<<"$lines"
}

on_mirror() {
  [ "${BASE_REGISTRY:-}" = "$PRIMARY" ]
}

switch_env() {
  echo "::warning::mirror.gcr.io failed during the image build (429 or blob fetch); retrying once with BASE_REGISTRY=$FALLBACK"
  echo "BASE_REGISTRY=$FALLBACK" >>"$ENV_FILE"
}

cmd_run() {
  [ "${1:-}" = "--" ] && shift
  if [ "$#" -eq 0 ]; then
    echo "base-registry-fallback.sh run: missing command" >&2
    return 2
  fi
  local out rc arg
  out="$(mktemp "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/base-registry-build.XXXXXX")"
  "$@" 2>&1 | tee "$out"
  rc="${PIPESTATUS[0]}"
  if [ "$rc" -eq 0 ]; then
    rm -f "$out"
    return 0
  fi
  if ! on_mirror || ! mirror_failed "$out"; then
    rm -f "$out"
    return "$rc"
  fi
  rm -f "$out"
  switch_env
  local -a retry=()
  for arg in "$@"; do
    case "$arg" in
      *"BASE_REGISTRY=$PRIMARY") arg="${arg%"$PRIMARY"}$FALLBACK" ;;
    esac
    retry+=("$arg")
  done
  export BASE_REGISTRY="$FALLBACK"
  "${retry[@]}"
}

cmd_history() {
  if ! on_mirror; then
    echo "retry=false" >>"$OUTPUT_FILE"
    echo "::error::image build failed with BASE_REGISTRY=${BASE_REGISTRY:-unset}; no registry fallback applies"
    return 1
  fi
  local record
  record="$({
    docker buildx history inspect 2>&1
    docker buildx history logs 2>&1
  })"
  if mirror_failed <<<"$record"; then
    echo "retry=true" >>"$OUTPUT_FILE"
    switch_env
    return 0
  fi
  echo "retry=false" >>"$OUTPUT_FILE"
  echo "::error::image build failed for a reason other than mirror.gcr.io rate limiting; not retrying on $FALLBACK"
  return 1
}

case "${1:-}" in
  match)
    shift
    mirror_failed "$@"
    ;;
  run)
    shift
    cmd_run "$@"
    ;;
  history)
    cmd_history
    ;;
  *)
    echo "usage: $0 match [FILE...] | run -- CMD [ARG...] | history" >&2
    exit 2
    ;;
esac
