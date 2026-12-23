#!/usr/bin/env bash
# check-roadmap-lines.sh — roadmap line-status drift guard (#26017).
#
# The operator-facing line-status table in src/docs/roadmap.md ("Release
# status and operator action") and the at-a-glance table in ROADMAP.md are
# hand-edited after every release-line cut, and the edits have lagged the
# configuration at least four times (#8167, #7599, #8251, #22896) with
# nothing red. After the 2026-12-11 re-cut (#23260) the docs-tree table told
# operators that `stable` followed v5 while the channels had moved to v6 —
# the single most operator-critical fact on the page, wrong silently
# (#26017). Rather than a fifth hand edit, this asserts both tables against
# the machine-readable release configuration: the same single source of
# truth check-release-lines.sh reads (.github/release-lines.yml), plus the
# channel each line's docker.yml `CHANNELS=` case row publishes.
#
# What it asserts:
#
#   1. Coverage — every branch under `release_lines` has a row in BOTH the
#      docs-tree status table and ROADMAP.md's "Release lines at a glance"
#      table. A cut that forgets the docs fails here.
#   2. Retirement — a table row for a line NOT under `release_lines` must say
#      so (retired / EOL / historical) and must not name a still-future date:
#      a row that presents a live support window is the same drift in zombie
#      form. A line silently presented as current is exactly the #26017
#      drift, in the other direction.
#   3. Allow-list claims — inside those two sections only, any backticked
#      `[v4, v5]`-style list on a line that talks about the release
#      allow-list or `release_lines` must equal the manifest's set. The
#      historical sections further down both pages are exempt: they quote
#      past states on purpose.
#   4. Channel ownership — in the docs-tree operator table only, the words
#      `edge`, `candidate` and `stable` may appear ONLY in the row of the
#      line docker.yml assigns them to, and the owning row MUST name them
#      (`stable` follows `candidate`: promote-stable.yml promotes the
#      candidate-owning line's build, so that row owns the word). The
#      pre-fix table failed this twice over: v6's row claimed `edge` while
#      v6 published `candidate`, and v5's row claimed `stable`. ROADMAP.md's
#      at-a-glance rows carry transitional detail (a line that "may retag
#      candidate until #N merges"), so only coverage and retirement apply
#      there.
#
# Usage: src/scripts/check-roadmap-lines.sh [manifest] [workflows-dir] [docs-roadmap] [root-roadmap]
#   manifest       default .github/release-lines.yml
#   workflows-dir  default .github/workflows
#   docs-roadmap   default src/docs/roadmap.md
#   root-roadmap   default ROADMAP.md
#
# Exit 0 = in sync, 1 = drift (or unreadable input).
set -uo pipefail

MANIFEST="${1:-.github/release-lines.yml}"
WORKFLOW_DIR="${2:-.github/workflows}"
DOCS_ROADMAP="${3:-src/docs/roadmap.md}"
ROOT_ROADMAP="${4:-ROADMAP.md}"

fail=0

note_fail() { echo "  FAIL: $*"; fail=1; }
note_ok()   { echo "  ok: $*"; }

for input in "$MANIFEST" "$DOCS_ROADMAP" "$ROOT_ROADMAP"; do
  if [[ ! -f "$input" ]]; then
    echo "ERROR: input not found at ${input}" >&2
    exit 1
  fi
done
DOCKER_YML="${WORKFLOW_DIR}/docker.yml"
if [[ ! -f "$DOCKER_YML" ]]; then
  echo "ERROR: docker.yml not found under ${WORKFLOW_DIR}" >&2
  exit 1
fi

# ---------------------------------------------------------------------------
# Manifest: release_lines
# ---------------------------------------------------------------------------

# Strip a YAML flow sequence "[a, b]" (or "[]") down to a space-separated list.
flow_items() {
  local raw="$1"
  raw="${raw#*[}"
  raw="${raw%%]*}"
  raw="${raw//,/ }"
  raw="${raw//\"/}"
  raw="${raw//\'/}"
  printf '%s\n' "$raw"
}

