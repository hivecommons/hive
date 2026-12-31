#!/bin/bash
# producer-entrypoint.sh - one-shot producer turn for a hive agent role.
#
# The entry point of a Clanker producer run from a scheduler (a Kubernetes
# CronJob per role, for example). It runs INSTEAD of the contributor relay: no
# WebSocket, no lane polling. One bounded agent turn with the role's producer
# mandate, then exit with a status code:
#   0  turn completed (issues filed, or a clean nothing-to-file), OR the hive
#      is in Drain mode and no turn was run (status=drained), OR the
#      governor's cadence says it is not time (status=cadence_wait) or pauses
#      the role in the current mode (status=governor_paused), OR a lane
#      worker already holds the role's due turn (status=turn_claimed), OR the
#      hive serves no repository for the role this turn (status=no_repos)
#   2  the hive refused the role for this identity (role-trust gate), or its
#      producer check could not be read, or it refused the turn's repository
#      list
#   3  the agent turn failed or hit the turn deadline
#   4  setup failure
#
# Every run ends with one line: PRODUCER_RESULT role=<role> status=<status> ...
#
# DRAIN MODE (hivecommons/hive#26131). A producer turn files issues on GitHub
# with the contributor's own token, so no hive route sees the write and the
# hive cannot stop a scheduled run. This script is therefore the control
# point: before it stages a credential or starts a turn it asks the hive
#   GET /api/contribute/producer-allowed?role=<role>
# and starts nothing unless the answer is allowed=true. While Drain mode is on
# the answer is allowed=false with refusal=producer_drain, and the run exits 0
# with status=drained: a skipped run is the intended outcome, not a failure,
# so the scheduler does not retry it. The next scheduled run asks again, so
# producers resume by themselves when Drain mode ends.
#
# The hive answers from the ROLE's class, not from the fact that this script
# was the launcher: a role that produces work is refused while Drain mode is
# on, and a role that resolves work (dedupe, the duplicate consolidation
# sweep, for example) or one on the hive's Drain exempt list is allowed and
# its turn runs as usual. Nothing has to be set on the job to tell them apart.
#
# GOVERNOR CADENCE (hivecommons/hive#26195). The same answer carries the
# governor's cadence for the role in the hive's current mode (surge, busy,
# quiet, idle), resolved exactly as it is for the hive's own agent of that
# role, and when the role last ran a turn. The hive allows a turn only when
# that cadence has elapsed, so THE SCHEDULER'S SCHEDULE IS ONLY A POLLING
# TICK: run this job every 5 or 10 minutes and the governor decides how often
# a turn really runs. When it is not time the answer is allowed=false with
#   refusal=governor_cadence  -> exit 0, status=cadence_wait next=<time>
#   refusal=governor_paused   -> exit 0, status=governor_paused
# and nothing is staged or started. An allowed answer is itself the start of
# the turn on the hive's side (it returns turn_id), so the role is paced even
# if nothing below reports back. When the hive gave a turn_id this script also
# reports the turn's start and its end, with the issues filed, to
#   POST /api/contribute/role-turn
# so the dashboard shows the turn while it runs, under this host's name, and
# the last one after it. Reports are best effort: a failed
# report never changes the exit code. A hive older than these fields returns
# no turn_id and no governor refusal, and this script then behaves exactly as
# it did before: every scheduled run that is not drained runs a turn.
#
# HIVE_PRODUCER_MAX_ISSUES stays the cap on issues per turn. The governor has
# no per-mode issue cap; it paces how often a turn runs, not how much one
# turn files. The hive may state its own number (governor.producer_max_issues,
# hivecommons/hive#28748): the producer-allowed answer carries it as
# producer_max_issues, and the LOWER of the hive's number and this job's
# HIVE_PRODUCER_MAX_ISSUES is the cap — whoever runs the machine keeps the
# final say. A hive that states no number, or an older hive whose answer has
# no such field, changes nothing.
#
# THE REPOSITORY LIST (hivecommons/hive#28769). The repositories this
# entry point rotates over come from the hive:
# GET /api/contribute/role-repos?role=<role> answers every repository the
# hive manages for the role, minus those a pause holds back entirely; a
# repository whose pull-request or auto-merge setting restricts it (pull
# requests off or workflow-only, auto-merge off) stays in the list —
# open_prs "off" still allows the analyse-comment-file-issues work this
# turn is for — and is named in the answer's restricted field. That list is
# what @@REPOS@@ carries and what the per-run rotation picks @@REPO_OF_RUN@@
# from. HIVE_PRODUCER_REPOS is only the FALLBACK for a hive that cannot be
# reached (or one too old to serve the route), and the turn's log says so
# when it is used. An answer that serves no repository at all is
# authoritative — status=no_repos, no turn — because the hive may have
# paused everything; the fallback never overrides it. The list is resolved
# BEFORE the drain gate below — before any turn is started — so the
# producer-allowed question that starts the turn already names it, and a
# no-repository answer skips the tick without consuming the cadence.
#
# WHICH REPOSITORY (hivecommons/hive#28991). The resolved list — the hive's,
# or the worker-side fallback while the hive cannot be reached — is what the
# producer-allowed question names as repos. While
# governor.producer_repo_weighting is on, the answer carries repo_weighting:
# focus_order (where to work, drawn by how much room each repository has)
# and repos (what the prompt names). Only repositories on the resolved list
# are used. With no repo_weighting in the answer the run rotates over its
# list by the clock, as before.
#
# GitHub writes go through the image's gh wrapper with
# HIVE_AGENT_TOKEN_CACHE (the wrapper's own token-injection mechanism),
# under the contributor identity. The agent turn is launched exactly the
# way the reviewer farm launches its turns in this namespace:
# /work/hive/bin/agent-launch.sh --backend litellm -p "<prompt>".
set -euo pipefail

