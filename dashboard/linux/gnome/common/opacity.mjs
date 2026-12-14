// Card opacity for the GNOME Shell widgets (#23885). Pure functions with no
// gi:// imports, so the node suite can load this file. The steps and floor
// match the KDE Plasma widget (#23879); the Go test
// TestGNOMEOpacityStepsMatchTheSchema pins them to the settings schema.
export const OPACITY_STEPS = [100, 90, 80, 70, 60, 50, 40];
export const OPACITY_MIN = 40;
// Below this the card text gets a shadow so it stays legible on a busy wallpaper.
export const SHADOW_BELOW = 80;

// normalizeOpacity snaps a configured percent to the nearest offered step,
// never below the floor. Anything unusable is fully opaque (100).
export function normalizeOpacity(pct) {
    if (pct === null || pct === undefined || pct === '')
        return 100;
    let n = Number(pct);
    if (!Number.isFinite(n))
        return 100;
    n = Math.min(100, Math.max(OPACITY_MIN, n));
    let best = OPACITY_STEPS[0];
    for (const step of OPACITY_STEPS) {
        if (Math.abs(step - n) < Math.abs(best - n))
            best = step;
    }
    return best;
}

// scaleBackground multiplies the alpha of a CSS colour (#rrggbb or
// rgba(r, g, b, a), the forms the core writes) by pct. A colour it cannot read
// is returned unchanged.
export function scaleBackground(css, pct) {
    const opacity = normalizeOpacity(pct);
    const text = String(css ?? '').trim();
    let rgb = null;
    let alpha = 1;
    let m = /^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(text);
    if (m) {
        rgb = [parseInt(m[1], 16), parseInt(m[2], 16), parseInt(m[3], 16)];
    } else {
        m = /^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*(?:,\s*([0-9.]+)\s*)?\)$/i.exec(text);
        if (!m)
            return css;
        rgb = [Number(m[1]), Number(m[2]), Number(m[3])];
        if (m[4] !== undefined)
            alpha = Number(m[4]);
    }
    if (opacity >= 100 && m)
        return css;
    const a = Math.round(Math.min(1, Math.max(0, alpha * opacity / 100)) * 100) / 100;
    return `rgba(${rgb[0]}, ${rgb[1]}, ${rgb[2]}, ${a})`;
}

// textShadowStyle is the St style fragment for the card text, empty when the
// card is opaque enough to read without it.
export function textShadowStyle(pct) {
    return normalizeOpacity(pct) < SHADOW_BELOW ? ' text-shadow: 0 1px 2px rgba(0, 0, 0, 0.6);' : '';
}
