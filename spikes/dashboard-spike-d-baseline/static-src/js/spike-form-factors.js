// Spike D form-factor detection, trimmed from the production
// static-src/js/form-factors.js (RFC #22969 S-18): writes <html data-ff> and
// <html data-orient> before first paint. ?ff= wins, then the matchMedia
// table. Phone (<640px, or coarse-pointer portrait under 820px) turns on the
// bottom-bar phone shell from Part 1; everything else renders desktop.
(function () {
  var FF_ATTR = 'data-ff';
  var ORIENT_ATTR = 'data-orient';
  var FORM_FACTORS = ['phone', 'tablet', 'desktop', 'wide', 'tv'];
  var PHONE_MAX_W = 640;
  var PHONE_COARSE_PORTRAIT_MAX_W = 820;
  var TABLET_MAX_W = 1366;
  var WIDE_MIN_W = 1920;
  var TV_MIN_W = 1280;
  var TABLET_TOUCH_POINTS = 1;

  function ffParam() {
    try {
      return new URL(window.location.href).searchParams.get('ff') || '';
    } catch (e) {
      return '';
    }
  }

  function detect(m) {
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
  }

  function measured() {
    var w = 0;
    var h = 0;
    try {
      w = window.innerWidth || (document.documentElement && document.documentElement.clientWidth) || 0;
      h = window.innerHeight || (document.documentElement && document.documentElement.clientHeight) || 0;
    } catch (e) { /* keep zeros */ }
    var coarse = false;
    var points = 0;
    var pointerNone = false;
    try {
      coarse = window.matchMedia && window.matchMedia('(pointer: coarse)').matches;
      pointerNone = window.matchMedia && window.matchMedia('(pointer: none)').matches;
      points = (window.navigator && window.navigator.maxTouchPoints) || 0;
    } catch (e) { /* defaults stand */ }
    var tvUA = false;
    try {
      tvUA = /TV|SmartTV|AppleTV|CrKey|GoogleTV|Web0S|WebOS|Tizen|HbbTV|BRAVIA|NetCast|Viera|FireTV|AFT[BTSM]/i.test((window.navigator && window.navigator.userAgent) || '');
    } catch (e) { /* not a TV */ }
    return { width: w, height: h, coarse: coarse, maxTouchPoints: points, pointerNone: pointerNone, tvUA: tvUA };
  }

  function orientation() {
    var m = measured();
    return m.height > m.width ? 'portrait' : 'landscape';
  }

  function validFF(ff) {
    return FORM_FACTORS.indexOf(String(ff || '')) !== -1;
  }

  var current = '';

  function apply() {
    var param = ffParam();
    var ff = validFF(param) ? param : detect(measured());
    current = ff;
    var root = document.documentElement;
    root.setAttribute(FF_ATTR, ff);
    root.setAttribute(ORIENT_ATTR, orientation());
    return ff;
  }

  window.spikeFormFactor = function () { return current; };
  window.spikeFormFactorDetect = detect;

  apply();

  var queued = false;
  function scheduleApply() {
    if (queued) return;
    queued = true;
    (window.requestAnimationFrame || function (fn) { setTimeout(fn, 16); })(function () {
      queued = false;
      apply();
    });
  }
  window.addEventListener('resize', scheduleApply, { passive: true });
  window.addEventListener('orientationchange', scheduleApply, { passive: true });
})();
