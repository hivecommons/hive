// Hive Activity Detail — Übersicht widget (focused detail panel)
// hive-widget-name: activity-detail
// hive-widget-file: activity-detail.widget.jsx
// hive-widget-version: sha256:unknown
//
// This file updates itself (see Auto-update below): on start and at most once
// a day it fetches its latest source from the hive and replaces itself,
// keeping the configuration block. Files without the hive-widget-name marker
// (or the original shipped header) are never touched.
// Install: copy this file into ~/Library/Application Support/Übersicht/widgets/
// Requires: a Hive dashboard and a read-only widget token (Export → ⬇ macOS widgets).
//
// The taller companion to the activity panel: the hive's work lanes (the same
// chevron columns the Activity Monitor draws — Open → Actionable → Claimed →
// PR in progress → CI / Review → Merge queue → Merged), every Activity Monitor
// row as one compact line — chevrons, kind/number, an ellipsised title, an
// inline PR chip when the row folds a PR, a small working chip naming who
// holds the row's live claim (hive by default, a person or ClankeR glyph when
// the holder is not the hive), the lane and age, and the row's
// decision affordances as single letters (a approve, l let hive decide, m
// merge, h hold) — and the rows parked on a person flagged NH and counted in
// the header ("3 need you"). The queue count is the monitor's row count (a PR
// drawn on its issue's row is one row, not two), so it reads what the
// monitor's header pill reads. Skin-aware
// (RFC #22969 S-51): the palette, fonts and radius come from
// GET /api/widget/skin, re-read at most every SKIN_REFRESH_S seconds. Offline
// or unauthenticated, the widget keeps the plain palette below and shows
// "no data".

// ── Configuration — the dashboard's Export fills these in ──
// hive-widget-config:start
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 600, left: 920 };
const STORAGE_KEY = "hive-activity-detail-widget-pos";
// hive-widget-config:end

// ── Auto-update ──
// Keeps this widget on the version the hive ships, with no re-download. On
// start and at most once per UPDATE_INTERVAL_S it fetches its own latest
// source from GET /api/widget/source/<name> with the read-only widget token,
// carries the configuration block above into the new source, writes a .bak
// beside this file and atomically replaces the file. Ubersicht watches the
// widget directory and reloads a changed widget automatically.
//
// It only ever rewrites a file that carries this widget's hive-widget-name
// marker, or, for a pre-updater install, the exact legacy header line below
// (that install migrates once and then carries the marker). A file with
// neither is someone else's widget and is never touched. Updates are
// monotonic: the hive sends its build time in X-Hive-Widget-Built-At and this
// file records the time it was installed in WIDGET_BUILT_AT; only a strictly
// newer build replaces it, so a hive running an older build can never
// downgrade a newer install. A hive too old to send that header may still
// upgrade a file that has not recorded a built-at yet. Set AUTOUPDATE = false
// to opt out. Fail-safe: any fetch, parse or write error leaves this file
// exactly as it is and the widget keeps rendering.
const AUTOUPDATE = true;
const UPDATE_INTERVAL_S = 86400; // at most once a day
const UPDATE_MAX_BYTES = 262144; // the source is ~20-30 KB; cap untrusted input
const UPDATE_BACKUP_SUFFIX = ".bak";
const UPDATE_TIMEOUT_S = 20; // one bounded fetch attempt per run
const UPDATE_MARKER = "// hive-widget-version:";
const WIDGET_NAME = "activity-detail";
const WIDGET_FILE = "activity-detail.widget.jsx";
const UPDATE_STAMP = "/tmp/hive-widget-update-activity-detail.stamp";
const LEGACY_HEADER = "// Hive Activity Detail — Übersicht widget (focused panel)";

// WIDGET_BUILT_AT: the build time (unix seconds) of the hive that wrote this
// file, stamped by the export and by every self-update. The updater only
// accepts a source whose hive is strictly newer, so an older hive cannot
// downgrade this file. 0 means "not recorded" (an authoring copy).
const WIDGET_BUILT_AT = 0;

// The updater is plain POSIX shell run by Ubersicht's bash-backed command
// runner (the command runs with the widgets root as its working directory).
// It never executes what it fetches: the payload is only read, merged and
// renamed into place. Placeholders are filled from the constants above, so
// the script text itself carries no configuration.
const AUTOUPDATE_SCRIPT = `
NOW=$(date +%s)
STAMP="__UPDATE_STAMP__"
if [ ! -f "$STAMP" ] || [ $(( NOW - $(stat -f %m "$STAMP" 2>/dev/null || echo 0) )) -ge __UPDATE_INTERVAL_S__ ]; then
  SELF=""
  while IFS= read -r -d "" F; do
    if grep -qF "__LEGACY_HEADER__" "$F" || grep -qF "hive-widget-name: __WIDGET_NAME__" "$F"; then SELF="$F"; break; fi
  done < <(find "$PWD" -maxdepth 4 -name "__WIDGET_FILE__" -type f -print0 2>/dev/null)
  if [ -n "$SELF" ]; then
    DIR=$(dirname "$SELF")
    HDR=$(mktemp "$DIR/.hive-update-hdr.XXXXXX" 2>/dev/null)
    BODY=$(mktemp "$DIR/.hive-update-body.XXXXXX" 2>/dev/null)
    if [ -n "$HDR" ] && [ -n "$BODY" ]; then
      curl -sf --max-time __UPDATE_TIMEOUT_S__ -D "$HDR" -o "$BODY" -H "X-Hive-Widget-Token: __WIDGET_TOKEN__" "__HIVE_URL__/api/widget/source/__WIDGET_NAME__" 2>/dev/null
      RC=$?
      SIZE=$(wc -c < "$BODY" 2>/dev/null | tr -d " ")
      if [ "$RC" = "0" ] && [ -n "$SIZE" ] && [ "$SIZE" -le __UPDATE_MAX_BYTES__ ]; then
        NEW=$(grep -i "^X-Hive-Widget-Version:" "$HDR" | head -n 1 | tr -d "\\015" | awk "{print \\$2}")
        OLD=$(grep -m1 "^__UPDATE_MARKER__" "$SELF" | awk "{print \\$3}")
        # Monotonic update guard: X-Hive-Widget-Built-At is the hive binary's
        # build time (unix seconds). A source may replace this file only when
        # its build is strictly newer than the WIDGET_BUILT_AT this file
        # records, so a hive running an older build can never downgrade a
        # newer install. A file with no WIDGET_BUILT_AT line migrates once. A
        # missing or malformed header is treated as unknown: it can still
        # perform that one-time migration, but never a downgrade. Any
        # fetch/parse/compare error leaves the file untouched.
        NEW_BUILT=$(grep -i "^X-Hive-Widget-Built-At:" "$HDR" | head -n 1 | tr -d "\\015" | awk "{print \\$2}")
        case "$NEW_BUILT" in ""|*[!0-9]*) NEW_BUILT="" ;; esac
        OLD_BUILT_LINE=$(grep -m1 "^const WIDGET_BUILT_AT = " "$SELF")
        OLD_BUILT=$(printf "%s" "$OLD_BUILT_LINE" | tr -cd "0-9")
        REPLACE=0
        if [ -n "$NEW" ] && [ "$NEW" != "$OLD" ]; then
          if [ -n "$NEW_BUILT" ] && [ -n "$OLD_BUILT" ]; then
            if [ "$NEW_BUILT" -gt "$OLD_BUILT" ]; then REPLACE=1; fi
          elif [ -z "$OLD_BUILT_LINE" ]; then
            REPLACE=1
          fi
        fi
        if [ "$REPLACE" = "1" ] && grep -qF "hive-widget-config:start" "$BODY" && grep -qF "hive-widget-config:end" "$BODY" && grep -qF "export const command" "$BODY" && grep -qF "hive-widget-version: $NEW" "$BODY" && ( [ -z "$NEW_BUILT" ] || grep -qF "const WIDGET_BUILT_AT = $NEW_BUILT;" "$BODY" ); then
          CFG=$(mktemp "$DIR/.hive-update-cfg.XXXXXX" 2>/dev/null)
          if [ -n "$CFG" ]; then
            awk -v s="// hive-widget-config:start" -v e="// hive-widget-config:end" '$0==s{f=1;next} $0==e{f=0} f' "$SELF" > "$CFG" 2>/dev/null
            if [ ! -s "$CFG" ]; then grep -E "^const (HIVE_URL|WIDGET_TOKEN|SKIN_MODE|POSITION|PANELS|STORAGE_KEY) =" "$SELF" > "$CFG" 2>/dev/null; fi
            if [ -s "$CFG" ]; then
              MERGED=$(mktemp "$DIR/.hive-update-merged.XXXXXX" 2>/dev/null)
              if [ -n "$MERGED" ]; then
                awk -v cfg="$CFG" -v s="// hive-widget-config:start" -v e="// hive-widget-config:end" '$0==s{print;while((getline l<cfg)>0)print l;close(cfg);skip=1;next} $0==e{skip=0;print;next} skip{next} {print}' "$BODY" > "$MERGED" 2>/dev/null
                if [ -s "$MERGED" ] && grep -qF "hive-widget-config:start" "$MERGED" && grep -qF "export const command" "$MERGED" && grep -qF "hive-widget-version: $NEW" "$MERGED" && ( [ -z "$NEW_BUILT" ] || grep -qF "const WIDGET_BUILT_AT = $NEW_BUILT;" "$MERGED" ); then
                  SUFFIX="__UPDATE_BACKUP_SUFFIX__"
                  cp -p "$SELF" "$SELF$SUFFIX" 2>/dev/null
                  mv -f "$MERGED" "$SELF" 2>/dev/null
                fi
                rm -f "$MERGED"
              fi
            fi
            rm -f "$CFG"
          fi
        fi
      fi
      rm -f "$HDR" "$BODY"
    fi
    touch "$STAMP" 2>/dev/null
  fi
fi
`;

