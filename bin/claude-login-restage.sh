# shellcheck shell=bash
# Sourced by `just contribute-hive claude` (container mode). Stages the host's
# Claude login into the contributor container WITHOUT its rotating refresh
# token (#22403), and keeps that borrowed access token current while the
# container runs (#22412).
#
# The host's ~/.claude/.credentials.json owns the login and the host's own
# Claude Code is its only refresh holder. The container gets a copy that holds
# the claudeAiOauth access token and its expiry only. Without #22412 that copy
# was fixed at launch, so a task that outlived the access token stopped at
# "Login expired · Please run /login". claude_restage_watch polls the host's
# file and, when the host holds a newer access token, rewrites the staged copy
# in the same refresh-less form. Claude Code (2.1.x) checks the mtime of
# ~/.claude/.credentials.json and drops its cached login when it changes, which
# is how several sessions on one machine share a login; the container's Claude
# Code picks up the re-staged token the same way.
#
# None of these functions print token material: jq's output goes to files or
# is a fixed state word, and its errors are discarded.

# claude_refreshless_login <host-credentials> <staged-credentials> : write the
# container's copy of the Claude login: the claudeAiOauth block WITHOUT
# refreshToken and refreshTokenExpiresAt, and nothing else from the file.
#
# The write is atomic: a temporary file, mode 0600, renamed over the target.
# The staged directory is the bind-mount source, so the rename is visible
# inside the running container, and Claude Code never reads a half-written
# file. The temporary file is made one level up, in the stage root (see
# claude_restage_scratch_dir), never in the container-writable staged
# directory. Fails closed: without jq, without a private stage root, or for a
# file that is not a login with an access token, the target is left as it was
# (not replaced by a copy that still carries the refresh token) and 1 is
# returned.
claude_refreshless_login() {
  local src="$1" dst="$2" scratch tmp
  command -v jq >/dev/null 2>&1 || return 1
  [ -f "$src" ] || return 1
  # The staged dir is writable from inside the container: never write
  # through a symlink or into a directory planted at the target (#22412).
  if [ -L "$dst" ] || [ -d "$dst" ]; then return 1; fi
  scratch="$(claude_restage_scratch_dir "$dst")" || return 1
  tmp="$(umask 077; mktemp "${scratch}/.claude-restage.XXXXXX" 2>/dev/null)" || return 1
  if ( umask 077; jq -ce '.claudeAiOauth as $o | select(($o | type) == "object" and (($o.accessToken // "") | type) == "string" and ($o.accessToken // "") != "") | {claudeAiOauth: ($o | del(.refreshToken, .refreshTokenExpiresAt))}' "$src" > "$tmp" 2>/dev/null ) \
     && chmod 600 "$tmp" 2>/dev/null && claude_restage_rename "$tmp" "$dst"; then
    return 0
  fi
  rm -f "$tmp"
  return 1
}

# claude_restage_scratch_dir <staged-credentials> : print the directory that
# holds the temporary file: the physical parent of the staged directory. For
# the launcher that is its stage root, created 0700 and never mounted, so the
# container has no path to it. A temporary file inside the container-writable
# staged directory could be swapped for a symlink between mktemp and the
# write, which would then truncate and overwrite any host file the symlink
# names (#22436). The stage root is on the staged file's filesystem, so the
# rename is still a single rename(2). Fails (1) unless that directory exists,
# is owned by the current user and is neither group- nor world-writable.
claude_restage_scratch_dir() {
  local staged_dir root loose
  staged_dir="$(cd -P "$(dirname "$1")" 2>/dev/null && pwd)" || return 1
  root="$(dirname "$staged_dir")"
  [ "$root" != "$staged_dir" ] && [ -d "$root" ] && [ -O "$root" ] || return 1
  loose="$(find "$root" -prune \( -perm -0020 -o -perm -0002 \) -print 2>/dev/null)" || return 1
  [ -z "$loose" ] || return 1
  printf '%s\n' "$root"
}

# claude_restage_rename <tmp> <dst> : rename <tmp> over <dst> without
# following a symlink to a directory at <dst>, which plain `mv -f` would move
# <tmp> into. This closes the window between the check above and the rename.
# GNU mv takes -T, BSD/macOS mv takes -h; with neither, the write fails closed.
claude_restage_rename() {
  mv -fT "$1" "$2" 2>/dev/null || mv -fh "$1" "$2" 2>/dev/null
}

