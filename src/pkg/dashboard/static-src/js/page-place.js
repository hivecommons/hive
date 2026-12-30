    // ── Dashboard place: fixed-size sections ────────────────────────────
    // A reload for any reason (the browser's own when a tab uses a lot of
    // memory, a hive restart, a new version) comes back to where the reader
    // was (hivecommons/hive#27640; the Activity Monitor row part is #27352,
    // the place away from the monitor #27645). This is the place for a page
    // of fixed-size sections; tracker-reload-place.js keeps the pop-out and
    // display views, where the page still has no height before its data.
    //
    // The sections are boxes of a fixed height (js/section-boot.js), so the
    // page has its full height at the first paint and the stored position can
    // be put back at once, before any data has loaded. What is stored, in
    // sessionStorage, while the page is open (a tab the browser kills gets no
    // pagehide):
    //   - the window's scroll position, and which section is under the centre
    //     of the screen with where its top edge is: the notices above the
    //     sections differ from one load to the next (an upgrade banner, an
    //     error banner), so the section is what the window is put back on;
    //   - the scroll position inside every section, with the block at the
    //     top of what the reader saw there (its fingerprint, refresh.js);
    //   - the Activity Monitor rows on screen, best first, by item key with
    //     their offset from the top of the monitor, and the list page.
    // After the reload the place is HELD: it is applied again on every frame
    // while the page fills in (a hive that has just restarted serves nothing,
    // then part of its data, then all of it), and the monitor is aligned on
    // the stored row as soon as the tracker has drawn it. Only two things end
    // the hold: the reader's own input, or the page having all its data
    // (which a hive that is still starting does not report). A timer does
    // not. The reader's input ends it for good: nothing applies the place
    // over them again afterwards, however late the page's data arrives
    // (hivecommons/hive#27779: a wheel turn seventeen seconds after a load
    // was undone a second later, when the page finally had its data).
    const DASHBOARD_PLACE_KEY = 'hive.dashboard.place';
    const DASHBOARD_PLACE_VERSION = 1;
    const DASHBOARD_PLACE_SAVE_DELAY_MS = 250;
    // The page also changes under a reader who does not scroll.
    const DASHBOARD_PLACE_SAVE_EVERY_MS = 5000;
    const DASHBOARD_PLACE_MIN_DELTA_PX = 1;
    // The reader's own input: the first of these, at any time after the
    // load, ends the hold for good. The restore never fights the reader.
    const DASHBOARD_PLACE_INPUTS = ['wheel', 'touchstart', 'touchmove', 'pointerdown', 'mousedown', 'keydown'];
    const DASHBOARD_PLACE_MONITOR_ID = 'activity-monitor-section';
    let _dashboardPlace = null;
    let _dashboardPlaceHolding = false;
    let _dashboardPlaceSaveTimer = 0;
    let _dashboardPlaceSaved = '';
    // The hold ends by itself only when the page has all its data: until
    // then a section whose content is still short, or a page that is still
    // short, keeps being returned to its place as the content arrives. With
    // all the data in, what still cannot be reached is as far as it goes.
    let _dashboardPlacePopulated = false;
    // The scrolls the hold itself made putting the place back, as { t, top }:
    // a scroll event that lands on one of them is the page's own, not the
    // reader's. Cleared at the start of every apply, so it holds only the
    // writes of the last pass (scroll events fire between the applies,
    // before the next frame).
    let _dashboardPlaceSelfScrolls = [];

    // Pure: the address a place belongs to. A deep link opened in the same
    // tab is another address and says where to go itself.
    function dashboardPlaceAddress(loc) {
      return String(loc.pathname || '') + String(loc.search || '') + String(loc.hash || '');
    }
    // Pure: the stored place, or null when it is missing, malformed or was
    // written for another address.
    function dashboardPlaceParse(text, address) {
      let p = null;
      try { p = JSON.parse(text || 'null'); } catch (e) { return null; }
      if (!p || typeof p !== 'object' || p.v !== DASHBOARD_PLACE_VERSION || p.at !== address) return null;
      const y = Number(p.y);
      if (!Number.isFinite(y) || y < 0) return null;
      const sections = {};
      if (p.sections && typeof p.sections === 'object') {
        Object.keys(p.sections).forEach(function(id) {
          const v = p.sections[id], top = Number(v && v.top);
          if (!Number.isFinite(top) || !(top > 0)) return;
          const b = v.block;
          const block = b && typeof b.sel === 'string' && Number.isInteger(b.idx) && typeof b.print === 'string' ? { sel: b.sel, idx: b.idx, print: b.print } : null;
          sections[id] = { top, block, off: block && Number.isFinite(v.off) ? v.off : 0 };
        });
      }
      const rows = Array.isArray(p.rows) ? p.rows.filter(r => r && typeof r.key === 'string' && r.key && Number.isFinite(r.off)).map(r => ({ key: r.key, off: r.off })) : [];
      const anchor = p.anchor && typeof p.anchor.id === 'string' && p.anchor.id && Number.isFinite(p.anchor.top) ? { id: p.anchor.id, top: p.anchor.top } : null;
      return { at: address, y, anchor, sections, rows, page: Math.max(1, Math.floor(Number(p.page)) || 1) };
    }
    // Pure: what to store. rows are the view pin's candidates with their
    // offsets from the top of the monitor.
    // anchor is { id, top }: a section and the viewport y of its top edge.
    function dashboardPlaceText(address, y, sections, rows, page, anchor) {
      return JSON.stringify({ v: DASHBOARD_PLACE_VERSION, at: address, y: Math.round(Number(y) || 0), anchor: anchor || null, sections: sections || {}, rows: rows || [], page: Number(page) || 1 });
    }
    // Pure: the section a place is anchored on: the one under the centre of
    // the viewport, else the first one still on screen. boxes is the shown
    // sections in document order as { id, top, bottom } in viewport pixels.
    function dashboardPlaceAnchor(boxes, viewH) {
      const list = boxes || [], mid = viewH / 2;
      const hit = list.find(b => b.top <= mid && b.bottom > mid) || list.find(b => b.bottom > 0 && b.top < viewH);
      return hit ? { id: hit.id, top: Math.round(hit.top * 10) / 10 } : null;
    }
    // Pure: how far the monitor has to scroll to put the first stored row
    // that is drawn back at its offset, or null when none of them is drawn.
    // offOf(key) is the row's offset from the top of the monitor now.
    function dashboardPlaceRowDelta(rows, offOf) {
      for (const r of (rows || [])) {
        const off = offOf(r.key);
        if (off != null) return off - r.off;
      }
      return null;
    }

    function dashboardPlaceMonitor() {
      const sec = document.getElementById(DASHBOARD_PLACE_MONITOR_ID);
      return sec && typeof sectionScrollerOf === 'function' && sectionScrollerOf(sec) === sec ? sec : null;
    }
    function dashboardPlaceRows() {
      const sec = dashboardPlaceMonitor();
      const pin = typeof hamViewPinCurrent === 'function' ? hamViewPinCurrent() : null;
      if (!sec || !pin || !pin.cands || !pin.cands.length) return [];
      // In its own box the pin measures rows from the top of the box.
      const moved = hamViewPinScrollPos() - pin.scrollY;
      return pin.cands.map(c => ({ key: c.key, off: Math.round((c.top - moved) * 10) / 10 }));
    }
    function dashboardPlaceNow() {
      const sections = {};
      if (typeof sectionSizeIds === 'function') {
        sectionSizeIds().forEach(function(id) {
          const sec = document.getElementById(id);
          if (!sec || !(sec.scrollTop > 0) || sectionScrollerOf(sec) !== sec) return;
          // where the section is held (its block, when it has one), else where it is
          const held = typeof sectionAnchorOf === 'function' ? sectionAnchorOf(sec) : null;
          sections[id] = held && Math.abs(held.top - sec.scrollTop) < DASHBOARD_PLACE_MIN_DELTA_PX ? held : { top: Math.round(sec.scrollTop), block: null, off: 0 };
        });
      }
      const page = typeof _stageTrackerFilter !== 'undefined' && _stageTrackerFilter ? _stageTrackerFilter.page : 1;
      const boxes = [];
      if (typeof sectionSizeIds === 'function') {
        sectionSizeIds().forEach(function(id) {
          const sec = document.getElementById(id);
          if (!sec || !sec.getClientRects().length) return;
          const r = sec.getBoundingClientRect();
          boxes.push({ id, top: r.top, bottom: r.bottom });
        });
        // document order, not the order of the size table
        boxes.sort(function(a, b) { return a.top - b.top; });
      }
      return dashboardPlaceText(dashboardPlaceAddress(window.location), window.scrollY, sections, dashboardPlaceRows(), page, dashboardPlaceAnchor(boxes, window.innerHeight));
    }
    function dashboardPlaceSave() {
      if (_dashboardPlaceSaveTimer) { clearTimeout(_dashboardPlaceSaveTimer); _dashboardPlaceSaveTimer = 0; }
      // One section at a time keeps its own places (js/one-section.js) and
      // measures them on the screen: one stored here would be read by the long
      // page, which measures from the top of the box.
      if (typeof oneSectionOn === 'function' && oneSectionOn()) return;
      // Still on the way back to the stored place: do not write over it.
      if (_dashboardPlaceHolding) return;
      const text = dashboardPlaceNow();
      if (text === _dashboardPlaceSaved) return;
      if (hivePrefs.session.set(DASHBOARD_PLACE_KEY, text)) _dashboardPlaceSaved = text;
    }
    function dashboardPlaceQueueSave() {
      if (!_dashboardPlaceSaveTimer) _dashboardPlaceSaveTimer = setTimeout(dashboardPlaceSave, DASHBOARD_PLACE_SAVE_DELAY_MS);
    }

    // True when this load goes back to a stored place: the first status
    // frame's scroll to the section or agent in the address stands down.
    function dashboardPlaceOwns() { return !!_dashboardPlace; }
    // The section the reader was in, when a stored place owns this reload: it
    // is made the active one instead of the section in the address, which is
    // the last one clicked in the sidebar (#27645).
    function dashboardPlaceSection() { return _dashboardPlace && _dashboardPlace.anchor ? _dashboardPlace.anchor.id : ''; }
    // True while the place is still being held: the other anchors stand down.
    function dashboardPlaceHolding() { return _dashboardPlaceHolding; }
    // The page number is not part of the saved filter, so the row's page is
    // put back before the tracker's first render and on every frame of the
    // hold: a render that runs before the stars or the viewer login arrived
    // matches nothing and clamps the page number back to 1.
    function dashboardPlacePage() {
      if (_dashboardPlaceHolding && _dashboardPlace && _dashboardPlace.rows.length && typeof _stageTrackerFilter !== 'undefined' && _stageTrackerFilter) _stageTrackerFilter.page = _dashboardPlace.page;
    }

    // Put everything back where it was. Idempotent: it only writes a scroll
    // position that differs from the stored one. Returns true when all of it
    // is in place: the window, every section, and the monitor on its row
    // (or, when none of the stored rows is drawn, at its stored position).
    function dashboardPlaceApply() {
      const p = _dashboardPlace;
      if (!p) return true;
      _dashboardPlaceSelfScrolls = [];
      dashboardPlacePage();
      let placed = true;
      const monitor = dashboardPlaceMonitor();
      let rowDelta = null;
      if (monitor && p.rows.length && typeof hamViewPinPanel === 'function') {
        const panel = hamViewPinPanel();
        // The pin's own choice of row: a stored row that was re-sorted
        // while the page was away is set aside for one that stayed in order.
        const offOf = function(key) { return hamViewPinRowTop(panel, key); };
        const hit = panel && typeof hamViewPinDelta === 'function' ? hamViewPinDelta(p.rows.map(r => ({ key: r.key, top: r.off })), offOf, 0) : null;
        if (hit) rowDelta = hit.delta;
        else if (panel && typeof hamViewPinDelta !== 'function') rowDelta = dashboardPlaceRowDelta(p.rows, offOf);
      }
      Object.keys(p.sections).forEach(function(id) {
        // The stored row, once drawn, says where the monitor is.
        if (id === DASHBOARD_PLACE_MONITOR_ID && rowDelta != null) return;
        // Hidden by the viewer's level or skin: nothing to put back, and
        // waiting for it would hold the page for good.
        if (typeof ocSectionHiddenByView === 'function' && ocSectionHiddenByView(id)) return;
        const sec = document.getElementById(id);
        if (!sec || typeof sectionScrollerOf !== 'function' || sectionScrollerOf(sec) !== sec) { placed = false; return; }
        // On the stored block when it is drawn, else at the stored position;
        // the section keeps it through its own redraws from here.
        const there = typeof sectionAnchorRestore === 'function' ? sectionAnchorRestore(sec, p.sections[id]) : true;
        // Where the restore left it is what its own scroll event reports.
        dashboardPlaceNoteScroll(sec, sec.scrollTop);
        // Short of it with all the data in: the content is shorter than it
        // was, this is as far as it goes.
        const atEnd = _dashboardPlacePopulated && sec.scrollTop >= sec.scrollHeight - sec.clientHeight - DASHBOARD_PLACE_MIN_DELTA_PX;
        if (!there && !atEnd) placed = false;
      });
      // The window: on the anchor section when it is drawn, else at the
      // stored position.
      const owed = function() {
        const a = p.anchor ? document.getElementById(p.anchor.id) : null;
        return a && a.getClientRects().length ? a.getBoundingClientRect().top - p.anchor.top : p.y - window.scrollY;
      };
      let delta = owed();
      if (Math.abs(delta) >= DASHBOARD_PLACE_MIN_DELTA_PX) { window.scrollTo({ top: window.scrollY + delta, left: 0, behavior: 'instant' }); delta = owed(); }
      // The viewport's scroll event reports the document as its target.
      dashboardPlaceNoteScroll(document, window.scrollY);
      if (Math.abs(delta) >= DASHBOARD_PLACE_MIN_DELTA_PX && !_dashboardPlacePopulated) placed = false;
      if (monitor && rowDelta != null && Math.abs(rowDelta) >= DASHBOARD_PLACE_MIN_DELTA_PX) {
        const before = monitor.scrollTop;
        monitor.scrollTop = before + rowDelta;
        dashboardPlaceNoteScroll(monitor, monitor.scrollTop);
        if (Math.abs(monitor.scrollTop - before - rowDelta) >= DASHBOARD_PLACE_MIN_DELTA_PX && !_dashboardPlacePopulated) placed = false;
        // The pin measures afresh, or it would hold the rows where they were.
        if (typeof hamViewPinCapture === 'function') hamViewPinCapture();
      }
      return placed;
    }
    // Note a scroll position the hold itself is writing, so the scroll event
    // it produces is not taken for the reader's (see
    // dashboardPlaceScrollInput).
    function dashboardPlaceNoteScroll(target, top) {
      if (target && Number.isFinite(top)) _dashboardPlaceSelfScrolls.push({ t: target, top: top });
    }
    function dashboardPlaceEnd() {
      if (!_dashboardPlaceHolding) return;
      _dashboardPlaceHolding = false;
      DASHBOARD_PLACE_INPUTS.forEach(t => window.removeEventListener(t, dashboardPlaceEnd, true));
      window.removeEventListener('scroll', dashboardPlaceScrollInput, true);
      dashboardPlaceQueueSave();
    }
    // A scroll the hold did not make is the reader's: a scrollbar drag sends
    // no wheel, touch or mouse event to the page at all, so the scroll
    // itself is the only signal (hivecommons/hive#27779: a scroll to the top
    // ten seconds after a load was pulled back within a third of a second).
    // Not the reader: a scroll that lands on a position the hold itself just
    // wrote (the notes above), the browser pulling the position back to the
    // end of a page or a box that is still short, a section emptied for a
    // moment by its own redraw (it comes back at its top), and the view
    // pin's own correction. A drag to an edge passes through the positions
    // before it, so leaving the edges out never hides a drag.
    function dashboardPlaceScrollInput(ev) {
      if (!_dashboardPlaceHolding) return;
      const t = ev && ev.target;
      if (!t || t === window) return;
      const view = t === document || t === document.documentElement;
      // The viewport's scroll is noted against the document, whatever of the
      // two the browser reports as its target.
      const self = view ? document : t;
      const top = view ? window.scrollY : (typeof t.scrollTop === 'number' ? t.scrollTop : 0);
      for (const s of _dashboardPlaceSelfScrolls) {
        if (s.t === self && Math.abs(s.top - top) < DASHBOARD_PLACE_MIN_DELTA_PX) return;
      }
      if (typeof hamViewPinSelfScrolling === 'function' && hamViewPinSelfScrolling()) return;
      const atEdge = function(max) { return Math.abs(top - max) < DASHBOARD_PLACE_MIN_DELTA_PX; };
      if (view) {
        const doc = document.documentElement;
        const max = doc && Number.isFinite(doc.scrollHeight) && Number.isFinite(window.innerHeight) ? Math.max(0, doc.scrollHeight - window.innerHeight) : null;
        if (max != null && atEdge(max)) return;
      } else {
        if (top <= 0) return;
        const max = Number.isFinite(t.scrollHeight) && Number.isFinite(t.clientHeight) ? Math.max(0, t.scrollHeight - t.clientHeight) : null;
        if (max != null && atEdge(max)) return;
      }
      dashboardPlaceEnd();
    }
    function dashboardPlaceFrame() {
      if (!_dashboardPlaceHolding) return;
      const placed = dashboardPlaceApply();
      if (placed && _dashboardPlacePopulated) { dashboardPlaceEnd(); return; }
      requestAnimationFrame(dashboardPlaceFrame);
    }

    function initDashboardPlace() {
      // A kiosk is a broadcast surface that nobody scrolls; without fixed-size
      // sections the page has no height to return to before its data.
      if (window.HIVE_KIOSK || typeof sectionSizeOn !== 'function' || !sectionSizeOn()) return;
      // One section at a time keeps a place per section (js/one-section.js).
      if (typeof oneSectionOn === 'function' && oneSectionOn()) return;
      const text = hivePrefs.session.text(DASHBOARD_PLACE_KEY);
      _dashboardPlace = dashboardPlaceParse(text, dashboardPlaceAddress(window.location));
      _dashboardPlaceSaved = text;
      // The browser's own restoration runs against whatever height the page
      // has at that moment, and competes with this one.
      try { if ('scrollRestoration' in history) history.scrollRestoration = 'manual'; } catch (e) { /* not allowed here */ }
      if (_dashboardPlace) {
        _dashboardPlaceHolding = true;
        DASHBOARD_PLACE_INPUTS.forEach(t => window.addEventListener(t, dashboardPlaceEnd, { capture: true, passive: true }));
        window.addEventListener('scroll', dashboardPlaceScrollInput, { capture: true, passive: true });
        dashboardPlaceApply();
        requestAnimationFrame(dashboardPlaceFrame);
        // Everything is loaded and drawn: one last time, then the reader's
        // place is theirs again (unless something is still not in place; the
        // frames go on then). Runs without a frame, so a tab that reloaded
        // in the background is in place when it is shown.
        // Only while the hold is still on: once the reader has scrolled, the
        // page having its data is no reason to take them back (measured live:
        // a wheel-up at 17.1 s was undone at 18.3 s, when the data was in).
        dashboardWhenPopulated(function() { _dashboardPlacePopulated = true; if (_dashboardPlaceHolding && dashboardPlaceApply()) dashboardPlaceEnd(); });
      }
      window.addEventListener('scroll', dashboardPlaceQueueSave, { passive: true });
      document.addEventListener('scroll', dashboardPlaceQueueSave, { capture: true, passive: true });
      window.addEventListener('pagehide', dashboardPlaceSave);
      // Back to a page the browser kept frozen: its own restoration is off, so
      // the place is put back by hand (#27645).
      window.addEventListener('pageshow', function(e) {
        if (!e.persisted || _dashboardPlaceHolding) return;
        const kept = dashboardPlaceParse(hivePrefs.session.text(DASHBOARD_PLACE_KEY), dashboardPlaceAddress(window.location));
        if (!kept) return;
        _dashboardPlace = kept;
        dashboardPlaceApply();
      });
      document.addEventListener('visibilitychange', function() { if (document.hidden) dashboardPlaceSave(); });
      dashboardSetInterval('dashboard-place', dashboardPlaceSave, DASHBOARD_PLACE_SAVE_EVERY_MS);
    }

    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initDashboardPlace);
      else queueMicrotask(initDashboardPlace);
    }