const updateCmd = (AUTOUPDATE && HIVE_URL && WIDGET_TOKEN)
  ? AUTOUPDATE_SCRIPT
      .split("__HIVE_URL__").join(HIVE_URL)
      .split("__WIDGET_TOKEN__").join(WIDGET_TOKEN)
      .split("__WIDGET_NAME__").join(WIDGET_NAME)
      .split("__WIDGET_FILE__").join(WIDGET_FILE)
      .split("__UPDATE_STAMP__").join(UPDATE_STAMP)
      .split("__UPDATE_INTERVAL_S__").join(String(UPDATE_INTERVAL_S))
      .split("__UPDATE_MAX_BYTES__").join(String(UPDATE_MAX_BYTES))
      .split("__UPDATE_TIMEOUT_S__").join(String(UPDATE_TIMEOUT_S))
      .split("__UPDATE_MARKER__").join(UPDATE_MARKER)
      .split("__UPDATE_BACKUP_SUFFIX__").join(UPDATE_BACKUP_SUFFIX)
      .split("__LEGACY_HEADER__").join(LEGACY_HEADER)
  : "";


const REFRESH_MS = 30000; // bounded poll; the work queue moves on the minute
const SKIN_REFRESH_S = 60; // ≤ 60 s staleness bound between palette re-reads (RFC)
const SKIN_CACHE = "/tmp/hive-widget-skin-activity-detail.json";
const DATA_CACHE = "/tmp/hive-widget-data-activity-detail.json";
const DATA_HEADERS = "/tmp/hive-widget-data-activity-detail.headers";
// The card draws every item the payload carries (bounded server-side at 40)
// inside a scrollable body; the body height and the card width are
// drag-resizable and persisted.
const HEIGHT_KEY = "hive-activity-detail-widget-height";
const HEIGHT_MIN = 120;
const HEIGHT_MAX = 900;
const HEIGHT_DEFAULT = 260;
const WIDTH_KEY = "hive-activity-detail-widget-width";
// Every row is one line tall, so the floor is wide enough for the fixed parts
// of that line (chevrons, kind/number, PR chip, hold/NH indicators, lane/age,
// four letter affordances) and still leaves the title a few characters.
const WIDTH_MIN = 380;
const WIDTH_MAX = 900;
const WIDTH_DEFAULT = 560;
const KIND_MIN_W = 54; // reserve a stable column for "issue #123" / "PR #456"
const ROW_LINE_H = 18; // one row, one line: a fixed height, never a second line
const PAIR_CHIP_MAX_W = 64; // "PR #12345" fits; a longer number ellipsises
const META_MAX_W = 88; // lane name + age ellipsise rather than push the title out
const ACTION_CHIP_SIZE = 14; // the letter affordance's square, in px
const CHEVRON_FILLED = "›";
const CHEVRON_EMPTY = "›";
const NH_CHIP = "NH";
const HOLD_CHIP = "h"; // the hold indicator and the hold toggle share the letter
const AGE_MIN_UNIT = 60;
const AGE_HOUR_UNIT = 3600;
const AGE_DAY_UNIT = 86400;

// ── Merge animation ──
// A row that moved into the final (Merged) lane between two polls plays one
// short, bounded flourish, then never again: a warm ring on the row (the
// Activity Monitor's .cue-merged / cue-cap-glow) plus a brief brightness lift,
// and a small "✓ merged" that rises and fades (its cue-flight glyph,
// cut down to one line so it never covers a row). State, not timers, decides
// what is fresh: the last-seen lane per repo#number lives at module scope, so
// an unchanged poll or a re-render animates nothing, and a row first seen
// already merged is silent. Reduced motion skips the whole effect. No new
// dependency: the effect uses the Web Animations API the browser already has.
let mergePrev = null; // null until the first payload; key → last lane index
let mergeRecentKeys = null; // null until the first payload; the ledger's recent idents seen last poll
let mergeCounter = null; // null until a merged block arrives; {shown, server}
let mergePeriodPrev = { today: null, week: null }; // last rendered today/week values

// hive-widget-merge:start
const MERGE_FLASH_MS = 900; // the row's amber ring/wash (monitor sweep is ~900 ms)
const MERGE_FLOURISH_MS = 600; // the "✓ merged" rise-and-fade
const MERGE_TOAST_MS = 4000; // the card's "✓ merged · repo#n" toast lifetime
const MERGE_TOAST_MAX = 3; // toasts drawn for one poll; the rest only bump the count
const MERGE_COUNTER_ROLL_MS = 420; // the header counter's roll when a merge lands
// Odometer wheels: each changed digit slides to the next glyph. One wheel's
// travel, then a small right-to-left stagger so the carry reads as a roll.
const MERGE_ODOMETER_ROLL_MS = 260;
const MERGE_ODOMETER_STAGGER_MS = 40;
// The dashboard's merge celebration, ported: a 🐝 rises from the merged row
// (or the toast's ✓ when the row is gone) along a short arc to the counter
// cluster for MERGE_FLIGHT_MS, and only on landing do the digits roll and the
// cluster pop. The flight, the toast and the roll are one pipeline; merges
// past MERGE_FLIGHT_MAX just bump the count. Reduced motion flies nothing and
// updates the value in place.
const MERGE_FLIGHT_MS = 2000; // the bee's arc (dashboard STAGE_TRACKER_CELEBRATE_FLY_MS)
const MERGE_FLIGHT_STAGGER_MS = 200; // between several merges in one poll
const MERGE_FLIGHT_MAX = 3; // glyphs in the air at once; the rest only bump
const MERGE_FLIGHT_GLYPH = "🐝";
const MERGE_FLIGHT_GLYPH_HALF = 12; // px, half the glyph box to centre it
const MERGE_COUNT_POP_MS = 320; // the cluster's landing pop (dashboard cue-count-pop)
const MERGE_LANE_NAME = "merged"; // fallback heading for a pre-laneName payload

function hiveWidgetReducedMotion() {
  try { return !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches); } catch (e) { return false; }
}

// Pure: local midnight (ms) for an instant — the fallback boundary when a
// payload from an older hive carries no dayStart, so the card still rolls
// "today" at a defined midnight rather than never.
function hiveWidgetLocalMidnight(nowMs) {
  const d = new Date(Number.isFinite(Number(nowMs)) ? Number(nowMs) : Date.now());
  d.setHours(0, 0, 0, 0);
  return d.getTime();
}

// A row's stable identity between polls: the same repo#number the payload and
// the monitor use. An item without both is not tracked (and never animated).
function hiveWidgetMergeKey(it) {
  const repo = String((it && it.repo) || "");
  const number = Number(it && it.number) || 0;
  return repo && number > 0 ? repo + "#" + number : "";
}

// True when the item sits in the final lane: the payload's last lane index, or
// (older hive) a laneName of "Merged".
function hiveWidgetInMergedLane(it, lanes) {
  const list = Array.isArray(lanes) ? lanes : [];
  const lane = Number(it && it.lane);
  if (list.length > 0) return Number.isFinite(lane) && lane === list.length - 1;
  return String((it && it.laneName) || "").trim().toLowerCase() === MERGE_LANE_NAME;
}

// Pure: what one poll changes. prev is the last-seen key → lane map (null on
// the first paint); items/lanes are the payload's. Returns { next, fresh,
// merges }: next is the map to remember, merges every merge this poll
// detected ({key, vanished}, regardless of motion), fresh the subset to
// animate exactly once. A first paint, an unchanged lane and a newly-seen row
// all yield no merge; a lane change into merged does, and (on a payload that
// drops merged rows instead of pinning them) a pre-merge row that vanished
// does. A truncated payload hides rows for reasons other than a merge, so it
// never reads a disappearance as one. Reduced motion empties fresh but keeps
// merges, so the counter still rises while no effect plays.
function hiveWidgetMergePlan(prev, items, lanes, opts) {
  const reduced = !!(opts && opts.reducedMotion);
  const truncated = !!(opts && opts.truncated);
  // When the merge was witnessed. The "today" counter adds a pending merge
  // only when it is at or after the ledger's day boundary — the same rule the
  // dashboard's Merged chip applies to the merges that tab watched — so a
  // merge seen before midnight stops counting toward today at the roll.
  const at = (opts && Number.isFinite(Number(opts.now))) ? Number(opts.now) : Date.now();
  const list = Array.isArray(items) ? items : [];
  const laneCount = Array.isArray(lanes) ? lanes.length : 0;
  const next = {};
  const fresh = [];
  const merges = [];
  const mergeKeys = {};
  for (const it of list) {
    const key = hiveWidgetMergeKey(it);
    if (!key) continue;
    const lane = Number(it.lane) || 0;
    next[key] = lane;
    if (!prev) continue; // first paint: remember, never animate
    if (!(key in prev)) continue; // first seen already merged: nothing moved
    if (prev[key] === lane) continue; // unchanged poll
    if (hiveWidgetInMergedLane(it, lanes)) {
      merges.push({ key, vanished: false, at });
      mergeKeys[key] = true;
      if (!reduced) fresh.push({ key, vanished: false, at });
    }
  }
  // The durable ledger's recent list is the authoritative "this merged"
  // signal on payloads that drop merged rows instead of pinning them. The
  // live tracker does exactly that: no item ever carries the final lane, so a
  // merge is always a tracked row that vanished. A truncated payload hides
  // rows for reasons other than a merge, so absence alone still cannot be
  // trusted there — but membership in merged.recent settles it. The second
  // loop catches a recent ident that is newly listed since the last poll even
  // when the row had already dropped out of the (bounded) item list.
  const recent = Array.isArray(opts && opts.mergedRecent) ? opts.mergedRecent : [];
  const recentKeys = new Set(recent.map(hiveWidgetMergedIdent).filter(Boolean));
  if (prev && laneCount > 0) {
    for (const key of Object.keys(prev)) {
      if (key in next) continue;
      if (hiveWidgetInMergedLane({ lane: prev[key] }, lanes)) continue; // it was already merged
      const settled = recentKeys.has(key);
      // A truncated payload hides rows for reasons other than a merge, so an
      // unexplained disappearance is only trusted on a complete list; ledger
      // membership explains it on any list.
      if (!settled && truncated) continue;
      merges.push({ key, vanished: true, at });
      mergeKeys[key] = true;
      if (!reduced) fresh.push({ key, vanished: true, at });
    }
  }
  if (prev && Array.isArray(opts && opts.prevRecentKeys)) {
    const seenRecent = new Set(opts.prevRecentKeys);
    for (const key of recentKeys) {
      if (seenRecent.has(key) || mergeKeys[key]) continue;
      merges.push({ key, vanished: true, at });
      mergeKeys[key] = true;
      if (!reduced) fresh.push({ key, vanished: true, at });
    }
  }
  return { next, fresh, merges, nextRecentKeys: Array.from(recentKeys) };
}

