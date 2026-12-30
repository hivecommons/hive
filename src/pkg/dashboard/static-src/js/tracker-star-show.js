    /* ---- Where a starred row went (hivecommons/hive#28425) -------------------
       The list keeps the reader's place while rows move (tracker-view-pin.js),
       so a row starred further down leaves the screen for the top, or for
       another page. A toast says so and offers the way there. */
    function hamStarButton(key) {
      return Array.from(document.querySelectorAll('.ham-row:not(.ham-leaving) [data-ham-star-key]')).find(b => b.getAttribute('data-ham-star-key') === key) || null;
    }
    function hamStarOnScreen(key) {
      const btn = hamStarButton(key), row = btn && btn.closest('.ham-row');
      if (!row) return false;
      const r = row.getBoundingClientRect(), view = hamViewPinView(), origin = hamViewPinOrigin();
      return r.bottom - origin > view.top && r.top - origin < view.bottom;
    }
    // Go to the starred row: ungrouped it is on page 1, grouped it leads its
    // group, which can be on any page. Every page change puts a new filter
    // object in _stageTrackerFilter, so it is read again each time. There are
    // never more pages than items, so the search ends even when nothing draws.
    const HAM_STAR_SECTION = 'activity-monitor-section';
    function hamStarShow(key) {
      // The reader may have opened another section since the toast appeared:
      // a list that is not on screen is not drawn.
      const away = () => typeof oneSectionAway === 'function' && oneSectionAway(HAM_STAR_SECTION);
      if (away()) ocNavigate(HAM_STAR_SECTION);
      if (away()) return;
      const from = _stageTrackerFilter.page, most = ((_stageTracker && _stageTracker.items) || []).length;
      for (let page = 1; page <= most && !hamStarButton(key); page++) {
        hamFilter('page', page);
        if (_stageTrackerFilter.page !== page) break; // past the last page
      }
      const btn = hamStarButton(key);
      if (!btn) {
        if (_stageTrackerFilter.page !== from) hamFilter('page', from);
        showToast(key + ' is not in the list shown now.', 'info');
        return;
      }
      hamViewPinFree();
      btn.closest('.ham-row').scrollIntoView({ block: 'center' });
      btn.focus({ preventScroll: true });
    }
    function hamStarTellMoved(key) {
      if (hamStarOnScreen(key)) return;
      const where = _stageTrackerGroup === STAGE_TRACKER_GROUP_DEFAULT ? 'the top.' : 'the top of its group.';
      showToast(key + ' moved to ' + where, 'info', { actionLabel: 'Show', onAction: () => hamStarShow(key) });
    }
