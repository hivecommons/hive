#!/usr/bin/env bash
# Optional remote Go build cache (GOCACHEPROG) with a local-first fallback.
#
# Run after actions/setup-go and go-cache-guard.sh. Everything is opt-in: with
# HIVE_GOCACHEPROG unset or not "1" this script does nothing and the job keeps
# its current GOCACHE behaviour. It NEVER fails the job. Any problem (no
# endpoint, no credentials, download or checksum failure, backend unreachable)
# prints a warning and leaves GOCACHE untouched, so the job compiles from its
# local cache exactly as it does today.
#
# Client: platacard/cacheprog (Apache-2.0), pinned below by release tag, commit
# and per-arch sha256 of the release tarball. Server: any S3-compatible store
# (in-cluster MinIO, see src/deploy/ci-runners/gocache-minio/).
#
# Cache poisoning controls (the Go build cache is content addressed, so whoever
# can write can plant an object that a later job trusts):
#   * write mode is honoured only for a push, schedule or workflow_dispatch run
#     on the repository default branch, never for pull_request events or
#     integration candidates; anything else is downgraded to read-only
#     (--disable-put) and holds read-only credentials anyway;
#   * fork pull requests receive no secrets, so they skip the remote cache;
#   * the object prefix carries the Go version, GOOS/GOARCH, flavor (race or
#     plain) and the go.sum hash, so a different toolchain, flag set or
#     dependency graph never shares objects with this one;
#   * credentials are masked and never echoed.
#
# Inputs (environment):
#   HIVE_GOCACHEPROG            "1" to enable (repo variable, default off)
#   GOCACHEPROG_ENDPOINT        e.g. minio+http://hive-gocache-minio.hive-gocache.svc:9000
#   GOCACHEPROG_BUCKET          bucket name (default hive-gocache)
#   GOCACHEPROG_ACCESS_KEY_ID / GOCACHEPROG_ACCESS_KEY_SECRET
#   GOCACHEPROG_MODE            read (default) or write
#   GOCACHEPROG_FLAVOR          race or plain (default race)
#   GOCACHEPROG_EPOCH           bump to start a fresh namespace (default 1)
#   GOCACHEPROG_GOSUM_FILES     space separated go.sum paths (default src/go.sum src/crux/go.sum)
set -uo pipefail

CACHEPROG_VERSION="v1.3.2"
CACHEPROG_COMMIT="bc11fa2b7920198a355eaf401751257306861206"
CACHEPROG_SHA256_LINUX_AMD64="f0d3f77ccd39fc7e3dbc6d6493baecfb29248224423657ab84a717887572f2bf"
CACHEPROG_SHA256_LINUX_ARM64="15febe02467f2fb8193f22a66f6a252636f2bdcdcfac836e804578a696b50895"
CACHEPROG_RELEASE_URL="https://github.com/platacard/cacheprog/releases/download/${CACHEPROG_VERSION}"

PROBE_TIMEOUT_S="${GOCACHEPROG_PROBE_TIMEOUT_S:-3}"
DOWNLOAD_TIMEOUT_S="${GOCACHEPROG_DOWNLOAD_TIMEOUT_S:-30}"
REMOTE_GET_TIMEOUT="${GOCACHEPROG_REMOTE_GET_TIMEOUT:-2s}"
REMOTE_PUT_TIMEOUT="${GOCACHEPROG_REMOTE_PUT_TIMEOUT:-10s}"
MAX_CONSECUTIVE_ERRORS="${GOCACHEPROG_MAX_CONSECUTIVE_ERRORS:-3}"
BACKGROUND_WAIT="${GOCACHEPROG_MAX_BACKGROUND_WAIT:-30s}"
DEFAULT_BUCKET="hive-gocache"
ENV_FILE="${GITHUB_ENV:-/dev/null}"

note() { echo "gocacheprog: $*"; }
fallback() {
  echo "::warning title=gocacheprog::$*; this job uses its local Go build cache"
  exit 0
}

if [ "${HIVE_GOCACHEPROG:-}" != "1" ]; then
  note "disabled (repo variable HIVE_GOCACHEPROG is not 1); keeping the local Go build cache"
  exit 0
fi

event="${GITHUB_EVENT_NAME:-}"
mode="${GOCACHEPROG_MODE:-read}"
flavor="${GOCACHEPROG_FLAVOR:-race}"

if [ "$event" = "pull_request" ] || [ "$event" = "pull_request_target" ]; then
  head_repo="${GOCACHEPROG_HEAD_REPO:-}"
  if [ -n "$head_repo" ] && [ "$head_repo" != "${GITHUB_REPOSITORY:-}" ]; then
    note "fork pull request; remote cache not used"
    exit 0
  fi
fi

endpoint="${GOCACHEPROG_ENDPOINT:-}"
key_id="${GOCACHEPROG_ACCESS_KEY_ID:-}"
key_secret="${GOCACHEPROG_ACCESS_KEY_SECRET:-}"
bucket="${GOCACHEPROG_BUCKET:-$DEFAULT_BUCKET}"
[ -n "$endpoint" ] || fallback "GOCACHEPROG_ENDPOINT is not set"
[ -n "$key_id" ] && [ -n "$key_secret" ] || { note "no credentials in this context (forks and untrusted events get none); remote cache not used"; exit 0; }
echo "::add-mask::$key_id"
echo "::add-mask::$key_secret"