// Pure: the payload's durable merge-ledger block, or null when the hive's
// payload carries none (an older hive) or it has no numeric all-time count.
// Absence is distinct from a legitimate zero: a fresh ledger reports
// allTime 0 and the counter shows 0.
function hiveWidgetMergedSummary(d) {
  const m = d && d.merged;
  if (!m || typeof m !== "object" || !Number.isFinite(Number(m.allTime))) return null;
  return m;
}

// One recent merge's ident, the same repo#number key the row and the monitor
// use; "" for an entry missing either half.
function hiveWidgetMergedIdent(e) {
  const repo = String((e && e.repo) || "");
  const number = Number(e && e.number) || 0;
  return repo && number > 0 ? repo + "#" + number : "";
}

// Pure: the header counter's next state, {shown, server}, or null when the
// payload has no merged block. prev is the state the last poll rendered (null
// on the first paint). The shown number is the server's all-time ledger count,
// plus the merges this card watched that the server has not recorded yet —
// the same "settle against the recent list" rule the monitor uses — and never
// below what this card already showed, so it does not flicker down. A first
// paint shows the server number and never counts a merge; reduced motion is
// not consulted here, because the number must still rise.
function hiveWidgetMergedNext(prev, merged, merges) {
  if (!merged) return null;
  const allTime = Math.max(0, Math.floor(Number(merged.allTime) || 0));
  if (!prev) return { shown: allTime, server: allTime };
  const recent = new Set((Array.isArray(merged.recent) ? merged.recent : []).map(hiveWidgetMergedIdent));
  const pending = (Array.isArray(merges) ? merges : []).filter((m) => m && m.key && !recent.has(m.key)).length;
  const serverBefore = Math.max(0, Number(prev.server) || 0);
  const growth = Math.max(0, allTime - serverBefore);
  const shown = Math.max(Number(prev.shown) || 0, allTime, (Number(prev.shown) || 0) + Math.max(0, pending - growth));
  return { shown, server: allTime };
}

// Pure: whether the counter should roll between two values. Motion is skipped
// under reduced motion, on the first paint, and on a fall or an unchanged
// value; the number itself has already been updated by hiveWidgetMergedNext.
function hiveWidgetMergedRoll(reduced, prevShown, nextShown) {
  const from = Number(prevShown);
  const to = Number(nextShown);
  const hadPrev = prevShown !== null && prevShown !== undefined;
  const animate = !reduced && hadPrev && Number.isFinite(from) && Number.isFinite(to) && to > from;
  return { animate, from, to };
}

// Pure: the header's today and 7d numbers, or null when the payload carries
// no ledger. Each is the server's own number plus the merges this poll
// watched that the ledger's recent list has not recorded yet (the same
// settlement rule the all-time counter uses); a period the payload does not
// carry is null, so the card hides that counter rather than drawing a zero.
//
// "today" is the dashboard's own definition, so the card and the Activity
// Monitor's Merged chip cannot disagree: merges at or after midnight in the
// ledger's zone (dayStart, RFC3339) plus the witnessed merges at or after
// that same instant that the ledger has not listed yet. A merge witnessed
// before midnight is not counted toward today after the roll — the dashboard
// chip excludes it, and this card must too. "week" is
// the ledger's rolling 168-hour total_7d, so every witnessed merge (today's
// or last night's) stays inside it.
function hiveWidgetMergedPeriods(merged, merges) {
  if (!merged) return null;
  const recent = new Set((Array.isArray(merged.recent) ? merged.recent : []).map(hiveWidgetMergedIdent));
  const pendingMerges = (Array.isArray(merges) ? merges : []).filter((m) => m && m.key && !recent.has(m.key));
  const parsedDayStart = Date.parse(merged.dayStart || "");
  const dayStart = Number.isFinite(parsedDayStart) ? parsedDayStart : hiveWidgetLocalMidnight(Date.now());
  // A witnessed merge without a timestamp (an older caller) predates the
  // boundary field; count it as today, the pre-fix behaviour, rather than
  // silently dropping it. Every merge the planner reports now carries `at`.
  const pendingToday = pendingMerges.filter((m) => !Number.isFinite(Number(m.at)) || Number(m.at) >= dayStart).length;
  const pick = (v, add) => {
    if (v === null || v === undefined || v === "" || !Number.isFinite(Number(v))) return null;
    return Math.max(0, Math.floor(Number(v))) + add;
  };
  return { today: pick(merged.today, pendingToday), week: pick(merged.week, pendingMerges.length) };
}

// Pure: the ledger's merge velocity as the header renders it, or null when
// the payload does not carry one (an older hive) — absence hides the rate
// while a genuine 0 renders "0.0/hr". The number is the server's own
// helper answer: merges in the trailing window divided by the window in
// hours (the dashboard's Merged chip reads the same field), so the two
// surfaces agree for one snapshot without either recomputing it.
function hiveWidgetMergedVelocity(merged) {
  if (!merged) return null;
  const raw = merged.velocityPerHour;
  if (raw === null || raw === undefined || raw === "" || !Number.isFinite(Number(raw))) return null;
  const windowMinutes = Math.max(1, Math.floor(Number(merged.velocityWindowMinutes) || 60));
  return { perHour: Math.max(0, Number(raw)), windowMinutes: windowMinutes };
}

// Pure: the velocity counter's render input beside the M / today / 7d
// odometers, or null when the ledger carries no rate. One decimal keeps a
// quiet hive honest; the tooltip names the window and uses the same words
// as the dashboard chip's.
function hiveWidgetVelocitySpec(merged) {
  const v = hiveWidgetMergedVelocity(merged);
  if (!v) return null;
  return {
    key: "velocity",
    label: "rate",
    value: v.perHour,
    text: v.perHour.toFixed(1) + "/hr",
    tooltip: "Merges per hour · trailing " + v.windowMinutes + " min",
  };
}

// Pure: one counter's per-digit odometer plan. Each digit is a wheel over a
// 0-9 strip; from is the previous digit at the same decimal place and roll
// says whether that wheel changes. A value that grew a place treats the new
// leading digit's previous value as 0 so the carry reads as a roll. Motion is
// skipped on the first paint, on a fall, on an unchanged value and under
// reduced motion — the number itself is always the new one.
function hiveWidgetOdometerPlan(reduced, prevValue, nextValue) {
  const to = Math.max(0, Math.floor(Number(nextValue) || 0));
  const hadPrev = prevValue !== null && prevValue !== undefined && prevValue !== "" && Number.isFinite(Number(prevValue));
  const from = hadPrev ? Math.max(0, Math.floor(Number(prevValue))) : to;
  const nextStr = String(to);
  const prevStr = String(from);
  const digits = [];
  for (let i = 0; i < nextStr.length; i++) {
    const place = nextStr.length - 1 - i;
    const toDigit = Number(nextStr[i]);
    const fromDigit = hadPrev ? (place < prevStr.length ? Number(prevStr[prevStr.length - 1 - place]) : 0) : toDigit;
    digits.push({
      index: i,
      place: place,
      from: fromDigit,
      to: toDigit,
      roll: !reduced && hadPrev && to > from && fromDigit !== toDigit,
    });
  }
  return { animate: !reduced && hadPrev && to > from, from: from, to: to, width: nextStr.length, digits: digits };
}

// Pure: the header's counters as render inputs. total always rides the
// durable all-time ledger; today and 7d appear only when the payload carries
// them. Each names its period in the label and spells it out in the tooltip.
function hiveWidgetCounterSpecs(shown, prevShown, periods, prevPeriods, merged, hold) {
  const specs = [];
  // While a bee is in the air the drum holds its previous value; the landing
  // is when it rolls (dashboard #15568). display is what the card draws now,
  // value what it settles on.
  const displayOf = (value, prev) => (hold && prev !== null && prev !== undefined ? prev : value);
  if (shown !== null && shown !== undefined) {
    specs.push({
      key: "total", label: "M", period: "all time",
      value: shown, prev: prevShown, display: displayOf(shown, prevShown),
      tooltip: "Merged all time: " + Number(shown).toLocaleString() +
        (merged && merged.tz ? " · ledger timezone " + merged.tz : "") +
        " · the durable ledger count the dashboard's Merged chip shows",
    });
  }
  if (periods && periods.today !== null) {
    specs.push({
      key: "today", label: "today", period: "today",
      value: periods.today, prev: prevPeriods ? prevPeriods.today : null,
      display: displayOf(periods.today, prevPeriods ? prevPeriods.today : null),
      tooltip: "Merged today: " + Number(periods.today).toLocaleString() +
        (merged && merged.tz ? " (" + merged.tz + ")" : "") +
        " · since midnight in the hive's timezone",
    });
  }
  if (periods && periods.week !== null) {
    specs.push({
      key: "week", label: "7d", period: "last 7 days",
      value: periods.week, prev: prevPeriods ? prevPeriods.week : null,
      display: displayOf(periods.week, prevPeriods ? prevPeriods.week : null),
      tooltip: "Merged in the last 7 days: " + Number(periods.week).toLocaleString() +
        " · rolling 168-hour window on the durable ledger",
    });
  }
  return specs;
}

// Pure: what one poll's merges should do. Each fresh merge flies a glyph (up
// to the cap); the digits roll only when the last glyph lands. Reduced motion
// is value-only: no flight, no pop, no roll animation. No fresh merge and a
// server-raised number rolls immediately (nothing is in the air).
function hiveWidgetCelebrationPlan(reduced, freshCount, maxFlights) {
  const n = Math.max(0, Math.floor(Number(freshCount) || 0));
  const cap = Math.max(0, Math.floor(Number(maxFlights) || 0));
  if (reduced) return { flights: 0, roll: "value-only", pop: false };
  if (n <= 0) return { flights: 0, roll: "immediate", pop: false };
  return { flights: Math.min(n, cap), roll: "landing", pop: true };
}

// Pure: the soundness of a box for a flight endpoint (a hidden or detached
// node has a zero box, the same test the dashboard uses).
function hiveWidgetRectOk(r) {
  return !!r && Number(r.width) > 0 && Number(r.height) > 0;
}

