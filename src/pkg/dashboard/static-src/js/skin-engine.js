// ── Skin engine boot link (RFC #22969 S-06, ADR-0102) ──
// Decides which skin this viewer sees and wires <link id="hive-skin-css">.
//
// Resolve order (first match wins):
//   1. ?skin=off            safe mode: the plain default built-in, and the
//                           stored pick is ignored for this tab.
//   2. ?skin=<id[@version]> try-on for this tab only; nothing is stored.
//   3. the per-viewer pick  localStorage hive.skin.selected.<hive id>, one
//                           pick per person per device (the same shape the
//                           layout snapshot uses).
//   4. the hive default     what the server-rendered /api/theme.css link
//                           already carries (dashboard.skin, else the theme
//                           selection), which itself defaults to the
//                           built-in hive/hive. Nothing to do at boot.
//
// The script runs in the early render-blocking block, so a non-default pick
// is applied before first paint — no flash of the default look. A pick that
// fails to load falls back to the default and clears itself, so a removed or
// renamed skin can never leave the page unstyled.
(function(){
  var SKIN_LINK_ID = 'hive-skin-css';
  var THEME_LINK_ID = 'hive-theme-css';
  var SELECTED_KEY_PREFIX = 'hive.skin.selected.';
  var SAFE_MODE = 'off';
  var SURFACE = 'spoke';
  // A usable ref: a bare built-in theme id ("nord"), owner/slug, or
  // owner/slug@version. "off" is handled before this ever runs.
  var REF_SHAPE = /^[A-Za-z0-9-]{1,39}(\/[A-Za-z0-9-]{2,48}(@[0-9A-Za-z.+~-]+)?)?$/;

  function skinParam(){
    try { var u = new URL(window.location.href); return u.searchParams.get('skin') || ''; } catch (e) { return ''; }
  }
  function hiveId(){
    try { return (window._lastStatus && window._lastStatus.hiveId) || ''; } catch (e) { return ''; }
  }
  function storageKey(){
    // One hive per origin on a spoke; the hive id suffix keeps the hub
    // (phase 7) from mixing picks, and the prefix scan below still finds the
    // pick before the status stream names the hive.
    var id = hiveId();
    return SELECTED_KEY_PREFIX + (id || 'local');
  }
  function readStoredRef(){
    try {
      var exact = localStorage.getItem(storageKey());
      if (exact !== null) return String(exact);
      var found = '';
      for (var i = 0; i < localStorage.length; i++) {
        var k = localStorage.key(i) || '';
        if (k.indexOf(SELECTED_KEY_PREFIX) === 0) { found = String(localStorage.getItem(k) || ''); break; }
      }
      return found;
    } catch (e) { return ''; }
  }
  function writeStoredRef(ref){
    try { localStorage.setItem(storageKey(), ref); } catch (e) {}
  }
  function clearStoredRef(){
    try {
      localStorage.removeItem(storageKey());
      for (var i = localStorage.length - 1; i >= 0; i--) {
        var k = localStorage.key(i) || '';
        if (k.indexOf(SELECTED_KEY_PREFIX) === 0) localStorage.removeItem(k);
      }
    } catch (e) {}
  }
  function validRef(ref){
    return REF_SHAPE.test(String(ref || ''));
  }

  // hiveSkinResolve is the pure core of the boot order so it can be tested
  // without a browser (skin_engine.test.js). viewerChoice defaults true; a
  // display or kiosk surface ignores the stored pick for the same reason the
  // theme toggle does: a shared wall screen never becomes one person's pick.
  window.hiveSkinResolve = function(opts){
    opts = opts || {};
    var param = String(opts.param !== undefined ? opts.param : skinParam());
    var stored = String(opts.stored !== undefined ? opts.stored : readStoredRef());
    var viewerChoice = opts.viewerChoice !== false;
    var sharedSurface = !!(opts.sharedSurface !== undefined ? opts.sharedSurface : (window.hiveKioskMode && window.hiveKioskMode()) || (window.hiveDisplayMode && window.hiveDisplayMode()));
    if (param === SAFE_MODE) return { ref: SAFE_MODE, safe: true, persist: false };
    if (param) return { ref: param, safe: false, persist: false };
    if (stored && viewerChoice && !sharedSurface && validRef(stored)) {
      return { ref: stored, safe: false, persist: true };
    }
    return { ref: '', safe: false, persist: false };
  };

  function skinLink(){
    return document.getElementById(SKIN_LINK_ID);
  }
  function themeLink(){
    return document.getElementById(THEME_LINK_ID);
  }
  function skinHref(ref){
    return '/api/skin.css?skin=' + encodeURIComponent(ref) + '&surface=' + SURFACE;
  }

  // hiveSkinApply swaps the stylesheet now. The link swap is the whole
  // change — compiled CSS carries the tokens — wrapped in a view transition
  // where the browser and the viewer's motion preference allow it.
  window.hiveSkinApply = function(ref){
    if (!validRef(ref) && ref !== SAFE_MODE) return false;
    var link = skinLink();
    if (!link) {
      link = document.createElement('link');
      link.id = SKIN_LINK_ID;
      link.rel = 'stylesheet';
      link.onerror = hiveSkinFallback;
      var head = document.head || document.getElementsByTagName('head')[0];
      if (!head) return false;
      head.appendChild(link);
      var theme = themeLink();
      if (theme) theme.disabled = true;
    }
    var href = skinHref(ref);
    if (link.getAttribute('href') === href) return true;
    var swap = function(){ link.setAttribute('href', href); };
    if (document.startViewTransition && !window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      document.startViewTransition(swap);
    } else {
      swap();
    }
    return true;
  };

  // hiveSkinFallback is the "keep the current look, never go unstyled" rule:
  // a skin that fails to load drops the skin link, restores the
  // server-rendered default and clears the stored pick so the next boot is
  // clean.
  function hiveSkinFallback(){
    var failed = window.hiveSkinCurrent();
    var link = skinLink();
    if (link) link.remove();
    var theme = themeLink();
    if (theme) theme.disabled = false;
    clearStoredRef();
    if (typeof showToast === 'function') showToast('Skin could not be loaded — using the default look', 'error', { actionLabel: 'Retry', onAction: function(){ if (failed) window.hiveSkinApply(failed); } });
  }
  window.hiveSkinFallback = hiveSkinFallback;

  // hiveSkinSelect persists a viewer's pick (per person, per device) and
  // applies it. An empty ref resets to the hive default.
  window.hiveSkinSelect = function(ref){
    ref = String(ref || '').trim();
    if (!ref) { window.hiveSkinReset(); return true; }
    if (!validRef(ref)) return false;
    writeStoredRef(ref);
    var ok = window.hiveSkinApply(ref);
    window.hiveSkinApplyLayout(ref);
    return ok;
  };

  // hiveSkinReset returns to the hive default: the pick is cleared and the
  // server-rendered /api/theme.css link carries the look again.
  window.hiveSkinReset = function(){
    clearStoredRef();
    window.hiveSkinUnapply();
  };

  // hiveSkinUnapply removes the engine's stylesheet link and restores the
  // server-rendered default link WITHOUT clearing the stored pick, so a
  // dismissed ?skin= try-on (S-10) hands the look back to whoever applies the
  // stored selection next (js/skins.js) instead of forgetting it.
  window.hiveSkinUnapply = function(){
    var link = skinLink();
    if (link) link.remove();
    var theme = themeLink();
    if (theme) theme.disabled = false;
  };

  // hiveSkinValidRef shares the ref shape with the runtime UI (the try-on bar
  // and the gallery) so they never offer a ref the engine would refuse.
  window.hiveSkinValidRef = validRef;

  window.hiveSkinSelected = function(){ return readStoredRef(); };
  window.hiveSkinCurrent = function(){
    var link = skinLink();
    if (!link) return '';
    var href = link.getAttribute('href') || '';
    try {
      var u = new URL(href, window.location.origin);
      return u.searchParams.get('skin') || '';
    } catch (e) { return ''; }
  };

  // ── Skin layout sync (RFC #22969 S-17) ──
  // hiveSkinApplyLayout fetches the compiled layout snapshot
  // (/api/skin/layout) for a skin and hands it to the dashboard's snapshot
  // apply, the same path a saved layout preset uses: the skin's arrangement
  // becomes the working layout, the viewer's own tweaks keep working on top
  // and the layout menu tracks the "(modified)" state with a Reset to skin.
  //
  // The snapshot only re-applies when the skin or its compiled digest
  // changes (the marker below), so a reload never wipes the viewer's
  // tweaks. An identity snapshot (a look-only skin: template order, nothing
  // hidden, collapsed, spanned or regioned) is never applied — applying it
  // would reset the viewer's arrangement while changing nothing visible.
  // Widget chart preferences and the lock_layout policy apply on every
  // sync, whatever the skin.
  var LAYOUT_APPLIED_KEY_PREFIX = 'hive.skin.layoutApplied.';

  function skinLayoutHref(ref){
    return '/api/skin/layout?skin=' + encodeURIComponent(ref) + '&surface=' + SURFACE;
  }
  function layoutMarker(j, ref){
    var skin = (j && j.skin) || {};
    return (skin.id || ref) + '@' + (skin.digest || '');
  }
  function identitySnapshot(snap){
    if (!snap) return true;
    var layout = snap.layout || {};
    var main = Array.isArray(layout.main) ? layout.main : [];
    var template = (window.DASHBOARD_LAYOUT_TEMPLATE && window.DASHBOARD_LAYOUT_TEMPLATE.main) || null;
    var orderIsTemplate = !template || (main.length === template.length && main.every(function(id, i){ return id === template[i]; }));
    return orderIsTemplate &&
      !snap.only && !Object.keys(snap.hidden || {}).length && !Object.keys(snap.collapsed || {}).length &&
      !Object.keys(snap.spans || {}).length && !Object.keys(snap.regions || {}).length &&
      !Object.keys(snap.widgets || {}).length;
  }
  window.hiveSkinApplyLayout = function(ref){
    ref = String(ref || '').trim();
    if (ref && !validRef(ref)) return Promise.resolve(false);
    return fetch(skinLayoutHref(ref))
      .then(function(r){ return r.ok ? r.json() : null; })
      .then(function(j){
        if (!j || !j.snapshot) return false;
        if (typeof window.hiveSkinWidgetPrefs === 'function') window.hiveSkinWidgetPrefs(j.snapshot.widgets || {});
        if (typeof dashboardSetLayoutLocked === 'function') dashboardSetLayoutLocked(!!j.lock_layout);
        var snap = j.snapshot;
        if (identitySnapshot(snap)) return false;
        if (typeof dashboardApplySnapshotState !== 'function') return false;
        var marker = layoutMarker(j, ref);
        var key = LAYOUT_APPLIED_KEY_PREFIX + (hiveId() || 'local');
        var prev = null;
        try { prev = localStorage.getItem(key); } catch (e) {}
        if (prev === marker) return false;
        try { localStorage.setItem(key, marker); } catch (e) {}
        dashboardApplySnapshotState(snap);
        if (typeof dashboardMarkAppliedLayout === 'function') {
          dashboardMarkAppliedLayout('skin', (j.skin && j.skin.name) || 'skin', (j.skin && j.skin.id) || ref, snap);
        }
        return true;
      })
      .catch(function(){ return false; });
  };

  // Boot: apply the resolved pick before first paint. The default look
  // (case 4) is already the server-rendered stylesheet, so nothing happens
  // and the rendered bytes are unchanged (gate G1).
  var resolved = window.hiveSkinResolve();
  if (resolved.ref) window.hiveSkinApply(resolved.ref);

  // Policy re-check and layout sync: the pick was applied from the cache
  // before the policy was known; once /api/skins answers, a hive with
  // viewer_choice off reverts to the default look. The layout sync runs for
  // every viewer (picked or default): it carries the lock_layout policy and
  // the default skin's widget preferences, and applies the arrangement only
  // for a skin whose compiled layout actually arranges something.
  document.addEventListener('DOMContentLoaded', function(){
    var picked = readStoredRef();
    if (picked) {
      fetch('/api/skins?surface=' + SURFACE)
        .then(function(r){ return r.ok ? r.json() : null; })
        .then(function(j){
          if (j && j.viewer_choice === false) window.hiveSkinReset();
          else window.hiveSkinApplyLayout(window.hiveSkinCurrent() || picked);
        })
        .catch(function(){});
      return;
    }
    // No pick: the hive default look is already rendered; sync its layout
    // policy and widget preferences without touching the arrangement.
    window.hiveSkinApplyLayout(window.hiveSkinCurrent() || '');
  });
})();
