#!/usr/bin/env bash
# Proof-of-concept benchmark for the remote Go build cache (GOCACHEPROG).
#
# Measures compile-and-link time of src/ with three cache states, RUNS times each:
#   baseline  fresh empty GOCACHE, no cacheprog (what a cold job does today)
#   cold      fresh empty GOCACHE, cacheprog against an EMPTY remote prefix (also fills it)
#   warm      fresh empty GOCACHE, cacheprog against the filled prefix, read-only
# for two commands (nothing is executed: test binaries are linked, not run):
#   build  go build ./... ./crux/...
#   race   go test -race -count=1 -run xxx -exec /usr/bin/true ./pkg/... ./cmd/... ./internal/... ./crux/...
# Hit rate = 1 - (compile+link tool invocations in the warm run / in the baseline run),
# counted with a -toolexec wrapper, so it does not depend on the cache client.
#
# The S3 server is MinIO in docker on 127.0.0.1 (or set S3_ENDPOINT/S3_* to use
# an existing one). Everything is created under BENCH_DIR and removed on exit
# except the results table. Usage:
#   RUNS=5 BENCH_DIR=$HOME/gocacheprog-bench scripts/gocacheprog-bench.sh
set -uo pipefail

RUNS="${RUNS:-5}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BENCH_DIR="${BENCH_DIR:-$REPO_ROOT/.gocacheprog-bench}"
RESULTS="${RESULTS:-$BENCH_DIR/results.tsv}"
MINIO_IMAGE="${MINIO_IMAGE:-cgr.dev/chainguard/minio@sha256:f6ecf956e424c4c2e1fc441a1066a49bf6fc941712572799185bc9670a595990}"
MINIO_PORT="${MINIO_PORT:-19000}"
BUCKET="hive-gocache"
CACHEPROG_VERSION="v1.3.2"
CACHEPROG_BIN="${CACHEPROG_BIN:-}"
CONTAINER="gocacheprog-bench-minio"
GET_TIMEOUT="${GET_TIMEOUT:-5s}"

mkdir -p "$BENCH_DIR"
: >"$RESULTS"

fetch_cacheprog() {
  [ -n "$CACHEPROG_BIN" ] && return 0
  local os arch url sum want
  os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  arch="$(uname -m)"; [ "$arch" = "x86_64" ] && arch="amd64"; [ "$arch" = "aarch64" ] && arch="arm64"
  url="https://github.com/platacard/cacheprog/releases/download/${CACHEPROG_VERSION}"
  curl -fsSL -o "$BENCH_DIR/cacheprog.tgz" "$url/cacheprog_${CACHEPROG_VERSION}_${os}_${arch}.tar.gz" || return 1
  curl -fsSL -o "$BENCH_DIR/checksums.txt" "$url/checksums.txt" || return 1
  want="$(grep "cacheprog_${CACHEPROG_VERSION}_${os}_${arch}.tar.gz" "$BENCH_DIR/checksums.txt" | awk '{print $1}')"
  sum="$(shasum -a 256 "$BENCH_DIR/cacheprog.tgz" | awk '{print $1}')"
  [ -n "$want" ] && [ "$want" = "$sum" ] || { echo "checksum mismatch" >&2; return 1; }
  tar -xzf "$BENCH_DIR/cacheprog.tgz" -C "$BENCH_DIR" cacheprog && CACHEPROG_BIN="$BENCH_DIR/cacheprog"
}

start_minio() {
  [ -n "${S3_ENDPOINT:-}" ] && return 0
  S3_KEY="bench$RANDOM$RANDOM"; S3_SECRET="$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 24)"
  mkdir -p "$BENCH_DIR/minio-data/$BUCKET"
  docker rm -f "$CONTAINER" >/dev/null 2>&1
  docker run -d --name "$CONTAINER" -p "127.0.0.1:${MINIO_PORT}:9000" \
    -e MINIO_ROOT_USER="$S3_KEY" -e MINIO_ROOT_PASSWORD="$S3_SECRET" \
    -v "$BENCH_DIR/minio-data:/data" "$MINIO_IMAGE" server /data --address :9000 >/dev/null || return 1
  S3_ENDPOINT="minio+http://127.0.0.1:${MINIO_PORT}"
  for _ in $(seq 1 30); do curl -fsS -o /dev/null "http://127.0.0.1:${MINIO_PORT}/minio/health/ready" && return 0; sleep 1; done
  return 1
}

cleanup() { docker rm -f "$CONTAINER" >/dev/null 2>&1; }
trap cleanup EXIT