// Pure: where a bee takes off, in order of preference: the merged row, the
// toast's ✓ (the row already left the payload), the card header. Returns a
// centre and which box was used, or null when nothing has a box.
function hiveWidgetOriginOf(rowRect, toastRect, headerRect) {
  const pick = (r, source) => (hiveWidgetRectOk(r)
    ? { cx: Number(r.left) + Number(r.width) / 2, cy: Number(r.top) + Number(r.height) / 2, source: source }
    : null);
  return pick(rowRect, "row") || pick(toastRect, "toast") || pick(headerRect, "header") || null;
}

// Pure: the glyph's flight vector from an origin centre to a target box
// (the counter cluster). Null when the target has no box.
function hiveWidgetFlightDelta(from, to) {
  if (!from || !hiveWidgetRectOk(to)) return null;
  const tx = Number(to.left) + Number(to.width) / 2;
  const ty = Number(to.top) + Number(to.height) / 2;
  return { dx: tx - from.cx, dy: ty - from.cy };
}

// Pure: the toast's one line. The row flash already names the row's title;
// the toast is the at-a-glance "what just merged".
function hiveWidgetMergeToastText(key) {
  return key ? "✓ merged · " + key : "";
}
// hive-widget-merge:end

// Play one merge's effect: a ring on the row (or, for a row the payload has
// already dropped, the card header), then a small "✓ merged" that rises from
// the row's right edge and fades. Reads the DOM once, writes only fixed-
// position paint properties, and lets the browser own the animation clock —
// there is no timer and nothing left behind (the Animation removes its node
// on finish). Rows are found by identity, not index, so a reordered list
// still animates the row that merged.
function animateMergedRow(key, palette) {
  if (hiveWidgetReducedMotion()) return; // the preference wins even if it flipped mid-poll
  let el = null;
  const rows = document.querySelectorAll("[data-hive-merge-key]");
  for (const row of rows) {
    if (row.getAttribute("data-hive-merge-key") === key) { el = row; break; }
  }
  if (!el) el = document.querySelector("[data-hive-merge-header]");
  if (!el) return;
  let rect;
  try { rect = el.getBoundingClientRect(); } catch (e) { return; }
  if (typeof el.animate === "function") {
    el.animate([
      { boxShadow: `0 0 0 0 ${palette.warn}`, filter: "brightness(1)" },
      { boxShadow: `0 0 0 2px ${palette.warn}`, filter: "brightness(1.35)", offset: 0.35 },
      { boxShadow: "0 0 0 0 transparent", filter: "brightness(1)" },
    ], { duration: MERGE_FLASH_MS, easing: "ease-out" });
  }
  const badge = document.createElement("span");
  badge.textContent = "✓ merged";
  badge.setAttribute("aria-hidden", "true");
  badge.style.position = "fixed";
  badge.style.left = Math.round(rect.right - 58) + "px";
  badge.style.top = Math.round(rect.top) + "px";
  badge.style.zIndex = "10000";
  badge.style.pointerEvents = "none";
  badge.style.color = palette.warn;
  badge.style.font = "700 9px " + palette.font;
  badge.style.opacity = "0";
  document.body.appendChild(badge);
  if (typeof badge.animate !== "function") { badge.remove(); return; }
  const anim = badge.animate([
    { opacity: 0, transform: "translateY(2px) scale(0.9)" },
    { opacity: 1, transform: "translateY(-4px) scale(1.06)", offset: 0.3 },
    { opacity: 0, transform: "translateY(-14px) scale(1)" },
  ], { duration: MERGE_FLOURISH_MS, easing: "ease-out" });
  anim.onfinish = () => { badge.remove(); };
}

// Draw one merge's transient toast in the card's top-right corner. It is a
// transient, absolutely-positioned overlay (no layout shift), and the Web
// Animations API owns its lifetime: the fade keyframes run for MERGE_TOAST_MS
// and onfinish removes the node. There is no timer, and a node never outlives
// its animation. Reduced motion never reaches here (fresh is empty); when the
// browser lacks animate() the node is removed at once rather than left up.
function showMergeToast(key, palette, index) {
  if (!key) return null;
  const card = document.querySelector("[data-hive-widget]");
  if (!card) return null;
  const toast = document.createElement("div");
  toast.setAttribute("data-hive-merge-toast", "");
  toast.setAttribute("role", "status");
  toast.setAttribute("aria-live", "polite");
  const line = hiveWidgetMergeToastText(key);
  toast.setAttribute("aria-label", line);
  // The ✓ is its own node: when the merged row has already left the payload,
  // the bee takes off from this mark (dashboard celebrateDetached).
  const check = document.createElement("span");
  check.setAttribute("data-hive-merge-toast-check", "");
  check.setAttribute("aria-hidden", "true");
  check.textContent = "✓";
  toast.appendChild(check);
  toast.appendChild(document.createTextNode(line.slice(1)));
  toast.style.position = "absolute";
  toast.style.right = "8px";
  toast.style.top = (24 + Math.max(0, index) * 16) + "px";
  toast.style.zIndex = "10001";
  toast.style.pointerEvents = "none";
  toast.style.padding = "2px 6px";
  toast.style.borderRadius = "6px";
  toast.style.background = palette.background;
  toast.style.border = "1px solid " + palette.ok;
  toast.style.color = palette.ok;
  toast.style.font = "700 9px " + palette.font;
  toast.style.whiteSpace = "nowrap";
  toast.style.maxWidth = "70%";
  toast.style.overflow = "hidden";
  toast.style.textOverflow = "ellipsis";
  card.appendChild(toast);
  if (typeof toast.animate !== "function") { toast.remove(); return null; }
  const anim = toast.animate([
    { opacity: 0, transform: "translateY(-3px)" },
    { opacity: 1, transform: "translateY(0)", offset: 0.1 },
    { opacity: 1, transform: "translateY(0)", offset: 0.86 },
    { opacity: 0, transform: "translateY(-2px)" },
  ], { duration: MERGE_TOAST_MS, easing: "ease-out" });
  anim.onfinish = () => { toast.remove(); };
  return toast;
}

// The widget body's scrollbar: hidden entirely. On macOS Übersicht the
// native overlay scrollbar ignored the previous transparent-thin styling and
// painted an opaque white bar over the row text; the standards colour
// property appears to request that native overlay bar. scrollbar-width:none
// plus the WebKit display:none rules guarantee no painted bar, while the body
// still scrolls by wheel, trackpad and keyboard. Scoped to
// [data-hive-widget-body] only, so no other scroll region is touched.
function hiveWidgetScrollbarCss() {
  return [
    "[data-hive-widget-body]{scrollbar-width:none;-ms-overflow-style:none;}",
    "[data-hive-widget-body]::-webkit-scrollbar{display:none;width:0;height:0;}",
  ].join("\n");
}

// Render one counter as per-digit wheels. A wheel is a fixed-height window
// over a 0-9 strip translated to the current digit. The window and the strip
// lines are exactly 1em tall and the wheel is a fixed 0.62em wide, so a roll
// neither reflows the header nor moves the digits around it. The aria-label
// carries the full number for screen readers; the wheels are decorative.
function hiveWidgetOdometer(counterKey, value) {
  const text = String(Math.max(0, Math.floor(Number(value) || 0)));
  return (
    <span
      data-hive-odometer={counterKey}
      aria-label={text}
      style={{ display: "inline-flex", alignItems: "center", fontVariantNumeric: "tabular-nums", letterSpacing: 0 }}
    >
      {text.split("").map((ch, i) => (
        <span key={i} aria-hidden="true" style={{ display: "inline-block", width: "0.62em", height: "1em", lineHeight: "1em", overflow: "hidden", textAlign: "center" }}>
          <span
            data-hive-odometer-strip={counterKey + "-" + i}
            data-hive-odometer-to={ch}
            style={{ display: "block", transform: `translateY(${-Number(ch)}em)` }}
          >
            {[0, 1, 2, 3, 4, 5, 6, 7, 8, 9].map((n) => (
              <span key={n} style={{ display: "block", height: "1em", lineHeight: "1em" }}>{n}</span>
            ))}
          </span>
        </span>
      ))}
    </span>
  );
}

// Roll each changed wheel to the new value. fromPrev=true is the no-flight
// path: the card already drew the new digit, so each wheel is set back to its
// previous digit and animated forward. fromPrev=false is the landing path: the
// card held the previous digit during the flight, and the wheels animate from
// where they are. Wheels that do not change (or a fall) are set to the new
// digit without motion. Staggered from the units wheel so a carry reads as an
// odometer; reduced motion never calls this (the value is simply updated).
function scheduleOdometerRoll(specs, fromPrev) {
  const run = () => {
    for (const spec of specs) {
      const start = fromPrev ? spec.prev : spec.display;
      const plan = hiveWidgetOdometerPlan(false, start, spec.value);
      for (const d of plan.digits) {
        const el = document.querySelector('[data-hive-odometer-strip="' + spec.key + "-" + d.index + '"]');
        if (!el) continue;
        const from = "translateY(" + (-d.from) + "em)";
        const to = "translateY(" + (-d.to) + "em)";
        if (!plan.animate || !d.roll || typeof el.animate !== "function") { el.style.transform = to; continue; }
        el.style.transform = from;
        el.animate([{ transform: from }, { transform: to }], {
          duration: MERGE_ODOMETER_ROLL_MS,
          delay: (plan.width - 1 - d.index) * MERGE_ODOMETER_STAGGER_MS,
          easing: "cubic-bezier(.2,.8,.2,1)",
          fill: "forwards",
        });
      }
    }
  };
  if (typeof requestAnimationFrame === "function") requestAnimationFrame(run);
  else setTimeout(run, 0);
}

// The counter cluster's landing pop (dashboard cue-count-pop): a transform
// only, so the header never reflows.
function popMergedCounters() {
  const el = document.querySelector("[data-hive-merged-counters]");
  if (!el || typeof el.animate !== "function") return;
  el.animate([
    { transform: "scale(1)" },
    { transform: "scale(1.12)", offset: 0.4 },
    { transform: "scale(1)" },
  ], { duration: MERGE_COUNT_POP_MS, easing: "ease-out" });
}

// Guards so one merge never flies twice even if two polls overlap.
const mergeFlightActive = {};

