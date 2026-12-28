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
  var TRYON_BAR_ID = 'skin-tryon-bar';
  var TRYON_SAFE_MODE = 'off';
  var RESIZE_DEBOUNCE_MS = 300;
  // Gap between the skins list and the menu/trigger that opened it, and the
  // minimum distance it keeps from the viewport edge.
  var SKIN_MENU_GAP = 6;
  var SKIN_MENU_MARGIN = 8;
  // The session funnel (js/tooltips-dialogs.js) names the recovery for an
  // expired session; these are the codes the /api auth gate and the dashboard
  // fetch guard use for "you are signed out", never a skin validation error.
  var SESSION_EXPIRED_MESSAGE = 'Your session expired - sign in again';
  var SESSION_ERROR_CODES = { session_expired: true, unauthorized: true };

  var state = {
    loaded: false,
    payload: null,
    device: '',
    tryOn: '',
    originalOrder: null,
    collapsedBefore: null,
    resizeTimer: null,
    error: '',
    sessionExpired: false
  };

  // Sections the viewer asked for by clicking their sidebar entry, even though
  // the current skin hides them (basic-view and the other only-view skins
  // deliberately hide maintainer machinery). A click is an explicit request for
  // that destination, so the section stays visible for the session and every
  // later applySkinLayout keeps it visible. Nothing is persisted: a reload goes
  // back to the skin's intended default. Without this, ocNavigate scrolled to a
  // display:none card and the click looked like it did nothing.
  var revealedSections = Object.create(null);

  // Sections the current skin pins past the experience layer
  // (js/experience.js): a skin that leads with a section (basic-view leads
  // with customers) names it in its layout's pin list so the layer's level
  // and tier matrix cannot hide it. The pin is presentation only — the role
  // and feature gates still decide whether the section's data shows at all —
  // and it lives only as long as the skin does: applying a layout without a
  // pin clears it, and the experience layer is asked to re-apply so a
  // dropped pin hides again on the spot.
  var pinnedSections = Object.create(null);

  // skinPinned reports whether the current skin pins id past the experience
  // layer. Experience.js calls this through window.hiveSkinPinnedSection.
  function skinPinned(id) {
    return !!pinnedSections[id];
  }

  // applySkinPins records the layout's pin list and lifts the experience
  // layer's hide from every pinned section (the /api/skins payload often
  // arrives after the first status frame already applied the layer). Returns
  // whether the pin set changed, so the caller can ask the layer to re-apply.
  function applySkinPins(layout) {
    var pin = (layout && Array.isArray(layout.pin)) ? layout.pin : [];
    var next = Object.create(null);
    var changed = false;
    pin.forEach(function (id) {
      if (!id || next[id]) return;
      next[id] = true;
      if (!pinnedSections[id]) changed = true;
    });
    Object.keys(pinnedSections).forEach(function (id) {
      if (!next[id]) changed = true;
    });
    pinnedSections = next;
    Object.keys(pinnedSections).forEach(function (id) {
      var section = document.getElementById(id) ||
        document.querySelector('[data-dashboard-section="' + id + '"]');
      if (section && section.classList) section.classList.remove('xp-section-hidden');
      var nav = document.querySelector('.oc-nav-item[data-section="' + id + '"]');
      if (nav && nav.classList) nav.classList.remove('xp-nav-hidden');
    });
    return changed;
  }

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
    if (typeof dashboardApplySpansRegions === 'function') dashboardApplySpansRegions({});
    if (typeof hiveSkinWidgetPrefs === 'function') hiveSkinWidgetPrefs({});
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
    // The pin list is honoured even by a layout that changes nothing else,
    // and a layout (or the absence of one) with no pin clears it.
    var pinsChanged = applySkinPins(layout);
    if (pinsChanged && typeof hiveApplyExperienceLayer === 'function') {
      try { hiveApplyExperienceLayer(); } catch (e) {}
    }
    var byId = {};
    var sections = sectionEls();
    sections.forEach(function (s) { byId[s.id] = s; });
    if (!layout || (!layout.order && !layout.hide && !layout.collapse && !layout.only && !layout.spans && !layout.regions && !layout.widgets)) return;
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
      if (byId[id] && !neverHide[id] && !revealedSections[id]) byId[id].classList.add('hive-skin-hidden');
    });
    if (only) {
      rest.forEach(function (s) {
        if (!neverHide[s.id] && !revealedSections[s.id]) s.classList.add('hive-skin-hidden');
      });
    }
    if (typeof toggleSection === 'function') {
      collapse.forEach(function (id) {
        if (!byId[id] || neverHide[id]) return;
        try { toggleSection(id, { collapsed: true, persist: false }); } catch (e) {}
      });
    }
    ordered.concat(rest).forEach(function (s) { el.appendChild(s); });
    // RFC #22969 S-16/S-17: the compiled layout carries grid spans, regions
    // and widget chart preferences beside the order. Apply the geometry and
    // the chart picks through the dashboard's snapshot helpers, and mark the
    // skin's arrangement as the layout menu's baseline so the viewer's own
    // tweaks show as (modified) with a Reset to skin.
    var arranged = ordered.concat(rest).map(function (s) { return s.id; });
    var snap = {
      layout: { main: arranged },
      collapsed: {},
      hidden: {},
      spans: layout.spans && typeof layout.spans === 'object' ? layout.spans : {},
      regions: layout.regions && typeof layout.regions === 'object' ? layout.regions : {},
      widgets: layout.widgets && typeof layout.widgets === 'object' ? layout.widgets : {}
    };
    collapse.forEach(function (id) { if (!neverHide[id]) snap.collapsed[id] = true; });
    hide.forEach(function (id) { if (!neverHide[id] && !revealedSections[id]) snap.hidden[id] = true; });
    if (only) rest.forEach(function (s) { if (!neverHide[s.id] && !revealedSections[s.id]) snap.hidden[s.id] = true; });
    if (typeof dashboardApplySpansRegions === 'function') dashboardApplySpansRegions(snap);
    if (typeof hiveSkinWidgetPrefs === 'function') hiveSkinWidgetPrefs(snap.widgets || {});
    if (typeof dashboardMarkAppliedLayout === 'function') {
      var eff = (state.payload && state.payload.effective) || {};
      dashboardMarkAppliedLayout('skin', eff.name || eff.id || 'skin', eff.id || '', snap);
    }
  }

  function layoutForDevice(effective, device) {
    if (!effective || !effective.layouts) return null;
    return effective.layouts[device] || effective.layouts.desktop || effective.layouts.base || null;
  }

  // The Skins row in the theme menu shows what is applied without opening the
  // picker. A selection id names a specific look; an empty id means the viewer
  // follows the hive default. Names come from the same catalogue the picker
  // lists; an id the list omits (a look that vanished) falls back to the id.
  function skinRowLabel(payload) {
    var selection = (payload && payload.selection) || {};
    if (!selection.id) return 'Skins: follow';
    var skins = (payload && payload.skins) || [];
    for (var i = 0; i < skins.length; i++) {
      if (skins[i] && skins[i].id === selection.id) return 'Skins — ' + (skins[i].name || skins[i].id);
    }
    return 'Skins — ' + selection.id;
  }

  function updateThemeSkinRow(payload) {
    var label = document.getElementById('oc-skin-btn-label');
    if (label) label.textContent = skinRowLabel(payload);
  }

  // skinSectionHidden reports whether the current skin is hiding a section
  // right now (the class applySkinLayout sets for an only-view or hide list).
  function skinSectionHidden(id) {
    var el = document.getElementById(id);
    return !!(el && el.classList && el.classList.contains('hive-skin-hidden'));
  }

  // revealSection honours an explicit click on a destination the skin hides.
  // It records the id for the rest of the session so a later applySkinLayout
  // (a skin refresh, a device change, the level-up repaint) does not hide the
  // section again, and clears the class immediately. Returns true only when it
  // actually un-hid something, so the caller can explain what happened.
  function revealSection(id) {
    var el = document.getElementById(id);
    if (!el || !el.classList || !el.classList.contains('hive-skin-hidden')) return false;
    revealedSections[id] = true;
    el.classList.remove('hive-skin-hidden');
    return true;
  }

  // ── Applying a server payload ─────────────────────────────────────────
  function applyPayload(payload) {
    state.payload = payload || null;
    // Keep the theme menu's Skins row naming the current look. It reads the
    // same /api/skins payload as the picker: an empty selection id means the
    // viewer follows the hive default (the server clears it on fallback).
    updateThemeSkinRow(payload);
    state.loaded = true;
    state.error = '';
    state.sessionExpired = false;
    if (state.tryOn) {
      // A ?skin= try-on owns this tab's look: the engine applied it before
      // first paint, and this payload describes the STORED look. Touching the
      // styles or the pre-paint cache here would flash the stored look over
      // the try-on — or strip the only stylesheet when nothing is stored —
      // so the payload is only kept for the try-on bar's name/policy and for
      // painting the stored look when the try-on ends.
      updateTryOnBar();
      renderMenu();
      return;
    }
    var effective = (payload && payload.effective) || {};
    if (safeMode()) effective = {};
    state.device = (payload && payload.device) || deviceClass();
    document.documentElement.setAttribute('data-skin-device', state.device);
    // The pre-paint sheet js/skin-boot.js wrote is a stand-in for this one.
    // Drop it in the same synchronous step that applies the authoritative
    // sheet: a stale copy keeps winning the cascade wherever the new sheet
    // has no equally specific rule, which is how a previous light-only skin's
    // body background survived a switch and painted the page canvas light in
    // dark mode.
    if (window.hiveSkinDropBootStyle) window.hiveSkinDropBootStyle();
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
    // The owner's layout-lock policy hides the layout grips (RFC #22969 S-17).
    if (typeof dashboardSetLayoutLocked === 'function') dashboardSetLayoutLocked(!!payload.lock_layout);
    renderMenu();
    document.dispatchEvent(new CustomEvent('hive-skin-applied', { detail: payload }));
  }

  // ── Session-aware failures ────────────────────────────────────────────
  // An expired hub session used to reach these two requests as a fetch
  // REJECTION: the forward-auth gate answers a 302 to the apex login host,
  // the browser cannot follow it cross-origin for an XHR, and the rejection
  // text is the browser's own ("Load failed" on Safari, "Failed to fetch" on
  // Chrome). choose() had no catch, so the menu echoed that raw text and said
  // nothing about signing in. The same is true of a request aborted mid-flight
  // (network drop, page transition). Route every failure through the
  // dashboard's shared session funnel instead, which probes once and shows a
  // single "Sign in" toast on expiry; a genuine 4xx/5xx still reports the
  // server's own error text.
  function isFetchRejection(err) {
    return err instanceof TypeError || (!!err && err.name === 'TypeError');
  }

  function isSessionExpiredResponse(res, data) {
    return (res.status === 401 || res.status === 403) &&
      !!data && SESSION_ERROR_CODES[data.error] === true;
  }

  function isSessionExpiredError(err) {
    return !!err && (err.status === 401 || err.status === 403) &&
      SESSION_ERROR_CODES[err.code] === true;
  }

  // reportSkinFailure resolves true when the failure was an expired session
  // (the funnel has already shown its Sign in toast). Falls back to the
  // funnel's own affordance, then to a single plain toast, so a stripped
  // build still never echoes the browser's rejection text.
  async function reportSkinFailure(context, err) {
    if (typeof reportFetchFailure === 'function') {
      return reportFetchFailure(context, err);
    }
    if (typeof showSessionExpiredToast === 'function') {
      showSessionExpiredToast('reload');
      return true;
    }
    toast(context + ' - could not reach this hive', 'error');
    return false;
  }

  // An error whose failure was already reported through the funnel: the
  // callers' catch blocks must not toast it a second time.
  function reportedError(message) {
    var err = new Error(message);
    err.reported = true;
    return err;
  }

  async function fetchSkins(device) {
    var res = await fetch('/api/skins?device=' + encodeURIComponent(device || deviceClass()), { headers: { 'Accept': 'application/json' } });
    var data = await res.json().catch(function () { return null; });
    if (!res.ok || !data) {
      var err = new Error((data && data.error) || 'could not load skins');
      err.status = res.status;
      err.code = data && data.error;
      throw err;
    }
    return data;
  }

  async function refresh() {
    try {
      applyPayload(await fetchSkins(state.device || deviceClass()));
    } catch (e) {
      state.error = e.message || String(e);
      state.sessionExpired = isSessionExpiredError(e);
      if (!state.sessionExpired && isFetchRejection(e) && typeof probeSession === 'function') {
        // A rejection is not proof of expiry; the shared probe classifies it
        // (hosted: the gate bounce; elsewhere: an unreachable hive).
        try {
          var session = await probeSession();
          state.sessionExpired = session && session.state === 'expired';
        } catch (probeErr) {}
      }
      if (state.sessionExpired) state.error = SESSION_EXPIRED_MESSAGE;
      else if (isFetchRejection(e)) state.error = 'Could not load skins - could not reach this hive';
      renderMenu();
    }
  }

  async function choose(skinID, scope) {
    var device = deviceClass();
    var res;
    try {
      res = await fetch('/api/skins/selection', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
        body: JSON.stringify({ skin_id: skinID || '', scope: scope || 'person', device: device })
      });
    } catch (e) {
      var expired = await reportSkinFailure('Could not change the skin', e);
      state.sessionExpired = !!expired;
      // A fixed phrase: never repeat the browser's own rejection text
      // ("Load failed" / "Failed to fetch") to the user.
      throw reportedError(expired
        ? SESSION_EXPIRED_MESSAGE
        : 'Could not change the skin - could not reach this hive');
    }
    var data = await res.json().catch(function () { return null; });
    if (!res.ok) {
      if (isSessionExpiredResponse(res, data)) {
        await reportSkinFailure('Could not change the skin', new Error('HTTP ' + res.status));
        state.sessionExpired = true;
        throw reportedError(SESSION_EXPIRED_MESSAGE);
      }
      // A real answer from the server: keep its own error text.
      throw new Error((data && data.error) || 'could not change the skin');
    }
    await refresh();
    toast(skinID ? 'Skin applied' : 'Default look restored', 'success');
    return data;
  }

  // ── ?skin= try-on bar (RFC #22969 S-10, issue #23020) ─────────────────
  //
  // The engine already applied the tried skin before first paint (resolve
  // order step 2), so this bar only has to say what is happening and offer
  // the three moves: share the URL, keep the look, or go back. It is a slim
  // bar, never a modal, and it never appears for ?skin=off — safe mode has
  // its own affordance.

  function tryOnParamFor(href) {
    try { return new URL(href).searchParams.get('skin') || ''; } catch (e) { return ''; }
  }

  // A try-on ref is any ref the engine would apply, except safe mode.
  function tryOnRefFor(href) {
    var param = tryOnParamFor(href);
    if (!param || param === TRYON_SAFE_MODE) return '';
    var valid = window.hiveSkinValidRef ? window.hiveSkinValidRef(param) : true;
    return valid ? param : '';
  }

  function stripSkinParam(href) {
    try {
      var u = new URL(href);
      u.searchParams.delete('skin');
      return u.pathname + u.search + u.hash;
    } catch (e) { return href; }
  }

  function tryOnName(ref, payload) {
    var bare = String(ref || '').split('@')[0];
    var skins = (payload && payload.skins) || [];
    for (var i = 0; i < skins.length; i++) {
      if (skins[i].id === ref || skins[i].id === bare) return skins[i].name || skins[i].id;
    }
    return '';
  }

  function tryOnBarHTML(ref, name, viewerChoice) {
    // Safe mode never raises this bar — not even if a future caller forgets
    // the exclusion tryOnRefFor already applies.
    if (!ref || ref === TRYON_SAFE_MODE) return '';
    var label = name || ref;
    return '<span class="skin-tryon-label">🎨 Trying on <strong>' + skinEsc(label) + '</strong>'
      + '<span class="skin-tryon-note"> — preview for this tab only, nothing saved</span></span>'
      + '<span class="skin-tryon-actions">'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTryOnCopy">Copy skin link</button>'
      + (viewerChoice === false ? '' : '<button type="button" class="hv-btn btn-primary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTryOnApply">Apply</button>')
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTryOnDismiss">Dismiss</button>'
      + '</span>';
  }

  function mountTryOnBar(ref) {
    if (document.getElementById(TRYON_BAR_ID)) return;
    var bar = document.createElement('div');
    bar.id = TRYON_BAR_ID;
    bar.className = 'skin-tryon-bar';
    bar.setAttribute('role', 'status');
    bar.innerHTML = tryOnBarHTML(ref, '', true);
    var host = document.body || document.documentElement;
    if (!host) return;
    host.insertBefore(bar, host.firstChild);
  }

  // updateTryOnBar refreshes the bar in place once the catalogue answers: the
  // skin's display name replaces the raw ref, and a hive with viewer_choice
  // off drops the Apply button (the server would refuse the pick with
  // SKIN-SELECT-003 anyway). In-place, so nothing flashes.
  function updateTryOnBar() {
    var bar = document.getElementById(TRYON_BAR_ID);
    if (!bar || !state.tryOn) return;
    var payload = state.payload || {};
    bar.innerHTML = tryOnBarHTML(state.tryOn, tryOnName(state.tryOn, payload), payload.viewer_choice);
  }

  function removeTryOnBar() {
    var bar = document.getElementById(TRYON_BAR_ID);
    if (bar && bar.parentNode) bar.parentNode.removeChild(bar);
  }

  // endTryOn returns the tab to the stored look: the URL loses the try-on
  // parameter (so a reload keeps the decision), the bar goes away and the
  // engine's stylesheet link steps aside for whoever owns the look next.
  function endTryOn() {
    state.tryOn = '';
    try { history.replaceState(null, '', stripSkinParam(window.location.href)); } catch (e) {}
    removeTryOnBar();
    if (window.hiveSkinUnapply) window.hiveSkinUnapply();
  }

  function legacyCopy(text) {
    try {
      var ta = document.createElement('textarea');
      ta.value = text;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select();
      var ok = document.execCommand('copy');
      document.body.removeChild(ta);
      return ok;
    } catch (e) { return false; }
  }

  function copyText(text) {
    return new Promise(function (resolve) {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () { resolve(true); }, function () { resolve(legacyCopy(text)); });
      } else {
        resolve(legacyCopy(text));
      }
    });
  }

  // Copy skin link shares the whole current URL, try-on parameter included,
  // so the recipient lands in the same preview.
  function tryOnCopy() {
    copyText(window.location.href).then(function (ok) {
      toast(ok ? 'Skin link copied' : 'Could not copy the link — copy it from the address bar', ok ? 'success' : 'error');
    });
  }

  // Apply persists the tried skin as this viewer's pick through the same
  // selection API the switcher uses, then ends the try-on. The refreshed
  // payload (fetched while the try-on still owned the look) is the new
  // selection, so painting it changes nothing visually — no flash.
  async function tryOnApply() {
    var ref = state.tryOn;
    if (!ref) return;
    try {
      await choose(ref, 'person');
      endTryOn();
      if (state.payload) applyPayload(state.payload);
    } catch (e) {
      if (!e || !e.reported) toast(e.message || String(e), 'error');
    }
  }

  // Dismiss drops the preview and paints the stored look from the payload
  // fetched while the try-on was active (the default look when nothing is
  // stored).
  function tryOnDismiss() {
    endTryOn();
    if (state.payload) applyPayload(state.payload);
  }

  // ── Gallery hover preview (RFC #22969 S-11) ───────────────────────────
  //
  // A hovered gallery card paints its skin through the engine's stylesheet
  // link; leaving the card restores whatever look was active before the
  // hover — the stored pick, or the default when none was. The empty id is
  // the "Hive default" card, whose preview is the default look itself.
  var previewPrev;

  function galleryPreview() {
    if (previewPrev === undefined) previewPrev = window.hiveSkinCurrent ? window.hiveSkinCurrent() : '';
    var id = this && this.dataset ? this.dataset.skinId : '';
    if (!id) {
      if (window.hiveSkinUnapply) window.hiveSkinUnapply();
      return;
    }
    if (window.hiveSkinApply) window.hiveSkinApply(id);
  }

  function galleryPreviewClear() {
    if (previewPrev === undefined) return;
    var prev = previewPrev;
    previewPrev = undefined;
    if (!window.hiveSkinApply) return;
    if (prev) window.hiveSkinApply(prev);
    else if (window.hiveSkinUnapply) window.hiveSkinUnapply();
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
    if (state.sessionExpired) {
      // The catalogue could not be read because the session is gone: offer the
      // recovery instead of a raw rejection string or a misleading "no skins".
      rows.push('<div class="skin-menu-error">' + skinEsc(SESSION_EXPIRED_MESSAGE)
        + '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinSignIn">Sign in</button></div>');
    } else if (state.error) {
      rows.push('<div class="skin-menu-error">' + skinEsc(state.error) + '</div>');
    } else if (!skins.length) {
      rows.push('<div class="skin-menu-empty">No skins saved yet. Make one in Settings, Skins, Skin Studio.</div>');
    }
    rows.push('<div class="skin-menu-footer"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinOpenStudio">Skin Studio</button></div>');
    menu.innerHTML = rows.join('');
    paintSwatches(menu);
  }

  // placeMenu anchors the open list to the control that opened it. The list
  // used to be pinned to the viewport's top-right corner, which was right when
  // the trigger was a topbar chip; now that the trigger sits inside the avatar
  // menu (a centered dropdown), the pinned corner put the list across the page
  // and under the mini gauges. It opens as a flyout on the dropdown's left, or
  // below the trigger when there is no room, always inside the viewport. The
  // <=768px layout is left to CSS, which makes the list full-width.
  function placeMenu(menu, btn) {
    if (!menu || !btn) return;
    if (typeof window.matchMedia === 'function' && window.matchMedia('(max-width: 768px)').matches) {
      menu.style.left = '';
      menu.style.top = '';
      menu.style.right = '';
      return;
    }
    var anchor = document.getElementById('oc-theme-menu');
    // The skin list is a submenu of the theme menu. If that parent is hidden
    // there is nothing to anchor to: leave the list where it was rather than
    // guessing a corner from a stale or zero box.
    if (anchor && anchor.hasAttribute('hidden')) return;
    var anchorRect = anchor ? anchor.getBoundingClientRect() : null;
    var btnRect = btn.getBoundingClientRect();
    // A hidden trigger (the avatar menu closed under us) has no box; moving the
    // list now would pin it to the viewport corner. Keep the last good position.
    if (!btnRect.width || !btnRect.height) return;
    // Measure at the origin so the offsets used below are the list's own size.
    menu.style.right = 'auto';
    menu.style.left = '0px';
    menu.style.top = '0px';
    var width = menu.offsetWidth;
    var height = menu.offsetHeight;
    var left;
    var top;
    if (anchorRect && anchorRect.left - width - SKIN_MENU_GAP >= SKIN_MENU_MARGIN) {
      left = anchorRect.left - width - SKIN_MENU_GAP;
      top = btnRect.top;
    } else {
      left = btnRect.right - width;
      top = btnRect.bottom + SKIN_MENU_GAP;
    }
    left = Math.max(SKIN_MENU_MARGIN, Math.min(left, window.innerWidth - width - SKIN_MENU_MARGIN));
    var maxTop = window.innerHeight - height - SKIN_MENU_MARGIN;
    if (top > maxTop) top = Math.max(SKIN_MENU_MARGIN, maxTop);
    menu.style.left = Math.round(left) + 'px';
    menu.style.top = Math.round(top) + 'px';
  }

  function toggleMenu() {
    var menu = document.getElementById('oc-skin-menu');
    var btn = document.getElementById('oc-skin-btn');
    if (!menu || !btn) return;
    var open = menu.hasAttribute('hidden');
    if (open) {
      renderMenu();
      menu.removeAttribute('hidden');
      placeMenu(menu, btn);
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

  // The generic action dispatcher (tooltips-dialogs.js) calls handlers with
  // the clicked element as `this` and passes no positional argument unless
  // data-arg-types asks for one, so read the element from `this` and keep an
  // explicit first argument working for direct callers.
  async function chooseFromMenu(el) {
    var target = el && typeof el.getAttribute === 'function' ? el : this;
    closeMenu();
    try {
      await choose((target && target.getAttribute ? target.getAttribute('data-skin-id') : '') || '', 'person');
    } catch (e) {
      // A session failure was already reported through the funnel (with the
      // Sign in action); only genuine server errors are toasted here.
      if (!e || !e.reported) toast(e.message, 'error');
    }
  }

  // The recovery for the menu's sign-in row: re-enter the hosted login
  // redirect (a full navigation the browser CAN follow cross-origin) or the
  // self-hosted device flow through the shared funnel's signInAgain.
  function skinSignIn() {
    closeMenu();
    if (typeof signInAgain === 'function') { signInAgain(); return; }
    window.location.reload();
  }

  function openStudio() {
    closeMenu();
    if (typeof openConfigDialog === 'function') openConfigDialog('governor', null, 'Skins');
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
    // The try-on bar mounts before the first fetch so it is on the page with
    // the first interactive paint — the engine already painted the skin.
    state.tryOn = tryOnRefFor(window.location.href);
    if (state.tryOn) mountTryOnBar(state.tryOn);
    var coachChoice = takeCoachSelection();
    if (coachChoice) {
      choose(coachChoice, 'person').catch(function () { refresh(); });
    } else {
      refresh();
    }
    window.addEventListener('resize', onResize);
    function repositionMenu() {
      var menu = document.getElementById('oc-skin-menu');
      var btn = document.getElementById('oc-skin-btn');
      if (!menu || menu.hasAttribute('hidden')) return;
      // The list is a submenu of the avatar menu: once that closes, the list
      // must not stay on screen anchored to nothing.
      var anchor = document.getElementById('oc-theme-menu');
      if (anchor && anchor.hasAttribute('hidden')) {
        closeMenu();
        return;
      }
      placeMenu(menu, btn);
    }
    window.addEventListener('resize', repositionMenu);
    window.addEventListener('scroll', repositionMenu, { passive: true });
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
  window.hiveSkinSectionHidden = skinSectionHidden;
  window.hiveSkinRevealSection = revealSection;
  window.hiveSkinPinnedSection = skinPinned;
  window.hiveSkinEsc = skinEsc;
  window.hiveSkinRowLabel = skinRowLabel;
  window.hiveSkinPaintSwatches = paintSwatches;
  window.hiveSkinPlaceMenu = placeMenu;
  window.hiveSkinTryOnParamFor = tryOnParamFor;
  window.hiveSkinTryOnRefFor = tryOnRefFor;
  window.hiveSkinTryOnBarHTML = tryOnBarHTML;
  window.hiveSkinStripTryOnParam = stripSkinParam;

  // Data-action handlers (dispatched through window[action] by core.js).
  window.toggleSkinMenu = toggleMenu;
  // closeSkinMenu lets the theme menu's Escape handler unwind the submenu first.
  window.hiveSkinCloseMenu = closeMenu;
  window.hiveSkinChoose = chooseFromMenu;
  window.hiveSkinSignIn = skinSignIn;
  window.hiveSkinOpenStudio = openStudio;
  window.hiveSkinTryOnCopy = tryOnCopy;
  window.hiveSkinTryOnApply = tryOnApply;
  window.hiveSkinTryOnDismiss = tryOnDismiss;
  window.hiveSkinGalleryPreview = galleryPreview;
  window.hiveSkinGalleryPreviewClear = galleryPreviewClear;

  // The dashboard main script is served with `defer` (webstatic
  // ExternalizeDashboardScript), so readyState is 'interactive' while it
  // evaluates, not 'loading'. Calling init() inline here would run the
  // dashboard pipeline before later files in the same concatenated script have
  // evaluated their top-level declarations (nav-group order, modal-scroll
  // epsilon, ACMM state), producing a "Cannot access … before initialization"
  // TDZ boot failure. A microtask runs after the whole script has evaluated,
  // matching the DOMContentLoaded branch, and still before first paint.
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else queueMicrotask(init);
})();