ROLE="${HIVE_PRODUCER_ROLE:?HIVE_PRODUCER_ROLE is not set}"
CFG="$HOME/.config/hive"
SECRETS_DIR="${HIVE_PRODUCER_SECRETS_DIR:-/opt/clanker-secrets}"
PROMPTS_DIR="${HIVE_PRODUCER_PROMPTS_DIR:-/opt/clanker-prompts}"
WORK="${HIVE_PRODUCER_WORK_DIR:-/work}"
TURN_TIMEOUT_S="${HIVE_PRODUCER_TURN_TIMEOUT_S:-2400}"
MAX_ISSUES="${HIVE_PRODUCER_MAX_ISSUES:-2}"
TURN_LOG="$CFG/producer-turn.log"
# Bound on one turn report to the hive, so a slow hive cannot hold the job.
TURN_REPORT_TIMEOUT_S="${HIVE_PRODUCER_TURN_REPORT_TIMEOUT_S:-15}"

# TURN_ID is the turn the hive started when it allowed this run. Empty until
# then, and for a hive that does not record turns: nothing is reported.
TURN_ID=""
# What the reports say about the turn: its focus repository, and the issues and
# pull requests it opened (space-separated owner/repo#number).
REPO_OF_RUN=""
FILED_ISSUES=""
OPENED_PULLS=""
# The most pull requests from the turn's output that are looked up.
MAX_PULL_LOOKUPS=20
FILED_COUNT=0
VERIFIED_COUNT=0

# report_turn <started|finished> [status]: tell the hive about this turn.
# Best effort, bounded, and silent on the token: the bearer header is written
# for the one call and removed again.
report_turn() {
  [ -n "$TURN_ID" ] || return 0
  local hdr="$CFG/role-turn-header.txt" body code
  body="$(python3 -c 'import json,sys
print(json.dumps({"role":sys.argv[1],"turn_id":sys.argv[2],"phase":sys.argv[3],"status":sys.argv[4],
  "issues_filed":int(sys.argv[5]),"issues_verified":int(sys.argv[6]),
  "instance":sys.argv[7],"repo":sys.argv[8],"issues":sys.argv[9].split(),"pulls":sys.argv[10].split()}))' \
    "$ROLE" "$TURN_ID" "$1" "${2:-}" "$FILED_COUNT" "$VERIFIED_COUNT" "${HOSTNAME:-}" \
    "$REPO_OF_RUN" "$FILED_ISSUES" "$OPENED_PULLS" 2>/dev/null)" || return 0
  printf 'Authorization: Bearer %s\n' "$(cat "$GATE_TOKEN_FILE")" > "$hdr" 2>/dev/null || return 0
  chmod 600 "$hdr"
  code="$(curl -sS -o /dev/null -w '%{http_code}' --max-time "$TURN_REPORT_TIMEOUT_S" \
    -X POST -H @"$hdr" -H 'Content-Type: application/json' -d "$body" \
    "$HIVE_URL/api/contribute/role-turn" 2>/dev/null || echo 000)"
  rm -f "$hdr"
  if [ "$code" = "200" ]; then
    echo "[producer] reported turn $TURN_ID $1 to the hive"
  else
    echo "[producer] could not report turn $TURN_ID $1 to the hive (http $code); the hive still paces the role from when it allowed the turn"
  fi
  return 0
}