// Fly one bee from the merged row (or the toast's ✓ when the row has left the
// payload, else the header) along a short arc to the counter cluster. The
// landing callback is the only thing that rolls the digits, so the roll is
// causally after the flight. Returns true when a glyph is in the air. A
// browser without animate(), or a missing endpoint box, returns false and the
// caller rolls without a flight.
function launchMergeFlight(key, toast, index, onLand) {
  if (!key || mergeFlightActive[key] || hiveWidgetReducedMotion()) return false;
  const rectOf = (el) => (el && typeof el.getBoundingClientRect === "function" ? el.getBoundingClientRect() : null);
  let row = null;
  const rows = document.querySelectorAll("[data-hive-merge-key]");
  for (const el of rows) {
    if (el.getAttribute("data-hive-merge-key") === key) { row = el; break; }
  }
  const check = toast && typeof toast.querySelector === "function" ? toast.querySelector("[data-hive-merge-toast-check]") : null;
  const origin = hiveWidgetOriginOf(rectOf(row), rectOf(check), rectOf(document.querySelector("[data-hive-merge-header]")));
  const targetEl = document.querySelector("[data-hive-merged-counters]") || document.querySelector("[data-hive-merge-header]");
  const delta = origin ? hiveWidgetFlightDelta(origin, rectOf(targetEl)) : null;
  if (!origin || !delta) return false;
  const glyph = document.createElement("span");
  glyph.setAttribute("aria-hidden", "true");
  glyph.style.position = "fixed";
  glyph.style.left = (origin.cx - MERGE_FLIGHT_GLYPH_HALF) + "px";
  glyph.style.top = (origin.cy - MERGE_FLIGHT_GLYPH_HALF) + "px";
  glyph.style.zIndex = "10000";
  glyph.style.pointerEvents = "none";
  glyph.style.fontSize = (MERGE_FLIGHT_GLYPH_HALF * 1.6) + "px";
  glyph.style.lineHeight = "1";
  glyph.style.filter = "drop-shadow(0 1px 2px rgba(0,0,0,0.45))";
  glyph.textContent = MERGE_FLIGHT_GLYPH;
  document.body.appendChild(glyph);
  if (typeof glyph.animate !== "function") { glyph.remove(); return false; }
  mergeFlightActive[key] = true;
  let settled = false;
  const land = () => {
    if (settled) return;
    settled = true;
    delete mergeFlightActive[key];
    glyph.remove();
    if (typeof onLand === "function") onLand();
  };
  const arc = 10; // the dashboard cue-flight's +10px bow at the midpoint
  glyph.animate([
    { opacity: 0, transform: "translate(0px, 0px) scale(0.9)" },
    { opacity: 1, transform: "translate(" + delta.dx * 0.08 + "px," + (delta.dy * 0.1 - 6) + "px) scale(1.15)", offset: 0.12 },
    { opacity: 1, transform: "translate(" + (delta.dx * 0.45 + arc) + "px," + delta.dy * 0.62 + "px) scale(1.05)", offset: 0.55 },
    { opacity: 0.25, transform: "translate(" + delta.dx + "px," + delta.dy + "px) scale(0.7)" },
  ], { duration: MERGE_FLIGHT_MS, delay: Math.max(0, index) * MERGE_FLIGHT_STAGGER_MS, easing: "cubic-bezier(0.22, 0.61, 0.36, 1)", fill: "both" });
  // The landing owns the settle. animationend is the normal path; the timer is
  // the same bounded fallback the dashboard uses so a missed event cannot
  // strand the drum at its held value.
  const anim = glyph.getAnimations ? glyph.getAnimations()[0] : null;
  if (anim) anim.onfinish = land;
  setTimeout(land, MERGE_FLIGHT_MS + Math.max(0, index) * MERGE_FLIGHT_STAGGER_MS + 100);
  return true;
}

// One frame after the render commits, play the fresh merges the way the
// dashboard does: the row glows, a toast names the merge, a bee flies from the
// row (or the toast's ✓) to the counter cluster, and only when the last bee
// lands do the digits roll and the cluster pop. The drum held its previous
// value during the flight (counterSpecs.display), so the landing is the bump.
// Merges past the flight cap still fire their toast and glow and are counted,
// they just share the last landing. Reduced motion flew nothing and winds up
// here only to keep the toast/glow; the value was already updated in place.
function scheduleMergeFlourish(fresh, palette, counterSpecs, celebration) {
  const run = () => {
    const flights = celebration ? celebration.flights : 0;
    const state = { launched: 0, landed: 0 };
    const settle = () => {
      if (state.landed < state.launched) return; // another bee is still up
      if (celebration && celebration.roll === "landing") {
        if (celebration.pop) popMergedCounters();
        scheduleOdometerRoll(counterSpecs || [], false);
      }
    };
    for (let i = 0; i < fresh.length; i++) {
      animateMergedRow(fresh[i].key, palette);
      const toast = i < MERGE_TOAST_MAX ? showMergeToast(fresh[i].key, palette, i) : null;
      if (i >= flights) continue;
      const started = launchMergeFlight(fresh[i].key, toast, i, () => { state.landed++; settle(); });
      if (started) state.launched++;
    }
    // Nothing took off (reduced motion, no endpoint box, or every merge past
    // the cap): reveal the held value now rather than strand it.
    if (state.launched === 0 && celebration && celebration.roll === "landing") {
      scheduleOdometerRoll(counterSpecs || [], false);
    }
  };
  if (typeof requestAnimationFrame === "function") requestAnimationFrame(run);
  else setTimeout(run, 0);
}

export const refreshFrequency = REFRESH_MS;

// The data poll plus the cached skin palette. The palette is re-read when any
// of these is true:
//   1. there is no cached palette yet;
//   2. the widget follows the hive (SKIN_MODE "follow") and the digest the
//      data response reported in X-Hive-Skin-Digest differs from the digest
//      the cached palette was built from - the owner picked a new skin, so
//      the widget follows on the very next poll instead of waiting out the
//      TTL;
//   3. the cached palette is older than SKIN_REFRESH_S (60 seconds), the
//      named staleness bound, which also covers a pinned skin that was
//      re-imported and a hive whose data response carries no digest header.
// A failed or unauthenticated fetch leaves the last good cache in place for
// the render's offline fallback.
//
// A pinned skin (SKIN_MODE names one) is never compared against the hive's
// digest: the widget asked for that look, not the one the selection names.
const skinDigestClause = SKIN_MODE === "follow"
  ? '[ -n "$LIVE_SKIN" ] && [ "$LIVE_SKIN" != "$CACHED_SKIN" ]'
  : "false";
const skinFetch = WIDGET_TOKEN
  ? `LIVE_SKIN=$(sed -n 's/^[Xx]-[Hh]ive-[Ss]kin-[Dd]igest: *//p' "${DATA_HEADERS}" 2>/dev/null | tr -d '\\r'); CACHED_SKIN=$(sed -n 's/.*"digest":"\\([^"]*\\)".*/\\1/p' "${SKIN_CACHE}" 2>/dev/null); if [ ! -s "${SKIN_CACHE}" ] || { ${skinDigestClause}; } || [ $(( $(date +%s) - $(stat -f %m "${SKIN_CACHE}" 2>/dev/null || echo 0) )) -gt ${SKIN_REFRESH_S} ]; then curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/skin${SKIN_MODE !== "follow" ? "?skin=" + encodeURIComponent(SKIN_MODE) : ""}" > "${SKIN_CACHE}" 2>/dev/null || true; fi; `
  : "";

// The poll captures the HTTP status alongside the body so an expired token or
// offline hive can be told apart from a healthy empty response.
export const command = `${updateCmd}CODE=$(curl -s -D "${DATA_HEADERS}" -o "${DATA_CACHE}" -w '%{http_code}' -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/activity-detail" 2>/dev/null); [ -n "$CODE" ] || CODE=000; ${skinFetch}echo '{"data":'$(if [ "$CODE" = 200 ] && [ -s "${DATA_CACHE}" ]; then cat "${DATA_CACHE}"; else echo 'null'; fi)',"code":"'$CODE'","skin":'$([ -s "${SKIN_CACHE}" ] && cat "${SKIN_CACHE}" || echo '{}')'}'`;

// hive-widget-palette:start
function hiveWidgetPalette(spec, fallback) {
  const base = fallback || {
    background: "rgba(15,15,25,0.88)", surface: "rgba(255,255,255,0.04)",
    text: "#e2e8f0", muted: "#8b949e", border: "rgba(255,255,255,0.08)",
    ok: "#3fb950", warn: "#d29922", error: "#f85149", info: "#58a6ff",
    accent: "#39d2c0", radius: 12, font: "'SF Mono','JetBrains Mono',monospace", fontSize: 11,
  };
  if (!spec) return base;
  const pick = (mode, slot) => {
    const block = (mode && typeof mode === "object") ? mode : {};
    const v = block[slot];
    if (typeof v === "string" && v && v.indexOf("var(") === -1) return v;
    return base[slot];
  };
  let dark = true;
  try { dark = !window.matchMedia || !window.matchMedia("(prefers-color-scheme: light)").matches; } catch (e) { dark = true; }
  const mode = dark ? spec.dark : spec.light;
  return {
    background: pick(mode, "background"), surface: pick(mode, "surface"),
    text: pick(mode, "text"), muted: pick(mode, "muted"), border: pick(mode, "border"),
    ok: pick(mode, "ok"), warn: pick(mode, "warn"), error: pick(mode, "error"),
    info: pick(mode, "info"), accent: pick(mode, "accent"),
    radius: (typeof spec.radius === "number" && spec.radius > 0) ? spec.radius : base.radius,
    font: (spec.fonts && spec.fonts.mono) ? spec.fonts.mono : base.font,
    fontSize: base.fontSize,
  };
}
// hive-widget-palette:end

