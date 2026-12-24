    /* ---- "Most progressed first" ------------------------------------------
       The Sort menu's order by the stage a row resolved to (item.simple.stage,
       settled by the server), so the Simple and the Detailed view agree. */
    const STAGE_TRACKER_PROGRESS_DIR_NOTE = ' · Flips to least progressed first; oldest first within a stage either way';
    // Pure: each row's merge train, by row key: { key, place }. The lanes'
    // trains carry a position; a base-refresh group (tracker-preparation.js)
    // is in ticket order. Read from this payload, not from the last render.
    function stageTrackerProgressTrains(items, data, stages) {
      const out = new Map();
      for (const it of items) {
        const rt = stageTrackerRowTrain(it);
        if (rt) out.set(stageTrackerItemKey(it), { key: stageTrackerTrainKey(it), place: Number(rt.mt.position) || Infinity });
      }
      stageTrackerPreparationVisualModel(data, items, items, stages).forEach((group, i) => {
        group.members.filter(m => m.row).forEach((m, place) => {
          const key = stageTrackerItemKey(m.row.host);
          if (!out.has(key)) out.set(key, { key: 'preparation:' + i, place: place + 1 });
        });
      });
      return out;
    }
    // Pure: latest stage first, in a stage the oldest first, in the merge
    // queue by place in the train first. A train stays one block, front first,
    // at its most progressed member's stage. dir 'asc' reverses the stages
    // only. Rows on hold come last either way.
    function stageTrackerProgressSort(items, data, dir, stages) {
      const trains = stageTrackerProgressTrains(items, data, stages);
      const keyed = items.map(item => {
        const state = stageTrackerSimpleState(item);
        const train = trains.get(stageTrackerItemKey(item));
        return {
          item, train, held: state.marker === 'hold' ? 1 : 0,
          stage: STAGE_TRACKER_SIMPLE_COLUMNS.findIndex(c => c.name === state.stage),
          place: state.stage === STAGE_TRACKER_SIMPLE_MERGE && train ? train.place : Infinity,
          at: stageTrackerSimpleAge(stageTrackerSimpleSubject(item, data.items)).ms || Infinity,
        };
      });
      const by = (a, b) => (a === b ? 0 : a < b ? -1 : 1);
      keyed.sort((a, b) => (a.held - b.held) || (b.stage - a.stage) || by(a.place, b.place) || by(a.at, b.at) || (a.item.number - b.item.number));
      const blocks = [], ofTrain = new Map();
      for (const k of keyed) {
        const block = k.train && ofTrain.get(k.train.key);
        if (block) { block.rows.push(k); continue; }
        const fresh = { held: k.held, stage: k.stage, rows: [k] };
        blocks.push(fresh);
        if (k.train) ofTrain.set(k.train.key, fresh);
      }
      if (dir === 'asc') blocks.sort((a, b) => (a.held - b.held) || (a.stage - b.stage));
      return blocks.flatMap(b => (b.rows.length > 1 ? b.rows.sort((x, y) => by(x.train.place, y.train.place)) : b.rows).map(k => k.item));
    }