fetch_cacheprog || { echo "cannot get cacheprog" >&2; exit 1; }
start_minio || { echo "cannot start MinIO" >&2; exit 1; }

# -toolexec wrapper: counts compile and link invocations (cache misses).
WRAP="$BENCH_DIR/toolexec.sh"
cat >"$WRAP" <<'EOF'
#!/bin/sh
case "$(basename "$1")" in compile|link) echo x >>"$HIVE_BENCH_COUNT" ;; esac
exec "$@"
EOF
chmod +x "$WRAP"

now() { python3 -c 'import time;print(f"{time.time():.3f}")'; }

# run_one STATE RUN PREFIX CMDNAME -> appends "state run cmd seconds invocations"
run_one() {
  local state="$1" run="$2" prefix="$3" name="$4"
  local gocache="$BENCH_DIR/gocache-$state-$run" root="$BENCH_DIR/local-$state-$run"
  local count="$BENCH_DIR/count-$state-$run-$name" t0 t1 n
  : >"$count"
  local -a env_args=(GOCACHE="$gocache" HIVE_BENCH_COUNT="$count" GOFLAGS="-toolexec=$WRAP")
  if [ "$state" != "baseline" ]; then
    env_args+=(GOCACHEPROG="$CACHEPROG_BIN" CACHEPROG_REMOTE_STORAGE_TYPE=s3
      CACHEPROG_S3_ENDPOINT="$S3_ENDPOINT" CACHEPROG_S3_BUCKET="$BUCKET" CACHEPROG_S3_FORCE_PATH_STYLE=true
      CACHEPROG_S3_REGION=us-east-1 CACHEPROG_S3_PREFIX="$prefix" CACHEPROG_S3_ACCESS_KEY_ID="$S3_KEY"
      CACHEPROG_S3_ACCESS_KEY_SECRET="$S3_SECRET" CACHEPROG_ROOT_DIRECTORY="$root"
      CACHEPROG_REMOTE_GET_TIMEOUT="$GET_TIMEOUT" CACHEPROG_MAX_BACKGROUND_WAIT=60s)
    [ "$state" = "warm" ] && env_args+=(CACHEPROG_DISABLE_PUT=true)
  fi
  mkdir -p "$gocache" "$root"
  t0="$(now)"
  case "$name" in
    build) (cd "$REPO_ROOT/src" && env "${env_args[@]}" go build ./... ./crux/... >/dev/null 2>&1) ;;
    race) (cd "$REPO_ROOT/src" && env "${env_args[@]}" CGO_ENABLED=1 go test -race -count=1 -run xxx -exec /usr/bin/true ./pkg/... ./cmd/... ./internal/... ./crux/... ./deploy/... >/dev/null 2>&1) ;;
  esac
  local rc=$?
  t1="$(now)"
  n="$(wc -l <"$count" | tr -d ' ')"
  printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$state" "$run" "$name" "$(python3 -c "print(round($t1-$t0,1))")" "$n" "$rc" >>"$RESULTS"
  echo "$state run $run $name: $(python3 -c "print(round($t1-$t0,1))")s compiles=$n rc=$rc"
  rm -rf "$gocache" "$root"
}

# Warm the module cache once so downloads never count toward compile time.
(cd "$REPO_ROOT/src" && go mod download >/dev/null 2>&1)

for run in $(seq 1 "$RUNS"); do
  for name in build race; do run_one baseline "$run" "" "$name"; done
done
for run in $(seq 1 "$RUNS"); do
  for name in build race; do run_one cold "$run" "bench/cold$run/$name" "$name"; done
done
for run in $(seq 1 "$RUNS"); do
  for name in build race; do run_one warm "$run" "bench/cold1/$name" "$name"; done
done

python3 - "$RESULTS" <<'EOF'
import sys, statistics as st, collections
rows=[l.rstrip('\n').split('\t') for l in open(sys.argv[1])]
d=collections.defaultdict(list); inv={}
for s,r,c,t,n,rc in rows:
    d[(s,c)].append(float(t)); inv.setdefault((s,c),[]).append(int(n))
print("state    cmd    n  p50(s)  min(s)  max(s)  compile+link calls(p50)  hit-rate vs baseline")
for c in ("build","race"):
    base=st.median(inv[("baseline",c)])
    for s in ("baseline","cold","warm"):
        t=d[(s,c)]; n=st.median(inv[(s,c)])
        print(f"{s:9}{c:6} {len(t):2}  {st.median(t):6.1f}  {min(t):6.1f}  {max(t):6.1f}  {n:8.0f}  {100*(1-n/base):5.1f}%")
EOF