// ── Connect / error hint (pasted into every widget: Übersicht widgets cannot
//    import each other) ──
// An unconfigured widget teaches the owner how to connect it; a configured one
// whose poll fails (expired token, offline) says how to re-export the token.
const WIDGET_SETUP_STEPS = [
  "Set HIVE_URL at the top of this file to your hive's dashboard URL.",
  "In your hive dashboard open Settings → Widgets → Export token and copy it.",
  "Paste it into WIDGET_TOKEN at the top of this file.",
  "Save; Übersicht reloads automatically.",
];
const widgetConfigured = () => !!(HIVE_URL && WIDGET_TOKEN);
function widgetSetupCard(C) {
  return (
    <div style={{ fontSize: 10 }}>
      <div style={{ fontWeight: 700, marginBottom: 4 }}>Connect this widget</div>
      {WIDGET_SETUP_STEPS.map((step, i) => (
        <div key={i} style={{ fontSize: 9, color: C.muted, marginTop: 2, fontFamily: C.font }}>{i + 1}) {step}</div>
      ))}
    </div>
  );
}
function widgetErrorCard(C, code) {
  const status = code && code !== "200" ? ` (HTTP ${code})` : "";
  return (
    <div style={{ fontSize: 9, color: C.muted, fontFamily: C.font }}>
      No data — the widget token may be expired. Re-export it: Settings → Widgets → Export token, then update WIDGET_TOKEN in this file.{status}
    </div>
  );
}

// monitorHref is the dashboard Activity Monitor filtered to exactly one row:
// the am.kind / am.repo / am.q parameters (hivecommons/hive#15924) make the
// monitor show only that item, matched by kind, repo and number. The widget
// token is read-only by design, so a decision affordance opens this URL and
// the action runs in the dashboard under the operator's own session.
const monitorHref = (it) => {
  const origin = String(HIVE_URL || "").replace(/\/+$/, "");
  if (!origin) return "#activity-monitor-section";
  const params = [];
  if (it && it.kind) params.push("am.kind=" + encodeURIComponent(it.kind));
  if (it && it.repo) params.push("am.repo=" + encodeURIComponent(it.repo));
  if (it && it.number) params.push("am.q=" + encodeURIComponent(String(it.number)));
  return params.length ? `${origin}/?${params.join("&")}#activity-monitor-section` : `${origin}/#activity-monitor-section`;
};

// ageWord renders a lane age in seconds as a compact "3m" / "2h" / "5d".
const ageWord = (sec) => {
  const s = Number(sec) || 0;
  if (s < AGE_MIN_UNIT) return `${Math.max(0, Math.round(s))}s`;
  if (s < AGE_HOUR_UNIT) return `${Math.floor(s / AGE_MIN_UNIT)}m`;
  if (s < AGE_DAY_UNIT) return `${Math.floor(s / AGE_HOUR_UNIT)}h`;
  return `${Math.floor(s / AGE_DAY_UNIT)}d`;
};

// chevrons draws one chevron per lane, filled through the item's lane index.
const chevrons = (C, laneCount, lane) => {
  const n = Math.max(1, laneCount || 0);
  const at = Math.max(0, Math.min(Number(lane) || 0, n - 1));
  return Array.from({ length: n }, (_, i) => (
    <span key={i} style={{ color: i <= at ? C.accent : C.border, marginRight: 1 }}>
      {i <= at ? CHEVRON_FILLED : CHEVRON_EMPTY}
    </span>
  ));
};

// ── Who is working the row ──
// A row held by a live claim draws one small chip naming its holder: the
// hive by default — the most common holder, so an unremarkable hold reads as
// hive work without extra chrome — and a distinct person or ClankeR (capital
// R, user-facing; identifiers and JSON stay lowercase "clanker") glyph only
// when the holder is not the hive. The payload's claimant facts come from
// the same live-claim path the Activity Monitor renders
// (stage_tracker_claimant.go): the row carries claimantKind / claimantName /
// claimantAgeSeconds only while a live claim holds it, so a row with no live
// claim draws nothing — never an inference from lane or age.
// hive-widget-claimant:start
const CLAIMANT_KIND_HIVE = "hive";
const CLAIMANT_KIND_HUMAN = "human";
const CLAIMANT_KIND_CLANKER = "clanker";
// The fallback holder when a payload's claimant carries an empty or unknown
// kind: hive is the common case, so it reads as hive work. One named
// constant, so the assumption is changeable in one place.
const CLAIMANT_KIND_DEFAULT = CLAIMANT_KIND_HIVE;
// The plain-words name of each holder kind, as the tooltip and aria-label
// spell it. ClankeR keeps its capital R.
const CLAIMANT_KIND_NAMES = {
  [CLAIMANT_KIND_HIVE]: "Hive",
  [CLAIMANT_KIND_HUMAN]: "Human",
  [CLAIMANT_KIND_CLANKER]: "ClankeR",
};
// The glyphs are the Activity Monitor's own actor icons (tracker-row.js
// STAGE_TRACKER_ICONS): monochrome strokes over currentColor, so the three
// kinds differ by shape, never by colour alone, in light and dark themes
// alike.
const CLAIMANT_ICON_PATHS = {
  [CLAIMANT_KIND_HIVE]: '<path d="M8 1.5 13.6 4.75v6.5L8 14.5 2.4 11.25v-6.5z"/>',
  [CLAIMANT_KIND_HUMAN]: '<circle cx="8" cy="5" r="3"/><path d="M2.5 14.5a5.5 5.5 0 0 1 11 0"/>',
  [CLAIMANT_KIND_CLANKER]: '<rect x="3" y="5" width="10" height="8" rx="1.5"/><path d="M8 5V2M5 2h6"/><circle cx="6" cy="9" r="0.9"/><circle cx="10" cy="9" r="0.9"/>',
};
const CLAIMANT_ICON_SIZE = 12; // px, the glyph's square inside the chip
const CLAIMANT_CHIP_PAD = 2; // px of chip padding around the glyph

// Pure: the working chip one row draws, or null when no live claim holds it.
// A row with neither a claimant kind nor a claimant name is unheld and draws
// nothing; an empty or unknown kind falls back to CLAIMANT_KIND_DEFAULT
// (hive). The tooltip names the state in plain words — kind, holder, claim
// age — so the indicator is never colour- or shape-alone.
function hiveWidgetClaimantSpec(it) {
  if (!it) return null;
  const kindRaw = String(it.claimantKind || "").trim();
  const name = String(it.claimantName || "").trim();
  if (!kindRaw && !name) return null;
  const kind = (kindRaw === CLAIMANT_KIND_HIVE || kindRaw === CLAIMANT_KIND_HUMAN || kindRaw === CLAIMANT_KIND_CLANKER)
    ? kindRaw
    : CLAIMANT_KIND_DEFAULT;
  const parts = [CLAIMANT_KIND_NAMES[kind] + " working"];
  if (name) parts.push(name);
  const age = Number(it.claimantAgeSeconds);
  if (Number.isFinite(age) && age >= 0) parts.push("claimed " + ageWord(age) + " ago");
  return { kind: kind, name: name, tooltip: parts.join(" · ") };
}
// hive-widget-claimant:end

// The holder's glyph: the Activity Monitor's actor icon for the kind, a
// 16-unit stroke SVG scaled into the chip. The stroke is currentColor, so the
// chip's palette slot paints it in both themes; the shape (hive hexagon,
// person, robot head) is what tells the kinds apart.
function hiveWidgetClaimantIcon(kind) {
  const path = CLAIMANT_ICON_PATHS[kind] || CLAIMANT_ICON_PATHS[CLAIMANT_KIND_DEFAULT];
  return (
    <svg
      viewBox="0 0 16 16"
      width={CLAIMANT_ICON_SIZE}
      height={CLAIMANT_ICON_SIZE}
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      dangerouslySetInnerHTML={{ __html: path }}
    />
  );
}

// ── Decision letters ──
// Each decision affordance is one letter, matching the operator's key map, so
// a row's actions read the same in the widget as on the keyboard: a approve,
// l let hive decide, m merge, h hold (release on a held row). The payload
// names the actions it offers and whether the server allows them (a held row's
// "Let hive decide" is off); the widget only letter-izes verbs in this table.
// A verb outside it — Accept triage, whose dialog the dashboard owns — keeps
// its home in the dashboard's row menu, reached from the row's identity link.
// hive-widget-actions:start
const ACTION_LETTERS = [
  { action: "decide:approve", letter: "a", name: "Approve" },
  { action: "decide:delegate", letter: "l", name: "Let hive decide" },
  { action: "decide:merge-now", letter: "m", name: "Merge" },
  { action: "decide:queue-merge", letter: "m", name: "Merge" },
  { action: "hold", letter: "h", name: "Hold" },
  { action: "release", letter: "h", name: "Release hold" },
];

// Pure: the table entry for one payload action, or null when the widget does
// not letter it.
function hiveWidgetActionLetter(action) {
  const a = String(action || "");
  for (let i = 0; i < ACTION_LETTERS.length; i++) {
    if (ACTION_LETTERS[i].action === a) return ACTION_LETTERS[i];
  }
  return null;
}

// ── The CI gate on the letters ──
// A row whose head's CI is red or inconclusive offers no approval and no
// merge: `a` and `m` are not drawn. Only a head with a check actually
// failing renames `l` to the author nudge; an inconclusive head has nothing
// for an author to fix, and a sentinel hold is a maintainer confirmation, so
// both keep "Let hive decide" (hivecommons/hive#24344). The row carries the
// state as `ci` (green | red | inconclusive | running), the same one the
// Activity Monitor reads from human_gate.ci; the server also narrows the
// decisions list itself, and this keeps the letters honest on an older
// payload or a hand-built row.
const CI_NUDGE_NAME = "Ask author to fix CI";
const CI_BLOCKED_LETTERS = ["a", "m"];
function hiveWidgetCIBlocks(it) {
  const ci = String((it && it.ci) || "");
  return ci === "red" || ci === "inconclusive";
}
// Pure: whether the decision letter is the author nudge on this row.
function hiveWidgetCINudges(it) {
  const ci = String((it && it.ci) || "");
  return ci === "red" && !(it && it.sentinelAlert === true);
}