# claude_restage_state <host-credentials> <staged-credentials> [now-ms] :
# prints one line, "<state> <host-expires-at-ms> <staged-expires-at-ms>", and
# never a token. expiresAt 0 means the token carries no recorded expiry; -1
# means the file has no usable access token. States:
#   newer        the host holds a different, unexpired access token, and the
#                staged one expires earlier, has expired, has no recorded
#                expiry or is gone: re-stage it.
#   current      the staged copy already holds the host's access token.
#   host-expired the host's access token has expired (or the host file has no
#                login), so there is nothing newer to stage.
#   kept         the staged copy holds a different, unexpired token that
#                expires no earlier than the host's, e.g. from a /login done
#                inside the container for this run: leave it alone.
#   unknown      jq is missing.
# shellcheck disable=SC2016 # jq variables, not shell ones
CLAUDE_RESTAGE_STATE_JQ='
def tok(x): (x.claudeAiOauth // {}) as $o
  | if ($o | type) == "object" and (($o.accessToken // "") | type) == "string" and ($o.accessToken // "") != "" then $o else null end;
def exp(o): if o == null then -1 else ((o.expiresAt // 0) | if type == "number" then . else 0 end) end;
def live(o): o != null and (exp(o) == 0 or exp(o) >= $now);
tok(.) as $h
| (($sf[0] // {}) | if type == "object" then . else {} end) as $s
| tok($s) as $st
| (if $h == null or (live($h) | not) then "host-expired"
   elif $st != null and $st.accessToken == $h.accessToken then "current"
   elif $st == null or (live($st) | not) or exp($st) == 0 or exp($h) == 0 or exp($h) > exp($st) then "newer"
   else "kept" end)
  + " \(exp($h)) \(exp($st))"'
claude_restage_state() {
  local host="$1" staged="$2" now="${3:-}" out=""
  command -v jq >/dev/null 2>&1 || { echo "unknown -1 -1"; return 0; }
  [ -n "$now" ] || now="$(( $(date +%s) * 1000 ))"
  # A staged file that is missing, or that Claude Code in the container
  # emptied or is rewriting, reads as holding no token (/dev/null).
  if [ -f "$staged" ]; then
    out="$(jq -r --argjson now "$now" --slurpfile sf "$staged" "$CLAUDE_RESTAGE_STATE_JQ" "$host" 2>/dev/null)" || out=""
  fi
  if [ -z "$out" ]; then
    out="$(jq -r --argjson now "$now" --slurpfile sf /dev/null "$CLAUDE_RESTAGE_STATE_JQ" "$host" 2>/dev/null)" || out=""
  fi
  # A host file that is missing, not JSON, or holds no login.
  echo "${out:-host-expired -1 -1}"
}

# claude_restage_ms_utc <ms> : a human expiry for the audit lines.
claude_restage_ms_utc() {
  local ms="$1" s
  case "$ms" in ''|-1) echo "unknown"; return 0 ;; 0) echo "no recorded expiry"; return 0 ;; esac
  s=$(( ms / 1000 ))
  date -u -d "@${s}" '+%Y-%m-%d %H:%M UTC' 2>/dev/null || date -u -r "${s}" '+%Y-%m-%d %H:%M UTC' 2>/dev/null || echo "${s}"
}

# claude_host_login_refreshable <host-credentials> : the host's login carries
# a refresh token, so Claude Code on the host can refresh it by itself.
claude_host_login_refreshable() {
  local path="$1"
  [ -f "$path" ] && command -v jq >/dev/null 2>&1 || return 1
  jq -e '.claudeAiOauth as $o | (($o.refreshToken // "") != "")' "$path" >/dev/null 2>&1
}

# claude_restage_once <host> <staged> <warn-ms> [now-ms] : one pass. Re-stages
# a newer host access token and prints one audit line for it. When the staged
# token is within <warn-ms> of its expiry (or past it) and the host has nothing
# newer, prints a warning naming the fix, once per staged expiry. The launcher
# never refreshes the host's login itself: it only reports ahead of time
# (#22412). Starting claude on the host is the operator's call.
# CLAUDE_RESTAGE_WARNED_FOR holds the staged expiry already warned about.
CLAUDE_RESTAGE_WARNED_FOR=""
claude_restage_once() {
  local host="$1" staged="$2" warn_ms="$3" now="${4:-}" state host_exp staged_exp
  [ -n "$now" ] || now="$(( $(date +%s) * 1000 ))"
  read -r state host_exp staged_exp <<<"$(claude_restage_state "$host" "$staged" "$now")"
  case "$state" in
    newer)
      if claude_refreshless_login "$host" "$staged"; then
        CLAUDE_RESTAGE_WARNED_FOR=""
        echo "[$(date -u '+%H:%M:%S')] Re-staged the host's Claude login into the container: access token only, valid until $(claude_restage_ms_utc "$host_exp") (was $(claude_restage_ms_utc "$staged_exp"); #22412)"
      else
        echo "[$(date -u '+%H:%M:%S')] ⚠  could not re-stage the host's Claude login into the container; the staged access token is kept (#22412)" >&2
      fi
      return 0
      ;;
    current|kept|host-expired) ;;
    *) return 0 ;;
  esac
  # Nothing newer to stage. Warn ahead of the staged token's expiry.
  [ "$state" = "kept" ] && return 0
  case "$staged_exp" in ''|-1|0) return 0 ;; esac
  [ "$staged_exp" -le $(( now + warn_ms )) ] || return 0
  [ "$CLAUDE_RESTAGE_WARNED_FOR" = "$staged_exp" ] && return 0
  CLAUDE_RESTAGE_WARNED_FOR="$staged_exp"
  local when
  when="expires at $(claude_restage_ms_utc "$staged_exp")"
  [ "$staged_exp" -lt "$now" ] && when="expired at $(claude_restage_ms_utc "$staged_exp")"
  if [ "$state" = "host-expired" ] && claude_host_login_refreshable "$host"; then
    echo "[$(date -u '+%H:%M:%S')] ⚠  The container's Claude access token ${when}, and the host's own access token has expired too. Start claude on this host once (it refreshes the login by itself, no /login needed); the new token is re-staged into the running container automatically (#22412)." >&2
  elif [ "$state" = "host-expired" ]; then
    echo "[$(date -u '+%H:%M:%S')] ⚠  The container's Claude access token ${when}, and the host's Claude login has expired with no refresh token. Run claude on this host and /login; the new token is re-staged into the running container automatically (#22412)." >&2
  else
    echo "[$(date -u '+%H:%M:%S')] ⚠  The container's Claude access token ${when}, and the host has not refreshed its login yet. Using claude on this host refreshes it; the new token is re-staged into the running container automatically (#22412)." >&2
  fi
  return 0
}

# claude_restage_watch <host> <staged> <interval-seconds> [warn-seconds] :
# loop claude_restage_once until killed. Run in the background by the
# launcher, which kills it before removing the staging directory.
claude_restage_watch() {
  local host="$1" staged="$2" interval="$3" warn="${4:-600}"
  while sleep "$interval"; do
    claude_restage_once "$host" "$staged" "$(( warn * 1000 ))"
  done
}

# ── CLI entry point ────────────────────────────────────────────────────────
# The contributor image ships this file (#24866) so the checkout-free
# launcher (`hivectl relay launch`) runs the SAME staging rules the Justfile
# sources, through a one-shot `"$RUNTIME" run --rm <image>` helper. When the
# file is executed rather than sourced, it dispatches exactly one subcommand
# and exits with that function's status; when it is sourced, nothing below
# runs and the functions above are all that is defined.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -u
  _restage_usage() {
    cat >&2 <<'EOF'
usage: claude-login-restage.sh <subcommand> [args]
  refreshless-login <host-credentials> <staged-credentials>
      write the container's copy of the login: the claudeAiOauth block with
      the access token, WITHOUT the refresh token (#22403)
  host-login-refreshable <host-credentials>
      exit 0 when the host holds a login its own Claude Code can refresh
  state <host-credentials> <staged-credentials>
      print "<state> <host-expires-at-ms> <staged-expires-at-ms>"; never a token
  once <host-credentials> <staged-credentials> <warn-seconds>
      one watch pass: re-stage a newer host token, warn ahead of expiry
  watch <host-credentials> <staged-credentials> <interval-seconds> [warn-seconds]
      loop `once` until killed
EOF
    exit 2
  }
  [ $# -ge 1 ] || _restage_usage
  case "$1" in
    refreshless-login)
      [ $# -eq 3 ] || _restage_usage
      claude_refreshless_login "$2" "$3"
      ;;
    host-login-refreshable)
      [ $# -eq 2 ] || _restage_usage
      claude_host_login_refreshable "$2"
      ;;
    state)
      [ $# -eq 3 ] || _restage_usage
      claude_restage_state "$2" "$3"
      ;;
    once)
      [ $# -eq 4 ] || _restage_usage
      claude_restage_once "$2" "$3" "$(( $4 * 1000 ))"
      ;;
    watch)
      [ $# -eq 4 ] || [ $# -eq 5 ] || _restage_usage
      claude_restage_watch "$2" "$3" "$4" "${5:-600}"
      ;;
    *)
      _restage_usage
      ;;
  esac
fi
