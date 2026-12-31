    // ── Experience layers (RFC #22969, ADR-0102 section 6) ──────────────
    // One bundle per hive ACMM level (L1-L6) and viewer tier, fetched from
    // GET /api/experience/layers. A layer decides which dashboard sections
    // show and how they start; it never changes permissions. The viewer's
    // tier persists per person in localStorage, matching the layout and skin
    // choices. Controls opt in with data-experience-control and may carry
    // data-acmm-min / data-ux-tier as a matrix-free fallback, so an L1 hive
    // never shows an L6-only control even if the matrix fetch fails.
    var EXPERIENCE_LAYERS_URL = '/api/experience/layers';
    var EXPERIENCE_TIER_RANK = { beginner: 0, intermediate: 1, advanced: 2 };
    var EXPERIENCE_TIERS = ['beginner', 'intermediate', 'advanced'];
    var EXPERIENCE_LEVELS = [1, 2, 3, 4, 5, 6];
    var EXPERIENCE_TIER_LABELS = { beginner: 'Beginner', intermediate: 'Intermediate', advanced: 'Advanced' };
    // How long the level-up reveal keeps its highlight on the newly visible
    // sections (RFC #22969 section 6). Reduced motion skips the highlight;
    // the toast always fires.
    var EXPERIENCE_LEVELUP_MS = 4000;
    // The hive, level and tier of the last visit (js/experience-boot.js reads
    // the same key before the first paint).
    var EXPERIENCE_LAST_KEY = 'hive.dashboard.experienceLast';
    var EXPERIENCE_LAST_VERSION = 1;
    var EXPERIENCE_TIER_URL = '/api/experience/tier';
    // The view level the account chose, as the hive keeps it: '' when it never
    // chose one, null while the hive has not said. It counts before the copy in
    // this browser, which is only a cache (hivecommons/hive#28959).
    var _experienceAccountTier = null;
    // False on a hive without sign-in: the choice then stays in the browser.
    var _experienceHasAccount = false;
    var _experienceTierSaves = Promise.resolve();
    var _experienceTierSaving = '';
    var _experienceTierPicks = 0;
    // Set when a save gave up; it is made again when the page is looked at again.
    var _experienceTierSaveFailed = false;
    var _experienceMatrix = null;
    var _experienceLoadPromise = null;
    var _experienceLastStatus = null;
    var _experienceFingerprint = '';
    // Sections the viewer opened by clicking their sidebar entry even though
    // the current experience layer hides them. Like the skin reveal, this is a
    // session-only response to an explicit request: the next apply keeps the
    // section and its nav item visible, and a reload returns to the layer's
    // intended default.
    var _experienceRevealed = Object.create(null);

    function hiveExperienceHiveID(status) {
      var source = status || window._lastStatus || {};
      return String(source.hiveId || source.hive_id || '');
    }
    function hiveExperienceKey(name, hiveID) {
      return 'hive.' + name + '.' + (hiveID || hiveExperienceHiveID(null));
    }
    function hiveExperienceStorageGet(key) {
      try { return localStorage.getItem(key); } catch (e) { return null; }
    }
    function hiveExperienceStorageSet(key, value) {
      try { localStorage.setItem(key, value); return true; } catch (e) { return false; }
    }
    function hiveExperienceNormalizeTier(tier) {
      return Object.prototype.hasOwnProperty.call(EXPERIENCE_TIER_RANK, tier) ? tier : 'beginner';
    }
    function hiveExperienceTierRank(tier) {
      return EXPERIENCE_TIER_RANK[hiveExperienceNormalizeTier(tier)];
    }
    function hiveExperienceClampLevel(level) {
      var n = parseInt(level, 10);
      if (!isFinite(n) || n < 1) return 1;
      if (n > 6) return 6;
      return n;
    }
    function hiveExperienceLevel(status) {
      return hiveExperienceClampLevel((status && status.acmmLevel) || (window._lastStatus && window._lastStatus.acmmLevel) || 0);
    }
    function hiveExperiencePersistedTier(hiveID) {
      if (_experienceTierSaving || _experienceAccountTier) return _experienceTierSaving || _experienceAccountTier;
      return hiveExperienceNormalizeTier(hiveExperienceStorageGet(hiveExperienceKey('experience.tier', hiveID)));
    }
    function hiveExperienceTierLabel(tier, level) {
      var normalized = hiveExperienceNormalizeTier(tier);
      if (hiveExperienceClampLevel(level) >= 6 && normalized === 'advanced') return 'Full console';
      return EXPERIENCE_TIER_LABELS[normalized];
    }
    // hiveSetExperienceMatrix is the test seam and the fetch consumer. The
    // browser never writes it; GET /api/experience/layers does.
    function hiveSetExperienceMatrix(payload) {
      if (!payload || !Array.isArray(payload.layers)) return null;
      var index = {};
      payload.layers.forEach(function (layer) {
        if (!layer || !layer.level || !layer.tier) return;
        index[layer.level + ':' + hiveExperienceNormalizeTier(layer.tier)] = layer;
      });
      _experienceMatrix = { payload: payload, index: index };
      return _experienceMatrix;
    }
    function hiveExperienceMatrix() {
      return _experienceMatrix;
    }
    function hiveExperienceResolve(level, tier) {
      if (!_experienceMatrix) return null;
      var key = hiveExperienceClampLevel(level) + ':' + hiveExperienceNormalizeTier(tier);
      return _experienceMatrix.index[key] || null;
    }
    function hiveExperienceLoadMatrix() {
      if (_experienceMatrix) return Promise.resolve(_experienceMatrix);
      if (_experienceLoadPromise) return _experienceLoadPromise;
      _experienceLoadPromise = fetch(EXPERIENCE_LAYERS_URL, { credentials: 'same-origin' })
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (payload) { return hiveSetExperienceMatrix(payload); })
        .catch(function () { return null; })
        .then(function (matrix) {
          _experienceLoadPromise = null;
          if (matrix && _experienceLastStatus) hiveApplyExperienceLayer(_experienceLastStatus);
          hiveExperienceTellMenu('layers', !!matrix, hiveExperienceLoadMatrix);
          return matrix;
        });
      return _experienceLoadPromise;
    }
    // Tells the left menu (js/nav-menu.js) whether a request it waits for was
    // answered, and how to ask again when it was not.
    function hiveExperienceTellMenu(source, answered, again) {
      if (typeof navMenuAnswered !== 'function') return;
      if (answered) navMenuAnswered(source); else navMenuRequestFailed(source, again);
    }
    // The account's own choice. It is read again when the page comes back into
    // view, so a choice made in another browser shows up here too.
    async function hiveExperienceLoadAccountTier() {
      var answer = null, picks = _experienceTierPicks;
      try {
        var r = await fetch(EXPERIENCE_TIER_URL, { credentials: 'same-origin', cache: 'no-store' });
        answer = r.ok ? await r.json() : null;
      } catch (e) { answer = null; }
      if (!answer || typeof answer.account !== 'boolean') { hiveExperienceTellMenu('view', false, hiveExperienceLoadAccountTier); return; }
      _experienceHasAccount = answer.account;
      // A choice made since this was asked is newer than the answer.
      if (picks === _experienceTierPicks) _experienceAccountTier = answer.tier ? hiveExperienceNormalizeTier(answer.tier) : '';
      if (_experienceLastStatus || window._lastStatus) hiveApplyExperienceLayer(_experienceLastStatus);
      hiveExperienceTellMenu('view', true);
    }
    // Once the hive is known: the browser's copy follows the account, and a
    // choice this browser made before the hive kept them is taken over.
    // Beginner is what a browser without a choice shows, so it is not one.
    function hiveExperienceSyncTier(hiveID) {
      if (!_experienceHasAccount || _experienceTierSaving || _experienceAccountTier === null) return;
      var key = hiveExperienceKey('experience.tier', hiveID), unsaved = hiveExperienceKey('experience.tierUnsaved', hiveID);
      var local = hiveExperienceStorageGet(key);
      if (hiveExperienceStorageGet(unsaved) === '1' || (!_experienceAccountTier && local && hiveExperienceTierRank(local) > 0)) {
        hiveExperienceSaveTier(hiveExperienceNormalizeTier(local), hiveID);
      } else if (_experienceAccountTier && local !== _experienceAccountTier) hiveExperienceStorageSet(key, _experienceAccountTier);
    }
    // Saves run one after the other, so the last choice is the one that stays.
    function hiveExperienceSaveTier(tier, hiveID) {
      var unsaved = hiveExperienceKey('experience.tierUnsaved', hiveID);
      hiveExperienceStorageSet(unsaved, '1');
      _experienceTierSaving = tier;
      _experienceTierSaveFailed = false;
      _experienceTierPicks++;
      _experienceTierSaves = _experienceTierSaves.then(async function () {
        if (_experienceTierSaving !== tier) return; // a later choice replaced it
        try {
          await hiveSaveWithRetry(EXPERIENCE_TIER_URL, { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ tier: tier }) });
          if (_experienceTierSaving !== tier) return;
          _experienceAccountTier = tier;
          hiveExperienceStorageSet(unsaved, '0');
          _experienceTierSaving = '';
        } catch (e) {
          if (_experienceTierSaving !== tier) return;
          _experienceTierSaveFailed = true;
          if (typeof showToast === 'function') showToast('Your view is kept in this browser only for now: ' + e.message, 'error');
        }
      });
      return _experienceTierSaves;
    }
    function hiveExperienceSectionVisible(layer, sectionID) {
      if (!layer || !Array.isArray(layer.visibleSections)) return true;
      return layer.visibleSections.indexOf(sectionID) >= 0;
    }
    // hiveExperienceSectionPinned reports whether the current skin pins the
    // section past this layer (js/skins.js window.hiveSkinPinnedSection): a
    // skin that leads with a section shows it on every tier. The pin never
    // touches controls or permissions, only this section-visibility pass.
    function hiveExperienceSectionPinned(id) {
      return typeof window.hiveSkinPinnedSection === 'function' && window.hiveSkinPinnedSection(id);
    }
    function hiveExperienceControlAllowed(level, tier, minLevel, requiredTier) {
      if (minLevel && hiveExperienceClampLevel(level) < parseInt(minLevel, 10)) return false;
      if (requiredTier && hiveExperienceTierRank(tier) < hiveExperienceTierRank(requiredTier)) return false;
      return true;
    }
    function hiveExperienceApplyControls(level, tier, layer) {
      var allowed = null;
      if (layer && Array.isArray(layer.allowedControls)) {
        allowed = {};
        layer.allowedControls.forEach(function (id) { allowed[id] = true; });
      }
      var nodes = document.querySelectorAll('[data-experience-control], [data-acmm-min], [data-ux-tier]');
      for (var i = 0; i < nodes.length; i++) {
        var el = nodes[i];
        var show = true;
        var controlID = el.getAttribute('data-experience-control') || '';
        var minLevel = el.getAttribute('data-acmm-min') || '';
        var requiredTier = el.getAttribute('data-ux-tier') || '';
        if (allowed && controlID && !allowed[controlID]) show = false;
        if (minLevel && !hiveExperienceControlAllowed(level, tier, minLevel, '')) show = false;
        if (requiredTier && !hiveExperienceControlAllowed(level, tier, '', requiredTier)) show = false;
        el.classList.toggle('xp-control-hidden', !show);
      }
    }
    function hiveExperienceApplySections(layer, level) {
      // Without a matrix, fail open on sections (the API is local and the next
      // render retries) but still enforce the attribute-level control gates.
      if (!layer) return;
      var visible = layer.visibleSections || [];
      var known = {};
      var matrix = _experienceMatrix && _experienceMatrix.payload;
      if (matrix && Array.isArray(matrix.sections)) {
        matrix.sections.forEach(function (id) { known[id] = true; });
      }
      var sections = document.querySelectorAll('[data-dashboard-section]');
      for (var i = 0; i < sections.length; i++) {
        var id = sections[i].getAttribute('data-dashboard-section');
        if (id) known[id] = true;
      }
      Object.keys(known).forEach(function (id) {
        var section = document.getElementById(id) || document.querySelector('[data-dashboard-section="' + id + '"]');
        if (!section) return;
        section.classList.toggle('xp-section-hidden', visible.indexOf(id) < 0 && !_experienceRevealed[id] && !hiveExperienceSectionPinned(id));
      });
      var navItems = document.querySelectorAll('.oc-nav-item[data-section]');
      for (var j = 0; j < navItems.length; j++) {
        var item = navItems[j];
        var navID = item.getAttribute('data-section');
        item.classList.toggle('xp-nav-hidden', visible.indexOf(navID) < 0 && !_experienceRevealed[navID] && !hiveExperienceSectionPinned(navID));
      }
      var active = document.querySelector('.oc-nav-item.active[data-section]');
      if (active && active.classList.contains('xp-nav-hidden') && typeof ocNavigate === 'function' && !(typeof oneSectionActive === 'function' && oneSectionActive())) {
        var first = visible[0] || 'overview-section';
        if (typeof _afterPaint === 'function') _afterPaint(function () { ocNavigate(first, true); });
        else ocNavigate(first, true);
      }
      if (typeof navGroupsRefresh === 'function') navGroupsRefresh();
    }
    // experienceSectionHidden reports whether the current layer is hiding a
    // section right now.
    function hiveExperienceSectionHidden(id) {
      var section = document.getElementById(id);
      return !!(section && section.classList && section.classList.contains('xp-section-hidden'));
    }
    // revealSection honours an explicit click on a destination the layer hides.
    // Records the id so the next hiveExperienceApplySections keeps the section
    // (and its nav entry) visible for the rest of the session.
    function hiveExperienceRevealSection(id) {
      var section = document.getElementById(id);
      if (!section || !section.classList || !section.classList.contains('xp-section-hidden')) return false;
      _experienceRevealed[id] = true;
      section.classList.remove('xp-section-hidden');
      var nav = document.querySelector('.oc-nav-item[data-section="' + id + '"]');
      if (nav && nav.classList) nav.classList.remove('xp-nav-hidden');
      return true;
    }
    function hiveExperienceApplyCollapsed(layer, level, tier, hiveID) {
      if (!layer || !Array.isArray(layer.collapsedSections)) return;
      var fingerprint = level + ':' + tier;
      var key = hiveExperienceKey('experience.applied', hiveID);
      if (hiveExperienceStorageGet(key) === fingerprint) return;
      if (typeof toggleSection === 'function') {
        layer.collapsedSections.forEach(function (id) {
          var section = document.getElementById(id);
          if (section) toggleSection(id, { collapsed: true, persist: false, animate: false });
        });
      }
      hiveExperienceStorageSet(key, fingerprint);
    }
    function hiveExperienceApplyClasses(level, tier) {
      var targets = [document.body, document.documentElement];
      targets.forEach(function (el) {
        if (!el || !el.classList) return;
        EXPERIENCE_LEVELS.forEach(function (n) { el.classList.remove('xp-l' + n); });
        EXPERIENCE_TIERS.forEach(function (name) { el.classList.remove('xp-tier-' + name); });
        el.classList.add('xp-l' + level);
        el.classList.add('xp-tier-' + tier);
        el.setAttribute('data-xp-level', String(level));
        el.setAttribute('data-xp-tier', tier);
      });
    }
    function hiveExperienceUpdateChrome(level, tier) {
      var group = document.getElementById('oc-xp-tier');
      if (!group) return;
      group.hidden = false;
      group.setAttribute('data-tier', tier);
      var buttons = group.querySelectorAll
        ? group.querySelectorAll('[data-xp-tier-option]')
        : document.querySelectorAll('[data-xp-tier-option]');
      for (var i = 0; i < buttons.length; i++) {
        var button = buttons[i];
        var optionTier = hiveExperienceNormalizeTier(button.getAttribute('data-xp-tier-option'));
        var selected = optionTier === tier;
        var label = hiveExperienceTierLabel(optionTier, level);
        button.textContent = label;
        // The cell ellipsizes when the popover is narrow; keep the tooltip on
        // the rendered label so "Full console" at L6 reads in full on hover.
        button.setAttribute('title', label);
        button.setAttribute('aria-checked', selected ? 'true' : 'false');
        button.setAttribute('tabindex', selected ? '0' : '-1');
        button.classList.toggle('xp-tier-option--selected', selected);
      }
    }
    // "New at L4" (RFC #22969 section 6): raising the ACMM level plays a
    // one-time reveal - a toast naming the new level and a brief highlight on
    // the sections the rise made visible. A first visit records the level
    // quietly (no fanfare for a level the viewer never saw lower), and a drop
    // stores quietly too. The reveal fires once per rise per hive.
    function hiveExperienceNewlyVisible(previousLevel, level, tier) {
      var fresh = hiveExperienceResolve(level, tier);
      var old = hiveExperienceResolve(previousLevel, tier);
      if (!fresh || !old) return [];
      return (fresh.visibleSections || []).filter(function (id) {
        return (old.visibleSections || []).indexOf(id) < 0;
      });
    }
    function hiveExperienceNoteLevel(level, tier, layer, hiveID) {
      var key = hiveExperienceKey('experience.level', hiveID);
      var stored = hiveExperienceStorageGet(key);
      var previous = stored === null || stored === undefined ? NaN : parseInt(stored, 10);
      if (isNaN(previous)) {
        hiveExperienceStorageSet(key, String(level));
        return;
      }
      if (level > previous) {
        var newly = layer ? hiveExperienceNewlyVisible(previous, level, tier) : [];
        if (typeof showToast === 'function') {
          showToast('New at L' + level + (newly.length ? ': ' + newly.length +
            (newly.length === 1 ? ' new section' : ' new sections') : ' now in view'), 'success');
        }
        var reduceMotion = typeof window.matchMedia === 'function' &&
          window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        if (!reduceMotion) {
          newly.forEach(function (id) {
            var el = document.getElementById(id) ||
              document.querySelector('[data-dashboard-section="' + id + '"]');
            if (el && el.classList) {
              el.classList.add('xp-levelup');
              setTimeout(function () { el.classList.remove('xp-levelup'); }, EXPERIENCE_LEVELUP_MS);
            }
          });
        }
      }
      if (level !== previous) hiveExperienceStorageSet(key, String(level));
    }
    // What the last status frame of the last visit resolved to. Until the
    // first frame of this visit arrives the page knows neither the hive nor
    // its level, and used to fall back to level 1 and the beginner view: on a
    // hive that takes half a minute to answer, an owner at level 6 looked at
    // a beginner page for that long (hivecommons/hive#27779). js/experience-boot.js
    // puts the same answer on the document before the first paint.
    function hiveExperienceRemembered() {
      var last = typeof hivePrefs !== 'undefined' ? hivePrefs.get(EXPERIENCE_LAST_KEY, null) : null;
      if (!last || typeof last !== 'object' || last.v !== EXPERIENCE_LAST_VERSION || !last.hiveId) return null;
      return { hiveId: String(last.hiveId), level: hiveExperienceClampLevel(last.level), tier: hiveExperienceNormalizeTier(last.tier) };
    }
    function hiveExperienceRemember(hiveID, level, tier) {
      if (!hiveID || typeof hivePrefs === 'undefined') return;
      var last = hivePrefs.get(EXPERIENCE_LAST_KEY, null);
      if (last && last.v === EXPERIENCE_LAST_VERSION && last.hiveId === hiveID && last.level === level && last.tier === tier) return;
      hivePrefs.set(EXPERIENCE_LAST_KEY, { v: EXPERIENCE_LAST_VERSION, hiveId: hiveID, level: level, tier: tier });
    }
    // Pure: the hive, level and tier to apply. A frame that names the hive
    // and its level is the truth; before one arrives, the last visit's
    // answer stands in. remembered is hiveExperienceRemembered()'s answer.
    function hiveExperienceResolveNow(source, remembered, tierOf) {
      var hiveID = hiveExperienceHiveID(source);
      var known = !!(hiveID && source && source.acmmLevel);
      if (!known && remembered) return { hiveID: remembered.hiveId, level: remembered.level, tier: tierOf(remembered.hiveId), known: false };
      return { hiveID: hiveID, level: hiveExperienceLevel(source), tier: tierOf(hiveID), known: known };
    }
    function hiveApplyExperienceLayer(status) {
      if (status) _experienceLastStatus = status;
      var source = _experienceLastStatus || window._lastStatus || {};
      var now = hiveExperienceResolveNow(source, hiveExperienceRemembered(), hiveExperiencePersistedTier);
      var level = now.level;
      var hiveID = now.hiveID;
      var tier = now.tier;
      if (now.known) { hiveExperienceRemember(hiveID, level, tier); hiveExperienceSyncTier(hiveID); }
      var layer = hiveExperienceResolve(level, tier);
      hiveExperienceApplyClasses(level, tier);
      hiveExperienceApplySections(layer, level);
      hiveExperienceApplyControls(level, tier, layer);
      hiveExperienceApplyCollapsed(layer, level, tier, hiveID);
      hiveExperienceUpdateChrome(level, tier);
      hiveExperienceNoteLevel(level, tier, layer, hiveID);
      var fingerprint = level + ':' + tier + ':' + (layer ? 'm' : 'f');
      if (fingerprint !== _experienceFingerprint) {
        _experienceFingerprint = fingerprint;
        if (typeof document.dispatchEvent === 'function' && typeof CustomEvent === 'function') {
          document.dispatchEvent(new CustomEvent('hive:experience-layer', { detail: { level: level, tier: tier, layer: layer } }));
        }
      }
      if (!layer) hiveExperienceLoadMatrix();
      if (typeof navMenuSync === 'function') navMenuSync();
      return layer;
    }
    // The first-run pass sets where a new browser starts. It is not a choice:
    // one the account made stands, and nothing is saved with the account.
    function hiveExperienceStartTier(tier, status) {
      if (_experienceAccountTier || _experienceTierSaving) return;
      hiveExperienceStorageSet(hiveExperienceKey('experience.tier', hiveExperienceHiveID(status)), hiveExperienceNormalizeTier(tier));
      hiveApplyExperienceLayer(status);
    }
    function hiveExperienceSetTier(tier, status) {
      var normalized = hiveExperienceNormalizeTier(tier);
      var hiveID = hiveExperienceHiveID(status || _experienceLastStatus);
      hiveExperienceStorageSet(hiveExperienceKey('experience.tier', hiveID), normalized);
      if (_experienceHasAccount) hiveExperienceSaveTier(normalized, hiveID);
      else hiveExperienceStorageSet(hiveExperienceKey('experience.tierUnsaved', hiveID), '1');
      if (status) _experienceLastStatus = status;
      hiveApplyExperienceLayer(_experienceLastStatus);
      return normalized;
    }
    // The segmented View control picks a tier directly through the same
    // persistence path a cycle used, then confirms with the same toast.
    function hiveExperienceSetTierFromControl(tier) {
      var source = _experienceLastStatus || window._lastStatus || {};
      var normalized = hiveExperienceSetTier(tier, source);
      var level = hiveExperienceLevel(source);
      if (typeof showToast === 'function') {
        showToast('View: ' + hiveExperienceTierLabel(normalized, level), 'info');
      }
      return normalized;
    }
    // Arrow keys follow the ARIA radio pattern: move to the neighbour or an
    // end option, select it and move focus with it. Tab reaches the group.
    function hiveExperienceTierKeydown(event) {
      if (!event || !event.target || typeof event.target.getAttribute !== 'function') return;
      if (!event.target.getAttribute('data-xp-tier-option')) return;
      var buttons = document.querySelectorAll('[data-xp-tier-option]');
      if (!buttons.length) return;
      var current = -1;
      for (var i = 0; i < buttons.length; i++) {
        if (buttons[i] === event.target) { current = i; break; }
      }
      if (current < 0) return;
      var next = current;
      if (event.key === 'ArrowRight' || event.key === 'ArrowDown') next = (current + 1) % buttons.length;
      else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') next = (current - 1 + buttons.length) % buttons.length;
      else if (event.key === 'Home') next = 0;
      else if (event.key === 'End') next = buttons.length - 1;
      else return;
      if (typeof event.preventDefault === 'function') event.preventDefault();
      var tier = buttons[next].getAttribute('data-xp-tier-option');
      if (tier) hiveExperienceSetTierFromControl(tier);
      if (typeof buttons[next].focus === 'function') buttons[next].focus({ preventScroll: true });
    }
    document.addEventListener('keydown', hiveExperienceTierKeydown);
    document.addEventListener('DOMContentLoaded', function () {
      hiveExperienceLoadMatrix();
      hiveExperienceLoadAccountTier();
    });
    document.addEventListener('visibilitychange', function () {
      if (document.hidden) return;
      if (_experienceTierSaveFailed) hiveExperienceSaveTier(_experienceTierSaving, hiveExperienceHiveID(null));
      else if (!_experienceTierSaving) hiveExperienceLoadAccountTier();
    });
    // The tier class this page starts from is applied before any markup is
    // parsed, beside the skins pre-paint step (js/experience-boot.js); the
    // first status frame re-resolves it here together with the level.
