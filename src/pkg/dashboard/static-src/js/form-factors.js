// Form-factor detection (RFC #22969 S-18): writes <html data-ff> before
// first paint. Resolve order: ?ff=, the viewer pin (hive.skin.ff.<id>),
// then the RFC §5 matchMedia table. Advisory layout metadata only.
(function(){
  var FF_ATTR = 'data-ff';
  var ORIENT_ATTR = 'data-orient';
  var PIN_KEY_PREFIX = 'hive.skin.ff.';
  var FORM_FACTORS = ['phone', 'tablet', 'desktop', 'wide', 'tv'];

  var PHONE_MAX_W = 640;
  var PHONE_COARSE_PORTRAIT_MAX_W = 820;
  var TABLET_MAX_W = 1366;
  var WIDE_MIN_W = 1920;
  var TV_MIN_W = 1280;
  var TABLET_TOUCH_POINTS = 1;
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

  window.hiveFormFactor = function(opts){
    opts = opts || {};
    var param = String(opts.param !== undefined ? opts.param : ffParam());
    if (validFF(param)) return param;
    var stored = String(opts.stored !== undefined ? opts.stored : readStoredFF());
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

  apply();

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