result() { # result <status> <exit-code> [extra]
  report_turn finished "$1"
  echo "PRODUCER_RESULT role=$ROLE status=$1 ${3:-}"
  exit "$2"
}

mkdir -p "$CFG" "$WORK"

# Match the relay's agent environment so the image's gh wrapper loads the
# contributor restrictions file and the repo's test-suite guards hold.
export HIVE_AGENT_ID="contributor"
export HIVE_AGENT_SESSION="clanker-producer-${ROLE}"
export HIVE_CONTRIBUTOR_MODE="true"

# ── Contributor config: hub registration and identity (contributor.env +
#    litellm.env from the secrets dir, the staging the relay image uses) ──
cp "$SECRETS_DIR/contributor.env" "$CFG/contributor.env"
cp "$SECRETS_DIR/litellm.env" "$CFG/litellm.env"
chmod 600 "$CFG/contributor.env" "$CFG/litellm.env"
_ENV_BACKEND="${AGENT_BACKEND:-}"
_ENV_MODEL="${AGENT_MODEL:-}"
# shellcheck source=/dev/null
source "$CFG/contributor.env"   # HIVE_HUB, HIVE_REGISTRATION_TOKEN, CONTRIBUTOR_USERNAME
# The container env (clanker-config) owns backend/model; contributor.env
# only supplies hub registration and identity.
[ -n "$_ENV_BACKEND" ] && export AGENT_BACKEND="$_ENV_BACKEND"
[ -n "$_ENV_MODEL" ] && export AGENT_MODEL="$_ENV_MODEL"

# HIVE_URL comes from the clanker-config ConfigMap; derive a fallback from
# HIVE_HUB (wss://host/contribute -> https://host) if it is unset.
if [ -z "${HIVE_URL:-}" ]; then
  HIVE_URL="$(printf '%s' "$HIVE_HUB" | sed -e 's|^wss://|https://|' -e 's|^ws://|http://|' -e 's|/api/contribute/ws$||' -e 's|/contribute$||')"
  export HIVE_URL
fi

# ── Hive knowledge export (best-effort, same contract as the relay) ──
if [ -f /usr/local/bin/lib/knowledge-export.sh ]; then
  # shellcheck source=/dev/null
  source /usr/local/bin/lib/knowledge-export.sh
  AGENT_MD="$HOME/agent.md"
  KNOWLEDGE_EXPORT_URL="$(hub_knowledge_export_urls "$HIVE_HUB" 2>/dev/null | head -1 || true)"
  KNOWLEDGE_EXPORT_TOKEN="$(hub_registration_tokens "$HIVE_REGISTRATION_TOKEN" 2>/dev/null | head -1 || true)"
  if [ -n "$KNOWLEDGE_EXPORT_URL" ] && [ -n "$KNOWLEDGE_EXPORT_TOKEN" ] \
     && fetch_knowledge_export "$KNOWLEDGE_EXPORT_URL" "$AGENT_MD" "$KNOWLEDGE_EXPORT_TOKEN"; then
    link_backend_knowledge "${AGENT_BACKEND:-litellm}" "$AGENT_MD" "$HOME"
    echo "[producer] knowledge export installed (${HIVE_URL})"
  else
    echo "[producer] knowledge export unavailable - continuing without it"
  fi
fi

# ── Role gate: the hive's own admission for this identity + role ──
GATE_TOKEN_FILE="$SECRETS_DIR/reviewer-token"
if [ ! -s "$GATE_TOKEN_FILE" ]; then
  result setup_failed 4 "reason=no-reviewer-token-for-gate"
fi
HDR="$CFG/role-trust-header.txt"
printf 'Authorization: Bearer %s\n' "$(cat "$GATE_TOKEN_FILE")" > "$HDR"
chmod 600 "$HDR"
GATE_CODE="$(curl -sS -o "$CFG/role-trust.json" -w '%{http_code}' \
  -H @"$HDR" "$HIVE_URL/api/contribute/role-trust?role=$ROLE" 2>/dev/null || echo 000)"
if [ "$GATE_CODE" != "200" ]; then
  rm -f "$HDR"
  result refused 2 "reason=role-trust-http-$GATE_CODE"
fi
GATE_VERDICT="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("allowed"))' "$CFG/role-trust.json" 2>/dev/null || echo parse-error)"
if [ "$GATE_VERDICT" != "True" ]; then
  GATE_REASON="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("reason") or "no reason given")' "$CFG/role-trust.json" 2>/dev/null || echo "unparseable gate answer")"
  rm -f "$HDR"
  echo "[producer] hive refused role $ROLE: $GATE_REASON"
  result refused 2 "reason=$GATE_REASON"
