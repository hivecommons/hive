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
      'sec-check': 'produces', redteam: 'produces', telemetry: 'produces',
      scanner: 'resolves', adjudicator: 'resolves', dedupe: 'resolves', 'ci-maintainer': 'resolves', operations: 'resolves',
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
      if (filter === 'paused') return agentQueueEffectPaused(a);
      return agentQueueEffect(a) === filter;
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

    function agentQueueEffectChipsHTML(agents) {
      const list = Array.isArray(agents) ? agents : [];
      return QUEUE_EFFECT_FILTERS.map(key => {
        const n = list.filter(a => agentQueueEffectMatches(a, key)).length;
        const on = _agentQueueEffectFilter === key;
        const label = key === 'paused' ? 'Paused' : QUEUE_EFFECTS[key].chip;
        const glyph = key === 'paused' ? '⏸' : QUEUE_EFFECTS[key].glyph;
        const tip = key === 'paused' ? 'Show agents paused by the operator or held by the governor cadence' : 'Show agents that ' + QUEUE_EFFECTS[key].tip;
        return `<button type="button" class="oc-qe-chip qe-${key}${on ? ' active' : ''}" data-action="ocSetAgentQueueEffectFilter" data-arg0="${key}" data-queue-effect-chip="${key}" aria-pressed="${on}" title="${esc(tip)}">${glyph} ${label} <span class="oc-qe-chip-count">${n}</span></button>`;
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

    function agentQueueEffectRenderChips(agents) {
      const row = document.getElementById('oc-agent-qe-chips');
      if (row) row.innerHTML = agentQueueEffectChipsHTML(agents);
    }

    // Chip click: select a filter, or clear it when the active chip is clicked.
    function ocSetAgentQueueEffectFilter(key) {
      _agentQueueEffectFilter = (key === _agentQueueEffectFilter || !QUEUE_EFFECT_FILTERS.includes(key)) ? '' : key;
      try { localStorage.setItem(QUEUE_EFFECT_FILTER_KEY, _agentQueueEffectFilter); } catch (_) { /* best effort */ }
      if (typeof ocUpdateSidebarAgents === 'function') ocUpdateSidebarAgents();
    }
