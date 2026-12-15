// Hive Status — Übersicht Widget
// hive-widget-name: hive-status
// hive-widget-file: hive-status.widget.jsx
// hive-widget-version: sha256:unknown
//
// This file updates itself (see Auto-update below): on start and at most once
// a day it fetches its latest source from the hive and replaces itself,
// keeping the configuration block. Files without the hive-widget-name marker
// (or the original shipped header) are never touched.
// Install: copy hive-status.widget/ to ~/Library/Application Support/Übersicht/widgets/
// Requires: hive dashboard running at HIVE_URL below
// Drag the ⋮⋮ handle to reposition. Drag edges/corner to resize. Both persist automatically.
//
// Skin-aware (RFC #22969 S-51): the palette, fonts and radius come from the
// dashboard's GET /api/widget/skin, which resolves the hive's current skin
// (or the one pinned in SKIN_MODE). The palette is re-read at most every
// 10 minutes and only re-rendered when the skin digest changes; offline or
// unauthenticated, the widget keeps the plain palette below. macOS light
// appearance picks the skin's light palette, dark the dark one.

// ── Configuration — the dashboard's Export → ⬇ macOS widgets fills these in ──
// HIVE_URL: the hive origin the widget polls.
// hive-widget-config:start
const HIVE_URL = "";
// WIDGET_TOKEN: the hive's read-only widget token (Settings → iPhone widget
// mints one); it authenticates exactly the widget's read-only endpoints.
const WIDGET_TOKEN = "";
// SKIN_MODE: "follow" tracks the hive's current look; a pinned
// "<owner>/<slug>[@version]" freezes one skin.
const SKIN_MODE = "follow";
// PANELS: which panels to render, in order — "governor", "agents", "repos".
// A per-panel export sets a single entry so each panel is its own widget.
const PANELS = ["governor", "agents", "repos"];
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
const WIDGET_NAME = "hive-status";
const WIDGET_FILE = "hive-status.widget.jsx";
const UPDATE_STAMP = "/tmp/hive-widget-update-hive-status.stamp";
const LEGACY_HEADER = "// Hive Status — Übersicht Widget";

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


const REFRESH_MS = 5000;
const SKIN_REFRESH_S = 60; // ≤ 60 s staleness bound between palette re-reads (RFC)
const SKIN_CACHE = "/tmp/hive-widget-skin.json";
const DATA_CACHE = "/tmp/hive-widget-data-status.json";
const DATA_HEADERS = "/tmp/hive-widget-data-status.headers";
const RESTART_WARN_THRESHOLD = 5;
const RESTART_HIGH_THRESHOLD = 20;
const COVERAGE_TARGET = 91;
const COVERAGE_WARN_OFFSET = 10;
const BUDGET_SAFE_PCT = 50;
const BUDGET_WARN_PCT = 85;
const GAUGE_MAX_QUEUE = 30;
const MTTR_GOOD_MIN = 60;
const MTTR_WARN_MIN = 180;
const DEFAULT_WIDTH = 340;
const DEFAULT_HEIGHT = 500;
const MIN_WIDTH = 260;
const MIN_HEIGHT = 200;
const RESIZE_HANDLE_SIZE = 8;
const STORAGE_KEY = "hive-widget-pos";
const SIZE_STORAGE_KEY = "hive-widget-size";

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
export const command = `${updateCmd}CODE=$(curl -s -D "${DATA_HEADERS}" -o "${DATA_CACHE}" -w '%{http_code}' "${HIVE_URL}/api/status" 2>/dev/null); [ -n "$CODE" ] || CODE=000; ${skinFetch}echo '{"status":'$(if [ "$CODE" = 200 ] && [ -s "${DATA_CACHE}" ]; then cat "${DATA_CACHE}"; else echo 'null'; fi)',"code":"'$CODE'","skin":'$([ -s "${SKIN_CACHE}" ] && cat "${SKIN_CACHE}" || echo '{}')'}'`;

