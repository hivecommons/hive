    // ── Activity Monitor reload place ───────────────────────────────────
    // A reload returns to the row the reader was on (hivecommons/hive#27352).
    // Safari reloads a tab by itself when it uses a lot of memory, and the
    // browser's own scroll restoration cannot help here: it runs while the
    // list is still a skeleton, so WebKit lands at the top of the page and
    // Chromium at the end of the short document.
    //
    // While a tracker row is on screen, the view pin's candidates (row key,
    // owner/repo/kind#number, and offset from the top of the viewport, best
    // first) are kept in sessionStorage. They are written while the page is
    // open, not only when it closes, because a tab the browser kills gets no
    // pagehide. After the reload the first of them the tracker draws is put
    // back at its offset, and held there while the rest of the page loads;
    // then the view pin has it. When none of them is drawn on the page the
    // reload lands on, the page goes to the head of the monitor; other
    // pages are not searched. The reader's first own input ends all of it.
    const HAM_RELOAD_PLACE_KEY = 'hive.tracker.place';
    const HAM_RELOAD_PLACE_SAVE_DELAY_MS = 250;
    // The list also changes under a reader who does not scroll.
    const HAM_RELOAD_PLACE_SAVE_EVERY_MS = 5000;
    // How long the row is held after the first live payload is drawn: the
    // sections above the monitor fill in over the first seconds.
    const HAM_RELOAD_PLACE_SETTLE_MS = 3000;
    // Give up when no live payload has arrived after this long.
    const HAM_RELOAD_PLACE_WAIT_MS = 30000;
    // Both are counted in drawn frames, each worth at most this much, so a
    // tab that reloads in the background still restores when it is shown.
    const HAM_RELOAD_PLACE_FRAME_MAX_MS = 100;
    const HAM_RELOAD_PLACE_INPUTS = ['wheel', 'touchstart', 'mousedown', 'keydown'];
    let _hamReloadPlace = null;
    let _hamReloadPlacePending = false;
    let _hamReloadPlaceClock = { last: 0, waited: 0, held: 0 };
    let _hamReloadPlaceSaveTimer = 0;
    let _hamReloadPlaceSaved = '';

    // Pure: the stored place, or null when it is missing, malformed or was
    // written for another address (a deep link opened in the same tab says
    // where to go itself).
    function hamReloadPlaceParse(text, url) {
      let p = null;
      try { p = JSON.parse(text || 'null'); } catch (e) { return null; }
      if (!p || typeof p !== 'object' || p.url !== url || !Array.isArray(p.rows)) return null;
      const rows = p.rows.filter(r => r && typeof r.key === 'string' && r.key && Number.isFinite(r.top)).map(r => ({ key: r.key, top: r.top }));
      return rows.length ? { url, page: Math.max(1, Math.floor(Number(p.page)) || 1), rows } : null;
    }
    // Pure: what to store for a view pin, or '' when no tracker row is being
    // read. Offsets are brought up to date with what the window scrolled
    // since the pin was measured.
    function hamReloadPlaceText(pin, scrollY, page, url) {
      if (!pin || !pin.cands || !pin.cands.length || !(scrollY > 0)) return '';
      const off = scrollY - pin.scrollY;
      return JSON.stringify({ url, page: Number(page) || 1, rows: pin.cands.map(c => ({ key: c.key, top: Math.round((c.top - off) * 10) / 10 })) });
    }

    // Only while a place is stored is the browser's restoration switched off;
    // the setting belongs to the history entry, so it is already in force
    // when the reload starts. Everywhere else the browser keeps doing it.
    function hamReloadPlaceBrowser(mode) {
      try { if ('scrollRestoration' in history && history.scrollRestoration !== mode) history.scrollRestoration = mode; } catch (e) { /* not allowed here */ }
    }
    function hamReloadPlaceSave() {
      if (_hamReloadPlaceSaveTimer) { clearTimeout(_hamReloadPlaceSaveTimer); _hamReloadPlaceSaveTimer = 0; }
      // Still on the way back to the stored place: do not write over it.
      if (_hamReloadPlacePending) return;
      const text = hamReloadPlaceText(hamViewPinCurrent(), window.scrollY, _stageTrackerFilter.page, window.location.href);
      if (text === _hamReloadPlaceSaved) return;
      try {
        if (text) sessionStorage.setItem(HAM_RELOAD_PLACE_KEY, text); else sessionStorage.removeItem(HAM_RELOAD_PLACE_KEY);
        _hamReloadPlaceSaved = text;
        hamReloadPlaceBrowser(text ? 'manual' : 'auto');
      } catch (e) { /* private mode / quota */ }
    }
    function hamReloadPlaceQueueSave() {
      if (!_hamReloadPlaceSaveTimer) _hamReloadPlaceSaveTimer = setTimeout(hamReloadPlaceSave, HAM_RELOAD_PLACE_SAVE_DELAY_MS);
    }

    // True when this load goes back to a row: the first status frame's
    // scroll to the section or agent in the address (refresh.js) stands down.
    function hamReloadPlaceOwns() { return !!_hamReloadPlace; }
    // The page number is not part of the saved filter, so the row's page is
    // put back here, once, after the first load read the filter.
    function hamReloadPlacePage() {
      if (_hamReloadPlacePending) _stageTrackerFilter.page = _hamReloadPlace.page;
    }
    // ... and again on every frame while the restore is pending: a render
    // that runs before the stars or the viewer login arrived matches
    // nothing and clamps the page number back to 1 (renderStageTracker
    // writes the clamped filter back), which would lose the stored page.

    // Put the first stored row that is drawn at its offset. False when none is.
    function hamReloadPlaceApply() {
      const panel = hamViewPinPanel();
      const hit = panel ? hamViewPinDelta(_hamReloadPlace.rows, key => hamViewPinRowTop(panel, key), 0) : null;
      if (!hit) return false;
      if (Math.abs(hit.delta) >= 1) {
        window.scrollBy({ top: hit.delta, left: 0, behavior: 'instant' });
        // The pin measures afresh, or it would hold the rows where they were.
        hamViewPinCapture();
      }
      return true;
    }
    function hamReloadPlaceEnd() {
      if (!_hamReloadPlacePending) return;
      _hamReloadPlacePending = false;
      HAM_RELOAD_PLACE_INPUTS.forEach(t => window.removeEventListener(t, hamReloadPlaceEnd, true));
      hamReloadPlaceQueueSave();
    }
    function hamReloadPlaceFrame() {
      if (!_hamReloadPlacePending) return;
      if (_hamReloadPlace) _stageTrackerFilter.page = _hamReloadPlace.page;
      const c = _hamReloadPlaceClock, now = performance.now();
      const spent = c.last ? Math.min(HAM_RELOAD_PLACE_FRAME_MAX_MS, now - c.last) : 0;
      c.last = now;
      // Rows drawn from the cached payload count as soon as they are there;
      // only a live payload with a row list can say that a row is gone: one
      // that answers 'initializing', or without an items array, still draws
      // the skeleton and proves nothing (renderStageTracker).
      const payload = typeof _stageTracker !== 'undefined' ? _stageTracker : null;
      const live = !!_stageTrackerSig && !!payload && payload.status !== 'initializing' && Array.isArray(payload.items);
      if (live) c.held += spent; else c.waited += spent;
      const found = hamReloadPlaceApply();
      // The first status frame's navigation still suspends the pin.
      const navigating = typeof _hashScrollPending !== 'undefined' && _hashScrollPending;
      if (c.held >= HAM_RELOAD_PLACE_SETTLE_MS && !navigating) {
        hamReloadPlaceEnd();
        if (!found) { _hamReloadPlace = null; ocScrollSectionIntoView('activity-monitor-section'); }
        return;
      }
      if (c.waited >= HAM_RELOAD_PLACE_WAIT_MS) { hamReloadPlaceEnd(); return; }
      requestAnimationFrame(hamReloadPlaceFrame);
    }

    function initHamReloadPlace() {
      // A kiosk is a broadcast surface that nobody scrolls.
      if (window.HIVE_KIOSK) return;
      let text = '';
      try { text = sessionStorage.getItem(HAM_RELOAD_PLACE_KEY) || ''; } catch (e) { /* storage denied */ }
      _hamReloadPlace = hamReloadPlaceParse(text, window.location.href);
      _hamReloadPlaceSaved = text;
      hamReloadPlaceBrowser(_hamReloadPlace ? 'manual' : 'auto');
      if (_hamReloadPlace) {
        _hamReloadPlacePending = true;
        HAM_RELOAD_PLACE_INPUTS.forEach(t => window.addEventListener(t, hamReloadPlaceEnd, { capture: true, passive: true }));
        requestAnimationFrame(hamReloadPlaceFrame);
      }
      window.addEventListener('scroll', hamReloadPlaceQueueSave, { passive: true });
      window.addEventListener('pagehide', hamReloadPlaceSave);
      document.addEventListener('visibilitychange', function() { if (document.hidden) hamReloadPlaceSave(); });
      dashboardSetInterval('tracker-reload-place', hamReloadPlaceSave, HAM_RELOAD_PLACE_SAVE_EVERY_MS);
    }

    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initHamReloadPlace);
      else queueMicrotask(initHamReloadPlace);
    }
