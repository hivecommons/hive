// Skins runtime (RFC #22969, issues #22993 and #23000-#23003).
//
// The server resolves a selection per person and per device and returns CSS
// it rendered from a validated document plus every per-device layout. This
// file applies that payload, caches it for the pre-paint step in
// js/skin-boot.js, and powers the topbar quick switcher and the Settings
// deck. Section order and hidden sections are applied to the DOM only; they
// are never folded into the viewer's saved dashboard layout.
(function () {
  var CACHE_KEY = 'hive.skin.cache.v1';
  var DEVICE_KEY = 'hive.skin.device.v1';
  var STYLE_ID = 'hive-skin-css';
  var RESIZE_DEBOUNCE_MS = 300;

  var state = {
    loaded: false,
    payload: null,
    device: '',
    originalOrder: null,
    collapsedBefore: null,
    resizeTimer: null,
    error: ''
  };

  function safeMode() {
    try { return new URL(window.location.href).searchParams.get('skin') === 'off'; } catch (e) { return false; }
  }

  function deviceClass() {
    if (window.innerWidth <= 480) return 'phone';
    if (window.innerWidth <= 1024) return 'tablet';
    if (window.innerWidth >= 1800) return 'wide';
    return 'desktop';
  }

  function skinEsc(value) {
    return String(value == null ? '' : value).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  function toast(message, kind) {
    if (typeof showToast === 'function') showToast(message, kind || 'info');
  }

  function styleEl() {
    var el = document.getElementById(STYLE_ID);
    if (!el) {
      el = document.createElement('style');
      el.id = STYLE_ID;
      document.head.appendChild(el);
    }
    return el;
  }

  function cacheEffective(effective, device) {
    try {
      var payload = {
        v: 1,
        id: effective.id || '',
        digest: effective.digest || '',
        device: device,
        layouts: effective.layouts || null,
        css: effective.css || ''
      };
      if (!payload.id || !payload.css) localStorage.removeItem(CACHE_KEY);
      else localStorage.setItem(CACHE_KEY, JSON.stringify(payload));
    } catch (e) {
      // A large skin can exceed the quota; the live document still applies
      // and the next load falls back to the server before first paint.
    }
  }

  // ── Layout application ────────────────────────────────────────────────
  function root() {
    return document.getElementById('hive-dashboard-root');
  }

  function sectionEls() {
    var el = root();
    if (!el) return [];
    return Array.prototype.slice.call(el.querySelectorAll(':scope > [data-dashboard-section]'));
  }

  function snapshotOrder() {
    if (state.originalOrder) return;
    var sections = sectionEls();
    state.originalOrder = sections.map(function (s) { return s.id; }).filter(Boolean);
    state.collapsedBefore = sections.filter(function (s) {
      return typeof isSectionCollapsed === 'function' && isSectionCollapsed(s.id);
    }).map(function (s) { return s.id; });
  }

  function restoreLayout() {
    var el = root();
    if (!el) return;
    var sections = sectionEls();
    sections.forEach(function (s) { s.classList.remove('hive-skin-hidden'); });
    if (state.originalOrder) {
      state.originalOrder.forEach(function (id) {
        var section = document.getElementById(id);
        if (section && section.parentNode === el) el.appendChild(section);
      });
    }
    if (typeof toggleSection === 'function' && state.collapsedBefore) {
      sections.forEach(function (s) {
        if (state.collapsedBefore.indexOf(s.id) < 0 && isSectionCollapsed(s.id)) {
          try { toggleSection(s.id, { collapsed: false, persist: false }); } catch (e) {}
        }
      });
    }
  }

  function applySkinLayout(layout) {
    var el = root();
    if (!el) return;
    snapshotOrder();
    restoreLayout();
    var byId = {};
    var sections = sectionEls();
    sections.forEach(function (s) { byId[s.id] = s; });
    if (!layout || (!layout.order && !layout.hide && !layout.collapse && !layout.only)) return;
    var order = Array.isArray(layout.order) ? layout.order : [];
    var hide = Array.isArray(layout.hide) ? layout.hide : [];
    var collapse = Array.isArray(layout.collapse) ? layout.collapse : [];
    var only = layout.only === true;
    var ordered = [];
    order.forEach(function (id) {
      if (byId[id] && ordered.indexOf(byId[id]) < 0) ordered.push(byId[id]);
    });
    var rest = sections.filter(function (s) { return ordered.indexOf(s) < 0; });
    // overview-section and the always-visible banners can never be hidden,
    // even if a hand-edited document slipped past validation.
    var neverHide = { 'overview-section': true, 'dash-notices': true, 'system-alerts-banner': true, 'gh-auth-banner': true, 'gh-app-install-banner': true, 'writeback-banners': true, 'repos-needs-human': true, 'spoke-upgrade-btn': true, 'oc-navbar-upgrade': true, 'oc-help-menu': true };
    hide.forEach(function (id) {
      if (byId[id] && !neverHide[id]) byId[id].classList.add('hive-skin-hidden');
    });
    if (only) {
      rest.forEach(function (s) {
        if (!neverHide[s.id]) s.classList.add('hive-skin-hidden');
      });
    }
    if (typeof toggleSection === 'function') {
      collapse.forEach(function (id) {
        if (!byId[id] || neverHide[id]) return;
        try { toggleSection(id, { collapsed: true, persist: false }); } catch (e) {}
      });
    }
    ordered.concat(rest).forEach(function (s) { el.appendChild(s); });
  }

  function layoutForDevice(effective, device) {
    if (!effective || !effective.layouts) return null;
    return effective.layouts[device] || effective.layouts.desktop || effective.layouts.base || null;
  }

  // ── Applying a server payload ─────────────────────────────────────────
  function applyPayload(payload) {
    state.payload = payload || null;
    state.loaded = true;
    state.error = '';
    var effective = (payload && payload.effective) || {};
    if (safeMode()) effective = {};
    state.device = (payload && payload.device) || deviceClass();
    document.documentElement.setAttribute('data-skin-device', state.device);
    if (effective.css) {
      styleEl().textContent = effective.css;
      document.documentElement.setAttribute('data-skin-active', 'on');
      document.documentElement.setAttribute('data-skin-id', effective.id || '');
    } else {
      var old = document.getElementById(STYLE_ID);
      if (old && old.parentNode) old.parentNode.removeChild(old);
      document.documentElement.removeAttribute('data-skin-active');
      document.documentElement.removeAttribute('data-skin-id');
    }
    cacheEffective(effective, state.device);
    try { localStorage.setItem(DEVICE_KEY, state.device); } catch (e) {}
    applySkinLayout(layoutForDevice(effective, state.device));
    renderMenu();
    document.dispatchEvent(new CustomEvent('hive-skin-applied', { detail: payload }));
  }

  async function fetchSkins(device) {
    var res = await fetch('/api/skins?device=' + encodeURIComponent(device || deviceClass()), { headers: { 'Accept': 'application/json' } });
    var data = await res.json().catch(function () { return null; });
    if (!res.ok || !data) throw new Error((data && data.error) || 'could not load skins');
    return data;
  }

  async function refresh() {
    try {
      applyPayload(await fetchSkins(state.device || deviceClass()));
    } catch (e) {
      state.error = e.message || String(e);
      renderMenu();
    }
  }

  async function choose(skinID, scope) {
    var device = deviceClass();
    var res = await fetch('/api/skins/selection', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
      body: JSON.stringify({ skin_id: skinID || '', scope: scope || 'person', device: device })
    });
    var data = await res.json().catch(function () { return null; });
    if (!res.ok) throw new Error((data && data.error) || 'could not change the skin');
    await refresh();
    toast(skinID ? 'Skin applied' : 'Default look restored', 'success');
    return data;
  }

  // ── Topbar quick switcher ─────────────────────────────────────────────
  function swatchHTML(swatches) {
    if (!swatches || !swatches.length) return '';
    return '<span class="skin-menu-swatches" aria-hidden="true">' + swatches.map(function (c) {
      return '<span class="skin-swatch" data-skin-swatch="' + skinEsc(c) + '"></span>';
    }).join('') + '</span>';
  }

  function paintSwatches(container) {
    if (!container) return;
    Array.prototype.forEach.call(container.querySelectorAll('[data-skin-swatch]'), function (el) {
      var color = el.getAttribute('data-skin-swatch') || '';
      if (/^#([0-9a-f]{3,8})$/i.test(color) || /^(rgb|hsl)a?\(/i.test(color)) el.style.backgroundColor = color;
    });
  }

  function renderMenu() {
    var menu = document.getElementById('oc-skin-menu');
    if (!menu) return;
    var payload = state.payload || {};
    var selected = (payload.selection && payload.selection.id) || '';
    var rows = ['<div class="skin-menu-title">Skins</div>'];
    rows.push('<button type="button" class="skin-menu-row' + (selected ? '' : ' is-selected') + '" role="menuitem" data-ux-tier="beginner" data-action="hiveSkinChoose" data-skin-id=""><span class="skin-menu-name">Hive default</span><span class="skin-menu-meta">' + (selected ? 'Use default' : 'Current') + '</span></button>');
    var skins = (payload.skins || []).filter(function (s) { return s.valid !== false; });
    skins.forEach(function (s) {
      rows.push('<button type="button" class="skin-menu-row' + (s.id === selected ? ' is-selected' : '') + '" role="menuitem" data-ux-tier="beginner" data-action="hiveSkinChoose" data-skin-id="' + skinEsc(s.id) + '">' + swatchHTML(s.swatches) + '<span class="skin-menu-name">' + skinEsc(s.name || s.id) + '</span><span class="skin-menu-meta">' + skinEsc(s.version || '') + '</span></button>');
    });
    if (!skins.length) {
      rows.push('<div class="skin-menu-empty">No skins saved yet. Make one in Settings, Appearance, Skin Studio.</div>');
    }
    rows.push('<div class="skin-menu-footer"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinOpenStudio">Skin Studio</button></div>');
    menu.innerHTML = rows.join('');
    paintSwatches(menu);
  }

  function toggleMenu() {
    var menu = document.getElementById('oc-skin-menu');
    var btn = document.getElementById('oc-skin-btn');
    if (!menu || !btn) return;
    var open = menu.hasAttribute('hidden');
    if (open) {
      renderMenu();
      menu.removeAttribute('hidden');
    } else {
      menu.setAttribute('hidden', '');
    }
    btn.setAttribute('aria-expanded', open ? 'true' : 'false');
  }

  function closeMenu() {
    var menu = document.getElementById('oc-skin-menu');
    var btn = document.getElementById('oc-skin-btn');
    if (menu) menu.setAttribute('hidden', '');
    if (btn) btn.setAttribute('aria-expanded', 'false');
  }

  async function chooseFromMenu(el) {
    closeMenu();
    try {
      await choose(el.getAttribute('data-skin-id') || '', 'person');
    } catch (e) {
      toast(e.message, 'error');
    }
  }

  function openStudio() {
    closeMenu();
    if (typeof openConfigDialog === 'function') openConfigDialog('governor', null, 'Appearance');
  }

  // ── Device changes ────────────────────────────────────────────────────
  function onResize() {
    var next = deviceClass();
    if (next === state.device) return;
    if (state.resizeTimer) clearTimeout(state.resizeTimer);
    state.resizeTimer = setTimeout(function () {
      state.resizeTimer = null;
      if (next !== state.device) refresh();
    }, RESIZE_DEBOUNCE_MS);
  }

  // Skin Coach (a sibling AES layer) records its confirmed choice under
  // hive.skin.selected.<hive>; take it once so the promise "saved as your
  // look" survives the reload and becomes a real per-person selection.
  function takeCoachSelection() {
    try {
      for (var i = 0; i < localStorage.length; i++) {
        var key = localStorage.key(i) || '';
        if (key.indexOf('hive.skin.selected.') !== 0) continue;
        var value = localStorage.getItem(key) || '';
        localStorage.removeItem(key);
        return value;
      }
    } catch (e) {}
    return '';
  }

  function init() {
    state.device = deviceClass();
    document.documentElement.setAttribute('data-skin-device', state.device);
    if (window.__hiveSkinBoot && window.__hiveSkinBoot.layouts) {
      applySkinLayout(layoutForDevice({ layouts: window.__hiveSkinBoot.layouts }, state.device));
    }
    var coachChoice = takeCoachSelection();
    if (coachChoice) {
      choose(coachChoice, 'person').catch(function () { refresh(); });
    } else {
      refresh();
    }
    window.addEventListener('resize', onResize);
    document.addEventListener('click', function (e) {
      var menu = document.getElementById('oc-skin-menu');
      var btn = document.getElementById('oc-skin-btn');
      if (!menu || menu.hasAttribute('hidden')) return;
      if ((btn && btn.contains(e.target)) || menu.contains(e.target)) return;
      closeMenu();
    });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') closeMenu();
    });
  }

  window.HIVE_SKIN_CACHE_KEY = CACHE_KEY;
  window.hiveSkinDeviceClass = deviceClass;
  window.hiveSkinState = state;
  window.hiveSkinChooseSkin = choose;
  window.hiveSkinRefresh = refresh;
  window.hiveSkinRenderMenu = renderMenu;
  window.hiveSkinApplyLayout = applySkinLayout;
  window.hiveSkinEsc = skinEsc;

  // Data-action handlers (dispatched through window[action] by core.js).
  window.toggleSkinMenu = toggleMenu;
  window.hiveSkinChoose = chooseFromMenu;
  window.hiveSkinOpenStudio = openStudio;

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
