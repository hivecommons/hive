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

  // Long-press row-action menu (#23030): on tablet and phone a press held
  // for LONG_PRESS_MS on a row that carries row-action buttons opens a menu
  // of those same buttons; choosing an item clicks the original button.
  var LONG_PRESS_MS = 500;
  var LONG_PRESS_MOVE_PX = 10;
  var ACTIONS_SEL = '.oc-nav-actions, .oc-group-actions, [class*="row-actions"]';
  var _press = null;
  var _menu = null;
  var _swallowUntil = 0;
  var _ctxUntil = 0;

  function touchFirst(){ return _current === 'tablet' || _current === 'phone'; }
  function rowOf(target){
    var box = target && target.closest ? target.closest(ACTIONS_SEL) : null;
    if (box) return null; // pressing the buttons themselves is a normal tap
    var node = target;
    while (node && node.querySelector) {
      var found = node.querySelector(ACTIONS_SEL);
      if (found && found.querySelectorAll('button').length) return node;
      node = node.parentElement;
    }
    return null;
  }
  function rowButtons(row){
    var out = [];
    var boxes = row.querySelectorAll(ACTIONS_SEL);
    for (var i = 0; i < boxes.length; i++) {
      var btns = boxes[i].querySelectorAll('button');
      for (var j = 0; j < btns.length; j++) if (!btns[j].disabled) out.push(btns[j]);
    }
    return out;
  }
  function buttonLabel(btn){
    return String(btn.getAttribute('aria-label') || btn.getAttribute('title') || btn.textContent || '').trim() || 'Action';
  }
  function closeRowMenu(){
    if (!_menu) return;
    var m = _menu;
    _menu = null;
    if (m.parentNode) m.parentNode.removeChild(m);
  }
  function openRowMenu(row, x, y){
    closeRowMenu();
    var btns = rowButtons(row);
    if (!btns.length) return null;
    var menu = document.createElement('div');
    menu.className = 'hive-row-menu';
    menu.setAttribute('role', 'menu');
    menu.style.left = Math.max(0, Number(x) || 0) + 'px';
    menu.style.top = Math.max(0, Number(y) || 0) + 'px';
    btns.forEach(function(btn){
      var item = document.createElement('button');
      item.type = 'button';
      item.className = 'hive-row-menu-item';
      item.setAttribute('role', 'menuitem');
      item.textContent = buttonLabel(btn);
      item.addEventListener('click', function(e){
        e.stopPropagation();
        closeRowMenu();
        btn.click();
      });
      menu.appendChild(item);
    });
    document.body.appendChild(menu);
    _menu = menu;
    if (menu.firstChild && menu.firstChild.focus) menu.firstChild.focus({ preventScroll: true });
    return menu;
  }
  function cancelPress(){
    if (_press && _press.timer) clearTimeout(_press.timer);
    _press = null;
  }
  window.hiveRowActionMenu = function(row, x, y){
    return touchFirst() ? openRowMenu(row, x, y) : null;
  };

  document.addEventListener('pointerdown', function(e){
    if (_menu && !(e.target && e.target.closest && e.target.closest('.hive-row-menu'))) closeRowMenu();
    cancelPress();
    if (!touchFirst() || (e.button !== undefined && e.button > 0)) return;
    var row = rowOf(e.target);
    if (!row) return;
    var press = { x: e.clientX || 0, y: e.clientY || 0, row: row };
    press.timer = setTimeout(function(){
      if (_press !== press) return;
      _press = null;
      var now = Date.now();
      _swallowUntil = now + 600;
      _ctxUntil = now + 1500;
      openRowMenu(row, press.x, press.y);
    }, LONG_PRESS_MS);
    _press = press;
    _ctxUntil = Date.now() + LONG_PRESS_MS + 1500;
  }, true);
  document.addEventListener('pointermove', function(e){
    if (!_press) return;
    if (Math.abs((e.clientX || 0) - _press.x) > LONG_PRESS_MOVE_PX || Math.abs((e.clientY || 0) - _press.y) > LONG_PRESS_MOVE_PX) cancelPress();
  }, true);
  document.addEventListener('pointerup', cancelPress, true);
  document.addEventListener('pointercancel', cancelPress, true);
  document.addEventListener('contextmenu', function(e){
    if (touchFirst() && (_press || Date.now() < _ctxUntil) && rowOf(e.target)) e.preventDefault();
  }, true);
  document.addEventListener('click', function(e){
    if (Date.now() < _swallowUntil && !(e.target && e.target.closest && e.target.closest('.hive-row-menu'))) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);
  document.addEventListener('keydown', function(e){
    if (_menu && e.key === 'Escape') closeRowMenu();
  }, true);
  window.addEventListener('hive-ff-change', closeRowMenu);
})();
