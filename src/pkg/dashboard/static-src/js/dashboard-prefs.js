// ── Per-viewer dashboard preferences ────────────────────────────────
// One small place for what the dashboard remembers on this device about
// how a viewer left it: section heights, the boxes of the last visit, the
// scroll place a reload returns to (hivecommons/hive#27640). Loaded before
// the page is parsed, so a preference can shape the first paint.
//
//   hivePrefs.get(key, fallback)        the stored JSON value, or fallback
//   hivePrefs.set(key, value)           store a JSON value; null removes it
//   hivePrefs.text(key)                 the stored text as it is, '' if none
//   hivePrefs.session.get / set / text  the same, for this tab only
//
// The first three keep across restarts, upgrades and browser reloads
// (localStorage); session values last as long as the tab (sessionStorage),
// which is right for "where was I" and wrong for a setting. Storage that is
// denied or full (private mode, quota) never throws: get answers the
// fallback and set answers false. Keys are the caller's; use a
// 'hive.dashboard.' prefix and keep a version field inside the value.
var hivePrefs = (function() {
  function make(pick) {
    function area() { try { return pick(); } catch (e) { return null; } }
    function text(key) {
      try { var a = area(); return a ? (a.getItem(key) || '') : ''; } catch (e) { return ''; }
    }
    function get(key, fallback) {
      var t = text(key);
      if (!t) return fallback;
      try { var v = JSON.parse(t); return v === null || v === undefined ? fallback : v; } catch (e) { return fallback; }
    }
    function set(key, value) {
      try {
        var a = area();
        if (!a) return false;
        if (value === null || value === undefined) a.removeItem(key);
        else a.setItem(key, typeof value === 'string' ? value : JSON.stringify(value));
        return true;
      } catch (e) { return false; }
    }
    return { get: get, set: set, text: text };
  }
  var prefs = make(function() { return window.localStorage; });
  prefs.session = make(function() { return window.sessionStorage; });
  return prefs;
})();
