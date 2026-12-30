// ── One section at a time: boot ─────────────────────────────────────
// The dashboard shows one section on screen at a time (hivecommons/hive#27995)
// unless the viewer chose the long page in this browser. This part runs before the sections are parsed, so the first paint
// is already the right layout with the right section: the one the address
// names, or Overview. js/one-section.js takes over once the page has loaded.
// Kiosk, pop-out, display and reader views show one thing full screen and
// keep their own layout.
var ONE_SECTION_KEY = 'hive.dashboard.oneSection';
// The sections the viewer could open on the last visit: a section their level
// or skin hides is not shown for a moment while the level is still loading.
var ONE_SECTION_LAST_KEY = 'hive.dashboard.oneSectionLast';
var ONE_SECTION_VERSION = 1;
var ONE_SECTION_CLASS = 'hive-one-section';
var ONE_SECTION_ATTR = 'data-one-section';
var ONE_SECTION_PART_ATTR = 'data-one-part';
var ONE_SECTION_STYLE_ID = 'hive-one-section-style';
var ONE_SECTION_HOME = 'overview-section';
var ONE_SECTION_AGENT_PAGE = 'oc-agent-detail';
// Pages that are a part of a section, and the section that holds them.
var ONE_SECTION_PARTS = { 'lifecycle-section': 'advisory-section' };
// Addresses from before a section was renamed, and the short ones.
var ONE_SECTION_ADDRESS_ALIASES = {
  'throughput': 'pr-throughput-section',
  'projects': 'repos-section',
  'review-queue': 'review-queue-section',
  'review-pipeline': 'review-queue-section',
  'review-pipeline-section': 'review-queue-section',
  'inception-section': 'sessions-section'
};
// Pure: true unless the stored value is the viewer's choice of the long page.
function oneSectionPrefOn(value) {
  return !(value && value.v === ONE_SECTION_VERSION && value.on === false);
}
// Pure: the page an address names, before the rest of the script has loaded.
// An address without a section, one that opens a dialog (#config/...,
// #settings/..., #plan=...) and one that names nothing known are Overview.
// anything else without the section- prefix is an agent, as it always was.
function oneSectionBootPage(hash, last) {
  var name = String(hash || '').replace(/^#/, '').split('?')[0];
  if (!name || name.indexOf('/') >= 0 || name.indexOf('=') >= 0) return ONE_SECTION_HOME;
  var plain = name.indexOf('section-') === 0 ? name.slice('section-'.length) : '';
  var id = ONE_SECTION_ADDRESS_ALIASES[plain || name] || plain;
  if (!id) return ONE_SECTION_AGENT_PAGE;
  var ids = last && Array.isArray(last.ids) ? last.ids : null;
  if (ids && ids.indexOf(id) < 0) return ONE_SECTION_HOME;
  return /^[A-Za-z][\w-]*$/.test(id) ? id : ONE_SECTION_HOME;
}
// Pure: the style sheet that shows one section and no other, whatever else
// shows or hides them. id is the section element, or the agent page.
function oneSectionCSS(id) {
  var root = 'html.' + ONE_SECTION_CLASS + ' ';
  return root + ':is([data-dashboard-section], #governor, #token-panel, #cost-panel):not(#' + id + '){display:none !important;}' +
    root + '#' + id + '{flex:1 1 0;min-height:0;}' +
    // The section, or the line that stands in for it: never both.
    root + '#' + id + '[hidden]{display:none !important;}' + root + '#hive-dashboard-root:has(>#' + id + ':not([hidden],[style*="display: none"]))>.one-section-note{display:none;}';
}
function oneSectionOn() {
  return document.documentElement.classList.contains(ONE_SECTION_CLASS);
}
// Put a page on the document: the section element that holds it, and which
// part of that section it is.
function oneSectionMark(page) {
  var root = document.documentElement, host = ONE_SECTION_PARTS[page] || page;
  root.setAttribute(ONE_SECTION_ATTR, host);
  if (host === page) root.removeAttribute(ONE_SECTION_PART_ATTR); else root.setAttribute(ONE_SECTION_PART_ATTR, page);
  var el = document.getElementById(ONE_SECTION_STYLE_ID);
  if (!el) { el = document.createElement('style'); el.id = ONE_SECTION_STYLE_ID; document.head.appendChild(el); }
  var css = oneSectionCSS(host);
  if (el.textContent !== css) el.textContent = css;
}
(function() {
  if (window.HIVE_KIOSK || window.HIVE_POPOUT || window.HIVE_DISPLAY || window.HIVE_READER) return;
  if (!oneSectionPrefOn(hivePrefs.get(ONE_SECTION_KEY, null))) return;
  document.documentElement.classList.add(ONE_SECTION_CLASS);
  // A notification's link (?filter=waiting-on-you) is a link to the monitor.
  try {
    if (new URL(window.location.href).searchParams.get('filter') === 'waiting-on-you') {
      history.replaceState(null, '', window.location.pathname + window.location.search + '#section-activity-monitor-section');
    }
  } catch (e) { /* not allowed here */ }
  oneSectionMark(oneSectionBootPage(window.location.hash, hivePrefs.get(ONE_SECTION_LAST_KEY, null)));
})();