fi
echo "[producer] role gate passed: $ROLE (identity $(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("github_username"))' "$CFG/role-trust.json" 2>/dev/null || echo unknown))"

# ── Rotation: the hive's managed repositories, one per run ──────────────────
# The list is the hive's own (hivecommons/hive#28769): every repository the
# hive manages for this role, minus those a pause holds back entirely; a
# repository whose pull-request or auto-merge setting restricts it (pull
# requests off or workflow-only, auto-merge off) stays in the list and is
# named with its setting so the log can say which writes are held. A worker-side
# HIVE_PRODUCER_REPOS is only the FALLBACK for a hive that cannot be reached
# (or one too old to serve the list), and the turn's log says so when it is
# used; when the hive answers, the worker-side list is not consulted, so a
# hand-kept list can no longer silently drop managed repositories. The list is
# resolved here, BEFORE the drain gate below, for two reasons: a role the hive
# covers nowhere this turn starts no turn at all (no cadence is consumed for
# the skip), and the producer-allowed question that starts the turn names the
# resolved list, so the hive's repo weighting weighs the repositories this
# run really rotates over (hivecommons/hive#28991).
REPOS_JSON="$CFG/role-repos.json"
REPOS_HDR="$CFG/role-repos-header.txt"
printf 'Authorization: Bearer %s\n' "$(cat "$GATE_TOKEN_FILE")" > "$REPOS_HDR"
chmod 600 "$REPOS_HDR"
REPOS_CODE="$(curl -sS -o "$REPOS_JSON" -w '%{http_code}' --max-time "$TURN_REPORT_TIMEOUT_S" \
  -H @"$REPOS_HDR" "$HIVE_URL/api/contribute/role-repos?role=$ROLE" 2>/dev/null || echo 000)"
rm -f "$REPOS_HDR"
# REPOS_ANSWERED is set only when the hive returned a readable JSON object:
# that answer is authoritative (including an empty repository list). A 200
# whose body does not parse as a JSON object is treated as unreachable, not
# as "no repositories", so the fallback below cannot mistake a broken answer
# for a hive that covers nothing (the lane worker's adapter guards the same
# shape).
REPOS_ANSWERED=""
HIVE_REPOS_RESOLVED=""
HIVE_REPOS_RESTRICTED=""
if [ "$REPOS_CODE" = "200" ]; then
  REPOS_ANSWERED="$(python3 -c 'import json,sys
try:
    d = json.load(open(sys.argv[1]))
    print("yes" if isinstance(d, dict) else "")
except Exception:
    print("")' "$REPOS_JSON" 2>/dev/null || true)"
fi
if [ -n "$REPOS_ANSWERED" ]; then
  REPOS_REFUSAL="$(python3 -c 'import json,sys
d = json.load(open(sys.argv[1]))
print(d.get("refusal") or "")' "$REPOS_JSON" 2>/dev/null || true)"
  if [ -n "$REPOS_REFUSAL" ]; then
    rm -f "$HDR"
    echo "[producer] the hive refused the repository list for $ROLE: $REPOS_REFUSAL"
    result refused 2 "reason=role-repos-$REPOS_REFUSAL"
  fi
  HIVE_REPOS_RESOLVED="$(python3 -c 'import json,sys
d = json.load(open(sys.argv[1]))
print(",".join(r for r in (d.get("repos") or []) if r))' "$REPOS_JSON" 2>/dev/null || true)"
  HIVE_REPOS_RESTRICTED="$(python3 -c 'import json,sys
d = json.load(open(sys.argv[1]))
print("; ".join("%s (%s)" % (r.get("repo"), r.get("setting")) for r in (d.get("restricted") or [])))' "$REPOS_JSON" 2>/dev/null || true)"
fi
if [ -n "$HIVE_REPOS_RESOLVED" ]; then
  echo "[producer] repositories from the hive: $HIVE_REPOS_RESOLVED"
  if [ -n "$HIVE_REPOS_RESTRICTED" ]; then
    echo "[producer] the hive restricts these managed repositories (a pause holds one out of the rotation; the other settings hold back writes only): $HIVE_REPOS_RESTRICTED"
  fi
  # The hive's list wins over any worker-side value: a hand-kept list may
  # not narrow the hive's coverage (#28769).
  HIVE_PRODUCER_REPOS="$HIVE_REPOS_RESOLVED"
