// Hive Activity — Übersicht widget (focused panel)
// hive-widget-name: activity
// hive-widget-file: activity.widget.jsx
// hive-widget-version: sha256:unknown
//
// This file updates itself (see Auto-update below): on start and at most once
// a day it fetches its latest source from the hive and replaces itself,
// keeping the configuration block. Files without the hive-widget-name marker
// (or the original shipped header) are never touched.
// Install: copy this file into ~/Library/Application Support/Übersicht/widgets/
// Requires: a Hive dashboard and a read-only widget token (Export → ⬇ macOS widgets).
//
// One focused panel: recent runs, the PRs and issues the hive opened, every
// merge observed in the watched repos (any author), and a compact merge
// sparkline, all over the same trailing window. Skin-aware (RFC #22969
// S-51): the palette, fonts and radius come from GET /api/widget/skin, re-read
// at most every SKIN_REFRESH_S seconds. Offline or unauthenticated, the widget
// keeps the plain palette below and shows "no data".

// ── Configuration — the dashboard's Export fills these in ──
// hive-widget-config:start
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 600, left: 20 };
const STORAGE_KEY = "hive-activity-widget-pos";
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
const WIDGET_NAME = "activity";
const WIDGET_FILE = "activity.widget.jsx";
const UPDATE_STAMP = "/tmp/hive-widget-update-activity.stamp";
const LEGACY_HEADER = "// Hive Activity — Übersicht widget (focused panel)";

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


const REFRESH_MS = 15000; // bounded poll; activity moves on the minute, not the second
const SKIN_REFRESH_S = 60; // ≤ 60 s staleness bound between palette re-reads (RFC)
const SKIN_CACHE = "/tmp/hive-widget-skin-activity.json";
const DATA_CACHE = "/tmp/hive-widget-data-activity.json";
const DATA_HEADERS = "/tmp/hive-widget-data-activity.headers";
const SPARK_W = 100;
const SPARK_H = 26;
const RUN_TITLE_MAX = 34;
const DIM = 12;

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
export const command = `${updateCmd}CODE=$(curl -s -D "${DATA_HEADERS}" -o "${DATA_CACHE}" -w '%{http_code}' -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/activity" 2>/dev/null); [ -n "$CODE" ] || CODE=000; ${skinFetch}echo '{"data":'$(if [ "$CODE" = 200 ] && [ -s "${DATA_CACHE}" ]; then cat "${DATA_CACHE}"; else echo 'null'; fi)',"code":"'$CODE'","skin":'$([ -s "${SKIN_CACHE}" ] && cat "${SKIN_CACHE}" || echo '{}')'}'`;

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

const sparkPoints = (values, w, h) => {
  if (!values || values.length === 0) return "";
  const max = Math.max(1, ...values);
  const n = values.length;
  return values.map((v, i) => {
    const x = n <= 1 ? 0 : (i / (n - 1)) * w;
    const y = h - (v / max) * h;
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  }).join(" ");
};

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

// hive-widget-activity:start
// What each stat measures, in the words the widget renders beside the number.
// The server-side twin is widgetActivityResponse's doc comment
// (api_widget_panels.go); keep the two in step.
//
// Every count shares the same trailing window (the payload's windowHours).
// The populations differ, and the labels must not let one number be read as
// another's kind:
//   merges - every merge observed in the repos the hive watches, by any
//            author (a hive path, a person, or another bot);
//   PRs    - pull requests the hive's agents opened;
//   issues - issues the hive filed (agents or the hive itself).
// The sparkline is merges per hour over that window, with the still-filling
// current hour trimmed so the right edge cannot read as a collapse.
const HIVE_ACTIVITY_LEGACY_RUNS_NOTE = "no recent runs";

// hiveActivityWindowSuffix renders the window a stat counts over, so a bare
// number is never read as all time. windowHours <= 0 (a payload that predates
// the field) renders no suffix rather than a wrong one.
function hiveActivityWindowSuffix(windowHours) {
  return windowHours > 0 ? " · " + windowHours + "h" : "";
}

// hiveActivityStatTitles is each stat's population qualifier: the tooltip that
// says WHO and WHAT the number counts, not just when.
function hiveActivityStatTitles(windowHours) {
  const windowText = windowHours > 0 ? " over the trailing " + windowHours + " hours" : "";
  return {
    merges: "Merges observed in the repos the hive watches" + windowText + ", by any author (hive, human or bot)",
    prs: "Pull requests the hive's agents opened" + windowText,
    issues: "Issues the hive filed (agents or the hive itself)" + windowText,
  };
}

// hiveActivitySparklineLabel names the sparkline's series and window.
function hiveActivitySparklineLabel(windowHours) {
  return windowHours > 0
    ? "Merges per hour over the trailing " + windowHours + " hours"
    : "Merges per hour";
}

// hiveActivitySparklineCaption is the visible caption under the sparkline,
// tying it to merges and the window.
function hiveActivitySparklineCaption(windowHours) {
  return windowHours > 0
    ? "merges per hour · " + windowHours + "h"
    : "merges per hour";
}

// hiveActivitySubtitle is the one-line explanation of the three headline
// figures, shown above the grid when there is room.
function hiveActivitySubtitle(windowHours) {
  return windowHours > 0
    ? "hive activity in the last " + windowHours + "h"
    : "hive activity";
}

