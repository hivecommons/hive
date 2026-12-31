    // ── What the left menu shows, and why ───────────────────────────────
    // One line at the top of the left menu names the view it shows and how
    // many sections that view hides, with a button that shows them all. When a
    // request the menu depends on fails, the same line says so and the request
    // is made again until it is answered (hivecommons/hive#28959).
    const NAV_MENU_RETRY_MS = [3000, 6000, 15000, 30000, 60000];
    // The requests the menu waits for.
    const NAV_MENU_SOURCES = ['view', 'layers', 'role', 'sessions', 'customers'];
    // The entries the menu draws itself when their own request is still out.
    const NAV_MENU_OWN = { 'sessions-section': 'sessions', 'customers-section': 'customers' };
    const NAV_MENU_STYLE_ID = 'nav-menu-held';
    const _navMenuAnswered = new Set();
    // The requests that failed: source -> the function that asks again.
    const _navMenuFailed = new Map();
    // The last visit's menu, parsed once taken over from the body-top script.
    let _navMenuLast = null;
    let _navMenuRetryTimer = 0;
    let _navMenuRetries = 0;

    // A request the menu depends on was answered.
    function navMenuAnswered(source) {
      _navMenuAnswered.add(source);
      _navMenuFailed.delete(source);
      if (!_navMenuFailed.size) { _navMenuRetries = 0; clearTimeout(_navMenuRetryTimer); _navMenuRetryTimer = 0; }
      navMenuSync();
    }
    // It was not. again() makes the same request once more.
    function navMenuRequestFailed(source, again) {
      _navMenuFailed.set(source, again);
      navMenuRetryLater();
      navMenuSync();
    }
    function navMenuRetryLater() {
      if (_navMenuRetryTimer || !_navMenuFailed.size) return;
      _navMenuRetryTimer = setTimeout(navMenuRetry, NAV_MENU_RETRY_MS[Math.min(_navMenuRetries, NAV_MENU_RETRY_MS.length - 1)]);
      _navMenuRetries++;
    }
    // An entry kept from the last visit whose own answer is still out.
    function navMenuWaitsFor(page) { return !!NAV_MENU_OWN[page] && !_navMenuAnswered.has(NAV_MENU_OWN[page]); }
    function navMenuRetry() {
      clearTimeout(_navMenuRetryTimer);
      _navMenuRetryTimer = 0;
      return Promise.all(Array.from(_navMenuFailed.values()).map(function(again) {
        return Promise.resolve().then(again).catch(err => console.error('menu request failed', err));
      })).then(navMenuRetryLater);
    }

    // Pure: how many menu entries the view hides that the full view shows.
    // entries: { id, off } for each entry, off when it is away for another
    // reason (a feature, a role, the viewer hid it).
    function navMenuHiddenCount(entries, layer, full, shownAnyway) {
      if (!layer || !full) return 0;
      const has = (l, id) => (l.visibleSections || []).indexOf(id) >= 0;
      return entries.filter(e => !e.off && has(full, e.id) && !has(layer, e.id) && !shownAnyway(e.id)).length;
    }
    // Pure: what the line says: { text, action, label }.
    function navMenuLineState(failed, view, hidden) {
      if (failed) return { text: 'Part of the menu could not be loaded.', action: 'navMenuRetry', label: 'Retry' };
      if (!view) return { text: '', action: '', label: '' };
      if (!hidden) return { text: view + ' view', action: '', label: '' };
      return { text: view + ' view: ' + hidden + (hidden === 1 ? ' section hidden.' : ' sections hidden.'), action: 'navMenuShowAll', label: 'Show all' };
    }
    function navMenuShowAll() { hiveExperienceSetTierFromControl('advanced'); }

    function navMenuEntries() {
      return Array.from(document.querySelectorAll('.oc-nav-item[data-section]')).map(function(a) {
        const id = a.getAttribute('data-section');
        return {
          id,
          off: a.hidden || a.style.display === 'none' || a.getAttribute('data-role-hidden') === 'true',
          view: a.classList.contains('xp-nav-hidden') || a.classList.contains('one-nav-off'),
        };
      });
    }
    // Pure: the last visit's menu, or null: { on: [ids], off: [ids] }. The
    // ids are validated: they build selectors.
    function navMenuLastParse(raw) {
      if (!raw || typeof raw !== 'object' || raw.v !== NAV_MENU_LAST_VERSION) return null;
      const ids = list => (Array.isArray(list) ? list : []).filter(id => /^[a-z][a-z0-9-]*$/.test(id));
      const on = ids(raw.on);
      return on.length ? { on: on, off: ids(raw.off) } : null;
    }
    // Pure: the style that holds the menu as it was; settled(source) marks an
    // answer in. Stored with the last visit so the body-top script
    // (js/nav-menu-boot.js) can put it back before the first paint without
    // computing it there: the served shell is capped at 1 MiB (#23619).
    function navMenuHeldCSS(last, settled) {
      if (!last) return '';
      const item = id => '#oc-sidebar .oc-nav-item[data-section="' + id + '"]';
      const row = id => '#oc-sidebar .oc-nav-expandable[data-nav-expandable="' + id + '"]';
      const viewKnown = settled('view') && settled('layers');
      let css = '';
      if (!viewKnown) last.off.forEach(id => { css += item(id) + ',' + row(id) + '{display:none !important;}'; });
      last.on.forEach(id => {
        const own = NAV_MENU_OWN[id];
        if (own && !settled(own)) css += item(id) + '{display:flex !important;}' + row(id) + '{display:block !important;}';
      });
      return css;
    }
    // The body-top script (js/nav-menu-boot.js) made the style element and
    // owns _navMenuWaiting until this script takes over; its constant is the
    // marker that it ran, the same cross-script guard every caller of a
    // body-top global uses. Without it the menu is simply not held.
    function navMenuHold(settled) {
      if (typeof NAV_MENU_LAST_KEY === 'undefined') return;
      if (!_navMenuLast) _navMenuLast = navMenuLastParse(hivePrefs.get(NAV_MENU_LAST_KEY, null));
      let el = document.getElementById(NAV_MENU_STYLE_ID);
      const css = _navMenuWaiting ? '#oc-sidebar .oc-nav-group{visibility:hidden;}' : navMenuHeldCSS(_navMenuLast, settled);
      if (!el) {
        if (!css) return;
        el = document.createElement('style');
        el.id = NAV_MENU_STYLE_ID;
        el.textContent = css;
        document.head.appendChild(el);
        return;
      }
      if (el.textContent !== css) el.textContent = css;
    }
    function navMenuSync() {
      const settled = source => _navMenuAnswered.has(source);
      const viewKnown = settled('view') && settled('layers') && !!window._lastStatus;
      const all = viewKnown && NAV_MENU_SOURCES.every(settled);
      if (all || _navMenuFailed.size) _navMenuWaiting = false;
      navMenuHold(source => (source === 'view' || source === 'layers') ? viewKnown : settled(source));
      const entries = navMenuEntries();
      navMenuLine(entries);
      // Kept for the next visit once every answer is in: the ids, and the
      // style that held the menu for the body-top script to put back.
      if (all) {
        const ids = shown => entries.filter(e => (!e.off && !e.view) === shown).map(e => e.id);
        const last = { v: NAV_MENU_LAST_VERSION, on: ids(true), off: ids(false) };
        last.css = navMenuHeldCSS(last, () => false);
        const text = JSON.stringify(last);
        if (hivePrefs.text(NAV_MENU_LAST_KEY) !== text) hivePrefs.set(NAV_MENU_LAST_KEY, text);
      }
    }
    function navMenuLine(entries) {
      const line = document.getElementById('oc-nav-view');
      if (!line) return;
      const level = hiveExperienceLevel(null), known = !!window._lastStatus;
      const tier = hiveExperiencePersistedTier();
      const hidden = known ? navMenuHiddenCount(entries, hiveExperienceResolve(level, tier), hiveExperienceResolve(level, 'advanced'),
        id => _experienceRevealed[id] || hiveExperienceSectionPinned(id)) : 0;
      const st = navMenuLineState(_navMenuFailed.size > 0, known ? hiveExperienceTierLabel(tier, level) : '', hidden);
      const text = document.getElementById('oc-nav-view-text'), btn = document.getElementById('oc-nav-view-action');
      if (text.textContent !== st.text) text.textContent = st.text;
      btn.hidden = !st.action;
      if (st.action) btn.setAttribute('data-action', st.action);
      if (btn.textContent !== st.label) btn.textContent = st.label;
    }

    // The choice in Settings: the same one as in the account menu.
    function renderViewLevelSetting() {
      const level = hiveExperienceLevel(null), now = hiveExperiencePersistedTier();
      return '<div class="config-section" id="dashboard-view-level-settings">' +
        '<h3>Menu view</h3>' +
        '<p class="text-muted fs-base">How many sections the left menu and the dashboard show you. It never changes what you may do. The choice is kept with your account, so every browser you sign in with shows the same menu. It applies at once.</p>' +
        '<div class="config-field-row"><div class="config-field"><label for="dashboard-view-level-select">View</label>' +
        '<select id="dashboard-view-level-select" data-ux-tier="beginner" data-change-action="hiveExperienceSetTierFromControl" data-arg-types="v">' +
        EXPERIENCE_TIERS.map(t => '<option value="' + t + '"' + (t === now ? ' selected' : '') + '>' + esc(hiveExperienceTierLabel(t, level)) + '</option>').join('') +
        '</select></div></div></div>';
    }
    // The role decides on entries too (Inbox, Customers).
    (window._hiveRoleListeners = window._hiveRoleListeners || []).push(function() {
      if (window._hiveRoleFailed) navMenuRequestFailed('role', hiveRetryRole);
      else navMenuAnswered('role');
    });