elif [ -n "$REPOS_ANSWERED" ]; then
  # The hive answered and covers nothing for this role: an authoritative
  # empty list, not an outage, so the worker-side fallback must NOT override
  # it (the hive may have paused every repository). A quiet skip, like a
  # drained run: the next scheduled tick asks again.
  echo "[producer] the hive serves no repository for $ROLE this turn${HIVE_REPOS_RESTRICTED:+ (restricted: $HIVE_REPOS_RESTRICTED)}; not running a turn"
  rm -f "$HDR"
  result no_repos 0 "reason=hive-serves-no-repository-for-$ROLE"
elif [ -n "${HIVE_PRODUCER_REPOS:-}" ]; then
  echo "[producer] the hive's repository list is unavailable (http $REPOS_CODE); falling back to the worker-side HIVE_PRODUCER_REPOS: $HIVE_PRODUCER_REPOS"
else
  echo "[producer] the hive's repository list is unavailable (http $REPOS_CODE) and no worker-side HIVE_PRODUCER_REPOS is set"
  rm -f "$HDR"
  result setup_failed 4 "reason=no-repositories-http-$REPOS_CODE"
fi
# Indexed by epoch minute so each scheduled run (roles fire at different
# minutes) lands on a different repository and the pattern shifts each run.
IFS=',' read -r -a REPOS <<< "$HIVE_PRODUCER_REPOS"
REPO_OF_RUN="${REPOS[$(( $(date -u +%s) / 60 % ${#REPOS[@]} ))]}"

# ── Drain gate: may a producer turn start now? (hivecommons/hive#26131) ──
# Asked before any GitHub credential is staged, so a drained run holds none.
#   allowed=true                      -> run the turn
#   allowed=false, producer_drain     -> exit 0, status=drained, no turn
#   allowed=false, governor_cadence   -> exit 0, status=cadence_wait, no turn
#   allowed=false, governor_paused    -> exit 0, status=governor_paused, no
#                                        turn (governor_cadence_invalid too)
#   allowed=false, turn_claimed       -> exit 0, status=turn_claimed, no
#                                        turn: a lane worker holds the role's
#                                        due turn (hivecommons/hive#26319),
#                                        so this run skips it and asks again
#                                        on the next tick
#   allowed=false, anything else      -> exit 2, the hive's own reason
#   404                               -> a hive older than the check: it has
#                                        no Drain answer to give, so the turn
#                                        runs as it did before the check
#   any other failure                 -> exit 2: a hive that cannot answer
#                                        may be the stalled hive Drain mode is
#                                        for, so the turn is not started blind
DRAIN_JSON="$CFG/producer-allowed.json"
DRAIN_CODE="$(curl -sS -o "$DRAIN_JSON" -w '%{http_code}' \
  -H @"$HDR" "$HIVE_URL/api/contribute/producer-allowed?role=$ROLE&repos=$(printf '%s' "${HIVE_PRODUCER_REPOS:-}" | tr -d '[:space:]')" 2>/dev/null || echo 000)"
rm -f "$HDR"
drain_field() { # drain_field <dotted.key> ; one line, "" when absent or unreadable
  python3 -c 'import json,sys
v=json.load(open(sys.argv[1]))
for key in sys.argv[2].split("."):
    v=v.get(key) if isinstance(v,dict) else None
print("" if v is None else " ".join(str(v).split()))' "$DRAIN_JSON" "$1" 2>/dev/null || true
}
if [ "$DRAIN_CODE" = "404" ]; then
  echo "[producer] this hive has no producer-allowed check (older hive): Drain mode cannot be honoured, starting the turn"
elif [ "$DRAIN_CODE" != "200" ]; then
  result refused 2 "reason=producer-allowed-http-$DRAIN_CODE"