RELEASE_LINES=()
while IFS= read -r line; do
  [[ "$line" =~ ^release_lines:[[:space:]]*(\[.*$) ]] || continue
  read -r -a RELEASE_LINES <<< "$(flow_items "${BASH_REMATCH[1]}")"
  break
done < "$MANIFEST"
if [[ ${#RELEASE_LINES[@]} -eq 0 ]]; then
  echo "ERROR: ${MANIFEST} declares no release_lines" >&2
  exit 1
fi
expected_set="$(printf '%s\n' "${RELEASE_LINES[@]}" | LC_ALL=C sort -u | paste -sd, -)"

is_release_line() {
  local want="$1" rl
  for rl in "${RELEASE_LINES[@]}"; do [[ "$rl" == "$want" ]] && return 0; done
  return 1
}

echo "== Roadmap line-status drift guard =="
echo "manifest:     ${MANIFEST}"
echo "docker.yml:   ${DOCKER_YML}"
echo "docs roadmap: ${DOCS_ROADMAP}"
echo "root roadmap: ${ROOT_ROADMAP}"
echo "release lines: ${expected_set}"
echo

# ---------------------------------------------------------------------------
# docker.yml: which line publishes which moving channel
# ---------------------------------------------------------------------------

# docker.yml's gate job maps each long-lived branch to the moving channel it
# publishes with `v7) CHANNELS=edge` case rows. Only rows naming a declared
# release line count (mk/dd-style extras publish branch tags, not channels).
declare -A OWNER_OF=()
while IFS=$'\t' read -r branch chan; do
  [[ -n "$branch" && -n "$chan" ]] || continue
  is_release_line "$branch" || continue
  if [[ -n "${OWNER_OF[$chan]:-}" && "${OWNER_OF[$chan]}" != "$branch" ]]; then
    note_fail "docker.yml assigns channel '${chan}' to both ${OWNER_OF[$chan]} and ${branch}; a roadmap row cannot say which line owns it."
    continue
  fi
  OWNER_OF["$chan"]="$branch"
done < <(sed -nE 's/^[[:space:]]*([A-Za-z0-9._-]+)\)[[:space:]]*CHANNELS=([^[:space:];]+).*$/\1\t\2/p' "$DOCKER_YML")

if [[ ${#OWNER_OF[@]} -eq 0 ]]; then
  note_fail "no 'CHANNELS=' case rows were found in ${DOCKER_YML}. The channel-ownership check below is asserting nothing — the case statement was renamed or moved, so update this guard."
fi
for chan in "${!OWNER_OF[@]}"; do
  note_ok "docker.yml: ${OWNER_OF[$chan]} publishes '${chan}'"
done

# `stable` is not a docker.yml channel: promote-stable.yml promotes the
# candidate-owning line's build (and reconciles :latest with it), so the word
# `stable` belongs to whatever line owns `candidate`.
STABLE_OWNER="${OWNER_OF[candidate]:-}"
if [[ -n "$STABLE_OWNER" ]]; then
  note_ok "promote-stable.yml: '${STABLE_OWNER}' owns the stable/latest promotion (it publishes candidate)"
fi

# ---------------------------------------------------------------------------
# The two tables
# ---------------------------------------------------------------------------

DOCS_TITLE="Release status and operator action"
ROOT_TITLE="Release lines at a glance"

# Emit `<line-cell><TAB><row text>` for every table row in the section whose
# heading starts with `## <title>`, stopping at the next `## ` heading. Only
# rows whose first cell is a bare line name (v5, v6, ...) are emitted; the
# header and separator rows are not.
table_rows() {
  awk -v title="$2" '
    /^## / { insec = (index($0, "## " title) == 1); next }
    !insec { next }
    !/^\|/ { next }
    {
      row = $0
      sub(/^\|[[:space:]]*/, "", row)
      cell = row
      sub(/[[:space:]]*\|.*$/, "", cell)
      if (cell ~ /^v[0-9]+$/) printf "%s\t%s\n", cell, $0
    }
  ' "$1"
}

has_section() { grep -q "^## ${2}" "$1"; }

docs_rows=""
if has_section "$DOCS_ROADMAP" "$DOCS_TITLE"; then
  docs_rows="$(table_rows "$DOCS_ROADMAP" "$DOCS_TITLE")"
else
  note_fail "${DOCS_ROADMAP} has no '## ${DOCS_TITLE}' section. Either it was renamed — then update this guard — or the operator status table is gone, which is the drift this check exists for."
fi
root_rows=""
if has_section "$ROOT_ROADMAP" "$ROOT_TITLE"; then
  root_rows="$(table_rows "$ROOT_ROADMAP" "$ROOT_TITLE")"
else
  note_fail "${ROOT_ROADMAP} has no '## ${ROOT_TITLE}' section. Either it was renamed — then update this guard — or the line-status table is gone, which is the drift this check exists for."
fi

# 1. Coverage: every release line has a row in both tables.
for rl in "${RELEASE_LINES[@]}"; do
  if grep -qF "${rl}"$'\t' <<< "$docs_rows"; then
    note_ok "${DOCS_ROADMAP}: '${DOCS_TITLE}' has a ${rl} row"
  else
    note_fail "${DOCS_ROADMAP}: '${DOCS_TITLE}' has no row for ${rl}, a release line in ${MANIFEST}. Cutting a line takes a docs edit too — see src/docs/release-line-guard.md step 9."
  fi
  if grep -qF "${rl}"$'\t' <<< "$root_rows"; then
    note_ok "${ROOT_ROADMAP}: '${ROOT_TITLE}' has a ${rl} row"
  else
    note_fail "${ROOT_ROADMAP}: '${ROOT_TITLE}' has no row for ${rl}, a release line in ${MANIFEST}. Cutting a line takes a docs edit too — see src/docs/release-line-guard.md step 9."
  fi
done

# 2. Retirement: a row for a line that is NOT a release line must say so —
#    and must not still present a live support window. A row that pairs the
#    retirement wording with a date in the future ("EOL 2027-06-01") is a
#    zombie row: it passes a substring match for 'retired/EOL' while telling
#    the operator the line is still served (#26031 review).
check_retirement() { # <rows> <file> <title>
  local rows="$1" file="$2" title="$3" cell row date norm today future
  today="$(date -u +%Y%m%d)"
  while IFS=$'\t' read -r cell row; do
    [[ -n "$cell" ]] || continue
    is_release_line "$cell" && continue
    if ! grep -qiE 'retired|EOL|historical' <<< "$row"; then
      note_fail "${file}: the ${cell} row in '${title}' is presented as a current line, but ${cell} is not in ${MANIFEST} release_lines [${expected_set}]. Say the line is retired (or cut it in the manifest) — a stale 'supported' row is the #26017 drift class."
      continue
    fi
    # Every 19xx/20xx date in the row (YYYY, YYYY-MM or YYYY-MM-DD, not a
    # digit inside an issue number) must already be past. A bare year or
    # month counts from its first day, so only strictly-future windows fail.
    future=""
    while IFS= read -r date; do
      [[ -n "$date" ]] || continue
      norm="${date//-/}"
      case "${#norm}" in
        4) norm="${norm}0101" ;;
        7) norm="${norm}01" ;;
      esac
      [[ "$norm" > "$today" ]] && future="$date"
    done < <(grep -oE '\b(19|20)[0-9]{2}(-[0-9]{2}(-[0-9]{2})?)?\b' <<< "$row")
    if [[ -n "$future" ]]; then
      note_fail "${file}: the ${cell} row in '${title}' says the line is retired/EOL but still names the future date ${future} — a live support window on a non-release line is the #26017 drift class in zombie form. Close the window (past date) or cut the line in ${MANIFEST}."
    else
      note_ok "${file}: non-release line ${cell} row says it is retired/EOL, with no live window"
    fi
  done <<< "$rows"
}
check_retirement "$docs_rows" "$DOCS_ROADMAP" "$DOCS_TITLE"
check_retirement "$root_rows" "$ROOT_ROADMAP" "$ROOT_TITLE"

# 3. Allow-list claims: inside the two sections, a backticked list quoted as
#    the release allow-list must equal the manifest's set. Historical prose
#    further down the pages is not scanned: it quotes past states on purpose.
check_allowlist_claims() { # <file> <title>
  local file="$1" title="$2" line list inner got
  while IFS= read -r line; do
    [[ "$line" =~ allowlist|release_lines ]] || continue
    while IFS= read -r list; do
      inner="${list#[}"; inner="${inner%]}"
      got="$(printf '%s' "$inner" | tr ',' '\n' | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' | grep -v '^$' | LC_ALL=C sort -u | paste -sd, -)"
      if [[ "$got" == "$expected_set" ]]; then
        note_ok "${file}: allow-list claim '${list}' matches ${MANIFEST}"
      else
        note_fail "${file}: a line in '${title}' claims the release allow-list is '${list}', but ${MANIFEST} declares [${expected_set}]. This is the #26017 drift class: update the row, or the manifest if a line was cut."
      fi
    done < <(grep -oE '`\[[^]]*\]`' <<< "$line" | tr -d '`')
  done < <(awk -v title="$title" '
    /^## / { insec = (index($0, "## " title) == 1); next }
    insec { print }
  ' "$file")
}
check_allowlist_claims "$DOCS_ROADMAP" "$DOCS_TITLE"
check_allowlist_claims "$ROOT_ROADMAP" "$ROOT_TITLE"

# 4. Channel ownership: in the docs-tree operator table, `edge`, `candidate`
#    and `stable` may appear only in the owning line's row, and the owning
#    row must name them. ROADMAP.md's at-a-glance rows carry transitional
#    channel detail, so they are exempt (coverage and retirement above still
#    apply).
declare -A DOCS_ROW=()
while IFS=$'\t' read -r cell row; do
  DOCS_ROW["$cell"]="$row"
done <<< "$docs_rows"

# Word-match channel names against the row's prose, not its markdown link
# syntax: `grep -w` treats hyphens as word boundaries, so a non-owning row
# linking `stable-soak-policy.md` — or hyphenated prose like "pre-stable" —
# would otherwise false-fail as a `stable` claim, and so would a channel word
# that only survives inside [...] link text (#26031 review). Strip [...] link
# text and (...) link targets first, and treat a hyphen-adjacent name as a
# different word.
row_prose() { sed -e 's/\[[^]]*\]//g' -e 's/([^)]*)//g' <<< "$1"; }

# True when the prose names the channel as a standalone word: a hyphen on
# either side ("pre-stable", "stable-soak") makes it a different word, not a
# channel claim. Channel names come from docker.yml identifiers, so they carry
# no ERE metacharacters.
chan_word() { # <chan> <prose>
  grep -qE "(^|[^[:alnum:]_-])$1([^[:alnum:]_-]|$)" <<< "$2"
}

for rl in "${RELEASE_LINES[@]}"; do
  row="${DOCS_ROW[$rl]:-}"
  [[ -n "$row" ]] || continue   # coverage above already failed
  prose="$(row_prose "$row")"
  for chan in "${!OWNER_OF[@]}"; do
    owner="${OWNER_OF[$chan]}"
    if chan_word "$chan" "$prose"; then
      if [[ "$rl" == "$owner" ]]; then
        note_ok "${DOCS_ROADMAP}: the ${rl} row names its channel '${chan}'"
      else
        note_fail "${DOCS_ROADMAP}: the ${rl} row mentions channel '${chan}', which docker.yml assigns to ${owner}. Reword the row — or update docker.yml if the channel really moved — but a status table that puts a channel on the wrong line is the #26017 drift class."
      fi
    elif [[ "$rl" == "$owner" ]]; then
      note_fail "${DOCS_ROADMAP}: the ${rl} row never names its channel '${chan}' (docker.yml assigns it); an operator reading the table cannot tell what the line publishes."
    fi
  done
  if [[ -n "$STABLE_OWNER" ]]; then
    if [[ "$rl" == "$STABLE_OWNER" ]]; then
      if chan_word stable "$prose"; then
        note_ok "${DOCS_ROADMAP}: the ${rl} row names the stable promotion it owns"
      else
        note_fail "${DOCS_ROADMAP}: the ${rl} row owns the stable/latest promotion (it publishes candidate) but never says so; an operator cannot tell which line stable follows."
      fi
    elif chan_word stable "$prose"; then
      note_fail "${DOCS_ROADMAP}: the ${rl} row mentions 'stable', but stable is promoted from ${STABLE_OWNER}'s candidate (promote-stable.yml), not from ${rl}. This is the #26017 drift class: the pre-fix table told operators stable followed v5."
    fi
  fi
done

echo
if [[ $fail -ne 0 ]]; then
  echo "RESULT: FAIL — the roadmap line-status tables disagree with the release"
  echo "configuration. The operator-facing tables in ${DOCS_ROADMAP} and"
  echo "${ROOT_ROADMAP} must track ${MANIFEST} and docker.yml's channel rows;"
  echo "see src/docs/release-line-guard.md, 'Cutting a new release line' step 9."
  exit 1
fi
echo "RESULT: PASS — the roadmap line-status tables match the release configuration."
