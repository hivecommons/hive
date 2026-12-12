// Hive Cost — Übersicht widget (focused panel)
// Install: copy this file into ~/Library/Application Support/Übersicht/widgets/
// Requires: a Hive dashboard and a read-only widget token (Export → ⬇ Widget).
//
// One focused panel: token and cost burn — current spend, the day/week windows,
// the projection against the budget, and a sparkline of the last N hours.
// Skin-aware (RFC #22969 S-51); offline, it keeps the plain palette and shows
// "no data".

// ── Configuration — the dashboard's Export fills these in ──
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 600, left: 340 };
const STORAGE_KEY = "hive-cost-widget-pos";

const REFRESH_MS = 30000; // bounded poll; spend accrues on the minute
const SKIN_REFRESH_S = 600;
const SKIN_CACHE = "/tmp/hive-widget-skin-cost.json";
const SPARK_W = 100;
const SPARK_H = 30;
const BUDGET_WARN_PCT = 85;
const BUDGET_SAFE_PCT = 50;

export const refreshFrequency = REFRESH_MS;

const skinFetch = WIDGET_TOKEN
  ? `if [ ! -f "${SKIN_CACHE}" ] || [ $(( $(date +%s) - $(stat -f %m "${SKIN_CACHE}" 2>/dev/null || echo 0) )) -gt ${SKIN_REFRESH_S} ]; then curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/skin${SKIN_MODE !== "follow" ? "?skin=" + encodeURIComponent(SKIN_MODE) : ""}" > "${SKIN_CACHE}" 2>/dev/null || true; fi; `
  : "";

export const command = `${skinFetch}echo '{"data":'$(curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/cost" 2>/dev/null || echo 'null')',"skin":'$(cat "${SKIN_CACHE}" 2>/dev/null || echo '{}')'}'`;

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

const sparkPoints = (values, w, h) => {
  if (!values || values.length === 0) return "";
  const min = Math.min(...values);
  const max = Math.max(...values);
  const span = max - min || 1;
  const n = values.length;
  return values.map((v, i) => {
    const x = n <= 1 ? 0 : (i / (n - 1)) * w;
    const y = h - ((v - min) / span) * h;
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  }).join(" ");
};

const usd = (n) => {
  const v = Number(n) || 0;
  if (v >= 1000) return "$" + (v / 1000).toFixed(1) + "k";
  if (v >= 10) return "$" + v.toFixed(0);
  return "$" + v.toFixed(2);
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

export const render = ({ output }) => {
  let parsed;
  try { parsed = JSON.parse(output); } catch { parsed = null; }
  const C = hiveWidgetPalette(parsed && parsed.skin, null);
  const d = parsed && parsed.data;
  const online = d && d.available !== false;

  const container = {
    position: "fixed", top: pos.top, left: pos.left, width: 260, boxSizing: "border-box",
    background: C.background, backdropFilter: "blur(14px)", WebkitBackdropFilter: "blur(14px)",
    borderRadius: C.radius, border: `1px solid ${C.border}`, padding: 14,
    fontFamily: C.font, fontSize: C.fontSize, color: C.text, lineHeight: 1.4, zIndex: 9999,
  };
  const header = { display: "flex", alignItems: "center", gap: 6, fontSize: 13, fontWeight: 700, letterSpacing: 1, marginBottom: 8 };
  const row = { display: "flex", justifyContent: "space-between", fontSize: 10, marginTop: 2 };
  const pct = d ? (d.budgetPctUsed || 0) : 0;
  const barColor = pct >= BUDGET_WARN_PCT ? C.error : pct >= BUDGET_SAFE_PCT ? C.warn : C.ok;
  const points = (d && d.sparkline ? d.sparkline.map((p) => p.usd) : []);

  return (
    <div style={container} data-hive-widget>
      <div style={header}>
        <span onMouseDown={onDragStart} style={{ cursor: "grab", color: C.muted, userSelect: "none" }}>⋮⋮</span>
        <span>COST</span>
        <span style={{ marginLeft: "auto", fontSize: 8, color: online ? C.ok : C.error }}>{online ? "● live" : "○ offline"}</span>
      </div>

      {!online ? (
        <div style={{ color: C.muted, fontSize: 11 }}>no data</div>
      ) : (
        <div>
          <div style={{ fontSize: 26, fontWeight: 700 }}>{usd(d.totalUsd)}</div>
          <div style={{ fontSize: 9, color: C.muted, marginBottom: 6 }}>estimated total</div>
          <svg width="100%" height={SPARK_H} viewBox={`0 0 ${SPARK_W} ${SPARK_H}`} preserveAspectRatio="none" style={{ display: "block", marginBottom: 8 }}>
            <polyline fill="none" stroke={C.info} strokeWidth="1.5" points={sparkPoints(points, SPARK_W, SPARK_H)} />
          </svg>
          <div style={row}><span style={{ color: C.muted }}>this hour</span><span>{usd(d.hourUsd)}</span></div>
          <div style={row}><span style={{ color: C.muted }}>today</span><span>{usd(d.dayUsd)}</span></div>
          <div style={row}><span style={{ color: C.muted }}>this week</span><span>{usd(d.weekUsd)}</span></div>
          <div style={{ marginTop: 8 }}>
            <div style={{ height: 4, borderRadius: 2, background: "rgba(255,255,255,0.08)", overflow: "hidden" }}>
              <div style={{ height: "100%", width: `${Math.min(pct, 100)}%`, background: barColor }} />
            </div>
            <div style={{ display: "flex", justifyContent: "space-between", fontSize: 8, color: C.muted, marginTop: 2 }}>
              <span>{Math.round(pct)}% budget</span>
              <span>proj {Math.round(d.projectedPct || 0)}%</span>
              <span>{Math.round(d.hoursRemaining || 0)}h left</span>
            </div>
          </div>
        </div>
      )}
    </div>
  );
};