else
  DRAIN_ALLOWED="$(drain_field allowed)"
  if [ "$DRAIN_ALLOWED" != "True" ]; then
    DRAIN_REFUSAL="$(drain_field refusal)"
    DRAIN_REASON="$(drain_field reason)"
    if [ "$DRAIN_REFUSAL" = "producer_drain" ]; then
      DRAIN_UNTIL="$(drain_field drain.until)"
      echo "[producer] Drain mode is on: not starting a $ROLE turn. ${DRAIN_REASON:-the hive gave no reason}"
      result drained 0 "until=${DRAIN_UNTIL:-none}"
    fi
    # A lane worker holds the role's due turn (hivecommons/hive#26319 step
    # 5): the turn is that worker's claim, so this run is a skip, not a
    # failure, and the next tick asks again once the claim is released.
    if [ "$DRAIN_REFUSAL" = "turn_claimed" ]; then
      echo "[producer] a lane worker already holds the $ROLE due turn: not starting it here. ${DRAIN_REASON:-the hive gave no reason}"
      result turn_claimed 0 "reason=${DRAIN_REASON:-lane-worker-holds-the-turn}"
    fi
    # hivecommons/hive#26195: the governor's cadence. Not a failure and not
    # a retry: the next scheduled tick asks again.
    case "$DRAIN_REFUSAL" in
      governor_cadence|governor_paused|governor_cadence_invalid)
        GOV_MODE="$(drain_field mode)"
        GOV_CADENCE="$(drain_field cadence.cadence)"
        GOV_NEXT="$(drain_field next_allowed_at)"
        GOV_STATUS="governor_paused"
        [ "$DRAIN_REFUSAL" = "governor_cadence" ] && GOV_STATUS="cadence_wait"
        echo "[producer] governor cadence: not starting a $ROLE turn. ${DRAIN_REASON:-the hive gave no reason}"
        result "$GOV_STATUS" 0 "next=${GOV_NEXT:-none} mode=${GOV_MODE:-unknown} cadence=${GOV_CADENCE:-unknown} refusal=$DRAIN_REFUSAL"
        ;;
    esac
    echo "[producer] hive refused a $ROLE producer turn: ${DRAIN_REASON:-unparseable producer-allowed answer}"
    result refused 2 "reason=${DRAIN_REASON:-unparseable-producer-allowed-answer}"
  fi
  DRAIN_ON="$(drain_field drain.engaged)"
  if [ "$DRAIN_ON" = "True" ]; then
    DRAIN_CLASS="$(drain_field queue_effect)"
    DRAIN_EXEMPT="$(drain_field exemption)"
    echo "[producer] Drain mode is on, and the hive allows this $ROLE turn (class=${DRAIN_CLASS:-unknown}${DRAIN_EXEMPT:+ exemption=$DRAIN_EXEMPT})"
  fi
  echo "[producer] producer check passed: $ROLE"
  # The allowed answer started this turn on the hive; from here every exit
  # reports how it ended. No turn_id: a hive that does not record turns.
  TURN_ID="$(drain_field turn_id)"
  if [ -n "$TURN_ID" ]; then
    echo "[producer] governor: mode=$(drain_field mode) cadence=$(drain_field cadence.cadence) enforced=$(drain_field cadence.enforced) turn=$TURN_ID"
  fi
fi

# ── Hive issue cap (hivecommons/hive#28748) ──
# The producer-allowed answer carries the hive's producer_max_issues for this
# role (empty when the hive states no number, when the check was skipped as a
# 404 on an older hive, or when the answer is unreadable). The LOWER of it and
# the job's own HIVE_PRODUCER_MAX_ISSUES is the cap, so whoever runs the
# machine keeps the final say.
GOV_MAX_ISSUES="$(drain_field producer_max_issues)"
case "$GOV_MAX_ISSUES" in ''|*[!0-9]*) GOV_MAX_ISSUES="" ;; esac
if [ -n "$GOV_MAX_ISSUES" ] && [ "$GOV_MAX_ISSUES" -gt 0 ]; then
  if [ "$GOV_MAX_ISSUES" -lt "$MAX_ISSUES" ]; then
    echo "[producer] hive producer_max_issues=$GOV_MAX_ISSUES caps this turn below the job's HIVE_PRODUCER_MAX_ISSUES=$MAX_ISSUES"
    MAX_ISSUES="$GOV_MAX_ISSUES"
  else
    echo "[producer] hive producer_max_issues=$GOV_MAX_ISSUES; the job's own cap $MAX_ISSUES stays (the lower wins)"
  fi
fi

# ── GitHub credential: the gh wrapper's own token-cache mechanism ──
GH_CACHE="$CFG/producer-gh-token.cache"
cp "$GATE_TOKEN_FILE" "$GH_CACHE"
chmod 600 "$GH_CACHE"
export HIVE_AGENT_TOKEN_CACHE="$GH_CACHE"
unset GH_TOKEN GITHUB_TOKEN || true

# The agent's plain `gh` must just work (hivecommons/hive#28668): contributor
# shells are credential-scrubbed, so the launcher, not the prompt, supplies the
# token. A `gh` shim first on PATH reads the token file and runs the next `gh`
# (the image's wrapper) with it for that one call, scrub bypassed. The turn's
# prompt never names a token variable, a token file or a scrub bypass.
REAL_GH="$(command -v gh || true)"
if [ -n "$REAL_GH" ]; then
  GH_SHIM_DIR="$CFG/gh-shim"
  mkdir -p "$GH_SHIM_DIR"
  cat > "$GH_SHIM_DIR/gh" <<SHIMEOF
