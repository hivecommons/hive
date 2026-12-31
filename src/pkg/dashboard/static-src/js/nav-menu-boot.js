// Restores the held menu style before first paint (hivecommons/hive#28959).
var NAV_MENU_LAST_KEY = 'hive.dashboard.menuLast';
var NAV_MENU_LAST_VERSION = 2;
var NAV_MENU_WAIT_MS = 4000;
var _navMenuWaiting = false;
(function() {
  var raw = hivePrefs.get(NAV_MENU_LAST_KEY, null);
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
