// ── The left menu before the first paint ────────────────────────────
// Which menu entries this viewer has is only known once the hive answered
// several requests. Until then the menu stands as it was at the end of the
// last visit, so nothing moves or comes and goes when the answers arrive
// (hivecommons/hive#28959). A browser without a last visit draws the menu once
// those answers are in, or after NAV_MENU_WAIT_MS at the latest.
var NAV_MENU_LAST_KEY = 'hive.dashboard.menuLast';
var NAV_MENU_LAST_VERSION = 1;
var NAV_MENU_STYLE_ID = 'nav-menu-held';
var NAV_MENU_WAIT_MS = 4000;
// The requests the menu waits for, and the entries that hang on one of them.
var NAV_MENU_SOURCES = ['view', 'layers', 'role', 'sessions', 'customers'];
var NAV_MENU_OWN = { 'sessions-section': 'sessions', 'customers-section': 'customers' };
var _navMenuLast = null;
// True while a browser without a last visit waits to draw the menu.
var _navMenuWaiting = false;

// Pure: the last visit's menu, or null: { on: [ids], off: [ids] }.
function navMenuLastParse(raw) {
  if (!raw || typeof raw !== 'object' || raw.v !== NAV_MENU_LAST_VERSION) return null;
  var ids = function(list) { return (Array.isArray(list) ? list : []).filter(function(id) { return /^[a-z][a-z0-9-]*$/.test(id); }); };
  return ids(raw.on).length ? { on: ids(raw.on), off: ids(raw.off) } : null;
}
// Pure: the style that holds the menu as it was. settled(source) says that the
// answer is in, and from then on the entry's own state counts.
function navMenuHeldCSS(last, settled) {
  if (!last) return '';
  var item = function(id) { return '#oc-sidebar .oc-nav-item[data-section="' + id + '"]'; };
  var row = function(id) { return '#oc-sidebar .oc-nav-expandable[data-nav-expandable="' + id + '"]'; };
  var viewKnown = settled('view') && settled('layers');
  var css = '';
  if (!viewKnown) last.off.forEach(function(id) { css += item(id) + ',' + row(id) + '{display:none !important;}'; });
  last.on.forEach(function(id) {
    var own = NAV_MENU_OWN[id];
    if (own && !settled(own)) css += item(id) + '{display:flex !important;}' + row(id) + '{display:block !important;}';
  });
  return css;
}
function navMenuHold(settled) {
  var el = document.getElementById(NAV_MENU_STYLE_ID);
  var css = _navMenuWaiting ? '#oc-sidebar .oc-nav-group{visibility:hidden;}' : navMenuHeldCSS(_navMenuLast, settled);
  if (!el) {
    if (!css) return;
    el = document.createElement('style');
    el.id = NAV_MENU_STYLE_ID;
    document.head.appendChild(el);
  }
  if (el.textContent !== css) el.textContent = css;
}
(function() {
  _navMenuLast = navMenuLastParse(hivePrefs.get(NAV_MENU_LAST_KEY, null));
  var none = function() { return false; };
  _navMenuWaiting = !_navMenuLast;
  navMenuHold(none);
  if (_navMenuWaiting) setTimeout(function() { if (_navMenuWaiting) { _navMenuWaiting = false; navMenuHold(none); } }, NAV_MENU_WAIT_MS);
})();
