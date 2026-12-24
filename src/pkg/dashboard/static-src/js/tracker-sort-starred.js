    /* ---- Starred rows first ------------------------------------------------
       Whatever the Sort menu says, the rows this viewer starred (_hamStars,
       the set the star buttons toggle) lead the list, in the chosen order.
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
    // Pure: the rows with every starred one, and everything grouped with it,
    // first; both parts keep their order. A row is starred when anything drawn
    // on it is (stageTrackerRowSet). A row on hold is never lifted.
    function stageTrackerStarredFirst(rows, data, kind, stages, stars) {
      if (!stars || !stars.size) return rows;
      const starred = new Set(stageTrackerRowSet(data.items, kind).filter(r => r.members.some(m => stageTrackerItemStarred(m, stars))).map(r => stageTrackerItemKey(r.item)));
      const free = rows.filter(it => stageTrackerSimpleState(it).marker !== 'hold');
      const top = new Set(free.filter(it => starred.has(stageTrackerItemKey(it))));
      if (!top.size) return rows;
      const groupsOf = stageTrackerStarGroups(free, data, stages);
      const lit = new Set();
      // Groups can share a row, so go on until nothing more joins.
      for (let before = -1; before !== top.size;) {
        before = top.size;
        top.forEach(it => groupsOf(it).forEach(g => lit.add(g)));
        free.forEach(it => { if (groupsOf(it).some(g => lit.has(g))) top.add(it); });
      }
      return rows.filter(it => top.has(it)).concat(rows.filter(it => !top.has(it)));
    }
