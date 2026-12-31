// ── The left menu before the first paint ────────────────────────────
// The style that held the menu at the end of the last visit is stored with
// the visit — js/nav-menu.js computes it — so this script only puts it back
// before the page is painted and nothing moves when the answers arrive
// (hivecommons/hive#28959). A browser without a last visit keeps the menu
// hidden until the answers are in, or this long a wait has passed.
var NAV_MENU_LAST_KEY = 'hive.dashboard.menuLast';
var NAV_MENU_LAST_VERSION = 2;
var NAV_MENU_WAIT_MS = 4000;
// True while a browser without a last visit waits to draw the menu.
var _navMenuWaiting = false;
(function() {
  var raw = hivePrefs.get(NAV_MENU_LAST_KEY, null);
  // The record is checked, not trusted: its style comes back as a style
  // sheet on the next visit.
  var held = !!(raw && typeof raw === 'object' && raw.v === NAV_MENU_LAST_VERSION &&
    typeof raw.css === 'string' && /^[-#.,()[\]"='a-z0-9{}:; !]*$/i.test(raw.css));
  _navMenuWaiting = !held;
  var css = held ? raw.css : '#oc-sidebar .oc-nav-group{visibility:hidden;}';
  if (!css) return;
  var el = document.createElement('style');
  el.id = 'nav-menu-held';
  el.textContent = css;
  document.head.appendChild(el);
  if (_navMenuWaiting) setTimeout(function() { if (_navMenuWaiting) { _navMenuWaiting = false; el.textContent = ''; } }, NAV_MENU_WAIT_MS);
})();
