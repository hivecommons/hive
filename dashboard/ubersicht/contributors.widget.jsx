// Hive Contributors — Übersicht widget (focused panel)
// Install: copy this file into ~/Library/Application Support/Übersicht/widgets/
// Requires: a Hive dashboard and a read-only widget token (Export → ⬇ Widget).
//
// One focused panel: contributor activity — the pool counters and the top
// contributors by reported PRs. Skin-aware (RFC #22969 S-51); offline, it keeps
// the plain palette and shows "no data".

// ── Configuration — the dashboard's Export fills these in ──
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 360, left: 20 };
const STORAGE_KEY = "hive-contributors-widget-pos";

const REFRESH_MS = 30000; // bounded poll; contributor totals change slowly
const SKIN_REFRESH_S = 600;
const SKIN_CACHE = "/tmp/hive-widget-skin-contributors.json";
const MAX_BAR_PRS = 1; // floor so a contributor with 0 PRs still gets a visible row

export const refreshFrequency = REFRESH_MS;

const skinFetch = WIDGET_TOKEN
  ? `if [ ! -f "${SKIN_CACHE}" ] || [ $(( $(date +%s) - $(stat -f %m "${SKIN_CACHE}" 2>/dev/null || echo 0) )) -gt ${SKIN_REFRESH_S} ]; then curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/skin${SKIN_MODE !== "follow" ? "?skin=" + encodeURIComponent(SKIN_MODE) : ""}" > "${SKIN_CACHE}" 2>/dev/null || true; fi; `
  : "";

export const command = `${skinFetch}echo '{"data":'$(curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/contributors" 2>/dev/null || echo 'null')',"skin":'$(cat "${SKIN_CACHE}" 2>/dev/null || echo '{}')'}'`;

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

const tierColor = (C, t) => ({ trusted: C.ok, advisor: C.info, newcomer: C.muted, revoked: C.error }[t] || C.muted);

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
  const counters = { display: "grid", gridTemplateColumns: "repeat(4, 1fr)", gap: 6, marginBottom: 10 };
  const top = d ? (d.top || []) : [];
  const maxPrs = Math.max(MAX_BAR_PRS, ...top.map((c) => c.prs || 0));
  const cell = (label, value, color) => (
    <div style={{ textAlign: "center" }}>
      <div style={{ fontSize: 16, fontWeight: 700, color: color || C.text }}>{value}</div>
      <div style={{ fontSize: 7, color: C.muted, textTransform: "uppercase", letterSpacing: 0.4 }}>{label}</div>
    </div>
  );

  return (
    <div style={container} data-hive-widget>
      <div style={header}>
        <span onMouseDown={onDragStart} style={{ cursor: "grab", color: C.muted, userSelect: "none" }}>⋮⋮</span>
        <span>CONTRIBUTORS</span>
        <span style={{ marginLeft: "auto", fontSize: 8, color: online ? C.ok : C.error }}>{online ? "● live" : "○ offline"}</span>
      </div>

      {!online ? (
        <div style={{ color: C.muted, fontSize: 11 }}>no data</div>
      ) : (
        <div>
          <div style={counters}>
            {cell("reg", d.registered || 0)}
            {cell("online", d.online || 0, C.ok)}
            {cell("active", d.active || 0, C.info)}
            {cell("PRs", d.totalPrs || 0, C.accent)}
          </div>
          <div style={{ borderTop: `1px solid ${C.border}`, paddingTop: 6 }}>
            {top.map((c, i) => (
              <div key={i} style={{ marginTop: 4 }}>
                <div style={{ display: "flex", justifyContent: "space-between", fontSize: 10 }}>
                  <span style={{ color: tierColor(C, c.trustTier) }}>{c.login}</span>
                  <span style={{ color: C.muted }}>{c.prs} PRs</span>
                </div>
                <div style={{ height: 3, borderRadius: 2, background: "rgba(255,255,255,0.06)", marginTop: 2, overflow: "hidden" }}>
                  <div style={{ height: "100%", width: `${Math.round(((c.prs || 0) / maxPrs) * 100)}%`, background: tierColor(C, c.trustTier) }} />
                </div>
              </div>
            ))}
            {top.length === 0 && <div style={{ fontSize: 9, color: C.muted }}>no contributor activity yet</div>}
          </div>
        </div>
      )}
    </div>
  );
};