case "$mode" in read | write) ;; *) mode="read" ;; esac
if [ "$mode" = "write" ]; then
  trusted=0
  case "$event" in
    push | schedule | workflow_dispatch)
      if [ -n "${GOCACHEPROG_DEFAULT_BRANCH:-}" ] && [ "${GITHUB_REF_NAME:-}" = "$GOCACHEPROG_DEFAULT_BRANCH" ] && [ "${GITHUB_REF_TYPE:-branch}" = "branch" ]; then
        trusted=1
      fi
      ;;
  esac
  if [ "$trusted" != "1" ]; then
    note "write requested but this run is not a trusted default-branch run; using read-only"
    mode="read"
  fi
fi

case "$(uname -s)/$(uname -m)" in
  Linux/x86_64) arch="amd64"; want_sha="$CACHEPROG_SHA256_LINUX_AMD64" ;;
  Linux/aarch64 | Linux/arm64) arch="arm64"; want_sha="$CACHEPROG_SHA256_LINUX_ARM64" ;;
  *) fallback "unsupported platform $(uname -s)/$(uname -m)" ;;
esac

command -v go >/dev/null 2>&1 || fallback "go not on PATH"
command -v curl >/dev/null 2>&1 || fallback "curl not available"

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi
}

# Probe first so an unreachable backend costs at most PROBE_TIMEOUT_S.
probe_url="${endpoint#minio+}"
probe_url="${probe_url%/}/minio/health/live"
if ! curl -fsS -o /dev/null --max-time "$PROBE_TIMEOUT_S" "$probe_url" 2>/dev/null; then
  fallback "backend not reachable within ${PROBE_TIMEOUT_S}s"
fi

install_root="${RUNNER_TOOL_CACHE:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}}/cacheprog/${CACHEPROG_VERSION}-${arch}"
bin="$install_root/cacheprog"
if [ ! -x "$bin" ]; then
  work="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/cacheprog.XXXXXX")" || fallback "cannot create a temp dir"
  tarball="$work/cacheprog.tar.gz"
  if ! curl -fsSL --retry 2 --max-time "$DOWNLOAD_TIMEOUT_S" -o "$tarball" "${CACHEPROG_RELEASE_URL}/cacheprog_${CACHEPROG_VERSION}_linux_${arch}.tar.gz"; then
    rm -rf "$work"
    fallback "could not download cacheprog ${CACHEPROG_VERSION}"
  fi
  if [ "$(sha256_of "$tarball")" != "$want_sha" ]; then
    rm -rf "$work"
    fallback "cacheprog ${CACHEPROG_VERSION} checksum mismatch; refusing to run it"
  fi
  mkdir -p "$work/x" && tar -xzf "$tarball" -C "$work/x" cacheprog 2>/dev/null || { rm -rf "$work"; fallback "could not unpack cacheprog"; }
  mkdir -p "$install_root" && mv "$work/x/cacheprog" "$bin" 2>/dev/null || { rm -rf "$work"; fallback "could not install cacheprog"; }
  rm -rf "$work"
fi

gosum_files="${GOCACHEPROG_GOSUM_FILES:-src/go.sum src/crux/go.sum}"
sum_input=""
for f in $gosum_files; do
  [ -f "$f" ] && sum_input="${sum_input}$(sha256_of "$f")"
done
[ -n "$sum_input" ] || fallback "no go.sum found for the cache key"
sum_key="$(printf '%s' "$sum_input" | { sha256sum 2>/dev/null || shasum -a 256; } | cut -c1-16)"
goversion="$(go env GOVERSION 2>/dev/null | tr -c 'A-Za-z0-9.\n' '_')"
goos="$(go env GOOS)"
goarch="$(go env GOARCH)"
prefix="hive/e${GOCACHEPROG_EPOCH:-1}/${goversion}/${goos}-${goarch}/${flavor}/${sum_key}"

local_root="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/gocacheprog-local"
mkdir -p "$local_root" || fallback "cannot create the local cache dir"

{
  echo "GOCACHEPROG=$bin"
  echo "CACHEPROG_REMOTE_STORAGE_TYPE=s3"
  echo "CACHEPROG_S3_ENDPOINT=$endpoint"
  echo "CACHEPROG_S3_BUCKET=$bucket"
  echo "CACHEPROG_S3_FORCE_PATH_STYLE=true"
  echo "CACHEPROG_S3_REGION=us-east-1"
  echo "CACHEPROG_S3_PREFIX=$prefix"
  echo "CACHEPROG_S3_ACCESS_KEY_ID=$key_id"
  echo "CACHEPROG_S3_ACCESS_KEY_SECRET=$key_secret"
  echo "CACHEPROG_ROOT_DIRECTORY=$local_root"
  echo "CACHEPROG_REMOTE_GET_TIMEOUT=$REMOTE_GET_TIMEOUT"
  echo "CACHEPROG_REMOTE_PUT_TIMEOUT=$REMOTE_PUT_TIMEOUT"
  echo "CACHEPROG_REMOTE_STORAGE_MAX_CONSECUTIVE_ERRORS=$MAX_CONSECUTIVE_ERRORS"
  echo "CACHEPROG_MAX_BACKGROUND_WAIT=$BACKGROUND_WAIT"
  if [ "$mode" = "read" ]; then
    echo "CACHEPROG_DISABLE_PUT=true"
  fi
} >>"$ENV_FILE"
note "enabled: cacheprog ${CACHEPROG_VERSION} (${CACHEPROG_COMMIT:0:12}), mode=${mode}, prefix=${prefix}"
exit 0
