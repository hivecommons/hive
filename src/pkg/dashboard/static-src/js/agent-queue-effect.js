    // Agent queue-effect categories (hivecommons/hive#22459, #22462).
    //
    // Every agent either PRODUCES queue work (opens issues/findings), RESOLVES
    // it (drains the queue) or GATES it (checks work before it lands). The
    // category comes from the agent's `effect` (or `queueEffect`) field;
    // until the backend sends one, the role default below is used so the
    // badges, chips and Settings column are already meaningful. An unknown
    // role with no field gets no badge rather than a guessed one.
    const QUEUE_EFFECTS = {
      produces: { glyph: '▲', chip: 'Producers', tip: 'produces — opens new queue work (issues, findings, proposals)' },
      resolves: { glyph: '▼', chip: 'Drainers', tip: 'resolves — drains queue work (fixes, closes, merges)' },
      gates: { glyph: '◆', chip: 'Checkers', tip: 'gates — checks work before it lands (reviews, approvals)' },
    };
    const QUEUE_EFFECT_ROLE_DEFAULTS = {
      strategist: 'produces', outreach: 'produces', architect: 'produces', quality: 'produces',
      'sec-check': 'produces', redteam: 'produces', telemetry: 'produces', guide: 'produces', operations: 'produces',
      scanner: 'resolves', adjudicator: 'resolves', dedupe: 'resolves', 'ci-maintainer': 'resolves',
      reviewer: 'gates', 'final-review': 'gates', supervisor: 'gates',
    };
    // Chip order is the row order. 'paused' is a state, not a category: it
    // lists agents the operator or the governor's cadence is holding.
    const QUEUE_EFFECT_FILTERS = ['produces', 'resolves', 'gates', 'paused'];
    const QUEUE_EFFECT_FILTER_KEY = 'hive-agent-queue-effect-filter';
    let _agentQueueEffectFilter = '';
    try {
      const saved = localStorage.getItem(QUEUE_EFFECT_FILTER_KEY) || '';
      if (QUEUE_EFFECT_FILTERS.includes(saved)) _agentQueueEffectFilter = saved;
    } catch (_) { /* storage unavailable: start unfiltered */ }

    function agentQueueEffect(a) {
      if (!a) return '';
      const explicit = String(a.effect || a.queueEffect || a.queue_effect || '').toLowerCase();
      if (QUEUE_EFFECTS[explicit]) return explicit;
      for (const key of [a.role, a.replicaBase, a.name]) {
        const def = key && QUEUE_EFFECT_ROLE_DEFAULTS[String(key).toLowerCase()];
        if (def) return def;
      }
      return '';
    }

    function agentQueueEffectPaused(a) {
      if (!a || a.configDisabled === true || a.onDemand === true) return false;
      return a.paused === true || a.offByCadence === true || a.unscheduledInMode === true;
    }

    function agentQueueEffectMatches(a, filter) {
      if (!filter) return true;
      if (filter === 'paused') return agentQueueEffectPaused(a) || agentDrainPaused(a);
      return agentQueueEffect(a) === filter;
    }

    // ── Drain mode pause (hivecommons/hive#26131) ──────────────────────────
    // The server marks every producer Drain mode is holding, hive agent or
    // Clanker, with pauseSource 'drain' (and pauseUntil, the deadline). The
    // roster reads only that mark, so a row is never drawn as drained from a
    // guess, and the mark clears with the next status frame once Drain mode
    // ends. A manual pause carries no mark and is counted apart.
    function agentDrainPaused(a) {
      return !!a && a.pauseSource === 'drain';
    }

    // The operator's reason is owner-only: it arrives on the owner's status
    // payload, or on the Drain control's own state. Anyone else sees no reason.
    function drainPauseReason() {
      const status = window._lastStatus || {};
      const hold = (status.governor && status.governor.producer_hold) || {};
      const st = window._drainState || {};
      return String(hold.reason || (st.engaged === true ? st.reason : '') || '').trim();
    }

    function drainPauseUntilText(until) {
      if (!until) return 'until turned off';
      const d = new Date(until);
      if (isNaN(d.getTime())) return 'until ' + until;
      return 'until ' + formatDashboardDateTime(d, { hour: '2-digit', minute: '2-digit', hour12: false }, until);
    }

    // "paused by drain until 14:30 (reason)": the sentence a held row shows.
    function drainPauseLabel(row) {
      const reason = drainPauseReason();
      return 'paused by drain ' + drainPauseUntilText(row && row.pauseUntil) + (reason ? ' (' + reason + ')' : '');
    }

    // The pause marker and its sentence, or '' for a row Drain mode is not
    // holding. Hive agent rows and Clanker rows share it.
    function drainPauseMarkerHTML(row) {
      if (!agentDrainPaused(row)) return '';
      const label = drainPauseLabel(row);
      return `<span class="oc-nav-drain-pause" data-pause-source="drain" title="${esc(label)}"><span class="oc-nav-drain-pause-glyph" aria-hidden="true">⏸</span><span class="oc-nav-drain-pause-text">${esc(label)}</span></span>`;
    }

    // ── Governor cadence of a Clanker-run role (hivecommons/hive#26195) ────
    // The server decides, per role, the cadence the governor gives it in the
    // current mode, when its last turn ran and when the next is due
    // (status.clankerRoleCadences). The roster only words that decision, so
    // a Clanker row shows its cadence the way a hive agent row does and is
    // never drawn as waiting from a guess.
    function roleCadenceFor(list, role) {
      const want = String(role || '').toLowerCase();
      if (!want || !Array.isArray(list)) return null;
      for (const c of list) {
        if (c && String(c.role || '').toLowerCase() === want) return c;
      }
      return null;
    }

    function roleCadenceTimeText(iso) {
      if (!iso) return '';
      const d = new Date(iso);
      if (isNaN(d.getTime())) return String(iso);
      return formatDashboardDateTime(d, { hour: '2-digit', minute: '2-digit', hour12: false }, iso);
    }

    // The state of the decision: 'paused', 'waiting', 'invalid', 'due',
    // 'info' (shown, not enforced) or '' (nothing to show).
    function roleCadenceState(c) {
      if (!c || !c.mode) return '';
      // The cadence lane's own minimum holds a role no cadence paces, so it
      // is a wait whether or not the class is enforced or a cadence is set.
      if (c.refusal === 'cadence_lane_min_interval') return 'waiting';
      if (c.enforced !== true) return c.cadence ? 'info' : '';
      if (c.refusal === 'governor_paused') return 'paused';
      if (c.refusal === 'governor_cadence') return 'waiting';
      if (c.refusal === 'governor_cadence_invalid') return 'invalid';
      return c.cadence ? 'due' : '';
    }

    // The short sentence a row shows: "30m (busy mode) · next 15:30". The mode
    // is the governor's, and one of them is called idle: "1h in idle" read as
    // if the worker had been idle for an hour.
    function roleCadenceLabel(c) {
      const state = roleCadenceState(c);
      if (!state) return '';
      if (state === 'paused') return 'paused by governor (' + c.mode + ' mode)';
      if (state === 'invalid') return 'governor cadence invalid (' + c.mode + ' mode)';
      const base = c.refusal === 'cadence_lane_min_interval' ? 'lane minimum' : c.cadence + ' (' + c.mode + ' mode)';
      if (state === 'waiting') return base + ' · next ' + (roleCadenceTimeText(c.next_allowed_at) || 'turn pending');
      if (state === 'due') return base + ' · due now';
      return base + ' · not enforced';
    }

    // What the role's last finished turn came to, from what the hive stores:
    // "last turn 18:45: filed 1 issue", or '' when it knows of none. A relay's
    // task carries no issue count, and a role that produces nothing is not
    // expected to file, so neither is said to have filed nothing.
    function roleLastTurnText(c) {
      const t = c && c.last_finished_turn;
      if (!t || !t.finished_at) return '';
      const filed = Number(t.issues_filed || 0);
      const status = String(t.status || '');
      const counts = t.transport !== 'relay' && c.queue_effect === 'produces';
      const pulls = Array.isArray(t.pulls) ? t.pulls.length : 0;
      const did = [];
      if (filed > 0) did.push('filed ' + filed + (filed === 1 ? ' issue' : ' issues'));
      if (pulls > 0) did.push('opened ' + pulls + (pulls === 1 ? ' pull request' : ' pull requests'));
      let text = did.join(', ') || (counts ? 'filed nothing' : 'finished');
      // Any status but a plain end is part of the answer: turn_failed, ...
      if (['', 'ok', 'completed', 'filed'].indexOf(status) === -1) text += ' (' + status.replace(/_/g, ' ') + ')';
      if (t.reason) text += ': ' + t.reason;
      return 'last turn ' + roleCadenceTimeText(t.finished_at) + ': ' + text;
    }

    // The issues and pull requests the last finished turn opened, as far as
    // its worker named them.
    function roleLastTurnItems(c) {
      const t = (c && c.last_finished_turn) || {};
      return [].concat(t.issues || [], t.pulls || []).filter(function(i) { return i && i.ref; });
    }

    // The same turn in the opened row, with a link per item: a hover can name
    // them, but nothing in it can be clicked.
    function roleLastTurnItemsHTML(c) {
      const items = roleLastTurnItems(c);
      if (!items.length) return '';
      return '<div class="oc-clanker-instance oc-clanker-last-turn">' + esc(roleLastTurnText(c)) + '<span class="oc-clanker-instance-sep" aria-hidden="true">·</span>' +
        items.map(function(i) {
          const ref = '<span class="oc-clanker-item-ref">' + esc(i.ref) + '</span>';
          return /^https?:\/\//i.test(i.url || '')
            ? '<a class="oc-clanker-active-item" href="' + esc(i.url) + '" target="_blank" rel="noopener noreferrer">' + ref + '</a>'
            : '<span class="oc-clanker-active-item">' + ref + '</span>';
        }).join(' ') + '</div>';
    }

    // The last finished turn as its own line under a Clanker row, or ''.
    function roleLastTurnHTML(c) {
      const text = roleLastTurnText(c);
      const tip = [text].concat(roleLastTurnItems(c).map(function(i) { return i.ref; })).join('\n');
      return text ? `<span class="oc-nav-role-cadence oc-nav-role-last-turn" title="${esc(tip)}"><span class="oc-nav-role-cadence-text">${esc(text)}</span></span>` : '';
    }

    // The hover: mode, cadence and where it came from, the last turn, the
    // next allowed time and the server's own reason for waiting.
    function roleCadenceTip(c) {
      if (!c || !c.mode) return '';
      const lines = ['Governor mode: ' + c.mode];
      lines.push('Cadence: ' + (c.cadence || 'none set') + (c.source ? ' (' + c.source + ')' : '') +
        (c.enforced === true ? '' : ' - not enforced for this class'));
      const t = c.last_turn;
      if (t && t.started_at) {
        let turn = 'Last turn: started ' + roleCadenceTimeText(t.started_at);
        if (t.finished_at) turn += ', finished ' + roleCadenceTimeText(t.finished_at);
        if (t.status) turn += ', ' + t.status;
        if (t.finished_at) turn += ', ' + Number(t.issues_filed || 0) + ' issues filed';
        if (t.by) turn += ', by ' + t.by;
        if (t.reported === false) turn += ' (allowed by the hive; the worker did not report it)';
        lines.push(turn);
      } else {
        lines.push('Last turn: none recorded');
      }
      // While a turn runs, the one before it is the last that yielded anything.
      const done = roleLastTurnText(c);
      if (done && c.last_finished_turn.turn_id !== (t && t.turn_id)) lines.push(done.charAt(0).toUpperCase() + done.slice(1));
      if (c.next_allowed_at) lines.push('Next allowed: ' + roleCadenceTimeText(c.next_allowed_at));
      if (c.reason) lines.push((c.refusal ? 'Waiting: ' : '') + c.reason);
      return lines.join('\n');
    }

    // The cadence marker of a Clanker row, or '' when there is nothing to say.
    function roleCadenceMarkerHTML(c) {
      const state = roleCadenceState(c);
      if (!state) return '';
      const glyph = state === 'paused' ? '⏸' : (state === 'waiting' ? '⏳' : (state === 'invalid' ? '⚠' : '⏱'));
      return `<span class="oc-nav-role-cadence rc-${state}" data-role-cadence="${state}"` +
        (c.refusal ? ` data-cadence-wait="${esc(c.refusal)}"` : '') +
        ` title="${esc(roleCadenceTip(c))}"><span class="oc-nav-role-cadence-glyph" aria-hidden="true">${glyph}</span>` +
        `<span class="oc-nav-role-cadence-text">${esc(roleCadenceLabel(c))}</span></span>`;
    }

    // One badge per agent row in the left menu: the glyph is the badge, the
    // word is in the tooltip and the accessible name.
    function queueEffectBadgeHTML(a) {
      const effect = agentQueueEffect(a);
      if (!effect) return '';
      const q = QUEUE_EFFECTS[effect];
      return `<span class="oc-nav-qe qe-${effect}" data-queue-effect="${effect}" title="${esc(q.tip)}" aria-label="${effect}" role="img">${q.glyph}</span>`;
    }

    // The category as Settings → Agents shows it, beside mode and cadence.
    function queueEffectLabelHTML(a) {
      const effect = agentQueueEffect(a);
      if (!effect) return '<span class="gov-agent-qe qe-none" title="No queue-effect category">—</span>';
      const q = QUEUE_EFFECTS[effect];
      return `<span class="gov-agent-qe qe-${effect}" data-queue-effect="${effect}" title="${esc(q.tip)}">${q.glyph} ${effect}</span>`;
    }

    // clankerAgents are the Clanker-run rows of the same roster. They are not
    // filtered by the chips, but a Clanker producer Drain mode is holding is
    // counted in the drain figures, so "by drain" is every held producer.
    function agentQueueEffectChipsHTML(agents, clankerAgents) {
      const list = Array.isArray(agents) ? agents : [];
      const clankers = Array.isArray(clankerAgents) ? clankerAgents : [];
      const drained = list.filter(agentDrainPaused).length + clankers.filter(agentDrainPaused).length;
      return QUEUE_EFFECT_FILTERS.map(key => {
        const on = _agentQueueEffectFilter === key;
        const label = key === 'paused' ? 'Paused' : QUEUE_EFFECTS[key].chip;
        const glyph = key === 'paused' ? '⏸' : QUEUE_EFFECTS[key].glyph;
        let tip = key === 'paused' ? 'Show agents paused by the operator or held by the governor cadence' : 'Show agents that ' + QUEUE_EFFECTS[key].tip;
        let count;
        let drainAttr = '';
        let drainMark = '';
        if (key === 'paused') {
          // Manual and cadence pauses first, Drain mode's held producers
          // apart: "6 + 9 by drain" (hivecommons/hive#26131).
          const manual = list.filter(a => agentQueueEffectPaused(a) && !agentDrainPaused(a)).length;
          count = drained > 0 ? manual + ' + ' + drained + ' by drain' : String(manual);
          if (drained > 0) {
            drainAttr = ` data-drain-paused="${drained}" data-manual-paused="${manual}"`;
            tip += '. ' + drained + ' more are producers Drain mode is holding; they resume when it ends';
          }
        } else {
          count = String(list.filter(a => agentQueueEffectMatches(a, key)).length);
          if (key === 'produces' && drained > 0) {
            drainAttr = ` data-drain-paused="${drained}"`;
            drainMark = ` <span class="oc-qe-chip-drain">⏸ ${drained} paused</span>`;
            tip += '. Drain mode is holding ' + drained + ' of them (hive agents and Clankers)';
          }
        }
        return `<button type="button" class="oc-qe-chip qe-${key}${on ? ' active' : ''}${drainAttr ? ' drain-paused' : ''}" data-action="ocSetAgentQueueEffectFilter" data-arg0="${key}" data-queue-effect-chip="${key}"${drainAttr} aria-pressed="${on}" title="${esc(tip)}">${glyph} ${label} <span class="oc-qe-chip-count">${count}</span>${drainMark}</button>`;
      }).join('');
    }

    // Hide (do not remove) the rows outside the active filter, so drag-to-
    // reorder and saved sidebar groups still see every agent.
    function agentQueueEffectApplyFilter(tree, agentMap) {
      if (!tree) return 0;
      let shown = 0;
      tree.querySelectorAll('[data-agent-nav]').forEach(el => {
        const visible = agentQueueEffectMatches(agentMap[el.dataset.agentNav], _agentQueueEffectFilter);
        el.hidden = !visible;
        if (visible) shown++;
      });
      return shown;
    }

    // The chip that is on, '' when none: the All agents tree applies it to
    // its ClankeR rows too (hivecommons/hive#27652).
    function agentQueueEffectActiveFilter() {
      return _agentQueueEffectFilter;
    }

    function agentQueueEffectRenderChips(agents, clankerAgents) {
      const row = document.getElementById('oc-agent-qe-chips');
      if (row) row.innerHTML = agentQueueEffectChipsHTML(agents, clankerAgents);
    }

    // Chip click: select a filter, or clear it when the active chip is clicked.
    function ocSetAgentQueueEffectFilter(key) {
      _agentQueueEffectFilter = (key === _agentQueueEffectFilter || !QUEUE_EFFECT_FILTERS.includes(key)) ? '' : key;
      try { localStorage.setItem(QUEUE_EFFECT_FILTER_KEY, _agentQueueEffectFilter); } catch (_) { /* best effort */ }
      if (typeof ocUpdateSidebarAgents === 'function') ocUpdateSidebarAgents();
    }