#!/bin/bash
exec env -u BASH_ENV -u ENV GH_TOKEN="\$(cat '${GH_CACHE}')" '${REAL_GH}' "\$@"
SHIMEOF
  chmod 700 "$GH_SHIM_DIR/gh"
  export PATH="$GH_SHIM_DIR:$PATH"
fi

# ── Git identity + credential helper (push only redteam corpus PRs) ──
GIT_USER="${CONTRIBUTOR_USERNAME:-${HIVE_CONTRIBUTOR_USERNAME:-}}"
if [ -z "$GIT_USER" ]; then
  result setup_failed 4 "reason=no-contributor-username"
fi
git config --global user.name "$GIT_USER"
git config --global user.email "${GIT_USER}@users.noreply.github.com"
CRED="$CFG/git-credential-producer.sh"
cat > "$CRED" <<CREDEOF
#!/bin/bash
echo "username=${GIT_USER}"
echo "password=\$(cat '${GH_CACHE}')"
CREDEOF
chmod 700 "$CRED"
# Scoped to github.com: the helper hands out the contributor's GitHub token,
# so it must answer no other host the turn's git may contact.
git config --global credential.https://github.com.helper "$CRED"

# ── Seed the claude CLI config exactly as the container entrypoint does ──
python3 - <<'SEEDCLAUDE' 2>/dev/null || true
import json, os
home = os.path.expanduser('~')
cj = os.path.join(home, '.claude.json')
d = {}
if os.path.exists(cj):
    try:
        with open(cj) as f: d = json.load(f)
    except Exception: d = {}
d['hasCompletedOnboarding'] = True
d['autoUpdates'] = False
d['installMethod'] = 'npm'
key = os.environ.get('ANTHROPIC_API_KEY', '')
if key:
    resp = d.setdefault('customApiKeyResponses', {'approved': [], 'rejected': []})
    approved = resp.setdefault('approved', [])
    for k in (key, key[-20:]):
        if k and k not in approved: approved.append(k)
with open(cj, 'w') as f: json.dump(d, f, indent=2)
os.chmod(cj, 0o600)
cd = os.path.join(home, '.claude')
sp = os.path.join(cd, 'settings.json')
settings = {}
if os.path.exists(sp):
    try:
        with open(sp) as f: settings = json.load(f)
    except Exception: raise SystemExit(0)
    if not isinstance(settings, dict): raise SystemExit(0)
settings['skipDangerousModePermissionPrompt'] = True
os.makedirs(cd, exist_ok=True)
tmp = sp + '.tmp'
with open(tmp, 'w') as f: json.dump(settings, f, indent=2)
os.chmod(tmp, 0o600)
os.replace(tmp, sp)
SEEDCLAUDE

# ── Clone the hive repo for bin/agent-launch.sh (same as the reviewer farm) ──
REPO_URL="${CLANKER_REPO_URL:-https://github.com/hivecommons/hive.git}"
REPO_REF="${CLANKER_REPO_REF:-v6}"
if [ ! -d "$WORK/hive/.git" ]; then
  echo "[producer] cloning $REPO_URL (@$REPO_REF)"
  git clone --depth 1 --branch "$REPO_REF" "$REPO_URL" "$WORK/hive"
fi

# ── Weighting: the hive favours repositories with room (hivecommons/hive#28991) ──
# weighted_repos <key>: that list of the answer's repo_weighting, comma-joined,
# kept to the run's resolved repositories. "" when the hive sent none.
weighted_repos() {
  python3 -c 'import json,sys
own=[r.strip() for r in sys.argv[2].split(",")]
sent=(json.load(open(sys.argv[1])).get("repo_weighting") or {}).get(sys.argv[3]) or []
print(",".join(r for r in sent if r in own))' "$DRAIN_JSON" "$HIVE_PRODUCER_REPOS" "$1" 2>/dev/null || true
}
PROMPT_REPOS="$HIVE_PRODUCER_REPOS"
FOCUS_ORDER="$(weighted_repos focus_order)"
WEIGHTED_REPOS="$(weighted_repos repos)"
if [ -n "$FOCUS_ORDER" ] && [ -n "$WEIGHTED_REPOS" ]; then
  REPO_OF_RUN="${FOCUS_ORDER%%,*}"
  PROMPT_REPOS="$WEIGHTED_REPOS"
  # A repository that is held back still gets a turn now and then.
  case ",$PROMPT_REPOS," in *",$REPO_OF_RUN,"*) ;; *) PROMPT_REPOS="$REPO_OF_RUN,$PROMPT_REPOS" ;; esac
  echo "[producer] the hive weighs repositories: focus=$REPO_OF_RUN prompt=$PROMPT_REPOS"