// Pure: the letter affordances one row shows, in the payload's order. One
// chip per letter: merge-now and queue-merge are the same verb to the
// operator, so an enabled twin replaces a disabled one rather than drawing two
// `m`s. `enabled` keeps the server's answer; a disabled letter renders muted
// with the server's reason and links nowhere. On a CI-blocked head the
// approval and the merge are gone and the decision letter is the nudge.
function hiveWidgetRowActions(it) {
  const list = Array.isArray(it && it.decisions) ? it.decisions : [];
  const blocked = hiveWidgetCIBlocks(it);
  const nudgeAllowed = hiveWidgetCINudges(it);
  const byLetter = {};
  const out = [];
  for (let i = 0; i < list.length; i++) {
    const dec = list[i] || {};
    const spec = hiveWidgetActionLetter(dec.action);
    if (!spec) continue;
    if (blocked && CI_BLOCKED_LETTERS.indexOf(spec.letter) >= 0) continue;
    const nudge = nudgeAllowed && String(dec.action || "") === "decide:delegate";
    const entry = {
      letter: spec.letter,
      // The nudge's own name, never the generic "Let hive decide": on this
      // head the verb is not a merge decision (the server drops the
      // approval and the merges itself; this keeps the letters honest on an
      // older payload too).
      name: nudge ? CI_NUDGE_NAME : spec.name,
      action: String(dec.action || ""),
      enabled: dec.enabled !== false,
      reason: String(dec.reason || ""),
    };
    const at = byLetter[entry.letter];
    if (at === undefined) { byLetter[entry.letter] = out.length; out.push(entry); continue; }
    if (!out[at].enabled && entry.enabled) out[at] = entry;
  }
  return out;
}
// hive-widget-actions:end

let pos = POSITION;
try { const s = localStorage.getItem(STORAGE_KEY); if (s) pos = JSON.parse(s); } catch (e) { /* ignore */ }
const onDragStart = (e) => {
  const start = { x: e.clientX, y: e.clientY };
  const begin = { ...pos };
  const el = e.target.closest("[data-hive-widget]");
  const move = (ev) => {
    pos = { top: Math.max(0, begin.top + ev.clientY - start.y), left: Math.max(0, begin.left + ev.clientX - start.x) };
    if (el) { el.style.top = pos.top + "px"; el.style.left = pos.left + "px"; }
  };
  const end = () => {
    try { localStorage.setItem(STORAGE_KEY, JSON.stringify(pos)); } catch (e2) { /* ignore */ }
    document.removeEventListener("mousemove", move);
    document.removeEventListener("mouseup", end);
  };
  document.addEventListener("mousemove", move);
  document.addEventListener("mouseup", end);
  e.preventDefault();
};

// render() runs again on every poll (refreshFrequency), so the body height and
// the card width live at module scope like POSITION, not in component state,
// or a resize would snap back at the next refresh. Reads localStorage once.
let widgetHeight = HEIGHT_DEFAULT;
try {
  const storedH = Number(localStorage.getItem(HEIGHT_KEY));
  if (storedH >= HEIGHT_MIN && storedH <= HEIGHT_MAX) widgetHeight = storedH;
} catch (e) { /* ignore */ }
let widgetWidth = WIDTH_DEFAULT;
try {
  const storedW = Number(localStorage.getItem(WIDTH_KEY));
  if (storedW >= WIDTH_MIN && storedW <= WIDTH_MAX) widgetWidth = storedW;
} catch (e) { /* ignore */ }

