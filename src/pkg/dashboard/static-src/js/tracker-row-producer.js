    // Who produced this activity item - a person acting in the dashboard, or a
    // relay session (the clanker) running under the same contributor id. The
    // server records which one (actor_kind / actor_session, actor_kind.go);
    // the row's chevron hover says that and never re-derives it from the contributor login,
    // because one registration serves both. An item that recorded neither (an
    // old payload, an old relay) says nothing: never a confident guess, and
    // never a "?" that tells the reader nothing (hivecommons/hive#26485).
    const STAGE_TRACKER_PRODUCER_KINDS = ['human', 'clanker'];
    function stageTrackerProducerKind(item) {
      const raw = String((item && item.actor_kind) || '');
      return STAGE_TRACKER_PRODUCER_KINDS.indexOf(raw) >= 0 ? raw : '';
    }
    function stageTrackerProducerTip(item) {
      const kind = stageTrackerProducerKind(item);
      const session = kind === 'clanker' ? String((item && item.actor_session) || '') : '';
      if (kind === 'clanker') return 'Produced by a clanker session' + (session ? ' (' + session + ')' : '') + ' under this contributor id';
      if (kind === 'human') return 'Produced by a person acting in the dashboard under this contributor id';
      return '';
    }
