    // The one-line health summary at the top of the activity monitor
    // (hivecommons/hive#27691): how smoothly the hive is working. The server
    // counts it from the same answer each row is drawn from (`health` on the
    // tracker payload, `simple.outcome` on a row), so this file counts
    // nothing: it words the line, and each count filters the table.
    const STAGE_TRACKER_HEALTH_ASK_WORDS = [
      ['pr-security', 'security'],
      ['pr-untrusted-author', 'outside contributor'],
      ['issue-triage', 'triage'],
      ['issue-choice', 'choice'],
      ['pr-hive-may-not-merge', 'merge is yours'],
    ];

    // Whether a row belongs to one of the health counts.
    function stageTrackerHealthMatch(item, filter) {
      const simple = item && item.simple;
      const o = simple && simple.outcome;
      if (filter === 'checking') return !!(simple && simple.checking);
      if (!o) return false;
      switch (filter) {
        case 'moving': return o.state === 'moving';
        case 'waiting-for-you': return o.state === 'asks' || o.state === 'waiting-for-you' || o.state === 'parked';
        case 'waiting-outside': return o.state === 'waiting-outside';
        case 'stuck': return o.state === 'stuck';
      }
      return false;
    }

    function stageTrackerHealthHtml(h, active) {
      if (!h) return '';
      const n = v => (Number.isSafeInteger(v) && v >= 0 ? v : 0);
      const part = (filter, label, count, extra, attention) =>
        `<button type="button" class="ham-health__part${attention && count ? ' ham-health__part--attention' : ''}" data-ux-tier="beginner" data-action="hamFilter" data-arg0="health" data-arg1="${filter}" aria-pressed="${active === filter ? 'true' : 'false'}" title="Show only these rows; press again to show all">${label} ${count}${extra}</button>`;
      const decisions = h.decisions || {};
      const kinds = STAGE_TRACKER_HEALTH_ASK_WORDS.filter(k => n(decisions[k[0]]) > 0).map(k => k[1] + ' ' + n(decisions[k[0]]));
      let ownerOnly = 0;
      Object.keys(h.owner_waits || {}).forEach(k => { ownerOnly += n(h.owner_waits[k]); });
      if (ownerOnly) kinds.push('only you can do ' + ownerOnly);
      if (n(h.parked)) kinds.push('still parked ' + n(h.parked));
      const breakdown = kinds.length ? ' (' + kinds.join(', ') + ')' : '';
      const sep = '<span class="ham-health__sep" aria-hidden="true">·</span>';
      const parts = [
        part('moving', 'Moving', n(h.moving), '', false),
        part('waiting-for-you', 'Waiting for you', n(h.waiting_for_you), breakdown, false),
        part('waiting-outside', 'Waiting on something else', n(h.waiting_outside), '', false),
        part('stuck', 'Stuck', n(h.stuck), '', true),
      ];
      // Rows the hive is still checking say so when there are any
      // (hivecommons/hive#27710): nothing shown may be out of date.
      if (n(h.checking)) parts.push(part('checking', 'Checking', n(h.checking), '', false));
      // Pull requests workers keep failing on (hivecommons/hive#28269). They are
      // in the counts above too, so this one filters nothing.
      if (n(h.failing)) parts.push('<span class="ham-health__part" title="Workers keep trying these and have not got them through. Each row\'s history lists the attempts.">' + n(h.failing) + (n(h.failing) === 1 ? ' PR' : ' PRs') + ' failing for over ' + n(h.failing_over_hours) + ' h</span>');
      return '<span class="ham-health" role="group" aria-label="How smoothly the hive is working">' + parts.join(sep) + '</span>';
    }

    // Pure: the one notice while the board shows what the hive had before it
    // restarted (`restart` on the tracker payload, hivecommons/hive#27873).
    function stageTrackerRestartHtml(r) {
      const at = r && r.at ? new Date(r.at) : null;
      if (!at || !Number.isFinite(at.getTime())) return '';
      const time = formatDashboardTime(r.at, { hour: '2-digit', minute: '2-digit' });
      return '<span class="ham-health" role="status">' + esc('The hive restarted at ' + time + ' and is reading the board again.') + '</span>';
    }

    // Called on every payload, beside the attention line.
    function stageTrackerRenderHealth(d) {
      const el = document.getElementById('activity-monitor-health');
      if (!el) return;
      const h = d && d.health;
      const restart = stageTrackerRestartHtml(d && d.restart);
      el.hidden = !h && !restart;
      const active = typeof _stageTrackerFilter === 'object' && _stageTrackerFilter ? String(_stageTrackerFilter.health || '') : '';
      const html = restart || stageTrackerHealthHtml(h, active);
      if (el.innerHTML !== html) el.innerHTML = html;
    }

    // The whole set of things a row's menu offers (hivecommons/hive#27691):
    // the three entries the server lists in `simple.surface.menu`, each
    // carried out by the action the row already had for it. A row whose
    // payload has no surface (an older spoke) keeps its full menu.
    function stageTrackerSurfaceMenu(item, all, menu) {
      const find = ids => { for (const id of ids) { const a = all.find(x => x && x.id === id); if (a) return a; } return null; };
      const out = [];
      menu.forEach(entry => {
        let a = null;
        if (entry.verb === 'send-back') a = find(['decide:direction']);
        else if (entry.verb === 'close') a = find(item.kind === 'issue' ? ['decide:close-issue', 'decide:close-wontfix', 'decide:close-superseded'] : ['decide:close-superseded', 'decide:close-wontfix']);
        else if (entry.verb === 'hold') a = find(['release', 'hold']);
        // "Unblock" on a blocked issue is its approval, which takes `blocked` off.
        else if (entry.verb === 'approve') a = find(['decide:approve']) || { id: 'decide:approve', enabled: true };
        if (!a) {
          out.push({ id: 'surface:' + entry.verb, label: entry.label, enabled: false, why: 'Not available on this row right now' });
          return;
        }
        const label = a.id === 'release' ? 'Release hold' : entry.label + (/…$/.test(String(a.label || '')) ? '…' : '');
        out.push(Object.assign({}, a, { label, lead: false, sep: false, hint: '' }));
      });
      return out;
    }

    // The chevron's whole vocabulary on a row that carries the one rule's
    // answer (hivecommons/hive#27691): the stage name, plus at most one of
    // these words, a progress count in CI, Review and on a draft, or in the
    // Merge queue the soak left or the place in the train. A row that needs
    // nothing from the owner gives him nothing to read: no clock times, no
    // "who", no reason. What the row waits for is one sentence on the hover,
    // from the same answer (`outcome.line`). pkg/askpolicy lists the same
    // words (ChevronWords) and a test holds the two together.
    const STAGE_TRACKER_QUIET_WORDS = ['hold', 'blocked', 'passed', 'changes requested', 'stuck', 'checking', 'fix pushed', 'waiting', 'starting', 'quiet', 'releasing', 'fixing', 'conflicts', 'draft', 'fix owed', 'held', 'testing in batch', 'waiting its turn'];
    function stageTrackerQuietLabel(state, place, opts) {
      opts = opts || {};
      const o = state.outcome || {};
      const fact = String(state.fact || '');
      const held = opts.parked === 'hold' || fact === 'hold' || state.marker === 'hold' || o.state === 'held';
      const blocked = opts.parked === 'blocked' || fact === 'blocked' || state.marker === 'blocked';
      const count = /^\d+\/\d+$/.test(fact) ? fact : '';
      let said = '', queue = '';
      if (state.checking) said = 'checking';
      else if (o.state === 'stuck') said = 'stuck';
      else if (held) said = 'hold';
      else if (blocked) said = 'blocked';
      else if (state.stage === 'CI' && fact === 'held') said = 'held';
      else if (state.stage === 'CI' && fact === 'needs a re-run') said = fact;
      else if (o.checking) said = 'checking';
      else if (o.temporary && state.stage === 'Review') said = 'fix pushed';
      // A claim with nothing to show yet (simple.claim, hivecommons/hive#27807).
      else if (state.claim === 'waiting') said = 'waiting';
      else if (state.claim === 'starting') said = 'starting';
      else if (state.claim === 'quiet') said = 'quiet';
      else if (state.claim === 'releasing') said = 'releasing';
      // Why a pull request is in progress (simple.word, stage_tracker_pr_word.go).
      // A draft's checks count stands in for "draft".
      else if (state.stage === 'PR in progress' && STAGE_TRACKER_QUIET_WORDS.indexOf(state.word) >= 0) said = state.word === 'draft' && /^\d+\/\d+$/.test(String(state.checks || '')) ? state.checks : state.word;
      else if (state.stage === 'Review' && (fact === 'passed' || fact === 'changes requested')) said = fact;
      else if ((state.stage === 'CI' || state.stage === 'Review') && count) said = count;
      // A queued row says what stands between it and its merge, in the words
      // and the order every row uses (stageTrackerSimpleWords).
      else if (state.stage === 'Merge queue' && opts.queue) queue = opts.queue;
      // A draft stays at "PR in progress" and shows its checks' count there.
      else if (/^\d+\/\d+$/.test(String(state.checks || ''))) said = state.checks;
      const hover = o.line || state.why || '';
      // A place in line says what it waits behind — the front of its train —
      // never the word "train" (hivecommons/hive#28786).
      const seat = place && typeof stageTrackerOrdinal === 'function' ? [stageTrackerOrdinal(place) + ' in the merge queue' + (place > 1 && opts.behind ? ', behind #' + opts.behind : '') + '.'] : [];
      return { words: queue || state.stage + (said ? ' · ' + said : ''), parked: said === 'hold' || said === 'blocked' ? said : '', reasons: (hover ? [hover] : []).concat(seat) };
    }