export const render = ({ output }) => {
  let parsed;
  try { parsed = JSON.parse(output); } catch { parsed = null; }
  const C = hiveWidgetPalette(parsed && parsed.skin, null);
  const d = parsed && parsed.data;
  const code = parsed && parsed.code;
  const configured = widgetConfigured();
  const fetchOk = configured && code === "200" && !!d;
  const online = fetchOk && d.available !== false;

  const lanes = (d && d.lanes) || [];
  const items = (d && d.items) || [];
  const nh = (d && d.needsHuman) || 0;
  // Rows the queue holds but this card does not draw: the payload's bound
  // (truncated) and MAX_ITEMS_SHOWN both cut the list, so say "+N more"
  // whenever either did, not only when the server truncated (#23622).
  const hidden = Math.max(0, ((d && d.total) || 0) - items.length);
  // BP split is new; older hives report only the single backlog number.
  const haveSplit = d && typeof d.backlogIssues === "number" && typeof d.backlogPRs === "number";
  // Compare this poll's lanes with the last one seen and animate each newly
  // merged row once. mergePrev is module scope because render() runs fresh on
  // every poll; a failed/offline poll (items empty) must not erase it, so only
  // a real payload updates it.
  let mergedShown = null; // the counter's number; null = the hive sent no ledger
  let counterSpecs = []; // total / today / 7d, as rendered in the header
  let velocitySpec = null; // the ledger's merge rate, beside the counters
  if (fetchOk && online) {
    const reduced = hiveWidgetReducedMotion();
    const merged = hiveWidgetMergedSummary(d);
    const mergePlan = hiveWidgetMergePlan(mergePrev, items, lanes, {
      reducedMotion: reduced,
      truncated: hidden > 0,
      mergedRecent: merged ? merged.recent : null,
      prevRecentKeys: mergeRecentKeys,
      // Stamp the poll instant so a merge witnessed before midnight stops
      // counting toward "today" at the ledger's roll, exactly like the
      // dashboard chip's day_start filter.
      now: Date.now(),
    });
    mergePrev = mergePlan.next;
    mergeRecentKeys = mergePlan.nextRecentKeys;
    // The counter uses merges, not fresh: reduced motion empties fresh (no
    // row flash, no toast) but a merge still has to raise the number.
    const nextCounter = hiveWidgetMergedNext(mergeCounter, merged, mergePlan.merges);
    if (nextCounter) {
      const prevShown = mergeCounter ? mergeCounter.shown : null;
      const prevPeriods = mergePeriodPrev;
      const nextPeriods = hiveWidgetMergedPeriods(merged, mergePlan.merges);
      mergeCounter = nextCounter;
      mergePeriodPrev = nextPeriods;
      mergedShown = nextCounter.shown;
      const celebration = hiveWidgetCelebrationPlan(reduced, mergePlan.fresh.length, MERGE_FLIGHT_MAX);
      // Hold the drum at its previous value while a bee is in the air, so the
      // roll lands with the glyph (dashboard #15568); otherwise draw the new
      // value and roll immediately.
      counterSpecs = hiveWidgetCounterSpecs(mergedShown, prevShown, nextPeriods, prevPeriods, merged, celebration.roll === "landing");
      // The rate is plain text beside the counters — no wheel, no flight —
      // so it updates on every poll regardless of the celebration plan.
      velocitySpec = hiveWidgetVelocitySpec(merged);
      if (mergePlan.fresh.length) {
        scheduleMergeFlourish(mergePlan.fresh, C, counterSpecs, celebration);
      } else if (!reduced) {
        scheduleOdometerRoll(counterSpecs, true);
      }
    } else {
      // No merged ledger in the payload (an older hive): show no counter at
      // all rather than a fake zero, and forget any stale state.
      mergeCounter = null;
      mergePeriodPrev = { today: null, week: null };
      velocitySpec = null;
    }
  }

  const container = {
    position: "fixed", top: pos.top, left: pos.left, width: widgetWidth,
    minWidth: WIDTH_MIN, maxWidth: WIDTH_MAX, boxSizing: "border-box",
    background: C.background, backdropFilter: "blur(14px)", WebkitBackdropFilter: "blur(14px)",
    borderRadius: C.radius, border: `1px solid ${C.border}`, padding: 14,
    fontFamily: C.font, fontSize: C.fontSize, color: C.text, lineHeight: 1.4, zIndex: 9999,
  };
  const header = { display: "flex", alignItems: "center", gap: 6, fontSize: 13, fontWeight: 700, letterSpacing: 1, marginBottom: 8 };
  const summary = { display: "flex", gap: 10, fontSize: 9, color: C.muted, marginBottom: 8 };
  // One row, one line. The row is a flex line of fixed height with nowrap and
  // hidden overflow, so nothing can wrap into a second line — a narrow card
  // ellipsises the title instead. The row container is a div, not an anchor:
  // the identity (chevrons, kind/number, title) is the identity link, and the
  // PR chip and the letter affordances are their own sibling anchors.
  const rowLine = {
    display: "flex", alignItems: "center", gap: 5, height: ROW_LINE_H,
    minWidth: 0, flexWrap: "nowrap", whiteSpace: "nowrap", overflow: "hidden",
    fontSize: 9, marginBottom: 2,
  };
  const identityLink = {
    display: "flex", alignItems: "baseline", gap: 6, flex: "1 1 auto",
    minWidth: 0, overflow: "hidden", textDecoration: "none", color: C.text,
  };
  const kindCol = { flex: "0 0 auto", color: C.muted, fontSize: 8, whiteSpace: "nowrap", minWidth: KIND_MIN_W };
  const titleCol = { overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", flex: "1 1 auto", minWidth: 0, color: C.text };
  const metaCol = {
    marginLeft: "auto", color: C.muted, fontSize: 8, whiteSpace: "nowrap",
    flex: "0 0 auto", maxWidth: META_MAX_W, overflow: "hidden", textOverflow: "ellipsis",
  };
  const chev = { letterSpacing: 0, fontSize: 10, whiteSpace: "nowrap", flex: "0 0 auto" };
  // The paired PR is one compact chip on the same line; its title rides in the
  // tooltip, never on the row.
  const pairChip = {
    flex: "0 0 auto", display: "inline-block", boxSizing: "border-box",
    fontSize: 8, color: C.muted, textDecoration: "none",
    border: `1px solid ${C.border}`, borderRadius: 4, padding: "0 3px",
    maxWidth: PAIR_CHIP_MAX_W, overflow: "hidden", textOverflow: "ellipsis",
    whiteSpace: "nowrap", lineHeight: `${ROW_LINE_H - 6}px`,
  };
  // The hold indicator is a filled chip; the hold affordance in the action
  // cluster is an outlined square, so "this row is held" never reads as the
  // letter that holds it.
  const holdIndicator = {
    flex: "0 0 auto", fontSize: 8, fontWeight: 700, color: C.background,
    background: C.info, borderRadius: 4, padding: "0 4px",
    lineHeight: `${ROW_LINE_H - 6}px`,
  };
  const nhChip = { flex: "0 0 auto", fontSize: 8, fontWeight: 700, color: C.background, background: C.warn, borderRadius: 6, padding: "0 4px" };
  // The working chip: the same filled-chip treatment h and NH use (a filled
  // background, the glyph in the background colour) on the existing palette
  // — ok reads as "moving", beside hold's info and NH's warn. It is a fixed
  // square, never flexed to grow, so it fits ROW_LINE_H without wrapping and
  // without pushing the title or the lane: a narrow card ellipsises the
  // title instead. The kinds differ by glyph shape, not by colour.
  const claimantChip = {
    flex: "0 0 auto", display: "inline-flex", alignItems: "center", justifyContent: "center",
    boxSizing: "border-box", width: CLAIMANT_ICON_SIZE + 2 * CLAIMANT_CHIP_PAD,
    height: ROW_LINE_H - 6, borderRadius: 4, padding: CLAIMANT_CHIP_PAD,
    color: C.background, background: C.ok, whiteSpace: "nowrap",
  };
  const actionCluster = { display: "flex", alignItems: "center", gap: 3, flex: "0 0 auto" };
  const actionChip = (enabled) => ({
    flex: "0 0 auto", display: "inline-block", boxSizing: "border-box",
    width: ACTION_CHIP_SIZE, height: ACTION_CHIP_SIZE, textAlign: "center",
    lineHeight: `${ACTION_CHIP_SIZE - 2}px`, fontSize: 8, fontWeight: 700,
    borderRadius: 3, textDecoration: "none", background: "transparent",
    border: `1px solid ${enabled ? C.accent : C.border}`,
    color: enabled ? C.accent : C.muted,
    whiteSpace: "nowrap",
  });
  // Persisted, drag-resizable body height and card width (bottom-right grip
  // below the rows). The grip tracks both axes: horizontal drag widens the
  // card, vertical drag grows the scroll body.
  const onResizeStart = (e) => {
    e.preventDefault();
    const startX = e.clientX;
    const startY = e.clientY;
    const startW = widgetWidth;
    const startH = widgetHeight;
    const el = e.target.closest("[data-hive-widget]");
    const move = (ev) => {
      widgetWidth = Math.max(WIDTH_MIN, Math.min(WIDTH_MAX, startW + (ev.clientX - startX)));
      widgetHeight = Math.max(HEIGHT_MIN, Math.min(HEIGHT_MAX, startH + (ev.clientY - startY)));
      if (el) el.style.width = widgetWidth + "px";
      const body = document.querySelector("[data-hive-widget-body]");
      if (body) body.style.maxHeight = widgetHeight + "px";
    };
    const up = () => {
      window.removeEventListener("mousemove", move);
      window.removeEventListener("mouseup", up);
      try {
        localStorage.setItem(WIDTH_KEY, String(widgetWidth));
        localStorage.setItem(HEIGHT_KEY, String(widgetHeight));
      } catch (e2) { /* ignore */ }
    };
    window.addEventListener("mousemove", move);
    window.addEventListener("mouseup", up);
  };

  return (
    <div style={container} data-hive-widget>
      <style dangerouslySetInnerHTML={{ __html: hiveWidgetScrollbarCss() }} />
      <div style={header} data-hive-merge-header>
        <span onMouseDown={onDragStart} style={{ cursor: "grab", color: C.muted, userSelect: "none" }}>⋮⋮</span>
        <span>ACTIVITY DETAIL</span>
        {counterSpecs.length > 0 && (
          <span data-hive-merged-counters style={{ display: "inline-flex", alignItems: "center", gap: 7 }}>
            {counterSpecs.map((spec) => (
              <span
                key={spec.key}
                data-hive-merged-counter={spec.key}
                title={spec.tooltip}
                style={{ display: "inline-flex", alignItems: "baseline", gap: 2, fontSize: 9, fontWeight: 700, color: C.ok, whiteSpace: "nowrap" }}
              >
                <span style={{ color: C.muted, fontSize: 8 }}>{spec.label}</span>
                {hiveWidgetOdometer(spec.key, spec.display)}
              </span>
            ))}
            {velocitySpec && (
              <span
                data-hive-merged-counter="velocity"
                title={velocitySpec.tooltip}
                style={{ display: "inline-flex", alignItems: "baseline", gap: 2, fontSize: 9, fontWeight: 700, color: C.ok, whiteSpace: "nowrap" }}
              >
                <span style={{ color: C.muted, fontSize: 8 }}>{velocitySpec.label}</span>
                {/* A rate, not a count: plain text, no wheels, so reduced
                    motion needs no branch. A fixed min width means a poll
                    that changes 0.0 to 12.0 never reflows the header. */}
                <span data-hive-merged-velocity aria-label={velocitySpec.text} style={{ display: "inline-block", minWidth: "3.2em", fontVariantNumeric: "tabular-nums" }}>
                  {velocitySpec.text}
                </span>
              </span>
            )}
          </span>
        )}
        {nh > 0 && (
          <span style={{ fontSize: 9, fontWeight: 700, color: C.background, background: C.warn, borderRadius: 8, padding: "1px 6px" }}>
            {nh} need you
          </span>
        )}
        <span style={{ marginLeft: "auto", fontSize: 8, color: d && d.available === false ? C.error : C.ok }}>
          {d && d.available === false ? "○ offline" : "● live"}
        </span>
      </div>

      {!configured ? (
        widgetSetupCard(C)
      ) : !fetchOk ? (
        widgetErrorCard(C, code)
      ) : !online ? (
        <div style={{ color: C.muted, fontSize: 11 }}>no data</div>
      ) : (
        <div>
          <div style={summary}>
            {haveSplit ? (
              <span title="issues / PRs">BP <b style={{ color: C.text }}>{d.backlogIssues}</b>/<b style={{ color: C.text }}>{d.backlogPRs}</b></span>
            ) : (
              <span>queue <b style={{ color: C.text }}>{(d && d.backlog) || 0}</b></span>
            )}
            <span>needs human <b style={{ color: nh > 0 ? C.warn : C.text }}>{nh}</b></span>
            {d && d.onHold > 0 && (
              <span>on hold <b style={{ color: C.info }}>{d.onHold}</b></span>
            )}
            <span>moving <b style={{ color: C.ok }}>{(d && d.moving) || 0}</b></span>
          </div>

          <div
            data-hive-widget-body
            style={{ borderTop: `1px solid ${C.border}`, paddingTop: 6, maxHeight: widgetHeight, overflowY: "auto", overflowX: "auto", overscrollBehavior: "contain" }}
          >
            {items.map((it, i) => {
              const label = (it.title || `${it.kind || "item"} #${it.number}`);
              const paired = !!it.PR;
              const prLabel = it.prTitle || `PR #${it.PR}`;
              const actions = hiveWidgetRowActions(it);
              // The row's holder, from the payload's live-claim facts; null
              // on an unheld row, so no indicator is drawn.
              const claimant = hiveWidgetClaimantSpec(it);
              // Needs-human rows open this exact item in the hive's activity
              // monitor where the decisions live; other rows open it on
              // GitHub. The widget token is read-only by design, so the widget
              // never mutates — every letter affordance below is a link to the
              // dashboard item, where the action runs under the operator's own
              // session.
              const repoHref = it.repo && it.number
                ? `https://github.com/${it.repo}/${it.kind === "pr" ? "pull" : "issues"}/${it.number}`
                : null;
              const href = it.needsHuman ? monitorHref(it) : repoHref;
              const prHref = paired && it.repo
                ? `https://github.com/${it.repo}/pull/${it.PR}`
                : null;
              return (
                <div key={i} style={rowLine} data-hive-merge-key={hiveWidgetMergeKey(it) || undefined} data-hive-row>
                  <a
                    href={href || undefined}
                    target="_blank"
                    rel="noopener noreferrer"
                    style={identityLink}
                    title={
                      (it.onHold ? "On hold — paused on purpose. " : "") +
                      (it.needsHuman ? "Needs you — click to open this item in the hive dashboard. " : "") +
                      (it.needsHumanReason ? it.needsHumanReason + " — " : "") +
                      (href || label) +
                      (paired ? " · paired with " + prLabel : "")
                    }
                  >
                    <span style={chev} aria-hidden="true">{chevrons(C, lanes.length, it.lane)}</span>
                    <span style={kindCol}>
                      {(it.kind === "pr" ? "PR" : "issue") + (it.number ? ` #${it.number}` : "")}
                    </span>
                    <span style={titleCol}>
                      {label}
                    </span>
                  </a>
                  {paired && prHref && (
                    <a
                      href={prHref}
                      target="_blank"
                      rel="noopener noreferrer"
                      style={pairChip}
                      title={`PR #${it.PR} — ${prLabel}`}
                      data-hive-pair-chip
                    >
                      PR #{it.PR}
                    </a>
                  )}
                  {claimant && (
                    <span
                      style={claimantChip}
                      title={claimant.tooltip}
                      role="img"
                      aria-label={claimant.tooltip}
                      data-hive-claimant={claimant.kind}
                      data-hive-claimant-working
                    >
                      {hiveWidgetClaimantIcon(claimant.kind)}
                    </span>
                  )}
                  {it.onHold && (
                    <span style={holdIndicator} title="On hold — paused on purpose" data-hive-hold-indicator>
                      {HOLD_CHIP}
                    </span>
                  )}
                  {it.needsHuman && (
                    <span style={nhChip} title="Needs you">
                      {NH_CHIP}
                    </span>
                  )}
                  <span style={metaCol}>
                    {it.laneName ? `${it.laneName} · ` : ""}{ageWord(it.ageSeconds)}
                  </span>
                  {actions.length > 0 && (
                    <span style={actionCluster} data-hive-row-actions>
                      {actions.map((act) => act.enabled ? (
                        <a
                          key={act.letter}
                          href={monitorHref(it)}
                          target="_blank"
                          rel="noopener noreferrer"
                          style={actionChip(true)}
                          title={`${act.name} — opens this item in the hive dashboard, where ${act.name} runs`}
                          data-hive-action={act.letter}
                        >
                          {act.letter}
                        </a>
                      ) : (
                        <span
                          key={act.letter}
                          style={actionChip(false)}
                          title={`${act.name} — unavailable: ${act.reason || "not available on this row"}`}
                          data-hive-action={act.letter}
                          aria-disabled="true"
                        >
                          {act.letter}
                        </span>
                      ))}
                    </span>
                  )}
                </div>
              );
            })}
            {items.length === 0 && <div style={{ fontSize: 9, color: C.muted }}>no open work</div>}
            {hidden > 0 && (
              <div style={{ fontSize: 8, color: C.muted, marginTop: 4 }}>+{hidden} more — open the hive dashboard for the rest</div>
            )}
          </div>
          <div
            onMouseDown={onResizeStart}
            title="Drag to resize"
            style={{ cursor: "nwse-resize", textAlign: "right", color: C.muted, fontSize: 9, marginTop: 4, userSelect: "none" }}
          >⤡ resize</div>
        </div>
      )}
    </div>
  );
};
