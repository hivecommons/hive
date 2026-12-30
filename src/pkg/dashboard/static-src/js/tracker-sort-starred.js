    /* ---- Starred rows first ------------------------------------------------
       Whatever the Sort menu says, the rows this viewer starred (_hamStars,
       the set the star buttons toggle) lead the list, in the chosen order.
       A row on hold is lifted like any other (hivecommons/hive#28425).
       Only stars lift a row: the priority chip's other reasons are the hive's
       hand-out order, not the viewer's. */
    // Pure: the names of the groups a row is drawn in, so a group moves as a
    // whole: its merge train and the issues that share one pull request, also
    // when a filter hides the issue that pull request is drawn under. Any
    // other grouping of rows adds its own name here.
    function stageTrackerStarGroups(rows, data, stages) {
      const trains = stageTrackerProgressTrains(rows, data, stages);
      const parentOf = stageTrackerSharedPRGroups(rows, stages).parentOf;
      const prGroups = typeof stageTrackerPRGroups === 'function' ? stageTrackerPRGroups(data.items) : new Map();
      return item => {
        const key = stageTrackerItemKey(item), train = trains.get(key), group = prGroups.get(key);
        return ['shared:' + (parentOf[key] || key)].concat(train ? ['train:' + train.key] : [], group ? ['pr-group:' + group.key] : []);
      };
    }
    // Pure: the rows a star lifts: every starred one, on hold or not, and
    // everything grouped with it. A row is starred when anything drawn on it is
    // (stageTrackerRowSet).
    function stageTrackerStarredRows(rows, data, kind, stages, stars) {
      if (!stars || !stars.size) return new Set();
      const starred = new Set(stageTrackerRowSet(data.items, kind).filter(r => r.members.some(m => stageTrackerItemStarred(m, stars))).map(r => stageTrackerItemKey(r.item)));
      const top = new Set(rows.filter(it => starred.has(stageTrackerItemKey(it))));
      if (!top.size) return top;
      const groupsOf = stageTrackerStarGroups(rows, data, stages);
      const lit = new Set();
      // Groups can share a row, so go on until nothing more joins.
      for (let before = -1; before !== top.size;) {
        before = top.size;
        top.forEach(it => groupsOf(it).forEach(g => lit.add(g)));
        rows.forEach(it => { if (groupsOf(it).some(g => lit.has(g))) top.add(it); });
      }
      return top;
    }
    // Pure: the rows with those first; both parts keep their order, so a held
    // row is still last among the starred ones where the sort puts holds last.
    function stageTrackerStarredFirst(rows, data, kind, stages, stars) {
      const top = stageTrackerStarredRows(rows, data, kind, stages, stars);
      return top.size ? rows.filter(it => top.has(it)).concat(rows.filter(it => !top.has(it))) : rows;
    }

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
    function hamStarShow(key) {
      const f = _stageTrackerFilter;
      // Ungrouped the row is on page 1; grouped it leads its group.
      for (let page = 1; !hamStarButton(key); page++) {
        f.page = page;
        renderStageTracker();
        if (_stageTrackerFilter.page !== page) break;
      }
      const btn = hamStarButton(key);
      if (!btn) return;
      hamViewPinFree();
      btn.closest('.ham-row').scrollIntoView({ block: 'center' });
      btn.focus({ preventScroll: true });
    }
    function hamStarTellMoved(key) {
      if (hamStarOnScreen(key)) return;
      showToast(key + ' moved to the top.', 'info', { actionLabel: 'Show', onAction: () => hamStarShow(key) });
    }
