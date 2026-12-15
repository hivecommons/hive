// Skins pre-paint step (RFC #22969, issue #23000). Runs synchronously at the
// top of the document body, before any dashboard markup is parsed, so a stored skin is
// already on the document when the first frame paints. The cache is written
// by js/skins.js after the server resolves the selection; the server remains
// authoritative and js/skins.js reconciles on load.
(function () {
  var CACHE_KEY = 'hive.skin.cache.v1';
  var DEVICE_KEY = 'hive.skin.device.v1';
  var STYLE_ID = 'hive-skin-boot-css';

  function deviceClass() {
    if (window.innerWidth <= 480) return 'phone';
    if (window.innerWidth <= 1024) return 'tablet';
    if (window.innerWidth >= 1800) return 'wide';
    return 'desktop';
  }

  function clearStyle() {
    var old = document.getElementById(STYLE_ID);
    if (old && old.parentNode) old.parentNode.removeChild(old);
    document.documentElement.removeAttribute('data-skin-active');
    document.documentElement.removeAttribute('data-skin-id');
    window.__hiveSkinBoot = null;
  }

  // hiveSkinDropBootStyle removes ONLY the pre-paint sheet. The cached sheet
  // is a first-paint stand-in, so once an authoritative sheet is on the
  // document (the engine's link or the server-resolved style js/skins.js
  // writes) the cached copy must go: left in place it keeps winning the
  // cascade for selectors the new sheet does not repeat, e.g. a previous
  // light-only skin's literal body background painting over a dark canvas.
  // The data-skin-active/data-skin-id flags stay: the applied skin still
  // owns them.
  window.hiveSkinDropBootStyle = function () {
    var old = document.getElementById(STYLE_ID);
    if (old && old.parentNode) old.parentNode.removeChild(old);
  };

  try {
    var safe = false;
    try { safe = new URL(window.location.href).searchParams.get('skin') === 'off'; } catch (e) {}
    if (safe) { clearStyle(); return; }
    var device = deviceClass();
    document.documentElement.setAttribute('data-skin-device', device);
    try { localStorage.setItem(DEVICE_KEY, device); } catch (e) {}
    var raw = localStorage.getItem(CACHE_KEY);
    if (!raw) { clearStyle(); return; }
    var cached = JSON.parse(raw);
    if (!cached || cached.v !== 1 || typeof cached.css !== 'string' || !cached.css) {
      clearStyle();
      return;
    }
    var style = document.getElementById(STYLE_ID);
    if (!style) {
      style = document.createElement('style');
      style.id = STYLE_ID;
      document.head.appendChild(style);
    }
    style.textContent = cached.css;
    document.documentElement.setAttribute('data-skin-active', 'on');
    if (cached.id) document.documentElement.setAttribute('data-skin-id', cached.id);
    window.__hiveSkinBoot = {
      id: cached.id || '',
      digest: cached.digest || '',
      device: device,
      layouts: cached.layouts || null
    };
  } catch (e) {
    // A corrupt or oversized cache must never block the dashboard; the
    // server-resolved selection replaces it after load.
    try { localStorage.removeItem(CACHE_KEY); } catch (e2) {}
    clearStyle();
  }
})();
