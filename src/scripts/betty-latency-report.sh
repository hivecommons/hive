#!/usr/bin/env bash
# betty-latency-report.sh - measure Betty's voice answer latency from a live
# meeting's persona_timings (GET /api/meetings/{id}, live.persona_timings).
#
# Reports, for the spoken answers the meeting actually delivered:
#   - heard-to-answer (answer_ms), the perceived wait, p50/p95
#   - heard-to-first-audio (speech_start_ms), p50/p95
#   - the stage split (retrieval, model, prompt bytes, snippets)
#   - how many answers a direct source or the retrieval cache served
#
# Usage:
#   src/scripts/betty-latency-report.sh --local http://localhost:3002 \
#       --token "$DASHBOARD_TOKEN" --meeting mtg-123
#   src/scripts/betty-latency-report.sh --from-file /tmp/meeting.json
#
# Targets: p50 answer < 3000 ms, p95 < 6000 ms, first audio < 1500 ms.
set -euo pipefail

local_url=""
token=""
meeting=""
file=""
json_mode=0

usage() {
  cat <<'USAGE'
Usage: src/scripts/betty-latency-report.sh [options]

Options:
  --local <url>       Hive dashboard URL (for example http://localhost:3002)
  --token <token>     Dashboard bearer token
  --meeting <id>      Meeting id to read
  --from-file <file>  Read a saved GET /api/meetings/{id} payload instead
  --json              Print the aggregate as JSON
  -h, --help          Show this help
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --local) local_url=${2:?}; shift 2 ;;
    --token) token=${2:-}; shift 2 ;;
    --meeting) meeting=${2:?}; shift 2 ;;
    --from-file) file=${2:?}; shift 2 ;;
    --json) json_mode=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

tmp=""
cleanup() { if [ -n "$tmp" ]; then rm -f "$tmp"; fi; }
trap cleanup EXIT

if [ -n "$file" ]; then
  payload=$file
else
  [ -n "$local_url" ] && [ -n "$meeting" ] || { usage >&2; exit 2; }
  tmp=$(mktemp)
  url="${local_url%/}/api/meetings/${meeting}"
  auth=()
  [ -n "$token" ] && auth=(-H "Authorization: Bearer ${token}" -H "X-Hive-Internal: ${token}")
  if ! curl -sS "${auth[@]}" "$url" >"$tmp"; then
    echo "request failed: $url" >&2
    exit 1
  fi
  payload=$tmp
fi

command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }

agg=$(jq -f /dev/stdin "$payload" <<'JQ'
def pct($p):
  sort as $s
  | ($s | length) as $n
  | if $n == 0 then 0
    else $s[([(($n * $p / 100) | ceil) - 1, 0] | max)]
    end;

[.live.persona_timings[]? | select(.trigger == "addressed" or .trigger == "question" or .trigger == "intro" or .trigger == "follow_up")]
| map(select(.kind == "voice"))
| map(. + {first_audio: (if (.speech_start_ms // 0) > 0 then .speech_start_ms else null end)})
| . as $a
| {
    answers: ($a | length),
    p50_answer_ms: ($a | map(.answer_ms) | pct(50)),
    p95_answer_ms: ($a | map(.answer_ms) | pct(95)),
    max_answer_ms: ($a | map(.answer_ms) | max // 0),
    p50_first_audio_ms: (if ($a | map(select(.first_audio != null)) | length) == 0 then null else ($a | map(select(.first_audio != null) | .first_audio) | pct(50)) end),
    p95_first_audio_ms: (if ($a | map(select(.first_audio != null)) | length) == 0 then null else ($a | map(select(.first_audio != null) | .first_audio) | pct(95)) end),
    p50_retrieve_ms: ($a | map(.retrieve_ms // 0) | map(select(. > 0)) | pct(50)),
    p50_model_ms: ($a | map(.model_ms // 0) | map(select(. > 0)) | pct(50)),
    p95_model_ms: ($a | map(.model_ms // 0) | map(select(. > 0)) | pct(95)),
    mean_prompt_bytes: (($a | map(.prompt_bytes // 0) | add // 0) / (($a | length) | if . == 0 then 1 else . end) | floor),
    mean_snippets: (($a | map(.snippet_count // 0) | add // 0) / (($a | length) | if . == 0 then 1 else . end) | floor),
    over_budget: ($a | map(select(.over_budget == true)) | length),
    direct: ($a | map(select(.source == "direct")) | length),
    cache_hits: ($a | map(select(.cache_hit == true)) | length),
    by_source: ($a | group_by(.source) | map({source: .[0].source, answers: length}) | sort_by(-.answers)),
    by_trigger: ($a | group_by(.trigger) | map({trigger: .[0].trigger, answers: length}) | sort_by(-.answers))
  }
JQ
)

if [ "$json_mode" = 1 ]; then
  printf '%s\n' "$agg"
  exit 0
fi

printf '%s\n' "$agg" | jq -r '
  def ms: tostring + " ms";
  "answers (spoken): \(.answers)",
  "heard to answer:  p50 \(.p50_answer_ms | ms), p95 \(.p95_answer_ms | ms), max \(.max_answer_ms | ms)   target p50 < 3000, p95 < 6000",
  (if .p50_first_audio_ms == null then "heard to first audio: not reported by this meeting" else "heard to first audio: p50 \(.p50_first_audio_ms | ms), p95 \(.p95_first_audio_ms | ms)   target < 1500" end),
  "stages: retrieve p50 \(.p50_retrieve_ms | ms), model p50 \(.p50_model_ms | ms) / p95 \(.p95_model_ms | ms)",
  "context: \(.mean_prompt_bytes) prompt bytes, \(.mean_snippets) snippets per answer (mean)",
  "over budget: \(.over_budget)   direct: \(.direct)   cache hits: \(.cache_hits)",
  "by source: " + ([.by_source[] | "\(.source)=\(.answers)"] | join(", "))
'