// hive-widget-palette:start
// Pure palette resolution, kept free of JSX so the node test
// (ubersicht_widget.test.js) can lift it out of this file and run it against
// every built-in skin. `spec` is one /api/widget/skin response (or null when
// offline); `fallback` is the plain palette the widget shipped with.
function hiveWidgetPalette(spec, fallback) {
  const base = fallback || {
    background: "rgba(15, 15, 25, 0.88)",
    surface: "rgba(255,255,255,0.04)",
    text: "#e2e8f0",
    muted: "#8b949e",
    dimmed: "#64748b",
    border: "rgba(255,255,255,0.08)",
    ok: "#3fb950",
    warn: "#d29922",
    error: "#f85149",
    info: "#58a6ff",
    cyan: "#39d2c0",
    purple: "#bc8cff",
    radius: 14,
    font: "'SF Mono', 'JetBrains Mono', 'Fira Code', monospace",
    fontSize: 11,
  };
  if (!spec) return base;
  const pick = (mode, slot, baseSlot) => {
    const block = (mode && typeof mode === "object") ? mode : {};
    const v = block[slot];
    // A var() reference cannot resolve outside the dashboard document, so
    // an unusable value falls back to the plain palette slot.
    if (typeof v === "string" && v && v.indexOf("var(") === -1) return v;
    return base[baseSlot || slot];
  };
  // The widget renders on the macOS desktop; follow the system appearance
  // the same way the dashboard follows its light/dark mode.
  let dark = true;
  try { dark = !window.matchMedia || !window.matchMedia("(prefers-color-scheme: light)").matches; } catch (e) { dark = true; }
  const mode = dark ? spec.dark : spec.light;
  return {
    background: pick(mode, "background"),
    surface: pick(mode, "surface"),
    text: pick(mode, "text"),
    muted: pick(mode, "muted"),
    dimmed: pick(mode, "muted"),
    border: pick(mode, "border"),
    ok: pick(mode, "ok"),
    warn: pick(mode, "warn"),
    error: pick(mode, "error"),
    info: pick(mode, "info"),
    cyan: pick(mode, "info"),
    purple: pick(mode, "accent", "purple"),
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

// --- Draggable position persistence ---
let isDragging = false;
let dragStart = { x: 0, y: 0 };
let posStart = { x: 0, y: 0 };
let dragElement = null;

const getStoredPosition = () => {
  try {
    const stored = localStorage.getItem(STORAGE_KEY);
    if (stored) return JSON.parse(stored);
  } catch (e) { /* ignore */ }
  return { top: 600, left: 20 };
};
const savePosition = (pos) => {
  try { localStorage.setItem(STORAGE_KEY, JSON.stringify(pos)); } catch (e) { }
};
let widgetPosition = getStoredPosition();

const handleDragStart = (e) => {
  isDragging = true;
  dragStart = { x: e.clientX, y: e.clientY };
  posStart = { ...widgetPosition };
  dragElement = e.target.closest('[data-hive-container]');
  document.addEventListener("mousemove", handleDragMove);
  document.addEventListener("mouseup", handleDragEnd);
  e.preventDefault();
};
const handleDragMove = (e) => {
  if (!isDragging || !dragElement) return;
  widgetPosition = {
    top: Math.max(0, posStart.top + (e.clientY - dragStart.y)),
    left: Math.max(0, posStart.left + (e.clientX - dragStart.x)),
  };
  dragElement.style.top = widgetPosition.top + "px";
  dragElement.style.left = widgetPosition.left + "px";
};
const handleDragEnd = () => {
  isDragging = false;
  dragElement = null;
  savePosition(widgetPosition);
  document.removeEventListener("mousemove", handleDragMove);
  document.removeEventListener("mouseup", handleDragEnd);
};

// --- Resize persistence ---
let isResizing = false;
let resizeDir = null;
let resizeStart = { x: 0, y: 0 };
let sizeStart = { w: 0, h: 0 };
let resizeElement = null;

const getStoredSize = () => {
  try {
    const stored = localStorage.getItem(SIZE_STORAGE_KEY);
    if (stored) return JSON.parse(stored);
  } catch (e) { /* ignore */ }
  return { w: DEFAULT_WIDTH, h: DEFAULT_HEIGHT };
};
const saveSize = (size) => {
  try { localStorage.setItem(SIZE_STORAGE_KEY, JSON.stringify(size)); } catch (e) { }
};
let widgetSize = getStoredSize();

const handleResizeStart = (dir) => (e) => {
  isResizing = true;
  resizeDir = dir;
  resizeStart = { x: e.clientX, y: e.clientY };
  sizeStart = { ...widgetSize };
  posStart = { ...widgetPosition };
  resizeElement = e.target.closest('[data-hive-container]');
  document.addEventListener("mousemove", handleResizeMove);
  document.addEventListener("mouseup", handleResizeEnd);
  e.preventDefault();
  e.stopPropagation();
};
const handleResizeMove = (e) => {
  if (!isResizing || !resizeElement) return;
  const dx = e.clientX - resizeStart.x;
  const dy = e.clientY - resizeStart.y;
  if (resizeDir.includes("e")) widgetSize.w = Math.max(MIN_WIDTH, sizeStart.w + dx);
  if (resizeDir.includes("s")) widgetSize.h = Math.max(MIN_HEIGHT, sizeStart.h + dy);
  if (resizeDir.includes("w")) {
    const newW = Math.max(MIN_WIDTH, sizeStart.w - dx);
    widgetPosition.left = posStart.left + (sizeStart.w - newW);
    widgetSize.w = newW;
    resizeElement.style.left = widgetPosition.left + "px";
  }
  if (resizeDir.includes("n")) {
    const newH = Math.max(MIN_HEIGHT, sizeStart.h - dy);
    widgetPosition.top = posStart.top + (sizeStart.h - newH);
    widgetSize.h = newH;
    resizeElement.style.top = widgetPosition.top + "px";
  }
  const newScale = widgetSize.w / DEFAULT_WIDTH;
  resizeElement.style.transform = `scale(${newScale})`;
  resizeElement.style.height = (widgetSize.h / newScale) + "px";
};
const handleResizeEnd = () => {
  isResizing = false;
  resizeDir = null;
  resizeElement = null;
  saveSize(widgetSize);
  savePosition(widgetPosition);
  document.removeEventListener("mousemove", handleResizeMove);
  document.removeEventListener("mouseup", handleResizeEnd);
};

const stateColor = (C, s) => s === "running" ? C.ok : s === "idle" || s === "stopped" ? C.dimmed : C.warn;
const busyIcon = (b) => b === "working" ? "🔄" : b === "idle" ? "💤" : "⏸";
const modeColor = (C, m) => ({ idle: C.ok, quiet: C.info, busy: C.warn, surge: C.error }[m] || C.muted);

const cliColor = (C, cli) => ({ copilot: C.cyan, claude: C.purple, gemini: C.warn, goose: C.ok }[cli] || C.muted);

const modelTier = (C, model) => {
  if (!model || model === "?") return { color: C.muted, short: "?" };
  const n = model.toLowerCase();
  const short = n.replace(/^claude-/, "").replace(/-(\d[\d-]*\d)$/, (_, v) => "-" + v.replace(/-/g, "."));
  if (n.includes("haiku")) return { color: C.info, short };
  if (n.includes("opus")) return { color: C.error, short };
  return { color: C.warn, short };
};

const fmtTime = (min) => {
  if (!min || min <= 0) return "—";
  if (min < 60) return `${Math.round(min)}m`;
  if (min < 1440) return `${(min / 60).toFixed(1)}h`;
  return `${(min / 1440).toFixed(1)}d`;
};

const mttrColor = (C, min) => {
  if (!min || min <= 0) return C.muted;
  if (min <= MTTR_GOOD_MIN) return C.ok;
  if (min <= MTTR_WARN_MIN) return C.warn;
  return C.error;
};

const fmtTokens = (n) => {
  if (n >= 1e9) return (n / 1e9).toFixed(1) + "B";
  if (n >= 1e6) return (n / 1e6).toFixed(1) + "M";
  if (n >= 1e3) return (n / 1e3).toFixed(1) + "K";
  return String(n);
};

const showPanel = (name) => PANELS.length === 0 || PANELS.includes(name);

// The last skin digest the styles were built for: a digest change (the
// owner swapped skins) rebuilds S; an unchanged digest reuses it.
let _lastSkinDigest = null;
let _styles = null;

export const render = ({ output }) => {
  let data;
  try { data = JSON.parse(output); } catch {
    data = null;
  }

  const C = hiveWidgetPalette(data && data.skin, null);
  if (!_styles || _lastSkinDigest !== ((data && data.skin && data.skin.digest) || null)) {
    _lastSkinDigest = (data && data.skin && data.skin.digest) || null;
    _styles = {
      container: {
        position: "fixed", top: widgetPosition.top, left: widgetPosition.left,
        width: DEFAULT_WIDTH,
        boxSizing: "border-box", overflowY: "auto", overflowX: "hidden",
        background: C.background, backdropFilter: "blur(14px)", WebkitBackdropFilter: "blur(14px)",
        borderRadius: C.radius, border: `1px solid ${C.border}`,
        padding: 14, fontFamily: C.font,
        fontSize: C.fontSize, color: C.text, lineHeight: 1.4, zIndex: 9999,
        pointerEvents: "auto",
      },
      header: {
        display: "flex", alignItems: "center", gap: 6,
        fontSize: 13, fontWeight: 700, marginBottom: 8, letterSpacing: 1,
      },
      dragHandle: {
        cursor: "grab", fontSize: 12, color: C.muted,
        padding: "0 2px", userSelect: "none", lineHeight: 1,
      },
      badge: {
        fontSize: 8, padding: "1px 5px", borderRadius: 3,
        color: "#fff", fontWeight: 600, textTransform: "uppercase",
      },
      ts: { fontSize: 9, color: C.muted, marginLeft: "auto" },

      gaugeWrap: { marginBottom: 6 },
      gaugeTrack: {
        height: 4, borderRadius: 2, background: "rgba(255,255,255,0.06)", overflow: "hidden",
      },
      gaugeFill: { height: "100%", borderRadius: 2, transition: "width 0.4s ease" },
      gaugeLabels: {
        display: "flex", justifyContent: "space-between",
        fontSize: 8, color: C.muted, marginTop: 2,
      },

      mttrRow: {
        display: "flex", alignItems: "center", gap: 4,
        fontSize: 9, marginBottom: 6,
      },

      budgetWrap: { marginBottom: 8 },
      budgetTrack: {
        height: 3, borderRadius: 2, background: "rgba(255,255,255,0.06)", overflow: "hidden",
      },
      budgetFill: { height: "100%", borderRadius: 2, transition: "width 0.4s ease" },
      budgetLabels: {
        display: "flex", justifyContent: "space-between",
        fontSize: 8, color: C.muted, marginTop: 1,
      },

      grid: { display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(130px, 1fr))", gap: 5 },
      card: {
        background: C.surface, borderRadius: Math.max(3, Math.round(C.radius / 2)),
        padding: "6px 7px", border: "1px solid", borderColor: C.border,
        transition: "border-color 0.3s", overflow: "hidden", minWidth: 0,
      },
      cardHeader: { display: "flex", alignItems: "center", gap: 3 },
      dot: {
        width: 6, height: 6, borderRadius: "50%",
        display: "inline-block", flexShrink: 0,
      },
      agentName: { fontWeight: 700, fontSize: 10, textTransform: "capitalize" },
      busyIcon: { marginLeft: "auto", fontSize: 10 },

      row: { display: "flex", gap: 3, marginTop: 3, flexWrap: "wrap" },
      chip: {
        fontSize: 8, padding: "1px 4px", borderRadius: 3,
        border: "1px solid", fontWeight: 600,
      },

      meta: {
        fontSize: 8, color: C.dimmed, marginTop: 2,
        overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap",
      },

      doing: {
        fontSize: 8, color: C.cyan, marginTop: 3,
        whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis",
      },

      indicators: {
        marginTop: 4, paddingTop: 3,
        borderTop: `1px solid ${C.border}`, fontSize: 9,
      },
      pairRow: { display: "flex", alignItems: "center", gap: 3, marginTop: 1 },

      coverageRow: { display: "flex", alignItems: "center", gap: 4 },
      coverageTrack: {
        flex: 1, height: 4, borderRadius: 2,
        background: "rgba(255,255,255,0.08)", overflow: "hidden",
      },
      coverageFill: { height: "100%", borderRadius: 2 },

      repoRow: {
        display: "flex", gap: 4, flexWrap: "wrap", marginTop: 8,
        fontSize: 8, color: C.muted,
      },
      repoChip: {
        background: "rgba(88,166,255,0.08)", padding: "1px 5px",
        borderRadius: 3, border: "1px solid rgba(88,166,255,0.15)",
      },

      err: { color: C.error, fontSize: 11 },

      resizeE: {
        position: "absolute", top: RESIZE_HANDLE_SIZE, right: 0,
        width: RESIZE_HANDLE_SIZE, bottom: RESIZE_HANDLE_SIZE,
        cursor: "ew-resize",
      },
      resizeW: {
        position: "absolute", top: RESIZE_HANDLE_SIZE, left: 0,
        width: RESIZE_HANDLE_SIZE, bottom: RESIZE_HANDLE_SIZE,
        cursor: "ew-resize",
      },
      resizeS: {
        position: "absolute", left: RESIZE_HANDLE_SIZE, right: RESIZE_HANDLE_SIZE,
        bottom: 0, height: RESIZE_HANDLE_SIZE,
        cursor: "ns-resize",
      },
      resizeN: {
        position: "absolute", left: RESIZE_HANDLE_SIZE, right: RESIZE_HANDLE_SIZE,
        top: 0, height: RESIZE_HANDLE_SIZE,
        cursor: "ns-resize",
      },
      resizeSE: {
        position: "absolute", right: 0, bottom: 0,
        width: RESIZE_HANDLE_SIZE * 2, height: RESIZE_HANDLE_SIZE * 2,
        cursor: "nwse-resize",
      },
      resizeSW: {
        position: "absolute", left: 0, bottom: 0,
        width: RESIZE_HANDLE_SIZE * 2, height: RESIZE_HANDLE_SIZE * 2,
        cursor: "nesw-resize",
      },
      resizeNE: {
        position: "absolute", right: 0, top: 0,
        width: RESIZE_HANDLE_SIZE * 2, height: RESIZE_HANDLE_SIZE * 2,
        cursor: "nesw-resize",
      },
      resizeNW: {
        position: "absolute", left: 0, top: 0,
        width: RESIZE_HANDLE_SIZE * 2, height: RESIZE_HANDLE_SIZE * 2,
        cursor: "nwse-resize",
      },
    };
  }
  const S = _styles;

  const configured = widgetConfigured();
  const code = data && data.code;
  if (!configured || !data || data.status === null || data.status === undefined || (data.status && data.status.error)) {
    return (
      <div style={S.container} data-hive-container>
        <div style={S.header}>
          <span onMouseDown={handleDragStart} style={S.dragHandle}>⋮⋮</span>
          🐝 HIVE
        </div>
        {!configured ? widgetSetupCard(C) : widgetErrorCard(C, code)}
      </div>
    );
  }
  const d = data.status;

  const agents = d.agents || [];
  const gov = d.governor || {};
  const repos = d.repos || [];
  const budget = d.budget || {};
  const metrics = d.agentMetrics || {};
  const health = d.health || {};
  const itm = d.issueToMerge || {};
  const total = (gov.issues || 0) + (gov.prs || 0);
  const gaugePct = Math.min((total / GAUGE_MAX_QUEUE) * 100, 100);

  const scale = widgetSize.w / DEFAULT_WIDTH;

  return (
    <div style={{
      ...S.container,
      width: DEFAULT_WIDTH,
      height: widgetSize.h / scale,
      transform: `scale(${scale})`,
      transformOrigin: "top left",
    }} data-hive-container>
      {/* Header */}
      <div style={S.header}>
        <span onMouseDown={handleDragStart} style={S.dragHandle}>⋮⋮</span>
        🐝 HIVE
        <span style={{ ...S.badge, background: gov.active ? C.ok : C.error }}>
          GOV {gov.active ? "●" : "⚠"}
        </span>
        <span style={{ ...S.badge, background: modeColor(C, gov.mode), marginLeft: 4 }}>
          {gov.mode || "?"}
        </span>
        <span style={S.ts}>
          {d.timestamp ? new Date(d.timestamp).toLocaleTimeString([], { hour: "numeric", minute: "2-digit", hour12: true }) : ""}
        </span>
      </div>

      {/* Governor gauge */}
      {showPanel("governor") && (
        <div style={S.gaugeWrap}>
          <div style={S.gaugeTrack}>
            <div style={{ ...S.gaugeFill, width: `${gaugePct}%`, background: modeColor(C, gov.mode) }} />
          </div>
          <div style={S.gaugeLabels}>
            <span>📋 {gov.issues} issues · 🔀 {gov.prs} PRs</span>
            <span>next: {gov.nextKick || "—"}</span>
          </div>
        </div>
      )}

      {/* MTTR */}
      {showPanel("governor") && itm.median_minutes > 0 && (
        <div style={S.mttrRow}>
          <span style={{ color: C.muted }}>⏱ MTTR</span>
          <span style={{ color: mttrColor(C, itm.median_minutes), fontWeight: 700 }}>
            {fmtTime(itm.median_minutes)}
          </span>
          <span style={{ color: C.dimmed }}>·</span>
          <span style={{ color: C.muted }}>{itm.count || 0} fixes</span>
        </div>
      )}

      {/* Budget bar */}
      {showPanel("governor") && budget.BUDGET_WEEKLY > 0 && (
        <div style={S.budgetWrap}>
          <div style={S.budgetTrack}>
            <div style={{
              ...S.budgetFill,
              width: `${Math.min(budget.BUDGET_PCT_USED || 0, 100)}%`,
              background: (budget.BUDGET_PCT_USED || 0) < BUDGET_SAFE_PCT ? C.ok : (budget.BUDGET_PCT_USED || 0) < BUDGET_WARN_PCT ? C.warn : C.error,
            }} />
          </div>
          <div style={S.budgetLabels}>
            <span>💰 {budget.BUDGET_PCT_USED || 0}% used</span>
            <span>proj: {budget.PROJECTED_PCT || 0}%</span>
            <span>{budget.HOURS_REMAINING || 0}h left</span>
          </div>
        </div>
      )}

      {/* Agent cards */}
      {showPanel("agents") && (
        <div style={S.grid}>
          {agents.map((a) => {
            const isPaused = a.paused === true;
            const mt = modelTier(C, a.model);
            const restarts = a.restarts || 0;
            const restartColor = restarts >= RESTART_HIGH_THRESHOLD ? C.error : restarts > RESTART_WARN_THRESHOLD ? C.warn : C.muted;
            const am = metrics[a.name] || {};

            return (
              <div key={a.name} style={{
                ...S.card,
                borderColor: isPaused ? C.error : a.state === "running" ? C.ok : C.border,
                opacity: isPaused ? 0.6 : 1,
              }}>
                {/* Agent name + state */}
                <div style={S.cardHeader}>
                  <span style={{ ...S.dot, background: stateColor(C, a.state) }} />
                  <span style={S.agentName}>{a.name}</span>
                  <span style={S.busyIcon}>{busyIcon(a.busy)}</span>
                </div>

                {/* CLI + pin + model */}
                <div style={S.row}>
                  <span style={{ ...S.chip, color: cliColor(C, a.cli), borderColor: cliColor(C, a.cli) }}>
                    {a.cli || "?"}{a.pinned ? " 📌" : ""}
                  </span>
                  <span style={{ ...S.chip, color: mt.color, borderColor: mt.color }}>
                    {mt.short}
                  </span>
                </div>

                {/* Cadence + timing */}
                <div style={S.meta}>
                  {isPaused ? "paused" : a.cadence} · last {a.lastKick || "—"} · next {isPaused ? "paused" : (a.nextKick || "—")}
                </div>

                {/* Restarts */}
                {restarts > 0 && (
                  <div style={{ ...S.meta, color: restartColor }}>
                    ↻ {restarts} restarts
                  </div>
                )}

                {/* Doing text */}
                {a.doing && <div style={S.doing}>{a.doing}</div>}
                {!a.doing && a.liveSummary && <div style={S.doing}>{a.liveSummary}</div>}

                {/* Agent-specific metrics */}
                {a.name === "scanner" && am.pairs && am.pairs.length > 0 && (
                  <div style={S.indicators}>
                    {am.pairs.slice(0, 4).map((p, i) => (
                      <div key={i} style={S.pairRow}>
                        <span style={{ color: C.ok, fontSize: 9 }}>⊙#{p.issue}</span>
                        <span style={{ color: C.muted, fontSize: 8 }}>→</span>
                        <span style={{ color: p.state === "merged" ? C.ok : C.purple, fontSize: 9 }}>
                          {p.state === "merged" ? "✓" : "⎇"}#{p.pr}
                        </span>
                      </div>
                    ))}
                    {am.pairs.length > 4 && <div style={{ fontSize: 8, color: C.muted }}>+{am.pairs.length - 4} more</div>}
                  </div>
                )}

                {a.name === "reviewer" && (
                  <div style={S.indicators}>
                    <div style={S.coverageRow}>
                      <span style={{ fontSize: 9, color: C.muted }}>coverage</span>
                      <div style={S.coverageTrack}>
                        <div style={{
                          ...S.coverageFill,
                          width: `${Math.min(((am.coverage || 0) / COVERAGE_TARGET) * 100, 100)}%`,
                          background: (am.coverage || 0) >= COVERAGE_TARGET ? C.ok : (am.coverage || 0) >= COVERAGE_TARGET - COVERAGE_WARN_OFFSET ? C.warn : C.error,
                        }} />
                      </div>
                      <span style={{
                        fontSize: 10, fontWeight: 700,
                        color: (am.coverage || 0) >= COVERAGE_TARGET ? C.ok : (am.coverage || 0) >= COVERAGE_TARGET - COVERAGE_WARN_OFFSET ? C.warn : C.error,
                      }}>{am.coverage || 0}%</span>
                    </div>
                    {/* Health dots */}
                    <div style={{ display: "flex", gap: 4, flexWrap: "wrap", marginTop: 2 }}>
                      {[
                        { k: "ci", l: "CI", pct: true },
                        { k: "nightly", l: "Night" },
                        { k: "brew", l: "Brew" },
                        { k: "helm", l: "Helm" },
                      ].map((h) => (
                        <span key={h.k} style={{ fontSize: 8, color: C.muted }}>
                          <span style={{
                            display: "inline-block", width: 5, height: 5, borderRadius: "50%",
                            background: h.pct ? ((health[h.k] || 0) >= 90 ? C.ok : C.warn) : (health[h.k] === 1 ? C.ok : health[h.k] === 0 ? C.error : C.muted),
                            marginRight: 2, verticalAlign: "middle",
                          }} />
                          {h.l}
                        </span>
                      ))}
                    </div>
                  </div>
                )}

                {a.name === "outreach" && (
                  <div style={S.indicators}>
                    <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                      <span style={{ fontSize: 9 }}>⭐{am.stars || 0}</span>
                      <span style={{ fontSize: 9 }}>🍴{am.forks || 0}</span>
                      <span style={{ fontSize: 9 }}>👥{am.contributors || 0}</span>
                      <span style={{ fontSize: 9, color: C.cyan }}>{am.adopters || 0} adopters</span>
                      <span style={{ fontSize: 9, color: C.purple }}>{am.acmm || 0} ACMM</span>
                    </div>
                    <div style={{ fontSize: 8, color: C.muted, marginTop: 2 }}>
                      PRs: {am.outreachOpen || 0} open · {am.outreachMerged || 0} merged
                    </div>
                  </div>
                )}

                {a.name === "architect" && (am.prs > 0 || am.closed > 0) && (
                  <div style={S.indicators}>
                    <span style={{ fontSize: 9 }}>{am.prs || 0} PRs · {am.closed || 0} closed</span>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {/* Repos */}
      {showPanel("repos") && (
        <div style={S.repoRow}>
          {repos.filter(r => (r.issues || 0) + (r.prs || 0) > 0).map((r) => (
            <span key={r.name} style={S.repoChip}>
              {r.name}: {r.issues}i/{r.prs}p
            </span>
          ))}
        </div>
      )}

      {/* Resize handles */}
      <div onMouseDown={handleResizeStart("e")} style={S.resizeE} />
      <div onMouseDown={handleResizeStart("s")} style={S.resizeS} />
      <div onMouseDown={handleResizeStart("w")} style={S.resizeW} />
      <div onMouseDown={handleResizeStart("n")} style={S.resizeN} />
      <div onMouseDown={handleResizeStart("se")} style={S.resizeSE} />
      <div onMouseDown={handleResizeStart("sw")} style={S.resizeSW} />
      <div onMouseDown={handleResizeStart("ne")} style={S.resizeNE} />
      <div onMouseDown={handleResizeStart("nw")} style={S.resizeNW} />
    </div>
  );
};
