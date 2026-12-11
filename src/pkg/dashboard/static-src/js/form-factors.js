// ── Form-factor detection (RFC #22969 S-18) ──
// Writes <html data-ff="phone|tablet|desktop|wide|tv"> before first paint so
// the skin engine and the layout layer resolve the right per-device document,
// and re-resolves when the viewport changes (rotation, window move, a
// Split View slider on iPad). One override and one pin sit in front of the
// detection:
//   1. ?ff=<class> pins the class for this tab only (nothing stored), so a
//      desktop can preview the phone or TV layout and a shared screen can
//      stay on tv.
//   2. the viewer pin in localStorage hive.skin.ff.<hive id>, set by the
//      skin deck ("View this hive as …"); a pinned viewer choice travels
//      across tabs on the same device.
//   3. detection from matchMedia: pointer type, touch points, viewport and
//      display mode. The table is the RFC's:
//        phone   width < 640, or coarse pointer and portrait under 820
//        tablet  coarse pointer (or iPadOS trackpad, maxTouchPoints > 1)
//                and 640–1366
//        desktop fine pointer below 1920
//        wide    fine pointer at 1920 and up
//        tv      ?ff=tv, a tv-density display, or a pointer-less TV
//                browser (a TV-signalling user agent) at ≥ 1280
// The class is advisory layout metadata only — it never gates features or
// permissions, and CSS keyed on it must keep working when it is absent
// (a stale cached page, a crawler) by falling back to the width media
// queries that already exist.
(function(){
  var FF_ATTR = 'data-ff';
  var ORIENT_ATTR = 'data-orient';
  var PIN_KEY_PREFIX = 'hive.skin.ff.';
  var FORM_FACTORS = ['phone', 'tablet', 'desktop', 'wide', 'tv'];

  // Detection thresholds from RFC #22969 §5. Named, not inline, so a tweak
  // is a one-line change and the node tests can assert against them.
  var PHONE_MAX_W = 640;            // below this everything is a phone
  var PHONE_COARSE_PORTRAIT_MAX_W = 820; // coarse pointer, portrait, under this
  var TABLET_MAX_W = 1366;          // coarse pointer up to this is a tablet
  var WIDE_MIN_W = 1920;            // fine pointer from here is wide
  var TV_MIN_W = 1280;              // pointer-less screens from here are tv
  var TABLET_TOUCH_POINTS = 1;      // iPadOS desktop UA reports more
  // A pointer-less screen is a tv only when the browser says it is one:
  // headless Chrome and desktops with no pointing device attached also
  // report (pointer: none), and treating those as tv would hand a 10-foot
  // layout (and the D-pad key handler) to an ordinary desktop viewer
  // (hivecommons/hive#23140). TV browsers carry a TV token in the user
  // agent (Android TV, AppleTV, Chromecast CrKey, Tizen, webOS, ...); a
  // TV browser with a vanilla desktop UA falls back to the desktop class
  // until the viewer pins ?ff=tv.
  var TV_UA_RE = /TV|SmartTV|AppleTV|CrKey|GoogleTV|Web0S|WebOS|Tizen|HbbTV|BRAVIA|NetCast|Viera|FireTV|AFT[BTSM]/i;
  function tvUA(){
    try { return TV_UA_RE.test((window.navigator && window.navigator.userAgent) || ''); } catch (e) { return false; }
  }

  function ffParam(){
    try { return new URL(window.location.href).searchParams.get('ff') || ''; } catch (e) { return ''; }
  }
  function hiveId(){
    try { return (window._lastStatus && window._lastStatus.hiveId) || ''; } catch (e) { return ''; }
  }
  function storageKey(){
    return PIN_KEY_PREFIX + (hiveId() || 'local');
  }
  function readStoredFF(){
    try { return String(localStorage.getItem(storageKey()) || ''); } catch (e) { return ''; }
  }
  function validFF(ff){
    return FORM_FACTORS.indexOf(String(ff || '')) !== -1;
  }

  // hiveFormFactorDetect is the pure detection table: it reads only the
  // metrics it is handed, so the node tests (form_factors.test.js) can drive
  // every row of the RFC table without a browser.
  window.hiveFormFactorDetect = function(m){
    m = m || {};
    var width = Number(m.width || 0);
    var height = Number(m.height || 0);
    var coarse = !!m.coarse || (Number(m.maxTouchPoints || 0) > TABLET_TOUCH_POINTS);
    var portrait = height > width;
    if (m.pointerNone && m.tvUA && width >= TV_MIN_W) return 'tv';
    if (m.displayTV) return 'tv';
    if (width < PHONE_MAX_W) return 'phone';
    if (coarse && portrait && width < PHONE_COARSE_PORTRAIT_MAX_W) return 'phone';
    if (coarse && width <= TABLET_MAX_W) return 'tablet';
    if (width >= WIDE_MIN_W) return 'wide';
    return 'desktop';
  };

  // hiveFormFactor is the resolve order (override → pin → detection) as a
  // pure function of the options it is handed, mirroring hiveSkinResolve.
  window.hiveFormFactor = function(opts){
    opts = opts || {};
    var param = String(opts.param !== undefined ? opts.param : ffParam());
    if (validFF(param)) return param;
    var stored = String(opts.stored !== undefined ? opts.stored : readStoredFF());
    // A shared surface (display or kiosk) never inherits one person's pin,
    // for the same reason the skin pick does not (skin-engine.js).
    var sharedSurface = !!(opts.sharedSurface !== undefined ? opts.sharedSurface : (window.hiveKioskMode && window.hiveKioskMode()) || (window.hiveDisplayMode && window.hiveDisplayMode()));
    if (validFF(stored) && !sharedSurface) return stored;
    var detect = opts.detect || {};
    return window.hiveFormFactorDetect({
      width: detect.width !== undefined ? detect.width : (window.innerWidth || 0),
      height: detect.height !== undefined ? detect.height : (window.innerHeight || 0),
      coarse: detect.coarse !== undefined ? detect.coarse : !!(window.matchMedia && window.matchMedia('(pointer: coarse)').matches),
      pointerNone: detect.pointerNone !== undefined ? detect.pointerNone : !!(window.matchMedia && window.matchMedia('(pointer: none)').matches),
      tvUA: detect.tvUA !== undefined ? detect.tvUA : tvUA(),
      maxTouchPoints: detect.maxTouchPoints !== undefined ? detect.maxTouchPoints : (window.navigator && window.navigator.maxTouchPoints) || 0,
      displayTV: detect.displayTV !== undefined ? detect.displayTV : window.HIVE_DISPLAY_DENSITY === 'tv',
    });
  };

  var _current = '';
  function metrics(){
    return {};
  }
  function resolve(){
    return window.hiveFormFactor({ detect: metrics() });
  }
  function orientation(){
    try { return (window.innerWidth || 0) > (window.innerHeight || 0) ? 'landscape' : 'portrait'; } catch (e) { return ''; }
  }
  function apply(){
    var ff = resolve();
    var changed = ff !== _current;
    _current = ff;
    var root = document.documentElement;
    root.setAttribute(FF_ATTR, ff);
    root.setAttribute(ORIENT_ATTR, orientation());
    if (changed && _current) {
      try { window.dispatchEvent(new CustomEvent('hive-ff-change', { detail: { formFactor: ff } })); } catch (e) {}
    }
    return ff;
  }

  window.hiveFormFactorCurrent = function(){ return _current; };
  // hiveFormFactorPin stores (or, with no argument, clears) the viewer's
  // pinned class for this hive on this device and re-resolves immediately.
  window.hiveFormFactorPin = function(ff){
    ff = String(ff || '').trim();
    if (ff === '') {
      try { localStorage.removeItem(storageKey()); } catch (e) {}
    } else if (validFF(ff)) {
      try { localStorage.setItem(storageKey(), ff); } catch (e) {}
    } else {
      return false;
    }
    apply();
    return true;
  };

  // Boot: set the attribute before first paint. The early script block has
  // an html element to write to (it runs inside the document body), so no
  // flash of the wrong layout class can occur.
  apply();

  // Re-resolve when the viewport changes. resize covers rotation and window
  // moves; the pointer queries cover a tablet gaining or losing its keyboard;
  // the display query covers entering tv density. Throttled to one pass per
  // frame — a drag-resize fires dozens of events.
  var _queued = false;
  function scheduleApply(){
    if (_queued) return;
    _queued = true;
    (window.requestAnimationFrame || function(fn){ setTimeout(fn, 16); })(function(){
      _queued = false;
      apply();
    });
  }
  window.addEventListener('resize', scheduleApply, { passive: true });
  window.addEventListener('orientationchange', scheduleApply, { passive: true });
  if (window.matchMedia) {
    var watch = ['(pointer: coarse)', '(pointer: fine)', '(pointer: none)', '(orientation: portrait)'];
    for (var i = 0; i < watch.length; i++) {
      try {
        var mq = window.matchMedia(watch[i]);
        if (mq.addEventListener) mq.addEventListener('change', scheduleApply);
        else if (mq.addListener) mq.addListener(scheduleApply);
      } catch (e) {}
    }
  }
})();