fi

# ── Render the role's producer prompt ──
PROMPT_FILE="$PROMPTS_DIR/$ROLE.md"
if [ ! -f "$PROMPT_FILE" ]; then
  result setup_failed 4 "reason=no-producer-prompt-for-$ROLE"
fi
PROMPT_OUT="$CFG/producer-prompt.md"
sed -e "s|@@ROLE@@|$ROLE|g" \
    -e "s|@@REPOS@@|$PROMPT_REPOS|g" \
    -e "s|@@REPO_OF_RUN@@|$REPO_OF_RUN|g" \
    -e "s|@@MAX_ISSUES@@|$MAX_ISSUES|g" \
    -e "s|@@USERNAME@@|$GIT_USER|g" \
    -e "s|@@HIVE_URL@@|$HIVE_URL|g" \
    "$PROMPT_FILE" > "$PROMPT_OUT"

# ── One agent turn, the same launch the reviewer farm uses ──
# shellcheck source=/dev/null
. "$CFG/litellm.env"
cd "$WORK"
echo "[producer] starting one $ROLE turn (focus=$REPO_OF_RUN cap=$MAX_ISSUES timeout=${TURN_TIMEOUT_S}s model=${AGENT_MODEL:-auto})"
TURN_STARTED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
report_turn started running
set +e
if command -v timeout >/dev/null 2>&1; then
  timeout --kill-after=30 "$TURN_TIMEOUT_S" \
    "$WORK/hive/bin/agent-launch.sh" --backend litellm -p "$(cat "$PROMPT_OUT")" 2>&1 | tee "$TURN_LOG"
  TURN_RC="${PIPESTATUS[0]}"
else
  # No inner timeout available: the Job's activeDeadlineSeconds is the bound.
  "$WORK/hive/bin/agent-launch.sh" --backend litellm -p "$(cat "$PROMPT_OUT")" 2>&1 | tee "$TURN_LOG"
  TURN_RC="${PIPESTATUS[0]}"
fi
set -e

# ── Account for what was filed (the prompt's FILED: contract) ──
# The gh wrapper does not inject the cache token in contributor mode, so
# the verification call uses the same inline GH_TOKEN form the relay uses
# when it spawns a task CLI (contributor-relay.js task env).
while IFS= read -r line; do
  [ -n "$line" ] || continue
  ref="${line#FILED: }"
  [ "$ref" = "none" ] && continue
  FILED_COUNT=$((FILED_COUNT + 1))
  repo="${ref%#*}"; num="${ref#*#}"
  if GH_TOKEN="$(cat "$GH_CACHE")" gh issue view "$num" --repo "$repo" --json url >/dev/null 2>&1; then
    VERIFIED_COUNT=$((VERIFIED_COUNT + 1))
    FILED_ISSUES="$FILED_ISSUES $ref"
    echo "[producer] verified $ref"
  else
    echo "[producer] UNVERIFIED $ref (gh issue view failed)"
  fi
done < <(grep '^FILED: ' "$TURN_LOG" || true)

# The FILED: contract names issues only. A pull request the turn opened is one
# its output links, by this contributor, created since the turn began: a link
# to anybody else's or to an older one is only a mention.
while IFS= read -r url; do
  [ -n "$url" ] || continue
  opened="$(GH_TOKEN="$(cat "$GH_CACHE")" gh pr view "$url" --json author,createdAt \
    --jq '.author.login + " " + .createdAt' 2>/dev/null || true)"
  created="${opened#* }"
  if [ "${opened%% *}" = "$GIT_USER" ] && [[ "$created" > "$TURN_STARTED_AT" ]]; then
    ref="${url#https://github.com/}"
    OPENED_PULLS="$OPENED_PULLS ${ref%/pull/*}#${ref##*/}"
    echo "[producer] opened ${ref%/pull/*}#${ref##*/}"
  fi
done < <(grep -oE 'https://github\.com/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/pull/[0-9]+' "$TURN_LOG" | sort -u | head -n "$MAX_PULL_LOOKUPS" || true)

if [ "$TURN_RC" -eq 124 ] || [ "$TURN_RC" -eq 137 ]; then
  result turn_timeout 3 "filed=$FILED_COUNT verified=$VERIFIED_COUNT"
elif [ "$TURN_RC" -ne 0 ]; then
  result turn_failed 3 "agent_rc=$TURN_RC filed=$FILED_COUNT verified=$VERIFIED_COUNT"
fi
result ok 0 "filed=$FILED_COUNT verified=$VERIFIED_COUNT focus=$REPO_OF_RUN"
