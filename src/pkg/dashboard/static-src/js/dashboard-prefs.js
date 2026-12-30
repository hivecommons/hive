// ── Per-viewer dashboard preferences ────────────────────────────────
// What this device remembers of how a viewer left the dashboard
// (hivecommons/hive#27640): hivePrefs.get(key, fallback), .set(key, value)
// (null removes it), .text(key), and .session with the same three for this
// tab only. Loaded before the page is parsed, so a preference can shape the
// first paint. Storage that is denied or full never throws: get answers the
// fallback and set answers false. Use a 'hive.dashboard.' prefix and keep a
// version field inside the value.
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
