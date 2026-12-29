// ── Fixed-size dashboard sections: boot ─────────────────────────────
// Every dashboard section is a box of a fixed height whose content scrolls
// inside it (hivecommons/hive#27640). Data arriving, growing, shrinking or
// failing therefore never changes the height of the page, so nothing the
// reader is looking at moves, and a reload can put the page back exactly
// where it was. This part runs before the sections are parsed, so the first
// paint already has every box at its final size:
//   - the recommended height of each section (SECTION_SIZE_DEFAULT_PX) and
//     the reader's own height where they dragged one (js/section-size.js);
//   - the boxes as they were when the page was last seen: which sections
//     were shown, and how tall a collapsed one was. A section that only
//     appears once its data has loaded is held open as an empty placeholder
//     until it does, instead of pushing everything below it down later.
// Kiosk, pop-out, display and reader views show one section full screen and
// keep their own layout.
var SECTION_SIZE_KEY = 'hive.dashboard.sectionSizes';
var SECTION_BOX_KEY = 'hive.dashboard.sectionBoxes';
var SECTION_SIZE_VERSION = 1;
var SECTION_SIZE_MIN_PX = 160;
var SECTION_SIZE_MAX_PX = 6000;
var SECTION_SIZE_FALLBACK_PX = 480;
// What stays visible of the page around a default-sized section: the navbar
// above it and a strip of its neighbours, so the page can always be scrolled
// from outside the section.
var SECTION_SIZE_VIEWPORT_MARGIN_PX = 128;
// The activity monitor is the main working surface: by default it takes the
// window, less the navbar and a strip of the page.
var SECTION_SIZE_FILL = 'fill';
var SECTION_SIZE_DEFAULT_PX = {
  'overview-section': 620,
  'governor': 640,
  'runs-section': 360,
  'pr-throughput-section': 640,
  'repos-section': 640,
  'activity-monitor-section': SECTION_SIZE_FILL,
  'knowledge-section': 520,
  'search-section': 420,
  'inbox-section': 560,
  'calendar-section': 520,
  'meetings-section': 520,
  'customers-section': 520,
  'review-queue-section': 520,
  'contributors-section': 480,
  'advisory-section': 560,
  'token-panel': 480,
  'cost-panel': 560,
  'sessions-section': 520,
  'acmm-eval-section': 520,
  'debug-section': 480,
  'audit-section': 480,
  'approvals-section': 420,
  'nous-section': 480,
  'logs-section': 520,
  'agents-section': 560,
  'agent-activity-section': 480,
  'faq-section': 520
};
var SECTION_SIZE_STYLE_ID = 'hive-sec-size-style';
var SECTION_BOX_STYLE_ID = 'hive-sec-box-style';
// The notices slot sits above every section, so its height is remembered too.
var SECTION_BOX_NOTICES_ID = 'dash-notices';
var SECTION_SIZED_CLASS = 'hive-sec-sized';
var SECTION_BOOTING_CLASS = 'hive-sec-booting';
// Set once the sections are in the reader's order and the stored scroll
// position is back; until then the sections are not drawn.
var SECTION_READY_CLASS = 'hive-sec-ready';

