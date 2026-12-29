#!/bin/bash
# Read-only recorder for the stillness harness: GETs only, from a hive you are allowed to read.
#   ./record.sh <hive base url> <out dir> [snapshots]
# Writes <out>/st-NN.json (the tracker, every 45 s), <out>/sse.raw (the event stream, timestamped)
# and <out>/cache/ (one body per API path the dashboard reads). HIVE_TOKEN, when set, is sent as a
# bearer token. The recording holds the hive's data: do not commit it.
set -euo pipefail
H="${1:?hive base url}"; OUT="${2:?output directory}"; N="${3:-28}"
mkdir -p "$OUT/cache"
AUTH=(); if [ -n "${HIVE_TOKEN:-}" ]; then AUTH=(-H "Authorization: Bearer $HIVE_TOKEN"); fi
get() { curl -s -m 40 "${AUTH[@]}" "$H$1"; }
# the event stream, each line prefixed with seconds since the start
( start=$(date +%s); curl -s -N -m $((N * 45 + 30)) "${AUTH[@]}" "$H/api/events" | while IFS= read -r line; do printf '%s\t%s\n' "$(( $(date +%s) - start ))" "$line"; done > "$OUT/sse.raw" ) &
# the API paths the page reads on load, taken from the page itself
get / | grep -o "fetch(['\"]/api/[A-Za-z0-9_./-]*" | sed "s/fetch(['\"]//" | sort -u | while read -r p; do
  case "$p" in *token*|*login*|*logout*|*oauth*|*secret*|*keys*|*restart*|*upgrade*|*events*) continue;; esac
  key=$(python3 -c "import sys,urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=''))" "$p")
  code=$(curl -s -m 40 "${AUTH[@]}" -o "$OUT/cache/$key" -w '%{http_code}|%{content_type}' "$H$p") || continue
  printf '{"status":%s,"type":"%s","path":"%s"}' "${code%%|*}" "${code##*|}" "$p" > "$OUT/cache/$key.meta"
done
for i in $(seq -w 1 "$N"); do get /api/stage-tracker > "$OUT/st-$i.json"; sleep 45; done
wait