// hiveActivityRunsEmptyNote distinguishes the two ways the run list can be
// empty, so an absence of run history is never rendered as an absence of
// activity. runsKnown is false when the run-history source itself is absent
// (the status snapshot carries no RunHistory); true when it projected and
// found no finished runs; undefined on a payload from before the field, where
// the two cannot be told apart and the legacy wording stays.
//
// The "true" wording says "yet" rather than naming a period: RecentRuns is the
// most recent finished runs whenever they completed, never narrowed to a time
// range, so a period phrase would claim a span the list does not have.
// "Finished" is also the distinction that matters here: a run in flight is a
// Runs-section card, not a footer row.
function hiveActivityRunsEmptyNote(runsKnown) {
  if (runsKnown === true) return "no finished runs yet";
  if (runsKnown === false) return "run history unavailable";
  return HIVE_ACTIVITY_LEGACY_RUNS_NOTE;
}
// hive-widget-activity:end

const stat = (C, label, value, color, title) => (
  <div title={title} style={{ display: "flex", flexDirection: "column", gap: 1 }}>
    <span style={{ fontSize: 8, color: C.muted, textTransform: "uppercase", letterSpacing: 0.6 }}>{label}</span>
    <span style={{ fontSize: 18, fontWeight: 700, color: color || C.text }}>{value}</span>
  </div>
);

export const render = ({ output }) => {
  let parsed;
  try { parsed = JSON.parse(output); } catch { parsed = null; }
  const C = hiveWidgetPalette(parsed && parsed.skin, null);
  const d = parsed && parsed.data;
  const code = parsed && parsed.code;
  const configured = widgetConfigured();
  const fetchOk = configured && code === "200" && !!d;
  const online = fetchOk && d.available !== false;
  // The window every count shares, and the population words each stat's
  // tooltip carries: a bare number must never be read as all time, and the
  // merges count (any author) must never be read as hive-opened PRs.
  const statHours = online ? (d.windowHours || 0) : 0;
  const statTitles = hiveActivityStatTitles(statHours);
  const statSuffix = hiveActivityWindowSuffix(statHours);

  const container = {
    position: "fixed", top: pos.top, left: pos.left, width: 300, boxSizing: "border-box",
    background: C.background, backdropFilter: "blur(14px)", WebkitBackdropFilter: "blur(14px)",
    borderRadius: C.radius, border: `1px solid ${C.border}`, padding: 14,
    fontFamily: C.font, fontSize: C.fontSize, color: C.text, lineHeight: 1.4, zIndex: 9999,
  };
  const header = { display: "flex", alignItems: "center", gap: 6, fontSize: 13, fontWeight: 700, letterSpacing: 1, marginBottom: 10 };
  const grid = { display: "grid", gridTemplateColumns: "repeat(3, 1fr)", gap: 8, marginBottom: 10 };
  const runRow = { display: "flex", gap: 6, fontSize: 9, color: C.muted, marginTop: 2, alignItems: "baseline" };

  return (
    <div style={container} data-hive-widget>
      <div style={header}>
        <span onMouseDown={onDragStart} style={{ cursor: "grab", color: C.muted, userSelect: "none" }}>⋮⋮</span>
        <span>ACTIVITY</span>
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
          <div style={{ fontSize: 8, color: C.muted, marginBottom: 4 }}>
            {hiveActivitySubtitle(statHours)}
          </div>
          <div style={grid}>
            {stat(C, "merges" + statSuffix, d.merged || 0, C.ok, statTitles.merges)}
            {stat(C, "PRs opened" + statSuffix, d.prsOpened || 0, C.info, statTitles.prs)}
            {stat(C, "issues" + statSuffix, d.issuesCreated || 0, C.accent, statTitles.issues)}
          </div>
          <svg
            width="100%"
            height={SPARK_H}
            viewBox={`0 0 ${SPARK_W} ${SPARK_H}`}
            preserveAspectRatio="none"
            role="img"
            aria-label={hiveActivitySparklineLabel(d.windowHours || 0)}
            style={{ display: "block", marginBottom: 2 }}
          >
            <title>{hiveActivitySparklineLabel(d.windowHours || 0)}</title>
            <polyline fill="none" stroke={C.ok} strokeWidth="1.5" points={sparkPoints(d.sparkline, SPARK_W, SPARK_H)} />
          </svg>
          <div style={{ fontSize: 7, color: C.muted, marginBottom: 8, textAlign: "center" }}>
            {hiveActivitySparklineCaption(statHours)}
          </div>
          <div style={{ borderTop: `1px solid ${C.border}`, paddingTop: 6 }}>
            {(d.recentRuns || []).map((r, i) => (
              <div key={i} style={runRow}>
                <span style={{ color: r.outcome === "merged" ? C.ok : C.info }}>›</span>
                <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", maxWidth: 250 }}>
                  {(r.title || r.repo || "run").slice(0, RUN_TITLE_MAX)}
                </span>
                <span style={{ marginLeft: "auto", color: C.muted, fontSize: 8 }}>{r.stage || ""}</span>
              </div>
            ))}
            {(d.recentRuns || []).length === 0 && (
              <div style={{ fontSize: 9, color: C.muted }}>{hiveActivityRunsEmptyNote(d.runsKnown)}</div>
            )}
          </div>
        </div>
      )}
    </div>
  );
};
