// Hive Customers — Übersicht widget (focused panel)
// Install: copy this file into ~/Library/Application Support/Übersicht/widgets/
// Requires: a Hive dashboard and a read-only widget token (Export → ⬇ Widget).
//
// DERIVED AGGREGATES ONLY. This panel shows counts, growth, activity levels and
// a satisfaction distribution — never a customer name, domain, repository or
// per-customer row. The visible DERIVED badge states this on the desktop, the
// same way the repo's data-sharing rule does (derived aggregates are fine and
// labelled; private domains never are). Skin-aware (RFC #22969 S-51); offline,
// it keeps the plain palette and shows "no data".

// ── Configuration — the dashboard's Export fills these in ──
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 360, left: 300 };
const STORAGE_KEY = "hive-customers-widget-pos";

const REFRESH_MS = 60000; // bounded poll; customer aggregates change slowly
const SKIN_REFRESH_S = 600;
const SKIN_CACHE = "/tmp/hive-widget-skin-customers.json";
const DATA_CACHE = "/tmp/hive-widget-data-customers.json";
const SPARK_W = 100;
const SPARK_H = 24;

export const refreshFrequency = REFRESH_MS;

const skinFetch = WIDGET_TOKEN
  ? `if [ ! -f "${SKIN_CACHE}" ] || [ $(( $(date +%s) - $(stat -f %m "${SKIN_CACHE}" 2>/dev/null || echo 0) )) -gt ${SKIN_REFRESH_S} ]; then curl -sf -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/skin${SKIN_MODE !== "follow" ? "?skin=" + encodeURIComponent(SKIN_MODE) : ""}" > "${SKIN_CACHE}" 2>/dev/null || true; fi; `
  : "";

// The poll captures the HTTP status alongside the body so an expired token or
// offline hive can be told apart from a healthy empty response.
export const command = `${skinFetch}CODE=$(curl -s -o "${DATA_CACHE}" -w '%{http_code}' -H "X-Hive-Widget-Token: ${WIDGET_TOKEN}" "${HIVE_URL}/api/widget/customers" 2>/dev/null); [ -n "$CODE" ] || CODE=000; echo '{"data":'$(if [ "$CODE" = 200 ] && [ -s "${DATA_CACHE}" ]; then cat "${DATA_CACHE}"; else echo 'null'; fi)',"code":"'$CODE'","skin":'$([ -s "${SKIN_CACHE}" ] && cat "${SKIN_CACHE}" || echo '{}')'}'`;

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

// Satisfaction is a fixed ordinal vocabulary; only these labels are rendered.
const LEVELS = [
  { key: "satisfied", label: "ok", color: "ok" },
  { key: "neutral", label: "neutral", color: "info" },
  { key: "at_risk", label: "at risk", color: "warn" },
  { key: "unknown", label: "unknown", color: "muted" },
];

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
  const code = parsed && parsed.code;
  const configured = widgetConfigured();
  const fetchOk = configured && code === "200" && !!d;
  const online = fetchOk && d.derived === true;

  const container = {
    position: "fixed", top: pos.top, left: pos.left, width: 260, boxSizing: "border-box",
    background: C.background, backdropFilter: "blur(14px)", WebkitBackdropFilter: "blur(14px)",
    borderRadius: C.radius, border: `1px solid ${C.border}`, padding: 14,
    fontFamily: C.font, fontSize: C.fontSize, color: C.text, lineHeight: 1.4, zIndex: 9999,
  };
  const header = { display: "flex", alignItems: "center", gap: 6, fontSize: 13, fontWeight: 700, letterSpacing: 1, marginBottom: 8 };
  const derivedBadge = {
    fontSize: 7, fontWeight: 700, letterSpacing: 0.6, textTransform: "uppercase",
    padding: "1px 5px", borderRadius: 3, color: "#fff", background: C.accent, opacity: 0.9,
  };
  const row = { display: "flex", justifyContent: "space-between", fontSize: 10, marginTop: 2 };
  const growth = d ? d.growthPct || 0 : 0;
  const growthColor = growth > 0 ? C.ok : growth < 0 ? C.error : C.muted;
  const sat = d ? (d.satisfaction || {}) : {};

  return (
    <div style={container} data-hive-widget>
      <div style={header}>
        <span onMouseDown={onDragStart} style={{ cursor: "grab", color: C.muted, userSelect: "none" }}>⋮⋮</span>
        <span>CUSTOMERS</span>
        <span style={derivedBadge}>derived</span>
        <span style={{ marginLeft: "auto", fontSize: 8, color: online ? C.ok : C.error }}>{online ? "● live" : "○ offline"}</span>
      </div>

      {!configured ? (
        widgetSetupCard(C)
      ) : !fetchOk ? (
        widgetErrorCard(C, code)
      ) : !online ? (
        <div style={{ color: C.muted, fontSize: 11 }}>no data</div>
      ) : (
        <div>
          <div style={{ display: "flex", alignItems: "baseline", gap: 8 }}>
            <span style={{ fontSize: 26, fontWeight: 700 }}>{d.total || 0}</span>
            <span style={{ fontSize: 10, color: growthColor }}>
              {growth > 0 ? "+" : ""}{Math.round(growth)}% <span style={{ color: C.muted }}>/ 30d</span>
            </span>
          </div>
          <div style={{ fontSize: 9, color: C.muted, marginBottom: 6 }}>people</div>
          <svg width="100%" height={SPARK_H} viewBox={`0 0 ${SPARK_W} ${SPARK_H}`} preserveAspectRatio="none" style={{ display: "block", marginBottom: 8 }}>
            <polyline fill="none" stroke={C.accent} strokeWidth="1.5" points={sparkPoints(d.sparkline, SPARK_W, SPARK_H)} />
          </svg>
          <div style={row}><span style={{ color: C.muted }}>new · 7d</span><span>{d.new7d || 0}</span></div>
          <div style={row}><span style={{ color: C.muted }}>new · 30d</span><span>{d.new30d || 0}</span></div>
          <div style={row}><span style={{ color: C.muted }}>active · 7d</span><span>{d.active7d || 0}</span></div>
          <div style={{ borderTop: `1px solid ${C.border}`, marginTop: 8, paddingTop: 6 }}>
            <div style={{ fontSize: 8, color: C.muted, textTransform: "uppercase", letterSpacing: 0.6, marginBottom: 3 }}>engagement</div>
            {LEVELS.map((l) => (
              <div key={l.key} style={{ display: "flex", alignItems: "center", gap: 6, fontSize: 9, marginTop: 2 }}>
                <span style={{ width: 6, height: 6, borderRadius: "50%", background: C[l.color] || C.muted, display: "inline-block" }} />
                <span style={{ color: C.muted }}>{l.label}</span>
                <span style={{ marginLeft: "auto" }}>{sat[l.key] || 0}</span>
              </div>
            ))}
          </div>
          <div style={{ fontSize: 7, color: C.muted, marginTop: 6, textAlign: "center", letterSpacing: 0.4 }}>
            aggregates only · no names or domains
          </div>
        </div>
      )}
    </div>
  );
};
