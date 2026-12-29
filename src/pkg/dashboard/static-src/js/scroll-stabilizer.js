    // ── Scroll stabilizer ──────────────────────────────────────────────
    // render() pins the reader's section across its own repaint, but the
    // page has many other repaint paths (SSE panel updates, lazy section
    // loads, sparkline replays, pane polls) and each of them can change the
    // height of content above the viewport, dragging what the reader is
    // looking at up or down. Browser-native scroll anchoring does not help
    // here: it gives up whenever the anchor node itself is replaced, which
    // is exactly what an innerHTML rerender does.
    //
    // This keeps one live anchor (same shape as captureScrollAnchor: the
    // topmost visible section, or the first visible agent card by key) and
    // re-applies it from a ResizeObserver. ResizeObserver callbacks run
    // after layout and before paint, so the correction lands in the same
    // frame as the shift and the reader never sees the page move. Because
    // the correction is delta-based against a persistent node, it composes
    // with native anchoring instead of double-counting it.
    const SCROLL_STABILIZER_MIN_DELTA_PX = 1;
    // A phone's address bar hides and shows while the reader scrolls, firing a
    // burst of viewport resizes between the anchor's capture and its rAF. A
    // correction measured against a rect from the previous viewport height is
    // stale and lands the reader in the wrong place. Ignore corrections until
    // the viewport has been quiet for this long, then re-baseline.
    const SCROLL_STABILIZER_RESIZE_QUIET_MS = 120;
    let _ssAnchor = null;
    let _ssCaptureQueued = false;
    let _ssSelfScroll = false;
    let _ssObserver = null;
    let _ssDomObserver = null;
    let _ssResizeQuietUntil = 0;

    function _ssSuppressed() {
      // A hash/sidebar navigation is settling: ocSettleScroll owns the
      // scroll until it is done, and we must not fight it.
      if (typeof _hashScrollPending !== 'undefined' && _hashScrollPending) return true;
      if (typeof _ocScrollSettleCancel !== 'undefined' && _ocScrollSettleCancel) return true;
      // A reload place is being put back (tracker-reload-place.js): it holds
      // the window where the reader was until the page is populated or they
      // scroll.
      if (typeof hamReloadPlacePending === 'function' && hamReloadPlacePending()) return true;
      return false;
    }

    // The window scrolls in whole pixels and a shift is a fraction: what a
    // correction could not reach is owed to the next one instead of being
    // forgotten. Measured in WebKit: a 44.4px banner appearing and going
    // again was corrected by +44 and -45, one pixel of creep per banner,
    // always the same way (hivecommons/hive#27640).
    let _ssOwedPx = 0;
    // Where the reader left the window. The page itself can lose it: a
    // re-render that makes the page short for a moment pulls the window back
    // to its end, and WebKit resets it to 0 while a large part of the page is
    // redrawn. render() and the queued section renders put that right
    // themselves (restoreScrollAnchor), but a tracker update (an event, the
    // result of a row action, with its toast) draws outside both. With the
    // monitor in its own box its row pin no longer looks after the window
    // either, and here a window at 0 was taken for a reader at the top: the
    // page stayed there (hivecommons/hive#27798). So it is undone here,
    // whenever it happens. Everything else that scrolls the window is left
    // alone: the browser's own find, a scrollbar or an assistive tool sends
    // no input to the page, and may be the reader.
    const SCROLL_STABILIZER_REST_MS = 250;
    const SCROLL_STABILIZER_REDRAW_MS = 1000;
    let _ssRest = { y: 0, page: 0, at: -Infinity };
    let _ssRedrawnAt = -Infinity;
    // Pure: true when the window going from `rest` to y is the page's doing.
    // rest is { y, page, at }: the position it stood at, the page's height
    // then, and when it last scrolled; now is { y, maxY, view, page, time, redrawn }.
    // It was at rest and jumped to 0 while the page was being redrawn, or it
    // sits at the end of a page that got shorter.
    // One jump of more than a screen counts without the rest: scrolling comes
    // in smaller steps, and the reader's own long jumps are ruled out before.
    function _ssIsReset(rest, now) {
      if (!(rest.y > 0) || now.y >= rest.y - 1) return false;
      if (now.time - rest.at < SCROLL_STABILIZER_REST_MS && rest.y - now.y <= now.view) return false;
      if (now.y <= 0 && now.time - now.redrawn <= SCROLL_STABILIZER_REDRAW_MS) return true;
      return now.page < rest.page && now.y >= now.maxY - 1;
    }
    function _ssPage() { const d = typeof document !== 'undefined' ? document.documentElement : null; return d ? d.scrollHeight : 0; }
    // Put the window back after such a reset, on the section the reader was
    // in when it is still drawn. True when it was one: a page that is still
    // too short is owed the rest, which the next size change pays.
    function _ssUndoReset() {
      if (typeof sectionSizeOn !== 'function' || !sectionSizeOn() || _ssSuppressed()) return false;
      if (typeof dashboardPlaceHolding === 'function' && dashboardPlaceHolding()) return false;
      const y = window.scrollY, page = _ssPage();
      if (typeof sectionReaderReached === 'function' && sectionReaderReached(_ssRest.y - y, window.innerHeight)) return false;
      if (!_ssIsReset(_ssRest, { y, page, maxY: page - window.innerHeight, view: window.innerHeight, time: performance.now(), redrawn: _ssRedrawnAt })) return false;
      const el = _ssAnchor && _ssAnchor.el;
      const want = el && el.isConnected && el.getClientRects().length ? y + el.getBoundingClientRect().top - _ssAnchor.top : _ssRest.y;
      window.scrollTo({ top: want, left: window.scrollX, behavior: 'instant' });
      if (window.scrollY !== y) _ssSelfScroll = true;
      return true;
    }
    function _ssNoteRest(scrolled) {
      _ssRest = { y: window.scrollY, page: _ssPage(), at: scrolled ? performance.now() : _ssRest.at };
    }
    function _ssCapture() {
      _ssCaptureQueued = false;
      if (_ssUndoReset()) return;
      _ssNoteRest(false);
      if (typeof captureScrollAnchor !== 'function') return;
      _ssAnchor = window.scrollY > 0 ? captureScrollAnchor() : null;
      if (_ssAnchor && _ssOwedPx && _ssAnchor.el) _ssAnchor.top -= _ssOwedPx;
    }

    function _ssQueueCapture() {
      if (_ssCaptureQueued) return;
      _ssCaptureQueued = true;
      requestAnimationFrame(_ssCapture);
    }

    // Returns the vertical delta the anchor has drifted by, or 0.
    function _ssDrift(anchor) {
      if (!anchor) return 0;
      // Fixed-size sections (js/section-size.js): rows, cards and blocks are
      // held inside their own section; only the section's box moves the page.
      if (typeof sectionSizeOn === 'function' && sectionSizeOn()) {
        return anchor.el && anchor.el.isConnected && anchor.el.getClientRects().length ? anchor.el.getBoundingClientRect().top - anchor.top : 0;
      }
      if (anchor.rowKey && anchor.el && anchor.el.isConnected) {
        const safeKey = (window.CSS && CSS.escape) ? CSS.escape(anchor.rowKey) : String(anchor.rowKey).replace(/["\\]/g, '\\$&');
        const row = anchor.el.querySelector(`.ham-row[data-ham-key="${safeKey}"]`);
        if (row && row.getClientRects().length) return row.getBoundingClientRect().top - anchor.rowTop;
      }
      if (anchor.cardKey && anchor.el && anchor.el.isConnected) {
        const safeKey = (window.CSS && CSS.escape) ? CSS.escape(anchor.cardKey) : String(anchor.cardKey).replace(/["\\]/g, '\\$&');
        const card = anchor.el.querySelector(`.agent-card[data-agent="${safeKey}"]`);
        if (card && card.getClientRects().length) return card.getBoundingClientRect().top - anchor.cardTop;
      }
      if (anchor.block && anchor.el && anchor.el.isConnected && typeof dashboardBlockFind === 'function') {
        const block = dashboardBlockFind(anchor.el, anchor.block);
        if (block) return block.getBoundingClientRect().top - anchor.block.top;
      }
      if (anchor.el && anchor.el.isConnected && anchor.el.getClientRects().length) {
        return anchor.el.getBoundingClientRect().top - anchor.top;
      }
      return 0;
    }

    function _ssCorrect() {
      // A tracker row is on screen: the view pin owns the correction (it also
      // follows the frames of a row collapsing out, which a resize callback
      // sees one frame late). This comes before the resize quiet window: the
      // pin's targets survive a viewport resize, and this callback is the
      // last one before the paint, so it is what catches a section sized in
      // viewport units re-flowing in the frame of the resize.
      // With fixed-size sections the pin holds the rows inside the monitor's
      // own box and this callback still looks after the page (a notice above
      // the sections moving every box).
      const sized = typeof sectionSizeOn === 'function' && sectionSizeOn();
      if (!sized) {
        if (typeof hamViewPinActive === 'function' && hamViewPinActive()) { hamViewPinKick(); _ssQueueCapture(); return; }
      } else if (typeof hamViewPinActive === 'function' && hamViewPinActive()) hamViewPinKick();
      // A reload is still on its way back to its stored place (js/page-place.js).
      // The hold puts the place back once per frame, from an animation frame,
      // which runs BEFORE that frame's layout: a banner that appears in the
      // notices slot after it was drawn 44px (114px for a release banner)
      // off, and put right in the next frame. This callback runs after the
      // layout and before the paint, so the place is put back here, in the
      // frame the shift happened in.
      if (typeof dashboardPlaceHolding === 'function' && dashboardPlaceHolding()) {
        if (typeof dashboardPlaceApply === 'function') dashboardPlaceApply();
        _ssQueueCapture();
        return;
      }
      if (typeof performance !== 'undefined' && performance.now() < _ssResizeQuietUntil) { _ssQueueCapture(); return; }
      if (typeof _ssUndoReset === 'function' && _ssUndoReset()) return;
      if (_ssSuppressed() || !_ssAnchor || window.scrollY <= 0) { _ssQueueCapture(); return; }
      const delta = _ssDrift(_ssAnchor);
      if (Math.abs(delta) >= SCROLL_STABILIZER_MIN_DELTA_PX) {
        const before = window.scrollY;
        _ssSelfScroll = true;
        window.scrollBy(0, delta);
        // Clamped at an edge: no scroll event will follow, so clear the flag.
        if (window.scrollY === before) _ssSelfScroll = false;
        // delta is measured against an anchor that already carries what was
        // owed, so what is left of it now is the whole of what is owed.
        const left = delta - (window.scrollY - before);
        _ssOwedPx = sized && Math.abs(left) < SCROLL_STABILIZER_MIN_DELTA_PX ? left : 0;
      }
      // Content may have changed which section is topmost; refresh the
      // anchor so the next shift is measured from where the reader is now.
      _ssQueueCapture();
    }

    // Fixed-size sections do not follow the viewport height (svh), so the
    // section the reader is in is a sound anchor across a resize: the resize
    // listener keeps it, and the ResizeObserver callback of the same frame
    // puts the section back. A narrower window re-flows the sections above
    // by as much as a thousand pixels (measured: 1,311).
    function _ssObserveSections() {
      if (!_ssObserver) return;
      const sections = document.querySelectorAll('[data-dashboard-section]');
      for (let i = 0; i < sections.length; i++) _ssObserver.observe(sections[i]);
    }

    function initScrollStabilizer() {
      if (_ssObserver || typeof ResizeObserver === 'undefined') return;
      _ssObserver = new ResizeObserver(_ssCorrect);
      _ssObserver.observe(document.documentElement);
      if (document.body) _ssObserver.observe(document.body);
      // The notices slot sits above every section: a banner appearing in it
      // moves all of them, and it is watched by itself so that is corrected in
      // the frame it happens in.
      const notices = document.getElementById('dash-notices');
      if (notices) _ssObserver.observe(notices);
      _ssObserveSections();
      // Sections that are rendered later (lazy panels) must be observed too;
      // observe() is idempotent so re-walking on any subtree change is safe.
      if (typeof MutationObserver !== 'undefined') {
        let walkQueued = false;
        _ssDomObserver = new MutationObserver(function() {
          _ssRedrawnAt = performance.now();
          if (walkQueued) return;
          walkQueued = true;
          requestAnimationFrame(function() { walkQueued = false; _ssObserveSections(); });
        });
        _ssDomObserver.observe(document.body || document.documentElement, { childList: true, subtree: true });
      }
      // The reader's own scrolling moves the anchor; our corrections do not.
      window.addEventListener('scroll', function() {
        if (_ssSelfScroll) { _ssSelfScroll = false; return; }
        if (_ssUndoReset()) return;
        _ssNoteRest(true);
        _ssOwedPx = 0;
        _ssQueueCapture();
      }, { passive: true });
      // A viewport resize changes every rect; re-measure instead of correcting.
      // The quiet window also absorbs the address bar's slide, which fires a
      // rapid series of resizes on a real phone.
      window.addEventListener('resize', function() {
        // Fixed-size sections keep their anchor (see above _ssObserveSections).
        if (typeof sectionSizeOn === 'function' && sectionSizeOn()) return;
        _ssAnchor = null;
        _ssResizeQuietUntil = (typeof performance !== 'undefined' ? performance.now() : Date.now()) + SCROLL_STABILIZER_RESIZE_QUIET_MS;
        _ssQueueCapture();
      }, { passive: true });
      _ssQueueCapture();
    }

    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', initScrollStabilizer);
    } else {
      // The main script is deferred, so readyState is 'interactive' here.
      // Defer to a microtask so every top-level declaration in the rest of the
      // concatenated script is initialized before this runs (TDZ guard).
      queueMicrotask(initScrollStabilizer);
    }