// Pure: a stored or dragged height as a whole number of pixels inside the
// allowed range, or 0 when it is not a usable number.
function sectionSizeClamp(px) {
  var n = Math.round(Number(px));
  if (!isFinite(n) || n <= 0) return 0;
  return Math.max(SECTION_SIZE_MIN_PX, Math.min(SECTION_SIZE_MAX_PX, n));
}
// Pure: the reader's own heights out of the stored text: { id: px } for the
// known sections only. Anything malformed is dropped.
function sectionSizeParse(text) {
  var out = {}, doc = null;
  try { doc = JSON.parse(text || 'null'); } catch (e) { return out; }
  var sizes = doc && typeof doc === 'object' && doc.sizes && typeof doc.sizes === 'object' ? doc.sizes : null;
  if (!sizes) return out;
  Object.keys(SECTION_SIZE_DEFAULT_PX).forEach(function(id) {
    var px = sectionSizeClamp(sizes[id]);
    if (px) out[id] = px;
  });
  return out;
}
// Pure: the CSS height of a section left at its recommended size. It never
// exceeds the window, and it does not follow a phone's address bar (svh).
function sectionSizeDefaultCSS(id) {
  var d = Object.prototype.hasOwnProperty.call(SECTION_SIZE_DEFAULT_PX, id) ? SECTION_SIZE_DEFAULT_PX[id] : SECTION_SIZE_FALLBACK_PX;
  var room = 'calc(100svh - ' + SECTION_SIZE_VIEWPORT_MARGIN_PX + 'px)';
  if (d === SECTION_SIZE_FILL) return 'max(' + SECTION_SIZE_FALLBACK_PX + 'px, ' + room + ')';
  return 'max(' + SECTION_SIZE_MIN_PX + 'px, min(' + d + 'px, ' + room + '))';
}
// Pure: the style sheet that gives every section its height.
function sectionSizeCSS(sizes) {
  var css = '';
  Object.keys(SECTION_SIZE_DEFAULT_PX).forEach(function(id) {
    var own = sizes && sizes[id] ? sectionSizeClamp(sizes[id]) : 0;
    css += '#' + id + '{--sec-h:' + (own ? own + 'px' : sectionSizeDefaultCSS(id)) + ';}';
  });
  return css;
}
// Pure: the boxes as last seen, { id: { shown, collapsed, h } }.
function sectionBoxParse(text) {
  var out = {}, doc = null;
  try { doc = JSON.parse(text || 'null'); } catch (e) { return out; }
  var boxes = doc && typeof doc === 'object' && doc.boxes && typeof doc.boxes === 'object' ? doc.boxes : null;
  if (!boxes) return out;
  Object.keys(SECTION_SIZE_DEFAULT_PX).forEach(function(id) {
    var b = boxes[id];
    if (!b || typeof b !== 'object') return;
    var h = Math.round(Number(b.h));
    out[id] = { shown: !!b.shown, collapsed: !!b.collapsed, h: isFinite(h) && h > 0 ? h : 0 };
  });
  return out;
}
// Pure: the style sheet that holds the boxes as they were until the page
// has its data. `released` lists the sections that no longer need it. A
// section that was shown is held open at its size whatever hides it for now
// (no data yet, a feature flag or an experience level not known yet); one
// that was collapsed keeps its header-only height; one that was not shown
// stays out. notices is the height of the notices slot above the sections.
function sectionBoxCSS(boxes, released, notices) {
  var css = '', root = 'html.' + SECTION_SIZED_CLASS + ' ';
  Object.keys(boxes || {}).forEach(function(id) {
    if (released && released[id]) return;
    var b = boxes[id], sel = root + '#' + id;
    if (!b.shown) { css += sel + '{display:none !important;}'; return; }
    if (b.collapsed && b.h) css += sel + '{display:block !important;height:' + b.h + 'px !important;overflow:hidden !important;}';
    else if (!b.collapsed) css += sel + '{display:flex !important;flex-direction:column;box-sizing:border-box;height:var(--sec-h);overflow:auto;}';
  });
  var n = Math.round(Number(notices));
  if (isFinite(n) && n > 0 && !(released && released[SECTION_BOX_NOTICES_ID])) css += root + '#' + SECTION_BOX_NOTICES_ID + '{min-height:' + n + 'px;}';
  return css;
}
// Pure: the remembered height of the notices slot, or 0.
function sectionBoxNoticesParse(text) {
  var doc = null;
  try { doc = JSON.parse(text || 'null'); } catch (e) { return 0; }
  var n = doc && typeof doc === 'object' ? Math.round(Number(doc.notices)) : 0;
  return isFinite(n) && n > 0 ? n : 0;
}
function sectionSizeStyleEl(id) {
  var el = document.getElementById(id);
  if (!el) { el = document.createElement('style'); el.id = id; document.head.appendChild(el); }
  return el;
}
function sectionSizeStored(key) {
  return hivePrefs.text(key);
}
// Heights saved by the first fixed-height sections (hivecommons/hive#27668),
// which sized the card body inside a section and kept { id: px } under this
// key. That sizing code is gone (two scroll boxes, one inside the other, and
// two drag bars were the result of having both); a reader who had dragged a
// section then keeps the size. Read once, carried into the reader's own
// sizes, never written.
var SECTION_SIZE_LEGACY_KEY = 'hive.dashboard.section-heights';
var SECTION_SIZE_MIGRATED_KEY = 'hive.dashboard.sectionSizesMigrated';
// What a section has around its card body: the card's padding and borders,
// its header and the gap under it, and the drag bar. An old height was the
// body's; the box here is the whole section.
var SECTION_SIZE_LEGACY_CHROME_PX = 94;
// Pure: the reader's sizes with the old body heights added for the sections
// that have no size of their own yet. moved is how many were added.
function sectionSizeFromLegacy(sizes, legacyText) {
  var out = {}, old = null, moved = 0;
  Object.keys(sizes || {}).forEach(function(id) { out[id] = sizes[id]; });
  try { old = JSON.parse(legacyText || 'null'); } catch (e) { old = null; }
  if (!old || typeof old !== 'object') return { sizes: out, moved: 0 };
  Object.keys(SECTION_SIZE_DEFAULT_PX).forEach(function(id) {
    if (out[id]) return;
    var body = Number(old[id]);
    if (!isFinite(body) || body <= 0) return;
    var px = sectionSizeClamp(body + SECTION_SIZE_LEGACY_CHROME_PX);
    if (px) { out[id] = px; moved++; }
  });
  return { sizes: out, moved: moved };
}
// Carries the old heights over, once per browser: a marker is left so the
// old key is not read again (a later "Reset layout" must not bring them back).
function sectionSizeMigrateLegacy() {
  if (hivePrefs.text(SECTION_SIZE_MIGRATED_KEY)) return 0;
  var moved = 0, legacy = hivePrefs.text(SECTION_SIZE_LEGACY_KEY);
  if (legacy) {
    var carried = sectionSizeFromLegacy(sectionSizeParse(sectionSizeStored(SECTION_SIZE_KEY)), legacy);
    moved = carried.moved;
    if (moved) hivePrefs.set(SECTION_SIZE_KEY, { v: SECTION_SIZE_VERSION, sizes: carried.sizes });
  }
  hivePrefs.set(SECTION_SIZE_MIGRATED_KEY, '1');
  return moved;
}
(function() {
  // One section full screen: nothing to size.
  if (window.HIVE_KIOSK || window.HIVE_POPOUT || window.HIVE_DISPLAY || window.HIVE_READER) return;
  var root = document.documentElement;
  // One section at a time (js/one-section-boot.js): the section is still the
  // scroll box, but it fills the window. No heights to set, no boxes to hold.
  if (typeof oneSectionOn === 'function' && oneSectionOn()) { root.classList.add(SECTION_SIZED_CLASS); return; }
  root.classList.add(SECTION_SIZED_CLASS, SECTION_BOOTING_CLASS);
  sectionSizeMigrateLegacy();
  sectionSizeStyleEl(SECTION_SIZE_STYLE_ID).textContent = sectionSizeCSS(sectionSizeParse(sectionSizeStored(SECTION_SIZE_KEY)));
  var boxText = sectionSizeStored(SECTION_BOX_KEY);
  sectionSizeStyleEl(SECTION_BOX_STYLE_ID).textContent = sectionBoxCSS(sectionBoxParse(boxText), null, sectionBoxNoticesParse(boxText));
})();
