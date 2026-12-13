// Hive Activity — Übersicht widget (focused panel)
// Install: copy this file into ~/Library/Application Support/Übersicht/widgets/
// Requires: a Hive dashboard and a read-only widget token (Export → ⬇ Widget).
//
// One focused panel: recent runs, PRs and issues the hive opened, and the
// merges it landed, with a compact merge sparkline. Skin-aware (RFC #22969
// S-51): the palette, fonts and radius come from GET /api/widget/skin, re-read
// at most every SKIN_REFRESH_S seconds. Offline or unauthenticated, the widget
// keeps the plain palette below and shows "no data".

// ── Configuration — the dashboard's Export fills these in ──
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 600, left: 20 };
const STORAGE_KEY = "hive-activity-widget-pos";

const REFRESH_MS = 15000; // bounded poll; activity moves on the minute, not the second
const SKIN_REFRESH_S = 600; // ≤ 10 minutes between palette re-reads (RFC)
const SKIN_CACHE = "/tmp/hive-widget-skin-activity.json";
const DATA_CACHE = "/tmp/hive-widget-data-activity.json";
const SPARK_W = 100;
const SPARK_H = 26;
const RUN_TITLE_MAX = 34;
const DIM = 12;

export const refreshFrequency = REFRESH_MS;

const skinFetch = WIDGET_TOKEN
  ? `if [ ! -f "${SKIN_CACHE}" ] || [ $(( $(date +%s) - $(stat -f %m "${SKIN_CACHE}" 2>/dev/null || echo 0) )) -gt ${SKIN_REFRESH_S} ]; then curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/skin${SKIN_MODE !== "follow" ? "?skin=" + encodeURIComponent(SKIN_MODE) : ""}" > "${SKIN_CACHE}" 2>/dev/null || true; fi; `
  : "";

// The poll captures the HTTP status alongside the body so an expired token or
// offline hive can be told apart from a healthy empty response.
export const command = `${skinFetch}CODE=$(curl -s -o "${DATA_CACHE}" -w '%{http_code}' -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/activity" 2>/dev/null); [ -n "$CODE" ] || CODE=000; echo '{"data":'$(if [ "$CODE" = 200 ] && [ -s "${DATA_CACHE}" ]; then cat "${DATA_CACHE}"; else echo 'null'; fi)',"code":"'$CODE'","skin":'$([ -s "${SKIN_CACHE}" ] && cat "${SKIN_CACHE}" || echo '{}')'}'`;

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

const stat = (C, label, value, color) => (
  <div style={{ display: "flex", flexDirection: "column", gap: 1 }}>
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
          <div style={grid}>
            {stat(C, "merges", d.merged || 0, C.ok)}
            {stat(C, "PRs", d.prsOpened || 0, C.info)}
            {stat(C, "issues", d.issuesCreated || 0, C.accent)}
          </div>
          <svg width="100%" height={SPARK_H} viewBox={`0 0 ${SPARK_W} ${SPARK_H}`} preserveAspectRatio="none" style={{ display: "block", marginBottom: 8 }}>
            <polyline fill="none" stroke={C.ok} strokeWidth="1.5" points={sparkPoints(d.sparkline, SPARK_W, SPARK_H)} />
          </svg>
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
            {(d.recentRuns || []).length === 0 && <div style={{ fontSize: 9, color: C.muted }}>no recent runs</div>}
          </div>
        </div>
      )}
    </div>
  );
};
