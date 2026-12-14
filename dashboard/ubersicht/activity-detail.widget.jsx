// Hive Activity Detail — Übersicht widget (focused detail panel)
// Install: copy this file into ~/Library/Application Support/Übersicht/widgets/
// Requires: a Hive dashboard and a read-only widget token (Export → ⬇ Widget).
//
// The taller companion to the activity panel: the hive's work lanes (the same
// chevron columns the Activity Monitor draws — Open → Actionable → Claimed →
// PR in progress → CI / Review → Merge queue → Merged), every Activity Monitor
// row as a compact chevron progression with its age in the lane, and the rows
// parked on a person flagged NH and counted in the header ("3 need you"). The
// queue count is the monitor's row count (a PR drawn on its issue's row is one
// row, not two), so it reads what the monitor's header pill reads. Skin-aware
// (RFC #22969 S-51): the palette, fonts and radius come from
// GET /api/widget/skin, re-read at most every SKIN_REFRESH_S seconds. Offline
// or unauthenticated, the widget keeps the plain palette below and shows
// "no data".

// ── Configuration — the dashboard's Export fills these in ──
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 600, left: 920 };
const STORAGE_KEY = "hive-activity-detail-widget-pos";

const REFRESH_MS = 30000; // bounded poll; the work queue moves on the minute
const SKIN_REFRESH_S = 600; // ≤ 10 minutes between palette re-reads (RFC)
const SKIN_CACHE = "/tmp/hive-widget-skin-activity-detail.json";
const DATA_CACHE = "/tmp/hive-widget-data-activity-detail.json";
// The card draws every item the payload carries (bounded server-side at 40)
// inside a scrollable body; the body height and the card width are
// drag-resizable and persisted.
const HEIGHT_KEY = "hive-activity-detail-widget-height";
const HEIGHT_MIN = 120;
const HEIGHT_MAX = 900;
const HEIGHT_DEFAULT = 260;
const WIDTH_KEY = "hive-activity-detail-widget-width";
const WIDTH_MIN = 280;
const WIDTH_MAX = 900;
const WIDTH_DEFAULT = 480; // wide enough for the kind column, chevrons and a readable title
const KIND_MIN_W = 54; // reserve a stable column for "issue #123" / "PR #456"
const CHEVRON_FILLED = "›";
const CHEVRON_EMPTY = "›";
const NH_CHIP = "NH";
const AGE_MIN_UNIT = 60;
const AGE_HOUR_UNIT = 3600;
const AGE_DAY_UNIT = 86400;

export const refreshFrequency = REFRESH_MS;

const skinFetch = WIDGET_TOKEN
  ? `if [ ! -f "${SKIN_CACHE}" ] || [ $(( $(date +%s) - $(stat -f %m "${SKIN_CACHE}" 2>/dev/null || echo 0) )) -gt ${SKIN_REFRESH_S} ]; then curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/skin${SKIN_MODE !== "follow" ? "?skin=" + encodeURIComponent(SKIN_MODE) : ""}" > "${SKIN_CACHE}" 2>/dev/null || true; fi; `
  : "";

// The poll captures the HTTP status alongside the body so an expired token or
// offline hive can be told apart from a healthy empty response.
export const command = `${skinFetch}CODE=$(curl -s -o "${DATA_CACHE}" -w '%{http_code}' -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/activity-detail" 2>/dev/null); [ -n "$CODE" ] || CODE=000; echo '{"data":'$(if [ "$CODE" = 200 ] && [ -s "${DATA_CACHE}" ]; then cat "${DATA_CACHE}"; else echo 'null'; fi)',"code":"'$CODE'","skin":'$([ -s "${SKIN_CACHE}" ] && cat "${SKIN_CACHE}" || echo '{}')'}'`;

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

  const container = {
    position: "fixed", top: pos.top, left: pos.left, width: widgetWidth,
    minWidth: WIDTH_MIN, maxWidth: WIDTH_MAX, boxSizing: "border-box",
    background: C.background, backdropFilter: "blur(14px)", WebkitBackdropFilter: "blur(14px)",
    borderRadius: C.radius, border: `1px solid ${C.border}`, padding: 14,
    fontFamily: C.font, fontSize: C.fontSize, color: C.text, lineHeight: 1.4, zIndex: 9999,
  };
  const header = { display: "flex", alignItems: "center", gap: 6, fontSize: 13, fontWeight: 700, letterSpacing: 1, marginBottom: 8 };
  const summary = { display: "flex", gap: 10, fontSize: 9, color: C.muted, marginBottom: 8 };
  const row = { display: "flex", alignItems: "baseline", gap: 6, fontSize: 9, marginTop: 3 };
  const linkRow = { ...row, textDecoration: "none", color: C.text };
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
  const chev = { letterSpacing: 0, fontSize: 11, whiteSpace: "nowrap" };

  return (
    <div style={container} data-hive-widget>
      <div style={header}>
        <span onMouseDown={onDragStart} style={{ cursor: "grab", color: C.muted, userSelect: "none" }}>⋮⋮</span>
        <span>ACTIVITY DETAIL</span>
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
            <span>moving <b style={{ color: C.ok }}>{(d && d.moving) || 0}</b></span>
          </div>

          <div
            data-hive-widget-body
            style={{ borderTop: `1px solid ${C.border}`, paddingTop: 6, maxHeight: widgetHeight, overflowY: "auto", overflowX: "auto", overscrollBehavior: "contain" }}
          >
            {items.map((it, i) => {
              const label = (it.title || `${it.kind || "item"} #${it.number}`);
              // Needs-human rows deep-link to the hive's activity monitor where
              // the real decisions (approve, adopt, let hive decide) live — the
              // widget token is read-only by design, so it never mutates.
              const href = it.needsHuman
                ? `${HIVE_URL}/#activity-monitor-section`
                : (it.repo && it.number ? `https://github.com/${it.repo}/issues/${it.number}` : null);
              return (
                <a
                  key={i}
                  href={href || undefined}
                  target="_blank"
                  rel="noopener noreferrer"
                  style={linkRow}
                  title={
                    (it.needsHuman ? "Needs you — click to decide in the hive dashboard. " : "") +
                    (it.needsHumanReason ? it.needsHumanReason + " — " : "") +
                    (href || label)
                  }
                >
                  <span style={chev}>{chevrons(C, lanes.length, it.lane)}</span>
                  <span style={{ flex: "0 0 auto", color: C.muted, fontSize: 8, whiteSpace: "nowrap", minWidth: KIND_MIN_W }}>
                    {(it.kind === "pr" ? "PR" : "issue") + (it.number ? ` #${it.number}` : "")}
                  </span>
                  <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", flex: "1 1 auto", minWidth: 0, color: C.text }}>
                    {label}
                  </span>
                  {it.needsHuman && (
                    <span style={{ fontSize: 8, fontWeight: 700, color: C.background, background: C.warn, borderRadius: 6, padding: "0 4px" }}>
                      {NH_CHIP}
                    </span>
                  )}
                  <span style={{ marginLeft: "auto", color: C.muted, fontSize: 8, whiteSpace: "nowrap" }}>
                    {it.laneName ? `${it.laneName} · ` : ""}{ageWord(it.ageSeconds)}
                  </span>
                </a>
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
